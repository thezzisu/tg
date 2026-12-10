//go:build windows && amd64

package capture

import (
	"testing"
	"unsafe"
)

func TestAMD64ContextAndDebugEventLayout(t *testing.T) {
	if got := unsafe.Sizeof(amd64Context{}); got != 0x4d0 {
		t.Fatalf("sizeof(amd64Context) = %#x, want 0x4d0", got)
	}
	var c amd64Context
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"ContextFlags", unsafe.Offsetof(c.ContextFlags), 0x30},
		{"EFlags", unsafe.Offsetof(c.EFlags), 0x44},
		{"Dr0", unsafe.Offsetof(c.Dr0), 0x48},
		{"Dr6", unsafe.Offsetof(c.Dr6), 0x68},
		{"Dr7", unsafe.Offsetof(c.Dr7), 0x70},
		{"Rcx", unsafe.Offsetof(c.Rcx), 0x80},
		{"Rdx", unsafe.Offsetof(c.Rdx), 0x88},
		{"R8", unsafe.Offsetof(c.R8), 0xb8},
		{"R9", unsafe.Offsetof(c.R9), 0xc0},
		{"Rip", unsafe.Offsetof(c.Rip), 0xf8},
		{"FltSave", unsafe.Offsetof(c.FltSave), 0x100},
		{"VectorRegister", unsafe.Offsetof(c.VectorRegister), 0x300},
	}
	for _, tc := range checks {
		if tc.got != tc.want {
			t.Errorf("offsetof(%s) = %#x, want %#x", tc.name, tc.got, tc.want)
		}
	}

	aligned, backing := newAlignedAMD64Context()
	if uintptr(unsafe.Pointer(aligned))%16 != 0 || len(backing) < int(unsafe.Sizeof(amd64Context{})) {
		t.Fatalf("newAlignedAMD64Context returned unaligned pointer %#x (backing=%d)", uintptr(unsafe.Pointer(aligned)), len(backing))
	}

	if got := unsafe.Sizeof(debugEvent{}); got != 0xb0 {
		t.Fatalf("sizeof(debugEvent) = %#x, want 0xb0", got)
	}
}
