//go:build windows

package capture

import (
	"context"
	"fmt"

	"github.com/xiaotianxt/tg/internal/dict"
	"github.com/xiaotianxt/tg/internal/env"
	"github.com/xiaotianxt/tg/internal/keys"
	"github.com/xiaotianxt/tg/internal/logx"
)

// loginCapture (Windows) locates the running desktop client process and its
// loaded engine DLL, resolves the cipher-configuration hook RVA from the PE's
// .rdata/.text/.pdata sections, and captures the 32-byte account key material
// via a non-modifying CPU hardware execution breakpoint (DR0) during re-login.
func loginCapture(ctx context.Context, e env.Env, dbDir string, timeout int, backend loginBackend) (*keys.Material, error) {
	if backend == loginBackendLLDB {
		return nil, fmt.Errorf("`keys lldb-login` is the macOS LLDB fallback; on Windows run `tg keys login`")
	}

	identity, err := findCurrentUserMainProcess(dict.DesktopAppProcess(), dict.DesktopEngineDLL())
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

	logx.Infof("现在请在%s里退出登录,再重新登录一次(左下角设置 -> 退出登录,然后重新登录)。若客户端因此退出,重新打开并登录即可,命令会继续等待。请在 %d 秒内完成。", dict.AppLocalizedName, timeout)
	return hwBreakpointCapture(ctx, winCaptureRequest{
		identity:        identity,
		hookRVA:         hook.rva,
		codeFingerprint: hook.codeFingerprint,
		timeout:         timeout,
		validate:        validate,
	})
}
