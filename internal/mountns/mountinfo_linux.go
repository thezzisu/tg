//go:build linux

package mountns

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
)

// Table is a snapshot of one process's mount layout.
type Table struct {
	mounts   []mount
	procRoot string
}

type mount struct {
	root       string
	mountPoint string
}

// bestMount prefers the longest matching path component prefix. At equal
// mount points the last entry wins, preserving the order in mountinfo.
func (t *Table) bestMount(path string) (mount, bool) {
	var best mount
	for _, m := range t.mounts {
		if len(m.mountPoint) >= len(best.mountPoint) && hasPathPrefix(path, m.mountPoint) {
			best = m
		}
	}
	return best, best.mountPoint != ""
}

func hasPathPrefix(path, prefix string) bool {
	if prefix == "/" {
		return strings.HasPrefix(path, "/")
	}
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// parseMountInfo reads the root and mount point from each valid mountinfo line.
func parseMountInfo(data []byte) ([]mount, error) {
	var mounts []mount
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 || !slices.Contains(fields[6:], "-") {
			continue
		}
		root := unescapeMountPath(fields[3])
		point := unescapeMountPath(fields[4])
		if !filepath.IsAbs(root) || !filepath.IsAbs(point) {
			continue
		}
		mounts = append(mounts, mount{
			root:       filepath.Clean(root),
			mountPoint: filepath.Clean(point),
		})
	}
	if len(mounts) == 0 {
		return nil, errors.New("empty mountinfo")
	}
	return mounts, nil
}

// mountinfo escapes these four characters. Decode once so a literal \040
// encoded as \134040 stays literal.
var unescapeMountPath = strings.NewReplacer(
	`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`,
).Replace
