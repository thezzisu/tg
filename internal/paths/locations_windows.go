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

func accountFilesDirs(home string) []string {
	docs := resolveWindowsDocumentsDir(home)
	roaming := resolveWindowsRoamingAppDataDir(home)
	return windowsAccountFilesDirs(home, docs, roaming, os.Getenv("TG_DATA_DIR"))
}

func windowsAccountFilesDirs(home, docsDir, roamingDir, override string) []string {
	overrides := appendWindowsDataRoot(nil, override, os.Getenv)
	roots := overrides
	for _, appRoot := range windowsAppDataRoots(home, roamingDir) {
		primary := filepath.Join(appRoot, "config", windowsLastDirConfigName())
		data, err := readBoundedFile(primary)
		if err != nil {
			continue
		}
		for _, value := range windowsPathValues(data, docsDir, roamingDir, true) {
			roots = appendWindowsDataRoot(roots, value, os.Getenv)
		}
	}

	// Search config.ini under the default home first, even when Documents
	// is redirected. The redirected location takes priority for data itself.
	var local, redirected string
	if docsDir != "" {
		redirected = filepath.Join(docsDir, accountFilesDir)
	}
	if home != "" {
		local = DocumentsAccountFilesDir(home)
	}
	roots = append(roots, redirected, local)

	configRoots := append([]string{local, redirected}, overrides...)
	for _, config := range windowsConfigPaths(configRoots) {
		data, err := readBoundedFile(config)
		if err != nil {
			continue
		}
		for _, value := range windowsPathValues(data, docsDir, roamingDir, false) {
			roots = appendWindowsDataRoot(roots, value, os.Getenv)
		}
	}
	return uniqueWindowsPaths(roots...)
}

func kvCommDirs(home, accountDir string) []string {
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
		for _, root := range accountFilesDirs(home) {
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

func windowsConfigPaths(dataRoots []string) []string {
	var paths []string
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

func readBoundedFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 1<<20))
}
