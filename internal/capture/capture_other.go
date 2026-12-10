//go:build !darwin && !linux && !windows

package capture

import (
	"context"
	"fmt"

	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/keys"
)

func loginCapture(_ context.Context, _ env.Env, _ string, _ int, _ loginBackend) (*keys.Material, error) {
	return nil, fmt.Errorf("Login key extraction is only supported on macOS, Linux, and Windows.")
}
