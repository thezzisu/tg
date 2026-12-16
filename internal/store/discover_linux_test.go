//go:build linux

package store

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thezzisu/tg/v2/internal/paths"
)

func TestResolveRootUsesMappedStorage(t *testing.T) {
	home, backing := t.TempDir(), t.TempDir()
	dir := filepath.Join(backing, "account", "db_storage")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	view := paths.View{Home: home, MapPath: func(path string) string {
		if path == paths.DocumentsAccountFilesDir(home) {
			return backing
		}
		return ""
	}}
	if got, _, err := resolveRoot(view, "", nil); err != nil || got != dir {
		t.Fatalf("mapped root = %q, %v, want %q", got, err, dir)
	}
}
