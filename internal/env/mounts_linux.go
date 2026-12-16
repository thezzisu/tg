//go:build linux

package env

import (
	"os"
	"sync"

	"github.com/thezzisu/tg/v2/internal/mountns"
	"github.com/thezzisu/tg/v2/internal/paths"
	"github.com/thezzisu/tg/v2/internal/procfs"
)

// Copies of the command environment share one lazy lookup, including misses.
func clientPathMapper() func(string) string {
	return lazyPathMapper(func() *mountns.Table {
		roots, err := procfs.FindRoots(paths.DesktopAppProcess(), uint32(os.Getuid()))
		if err != nil || len(roots) != 1 {
			return nil
		}
		table, _ := mountns.ForPID(roots[0].PID)
		return table
	})
}

func lazyPathMapper(snapshot func() *mountns.Table) func(string) string {
	load := sync.OnceValue(snapshot)
	return func(path string) string {
		table := load()
		if table == nil {
			return ""
		}
		if host, ok := table.HostPath(path); ok {
			return host
		}
		live, _ := table.LivePath(path)
		return live
	}
}
