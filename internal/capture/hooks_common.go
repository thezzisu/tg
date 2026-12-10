package capture

import (
	"bytes"
	"fmt"
)

const (
	capturedMaterialLen = 32
	hookFingerprintLen  = 16
)

type sectionData struct {
	address    uint64
	fileOffset uint64
	data       []byte
}

func findX86RIPRefs(text *sectionData, opcode [3]byte, target uint64) []int {
	var out []int
	if len(text.data) < 7 {
		return out
	}
	limit := len(text.data) - 7
	for offset := 0; offset <= limit; {
		idx := bytes.Index(text.data[offset:], opcode[:])
		if idx < 0 {
			break
		}
		pos := offset + idx
		if pos > limit {
			break
		}
		if disp, ok := readI32(text.data, pos+3); ok {
			if addr, ok := addSigned(text.address+uint64(pos)+7, int64(disp)); ok && addr == target {
				out = append(out, pos)
			}
		}
		offset = pos + 1
	}
	return out
}

func singleHook(candidates map[uint64]bool, architecture string) (uint64, error) {
	switch len(candidates) {
	case 1:
		for addr := range candidates {
			return addr, nil
		}
	case 0:
		return 0, fmt.Errorf(
			"Cannot locate the %s account-material hook from the cipher configuration anchor", architecture)
	}
	return 0, fmt.Errorf(
		"Found %d possible %s account-material hooks; refusing an ambiguous capture", len(candidates), architecture)
}

func findBytes(haystack, needle []byte) []int {
	var out []int
	if len(needle) == 0 || len(haystack) < len(needle) {
		return out
	}
	for offset := 0; offset+len(needle) <= len(haystack); {
		idx := bytes.Index(haystack[offset:], needle)
		if idx < 0 {
			break
		}
		pos := offset + idx
		out = append(out, pos)
		offset = pos + 1
	}
	return out
}

func bytesEqual(data []byte, offset int, needle []byte) bool {
	if offset < 0 || offset+len(needle) > len(data) {
		return false
	}
	return bytes.Equal(data[offset:offset+len(needle)], needle)
}

func addSigned(base uint64, displacement int64) (uint64, bool) {
	if displacement >= 0 {
		v := base + uint64(displacement)
		if v < base {
			return 0, false
		}
		return v, true
	}
	d := uint64(-displacement)
	if d > base {
		return 0, false
	}
	return base - d, true
}

func readI32(data []byte, offset int) (int32, bool) {
	if offset < 0 || offset+4 > len(data) {
		return 0, false
	}
	return int32(uint32(data[offset]) | uint32(data[offset+1])<<8 |
		uint32(data[offset+2])<<16 | uint32(data[offset+3])<<24), true
}
