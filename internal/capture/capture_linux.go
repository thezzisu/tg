//go:build linux

package capture

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/keys"
	"github.com/thezzisu/tg/v2/internal/logx"
	"github.com/thezzisu/tg/v2/internal/paths"
)

const (
	uprobeFrameValidate byte = 1
	uprobeFrameResult   byte = 2
)

type materialValidator func(*[capturedMaterialLen]byte) (bool, error)

// loginCapture (Linux) runs as the normal desktop user and delegates only the
// tracefs kernel uprobe lifecycle to a short-lived `sudo <self> __uprobe`
// helper subprocess. Candidate validation and state.db stay in the unprivileged
// parent; the helper receives accept/reject replies and returns the final
// 32-byte material over a private pipe.
func loginCapture(ctx context.Context, e env.Env, dbDir string, timeout int, backend loginBackend) (*keys.Material, error) {
	if backend == loginBackendLLDB {
		return nil, fmt.Errorf("`keys lldb-login` is the macOS LLDB fallback; on Linux run `tg keys login`")
	}
	validate := func(candidate *[capturedMaterialLen]byte) (bool, error) {
		e.RefreshClientMounts()
		dirs, err := candidateStorages(e, dbDir)
		if err != nil || len(dirs) == 0 {
			return false, nil
		}
		_, ok, err := firstMatchingStorage(dirs, candidate)
		return ok, err
	}
	uid := uint32(os.Getuid())
	if os.Geteuid() == 0 {
		if uid == 0 {
			return nil, errors.New("Run `tg keys login` as your desktop user, not root")
		}
		return captureLinuxUprobeDirect(ctx, uid, timeout, true, validate)
	}

	selfExe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("Cannot resolve tg executable path: %w", err)
	}
	if err := validateLinuxSudo(ctx); err != nil {
		return nil, err
	}

	logx.Infof("Log out and log back in once inside the desktop client within %d seconds. If logging out closes the client, reopen it and sign in; capture keeps waiting.", timeout)
	helperArgs := []string{"-n", "--", selfExe, "__uprobe",
		"--uid", strconv.FormatUint(uint64(uid), 10),
		"--timeout", strconv.Itoa(timeout),
	}
	if logx.Enabled(logx.Debug) {
		helperArgs = append(helperArgs, "--debug")
	}
	cmd := exec.CommandContext(ctx, "sudo", helperArgs...)
	// Prefer a graceful signal over immediate SIGKILL on cancellation so the
	// privileged helper can remove its tracefs uprobe and instance cleanly.
	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.EPERM) {
			return err
		}
		return nil
	}
	cmd.WaitDelay = 3 * time.Second
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("Cannot create Linux uprobe helper input pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("Cannot create Linux uprobe helper output pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("Linux uprobe key capture failed: %w", err)
	}

	material, protocolErr := serveUprobeHelper(stdout, stdin, validate)
	_ = stdin.Close()
	waitErr := cmd.Wait()
	if protocolErr != nil {
		if material != nil {
			material.Wipe()
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("Login key capture was canceled")
		}
		return nil, protocolErr
	}
	if waitErr != nil {
		if material != nil {
			material.Wipe()
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("Login key capture was canceled")
		}
		return nil, fmt.Errorf("Linux uprobe key capture failed: %w", waitErr)
	}
	if material == nil {
		return nil, fmt.Errorf("expected %d captured key bytes from uprobe helper, got 0", capturedMaterialLen)
	}
	return material, nil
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

// RunUprobeHelper runs the privileged kernel-uprobe helper (`tg __uprobe`).
// It exchanges validation requests with the unprivileged parent over
// stdin/stdout and writes the final material as one tagged frame.
func RunUprobeHelper(ctx context.Context, args []string) error {
	if os.Geteuid() != 0 {
		return errors.New("__uprobe helper requires root")
	}
	uid, timeout, debug, err := parseUprobeHelperArgs(args)
	if err != nil {
		return err
	}
	if debug {
		logx.SetLevel(logx.Debug)
	}
	validate := func(candidate *[capturedMaterialLen]byte) (bool, error) {
		return askValidateOver(os.Stdin, os.Stdout, candidate)
	}
	mat, err := captureLinuxUprobeDirect(ctx, uid, timeout, false, validate)
	if err != nil {
		return err
	}
	defer mat.Wipe()
	return emitUprobeResult(os.Stdout, mat)
}

func parseUprobeHelperArgs(args []string) (uint32, int, bool, error) {
	var uid uint32
	var haveUID bool
	var debug bool
	timeout := DefaultTimeout(MethodLogin)
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--uid":
			if i+1 >= len(args) {
				return 0, 0, false, errors.New("missing --uid value")
			}
			i++
			v, err := strconv.ParseUint(args[i], 10, 32)
			if err != nil || v == 0 {
				return 0, 0, false, fmt.Errorf("invalid --uid %q", args[i])
			}
			uid, haveUID = uint32(v), true
		case "--timeout":
			if i+1 >= len(args) {
				return 0, 0, false, errors.New("missing --timeout value")
			}
			i++
			v, err := strconv.Atoi(args[i])
			if err != nil || v <= 0 {
				return 0, 0, false, fmt.Errorf("invalid --timeout %q", args[i])
			}
			timeout = v
		case "--debug":
			debug = true
		default:
			return 0, 0, false, fmt.Errorf("unknown __uprobe flag %q", args[i])
		}
	}
	if !haveUID {
		return 0, 0, false, errors.New("__uprobe requires --uid")
	}
	return uid, timeout, debug, nil
}

// serveUprobeHelper handles validation frames from the privileged helper until
// it receives the final result frame or EOF.
func serveUprobeHelper(r io.Reader, w io.Writer, validate materialValidator) (*keys.Material, error) {
	for {
		tag, raw, ok, err := readUprobeFrame(r)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, nil
		}
		switch tag {
		case uprobeFrameValidate:
			valid, verr := validate(&raw)
			clear(raw[:])
			if verr != nil {
				logx.Debugf("Could not validate captured key material: %v", verr)
			}
			reply := byte(0)
			if valid {
				reply = 1
			}
			if err := writeAll(w, []byte{reply}); err != nil {
				return nil, fmt.Errorf("Cannot send validation reply to Linux uprobe helper: %w", err)
			}
		case uprobeFrameResult:
			mat := keys.MaterialFromBytes(raw)
			clear(raw[:])
			return mat, nil
		}
	}
}

func readUprobeFrame(r io.Reader) (byte, [capturedMaterialLen]byte, bool, error) {
	var tag [1]byte
	if _, err := io.ReadFull(r, tag[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return 0, [capturedMaterialLen]byte{}, false, nil
		}
		return 0, [capturedMaterialLen]byte{}, false, fmt.Errorf("Cannot read from Linux uprobe helper: %w", err)
	}
	if tag[0] != uprobeFrameValidate && tag[0] != uprobeFrameResult {
		return 0, [capturedMaterialLen]byte{}, false, fmt.Errorf("Invalid Linux uprobe helper frame %d", tag[0])
	}
	var raw [capturedMaterialLen]byte
	if _, err := io.ReadFull(r, raw[:]); err != nil {
		clear(raw[:])
		return 0, [capturedMaterialLen]byte{}, false, fmt.Errorf("Cannot read captured material from Linux uprobe helper: %w", err)
	}
	return tag[0], raw, true, nil
}

func askValidateOver(r io.Reader, w io.Writer, candidate *[capturedMaterialLen]byte) (bool, error) {
	if err := writeUprobeFrame(w, uprobeFrameValidate, candidate); err != nil {
		return false, fmt.Errorf("Cannot send captured material to tg: %w", err)
	}
	var reply [1]byte
	if _, err := io.ReadFull(r, reply[:]); err != nil {
		return false, fmt.Errorf("Cannot read validation reply from tg: %w", err)
	}
	switch reply[0] {
	case 0:
		return false, nil
	case 1:
		return true, nil
	default:
		return false, fmt.Errorf("Invalid validation reply %d", reply[0])
	}
}

func emitUprobeResult(w io.Writer, material *keys.Material) error {
	if err := writeUprobeFrame(w, uprobeFrameResult, material.Bytes()); err != nil {
		return fmt.Errorf("Cannot send captured material to tg: %w", err)
	}
	return nil
}

func writeUprobeFrame(w io.Writer, tag byte, payload *[capturedMaterialLen]byte) error {
	var frame [1 + capturedMaterialLen]byte
	frame[0] = tag
	copy(frame[1:], payload[:])
	defer clear(frame[1:])
	return writeAll(w, frame[:])
}

func writeAll(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}

type uprobeTarget struct {
	identity        *processIdentity
	fileOffset      uint64
	architecture    captureArch
	codeFingerprint [hookFingerprintLen]byte
}

func (t uprobeTarget) describe() string {
	return fmt.Sprintf("pid %d offset %#x", t.identity.pid, t.fileOffset)
}

type uprobeRequest struct {
	uid      uint32
	timeout  int
	validate materialValidator
	initial  *uprobeTarget
}

type cachedHook struct {
	dev  uint64
	ino  uint64
	hook hookLocation
}

func locateLinuxTarget(uid uint32, cache *cachedHook) (*uprobeTarget, error) {
	identity, err := findUserMainProcess(uid, paths.DesktopAppProcess())
	if err != nil {
		return nil, err
	}
	var hook hookLocation
	if cache != nil && cache.ino != 0 && cache.dev == identity.executableDev && cache.ino == identity.executableInode {
		hook = cache.hook
	} else {
		hook, err = findHook(identity.procExePath())
		if err != nil {
			return nil, err
		}
		if cache != nil {
			*cache = cachedHook{
				dev:  identity.executableDev,
				ino:  identity.executableInode,
				hook: hook,
			}
		}
	}
	if err := identity.verify(); err != nil {
		return nil, err
	}
	return &uprobeTarget{
		identity:        identity,
		fileOffset:      hook.fileOffset,
		architecture:    hook.architecture,
		codeFingerprint: hook.codeFingerprint,
	}, nil
}

func captureLinuxUprobeDirect(ctx context.Context, uid uint32, timeout int, announce bool, validate materialValidator) (*keys.Material, error) {
	target, err := locateLinuxTarget(uid, nil)
	if err != nil {
		return nil, err
	}
	if announce {
		logx.Infof("Log out and log back in once inside the desktop client within %d seconds.", timeout)
	}
	return uprobeCapture(ctx, uprobeRequest{
		uid:      uid,
		timeout:  timeout,
		validate: validate,
		initial:  target,
	})
}
