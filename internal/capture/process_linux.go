//go:build linux

package capture

import (
	"fmt"
	"syscall"

	"github.com/thezzisu/tg/v2/internal/procfs"
)

type processIdentity struct {
	pid             int
	uid             uint32
	startTimeTicks  uint64
	executableDev   uint64
	executableInode uint64
	mountNSDev      uint64
	mountNSIno      uint64
}

func (p *processIdentity) procExePath() string {
	return fmt.Sprintf("/proc/%d/exe", p.pid)
}

func (p *processIdentity) verify() error {
	current, err := captureIdentity(p.pid, p.uid)
	if err != nil {
		return err
	}
	if current.startTimeTicks != p.startTimeTicks ||
		current.executableDev != p.executableDev ||
		current.executableInode != p.executableInode ||
		current.mountNSDev != p.mountNSDev ||
		current.mountNSIno != p.mountNSIno {
		return fmt.Errorf("Desktop client process changed during capture setup; retry.")
	}
	return nil
}

// findUserMainProcess returns the single top-level client process owned by uid.
func findUserMainProcess(uid uint32, processName string) (*processIdentity, error) {
	roots, err := procfs.FindRoots(processName, uid)
	if err != nil {
		return nil, fmt.Errorf("Cannot enumerate Linux processes: %w", err)
	}
	switch len(roots) {
	case 0:
		return nil, fmt.Errorf("Desktop client is not running.")
	case 1:
		return pinIdentity(roots[0])
	default:
		return nil, fmt.Errorf(
			"Found %d independent desktop client processes; close duplicates and retry.", len(roots))
	}
}

func captureIdentity(pid int, expectedUID uint32) (*processIdentity, error) {
	proc, err := procfs.ReadProcess(pid)
	if err != nil {
		return nil, fmt.Errorf("Cannot read desktop process identity: %w", err)
	}
	if proc.UID != expectedUID {
		return nil, fmt.Errorf("Desktop process belongs to another user")
	}
	if proc.State == "Z" {
		return nil, fmt.Errorf("Desktop process is a zombie")
	}
	return pinIdentity(proc)
}

func pinIdentity(proc procfs.Process) (*processIdentity, error) {
	var exe syscall.Stat_t
	if err := syscall.Stat(fmt.Sprintf("/proc/%d/exe", proc.PID), &exe); err != nil {
		return nil, fmt.Errorf("Cannot inspect desktop process executable: %w", err)
	}
	var ns syscall.Stat_t
	if err := syscall.Stat(fmt.Sprintf("/proc/%d/ns/mnt", proc.PID), &ns); err != nil {
		return nil, fmt.Errorf("Cannot inspect desktop process mount namespace: %w", err)
	}
	return &processIdentity{
		pid:             proc.PID,
		uid:             proc.UID,
		startTimeTicks:  proc.StartTimeTicks,
		executableDev:   uint64(exe.Dev),
		executableInode: uint64(exe.Ino),
		mountNSDev:      uint64(ns.Dev),
		mountNSIno:      uint64(ns.Ino),
	}, nil
}
