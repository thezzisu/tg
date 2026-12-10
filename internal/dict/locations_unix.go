//go:build !windows

package dict

import (
	"path/filepath"
	"runtime"
)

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
