package media

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
)

// Decrypted is the plaintext of a V2 .dat file.
type Decrypted struct {
	Data []byte
	// Format is classified from the AES section alone. WXGF means Data still
	// needs WXGFPartition and an HEVC conversion before export.
	Format Format
}

// DecryptV2 decrypts a V2 .dat file held in memory.
//
// Layout after the 15-byte header (magic, aesLen u32le, xorLen u32le, flag):
// an AES-128-ECB section of aesLen rounded up to a whole block (a full extra
// padding block when aesLen is block-aligned), a plaintext middle, and an
// xorLen-byte tail XORed with the key's XOR byte.
func DecryptV2(data []byte, k Keys) (Decrypted, error) {
	if len(data) < v2HeaderLen {
		return Decrypted{}, fmt.Errorf("file too small for V2 header: %d bytes", len(data))
	}
	if !IsV2(data) {
		return Decrypted{}, errors.New("not a V2 media file")
	}
	aesLen64 := int64(binary.LittleEndian.Uint32(data[6:10]))
	xorLen64 := int64(binary.LittleEndian.Uint32(data[10:14]))
	aesCipherLen64 := (aesLen64/aes.BlockSize + 1) * aes.BlockSize
	if aesLen64%aes.BlockSize != 0 {
		aesCipherLen64 = (aesLen64 + aes.BlockSize - 1) / aes.BlockSize * aes.BlockSize
	}
	bodyStart64 := int64(v2HeaderLen) + aesCipherLen64
	total64 := int64(len(data))
	if bodyStart64 > total64 {
		return Decrypted{}, fmt.Errorf("AES cipher len %d exceeds file (%d bytes)", aesCipherLen64, len(data))
	}
	// The Rust reader underflowed (panicked) when the tail was longer than
	// the file and duplicated ciphertext bytes when it overlapped the AES
	// section; both mean a corrupt header.
	if xorLen64 > total64-bodyStart64 {
		return Decrypted{}, fmt.Errorf("XOR tail len %d overlaps the AES section (%d bytes after it)", xorLen64, total64-bodyStart64)
	}
	aesLen := int(aesLen64)
	xorLen := int(xorLen64)
	aesCipherLen := int(aesCipherLen64)
	bodyStart := int(bodyStart64)

	head := decryptECB(data[v2HeaderLen:bodyStart], k.AES[:])
	wantPad := aesCipherLen - aesLen
	unpadded, ok := pkcs7UnpadExact(head, wantPad)
	if !ok {
		return Decrypted{}, errors.New("invalid V2 PKCS#7 padding (wrong media key or corrupt ciphertext)")
	}
	head = unpadded
	plainLen := len(head)
	xorStart := len(data) - xorLen

	out := make([]byte, 0, plainLen+len(data)-bodyStart)
	out = append(out, head...)
	out = append(out, data[bodyStart:xorStart]...)
	for _, b := range data[xorStart:] {
		out = append(out, b^k.XOR)
	}
	return Decrypted{Data: out, Format: Classify(out)}, nil
}

// DecryptV2Any decrypts a V2 .dat file trying each key in ring in order. It
// prefers a key that produces both valid PKCS#7 padding and a recognized media
// header, falling back to a padding-valid decryption when only one matches.
func DecryptV2Any(data []byte, ring []Keys) (Decrypted, error) {
	if len(ring) == 0 {
		return Decrypted{}, errors.New("no V2 media decryption keys available")
	}
	var firstErr error
	var paddingValid *Decrypted
	for _, k := range ring {
		dec, err := DecryptV2(data, k)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if dec.Format.Kind != Unknown {
			return dec, nil
		}
		if paddingValid == nil {
			cp := dec
			paddingValid = &cp
		}
	}
	if paddingValid != nil {
		return *paddingValid, nil
	}
	return Decrypted{}, firstErr
}

func pkcs7UnpadExact(data []byte, wantPad int) ([]byte, bool) {
	if wantPad <= 0 || wantPad > aes.BlockSize || len(data) < wantPad {
		return nil, false
	}
	for _, b := range data[len(data)-wantPad:] {
		if int(b) != wantPad {
			return nil, false
		}
	}
	return data[:len(data)-wantPad], true
}

// decryptECB decrypts whole blocks of data; a trailing partial block cannot
// occur because callers pass block-aligned lengths.
func decryptECB(data, key []byte) []byte {
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err) // key length is fixed at 16
	}
	out := make([]byte, len(data))
	for i := 0; i+aes.BlockSize <= len(data); i += aes.BlockSize {
		block.Decrypt(out[i:i+aes.BlockSize], data[i:i+aes.BlockSize])
	}
	return out
}

// pkcs7Unpad strips valid PKCS#7 padding of 1..16 bytes and returns data
// unchanged when the padding is missing or malformed.
func pkcs7Unpad(data []byte) []byte {
	if len(data) == 0 {
		return data
	}
	pad := int(data[len(data)-1])
	if pad == 0 || pad > 16 || pad > len(data) {
		return data
	}
	for _, b := range data[len(data)-pad:] {
		if int(b) != pad {
			return data
		}
	}
	return data[:len(data)-pad]
}

// WXGFPartition extracts the HEVC stream inside a WXGF container: the
// longest NAL run whose start code is preceded by a big-endian u32 length
// that fits the data, else everything from the first start code.
func WXGFPartition(data []byte) ([]byte, error) {
	if p := findWXGFPartition(data); p != nil {
		return p, nil
	}
	return nil, errors.New("wxgf HEVC partition not found")
}

func findWXGFPartition(data []byte) []byte {
	if DetectExt(data) != "wxgf" || len(data) < 8 {
		return nil
	}
	start := min(max(int(data[4]), 4), len(data))
	bestOff, bestLen := -1, 0
	for i := start; i+3 < len(data); i++ {
		scLen := startCodeLenAt(data, i, start)
		if scLen == 0 || i < 4 {
			continue
		}
		if i+scLen < len(data) && !isHEVCParamSetNAL(data[i+scLen]) {
			continue
		}
		n := int(int64(binary.BigEndian.Uint32(data[i-4 : i])))
		if n > 0 && i+n <= len(data) && n > bestLen {
			bestOff, bestLen = i, n
		}
	}
	if bestOff >= 0 {
		return data[bestOff : bestOff+bestLen]
	}
	for i := start; i+3 < len(data); i++ {
		if startCodeLenAt(data, i, start) > 0 {
			return data[i:]
		}
	}
	return nil
}

// startCodeLenAt returns 4 for `00 00 00 01`, 3 for `00 00 01` when not
// immediately preceded by `00` (avoiding self-overlap at offset+1 of a 4-byte
// start code), or 0 otherwise.
func startCodeLenAt(data []byte, i, minIdx int) int {
	b := data[i:]
	if len(b) >= 4 && b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] == 1 {
		return 4
	}
	if len(b) >= 3 && b[0] == 0 && b[1] == 0 && b[2] == 1 {
		if i > minIdx && data[i-1] == 0 {
			return 0
		}
		return 3
	}
	return 0
}

// isHEVCParamSetNAL reports whether nalByte0 is an HEVC VPS (32) or SPS (33)
// NAL unit header with forbidden_zero_bit == 0, which begins every HEVC
// picture partition in WXGF containers.
func isHEVCParamSetNAL(nalByte0 byte) bool {
	if nalByte0&0x80 != 0 {
		return false
	}
	nalType := (nalByte0 >> 1) & 0x3f
	return nalType == 32 || nalType == 33
}

// DecryptStickerCBC decrypts a cached sticker with AES-128-CBC, where the
// key and IV are both the 16 bytes hex-decoded from keyHex. It reports false
// when the key, length or padding is invalid.
func DecryptStickerCBC(data []byte, keyHex string) ([]byte, bool) {
	key, err := hex.DecodeString(keyHex)
	if err != nil || len(key) != 16 || len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return nil, false
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, false
	}
	out := make([]byte, len(data))
	cipher.NewCBCDecrypter(block, key).CryptBlocks(out, data)
	// Strict PKCS#7, as the Rust decryptor required.
	pad := int(out[len(out)-1])
	if pad == 0 || pad > aes.BlockSize {
		return nil, false
	}
	for _, b := range out[len(out)-pad:] {
		if int(b) != pad {
			return nil, false
		}
	}
	return out[:len(out)-pad], true
}
