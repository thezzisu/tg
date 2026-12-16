// Package paths locates tg's state database and the desktop client's
// database and media directories.
package paths

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// DocumentsAccountFilesDir returns the account files directory under Documents.
func DocumentsAccountFilesDir(home string) string {
	return filepath.Join(home, "Documents", accountFilesDir)
}

func containerDataDir(home string) string {
	return filepath.Join(home, "Library/Containers", containerID, "Data")
}

// Older macOS data trees can also be opened from a copied home directory.
func appSupportDir(home string) string {
	return filepath.Join(containerDataDir(home), "Library/Application Support", containerID)
}

// StateDBPathFor resolves $TG_STATE_DB or the platform's local data directory.
func StateDBPathFor(home string, getenv func(string) string) string {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	if v := strings.TrimSpace(getenv("TG_STATE_DB")); v != "" {
		return v
	}
	return filepath.Join(localAppDataDir(home, getenv), "tg", "state.db")
}

// KeyRecoveryCommand is the shell command that rebuilds keys. It pins --db-dir
// only when one was given explicitly; an auto-detected directory is left off so
// the rebuild scans every local account.
func KeyRecoveryCommand(dbDir, stateDB string) string {
	cmd := "tg keys"
	if dbDir != "" {
		cmd += " --db-dir " + shellQuote(dbDir)
	}
	if stateDB != "" {
		cmd += " --state-db " + shellQuote(stateDB)
	}
	return cmd
}

func shellQuote(s string) string {
	if runtime.GOOS == "windows" {
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// AccountID returns the account username encoded in an account directory
// name (`wxid_<id>_<random>` or `gh_...`), or "" when it carries none.
func AccountID(dir string) string {
	name := filepath.Base(dir)
	hasPrefix := func(s string) bool {
		return strings.HasPrefix(s, AccountIDPrefix) || strings.HasPrefix(s, "gh_")
	}
	if !hasPrefix(name) {
		return ""
	}
	if i := strings.LastIndexByte(name, '_'); i >= 0 && hasPrefix(name[:i]) {
		return name[:i]
	}
	return name
}

// EnsurePrivateDir creates path and missing parents with mode 0700 (or private
// Windows ACL), leaving existing parents untouched. An existing path is
// accepted when it is, or is a symlink to, a directory.
func EnsurePrivateDir(path string) error {
	if path == "" {
		return nil
	}
	err := createPrivateDir(path)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrExist):
		if st, serr := os.Stat(path); serr == nil && st.IsDir() {
			return nil
		}
		return err
	case errors.Is(err, fs.ErrNotExist):
		parent := filepath.Dir(path)
		if parent == path || parent == "." {
			return err
		}
		if err := EnsurePrivateDir(parent); err != nil {
			return err
		}
		return EnsurePrivateDir(path)
	default:
		return err
	}
}
