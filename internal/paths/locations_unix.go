//go:build !windows

package paths

import (
	"path/filepath"
	"runtime"
)

func localAppDataDir(home string, getenv func(string) string) string {
	if xdg := getenv("XDG_DATA_HOME"); filepath.IsAbs(xdg) {
		return xdg
	}
	if home != "" {
		return filepath.Join(home, ".local", "share")
	}
	return ".local/share"
}

func flatpakHome(home string) string {
	return filepath.Join(home, ".var", "app", flatpakAppID)
}

func accountFilesDirs(home string) []string {
	docs := DocumentsAccountFilesDir(home)
	mac := DocumentsAccountFilesDir(containerDataDir(home))
	if runtime.GOOS == "linux" {
		return []string{
			docs,
			filepath.Join(home, accountFilesDir),
			filepath.Join(flatpakHome(home), accountFilesDir),
			mac,
		}
	}
	return []string{mac, docs}
}

func kvCommDirs(home, _ string) []string {
	mac := filepath.Join(containerDataDir(home), "Documents/app_data/net/kvcomm")
	linux := filepath.Join(home, linuxConfigDir, "net/kvcomm")
	if runtime.GOOS == "linux" {
		flatpak := filepath.Join(flatpakHome(home), linuxConfigDir, "net/kvcomm")
		return []string{linux, flatpak, mac}
	}
	return []string{mac, linux}
}
