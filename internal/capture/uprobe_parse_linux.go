//go:build linux

package capture

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
)

// uprobeMaterialWords is the number of 64-bit words that span the 32-byte
// account material. Reading four fixed x64 fetch args and reassembling them is
// simpler to parse out of trace_pipe than a single array fetch arg whose text
// formatting varies between kernels.
const uprobeMaterialWords = capturedMaterialLen / 8

// uprobeMaterialFetches returns the tracefs fetch expressions for the account
// material pointer and its byte length. The cipher configuration setter's
// second argument is a WCDB UnsafeData passed by pointer (rsi on x86_64, x1 on
// AArch64): its data pointer lives at +8 and its length at +16. The fetch
// expressions therefore point at those structure members; buildFetchArgs adds
// the extra dereference needed to read the material bytes themselves.
func uprobeMaterialFetches(arch captureArch) (ptrExpr, lenExpr string, ok bool) {
	switch arch {
	case archX8664:
		return "+8(%si)", "+16(%si)", true
	case archAarch64:
		return "+8(%x1)", "+16(%x1)", true
	default:
		return "", "", false
	}
}

// buildFetchArgs builds the fetch-arg suffix of a uprobe definition: four
// 64-bit reads of the material buffer plus its length. The pointer expression
// resolves the UnsafeData member that holds the buffer address, and the outer
// +N(...) dereferences it. All reads happen in kernel context at the probe hit,
// so the bytes are copied while they are still live.
func buildFetchArgs(ptrExpr, lenExpr string) string {
	var b strings.Builder
	for i := 0; i < uprobeMaterialWords; i++ {
		fmt.Fprintf(&b, "w%d=+%d(%s):x64 ", i, i*8, ptrExpr)
	}
	fmt.Fprintf(&b, "len=%s:u64", lenExpr)
	return b.String()
}

// capturedHit is the parsed payload of one uprobe trace line.
type capturedHit struct {
	words  [uprobeMaterialWords]uint64
	length uint64
}

// materialBytes reassembles the 32-byte account material from the per-word
// reads. Both supported architectures are little-endian, so each 64-bit word
// is written back in little-endian order.
func (h capturedHit) materialBytes() [capturedMaterialLen]byte {
	var b [capturedMaterialLen]byte
	for i, w := range h.words {
		binary.LittleEndian.PutUint64(b[i*8:], w)
	}
	return b
}

// parseTraceLine parses a single trace_pipe line emitted by the capture
// uprobe. It returns the hit and true only when every material word and the
// length field are present; other lines (headers, comments, unrelated events)
// return ok=false. It does not enforce the length here so the caller can
// distinguish a wrong-shaped hit from a parse failure.
func parseTraceLine(line string) (capturedHit, bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return capturedHit{}, false
	}
	var (
		hit     capturedHit
		seen    [uprobeMaterialWords]bool
		haveLen bool
	)
	for _, field := range strings.Fields(line) {
		key, value, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		switch {
		case key == "len":
			v, err := parseHitUint(value)
			if err != nil {
				return capturedHit{}, false
			}
			hit.length = v
			haveLen = true
		case strings.HasPrefix(key, "w"):
			idx, err := strconv.Atoi(key[1:])
			if err != nil || idx < 0 || idx >= uprobeMaterialWords {
				continue
			}
			v, err := parseHitUint(value)
			if err != nil {
				return capturedHit{}, false
			}
			hit.words[idx] = v
			seen[idx] = true
		}
	}
	if !haveLen {
		return capturedHit{}, false
	}
	for _, s := range seen {
		if !s {
			return capturedHit{}, false
		}
	}
	return hit, true
}

// parseHitUint reads a fetch-arg value, which tracefs prints in hex with a 0x
// prefix but which older kernels may print in decimal.
func parseHitUint(s string) (uint64, error) {
	if hex, ok := strings.CutPrefix(s, "0x"); ok {
		return strconv.ParseUint(hex, 16, 64)
	}
	return strconv.ParseUint(s, 10, 64)
}
