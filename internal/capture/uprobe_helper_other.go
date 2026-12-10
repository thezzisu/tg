//go:build !linux

package capture

import (
	"context"
	"errors"
)

// RunUprobeHelper is only available on Linux.
func RunUprobeHelper(_ context.Context, _ []string) error {
	return errors.New("__uprobe is only supported on Linux")
}
