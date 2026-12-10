package store

import (
	"errors"
	"os"

	"github.com/thezzisu/tg/v2/internal/paths"
	"golang.org/x/sys/unix"
)

func cloneFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := paths.CreatePrivateFile(dst, 0o600)
	if err != nil {
		return err
	}
	err = unix.IoctlFileClone(int(out.Fd()), int(in.Fd()))
	closeErr := out.Close()
	if err == nil {
		return closeErr
	}
	if closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EXDEV) ||
		errors.Is(err, unix.ENOTTY) || errors.Is(err, unix.EINVAL) ||
		errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM) {
		if err := os.Remove(dst); err != nil {
			return err
		}
		return copySnapshotFile(src, dst)
	}
	return err
}
