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

func AccountFilesCandidateDirs(home string) []string {
	if runtime.GOOS == "linux" {
		return []string{linuxAccountFilesDir(home), documentsAccountFilesDir(home)}
	}
	return []string{documentsAccountFilesDir(home), linuxAccountFilesDir(home)}
}

func KVCommCandidateDirs(home string) []string {
	mac := filepath.Join(containerDataDir(home), "Documents/app_data/net/kvcomm")
	linux := filepath.Join(home, linuxConfigDir, "net/kvcomm")
	if runtime.GOOS == "linux" {
		return []string{linux, mac}
	}
	return []string{mac, linux}
}

func KVCommCandidateDirsForAccount(home, _ string) []string {
	return KVCommCandidateDirs(home)
}
