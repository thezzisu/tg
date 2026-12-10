//go:build windows

package paths

import (
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func localAppDataDir(home string, getenv func(string) string) string {
	if v := getenv("LOCALAPPDATA"); v != "" {
		return v
	}
	if dir, err := windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0); err == nil && dir != "" {
		return dir
	}
	if home != "" {
		return filepath.Join(home, "AppData", "Local")
	}
	return `AppData\Local`
}

func AccountFilesCandidateDirs(home string) []string {
	var roots []string
	roots = appendWindowsDataRoot(roots, os.Getenv("TG_DATA_DIR"), os.Getenv)

	docsDir := resolveWindowsDocumentsDir(home)
	roamingDir := resolveWindowsRoamingAppDataDir(home)

	for _, appRoot := range windowsAppDataRoots(home, roamingDir) {
		primary := filepath.Join(appRoot, "config", windowsLastDirConfigName())
		for _, value := range readWindowsLocationRoots(primary, docsDir, roamingDir) {
			roots = appendWindowsDataRoot(roots, value, os.Getenv)
		}
	}

	if docs, err := windows.KnownFolderPath(windows.FOLDERID_Documents, 0); err == nil && docs != "" {
		roots = append(roots, filepath.Join(docs, accountFilesDir))
	}
	if home != "" {
		roots = append(roots, filepath.Join(home, "Documents", accountFilesDir))
	}

	for _, config := range windowsConfigPaths(home) {
		for _, value := range configDataRoots(config, docsDir, roamingDir) {
			roots = appendWindowsDataRoot(roots, value, os.Getenv)
		}
	}
	return uniqueWindowsPaths(roots...)
}

func KVCommCandidateDirs(home string) []string {
	return KVCommCandidateDirsForAccount(home, "")
}

func KVCommCandidateDirsForAccount(home, accountDir string) []string {
	roamingDir := resolveWindowsRoamingAppDataDir(home)
	var netSubdirs []string
	for _, appRoot := range windowsAppDataRoots(home, roamingDir) {
		entries, err := os.ReadDir(appRoot)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() && strings.HasPrefix(strings.ToLower(e.Name()), "net_") {
				netSubdirs = append(netSubdirs, e.Name())
			}
		}
	}
	candidates := windowsKVCommCandidates(home, roamingDir, accountDir, netSubdirs)
	if accountDir == "" {
		for _, root := range AccountFilesCandidateDirs(home) {
			accounts, err := os.ReadDir(root)
			if err != nil {
				continue
			}
			for _, account := range accounts {
				if account.IsDir() {
					candidates = append(candidates, filepath.Join(root, account.Name(), "net", "kvcomm"))
				}
			}
		}
	}
	return uniqueWindowsPaths(candidates...)
}

func resolveWindowsDocumentsDir(home string) string {
	if docs, err := windows.KnownFolderPath(windows.FOLDERID_Documents, 0); err == nil && docs != "" {
		return docs
	}
	if home != "" {
		return filepath.Join(home, "Documents")
	}
	return ""
}

func resolveWindowsRoamingAppDataDir(home string) string {
	if v := os.Getenv("APPDATA"); v != "" {
		return v
	}
	if appData, err := windows.KnownFolderPath(windows.FOLDERID_RoamingAppData, 0); err == nil && appData != "" {
		return appData
	}
	if home != "" {
		return filepath.Join(home, "AppData", "Roaming")
	}
	return ""
}

func windowsConfigPaths(home string) []string {
	var paths []string
	var dataRoots []string
	if home != "" {
		dataRoots = append(dataRoots, filepath.Join(home, "Documents", accountFilesDir))
	}
	if docs, err := windows.KnownFolderPath(windows.FOLDERID_Documents, 0); err == nil && docs != "" {
		dataRoots = append(dataRoots, filepath.Join(docs, accountFilesDir))
	}
	if root := os.Getenv("TG_DATA_DIR"); root != "" {
		dataRoots = append(dataRoots, windowsDataRootCandidates(root, os.Getenv)...)
	}
	for _, dataRoot := range uniqueWindowsPaths(dataRoots...) {
		paths = append(paths, filepath.Join(dataRoot, "config.ini"))
		accounts, err := os.ReadDir(dataRoot)
		if err != nil {
			continue
		}
		for _, account := range accounts {
			if account.IsDir() {
				paths = append(paths, filepath.Join(dataRoot, account.Name(), "config.ini"))
			}
		}
	}
	return uniqueWindowsPaths(paths...)
}

func readWindowsLocationRoots(path, docsDir, roamingDir string) []string {
	data, err := readBoundedFile(path)
	if err != nil {
		return nil
	}
	return parseWindowsLocationFile(data, docsDir, roamingDir)
}

func configDataRoots(path, docsDir, roamingDir string) []string {
	data, err := readBoundedFile(path)
	if err != nil {
		return nil
	}
	var roots []string
	for _, value := range parseWindowsConfig(data) {
		if expanded := expandWindowsLocationToken(value, docsDir, roamingDir); expanded != "" {
			roots = appendWindowsDataRoot(roots, expanded, os.Getenv)
		}
	}
	return uniqueWindowsPaths(roots...)
}

func readBoundedFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 1<<20))
}
