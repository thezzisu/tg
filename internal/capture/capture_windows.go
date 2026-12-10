//go:build windows

package capture

import (
	"context"
	"fmt"

	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/keys"
	"github.com/thezzisu/tg/v2/internal/logx"
	"github.com/thezzisu/tg/v2/internal/paths"
)

func loginCapture(ctx context.Context, e env.Env, dbDir string, timeout int, backend loginBackend) (*keys.Material, error) {
	if backend == loginBackendLLDB {
		return nil, fmt.Errorf("`keys lldb-login` is the macOS LLDB fallback; on Windows run `tg keys login`")
	}

	identity, err := findCurrentUserMainProcess(paths.DesktopAppProcess(), paths.DesktopEngineDLL())
	if err != nil {
		return nil, err
	}
	hook, err := findPEHook(identity.module.path)
	if err != nil {
		return nil, err
	}
	if err := identity.verify(); err != nil {
		return nil, err
	}

	validate := func(candidate *[32]byte) bool {
		dirs, err := candidateStorages(e, dbDir)
		if err != nil || len(dirs) == 0 {
			return false
		}
		_, ok, err := firstMatchingStorage(dirs, candidate)
		return err == nil && ok
	}

	logx.Infof("Log out and log back in once inside the desktop client within %d seconds. If logging out closes the client, reopen it and sign in; capture keeps waiting.", timeout)
	return hwBreakpointCapture(ctx, winCaptureRequest{
		identity:        identity,
		hookRVA:         hook.rva,
		codeFingerprint: hook.codeFingerprint,
		timeout:         timeout,
		validate:        validate,
	})
}
