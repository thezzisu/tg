// Package capture implements the `tg keys` flow: derive database keys from
// cached account key material in `state.db` (auto), or capture fresh material
// from the running desktop client (login) and then derive.
package capture

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/keys"
	"github.com/thezzisu/tg/v2/internal/logx"
	"github.com/thezzisu/tg/v2/internal/paths"
)

// Method selects how account key material is obtained.
type Method int

const (
	MethodAuto Method = iota
	MethodLogin
	MethodLoginLLDB
)

func (m Method) String() string {
	switch m {
	case MethodLogin:
		return "login"
	case MethodLoginLLDB:
		return "lldb-login"
	default:
		return "auto"
	}
}

// ParseMethod maps a CLI method name to a Method.
func ParseMethod(s string) (Method, error) {
	switch s {
	case "", "auto":
		return MethodAuto, nil
	case "login":
		return MethodLogin, nil
	case "lldb-login":
		return MethodLoginLLDB, nil
	default:
		return MethodAuto, fmt.Errorf("Unknown key extraction method: %s", s)
	}
}

// DefaultTimeout is the per-method default used when Options.Timeout is 0.
func DefaultTimeout(m Method) int {
	if m == MethodLogin || m == MethodLoginLLDB {
		return 180
	}
	return 30
}

type loginBackend int

const (
	loginBackendDefault loginBackend = iota
	loginBackendLLDB
)

// Outcome is the terminal state of a run.
type Outcome int

const (
	OutcomeComplete Outcome = iota
	OutcomePartial
	OutcomeNoCoverage
	OutcomeNoMaterial
	OutcomeBadMaterial
)

func (o Outcome) String() string {
	switch o {
	case OutcomeComplete:
		return "complete"
	case OutcomePartial:
		return "partial"
	case OutcomeNoCoverage:
		return "no-coverage"
	case OutcomeNoMaterial:
		return "no-material"
	case OutcomeBadMaterial:
		return "bad-material"
	default:
		return "unknown"
	}
}

// Options configures a run. Timeout 0 means the method default.
type Options struct {
	Method  Method
	Timeout int
	Jobs    int
	DBDir   string // "" auto-detects under the user's home
	StateDB string // state.db path; "" uses e.StateDBPath()
}

// Result reports what a run produced.
type Result struct {
	Outcome      Outcome
	StateDBPath  string
	Databases    []keys.DatabaseOutcome
	DerivedSalts int
}

// Run executes the keys flow.
func Run(ctx context.Context, e env.Env, opts Options) (Result, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout(opts.Method)
	}
	stateDB := opts.StateDB
	if stateDB == "" {
		stateDB = e.StateDBPath()
	}
	switch opts.Method {
	case MethodAuto:
		return runAuto(e, opts, stateDB)
	case MethodLogin:
		return runLogin(ctx, e, opts, stateDB, timeout, loginBackendDefault)
	case MethodLoginLLDB:
		return runLogin(ctx, e, opts, stateDB, timeout, loginBackendLLDB)
	default:
		return Result{}, fmt.Errorf("Unknown key extraction method: %d", opts.Method)
	}
}

func runAuto(e env.Env, opts Options, stateDB string) (Result, error) {
	state, err := loadState(stateDB)
	if err != nil {
		return Result{Outcome: OutcomeBadMaterial}, err
	}
	defer state.Wipe()

	cached := state.CachedAccounts()
	if len(cached) == 0 {
		return Result{Outcome: OutcomeNoMaterial}, fmt.Errorf(
			"No usable cached account key material. Capture it once with:\n\n  %s login",
			captureCommandHint(opts, stateDB))
	}

	candidates, err := candidateStorages(e, opts.DBDir)
	if err != nil {
		return Result{Outcome: OutcomeNoCoverage}, err
	}

	var matchedStorage string
	var matchedMaterial [32]byte
	haveMatch := false
	for i := range cached {
		mat := cached[i].Material
		dir, ok, verr := firstMatchingStorage(candidates, &mat)
		clear(mat[:])
		if verr != nil {
			return Result{Outcome: OutcomeNoCoverage}, verr
		}
		if ok {
			matchedStorage = dir
			matchedMaterial = cached[i].Material
			haveMatch = true
			break
		}
	}
	defer clear(matchedMaterial[:])

	if !haveMatch {
		return Result{Outcome: OutcomeNoCoverage}, fmt.Errorf(
			"Cached account key material did not match any local account; recapture once with:\n\n  %s login",
			captureCommandHint(opts, stateDB))
	}
	if opts.DBDir == "" && matchedStorage != candidates[0] {
		logx.Warnf("Cached account key material is not for the most recently active account; run tg keys login to derive for the signed-in account.")
	}

	existing, _ := state.Resolve(matchedStorage)
	derivation, err := keys.DeriveFromStorage(&matchedMaterial, matchedStorage, existing, opts.Jobs)
	if err != nil {
		return Result{Outcome: OutcomeNoCoverage}, err
	}
	if derivation.IsComplete() || derivation.Derived() > 0 {
		return writeAndReport("cached account material", stateDB, matchedStorage, nil, derivation, nowUnix(e))
	}
	if derivation.Total() > 0 {
		logx.Warnf("Cached account key material missed %d database(s); recapture once.", len(derivation.Missing()))
	}
	return Result{Outcome: OutcomeNoCoverage, Databases: derivation.Outcomes}, fmt.Errorf(
		"No usable cached account key material. Capture it once with:\n\n  %s login",
		captureCommandHint(opts, stateDB))
}

func runLogin(ctx context.Context, e env.Env, opts Options, stateDB string, timeout int, backend loginBackend) (Result, error) {
	candidates, err := candidateStorages(e, opts.DBDir)
	if err != nil && (opts.DBDir != "" || runtime.GOOS != "windows" || e.Home == "") {
		return Result{Outcome: OutcomeNoCoverage}, err
	}
	state, err := loadState(stateDB)
	if err != nil {
		return Result{Outcome: OutcomeBadMaterial}, err
	}
	defer state.Wipe()

	logx.Infof("Waiting for account key derivation from the desktop client...")
	material, err := loginCapture(ctx, e, opts.DBDir, timeout, backend)
	if err != nil {
		return Result{Outcome: OutcomeBadMaterial}, err
	}
	defer material.Wipe()

	if refreshed, rerr := candidateStorages(e, opts.DBDir); rerr == nil && len(refreshed) > 0 {
		candidates = refreshed
	}
	if len(candidates) == 0 {
		return Result{Outcome: OutcomeNoCoverage}, fmt.Errorf("Cannot auto-detect the source database directory; use --db-dir")
	}

	dbStorage, ok, err := firstMatchingStorage(candidates, material.Bytes())
	if err != nil {
		return Result{Outcome: OutcomeBadMaterial}, err
	}
	if !ok {
		return Result{Outcome: OutcomeBadMaterial}, fmt.Errorf(
			"Captured account key material did not match any local database. Tried account directories:\n  %s",
			strings.Join(candidates, "\n  "))
	}

	existing, _ := state.Resolve(dbStorage)
	derivation, err := keys.DeriveFromStorage(material.Bytes(), dbStorage, existing, opts.Jobs)
	if err != nil {
		return Result{Outcome: OutcomeBadMaterial}, err
	}
	return writeAndReport("captured account material", stateDB, dbStorage, material.Bytes(), derivation, nowUnix(e))
}

func candidateStorages(e env.Env, dbDir string) ([]string, error) {
	if dbDir != "" {
		if st, err := os.Stat(dbDir); err == nil && st.IsDir() {
			return []string{dbDir}, nil
		}
		return nil, fmt.Errorf("Source database directory does not exist: %s", dbDir)
	}
	if e.Home == "" {
		return nil, fmt.Errorf("Cannot find home directory for source discovery")
	}
	dirs := paths.FindDBStorageDirs(e.Home)
	if len(dirs) == 0 {
		return nil, fmt.Errorf("Cannot auto-detect the source database directory; use --db-dir")
	}
	return dirs, nil
}

func firstMatchingStorage(candidates []string, material *[32]byte) (string, bool, error) {
	for _, root := range candidates {
		valid, err := keys.ValidatesAgainstStorage(material, root)
		if err != nil {
			return "", false, err
		}
		if valid {
			return root, true, nil
		}
	}
	return "", false, nil
}

func writeAndReport(label, stateDB, dbStorage string, material *[32]byte, d keys.Derivation, updatedAt int64) (Result, error) {
	logDerivation(label, d)
	if err := keys.SaveAccount(stateDB, dbStorage, material, d.Keys, updatedAt); err != nil {
		return Result{Outcome: OutcomeNoCoverage, Databases: d.Outcomes}, err
	}
	outcome := OutcomeComplete
	if !d.IsComplete() {
		outcome = OutcomePartial
	}
	return Result{
		Outcome:      outcome,
		StateDBPath:  stateDB,
		Databases:    d.Outcomes,
		DerivedSalts: d.DerivedSalts,
	}, nil
}

func logDerivation(label string, d keys.Derivation) {
	logx.Infof("Database keys (from %s): reused %d, derived %d (across %d new salt(s)), total %d.",
		label, d.Reused(), d.Derived(), d.DerivedSalts, d.Total())
	if missing := d.Missing(); len(missing) > 0 {
		logx.Warnf("%d database(s) lack a verified key; run with TG_LOG=debug for details.", len(missing))
		logx.Debugf("Databases without a verified key: %v", missing)
	}
}

func loadState(path string) (*keys.State, error) {
	st, err := keys.LoadState(path)
	if err != nil {
		return nil, fmt.Errorf("%w; remove %s and retry", err, path)
	}
	if st == nil {
		st = keys.NewState()
	}
	return st, nil
}

func nowUnix(e env.Env) int64 {
	if e.Now != nil {
		return e.Now().Unix()
	}
	return time.Now().Unix()
}

func captureCommandHint(opts Options, stateDB string) string {
	return paths.KeyRecoveryCommand(opts.DBDir, stateDB)
}
