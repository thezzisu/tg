//go:build linux

package capture

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thezzisu/tg/v2/internal/keys"
	"github.com/thezzisu/tg/v2/internal/logx"
	"github.com/thezzisu/tg/v2/internal/procfs"
)

// tracefsCandidates are the usual tracefs mount points; the first with a
// writable uprobe_events control file is used.
var tracefsCandidates = []string{"/sys/kernel/tracing", "/sys/kernel/debug/tracing"}

const (
	// uprobeGroup is the tracefs event subsystem the capture probe lives in.
	uprobeGroup = "tgcap"
	// pollIntervalMs bounds how long a single poll blocks, so cancellation and
	// the overall timeout are observed promptly while reading trace_pipe.
	pollIntervalMs = 200
	// accountMaterialLen is the required argument length of a key-derivation
	// call; any other length is a different, ignored call shape.
	accountMaterialLen = capturedMaterialLen

	// Rejected candidates are kept so a brand-new login can be rechecked after
	// the client flushes its first database page.
	uprobeStashLimit   = 8
	uprobeStashRecheck = 500 * time.Millisecond

	// set_event_pid writes are batched to keep each write well below a page,
	// and re-scanned to catch threads cloned while the initial list is written.
	uprobePIDBatchSize   = 64
	uprobeScopeMaxPasses = 4
)

// candidateStash deduplicates, validates, and caches recent rejected key
// material so a brand-new login can be rechecked once the client writes its
// first database page.
type candidateStash struct {
	validate    materialValidator
	seen        map[[capturedMaterialLen]byte]struct{}
	stashed     [][capturedMaterialLen]byte
	lastRecheck time.Time
}

func newCandidateStash(validate materialValidator, now time.Time) *candidateStash {
	return &candidateStash{
		validate:    validate,
		seen:        map[[capturedMaterialLen]byte]struct{}{},
		lastRecheck: now,
	}
}

func (s *candidateStash) accept(cand [capturedMaterialLen]byte) (*keys.Material, error) {
	defer clear(cand[:])
	if _, dup := s.seen[cand]; dup {
		return nil, nil
	}
	s.seen[cand] = struct{}{}
	if s.validate == nil {
		return keys.MaterialFromBytes(cand), nil
	}
	ok, err := s.validate(&cand)
	if err != nil {
		return nil, err
	}
	if ok {
		logx.Debugf("Captured account-material candidate matched local storage.")
		return keys.MaterialFromBytes(cand), nil
	}
	logx.Debugf("Captured account-material candidate did not match local storage yet; stashed for recheck.")
	if len(s.stashed) >= uprobeStashLimit {
		clear(s.stashed[0][:])
		copy(s.stashed, s.stashed[1:])
		clear(s.stashed[len(s.stashed)-1][:])
		s.stashed = s.stashed[:len(s.stashed)-1]
	}
	s.stashed = append(s.stashed, cand)
	return nil, nil
}

func (s *candidateStash) recheck(now time.Time) (*keys.Material, error) {
	if len(s.stashed) == 0 || s.validate == nil || now.Sub(s.lastRecheck) < uprobeStashRecheck {
		return nil, nil
	}
	s.lastRecheck = now
	for i := len(s.stashed) - 1; i >= 0; i-- {
		cand := s.stashed[i]
		ok, err := s.validate(&cand)
		clear(cand[:])
		if err != nil {
			return nil, err
		}
		if ok {
			return keys.MaterialFromBytes(s.stashed[i]), nil
		}
	}
	return nil, nil
}

func (s *candidateStash) fallback() *keys.Material {
	if len(s.stashed) == 0 {
		return nil
	}
	return keys.MaterialFromBytes(s.stashed[len(s.stashed)-1])
}

func (s *candidateStash) wipe() {
	for i := range s.stashed {
		clear(s.stashed[i][:])
	}
	s.stashed = nil
	clear(s.seen)
}

// uprobeCapture installs a kernel uprobe at the account-material hook, asks
// validate about each 32-byte candidate, and follows a client restart if
// logout closes the process. Every kernel resource is released on success,
// timeout, cancellation and error.
func uprobeCapture(ctx context.Context, req uprobeRequest) (*keys.Material, error) {
	var deadline time.Time
	if req.timeout > 0 {
		deadline = time.Now().Add(time.Duration(req.timeout) * time.Second)
	}
	target := req.initial
	var hookCache cachedHook
	if target != nil && target.identity != nil {
		hookCache = cachedHook{
			dev: target.identity.executableDev,
			ino: target.identity.executableInode,
			hook: hookLocation{
				architecture:    target.architecture,
				fileOffset:      target.fileOffset,
				codeFingerprint: target.codeFingerprint,
			},
		}
	}
	var probe *uprobe
	stash := newCandidateStash(req.validate, time.Now())
	defer func() {
		if probe != nil {
			probe.close()
		}
		stash.wipe()
	}()

	ignoredHits := 0
	clientExited := false
	for {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("Login key capture was canceled")
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			if mat := stash.fallback(); mat != nil {
				return mat, nil
			}
			if clientExited && probe == nil {
				return nil, fmt.Errorf("Login key capture timed out after %d seconds; the desktop client exited before account key material was captured.", req.timeout)
			}
			totalIgnored := ignoredHits
			if probe != nil {
				totalIgnored += probe.ignoredHits
			}
			return nil, fmt.Errorf("Login key capture timed out after %d seconds (%d non-matching hit(s)).", req.timeout, totalIgnored)
		}

		if mat, err := stash.recheck(time.Now()); err != nil || mat != nil {
			return mat, err
		}

		if probe == nil {
			if target == nil {
				found, err := locateLinuxTarget(req.uid, &hookCache)
				if err != nil {
					if err := waitPoll(ctx, deadline, pollIntervalMs); err != nil {
						return nil, err
					}
					continue
				}
				target = found
			}
			p, err := startUprobe(target)
			if err != nil {
				if target.identity.verify() != nil {
					target = nil
					if !clientExited {
						clientExited = true
						logx.Infof("Desktop client exited; waiting for it to reopen and sign in.")
					}
					continue
				}
				return nil, err
			}
			probe = p
			if clientExited {
				logx.Infof("Re-attached to desktop client; complete sign-in.")
				clientExited = false
			}
			continue
		}

		waitMs, ok := remainingPollMs(deadline, pollIntervalMs)
		if !ok {
			continue
		}
		hits, err := probe.pollHits(waitMs)
		if err != nil {
			return nil, err
		}
		for _, hit := range hits {
			if mat, err := stash.accept(hit.materialBytes()); err != nil || mat != nil {
				return mat, err
			}
		}

		if target.identity.verify() != nil {
			ignoredHits += probe.ignoredHits
			probe.close()
			probe = nil
			target = nil
			clientExited = true
			logx.Infof("Desktop client exited; waiting for it to reopen and sign in.")
		}
	}
}

// startUprobe verifies the on-disk hook and installs one scoped capture probe.
func startUprobe(target *uprobeTarget) (*uprobe, error) {
	if err := target.identity.verify(); err != nil {
		return nil, err
	}
	if err := verifyOnDiskCode(target); err != nil {
		return nil, err
	}
	tracefs, err := findTracefs()
	if err != nil {
		return nil, err
	}
	ptrExpr, lenExpr, ok := uprobeMaterialFetches(target.architecture)
	if !ok {
		return nil, fmt.Errorf("Unsupported Linux desktop client architecture for uprobe capture")
	}
	// Bind the probe through /proc/<pid>/exe rather than the path the client
	// was launched from: a sandboxed client (Flatpak, Snap, ...) sees its own
	// mount namespace (`/app/...`), which does not resolve from the privileged
	// helper's namespace. The magic link names the exact running inode.
	exePath := target.identity.procExePath()

	p := &uprobe{
		tracefs: tracefs,
		group:   uprobeGroup,
		event:   fmt.Sprintf("m_%d_%d", target.identity.pid, time.Now().UnixNano()),
		traceFD: -1,
	}
	okSetup := false
	defer func() {
		if !okSetup {
			p.close()
		}
	}()

	definition := fmt.Sprintf("p:%s/%s %s:0x%x %s",
		p.group, p.event, exePath, target.fileOffset, buildFetchArgs(ptrExpr, lenExpr))
	if err := p.createInstance(); err != nil {
		return nil, err
	}
	if err := p.register(definition); err != nil {
		return nil, err
	}
	scopedTasks := p.scopeToProcessTree(target.identity)
	p.restrictToMaterialShape()
	if err := p.openTracePipe(); err != nil {
		return nil, err
	}
	if err := p.enable(); err != nil {
		return nil, err
	}
	okSetup = true
	logx.Debugf("Installed account-material uprobe (%s) at %s (scoped to %d task(s)).", p.event, target.describe(), scopedTasks)
	return p, nil
}

func remainingPollMs(deadline time.Time, maxMs int) (int, bool) {
	if deadline.IsZero() {
		return maxMs, true
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return 0, false
	}
	if ms := int(remaining.Milliseconds()); ms < maxMs {
		return ms + 1, true
	}
	return maxMs, true
}

func waitPoll(ctx context.Context, deadline time.Time, ms int) error {
	wait, ok := remainingPollMs(deadline, ms)
	if !ok {
		return nil
	}
	timer := time.NewTimer(time.Duration(wait) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("Login key capture was canceled")
	case <-timer.C:
		return nil
	}
}

// uprobe owns the kernel resources a single capture holds, so close can undo
// exactly what was created regardless of where the flow stopped.
type uprobe struct {
	tracefs      string
	group        string
	event        string
	traceFD      int
	instanceMade bool
	registered   bool
	enabled      bool
	ignoredHits  int
	pending      []byte
	readBuf      [16 * 1024]byte
}

func (u *uprobe) instanceDir() string { return filepath.Join(u.tracefs, "instances", u.event) }
func (u *uprobe) eventDir() string {
	return filepath.Join(u.instanceDir(), "events", u.group, u.event)
}

func (u *uprobe) createInstance() error {
	// Making the directory creates a private trace buffer; capture events are
	// read only from it, never from the shared global trace_pipe.
	if err := os.Mkdir(u.instanceDir(), 0o700); err != nil {
		return fmt.Errorf("Cannot create tracefs capture instance: %w", err)
	}
	u.instanceMade = true
	return nil
}

func (u *uprobe) register(definition string) error {
	if err := appendTracefs(filepath.Join(u.tracefs, "uprobe_events"), definition); err != nil {
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EPERM) {
			return fmt.Errorf(
				"Kernel denied uprobe registration: %w\nRun through sudo from the desktop user and ensure the kernel has CONFIG_UPROBE_EVENTS.", err)
		}
		return fmt.Errorf("Cannot register account-material uprobe: %w", err)
	}
	u.registered = true
	return nil
}

// scopeToProcessTree confines the instance to all existing tasks (threads) of
// the client's matching processes and their future children/threads, so only
// the desktop client's hits are recorded.
//
// In Linux ftrace, set_event_pid filters by kernel task->pid (TID), not TGID,
// and options/event-fork only auto-adds tasks cloned by a TID that is already
// listed. Enabling event-fork first, writing every existing TID from
// /proc/<pid>/task/*, and re-scanning once until no new TIDs appear ensures
// pre-existing worker threads (and threads cloned during setup) are never
// dropped. It is best-effort: if event-fork or set_event_pid cannot be
// configured, the filter is left unset so the binary-inode scope, length
// filter, and storage validation still select the right call.
func (u *uprobe) scopeToProcessTree(identity *processIdentity) int {
	return scopeInstanceToTasks(u.instanceDir(), func() []int {
		return clientTaskIDs(identity)
	})
}

func scopeInstanceToTasks(instanceDir string, fetch func() []int) int {
	if err := writeTracefs(filepath.Join(instanceDir, "options", "event-fork"), "1"); err != nil {
		logx.Debugf("Could not enable event-fork for child tasks; leaving PID filter unset: %v", err)
		return 0
	}
	tids := fetch()
	if len(tids) == 0 {
		return 0
	}
	pidPath := filepath.Join(instanceDir, "set_event_pid")
	if err := writePIDBatches(pidPath, tids, true); err != nil {
		_ = writeTracefs(pidPath, "")
		logx.Debugf("Could not restrict capture to the client task set: %v", err)
		return 0
	}
	written := make(map[int]struct{}, len(tids))
	for _, tid := range tids {
		written[tid] = struct{}{}
	}
	for range uprobeScopeMaxPasses {
		next := fetch()
		var added []int
		for _, tid := range next {
			if _, ok := written[tid]; !ok {
				added = append(added, tid)
			}
		}
		if len(added) == 0 {
			break
		}
		if err := writePIDBatches(pidPath, added, false); err != nil {
			_ = writeTracefs(pidPath, "")
			logx.Debugf("Could not append newly spawned client tasks to PID filter: %v", err)
			return 0
		}
		for _, tid := range added {
			written[tid] = struct{}{}
		}
	}
	return len(written)
}

func writePIDBatches(pidPath string, pids []int, truncateFirst bool) error {
	for i := 0; i < len(pids); i += uprobePIDBatchSize {
		end := min(i+uprobePIDBatchSize, len(pids))
		line := formatPIDBatch(pids[i:end])
		var err error
		if i == 0 && truncateFirst {
			err = writeTracefs(pidPath, line+"\n")
		} else {
			err = appendTracefs(pidPath, line)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func formatPIDBatch(pids []int) string {
	var b strings.Builder
	for i, pid := range pids {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(strconv.Itoa(pid))
	}
	return b.String()
}

// restrictToMaterialShape asks the kernel to record only hits whose argument
// length is the account-material length, so wrong-shaped calls never reach
// trace_pipe. The read loop re-checks the length regardless.
func (u *uprobe) restrictToMaterialShape() {
	filter := fmt.Sprintf("len == %d", accountMaterialLen)
	if err := writeTracefs(filepath.Join(u.eventDir(), "filter"), filter); err != nil {
		logx.Debugf("Could not set capture length filter: %v", err)
	}
}

func (u *uprobe) openTracePipe() error {
	fd, err := unix.Open(filepath.Join(u.instanceDir(), "trace_pipe"), unix.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("Cannot open capture trace pipe: %w", err)
	}
	u.traceFD = fd
	return nil
}

func (u *uprobe) enable() error {
	if err := writeTracefs(filepath.Join(u.eventDir(), "enable"), "1"); err != nil {
		return fmt.Errorf("Cannot enable account-material uprobe: %w", err)
	}
	u.enabled = true
	return nil
}

// pollHits waits up to waitMs for trace output and returns every complete
// material-shaped hit read so far. Partial lines stay buffered in u.pending.
func (u *uprobe) pollHits(waitMs int) ([]capturedHit, error) {
	if waitMs < 1 {
		waitMs = 1
	}
	fds := []unix.PollFd{{Fd: int32(u.traceFD), Events: unix.POLLIN}}
	if _, err := unix.Poll(fds, waitMs); err != nil {
		if errors.Is(err, syscall.EINTR) {
			return nil, nil
		}
		return nil, fmt.Errorf("Cannot poll capture trace pipe: %w", err)
	}
	if fds[0].Revents&unix.POLLIN == 0 {
		return nil, nil
	}
	for {
		n, err := unix.Read(u.traceFD, u.readBuf[:])
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			if errors.Is(err, syscall.EAGAIN) {
				break
			}
			return nil, fmt.Errorf("Cannot read capture trace pipe: %w", err)
		}
		if n == 0 {
			break
		}
		u.pending = append(u.pending, u.readBuf[:n]...)
	}
	return u.consumeHits(), nil
}

// consumeHits parses every complete line in pending and returns material-shaped
// hits, counting other lengths as ignored.
func (u *uprobe) consumeHits() []capturedHit {
	var hits []capturedHit
	data := u.pending
	for {
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			break
		}
		line := string(data[:idx])
		data = data[idx+1:]
		hit, ok := parseTraceLine(line)
		if !ok {
			continue
		}
		if hit.length != accountMaterialLen {
			u.ignoredHits++
			continue
		}
		hits = append(hits, hit)
	}
	copy(u.pending, data)
	u.pending = u.pending[:len(data)]
	return hits
}

// close releases every kernel resource this capture created, in reverse order.
// It is safe to call at any state and never leaves a uprobe registered.
func (u *uprobe) close() {
	if u.traceFD >= 0 {
		unix.Close(u.traceFD)
		u.traceFD = -1
	}
	if u.enabled {
		if err := writeTracefs(filepath.Join(u.eventDir(), "enable"), "0"); err != nil {
			logx.Debugf("Could not disable capture uprobe: %v", err)
		}
		u.enabled = false
	}
	if u.registered {
		if err := appendTracefs(filepath.Join(u.tracefs, "uprobe_events"), fmt.Sprintf("-:%s/%s", u.group, u.event)); err != nil {
			logx.Debugf("Could not remove capture uprobe definition: %v", err)
		}
		u.registered = false
	}
	if u.instanceMade {
		if err := os.Remove(u.instanceDir()); err != nil {
			logx.Debugf("Could not remove tracefs capture instance: %v", err)
		}
		u.instanceMade = false
	}
}

// verifyOnDiskCode confirms the bytes at the hook offset still match the
// fingerprint findHook decoded, so a binary swapped between locating the hook
// and registering the probe is rejected. The process inode is pinned
// separately by processIdentity.verify.
func verifyOnDiskCode(target *uprobeTarget) error {
	f, err := os.Open(target.identity.procExePath())
	if err != nil {
		return fmt.Errorf("Cannot open desktop client executable: %w", err)
	}
	defer f.Close()
	got := make([]byte, hookFingerprintLen)
	if _, err := f.ReadAt(got, int64(target.fileOffset)); err != nil {
		return fmt.Errorf("Cannot read desktop client code at the hook: %w", err)
	}
	for i := range got {
		if got[i] != target.codeFingerprint[i] {
			return fmt.Errorf("Desktop client code at the hook changed; retry.")
		}
	}
	return nil
}

// findTracefs returns the first tracefs mount whose uprobe_events control file
// can be opened for writing.
func findTracefs() (string, error) {
	for _, root := range tracefsCandidates {
		if fd, err := unix.Open(filepath.Join(root, "uprobe_events"), unix.O_WRONLY|unix.O_APPEND, 0); err == nil {
			unix.Close(fd)
			return root, nil
		}
	}
	return "", fmt.Errorf(
		"Cannot access kernel tracefs (uprobe_events) under %s.\n"+
			"Mount it with `sudo mount -t tracefs tracefs /sys/kernel/tracing` and ensure the kernel has CONFIG_UPROBE_EVENTS; run tg through sudo.",
		strings.Join(tracefsCandidates, " or "))
}

// clientTaskIDs lists all task IDs (process leaders and worker threads) across
// non-zombie processes owned by identity.uid whose executable is the same
// inode as the pinned client.
func clientTaskIDs(identity *processIdentity) []int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var tids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		var st syscall.Stat_t
		if syscall.Stat(fmt.Sprintf("/proc/%d/exe", pid), &st) != nil {
			continue
		}
		if uint64(st.Ino) != identity.executableInode || uint64(st.Dev) != identity.executableDev {
			continue
		}
		proc, err := procfs.ReadProcess(pid)
		if err != nil || proc.UID != identity.uid || proc.State == "Z" {
			continue
		}
		tids = append(tids, readTaskIDs("/proc", pid)...)
	}
	slices.Sort(tids)
	return slices.Compact(tids)
}

func readTaskIDs(procRoot string, pid int) []int {
	tids := []int{pid}
	entries, err := os.ReadDir(filepath.Join(procRoot, strconv.Itoa(pid), "task"))
	if err != nil {
		return tids
	}
	for _, entry := range entries {
		tid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		tids = append(tids, tid)
	}
	return tids
}

// writeTracefs writes content to a tracefs control file, truncating it.
func writeTracefs(path, content string) error {
	return writeTracefsFile(path, os.O_WRONLY|os.O_TRUNC, content)
}

// appendTracefs appends a line to a tracefs control file, used for the
// append-only uprobe_events definition list.
func appendTracefs(path, content string) error {
	return writeTracefsFile(path, os.O_WRONLY|os.O_APPEND, content+"\n")
}

func writeTracefsFile(path string, flags int, content string) error {
	f, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(content)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}
