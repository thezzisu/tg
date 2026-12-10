//go:build windows && !amd64

package capture

import (
	"context"
	"fmt"
	"runtime"

	"github.com/thezzisu/tg/v2/internal/keys"
)

type winCaptureRequest struct {
	identity        *winProcessIdentity
	hookRVA         uint32
	codeFingerprint [hookFingerprintLen]byte
	timeout         int
	validate        func(*[32]byte) bool
}

func hwBreakpointCapture(_ context.Context, _ winCaptureRequest) (*keys.Material, error) {
	return nil, fmt.Errorf("Windows login key capture currently supports amd64; running on %s", runtime.GOARCH)
}
