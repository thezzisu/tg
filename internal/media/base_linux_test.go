//go:build linux

package media

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thezzisu/tg/v2/internal/paths"
)

func TestMediaAccountDiscovery(t *testing.T) {
	home, mapped := t.TempDir(), t.TempDir()
	docs := paths.DocumentsAccountFilesDir(home)
	selected := paths.AccountIDPrefix + "alice"
	other := filepath.Join(docs, paths.AccountIDPrefix+"bob_abcd")
	base := filepath.Join(mapped, selected+"_abcd")
	for _, dir := range []string{filepath.Join(other, "msg"), filepath.Join(other, "db_storage"), filepath.Join(base, "msg")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	reads := 0
	view := paths.View{Home: home, MapPath: func(path string) string {
		if path == docs {
			reads++
			return mapped
		}
		return ""
	}}
	db := filepath.Join(t.TempDir(), selected+"_copy", "v2", "db_storage")
	if got, ok := FindBaseForAccount(view, db, ""); !ok || got != base || reads != 1 {
		t.Fatalf("mapped cache = %q, %v; %d lookups, want %q and one lookup", got, ok, reads, base)
	}
	if got, ok := FindBaseForAccount(view, db, "unrelated"); ok {
		t.Fatalf("substituted another account: %q", got)
	}
	reads = 0
	if got, ok := FindBaseForAccount(view, filepath.Join(other, "db_storage"), ""); !ok || got != other || reads != 0 {
		t.Fatalf("local cache = %q, %v; %d unnecessary lookups", got, ok, reads)
	}
}
