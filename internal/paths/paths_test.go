package paths

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestStorageOrderAndLegacyFallback(t *testing.T) {
	home := t.TempDir()
	legacy := filepath.Join(appSupportDir(home), "v1", "account", "db_storage")
	first, second := filepath.Join(home, "z"), filepath.Join(home, "a")
	firstDB, secondDB := filepath.Join(first, "db_storage"), filepath.Join(second, "v2", "db_storage")
	for _, dir := range []string{legacy, firstDB, secondDB} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// No session file: tied activity keeps discovery order, not lexical order.
	if got, want := storageDirs([]string{first, second, first}, home), []string{firstDB, secondDB}; !slices.Equal(got, want) {
		t.Fatalf("tied order = %q, want %q", got, want)
	}
	if got := storageDirs(nil, home); !slices.Equal(got, []string{legacy}) {
		t.Fatalf("fallback = %q, want [%q]", got, legacy)
	}
}

func TestAccountSubdirsFollowDirectoryLinksOnly(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "linked-account")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink creation is unavailable: %v", err)
		}
		t.Fatal(err)
	}
	if err := os.Symlink(file, filepath.Join(root, "linked-file")); err != nil {
		t.Fatal(err)
	}
	if got := subdirs(root); !slices.Equal(got, []string{link}) {
		t.Fatalf("subdirectories = %q, want [%q]", got, link)
	}
}

func TestEnsurePrivateDirExistingDir(t *testing.T) {
	dir := t.TempDir()
	if err := EnsurePrivateDir(dir); err != nil {
		t.Fatalf("existing dir: %v", err)
	}
}

func TestEnsurePrivateDirCreatesNested(t *testing.T) {
	nested := filepath.Join(t.TempDir(), "a", "b", "c")
	if err := EnsurePrivateDir(nested); err != nil {
		t.Fatalf("nested create: %v", err)
	}
	st, err := os.Stat(nested)
	if err != nil || !st.IsDir() {
		t.Fatalf("nested not a dir: %v", err)
	}
}

// A symlink to a directory must be accepted: Mkdir fails with ErrExist, and the
// path resolves to a directory. This is the /tmp -> /private/tmp case that a
// Lstat-only check wrongly rejected.
func TestEnsurePrivateDirSymlinkToDir(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "real")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink creation is unavailable for this Windows account: %v", err)
		}
		t.Fatal(err)
	}
	if err := EnsurePrivateDir(link); err != nil {
		t.Fatalf("symlink to dir must be accepted: %v", err)
	}
}

// A symlink to a non-directory (or a plain file) must be rejected.
func TestEnsurePrivateDirRejectsFile(t *testing.T) {
	base := t.TempDir()
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EnsurePrivateDir(file); err == nil {
		t.Fatal("an existing file must not be accepted as a private dir")
	}
}
