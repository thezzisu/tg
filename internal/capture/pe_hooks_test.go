package capture

import (
	"encoding/binary"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/thezzisu/tg/v2/internal/paths"
)

func putRIPDisp(buf []byte, off int, instrRVA uint64, opcode [3]byte, targetRVA uint64) {
	copy(buf[off:off+3], opcode[:])
	disp := int32(int64(targetRVA) - int64(instrRVA+7))
	binary.LittleEndian.PutUint32(buf[off+3:off+7], uint32(disp))
}

func TestFindWinX64HookResolvesDirectAndChainedUnwind(t *testing.T) {
	const (
		textBase  = 0x1000
		rdataBase = 0x4000
		dataStart = 0x8000
		dataEnd   = 0x9000
		globalRVA = 0x8120
	)

	rdataBytes := make([]byte, 0x200)
	anchorOff := 0x40
	copy(rdataBytes[anchorOff:], paths.CipherConfigAnchor)
	anchorRVA := uint64(rdataBase + anchorOff)

	// Unwind info at rdata+0x100: normal (Version=1, Flags=0).
	// Unwind info at rdata+0x110: chained (Version=1, Flags=UNW_FLAG_CHAININFO=4, CountOfCodes=1)
	// pointing back to root function [0x1200, 0x1240).
	rdataBytes[0x100] = 0x01
	rdataBytes[0x110] = 0x01 | (peUnwindFlagChainInfo << 3)
	rdataBytes[0x112] = 1 // 1 unwind code -> padded to 2 codes (4 bytes)
	binary.LittleEndian.PutUint32(rdataBytes[0x118:0x11c], 0x1200)
	binary.LittleEndian.PutUint32(rdataBytes[0x11c:0x120], 0x1240)
	binary.LittleEndian.PutUint32(rdataBytes[0x120:0x124], rdataBase+0x100)

	rdata := &sectionData{address: rdataBase, data: rdataBytes}

	textBytes := make([]byte, 0x400)
	// Anchor init function at [0x1020, 0x1060):
	//   lea rcx, [rip + globalRVA]
	//   lea rdx, [rip + anchorRVA]
	putRIPDisp(textBytes, 0x28, textBase+0x28, winX64LeaRCX, globalRVA)
	putRIPDisp(textBytes, 0x2f, textBase+0x2f, winX64LeaRDX, anchorRVA)

	// Target hook function root [0x1200, 0x1240), with a chained tail block
	// [0x1280, 0x12c0) that references globalRVA via `lea rdx, [rip + globalRVA]`.
	putRIPDisp(textBytes, 0x290, textBase+0x290, winX64LeaRDX, globalRVA)
	text := &sectionData{address: textBase, data: textBytes}

	var pdata [3 * 12]byte
	// Entry 0: [0x1020, 0x1060)
	binary.LittleEndian.PutUint32(pdata[0:4], 0x1020)
	binary.LittleEndian.PutUint32(pdata[4:8], 0x1060)
	binary.LittleEndian.PutUint32(pdata[8:12], rdataBase+0x100)
	// Entry 1: [0x1200, 0x1240) (hook root)
	binary.LittleEndian.PutUint32(pdata[12:16], 0x1200)
	binary.LittleEndian.PutUint32(pdata[16:20], 0x1240)
	binary.LittleEndian.PutUint32(pdata[20:24], rdataBase+0x100)
	// Entry 2: [0x1280, 0x12c0) (chained tail of 0x1200)
	binary.LittleEndian.PutUint32(pdata[24:28], 0x1280)
	binary.LittleEndian.PutUint32(pdata[28:32], 0x12c0)
	binary.LittleEndian.PutUint32(pdata[32:36], rdataBase+0x110)

	unwind, err := parsePEUnwindTable(pdata[:], rdata)
	if err != nil {
		t.Fatal(err)
	}
	got, err := findWinX64Hook(text, rdata, dataStart, dataEnd, unwind)
	if err != nil {
		t.Fatalf("findWinX64Hook failed: %v", err)
	}
	if got != 0x1200 {
		t.Fatalf("hook RVA = %#x, want 0x1200", got)
	}

	// Out-of-.data global slot must be rejected.
	if _, err := findWinX64Hook(text, rdata, 0x9000, 0xa000, unwind); err == nil {
		t.Fatal("expected error when global slot falls outside .data")
	}
}

// TestResolvesExternalClientPE is an opt-in integration check against a real
// Windows client DLL. Set TG_TEST_CLIENT_PE (and optionally
// TG_TEST_EXPECTED_PE_HOOK) to run it on any OS.
func TestResolvesExternalClientPE(t *testing.T) {
	path := os.Getenv("TG_TEST_CLIENT_PE")
	if path == "" {
		t.Skip("set TG_TEST_CLIENT_PE to run the PE hook-location integration test")
	}
	hook, err := findPEHook(path)
	if err != nil {
		t.Fatal(err)
	}
	if expected := os.Getenv("TG_TEST_EXPECTED_PE_HOOK"); expected != "" {
		want, err := strconv.ParseUint(strings.TrimPrefix(expected, "0x"), 16, 32)
		if err != nil {
			t.Fatal(err)
		}
		if hook.rva != uint32(want) {
			t.Fatalf("PE hook RVA = %#x, want %#x", hook.rva, uint32(want))
		}
	}
}
