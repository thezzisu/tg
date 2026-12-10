//go:build windows

package paths

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// RestrictPrivate gives the current account, SYSTEM and local administrators
// access. New children of a private directory inherit its protection.
func RestrictPrivate(path string, mode fs.FileMode) error {
	return setPrivateACL(path, mode, false)
}

// OpenSharedRead opens path for reading while permitting concurrent writers and
// renames/deletes by the live desktop client.
func OpenSharedRead(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

func createPrivateDir(path string) error {
	err := setPrivateACL(path, 0o700, true)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) || errors.Is(err, windows.ERROR_FILE_EXISTS) {
		return fs.ErrExist
	}
	if errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return fs.ErrNotExist
	}
	return err
}

func CreatePrivateTempDir(parent, prefix string) (string, error) {
	for range 32 {
		var suffix [12]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			return "", err
		}
		path := filepath.Join(parent, prefix+hex.EncodeToString(suffix[:]))
		if err := createPrivateDir(path); err != nil {
			if errors.Is(err, fs.ErrExist) {
				continue
			}
			return "", err
		}
		return path, nil
	}
	return "", errors.New("cannot create unique private directory")
}

func CreatePrivateTempFile(dir, pattern string) (*os.File, error) {
	base := filepath.Base(pattern)
	if base == "" || base == "." || base == string(filepath.Separator) {
		base = "tmp-*"
	}
	patternPrefix, patternSuffix, _ := strings.Cut(base, "*")
	for range 32 {
		var suffix [12]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			return nil, err
		}
		path := filepath.Join(dir, patternPrefix+hex.EncodeToString(suffix[:])+patternSuffix)
		f, err := CreatePrivateFile(path, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return f, err
	}
	return nil, errors.New("cannot create unique private temporary file")
}

func CreatePrivateFile(path string, mode fs.FileMode) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	sd, err := privateSecurityDescriptor(mode)
	if err != nil {
		return nil, err
	}
	attributes := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE,
		0, &attributes,
		windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
}

func ReplaceFile(source, destination string) error {
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(destination)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

func privateSecurityDescriptor(mode fs.FileMode) (*windows.SECURITY_DESCRIPTOR, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	inherit := ""
	if mode&0o100 != 0 {
		inherit = "OICI"
	}
	sddl := fmt.Sprintf("O:%[2]sG:SYD:P(A;%[1]s;FA;;;SY)(A;%[1]s;FA;;;BA)(A;%[1]s;FA;;;%[2]s)", inherit, user.User.Sid)
	return windows.SecurityDescriptorFromString(sddl)
}

func setPrivateACL(path string, mode fs.FileMode, create bool) error {
	sd, err := privateSecurityDescriptor(mode)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	if create {
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return err
		}
		attributes := windows.SecurityAttributes{
			Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
			SecurityDescriptor: sd,
		}
		return windows.CreateDirectory(name, &attributes)
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

func CheckPrivateAccess(path string, info fs.FileInfo, _ fs.FileMode) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	trusted := func(sid *windows.SID) bool {
		return sid != nil && (sid.Equals(user.User.Sid) || sid.IsWellKnown(windows.WinLocalSystemSid) ||
			sid.IsWellKnown(windows.WinBuiltinAdministratorsSid))
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return fmt.Errorf("cannot inspect %s owner: %w", path, err)
	}
	if !trusted(owner) {
		return fmt.Errorf("%s has an untrusted owner", path)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("cannot inspect %s access control list: %w", path, err)
	}
	if dacl == nil {
		return fmt.Errorf("%s has no private access control list", path)
	}
	for i := uint16(0); i < dacl.AceCount; i++ {
		var rawACE *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, uint32(i), &rawACE); err != nil {
			return err
		}
		ace := (*windows.ACE_HEADER)(unsafe.Pointer(rawACE))
		if ace.AceFlags&windows.INHERIT_ONLY_ACE != 0 && !info.IsDir() {
			continue
		}
		switch ace.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			continue
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			allow := (*windows.ACCESS_ALLOWED_ACE)(unsafe.Pointer(rawACE))
			if !trusted((*windows.SID)(unsafe.Pointer(&allow.SidStart))) {
				return fmt.Errorf("%s grants access outside the current account, SYSTEM and administrators", path)
			}
		default:
			return fmt.Errorf("%s has an unsupported access control entry", path)
		}
	}
	return nil
}

func RestoreInvokingUserOwnership(string) error { return nil }
