//go:build linux

// Package mountns translates filesystem paths using a Linux mount snapshot.
package mountns

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ForPID reads a mount table, retrying once if the namespace changes mid-read.
func ForPID(pid int) (*Table, error) {
	if pid <= 0 {
		return nil, fmt.Errorf("invalid pid %d", pid)
	}
	proc := fmt.Sprintf("/proc/%d", pid)
	for range 2 {
		before, err := os.Stat(proc + "/ns/mnt")
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(proc + "/mountinfo")
		if err != nil {
			return nil, err
		}
		after, err := os.Stat(proc + "/ns/mnt")
		if err != nil {
			return nil, err
		}
		if !os.SameFile(before, after) {
			continue
		}
		mounts, err := parseMountInfo(data)
		if err != nil {
			return nil, fmt.Errorf("parse %s/mountinfo: %w", proc, err)
		}
		return &Table{mounts: mounts, procRoot: proc + "/root"}, nil
	}
	return nil, fmt.Errorf("mount namespace for pid %d changed while it was being read", pid)
}

// HostPath accepts only a host path that resolves to the same file.
func (t *Table) HostPath(sandboxPath string) (string, bool) {
	if !filepath.IsAbs(sandboxPath) {
		return "", false
	}
	clean := filepath.Clean(sandboxPath)
	liveInfo, err := os.Stat(t.procRoot + clean)
	if err != nil {
		return "", false
	}
	if hostInfo, err := os.Stat(clean); err == nil && os.SameFile(liveInfo, hostInfo) {
		return clean, true
	}
	m, ok := t.bestMount(clean)
	if !ok {
		return "", false
	}
	host := filepath.Join(m.root, strings.TrimPrefix(clean, m.mountPoint))
	hostInfo, err := os.Stat(host)
	if err != nil || !os.SameFile(liveInfo, hostInfo) {
		return "", false
	}
	return host, true
}

// LivePath is a fallback for paths with no stable host backing. It is valid
// only for the lifetime of the process that owns this view.
func (t *Table) LivePath(sandboxPath string) (string, bool) {
	if !filepath.IsAbs(sandboxPath) {
		return "", false
	}
	live := t.procRoot + filepath.Clean(sandboxPath)
	if _, err := os.Stat(live); err != nil {
		return "", false
	}
	return live, true
}
