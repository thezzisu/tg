package store

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thezzisu/tg/v2/internal/sqlcipher"
)

func openRW(t *testing.T, path string) *sqlcipher.Conn {
	t.Helper()
	c, err := sqlcipher.Open(path, sqlcipher.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func exec(t *testing.T, c *sqlcipher.Conn, sql string) {
	t.Helper()
	if err := c.Exec(sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// newWALDB creates a plaintext WAL database with a committed WAL frame.
func newWALDB(t *testing.T) (string, *sqlcipher.Conn) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "live.db")
	c := openRW(t, path)
	exec(t, c, "PRAGMA page_size=4096")
	exec(t, c, "PRAGMA journal_mode=WAL")
	exec(t, c, "PRAGMA wal_autocheckpoint=0")
	exec(t, c, "CREATE TABLE msg(id INTEGER PRIMARY KEY, body BLOB)")
	exec(t, c, "CREATE TABLE meta(n INTEGER)")
	exec(t, c, "INSERT INTO meta VALUES (0)")
	return path, c
}

func TestValidWALHeader(t *testing.T) {
	path, _ := newWALDB(t)
	w, err := readWALState(path + "-wal")
	if err != nil || w.header == nil {
		t.Fatalf("WAL state = %+v, %v; want a header", w, err)
	}
	if !validWALHeader(w.header) {
		t.Fatal("SQLite's own WAL header rejected")
	}
	for _, off := range []int{0, 4, 8, 12, 16, 20, 24, 28} {
		h := append([]byte(nil), w.header...)
		h[off+3] ^= 1
		if validWALHeader(h) {
			t.Errorf("header with byte %d flipped accepted", off+3)
		}
	}
}

func TestReadWALState(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, n int) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, make([]byte, n), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, tc := range []struct {
		path string
		want walState
	}{
		{filepath.Join(dir, "missing"), walState{}},
		{write("empty", 0), walState{exists: true}},
		{write("short", 7), walState{exists: true, short: true}},
		{write("full", 4096), walState{exists: true, header: make([]byte, walHeaderSize)}},
	} {
		got, err := readWALState(tc.path)
		if err != nil || !got.equal(tc.want) {
			t.Errorf("%s: got %+v, %v; want %+v", filepath.Base(tc.path), got, err, tc.want)
		}
	}
}

func checkClone(t *testing.T, clone string, wantN int64) {
	t.Helper()
	c, err := sqlcipher.Open(clone, sqlcipher.OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var check string
	if _, err := c.QueryRow("PRAGMA quick_check", nil, func(s *sqlcipher.Stmt) error {
		check = s.ColumnText(0)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if check != "ok" {
		t.Fatalf("quick_check: %s", check)
	}
	var gotN int64
	if _, err := c.QueryRow("SELECT n FROM meta", nil, func(s *sqlcipher.Stmt) error {
		gotN = s.ColumnInt64(0)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if gotN != wantN {
		t.Fatalf("meta.n = %d, want %d", gotN, wantN)
	}
}

// TestSnapshotRetriesWhenWALRestartsMidCopy deterministically triggers a WAL
// restart between copying the main database file and copying its -wal file,
// verifying that snapshotDatabase rejects the mismatched generation, retries,
// and returns a consistent committed state. It also verifies that persistent
// WAL restarts fail cleanly after snapshotAttempts.
func TestSnapshotRetriesWhenWALRestartsMidCopy(t *testing.T) {
	live, w := newWALDB(t)
	pad := strings.Repeat("x", 1024)
	exec(t, w, fmt.Sprintf("BEGIN; INSERT INTO msg(id, body) VALUES (1, '%s'); UPDATE meta SET n=1; COMMIT", pad))

	var mainCopies int
	restartingCopy := func(src, dst string) error {
		if err := copySnapshotFile(src, dst); err != nil {
			return err
		}
		if src == live {
			mainCopies++
			if mainCopies == 1 {
				// Simulate the client checkpointing and restarting the WAL
				// generation right after main was copied and before -wal is copied.
				exec(t, w, "PRAGMA wal_checkpoint(RESTART)")
				exec(t, w, fmt.Sprintf("BEGIN; INSERT INTO msg(id, body) VALUES (2, '%s'); UPDATE meta SET n=2; COMMIT", pad))
			}
		}
		return nil
	}

	target := filepath.Join(t.TempDir(), "retry", "live.db")
	clone, err := snapshotDatabase(live, target, "live.db", restartingCopy)
	if err != nil {
		t.Fatal(err)
	}
	if mainCopies != 2 {
		t.Fatalf("mainCopies = %d, want 2 (1 rejected generation + 1 clean retry)", mainCopies)
	}
	checkClone(t, clone, 2)

	// Persistent WAL restarts on every attempt must give up cleanly.
	step := 10
	alwaysRestartCopy := func(src, dst string) error {
		if err := copySnapshotFile(src, dst); err != nil {
			return err
		}
		if src == live {
			step++
			exec(t, w, "PRAGMA wal_checkpoint(RESTART)")
			exec(t, w, fmt.Sprintf("BEGIN; INSERT INTO msg(id, body) VALUES (%d, '%s'); UPDATE meta SET n=%d; COMMIT", step, pad, step))
		}
		return nil
	}
	failTarget := filepath.Join(t.TempDir(), "giveup", "live.db")
	if _, err := snapshotDatabase(live, failTarget, "live.db", alwaysRestartCopy); err == nil || !strings.Contains(err.Error(), "Cannot take a consistent snapshot") {
		t.Fatalf("expected consistent-snapshot exhaustion error, got %v", err)
	}
}

func TestSweepSnapshotDirs(t *testing.T) {
	tmp := t.TempDir()
	now := time.Now()
	old := now.Add(-2 * staleSnapshotAge)
	mk := func(name string, lock bool, mtime time.Time) string {
		dir := filepath.Join(tmp, name)
		if err := os.MkdirAll(filepath.Join(dir, "message"), 0o700); err != nil {
			t.Fatal(err)
		}
		if lock {
			if err := os.WriteFile(filepath.Join(dir, snapshotLock), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Chtimes(dir, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	abandoned := mk(snapshotPrefix+"abandoned", true, old)
	legacy := mk(snapshotPrefix+"legacy", false, old)
	young := mk(snapshotPrefix+"young", false, now)
	running := mk(snapshotPrefix+"running", true, old)
	other := mk("unrelated-old", false, old)

	held, err := os.OpenFile(filepath.Join(running, snapshotLock), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := lockSnapshotFile(held); err != nil {
		t.Fatal(err)
	}

	sweepSnapshotDirs(tmp, now)
	for dir, want := range map[string]bool{abandoned: false, legacy: false, young: true, running: true, other: true} {
		_, err := os.Stat(dir)
		if got := err == nil; got != want {
			t.Errorf("%s exists = %v, want %v", filepath.Base(dir), got, want)
		}
	}
}

// TestCopiedWAL opens a private copy and verifies a row committed only to the WAL.
func TestCopiedWAL(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a b#%\u4e2d")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "live.db")
	w := openRW(t, path)
	exec(t, w, "PRAGMA journal_mode=WAL")
	exec(t, w, "PRAGMA wal_autocheckpoint=0")
	exec(t, w, "CREATE TABLE meta(n INTEGER)")
	exec(t, w, "INSERT INTO meta VALUES (42)")

	copyPath, err := snapshotDatabase(path, filepath.Join(t.TempDir(), "a b#%\u4e2d", "copy.db"), "live.db", copySnapshotFile)
	if err != nil {
		t.Fatal(err)
	}
	r, err := sqlcipher.Open(copyPath, sqlcipher.OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var n int64
	if _, err := r.QueryRow("SELECT n FROM meta", nil, func(s *sqlcipher.Stmt) error {
		n = s.ColumnInt64(0)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n != 42 {
		t.Fatalf("read %d from the WAL-only row, want 42", n)
	}
}
