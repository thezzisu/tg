//go:build windows

package paths

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestRedirectedWindowsDocumentsAndConfigOrder(t *testing.T) {
	home := t.TempDir()
	docs := filepath.Join(home, "重定向 Documents")
	roaming := filepath.Join(home, "Other Roaming")
	override := filepath.Join(home, "Override", accountFilesDir)
	primary := filepath.Join(roaming, windowsVendorDir, windowsConfigAppDir, "config", windowsLastDirConfigName())
	local := DocumentsAccountFilesDir(home)
	redirected := filepath.Join(docs, accountFilesDir)
	archive := filepath.Join(home, "Archive", accountFilesDir)
	for path, content := range map[string]string{
		primary:                            "MyDocument:/Pinned/" + accountFilesDir,
		filepath.Join(local, "config.ini"): "SavePath=" + archive,
		filepath.Join(redirected, "account", "config.ini"): "SavePath=" + override,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := windowsAccountFilesDirs(home, docs, roaming, override)
	want := []string{override, filepath.Join(docs, "Pinned", accountFilesDir), redirected, local, archive}
	if !slices.Equal(got, want) {
		t.Fatalf("roots = %q, want %q", got, want)
	}
}
