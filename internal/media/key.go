package media

import (
	"crypto/aes"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/logx"
	"github.com/thezzisu/tg/v2/internal/paths"
)

// Keys decrypt V2 .dat media of one account.
type Keys struct {
	// AES is the AES-128 key: the first 16 hex characters of
	// md5(code + account id), used as ASCII bytes, not hex-decoded.
	AES [16]byte
	// XOR is code & 0xff, applied to the tail section.
	XOR byte
}

// maxVerifySamples caps how many V2 files are sampled across a batch to rank
// kvcomm codes. Sampling is strided across the whole slice so rotated keys in
// newer months are represented alongside older months.
const maxVerifySamples = 16

// FindKeys derives the primary media key of the account whose media base is base.
func FindKeys(e env.Env, base string, samples []string) (Keys, error) {
	ring, err := findKeyRingMode(e, base, samples, true)
	if err != nil {
		return Keys{}, err
	}
	return ring[0], nil
}

// FindKeyRing derives all candidate V2 media keys from the account's kvcomm
// statistics, ordered from highest sample-verification score to lowest (ties
// broken by smallest code). When sampled files carry non-magic payloads (such
// as V2-wrapped AES-CBC stickers) or belong to an evicted code, all candidate
// keys are still returned so per-file DecryptV2Any PKCS#7 verification can
// match each file's key.
func FindKeyRing(e env.Env, base string, samples []string) ([]Keys, error) {
	return findKeyRingMode(e, base, samples, false)
}

func findKeyRingMode(e env.Env, base string, samples []string, requireSampleMatch bool) ([]Keys, error) {
	account := paths.AccountID(base)
	if account == "" {
		return nil, fmt.Errorf("cannot determine clean account id from path: %s", base)
	}
	candidates := paths.KVCommCandidateDirsForAccount(e.Home, base)
	var existing []string
	var codes []uint64
	var firstErr error
	for _, dir := range candidates {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			existing = append(existing, dir)
			if dc, err := kvcommCodes(dir); err == nil {
				codes = append(codes, dc...)
			} else if firstErr == nil {
				firstErr = err
			}
		}
	}
	if len(existing) == 0 {
		return nil, fmt.Errorf("kvcomm directory not found at %s", strings.Join(candidates, ", "))
	}
	slices.Sort(codes)
	codes = slices.Compact(codes)
	if len(codes) == 0 {
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, fmt.Errorf("no key_<code>_*.statistic file found in %s", strings.Join(existing, ", "))
	}
	return rankKeysFromCodes(codes, strings.Join(existing, ", "), account, samples, requireSampleMatch)
}

// SelectKeys picks the kvcomm code whose derived key decrypts the samples.
//
// The client can keep `key_<code>_*` files for several codes at once, so
// every distinct code is a candidate, scored by how many sample V2 heads
// decrypt to a known media signature. The highest score wins and ties go to
// the smallest code, so directory order never matters. Without a V2 sample
// the smallest code is used (with a warning when there are several):
// nothing the caller holds needs the key.
func SelectKeys(kvcommDir, accountID string, samples []string) (Keys, error) {
	codes, err := kvcommCodes(kvcommDir)
	if err != nil {
		return Keys{}, err
	}
	ring, err := rankKeysFromCodes(codes, kvcommDir, accountID, samples, true)
	if err != nil {
		return Keys{}, err
	}
	return ring[0], nil
}

func rankKeysFromCodes(codes []uint64, label, accountID string, samples []string, requireSampleMatch bool) ([]Keys, error) {
	heads, err := readV2Heads(samples)
	if err != nil {
		return nil, err
	}
	if len(heads) == 0 {
		if len(codes) > 1 {
			logx.Warnf("%d media key codes found and no V2 media to verify them; using the smallest first", len(codes))
		}
		ring := make([]Keys, len(codes))
		for i, code := range codes {
			ring[i] = KeysFor(code, accountID)
		}
		return ring, nil
	}
	type scored struct {
		key   Keys
		score int
	}
	ranked := make([]scored, len(codes))
	bestScore := 0
	for i, code := range codes {
		k := KeysFor(code, accountID)
		score := 0
		for _, h := range heads {
			if decryptsHead(h, k) {
				score++
			}
		}
		ranked[i] = scored{key: k, score: score}
		if score > bestScore {
			bestScore = score
		}
	}
	if bestScore == 0 {
		if requireSampleMatch {
			return nil, fmt.Errorf("none of the %d media key codes in %s decrypts the cached media (%d V2 files checked)", len(codes), label, len(heads))
		}
		ring := make([]Keys, len(codes))
		for i, code := range codes {
			ring[i] = KeysFor(code, accountID)
		}
		return ring, nil
	}
	slices.SortStableFunc(ranked, func(a, b scored) int {
		return b.score - a.score
	})
	ring := make([]Keys, len(ranked))
	for i, r := range ranked {
		ring[i] = r.key
	}
	return ring, nil
}

// KeysFor derives the keys for one kvcomm code.
func KeysFor(code uint64, accountID string) Keys {
	sum := md5.Sum([]byte(strconv.FormatUint(code, 10) + accountID))
	var k Keys
	copy(k.AES[:], hex.EncodeToString(sum[:])[:16])
	k.XOR = byte(code)
	return k
}

// kvcommCodes returns every distinct code from `key_<code>_*.statistic`
// names, ascending.
func kvcommCodes(dir string) ([]uint64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("cannot read kvcomm dir: %w", err)
	}
	var codes []uint64
	for _, e := range entries {
		if code, ok := kvcommCode(e.Name()); ok {
			codes = append(codes, code)
		}
	}
	slices.Sort(codes)
	codes = slices.Compact(codes)
	if len(codes) == 0 {
		return nil, fmt.Errorf("no key_<code>_*.statistic file found in %s", dir)
	}
	return codes, nil
}

// kvcommCode extracts the code from a name such as
// `key_1020215821_4066646301_1_..._input.statistic`. Like the Rust reader it
// only requires the `key_<digits>_` prefix.
func kvcommCode(name string) (uint64, bool) {
	rest, ok := strings.CutPrefix(name, "key_")
	if !ok {
		return 0, false
	}
	digits, _, ok := strings.Cut(rest, "_")
	if !ok {
		return 0, false
	}
	// Rust's u64 parse accepted one leading '+'; ParseUint does not.
	code, err := strconv.ParseUint(strings.TrimPrefix(digits, "+"), 10, 64)
	return code, err == nil
}

// readV2Heads samples up to maxVerifySamples V2 first-AES-blocks across
// samples, striding evenly when samples is large so both older and newer months
// contribute to key ranking.
func readV2Heads(samples []string) ([][aes.BlockSize]byte, error) {
	if len(samples) == 0 {
		return nil, nil
	}
	order := make([]int, 0, len(samples))
	if len(samples) <= maxVerifySamples {
		for i := range samples {
			order = append(order, i)
		}
	} else {
		seen := make([]bool, len(samples))
		for k := 0; k < maxVerifySamples; k++ {
			idx := k * (len(samples) - 1) / (maxVerifySamples - 1)
			if !seen[idx] {
				seen[idx] = true
				order = append(order, idx)
			}
		}
		for i := range samples {
			if !seen[i] {
				order = append(order, i)
			}
		}
	}
	var heads [][aes.BlockSize]byte
	for _, idx := range order {
		buf, err := readPrefix(samples[idx], v2HeaderLen+aes.BlockSize)
		if err != nil {
			return nil, err
		}
		if len(buf) == v2HeaderLen+aes.BlockSize && IsV2(buf) {
			heads = append(heads, [aes.BlockSize]byte(buf[v2HeaderLen:]))
			if len(heads) == maxVerifySamples {
				break
			}
		}
	}
	return heads, nil
}

func readPrefix(path string, n int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	defer f.Close()
	buf := make([]byte, n)
	got, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return buf[:got], nil
}

func decryptsHead(head [aes.BlockSize]byte, k Keys) bool {
	return DetectExt(decryptECB(head[:], k.AES[:])) != "bin"
}

// FileIsV2 reports whether the file at path starts with the V2 magic,
// whatever its extension.
func FileIsV2(path string) (bool, error) {
	buf, err := readPrefix(path, len(v2Magic))
	if err != nil {
		return false, err
	}
	return IsV2(buf), nil
}
