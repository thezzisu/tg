package store

import (
	"errors"
	"os"

	"github.com/thezzisu/tg/v2/internal/paths"
	"golang.org/x/sys/unix"
)

func cloneFile(src, dst string) error {
	err := unix.Clonefile(src, dst, unix.CLONE_NOFOLLOW)
	if err == nil {
		if err := paths.RestrictPrivate(dst, 0o600); err != nil {
			return errors.Join(err, os.Remove(dst))
		}
		return nil
	}
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EXDEV) ||
		errors.Is(err, unix.EPERM) {
		if removeErr := os.Remove(dst); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return errors.Join(err, removeErr)
		}
		return copySnapshotFile(src, dst)
	}
	return err
}
