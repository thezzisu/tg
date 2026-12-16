package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thezzisu/tg/v2/internal/paths"
)

func TestExplicitRootSkipsDiscovery(t *testing.T) {
	view := paths.View{Home: t.TempDir(), MapPath: func(string) string {
		t.Fatal("explicit directory triggered automatic discovery")
		return ""
	}}
	dir := t.TempDir()
	if got, _, err := resolveRoot(view, dir, nil); err != nil || got != dir {
		t.Fatalf("explicit root = %q, %v, want %q", got, err, dir)
	}
	if _, _, err := resolveRoot(view, filepath.Join(dir, "missing"), nil); err == nil {
		t.Fatal("missing explicit directory should fail without fallback")
	}
}

func TestDiagnosePreservesPartialResults(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "example.db"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing.db")
	for _, tc := range []struct {
		name, path string
		invalid    bool
	}{
		{"missing", missing, false},
		{"not a file", t.TempDir(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, st, err := Diagnose(paths.View{}, root, tc.path)
			if st != nil || err == nil || d.HasState || (d.StateErr != nil) != tc.invalid {
				t.Fatalf("unexpected state result: %+v, %v", d, err)
			}
			if d.Root != root || d.CatalogErr != nil || len(d.Files) != 1 || d.Files[0].RelPath != "example.db" {
				t.Fatalf("incomplete catalog: %+v", d)
			}
			_, readErr := Discover(paths.View{}, root, tc.path)
			if readErr == nil || readErr.Error() != err.Error() {
				t.Fatalf("read error = %v, diagnostic error = %v", readErr, err)
			}
		})
	}
	d, _, err := Diagnose(paths.View{}, missing, root)
	if d.StateErr == nil || d.Root != "" || err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("source error should take precedence while preserving state error: %+v, %v", d, err)
	}
}
