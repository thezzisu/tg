//go:build linux

package capture

import (
	"debug/elf"
	"fmt"
	"os"
)

// The account key material passes through the cipher configuration helper,
// which references a fixed configuration string. The hook is the function
// reached from the anchor's referencing function through a global cipher
// configuration slot. That slot is either dynamically relocated (.data.rel.ro)
// or runtime-initialized in .bss; instruction decoding validates every
// candidate, and the ELF is only read, never executed.

var (
	x8664LeaRSI = [3]byte{0x48, 0x8d, 0x35}
	x8664LeaRDI = [3]byte{0x48, 0x8d, 0x3d}
)

// addressRange is a half-open virtual address span.
type addressRange struct {
	start uint64
	end   uint64
}

// globalSlotChecker recognizes a global cipher configuration slot either by a
// dynamic relocation (older clients put the slot in .data.rel.ro) or by its
// presence in a writable allocated section (newer clients initialize it in
// .bss at runtime, so no relocation exists).
type globalSlotChecker struct {
	relocated map[uint64]bool
	writable  []addressRange
}

func (c globalSlotChecker) contains(addr uint64) bool {
	if c.relocated[addr] {
		return true
	}
	for _, r := range c.writable {
		if addr >= r.start && addr < r.end {
			return true
		}
	}
	return false
}

// writableDataRanges lists allocated, writable, non-TLS sections, where a
// global configuration slot can live.
func writableDataRanges(f *elf.File) []addressRange {
	var out []addressRange
	for _, s := range f.Sections {
		if s.Flags&elf.SHF_ALLOC == 0 || s.Flags&elf.SHF_WRITE == 0 || s.Flags&elf.SHF_TLS != 0 {
			continue
		}
		if s.Size == 0 {
			continue
		}
		out = append(out, addressRange{start: s.Addr, end: s.Addr + s.Size})
	}
	return out
}

type captureArch int

const (
	archX8664 captureArch = iota
	archAarch64
)

type hookLocation struct {
	architecture    captureArch
	fileOffset      uint64
	virtualAddress  uint64
	codeFingerprint [hookFingerprintLen]byte
}

// loadSegment is one PT_LOAD program header, reduced to the fields needed to
// map a virtual address back to a file offset.
type loadSegment struct {
	vaddr  uint64
	offset uint64
	filesz uint64
}

// findHook parses the desktop client binary, locates the account-material
// hook from the cipher configuration anchor, and returns its PT_LOAD file
// offset, virtual address, and a short code fingerprint used to re-verify the
// process at attach time.
func findHook(binaryPath string) (hookLocation, error) {
	file, err := os.Open(binaryPath)
	if err != nil {
		return hookLocation{}, fmt.Errorf("Cannot read desktop client binary: %w", err)
	}
	defer file.Close()

	f, err := elf.NewFile(file)
	if err != nil {
		return hookLocation{}, fmt.Errorf("Cannot parse desktop client ELF: %w", err)
	}

	var architecture captureArch
	switch f.Machine {
	case elf.EM_X86_64:
		architecture = archX8664
	case elf.EM_AARCH64:
		architecture = archAarch64
	default:
		return hookLocation{}, fmt.Errorf("Unsupported Linux desktop client architecture: %s", f.Machine)
	}

	text, err := sectionBytes(f, ".text")
	if err != nil {
		return hookLocation{}, err
	}
	rodata, err := sectionBytes(f, ".rodata")
	if err != nil {
		return hookLocation{}, err
	}
	ehFrame, err := sectionBytes(f, ".eh_frame")
	if err != nil {
		return hookLocation{}, err
	}
	ehFrameHdr, err := sectionBytes(f, ".eh_frame_hdr")
	if err != nil {
		return hookLocation{}, err
	}
	unwind := &unwindSections{
		ehFrameAddr:    ehFrame.address,
		ehFrame:        ehFrame.data,
		ehFrameHdrAddr: ehFrameHdr.address,
		ehFrameHdr:     ehFrameHdr.data,
		order:          f.ByteOrder,
	}
	relocations, err := relocationOffsets(f)
	if err != nil {
		return hookLocation{}, err
	}
	slots := globalSlotChecker{relocated: relocations, writable: writableDataRanges(f)}

	var virtualAddress uint64
	switch architecture {
	case archX8664:
		virtualAddress, err = findX8664Hook(text, rodata, slots, unwind)
	case archAarch64:
		virtualAddress, err = findAarch64Hook(text, rodata, slots, unwind)
	}
	if err != nil {
		return hookLocation{}, err
	}

	relative := virtualAddress - text.address
	if virtualAddress < text.address || relative >= uint64(len(text.data)) {
		return hookLocation{}, fmt.Errorf("Located hook falls outside the ELF text section")
	}
	if relative+hookFingerprintLen > uint64(len(text.data)) {
		return hookLocation{}, fmt.Errorf("Located hook has no complete code fingerprint")
	}
	fileOffset, err := elfFileOffsetForVA(f, virtualAddress)
	if err != nil {
		return hookLocation{}, err
	}
	var fingerprint [hookFingerprintLen]byte
	copy(fingerprint[:], text.data[relative:relative+hookFingerprintLen])
	return hookLocation{
		architecture:    architecture,
		fileOffset:      fileOffset,
		virtualAddress:  virtualAddress,
		codeFingerprint: fingerprint,
	}, nil
}

// elfFileOffsetForVA converts a hook's virtual address to the file offset a
// uprobe registers against, using the ELF loadable segments. The kernel
// matches a uprobe by file offset within the mapped inode, so the conversion
// goes through the program headers (PT_LOAD) rather than section headers.
func elfFileOffsetForVA(f *elf.File, va uint64) (uint64, error) {
	var segments []loadSegment
	for _, p := range f.Progs {
		if p.Type != elf.PT_LOAD {
			continue
		}
		segments = append(segments, loadSegment{
			vaddr:  p.Vaddr,
			offset: p.Off,
			filesz: p.Filesz,
		})
	}
	return fileOffsetFromSegments(segments, va)
}

// fileOffsetFromSegments converts a virtual address to a file offset using the
// loadable segments, the way the kernel maps an inode for a uprobe. Only the
// file-backed part of a segment (filesz) can carry a probe; an address in a
// segment's bss tail has no file offset.
func fileOffsetFromSegments(segments []loadSegment, va uint64) (uint64, error) {
	for _, s := range segments {
		if va < s.vaddr || va >= s.vaddr+s.filesz {
			continue
		}
		return s.offset + (va - s.vaddr), nil
	}
	return 0, fmt.Errorf("Virtual address %#x is not in any file-backed load segment", va)
}

func sectionBytes(f *elf.File, name string) (*sectionData, error) {
	s := f.Section(name)
	if s == nil {
		return nil, fmt.Errorf("Desktop client ELF is missing %s", name)
	}
	data, err := s.Data()
	if err != nil {
		return nil, fmt.Errorf("Cannot read ELF section %s: %w", name, err)
	}
	return &sectionData{address: s.Addr, data: data}, nil
}

// relocationOffsets collects the r_offset of every RELA entry (.rela.dyn and
// .rela.plt), i.e. every address the dynamic linker writes. A confirmed hook
// reaches its target through one of these relocated global data slots.
func relocationOffsets(f *elf.File) (map[uint64]bool, error) {
	out := map[uint64]bool{}
	found := false
	for _, s := range f.Sections {
		if s.Type != elf.SHT_RELA {
			continue
		}
		found = true
		data, err := s.Data()
		if err != nil {
			return nil, fmt.Errorf("Cannot read ELF relocation section %s: %w", s.Name, err)
		}
		// Elf64_Rela is r_offset(8) r_info(8) r_addend(8).
		for off := 0; off+24 <= len(data); off += 24 {
			out[f.ByteOrder.Uint64(data[off:off+8])] = true
		}
	}
	if !found {
		return nil, fmt.Errorf("Desktop client ELF has no dynamic relocation table")
	}
	return out, nil
}
