package export

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/thezzisu/tg/v2/internal/paths"
)

func TestFileSafeID(t *testing.T) {
	for id, want := range map[string]bool{
		"0123456789abcdef0123456789abcdef": true,
		"a-b_c.d":                          true,
		".hidden":                          false,
		"../x":                             false,
		"https://cdn/x":                    false,
		"\u4e2d\u6587":                     false,
		string(make([]byte, 129)):          false,
	} {
		if got := fileSafeID(id); got != want {
			t.Errorf("fileSafeID(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestFileIdentifierFallbacks(t *testing.T) {
	for _, c := range []struct{ body, want string }{
		{"<msg><appmsg><title>report.pdf</title><type>6</type></appmsg></msg>", "report.pdf"},
		{"<msg><appmsg><title> </title><type>6</type></appmsg></msg>", ""},
		{"  /tmp/dir/notes.txt ", "notes.txt"},
		{"name-only", "name-only"},
		{"/trailing/", ""},
	} {
		if got := fileIdentifier(message{rawBody: c.body}); got != c.want {
			t.Errorf("fileIdentifier(%q) = %q, want %q", c.body, got, c.want)
		}
	}
}

func TestCommitArchiveEntriesRollbackPreservesPreviousArchive(t *testing.T) {
	for _, failBase := range []string{"chat.csv", "chat.json", "media"} {
		t.Run("fail_on_"+failBase, func(t *testing.T) {
			outDir := t.TempDir()
			for rel, body := range map[string]string{
				"chat.txt":       "Session A TXT",
				"chat.csv":       "Session A CSV",
				"chat.json":      "Session A JSON",
				"media/a.jpg":    "Session A Media",
				"user-notes.txt": "keep user file",
			} {
				p := filepath.Join(outDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			stageDir, err := os.MkdirTemp(outDir, ".tg-export-*")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(stageDir)
			for rel, body := range map[string]string{
				"chat.txt":    "Session B TXT",
				"chat.csv":    "Session B CSV",
				"chat.json":   "Session B JSON",
				"media/b.jpg": "Session B Media",
			} {
				p := filepath.Join(stageDir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			lockedTarget := filepath.Join(outDir, failBase)
			moveFile := func(src, dst string) error {
				if src == lockedTarget || dst == lockedTarget {
					return errors.New("simulated sharing violation")
				}
				return paths.ReplaceFile(src, dst)
			}
			moveDir := func(src, dst string) error {
				if src == lockedTarget || dst == lockedTarget {
					return errors.New("simulated directory lock")
				}
				return os.Rename(src, dst)
			}

			if _, err := commitArchiveEntries(stageDir, outDir, moveFile, moveDir); err == nil {
				t.Fatalf("expected commit failure on %s", failBase)
			}

			for rel, want := range map[string]string{
				"chat.txt":       "Session A TXT",
				"chat.csv":       "Session A CSV",
				"chat.json":      "Session A JSON",
				"media/a.jpg":    "Session A Media",
				"user-notes.txt": "keep user file",
			} {
				p := filepath.Join(outDir, filepath.FromSlash(rel))
				got, err := os.ReadFile(p)
				if err != nil {
					t.Fatalf("%s missing after rollback: %v", rel, err)
				}
				if string(got) != want {
					t.Errorf("%s = %q after rollback, want %q", rel, got, want)
				}
			}
			if _, err := os.Stat(filepath.Join(outDir, "media", "b.jpg")); !os.IsNotExist(err) {
				t.Errorf("Session B media leaked after rollback: %v", err)
			}
		})
	}
}
