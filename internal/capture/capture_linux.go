//go:build linux

package capture

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"

	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/keys"
	"github.com/thezzisu/tg/v2/internal/logx"
	"github.com/thezzisu/tg/v2/internal/paths"
)

// loginCapture (Linux) runs as the normal desktop user and delegates only the
// tracefs kernel uprobe lifecycle to a short-lived `sudo <self> __uprobe`
// helper subprocess, receiving the 32-byte material over a private stdout pipe
// so state.db and user directories are never touched by root.
func loginCapture(ctx context.Context, _ env.Env, _ string, timeout int, backend loginBackend) (*keys.Material, error) {
	if backend == loginBackendLLDB {
		return nil, fmt.Errorf("`keys lldb-login` is the macOS LLDB fallback; on Linux run `tg keys login`")
	}
	uid := uint32(os.Getuid())
	if os.Geteuid() == 0 {
		if uid == 0 {
			return nil, errors.New("Run `tg keys login` as your desktop user, not root")
		}
		return captureLinuxUprobeDirect(ctx, uid, timeout, true)
	}

	selfExe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("Cannot resolve tg executable path: %w", err)
	}
	if err := validateLinuxSudo(ctx); err != nil {
		return nil, err
	}

	logx.Infof("Log out and log back in once inside the desktop client within %d seconds.", timeout)
	cmd := exec.CommandContext(ctx, "sudo", "-n", "--", selfExe, "__uprobe",
		"--uid", strconv.FormatUint(uint64(uid), 10),
		"--timeout", strconv.Itoa(timeout),
	)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = os.Stderr
	err = cmd.Run()
	raw := stdout.Bytes()
	defer clear(raw)
	if err != nil {
		return nil, fmt.Errorf("Linux uprobe key capture failed: %w", err)
	}
	if len(raw) != capturedMaterialLen {
		return nil, fmt.Errorf("expected %d captured key bytes from uprobe helper, got %d", capturedMaterialLen, len(raw))
	}
	var mat [capturedMaterialLen]byte
	copy(mat[:], raw)
	return keys.MaterialFromBytes(mat), nil
}

func validateLinuxSudo(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "sudo", "-v")
	if tty, err := os.OpenFile("/dev/tty", os.O_RDONLY, 0); err == nil {
		cmd.Stdin = tty
		defer tty.Close()
	} else {
		cmd.Stdin = os.Stdin
	}
	if tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0); err == nil {
		cmd.Stderr = tty
		defer tty.Close()
	} else {
		cmd.Stderr = os.Stderr
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("sudo authentication failed for kernel uprobe capture: %w", err)
	}
	return nil
}

// RunUprobeHelper runs the privileged kernel-uprobe helper (`tg __uprobe`) and
// writes the 32 captured bytes to stdout.
func RunUprobeHelper(ctx context.Context, args []string) error {
	if os.Geteuid() != 0 {
		return errors.New("__uprobe helper requires root")
	}
	var uid uint64
	var haveUID bool
	timeout := DefaultTimeout(MethodLogin)
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--uid":
			if i+1 >= len(args) {
				return errors.New("missing --uid value")
			}
			i++
			v, err := strconv.ParseUint(args[i], 10, 32)
			if err != nil || v == 0 {
				return fmt.Errorf("invalid --uid %q", args[i])
			}
			uid, haveUID = v, true
		case "--timeout":
			if i+1 >= len(args) {
				return errors.New("missing --timeout value")
			}
			i++
			v, err := strconv.Atoi(args[i])
			if err != nil || v <= 0 {
				return fmt.Errorf("invalid --timeout %q", args[i])
			}
			timeout = v
		default:
			return fmt.Errorf("unknown __uprobe flag %q", args[i])
		}
	}
	if !haveUID {
		return errors.New("__uprobe requires --uid")
	}
	mat, err := captureLinuxUprobeDirect(ctx, uint32(uid), timeout, false)
	if err != nil {
		return err
	}
	defer mat.Wipe()
	_, err = os.Stdout.Write(mat.Bytes()[:])
	return err
}

func captureLinuxUprobeDirect(ctx context.Context, uid uint32, timeout int, announce bool) (*keys.Material, error) {
	identity, err := findUserMainProcess(uid, paths.DesktopAppProcess())
	if err != nil {
		return nil, err
	}
	hook, err := findHook(identity.procExePath())
	if err != nil {
		return nil, err
	}
	if err := identity.verify(); err != nil {
		return nil, err
	}
	fileOffset, err := fileOffsetForVA(identity.procExePath(), hook.virtualAddress)
	if err != nil {
		return nil, err
	}
	if announce {
		logx.Infof("Log out and log back in once inside the desktop client within %d seconds.", timeout)
	}
	return uprobeCapture(ctx, uprobeRequest{
		identity:        identity,
		fileOffset:      fileOffset,
		architecture:    hook.architecture,
		codeFingerprint: hook.codeFingerprint,
		timeout:         timeout,
	})
}

type uprobeRequest struct {
	identity        *processIdentity
	fileOffset      uint64
	architecture    captureArch
	codeFingerprint [hookFingerprintLen]byte
	timeout         int
}

func (r uprobeRequest) describe() string {
	return fmt.Sprintf("pid %d offset %#x", r.identity.pid, r.fileOffset)
}
