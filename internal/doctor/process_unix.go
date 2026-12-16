//go:build !linux && !windows

package doctor

import (
	"errors"
	"os/exec"
	"strconv"
	"strings"
)

func findClientPID(name string) (int, error) {
	out, err := exec.Command("pgrep", "-x", name).Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	first, _, _ := strings.Cut(string(out), "\n")
	return strconv.Atoi(strings.TrimSpace(first))
}
