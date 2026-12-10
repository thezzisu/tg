//go:build !windows

package paths

import (
	"fmt"
	"io/fs"
	"os"
	"strconv"
)

func createPrivateDir(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil {
		return err
	}
	return os.Chmod(path, 0o700)
}

func CreatePrivateTempDir(parent, prefix string) (string, error) {
	return os.MkdirTemp(parent, prefix)
}

func CreatePrivateTempFile(dir, pattern string) (*os.File, error) {
	return os.CreateTemp(dir, pattern)
}

func CreatePrivateFile(path string, mode fs.FileMode) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, mode)
}

func ReplaceFile(source, destination string) error {
	return os.Rename(source, destination)
}

func RestrictPrivate(path string, mode fs.FileMode) error { return os.Chmod(path, mode) }

func OpenSharedRead(path string) (*os.File, error) { return os.Open(path) }

func CheckPrivateAccess(path string, info fs.FileInfo, max fs.FileMode) error {
	if mode := info.Mode().Perm(); mode & ^max != 0 {
		return fmt.Errorf("%s has mode %o; expected at most %o", path, mode, max)
	}
	return nil
}

func RestoreInvokingUserOwnership(path string) error {
	uid, uidErr := strconv.Atoi(os.Getenv("SUDO_UID"))
	gid, gidErr := strconv.Atoi(os.Getenv("SUDO_GID"))
	if uidErr != nil || gidErr != nil {
		return nil
	}
	return os.Chown(path, uid, gid)
}
