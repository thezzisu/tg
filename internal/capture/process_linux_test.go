//go:build linux

package capture

import (
	"os"
	"testing"
)

func TestCaptureIdentityPinsExecutableAndMountNamespace(t *testing.T) {
	uid := uint32(os.Getuid())
	id, err := captureIdentity(os.Getpid(), uid)
	if err != nil {
		t.Fatal(err)
	}
	if id.mountNSDev == 0 || id.mountNSIno == 0 {
		t.Fatalf("mount namespace = (%d, %d), want nonzero", id.mountNSDev, id.mountNSIno)
	}
	if id.executableInode == 0 {
		t.Fatalf("executable inode = %d, want nonzero", id.executableInode)
	}
	if err := id.verify(); err != nil {
		t.Fatalf("verify current process: %v", err)
	}

	changedNS := *id
	changedNS.mountNSIno++
	if err := changedNS.verify(); err == nil {
		t.Fatal("verify accepted a changed mount namespace")
	}

	changedExe := *id
	changedExe.executableInode++
	if err := changedExe.verify(); err == nil {
		t.Fatal("verify accepted a changed executable inode")
	}

	if _, err := captureIdentity(os.Getpid(), uid+1); err == nil {
		t.Fatal("captureIdentity accepted a mismatched uid")
	}
}
