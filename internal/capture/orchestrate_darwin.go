//go:build darwin

package capture

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/thezzisu/tg/v2/internal/paths"
)

type prepareResult struct {
	pid        int
	relaunched bool
}

// prepareClientForCapture ensures the client bundle is ad-hoc signed and that a
// running, traceable instance exists, relaunching it in the user's GUI session
// when a fresh signature requires it.
func prepareClientForCapture(ctx context.Context) (prepareResult, error) {
	pid, running := currentClientPID()

	appPath, err := appBundlePath(pid)
	if err != nil {
		return prepareResult{}, err
	}

	resigned, err := ensureAdHocSigned(ctx, appPath)
	if err != nil {
		return prepareResult{}, err
	}

	relaunched := false
	if resigned && running {
		if err := quitClientProcess(pid); err != nil {
			return prepareResult{}, err
		}
		running = false
		relaunched = true
	}

	if !running {
		if err := launchClient(paths.BundleID()); err != nil {
			return prepareResult{}, err
		}
		newPID, err := waitForClientPID(ctx, clientLaunchTimeout)
		if err != nil {
			return prepareResult{}, err
		}
		pid = newPID
	}

	return prepareResult{pid: pid, relaunched: relaunched}, nil
}

const clientLaunchTimeout = 30 * time.Second

func currentClientPID() (int, bool) {
	pid, err := clientPID()
	if err != nil {
		return 0, false
	}
	return pid, true
}

func appBundlePath(pid int) (string, error) {
	if pid > 0 {
		out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
		if err == nil {
			if path, perr := bundlePathFromExecutable(strings.TrimSpace(string(out))); perr == nil {
				return path, nil
			}
		}
	}
	out, err := exec.Command("mdfind",
		fmt.Sprintf("kMDItemCFBundleIdentifier == '%s'", paths.BundleID())).Output()
	if err != nil {
		return "", fmt.Errorf("Cannot locate the desktop client application bundle: %w", err)
	}
	if path := firstExistingAppBundle(string(out)); path != "" {
		return path, nil
	}
	return "", fmt.Errorf("Cannot locate the desktop client application bundle; open it once and retry.")
}

func bundlePathFromExecutable(exe string) (string, error) {
	const marker = ".app/"
	if i := strings.LastIndex(exe, marker); i >= 0 {
		return exe[:i+len(".app")], nil
	}
	if strings.HasSuffix(exe, ".app") {
		return exe, nil
	}
	return "", fmt.Errorf("Not an application bundle path: %s", exe)
}

func firstExistingAppBundle(mdfindOut string) string {
	var fallback string
	for _, line := range strings.Split(mdfindOut, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasSuffix(line, ".app") || !dirExists(line) {
			continue
		}
		if strings.HasPrefix(line, "/Applications/") {
			return line
		}
		if fallback == "" {
			fallback = line
		}
	}
	return fallback
}

func ensureAdHocSigned(ctx context.Context, appPath string) (bool, error) {
	out, _ := exec.Command("codesign", "-dvvv", appPath).CombinedOutput()
	if signatureIsAdHoc(string(out)) {
		return false, nil
	}
	cmd := exec.CommandContext(ctx, "sudo", "-n", "codesign", "--force", "--deep", "--sign", "-", appPath)
	if combined, err := cmd.CombinedOutput(); err != nil {
		return false, fmt.Errorf("Failed to ad-hoc re-sign %s: %w%s", appPath, err,
			labeledOutput("codesign output", string(combined)))
	}
	return true, nil
}

func signatureIsAdHoc(codesignOutput string) bool {
	for _, line := range strings.Split(codesignOutput, "\n") {
		if strings.TrimSpace(line) == "Signature=adhoc" {
			return true
		}
	}
	return false
}

func quitClientProcess(pid int) error {
	_ = syscall.Kill(pid, syscall.SIGTERM)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) != nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && err != syscall.ESRCH {
		return fmt.Errorf("Failed to stop desktop client (pid %d): %w", pid, err)
	}
	for time.Now().Before(deadline.Add(2 * time.Second)) {
		if syscall.Kill(pid, 0) != nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil
}

func launchClient(bundleID string) error {
	if out, err := exec.Command("open", "-b", bundleID).CombinedOutput(); err != nil {
		return fmt.Errorf("Failed to launch desktop client: %w%s", err,
			labeledOutput("open output", string(out)))
	}
	return nil
}

func waitForClientPID(ctx context.Context, timeout time.Duration) (int, error) {
	deadline := time.Now().Add(timeout)
	for {
		if pid, ok := currentClientPID(); ok {
			return pid, nil
		}
		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("canceled while waiting for desktop client to start")
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("desktop client did not start within %s", timeout)
		}
	}
}

func dirExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}
