//go:build linux

package procfs

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func makeStatLine(pid int, comm, state string, ppid int, start uint64) string {
	tail := []string{state, fmt.Sprint(ppid)}
	for i := 5; i <= 21; i++ {
		tail = append(tail, fmt.Sprint(i))
	}
	tail = append(tail, fmt.Sprint(start))
	stat := fmt.Sprintf("%d (%s)", pid, comm)
	for _, f := range tail {
		stat += " " + f
	}
	return stat
}

func TestParseProcStatHandlesSpacesAndParensInCommand(t *testing.T) {
	stat := makeStatLine(123, "desktop (main)", "S", 42, 987654)
	ppid, start, state, err := parseProcStat(stat)
	if err != nil {
		t.Fatal(err)
	}
	if ppid != 42 || start != 987654 || state != "S" {
		t.Fatalf("parseProcStat = (%d, %d, %q), want (42, 987654, %q)", ppid, start, state, "S")
	}
}

func TestParseProcStatRejectsMalformed(t *testing.T) {
	for _, stat := range []string{
		"123 no-parens S 1",
		"123 (app) S",
		"123 (app) S bad 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21 22",
		"123 (app) S 1 5 6",
		makeStatLine(123, "app", "S", 1, 0)[:len("123 (app) S 1 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20 21")] + " bad",
	} {
		if _, _, _, err := parseProcStat(stat); err == nil {
			t.Fatalf("parseProcStat(%q) succeeded, want error", stat)
		}
	}
}

func TestParseStatusUIDUsesRealUID(t *testing.T) {
	uid, ok := parseStatusUID("Name:\tapp\nUid:\t1000\t2000\t2000\t2000\n")
	if !ok || uid != 1000 {
		t.Fatalf("parseStatusUID = (%d, %v), want (1000, true)", uid, ok)
	}
	if _, ok := parseStatusUID("Name:\tapp\n"); ok {
		t.Fatal("missing Uid line must fail")
	}
}

func TestSelectRoots(t *testing.T) {
	if got := selectRoots(nil); got != nil {
		t.Fatalf("selectRoots(nil) = %v, want nil", got)
	}

	// Parent + child + grandchild -> single root.
	tree := []Process{
		{PID: 30, PPID: 20, StartTimeTicks: 300},
		{PID: 10, PPID: 1, StartTimeTicks: 100},
		{PID: 20, PPID: 10, StartTimeTicks: 200},
	}
	got := selectRoots(tree)
	if len(got) != 1 || got[0].PID != 10 {
		t.Fatalf("tree roots = %+v, want [PID 10]", got)
	}

	// Independent roots sorted by StartTimeTicks, then PID.
	multi := []Process{
		{PID: 50, PPID: 1, StartTimeTicks: 200},
		{PID: 40, PPID: 1, StartTimeTicks: 100},
		{PID: 30, PPID: 1, StartTimeTicks: 100},
	}
	got = selectRoots(multi)
	if len(got) != 3 || got[0].PID != 30 || got[1].PID != 40 || got[2].PID != 50 {
		t.Fatalf("multi roots = %+v, want PIDs [30 40 50]", got)
	}

	// Degenerate cycle falls back to all candidates instead of empty.
	cycle := []Process{
		{PID: 10, PPID: 20, StartTimeTicks: 2},
		{PID: 20, PPID: 10, StartTimeTicks: 1},
	}
	got = selectRoots(cycle)
	if len(got) != 2 || got[0].PID != 20 || got[1].PID != 10 {
		t.Fatalf("cycle roots = %+v, want PIDs [20 10]", got)
	}
}

func writeFakeProc(t *testing.T, root string, pid int, comm string, realUID, effUID uint32, state string, ppid int, start uint64) {
	t.Helper()
	dir := filepath.Join(root, fmt.Sprint(pid))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	status := fmt.Sprintf("Name:\t%s\nState:\t%s\nUid:\t%d\t%d\t%d\t%d\n", comm, state, realUID, effUID, effUID, effUID)
	if err := os.WriteFile(filepath.Join(dir, "status"), []byte(status), 0o644); err != nil {
		t.Fatal(err)
	}
	stat := makeStatLine(pid, comm, state, ppid, start)
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFindRootsInFakeProc(t *testing.T) {
	root := t.TempDir()
	// Non-numeric /proc entry must be skipped.
	if err := os.Mkdir(filepath.Join(root, "self"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Main client + child renderer under UID 1000.
	writeFakeProc(t, root, 100, "client", 1000, 1000, "S", 1, 50)
	writeFakeProc(t, root, 101, "client", 1000, 1000, "S", 100, 60)
	// Zombie client under UID 1000 must be ignored.
	writeFakeProc(t, root, 102, "client", 1000, 1000, "Z", 1, 40)
	// Another user's process (even with effective UID 1000) must be ignored.
	writeFakeProc(t, root, 103, "client", 2000, 1000, "S", 1, 30)
	// Different command name must be ignored.
	writeFakeProc(t, root, 104, "other", 1000, 1000, "S", 1, 20)

	roots, err := findRootsIn(root, "client", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 1 || roots[0].PID != 100 || roots[0].StartTimeTicks != 50 {
		t.Fatalf("roots = %+v, want single PID 100", roots)
	}

	// Add a second independent client instance -> both roots returned.
	writeFakeProc(t, root, 200, "client", 1000, 1000, "S", 1, 25)
	roots, err = findRootsIn(root, "client", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 2 || roots[0].PID != 200 || roots[1].PID != 100 {
		t.Fatalf("roots with duplicate = %+v, want PIDs [200 100]", roots)
	}

	// Unmatched name returns empty without error.
	roots, err = findRootsIn(root, "absent", 1000)
	if err != nil || len(roots) != 0 {
		t.Fatalf("absent roots = (%+v, %v), want (empty, nil)", roots, err)
	}
}

func TestReadProcessSelf(t *testing.T) {
	p, err := ReadProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if p.PID != os.Getpid() || p.UID != uint32(os.Getuid()) || p.State == "Z" || p.StartTimeTicks == 0 {
		t.Fatalf("ReadProcess(self) = %+v", p)
	}
}
