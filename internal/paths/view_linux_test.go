//go:build linux

package paths

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestLinuxClientPaths(t *testing.T) {
	home := t.TempDir()
	flatpak := filepath.Join(home, ".var", "app", flatpakAppID)
	docs := DocumentsAccountFilesDir(home)
	local := filepath.Join(home, accountFilesDir)
	app := filepath.Join(flatpak, accountFilesDir)
	legacy := DocumentsAccountFilesDir(containerDataDir(home))
	view := View{Home: home}
	if got, want := view.AccountFilesDirs(), []string{docs, local, app, legacy}; !slices.Equal(got, want) {
		t.Fatalf("offline roots = %v, want %v", got, want)
	}
	config := filepath.Join(home, linuxConfigDir, "net", "kvcomm")
	appConfig := filepath.Join(flatpak, linuxConfigDir, "net", "kvcomm")
	configs := view.KVCommDirs("")
	if !slices.Contains(configs, appConfig) {
		t.Fatalf("missing Flatpak config in %v", configs)
	}

	custom := t.TempDir()
	alternates := map[string]string{docs: custom, local: custom, app: app, config: appConfig}
	view.MapPath = func(path string) string { return alternates[path] }
	if got, want := view.AccountFilesDirs(), []string{docs, custom, local, app, legacy}; !slices.Equal(got, want) {
		t.Fatalf("mapped roots = %v, want %v", got, want)
	}
	if got := view.KVCommDirs(""); !slices.Equal(got, configs) {
		t.Fatalf("duplicate mapped config changed order: %v, want %v", got, configs)
	}
	alternates[config] = custom
	if got := view.KVCommDirs(""); !slices.Contains(got, custom) {
		t.Fatalf("missing mapped config in %v", got)
	}
}

func TestFlatpakStorageDiscovery(t *testing.T) {
	home := t.TempDir()
	custom := t.TempDir()
	app := filepath.Join(home, ".var", "app", flatpakAppID, accountFilesDir)
	storage := func(root string, activity int64) string {
		t.Helper()
		dir := filepath.Join(root, "account", "db_storage")
		file := filepath.Join(dir, "session", "session.db")
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(activity, 0)
		if err := os.Chtimes(file, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	offline := storage(app, 200)
	mapped := storage(filepath.Join(custom, "version"), 100)
	view := View{Home: home}
	if got := view.DBStorageDirs(); !slices.Equal(got, []string{offline}) {
		t.Fatalf("offline storage = %v, want [%s]", got, offline)
	}
	view.MapPath = func(path string) string {
		if path == DocumentsAccountFilesDir(home) {
			return custom
		}
		return ""
	}
	if got, want := view.DBStorageDirs(), []string{offline, mapped}; !slices.Equal(got, want) {
		t.Fatalf("storage in activity order = %v, want %v", got, want)
	}
}
