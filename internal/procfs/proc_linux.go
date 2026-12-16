//go:build linux

// Package procfs reads basic Linux process metadata from /proc.
package procfs

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Process holds basic /proc metadata for one Linux process.
type Process struct {
	PID            int
	PPID           int
	UID            uint32
	State          string
	StartTimeTicks uint64
}

// ReadProcess reads real UID, state, parent PID, and start time for pid.
func ReadProcess(pid int) (Process, error) {
	return readProcessIn("/proc", pid)
}

// FindRoots returns the top-level non-zombie processes named name owned by uid,
// excluding children whose parent is also a matching candidate. Results are
// ordered by start time, then PID.
func FindRoots(name string, uid uint32) ([]Process, error) {
	return findRootsIn("/proc", name, uid)
}

func findRootsIn(procRoot, name string, uid uint32) ([]Process, error) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, err
	}
	var candidates []Process
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		comm, err := os.ReadFile(filepath.Join(procRoot, entry.Name(), "comm"))
		if err != nil || strings.TrimRight(string(comm), "\n") != name {
			continue
		}
		proc, err := readProcessIn(procRoot, pid)
		if err != nil || proc.UID != uid || proc.State == "Z" {
			continue
		}
		candidates = append(candidates, proc)
	}
	return selectRoots(candidates), nil
}

func readProcessIn(procRoot string, pid int) (Process, error) {
	dir := filepath.Join(procRoot, strconv.Itoa(pid))
	statusRaw, err := os.ReadFile(filepath.Join(dir, "status"))
	if err != nil {
		return Process{}, fmt.Errorf("read %s/status: %w", dir, err)
	}
	uid, ok := parseStatusUID(string(statusRaw))
	if !ok {
		return Process{}, fmt.Errorf("missing uid in %s/status", dir)
	}
	statRaw, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return Process{}, fmt.Errorf("read %s/stat: %w", dir, err)
	}
	ppid, start, state, err := parseProcStat(string(statRaw))
	if err != nil {
		return Process{}, err
	}
	return Process{
		PID:            pid,
		PPID:           ppid,
		UID:            uid,
		State:          state,
		StartTimeTicks: start,
	}, nil
}

func selectRoots(candidates []Process) []Process {
	if len(candidates) == 0 {
		return nil
	}
	byPID := make(map[int]struct{}, len(candidates))
	for _, c := range candidates {
		byPID[c.PID] = struct{}{}
	}
	var roots []Process
	for _, c := range candidates {
		if _, hasParent := byPID[c.PPID]; !hasParent {
			roots = append(roots, c)
		}
	}
	if len(roots) == 0 {
		roots = append(roots, candidates...)
	}
	slices.SortFunc(roots, func(a, b Process) int {
		if c := cmp.Compare(a.StartTimeTicks, b.StartTimeTicks); c != 0 {
			return c
		}
		return cmp.Compare(a.PID, b.PID)
	})
	return roots
}

func parseStatusUID(status string) (uint32, bool) {
	for line := range strings.SplitSeq(status, "\n") {
		if !strings.HasPrefix(line, "Uid:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0, false
		}
		v, err := strconv.ParseUint(fields[1], 10, 32)
		if err != nil {
			return 0, false
		}
		return uint32(v), true
	}
	return 0, false
}

func parseProcStat(stat string) (ppid int, start uint64, state string, err error) {
	close := strings.LastIndexByte(stat, ')')
	if close < 0 {
		return 0, 0, "", fmt.Errorf("Malformed /proc stat command field")
	}
	fields := strings.Fields(stat[close+1:])
	if len(fields) < 2 {
		return 0, 0, "", fmt.Errorf("Missing /proc stat parent pid")
	}
	ppid, err = strconv.Atoi(fields[1])
	if err != nil {
		return 0, 0, "", fmt.Errorf("Invalid /proc stat parent pid: %w", err)
	}
	if len(fields) < 20 {
		return 0, 0, "", fmt.Errorf("Missing /proc stat start time")
	}
	start, err = strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, 0, "", fmt.Errorf("Invalid /proc stat start time: %w", err)
	}
	return ppid, start, fields[0], nil
}
