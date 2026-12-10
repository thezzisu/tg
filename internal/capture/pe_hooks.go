package capture

import (
	"debug/pe"
	"encoding/binary"
	"fmt"

	"github.com/thezzisu/tg/v2/internal/paths"
)

// On Windows x64 (Microsoft x64 ABI), the first two integer/pointer arguments
// pass in RCX and RDX (mirroring System V's RDI and RSI on Linux x86_64):
//
//   lea rcx, [rip + disp_to_global]   ; 48 8d 0d <disp32>
//   lea rdx, [rip + disp_to_anchor]   ; 48 8d 15 <disp32>
//
// The account-material configuration setter is the unique other function in
// .pdata that loads that global configuration name slot into RDX (`lea rdx,
// [rip + disp_to_global]`). The PE image is only read, never executed.

var (
	winX64LeaRCX = [3]byte{0x48, 0x8d, 0x0d}
	winX64LeaRDX = [3]byte{0x48, 0x8d, 0x15}
)

const peUnwindFlagChainInfo = 0x4

type peHookLocation struct {
	rva             uint32
	codeFingerprint [hookFingerprintLen]byte
}

type peRuntimeFunction struct {
	begin      uint32
	end        uint32
	unwindData uint32
}

type peUnwindTable struct {
	entries []peRuntimeFunction
	rdata   *sectionData
}

// findPEHook parses a Windows x86_64 PE module, locates the account-material
// hook RVA from the cipher configuration anchor, and returns its RVA and
// 16-byte entry code fingerprint for live memory verification at attach time.
func findPEHook(dllPath string) (peHookLocation, error) {
	f, err := pe.Open(dllPath)
	if err != nil {
		return peHookLocation{}, fmt.Errorf("Cannot open desktop client PE module %s: %w", dllPath, err)
	}
	defer f.Close()

	if f.Machine != pe.IMAGE_FILE_MACHINE_AMD64 {
		return peHookLocation{}, fmt.Errorf("Unsupported Windows desktop client architecture: %#x", f.Machine)
	}

	text, err := peSectionBytes(f, ".text")
	if err != nil {
		return peHookLocation{}, err
	}
	rdata, err := peSectionBytes(f, ".rdata")
	if err != nil {
		return peHookLocation{}, err
	}
	pdata, err := peSectionBytes(f, ".pdata")
	if err != nil {
		return peHookLocation{}, err
	}
	dataSec := f.Section(".data")
	if dataSec == nil {
		return peHookLocation{}, fmt.Errorf("Desktop client PE module is missing .data")
	}
	dataStart := uint64(dataSec.VirtualAddress)
	dataSpan := uint64(dataSec.VirtualSize)
	if uint64(dataSec.Size) > dataSpan {
		dataSpan = uint64(dataSec.Size)
	}
	dataEnd := dataStart + dataSpan

	unwind, err := parsePEUnwindTable(pdata.data, rdata)
	if err != nil {
		return peHookLocation{}, err
	}

	hookRVA, err := findWinX64Hook(text, rdata, dataStart, dataEnd, unwind)
	if err != nil {
		return peHookLocation{}, err
	}

	if uint64(hookRVA) < text.address {
		return peHookLocation{}, fmt.Errorf("Located PE hook precedes the .text section")
	}
	rel := uint64(hookRVA) - text.address
	if rel+hookFingerprintLen > uint64(len(text.data)) {
		return peHookLocation{}, fmt.Errorf("Located PE hook falls outside the .text section")
	}
	var fp [hookFingerprintLen]byte
	copy(fp[:], text.data[rel:rel+hookFingerprintLen])
	return peHookLocation{
		rva:             hookRVA,
		codeFingerprint: fp,
	}, nil
}

func peSectionBytes(f *pe.File, name string) (*sectionData, error) {
	s := f.Section(name)
	if s == nil {
		return nil, fmt.Errorf("Desktop client PE module is missing %s", name)
	}
	data, err := s.Data()
	if err != nil {
		return nil, fmt.Errorf("Cannot read PE section %s: %w", name, err)
	}
	if s.VirtualSize > 0 && uint64(len(data)) > uint64(s.VirtualSize) {
		data = data[:s.VirtualSize]
	}
	return &sectionData{
		address:    uint64(s.VirtualAddress),
		fileOffset: uint64(s.Offset),
		data:       data,
	}, nil
}

func parsePEUnwindTable(pdata []byte, rdata *sectionData) (*peUnwindTable, error) {
	if len(pdata) < 12 {
		return nil, fmt.Errorf("Desktop client PE .pdata section is empty")
	}
	entries := make([]peRuntimeFunction, 0, len(pdata)/12)
	for off := 0; off+12 <= len(pdata); off += 12 {
		b := binary.LittleEndian.Uint32(pdata[off : off+4])
		e := binary.LittleEndian.Uint32(pdata[off+4 : off+8])
		u := binary.LittleEndian.Uint32(pdata[off+8 : off+12])
		if b == 0 && e == 0 {
			break
		}
		entries = append(entries, peRuntimeFunction{begin: b, end: e, unwindData: u})
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("Desktop client PE .pdata has no runtime functions")
	}
	return &peUnwindTable{entries: entries, rdata: rdata}, nil
}

// functionStart resolves the root entry RVA of the function covering rva,
// following chained RUNTIME_FUNCTION / UNW_FLAG_CHAININFO records when present.
func (u *peUnwindTable) functionStart(rva uint32) (uint32, error) {
	fn, ok := u.lookup(rva)
	if !ok {
		return 0, fmt.Errorf("No PE .pdata runtime function covers RVA %#x", rva)
	}
	for range 16 {
		if fn.unwindData&1 != 0 {
			parentRVA := fn.unwindData &^ 1
			parent, err := u.readRuntimeFunctionInRData(parentRVA)
			if err != nil {
				return 0, err
			}
			fn = parent
			continue
		}
		parent, chained, err := u.chainedParent(fn.unwindData)
		if err != nil {
			return 0, err
		}
		if !chained {
			return fn.begin, nil
		}
		fn = parent
	}
	return 0, fmt.Errorf("PE .pdata unwind chain exceeded depth limit at RVA %#x", rva)
}

func (u *peUnwindTable) lookup(rva uint32) (peRuntimeFunction, bool) {
	lo, hi := 0, len(u.entries)
	for lo < hi {
		mid := (lo + hi) / 2
		if u.entries[mid].begin <= rva {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == 0 {
		return peRuntimeFunction{}, false
	}
	fn := u.entries[lo-1]
	if rva < fn.begin || rva >= fn.end {
		return peRuntimeFunction{}, false
	}
	return fn, true
}

func (u *peUnwindTable) readRuntimeFunctionInRData(rva uint32) (peRuntimeFunction, error) {
	if u.rdata == nil || uint64(rva) < u.rdata.address {
		return peRuntimeFunction{}, fmt.Errorf("Chained PE runtime function %#x precedes .rdata", rva)
	}
	off := uint64(rva) - u.rdata.address
	if off+12 > uint64(len(u.rdata.data)) {
		return peRuntimeFunction{}, fmt.Errorf("Chained PE runtime function %#x falls outside .rdata", rva)
	}
	b := u.rdata.data[off : off+12]
	return peRuntimeFunction{
		begin:      binary.LittleEndian.Uint32(b[0:4]),
		end:        binary.LittleEndian.Uint32(b[4:8]),
		unwindData: binary.LittleEndian.Uint32(b[8:12]),
	}, nil
}

func (u *peUnwindTable) chainedParent(unwindInfoRVA uint32) (peRuntimeFunction, bool, error) {
	if u.rdata == nil || uint64(unwindInfoRVA) < u.rdata.address {
		return peRuntimeFunction{}, false, nil
	}
	off := uint64(unwindInfoRVA) - u.rdata.address
	if off+4 > uint64(len(u.rdata.data)) {
		return peRuntimeFunction{}, false, nil
	}
	flags := u.rdata.data[off] >> 3
	if flags&peUnwindFlagChainInfo == 0 {
		return peRuntimeFunction{}, false, nil
	}
	codeCount := uint64(u.rdata.data[off+2])
	alignedCodes := (codeCount + 1) &^ 1
	chainOff := off + 4 + alignedCodes*2
	if chainOff+12 > uint64(len(u.rdata.data)) {
		return peRuntimeFunction{}, false, fmt.Errorf("Truncated UNW_FLAG_CHAININFO at RVA %#x", unwindInfoRVA)
	}
	b := u.rdata.data[chainOff : chainOff+12]
	return peRuntimeFunction{
		begin:      binary.LittleEndian.Uint32(b[0:4]),
		end:        binary.LittleEndian.Uint32(b[4:8]),
		unwindData: binary.LittleEndian.Uint32(b[8:12]),
	}, true, nil
}

func findWinX64Hook(text, rdata *sectionData, dataStart, dataEnd uint64, unwind *peUnwindTable) (uint32, error) {
	candidates := map[uint64]bool{}
	for _, anchorOffset := range findBytes(rdata.data, paths.CipherConfigAnchor) {
		anchorRVA := rdata.address + uint64(anchorOffset)
		for _, firstRef := range findX86RIPRefs(text, winX64LeaRDX, anchorRVA) {
			if firstRef < 7 || !bytesEqual(text.data, firstRef-7, winX64LeaRCX[:]) {
				continue
			}
			disp, ok := readI32(text.data, firstRef-4)
			if !ok {
				continue
			}
			globalRVA, ok := addSigned(text.address+uint64(firstRef), int64(disp))
			if !ok || globalRVA < dataStart || globalRVA >= dataEnd {
				continue
			}
			anchorStart, err := unwind.functionStart(uint32(text.address + uint64(firstRef)))
			if err != nil {
				return 0, err
			}
			for _, secondRef := range findX86RIPRefs(text, winX64LeaRDX, globalRVA) {
				refRVA := uint32(text.address + uint64(secondRef))
				start, err := unwind.functionStart(refRVA)
				if err != nil {
					return 0, err
				}
				if start != anchorStart {
					candidates[uint64(start)] = true
				}
			}
		}
	}
	addr, err := singleHook(candidates, "Windows x86_64")
	if err != nil {
		return 0, err
	}
	return uint32(addr), nil
}
