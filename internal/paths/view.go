package paths

import (
	"cmp"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// View resolves the desktop client's data locations for one home directory.
type View struct {
	Home string
	// MapPath receives a platform candidate and returns a clean, existing
	// absolute path or "". It may return the original path. Copies share the
	// callback, which must support concurrent calls when the view is shared.
	// File availability can change between calls. Nil uses static paths only.
	MapPath func(string) string
}

// AccountFilesDirs returns known account-file roots, including host paths
// mapped from the running sandboxed client.
func (v View) AccountFilesDirs() []string {
	return v.expandCandidates(accountFilesDirs(v.Home))
}

// KVCommDirs returns the media-key kvcomm directories, including host paths
// mapped from the running sandboxed client.
func (v View) KVCommDirs(accountDir string) []string {
	return v.expandCandidates(kvCommDirs(v.Home, accountDir))
}

// DBStorageDirs returns every db_storage directory under the client's account
// roots, most recently active first. Ties retain discovery order.
func (v View) DBStorageDirs() []string {
	return storageDirs(v.accountChildren(), v.Home)
}

func (v View) accountChildren() []string {
	var dirs []string
	for _, root := range v.AccountFilesDirs() {
		dirs = append(dirs, subdirs(root)...)
	}
	return dirs
}

// AccountDirs lists accounts with storage in activity order, then direct
// children of the same roots for layouts with a separate media directory.
func (v View) AccountDirs() []string {
	children := v.accountChildren()
	var dirs []string
	seen := make(map[string]bool)
	for _, db := range storageDirs(children, v.Home) {
		for _, dir := range accountParents(db) {
			if !seen[dir] && AccountID(dir) != "" {
				seen[dir] = true
				dirs = append(dirs, dir)
			}
		}
	}
	for _, dir := range children {
		if !seen[dir] {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}

// A version directory can sit between an account and db_storage.
func accountParents(db string) [2]string {
	parent := filepath.Dir(db)
	return [2]string{parent, filepath.Dir(parent)}
}

// StorageAccountID returns the nearest account name above a database directory.
func StorageAccountID(db string) string {
	for _, dir := range accountParents(db) {
		if id := AccountID(dir); id != "" {
			return id
		}
	}
	return ""
}

func storageDirs(accounts []string, home string) []string {
	type storage struct {
		path  string
		mtime int64
	}
	var found []storage
	seen := map[string]bool{}
	add := func(account string) {
		p := filepath.Join(account, "db_storage")
		key := p
		if runtime.GOOS == "windows" {
			key = strings.ToLower(p)
		}
		if seen[key] || !isDir(p) {
			return
		}
		seen[key] = true
		s := storage{path: p}
		if info, err := os.Stat(filepath.Join(p, "session", "session.db")); err == nil {
			s.mtime = info.ModTime().Unix()
		}
		found = append(found, s)
	}
	for _, account := range accounts {
		add(account)
		for _, child := range subdirs(account) {
			add(child)
		}
	}
	if len(found) == 0 {
		for _, version := range subdirs(appSupportDir(home)) {
			for _, account := range subdirs(version) {
				add(account)
			}
		}
	}
	slices.SortStableFunc(found, func(a, b storage) int { return cmp.Compare(b.mtime, a.mtime) })
	dirs := make([]string, len(found))
	for i, s := range found {
		dirs[i] = s.path
	}
	return dirs
}

func subdirs(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		// Follow directory links, including Windows junctions.
		if e.IsDir() || (e.Type()&(os.ModeSymlink|os.ModeIrregular) != 0 && isDir(p)) {
			out = append(out, p)
		}
	}
	return out
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func (v View) expandCandidates(candidates []string) []string {
	if v.MapPath == nil {
		return candidates
	}
	// Keep each alternate beside its original, preserving first occurrence.
	out := make([]string, 0, 2*len(candidates))
	for _, path := range candidates {
		if !slices.Contains(out, path) {
			out = append(out, path)
		}
		if alt := v.MapPath(path); alt != "" && !slices.Contains(out, alt) {
			out = append(out, alt)
		}
	}
	return out
}
