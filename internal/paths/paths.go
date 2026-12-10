// Package paths locates tg's state database and the desktop client's
// database and media directories.
package paths

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// StateDBPath resolves $TG_STATE_DB, else $XDG_DATA_HOME/tg/state.db
// (~/.local/share/tg/state.db) on Unix and %LOCALAPPDATA%\tg\state.db on Windows.
func StateDBPath() string {
	home, _ := os.UserHomeDir()
	return StateDBPathFor(home, os.Getenv)
}

// StateDBPathFor resolves the state database path against an explicit home and getenv.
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

// FindDBStorageDir returns the db_storage directory of the most recently
// active account, or "" when none exists.
func FindDBStorageDir(home string) string {
	dirs := FindDBStorageDirs(home)
	if len(dirs) == 0 {
		return ""
	}
	return dirs[0]
}

// FindDBStorageDirs returns every db_storage directory under the client's
// account directories, most recently active first.
func FindDBStorageDirs(home string) []string {
	var dirs []string
	seen := map[string]bool{}
	add := func(p string) {
		key := p
		if runtime.GOOS == "windows" {
			key = strings.ToLower(filepath.Clean(p))
		}
		if seen[key] || !isDir(p) {
			return
		}
		seen[key] = true
		dirs = append(dirs, p)
	}
	for _, root := range AccountFilesCandidateDirs(home) {
		for _, account := range subdirs(root) {
			add(filepath.Join(account, "db_storage"))
			for _, child := range subdirs(account) {
				add(filepath.Join(child, "db_storage"))
			}
		}
	}
	if len(dirs) == 0 {
		for _, version := range subdirs(AppSupportDir(home)) {
			for _, account := range subdirs(version) {
				add(filepath.Join(account, "db_storage"))
			}
		}
	}
	type ranked struct {
		path  string
		mtime int64
	}
	rs := make([]ranked, len(dirs))
	for i, d := range dirs {
		rs[i] = ranked{path: d, mtime: storageActivity(d)}
	}
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].mtime > rs[j].mtime })
	for i := range rs {
		dirs[i] = rs[i].path
	}
	return dirs
}

func storageActivity(dbStorage string) int64 {
	st, err := os.Stat(filepath.Join(dbStorage, "session", "session.db"))
	if err != nil {
		return 0
	}
	return st.ModTime().Unix()
}

func subdirs(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if isDir(p) {
			out = append(out, p)
		}
	}
	return out
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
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
