//go:build windows

package paths

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestPrivateAccessWindows(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := EnsurePrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckPrivateAccess(dir, dirInfo, 0o700); err != nil {
		t.Fatalf("private dir rejected: %v", err)
	}

	path := filepath.Join(dir, "secret")
	f, err := CreatePrivateFile(path, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	tmp, err := CreatePrivateTempFile(dir, "replace-*.tmp")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = tmp.WriteString("updated")
	tmpPath := tmp.Name()
	_ = tmp.Close()
	if err := ReplaceFile(tmpPath, path); err != nil {
		t.Fatal(err)
	}
	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckPrivateAccess(path, fileInfo, 0o600); err != nil {
		t.Fatalf("private file rejected: %v", err)
	}

	// Untrusted inherit-only ACE on a directory must be rejected.
	sd, err := windows.SecurityDescriptorFromString("D:(A;OICIIO;FA;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	if err := CheckPrivateAccess(dir, dirInfo, 0o700); err == nil {
		t.Fatal("accepted Everyone inherit-only ACE on private dir")
	}
}
