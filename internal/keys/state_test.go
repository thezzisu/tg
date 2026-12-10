package keys

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func writeStorage(t *testing.T, salt [16]byte) string {
	t.Helper()
	dir := t.TempDir()
	sessionDir := filepath.Join(dir, "session")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessionDir, "session.db"), fixturePage(salt), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestStateLoadAbsentIsNil(t *testing.T) {
	st, err := LoadState(filepath.Join(t.TempDir(), "state.db"))
	if err != nil || st != nil {
		t.Fatalf("absent state = (%v, %v), want (nil, nil)", st, err)
	}
}

func TestStateMultiAccountRoundTripAndMerge(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "tg", "state.db")
	dirA := filepath.Join(t.TempDir(), "A", "db_storage")
	dirB := filepath.Join(t.TempDir(), "B", "db_storage")

	matA := *testMaterial()
	matB := matA
	matB[0] ^= 0xaa

	kmA := KeyMap{"contact/contact.db": {Salt: [16]byte{1}, Key: knownKeyBytes()}}
	kmB := KeyMap{"contact/contact.db": {Salt: [16]byte{2}, Key: knownKeyBytes()}}

	if err := SaveAccount(dbPath, dirA, &matA, kmA, 100); err != nil {
		t.Fatal(err)
	}
	if err := SaveAccount(dbPath, dirB, &matB, kmB, 200); err != nil {
		t.Fatal(err)
	}

	// Ensure DELETE journal mode left no lingering -wal or -shm files.
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(dbPath + suffix); err == nil {
			t.Fatalf("unexpected %s file alongside state.db", suffix)
		}
	}

	st, err := LoadState(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Wipe()

	if st.TotalKeys() != 2 || len(st.Accounts()) != 2 {
		t.Fatalf("accounts=%v totalKeys=%d", st.Accounts(), st.TotalKeys())
	}
	cached := st.CachedAccounts()
	if len(cached) != 2 || cached[0].Material != matB || cached[1].Material != matA {
		t.Fatalf("cached accounts order mismatch: %+v", cached)
	}
	if got, ok := st.Resolve(dirA); !ok || got["contact/contact.db"].Salt != ([16]byte{1}) {
		t.Fatalf("resolve A = %v, %+v", ok, got)
	}
	if got, ok := st.Resolve(dirB); !ok || got["contact/contact.db"].Salt != ([16]byte{2}) {
		t.Fatalf("resolve B = %v, %+v", ok, got)
	}

	// Content-based fallback resolves a moved storage tree when keys verify.
	moved := writeStorage(t, testSalt())
	oldLabel := filepath.Join(t.TempDir(), "old", "db_storage")
	realKM := KeyMap{"session/session.db": {Salt: testSalt(), Key: knownKeyBytes()}}
	if err := SaveAccount(dbPath, oldLabel, &matA, realKM, 300); err != nil {
		t.Fatal(err)
	}
	reloaded, err := LoadState(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reloaded.Wipe()
	if _, ok := reloaded.Resolve(moved); !ok {
		t.Fatal("content-matched fallback failed for moved db_storage")
	}

	// Saving under the moved path deduplicates the stale oldLabel bucket.
	if err := SaveAccount(dbPath, moved, nil, realKM, 301); err != nil {
		t.Fatal(err)
	}
	deduped, err := LoadState(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer deduped.Wipe()
	if len(deduped.Accounts()) != 3 {
		t.Fatalf("expected 3 distinct accounts after relabel, got %v", deduped.Accounts())
	}
}

func TestStateRejectsPublicPermissionsAndCorruptFile(t *testing.T) {
	dir := t.TempDir()
	corrupt := filepath.Join(dir, "bad.db")
	if err := os.WriteFile(corrupt, []byte("not sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadState(corrupt); err == nil {
		t.Fatal("corrupt state.db must error")
	}

	if runtime.GOOS != "windows" {
		pub := filepath.Join(dir, "public.db")
		if err := SaveAccount(pub, dir, nil, KeyMap{}, 1); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(pub, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadState(pub); err == nil {
			t.Fatal("world-readable state.db must be rejected")
		}
	}
}
