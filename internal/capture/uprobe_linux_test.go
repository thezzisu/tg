//go:build linux

package capture

import (
	"bytes"
	"debug/elf"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/thezzisu/tg/v2/internal/keys"
)

func testMaterial(seed byte) [capturedMaterialLen]byte {
	var b [capturedMaterialLen]byte
	for i := range b {
		b[i] = seed + byte(i)
	}
	return b
}

func TestParseUprobeHelperArgs(t *testing.T) {
	uid, timeout, debug, err := parseUprobeHelperArgs([]string{"--uid", "1000"})
	if err != nil || uid != 1000 || timeout != DefaultTimeout(MethodLogin) || debug {
		t.Fatalf("default timeout parse = (%d, %d, %v, %v)", uid, timeout, debug, err)
	}
	uid, timeout, debug, err = parseUprobeHelperArgs([]string{"--uid", "1001", "--timeout", "45", "--debug"})
	if err != nil || uid != 1001 || timeout != 45 || !debug {
		t.Fatalf("explicit timeout+debug parse = (%d, %d, %v, %v)", uid, timeout, debug, err)
	}
	for _, bad := range [][]string{
		nil,
		{"--uid"},
		{"--uid", "0"},
		{"--uid", "abc"},
		{"--uid", "1000", "--timeout"},
		{"--uid", "1000", "--timeout", "0"},
		{"--uid", "1000", "--bogus"},
	} {
		if _, _, _, err := parseUprobeHelperArgs(bad); err == nil {
			t.Fatalf("parseUprobeHelperArgs(%v) succeeded, want error", bad)
		}
	}
}

func TestUprobeHelperIPCRoundTrip(t *testing.T) {
	helperOutR, helperOutW := io.Pipe()
	helperInR, helperInW := io.Pipe()

	candReject := testMaterial(0x10)
	candErr := testMaterial(0x20)
	candAccept := testMaterial(0x30)

	errCh := make(chan error, 1)
	go func() {
		defer helperOutW.Close()
		ok, err := askValidateOver(helperInR, helperOutW, &candReject)
		if err != nil || ok {
			errCh <- errors.New("expected reject=false")
			return
		}
		ok, err = askValidateOver(helperInR, helperOutW, &candErr)
		if err != nil || ok {
			errCh <- errors.New("expected error reply as false")
			return
		}
		ok, err = askValidateOver(helperInR, helperOutW, &candAccept)
		if err != nil || !ok {
			errCh <- errors.New("expected accept=true")
			return
		}
		mat := keys.MaterialFromBytes(candAccept)
		defer mat.Wipe()
		errCh <- emitUprobeResult(helperOutW, mat)
	}()

	got, err := serveUprobeHelper(helperOutR, helperInW, func(c *[capturedMaterialLen]byte) (bool, error) {
		switch *c {
		case candAccept:
			return true, nil
		case candErr:
			return false, errors.New("transient validation error")
		default:
			return false, nil
		}
	})
	_ = helperInW.Close()
	_ = helperOutR.Close()
	_ = helperInR.Close()

	if helperErr := <-errCh; helperErr != nil {
		t.Fatalf("helper side error: %v", helperErr)
	}
	if err != nil {
		t.Fatalf("serveUprobeHelper error: %v", err)
	}
	if got == nil {
		t.Fatal("serveUprobeHelper returned nil material")
	}
	defer got.Wipe()
	if *got.Bytes() != candAccept {
		t.Fatalf("got material %x, want %x", *got.Bytes(), candAccept)
	}
}

func TestServeUprobeHelperErrorsAndEOF(t *testing.T) {
	// Clean EOF with no frames returns (nil, nil) so caller inspects child exit status.
	mat, err := serveUprobeHelper(bytes.NewReader(nil), io.Discard, nil)
	if err != nil || mat != nil {
		t.Fatalf("empty stream = (%v, %v), want (nil, nil)", mat, err)
	}
	// Unknown tag must fail.
	if _, err := serveUprobeHelper(bytes.NewReader([]byte{99}), io.Discard, nil); err == nil {
		t.Fatal("invalid frame tag must fail")
	}
	// Truncated payload must fail.
	if _, err := serveUprobeHelper(bytes.NewReader([]byte{uprobeFrameResult, 1, 2, 3}), io.Discard, nil); err == nil {
		t.Fatal("truncated frame payload must fail")
	}
}

func TestCandidateStashDedupeRecheckEvictAndWipe(t *testing.T) {
	now := time.Unix(1000, 0)
	accept := map[[capturedMaterialLen]byte]bool{}
	calls := 0
	s := newCandidateStash(func(c *[capturedMaterialLen]byte) (bool, error) {
		calls++
		return accept[*c], nil
	}, now)

	c1 := testMaterial(1)
	// First sight validated and stashed.
	if mat, err := s.accept(c1); err != nil || mat != nil {
		t.Fatalf("accept(c1) = (%v, %v)", mat, err)
	}
	if calls != 1 {
		t.Fatalf("validate calls = %d, want 1", calls)
	}
	// Duplicate is skipped without calling validate again.
	if mat, err := s.accept(c1); err != nil || mat != nil {
		t.Fatalf("duplicate accept(c1) = (%v, %v)", mat, err)
	}
	if calls != 1 {
		t.Fatalf("duplicate invoked validate: calls = %d", calls)
	}

	// Fill past uprobeStashLimit; oldest entry is evicted.
	for i := byte(2); i <= byte(uprobeStashLimit+2); i++ {
		if mat, err := s.accept(testMaterial(i)); err != nil || mat != nil {
			t.Fatalf("accept(%d) = (%v, %v)", i, mat, err)
		}
	}
	if len(s.stashed) != uprobeStashLimit {
		t.Fatalf("stashed len = %d, want %d", len(s.stashed), uprobeStashLimit)
	}
	newest := testMaterial(byte(uprobeStashLimit + 2))
	if fb := s.fallback(); fb == nil || *fb.Bytes() != newest {
		t.Fatal("fallback must return the newest stashed candidate")
	}

	// Recheck is throttled before uprobeStashRecheck elapses.
	accept[newest] = true
	if mat, err := s.recheck(now.Add(uprobeStashRecheck / 2)); err != nil || mat != nil {
		t.Fatalf("early recheck = (%v, %v), want (nil, nil)", mat, err)
	}
	// After the interval, newest candidate matches first.
	mat, err := s.recheck(now.Add(uprobeStashRecheck))
	if err != nil || mat == nil || *mat.Bytes() != newest {
		t.Fatalf("recheck after interval = (%v, %v)", mat, err)
	}
	mat.Wipe()

	s.wipe()
	if len(s.stashed) != 0 || len(s.seen) != 0 {
		t.Fatalf("wipe left stashed=%d seen=%d", len(s.stashed), len(s.seen))
	}
}

func TestCandidateStashNilValidatorAcceptsImmediately(t *testing.T) {
	s := newCandidateStash(nil, time.Now())
	want := testMaterial(0x77)
	mat, err := s.accept(want)
	if err != nil || mat == nil || *mat.Bytes() != want {
		t.Fatalf("nil validator accept = (%v, %v)", mat, err)
	}
	mat.Wipe()
}

func TestRemainingPollMs(t *testing.T) {
	if ms, ok := remainingPollMs(time.Time{}, 200); !ok || ms != 200 {
		t.Fatalf("zero deadline = (%d, %v), want (200, true)", ms, ok)
	}
	if ms, ok := remainingPollMs(time.Now().Add(-time.Second), 200); ok || ms != 0 {
		t.Fatalf("past deadline = (%d, %v), want (0, false)", ms, ok)
	}
	if ms, ok := remainingPollMs(time.Now().Add(time.Minute), 200); !ok || ms != 200 {
		t.Fatalf("far deadline = (%d, %v), want (200, true)", ms, ok)
	}
	if ms, ok := remainingPollMs(time.Now().Add(50*time.Millisecond), 200); !ok || ms < 1 || ms > 52 {
		t.Fatalf("near deadline = (%d, %v), want in [1, 52]", ms, ok)
	}
}

func TestUprobeConsumeHitsBuffersPartialLines(t *testing.T) {
	u := &uprobe{}
	chunk1 := "# header\napp-1 [0] .... 1.0: m: (0x1) w0=0x1 w1=0x2 w2=0x3 w3=0x4 len=0x10\napp-1 [0] .... 2.0: m: (0x1) w0=0xaa "
	u.pending = append(u.pending, chunk1...)
	if hits := u.consumeHits(); len(hits) != 0 {
		t.Fatalf("chunk1 hits = %d, want 0", len(hits))
	}
	if u.ignoredHits != 1 {
		t.Fatalf("ignoredHits = %d, want 1", u.ignoredHits)
	}

	chunk2 := "w1=0xbb w2=0xcc w3=0xdd len=0x20\npartial"
	u.pending = append(u.pending, chunk2...)
	hits := u.consumeHits()
	if len(hits) != 1 || hits[0].words[0] != 0xaa || hits[0].words[3] != 0xdd {
		t.Fatalf("chunk2 hits = %+v", hits)
	}
	if string(u.pending) != "partial" {
		t.Fatalf("pending remainder = %q, want %q", string(u.pending), "partial")
	}
}

func TestElfFileOffsetForVAOnSelfBinary(t *testing.T) {
	file, err := os.Open("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	f, err := elf.NewFile(file)
	if err != nil {
		t.Fatal(err)
	}
	text := f.Section(".text")
	if text == nil || text.Size < hookFingerprintLen {
		t.Fatal("missing .text section in test binary")
	}
	off, err := elfFileOffsetForVA(f, text.Addr)
	if err != nil {
		t.Fatal(err)
	}
	if off != text.Offset {
		t.Fatalf("elfFileOffsetForVA(.text) = %#x, want %#x", off, text.Offset)
	}
}

func TestClientTaskIDsIncludesWorkerThreadsAndFiltersUID(t *testing.T) {
	tidCh := make(chan int, 1)
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		tidCh <- unix.Gettid()
		<-done
	}()
	defer close(done)

	workerTID := <-tidCh
	id, err := captureIdentity(os.Getpid(), uint32(os.Getuid()))
	if err != nil {
		t.Fatal(err)
	}

	tids := clientTaskIDs(id)
	if !slices.Contains(tids, os.Getpid()) {
		t.Fatalf("clientTaskIDs missing process leader %d: %v", os.Getpid(), tids)
	}
	if !slices.Contains(tids, workerTID) {
		t.Fatalf("clientTaskIDs missing worker thread TID %d: %v", workerTID, tids)
	}
	if !slices.IsSorted(tids) {
		t.Fatalf("clientTaskIDs not sorted: %v", tids)
	}
	for i := 1; i < len(tids); i++ {
		if tids[i] == tids[i-1] {
			t.Fatalf("clientTaskIDs contains duplicate %d: %v", tids[i], tids)
		}
	}

	otherUID := *id
	otherUID.uid++
	if got := clientTaskIDs(&otherUID); len(got) != 0 {
		t.Fatalf("clientTaskIDs with mismatched uid = %v, want empty", got)
	}
}

func TestReadTaskIDs(t *testing.T) {
	procRoot := t.TempDir()
	taskDir := filepath.Join(procRoot, "42", "task")
	for _, name := range []string{"42", "43", "99", "not-a-tid"} {
		if err := os.MkdirAll(filepath.Join(taskDir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got := readTaskIDs(procRoot, 42)
	slices.Sort(got)
	got = slices.Compact(got)
	want := []int{42, 43, 99}
	if !slices.Equal(got, want) {
		t.Fatalf("readTaskIDs = %v, want %v", got, want)
	}
	// Missing task directory falls back to the process leader pid.
	if fallback := readTaskIDs(procRoot, 77); !slices.Equal(fallback, []int{77}) {
		t.Fatalf("missing task dir fallback = %v, want [77]", fallback)
	}
}

func TestScopeInstanceToTasksEnablesEventForkFirstAndConverges(t *testing.T) {
	inst := t.TempDir()
	if err := os.MkdirAll(filepath.Join(inst, "options"), 0o755); err != nil {
		t.Fatal(err)
	}
	forkPath := filepath.Join(inst, "options", "event-fork")
	pidPath := filepath.Join(inst, "set_event_pid")
	if err := os.WriteFile(forkPath, []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pidPath, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}

	// More than one batch initially, plus two newly spawned threads on the second scan.
	initial := make([]int, uprobePIDBatchSize+5)
	for i := range initial {
		initial[i] = 1000 + i
	}
	afterSpawn := append(slices.Clone(initial), 2001, 2002)

	calls := 0
	count := scopeInstanceToTasks(inst, func() []int {
		calls++
		// event-fork must already be enabled before the first task scan.
		if calls == 1 {
			b, err := os.ReadFile(forkPath)
			if err != nil || string(b) != "1" {
				t.Errorf("options/event-fork before first scan = %q, err=%v; want \"1\"", string(b), err)
			}
			return initial
		}
		return afterSpawn
	})

	if count != len(afterSpawn) {
		t.Fatalf("scoped task count = %d, want %d", count, len(afterSpawn))
	}
	if calls != 3 {
		t.Fatalf("fetch calls = %d, want 3 (initial + spawn pass + fixed-point check)", calls)
	}

	raw, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "stale") {
		t.Fatalf("set_event_pid retained stale content: %q", string(raw))
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if strings.HasSuffix(line, " ") {
			t.Fatalf("set_event_pid line has trailing space before newline: %q", line)
		}
	}
	var parsed []int
	for _, f := range strings.Fields(string(raw)) {
		v, err := strconv.Atoi(f)
		if err != nil {
			t.Fatalf("non-integer token %q in set_event_pid", f)
		}
		parsed = append(parsed, v)
	}
	if !slices.Equal(parsed, afterSpawn) {
		t.Fatalf("set_event_pid tokens = %v, want %v", parsed, afterSpawn)
	}
}

func TestScopeInstanceToTasksSkipsPIDFilterWithoutEventFork(t *testing.T) {
	inst := t.TempDir()
	pidPath := filepath.Join(inst, "set_event_pid")
	if err := os.WriteFile(pidPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// options/event-fork does not exist, so set_event_pid must remain untouched.
	fetched := false
	count := scopeInstanceToTasks(inst, func() []int {
		fetched = true
		return []int{100, 101}
	})
	if count != 0 || fetched {
		t.Fatalf("without event-fork: count=%d fetched=%v, want 0, false", count, fetched)
	}
	raw, err := os.ReadFile(pidPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != 0 {
		t.Fatalf("set_event_pid was written despite missing event-fork: %q", string(raw))
	}
}
