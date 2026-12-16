//go:build linux

package doctor

import (
	"os"

	"github.com/thezzisu/tg/v2/internal/procfs"
)

func findClientPID(name string) (int, error) {
	roots, err := procfs.FindRoots(name, uint32(os.Getuid()))
	if err != nil || len(roots) == 0 {
		return 0, err
	}
	return roots[0].PID, nil
}
