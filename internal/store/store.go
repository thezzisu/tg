// Package store opens the client's encrypted source databases read-only. It
// owns key loading from tg's state database, database discovery, and
// per-command snapshots; it never writes under db_storage.
package store

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/thezzisu/tg/v2/internal/keys"
	"github.com/thezzisu/tg/v2/internal/paths"
	"github.com/thezzisu/tg/v2/internal/sqlcipher"
)

var sqliteHeader = []byte("SQLite format 3\x00")

// Store is one command's view of the source databases.
type Store struct {
	Root           string
	databases      map[string]entry
	keyRecovery    string
	accountUser    string
	snapshotMu     sync.Mutex
	snapshotDir    string
	snapshotLock   *os.File          // flock held while snapshotDir is in use
	snapshotSource map[string]string // rel path -> private snapshot file
}

type entry struct {
	path   string
	hasKey bool
	key    [32]byte
}

// Discover opens the selected source. Ordinary reads can stop before scanning
// the directory if the state database is missing or unusable.
func Discover(view paths.View, dbDir, stateDBPath string) (*Store, error) {
	return discover(view, dbDir, stateDBPath, nil)
}

// Diagnostics records partial results even if a source cannot be opened.
// It contains no key material and remains valid after the store is closed.
type Diagnostics struct {
	Root       string
	StateErr   error
	HasState   bool
	KeyCount   int
	CatalogErr error
	Files      []keys.SourceDatabase
}

// Diagnose includes the file catalog even when only the state check failed.
// The caller owns the returned store, just as with Discover.
func Diagnose(view paths.View, dbDir, stateDBPath string) (Diagnostics, *Store, error) {
	var d Diagnostics
	s, err := discover(view, dbDir, stateDBPath, &d)
	return d, s, err
}

func discover(view paths.View, dbDir, stateDBPath string, d *Diagnostics) (*Store, error) {
	state, loadErr := keys.LoadState(stateDBPath)
	defer state.Wipe()
	root, km, err := resolveRoot(view, dbDir, state)
	if d != nil {
		*d = Diagnostics{Root: root, StateErr: loadErr, HasState: state != nil, KeyCount: state.TotalKeys()}
	}
	if err != nil {
		return nil, err
	}
	recovery := paths.KeyRecoveryCommand(dbDir, stateDBPath)
	switch {
	case loadErr != nil:
		err = fmt.Errorf("%w; repair with: %s", loadErr, recovery)
	case state == nil:
		err = fmt.Errorf("Database keys are missing at %s; run: %s", stateDBPath, recovery)
	case km == nil:
		err = fmt.Errorf("Database keys for %s are missing at %s; run: %s", root, stateDBPath, recovery)
	}
	if err != nil && d == nil {
		return nil, err
	}
	sources, catalogErr := keys.CollectSourceDatabases(root)
	if d != nil {
		d.Files, d.CatalogErr = sources, catalogErr
	}
	if err != nil {
		return nil, err
	}
	if catalogErr != nil {
		return nil, catalogErr
	}
	return newStore(root, recovery, sources, km), nil
}

func newStore(root, recovery string, sources []keys.SourceDatabase, km keys.KeyMap) *Store {
	s := &Store{
		Root:           root,
		accountUser:    paths.StorageAccountID(root),
		databases:      make(map[string]entry, len(sources)),
		keyRecovery:    recovery,
		snapshotSource: map[string]string{},
	}
	for _, src := range sources {
		dk, ok := km[src.RelPath]
		s.databases[src.RelPath] = entry{path: src.FullPath, hasKey: ok, key: dk.Key}
	}
	return s
}

// resolveRoot selects the explicit directory or the most recent candidate,
// preferring a match in state. Diagnostics and normal reads use the same order.
func resolveRoot(view paths.View, dbDir string, state *keys.State) (string, keys.KeyMap, error) {
	if dbDir != "" {
		if st, err := os.Stat(dbDir); err != nil || !st.IsDir() {
			return "", nil, fmt.Errorf("Source database directory does not exist: %s", dbDir)
		}
		km, _ := state.Resolve(dbDir)
		return dbDir, km, nil
	}
	if view.Home == "" {
		return "", nil, errors.New("Cannot find home directory for source discovery")
	}
	candidates := view.DBStorageDirs()
	if len(candidates) == 0 {
		return "", nil, errors.New("Cannot auto-detect the source database directory; use --db-dir")
	}
	for _, cand := range candidates {
		if km, ok := state.Resolve(cand); ok {
			return cand, km, nil
		}
	}
	return candidates[0], nil, nil
}

// AccountUsername is the signed-in account's username when the directory
// path names one, else "".
func (s *Store) AccountUsername() string { return s.accountUser }

// KeyRecovery is the command that rebuilds keys for this store.
func (s *Store) KeyRecovery() string { return s.keyRecovery }

// Has reports whether rel is a cataloged database.
func (s *Store) Has(rel string) bool {
	_, ok := s.databases[rel]
	return ok
}

// HasKey reports whether a cataloged file has a matching state entry.
func (s *Store) HasKey(rel string) bool { return s.databases[rel].hasKey }

// Databases lists cataloged relative paths in sorted order.
func (s *Store) Databases() []string {
	out := make([]string, 0, len(s.databases))
	for rel := range s.databases {
		out = append(out, rel)
	}
	sort.Strings(out)
	return out
}

// ShardKind is a family of numbered message databases.
type ShardKind string

const (
	ChatShard     ShardKind = "message/message_"
	OfficialShard ShardKind = "message/biz_message_"
	MediaShard    ShardKind = "message/media_"
)

// Number parses N from <kind>N.db.
func (k ShardKind) Number(rel string) (int, bool) {
	name, ok := strings.CutPrefix(filepath.ToSlash(rel), string(k))
	if !ok {
		return 0, false
	}
	digits, ok := strings.CutSuffix(name, ".db")
	if !ok || digits == "" {
		return 0, false
	}
	n := 0
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, true
}

// Shards lists the cataloged databases of the given kinds in numeric order.
func (s *Store) Shards(kinds ...ShardKind) []string {
	var out []string
	for _, k := range kinds {
		start := len(out)
		for rel := range s.databases {
			if _, ok := k.Number(rel); ok {
				out = append(out, rel)
			}
		}
		part := out[start:]
		sort.Slice(part, func(i, j int) bool {
			a, _ := k.Number(part[i])
			b, _ := k.Number(part[j])
			return a < b
		})
	}
	return out
}

func (s *Store) MessageShards() []string { return s.Shards(ChatShard) }
func (s *Store) SessionShards() []string { return s.Shards(ChatShard, OfficialShard) }
func (s *Store) MediaShards() []string   { return s.Shards(MediaShard) }

// Open returns a read-only connection to rel inside a read transaction.
func (s *Store) Open(rel string) (*sqlcipher.Conn, error) {
	e, ok := s.databases[rel]
	if !ok {
		return nil, fmt.Errorf("Source database is not present in this command snapshot: %s", rel)
	}
	if !e.hasKey {
		return nil, fmt.Errorf("No key for source database %s; run: %s", rel, s.keyRecovery)
	}
	src, err := s.readSource(rel, e.path)
	if err != nil {
		return nil, err
	}
	page1, err := keys.ReadPage1(src, rel)
	if err != nil {
		return nil, err
	}
	var spec []byte
	if !bytes.HasPrefix(page1, sqliteHeader) {
		var salt [16]byte
		copy(salt[:], page1[:16])
		key := e.key
		spec = keySpec(&key, &salt)
		clear(key[:])
		defer clear(spec)
	}

	conn, err := sqlcipher.Open(src, sqlcipher.OpenOptions{Key: spec, ReadOnly: true})
	if err == nil {
		var n int64
		_, err = conn.QueryRow("SELECT count(*) FROM sqlite_schema", nil, func(st *sqlcipher.Stmt) error {
			n = st.ColumnInt64(0)
			return nil
		})
		_ = n
		if err == nil {
			err = conn.Exec("BEGIN DEFERRED")
		}
		if err != nil {
			conn.Close()
		}
	}
	if err != nil {
		detail := err.Error()
		var se *sqlcipher.Error
		if errors.As(err, &se) {
			detail = fmt.Sprintf("%s (SQLite code %d)", se.Msg, se.Code)
		}
		return nil, fmt.Errorf("Cannot decrypt or read schema for %s: %s; run: %s", rel, detail, s.keyRecovery)
	}
	return conn, nil
}

// OpenOptional returns Open(rel) when rel is in the catalog, or (nil, nil) when absent.
func (s *Store) OpenOptional(rel string) (*sqlcipher.Conn, error) {
	if !s.Has(rel) {
		return nil, nil
	}
	return s.Open(rel)
}

func (s *Store) readSource(rel, livePath string) (string, error) {
	s.snapshotMu.Lock()
	defer s.snapshotMu.Unlock()
	if snap, ok := s.snapshotSource[rel]; ok {
		return snap, nil
	}
	if s.snapshotDir == "" {
		dir, lock, err := createSnapshotDir()
		if err != nil {
			return "", err
		}
		s.snapshotDir, s.snapshotLock = dir, lock
	}
	dest := filepath.Join(s.snapshotDir, filepath.FromSlash(rel))
	snap, err := snapshotDatabase(livePath, dest, rel, cloneFile)
	if err != nil {
		return "", err
	}
	s.snapshotSource[rel] = snap
	return snap, nil
}

// Close deletes the command's private snapshot directory and clears keys.
func (s *Store) Close() error {
	for rel, e := range s.databases {
		clear(e.key[:])
		s.databases[rel] = e
	}
	s.snapshotMu.Lock()
	defer s.snapshotMu.Unlock()
	if s.snapshotDir == "" {
		return nil
	}
	s.snapshotLock.Close()
	err := os.RemoveAll(s.snapshotDir)
	s.snapshotDir, s.snapshotLock = "", nil
	return err
}

func keySpec(key *[32]byte, salt *[16]byte) []byte {
	spec := make([]byte, 0, 99)
	spec = append(spec, "x'"...)
	spec = hex.AppendEncode(spec, key[:])
	spec = hex.AppendEncode(spec, salt[:])
	return append(spec, '\'')
}
