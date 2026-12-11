package media

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/paths"
)

// FindBase returns the account directory that holds the media cache: the
// first account directory with `Message/MessageTemp` (3.x) or `msg` (4.x).
// It reports false when none exists.
func FindBase(e env.Env) (string, bool) {
	return FindBaseForAccount(e, "", "")
}

// FindBaseForStore resolves the media cache directory for the account owning dbDir.
func FindBaseForStore(e env.Env, dbDir string) (string, bool) {
	return FindBaseForAccount(e, dbDir, "")
}

// FindBaseForAccount resolves the media cache directory belonging to the
// selected database's account. When dbDir or accountID identifies a specific
// account, another account's media cache is never substituted.
func FindBaseForAccount(e env.Env, dbDir, accountID string) (string, bool) {
	var dbParentName string
	if dbDir != "" {
		clean := filepath.Clean(dbDir)
		parent := filepath.Dir(clean)
		if strings.EqualFold(filepath.Base(clean), "db_storage") && parent != "" && parent != "." && parent != clean {
			dbParentName = filepath.Base(parent)
		}
		for dir, depth := parent, 0; depth < 2 && dir != "" && dir != "."; dir, depth = filepath.Dir(dir), depth+1 {
			if accountID == "" {
				if id := paths.AccountID(dir); id != "" {
					accountID = id
				}
			}
		}
		for dir, depth := parent, 0; depth < 2 && dir != "" && dir != "."; dir, depth = filepath.Dir(dir), depth+1 {
			if !hasMediaStorage(dir) {
				continue
			}
			if id := paths.AccountID(dir); accountID != "" && id != "" && id != accountID {
				continue
			}
			return dir, true
		}
	}

	matchesAccount := func(candidate string) bool {
		if accountID != "" {
			return paths.AccountID(candidate) == accountID
		}
		if dbParentName != "" {
			return strings.EqualFold(filepath.Base(candidate), dbParentName)
		}
		return dbDir == ""
	}

	for _, dbStorage := range paths.FindDBStorageDirs(e.Home) {
		for account, depth := filepath.Dir(dbStorage), 0; depth < 2; account, depth = filepath.Dir(account), depth+1 {
			if paths.AccountID(account) != "" && hasMediaStorage(account) && matchesAccount(account) {
				return account, true
			}
		}
	}
	for _, root := range paths.AccountFilesCandidateDirs(e.Home) {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			account := filepath.Join(root, entry.Name())
			if !isDir(account) {
				continue
			}
			if hasMediaStorage(account) && matchesAccount(account) {
				return account, true
			}
		}
	}
	return "", false
}

func hasMediaStorage(account string) bool {
	return isDir(filepath.Join(account, "Message/MessageTemp")) ||
		isDir(filepath.Join(account, "msg")) ||
		isDir(filepath.Join(account, "FileStorage"))
}

// FindCachedSticker finds `cache/<month>/Emoticon/<md5[:2]>/<md5>` under
// base, matching md5 case-insensitively.
func FindCachedSticker(base, md5 string) (string, bool) {
	md5 = strings.ToLower(strings.TrimSpace(md5))
	if len(md5) < 2 {
		return "", false
	}
	legacyCache := filepath.Join(base, "cache")
	months, err := os.ReadDir(legacyCache)
	if err == nil {
		for _, month := range months {
			candidate := filepath.Join(legacyCache, month.Name(), "Emoticon", md5[:2], md5)
			if isFile(candidate) {
				return candidate, true
			}
		}
	}
	for _, root := range []string{
		filepath.Join(base, "FileStorage", "General", "Data", "EmotionIcon"),
		filepath.Join(base, "FileStorage", "Fav", "Data"),
		filepath.Join(base, "FileStorage", "Fav", "Thumb"),
	} {
		if candidate, ok := findStickerAtKnownPath(root, md5); ok {
			return candidate, true
		}
	}
	return "", false
}

func findStickerAtKnownPath(root, md5 string) (string, bool) {
	for _, candidate := range stickerPathsAtRoot(root, md5) {
		if isFile(candidate) {
			return candidate, true
		}
	}
	children, err := os.ReadDir(root)
	if err != nil {
		return "", false
	}
	for _, child := range children {
		if !child.IsDir() {
			continue
		}
		for _, candidate := range stickerPathsAtRoot(filepath.Join(root, child.Name()), md5) {
			if isFile(candidate) {
				return candidate, true
			}
		}
	}
	return "", false
}

func stickerPathsAtRoot(root, md5 string) []string {
	return []string{
		filepath.Join(root, "Emoticon", md5[:2], md5),
		filepath.Join(root, md5[:2], md5),
		filepath.Join(root, md5),
	}
}

// ExportKind is the outcome of exporting one cached file.
type ExportKind int

const (
	// Written means the file is at CachedExport.Path.
	Written ExportKind = iota
	// NeedsJPEG means CachedExport.HEVC must be converted (HEVCsToJPEG) and
	// written to CachedExport.Path.
	NeedsJPEG
	// SkippedEncrypted means the file is V2-encrypted and no keys were
	// given; nothing was written. Copying the ciphertext would leave an
	// unusable file that looks exported.
	SkippedEncrypted
)

// CachedExport is what ExportCached did with one file.
type CachedExport struct {
	Kind ExportKind
	Path string
	HEVC []byte
}

func keysToRing(keys *Keys) []Keys {
	if keys == nil {
		return nil
	}
	return []Keys{*keys}
}

// ExportCached exports src into dir as `<stem>.<ext>`. V2 files are
// decrypted with keys (nil when they could not be derived) and named by
// their content; WXGF content is returned as NeedsJPEG so callers can batch
// conversions. Other files are copied (see copyPlain for their extension).
func ExportCached(src, dir, stem string, keys *Keys) (CachedExport, error) {
	return ExportCachedWithRing(src, dir, stem, keysToRing(keys))
}

// ExportCachedWithRing exports src into dir as `<stem>.<ext>`, trying every key
// in ring when src is V2-encrypted.
func ExportCachedWithRing(src, dir, stem string, ring []Keys) (CachedExport, error) {
	v2, err := FileIsV2(src)
	if err != nil {
		return CachedExport{}, err
	}
	if !v2 {
		p, err := copyPlain(src, dir, stem)
		return CachedExport{Kind: Written, Path: p}, err
	}
	if len(ring) == 0 {
		return CachedExport{Kind: SkippedEncrypted}, nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return CachedExport{}, fmt.Errorf("read %s: %w", src, err)
	}
	dec, err := DecryptV2Any(data, ring)
	if err != nil {
		return CachedExport{}, fmt.Errorf("decrypt %s: %w", src, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return CachedExport{}, fmt.Errorf("create dir %s: %w", dir, err)
	}
	if dec.Format.Kind == WXGF {
		hevc, err := WXGFPartition(dec.Data)
		if err != nil {
			return CachedExport{}, err
		}
		return CachedExport{Kind: NeedsJPEG, Path: filepath.Join(dir, stem+".jpg"), HEVC: hevc}, nil
	}
	ext := dec.Format.Ext
	if dec.Format.Kind == Unknown {
		ext = "bin"
	}
	dest := filepath.Join(dir, stem+"."+ext)
	if err := os.WriteFile(dest, dec.Data, 0o644); err != nil {
		return CachedExport{}, fmt.Errorf("write %s: %w", dest, err)
	}
	return CachedExport{Kind: Written, Path: dest}, nil
}

func isExportImageExt(ext string) bool {
	switch ext {
	case "jpg", "png", "gif", "webp", "bmp", "heic", "avif":
		return true
	}
	return false
}

// ErrVerificationMismatch indicates a cached file failed size or MD5 verification.
var ErrVerificationMismatch = errors.New("payload verification mismatch")

// VerifyForwardedVideoFile checks that path is a regular file matching wantSize
// (when > 0) and wantMD5 (when a 32-hex media id).
func VerifyForwardedVideoFile(path string, wantSize uint64, wantMD5 string) error {
	return VerifyVideoFileBounds(path, wantSize, 0, wantMD5, "")
}

// VerifyVideoFileBounds checks that path is a regular file matching wantSize
// (or altSize when non-zero) and wantMD5 (or altMD5 when a 32-hex media id).
func VerifyVideoFileBounds(path string, wantSize, altSize uint64, wantMD5, altMD5 string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() < 0 {
		return fmt.Errorf("not a regular file: %s", filepath.Base(path))
	}
	sz := uint64(st.Size())
	if wantSize > 0 && sz != wantSize && (altSize == 0 || sz != altSize) {
		return fmt.Errorf("%w: cached video size mismatch for %s: got %d bytes, want %d", ErrVerificationMismatch, filepath.Base(path), st.Size(), wantSize)
	}
	hasWantMD5 := IsMediaID(wantMD5)
	hasAltMD5 := IsMediaID(altMD5)
	if hasWantMD5 || hasAltMD5 {
		got := md5FileHex(path)
		matchWant := hasWantMD5 && got == wantMD5
		matchAlt := hasAltMD5 && got == altMD5
		if !matchWant && !matchAlt {
			expect := wantMD5
			if !hasWantMD5 {
				expect = altMD5
			}
			return fmt.Errorf("%w: cached video md5 mismatch for %s: got %s, want %s", ErrVerificationMismatch, filepath.Base(path), got, expect)
		}
	}
	return nil
}

// ExportForwardedVideo verifies src's byte size and MD5 digest and copies it
// into dir as `<stem>.<ext>`.
func ExportForwardedVideo(src, dir, stem string, wantSize uint64, wantMD5 string) (CachedExport, error) {
	return ExportCachedVideoVerified(src, dir, stem, nil, wantSize, 0, wantMD5, "")
}

// ExportCachedVideoVerified exports a video or video-cover cache candidate into
// dir as `<stem>.<ext>`, validating raw video containers or cover images.
func ExportCachedVideoVerified(src, dir, stem string, keys *Keys, wantSize, altSize uint64, wantMD5, altMD5 string) (CachedExport, error) {
	return ExportCachedVideoWithRing(src, dir, stem, keysToRing(keys), wantSize, altSize, wantMD5, altMD5)
}

// ExportCachedVideoWithRing exports a video or video-cover cache candidate into
// dir as `<stem>.<ext>`, trying every V2 key in ring when src is an encrypted cover.
func ExportCachedVideoWithRing(src, dir, stem string, ring []Keys, wantSize, altSize uint64, wantMD5, altMD5 string) (CachedExport, error) {
	_, srcExt := splitName(strings.ToLower(filepath.Base(src)))
	v2, err := FileIsV2(src)
	if err != nil {
		return CachedExport{}, err
	}
	if v2 {
		if srcExt == "mp4" {
			return CachedExport{}, fmt.Errorf("unexpected V2-encrypted video file: %s", filepath.Base(src))
		}
		// A V2 file under a video lookup can only be an encrypted cover image.
		return ExportCachedImageWithRing(src, dir, stem, ring, wantSize, altSize, wantMD5, altMD5)
	}
	head, err := readHead(src, 16)
	if err != nil {
		return CachedExport{}, fmt.Errorf("read %s: %w", src, err)
	}
	f := Classify(head)
	if srcExt != "mp4" && (f.Kind == WXGF || (f.Kind == Plain && isExportImageExt(f.Ext))) {
		return ExportCachedImageWithRing(src, dir, stem, ring, wantSize, altSize, wantMD5, altMD5)
	}
	if f.Kind != Plain || f.Ext != "mp4" {
		return CachedExport{}, fmt.Errorf("unsupported or corrupt cached video: %s", filepath.Base(src))
	}
	if err := VerifyVideoFileBounds(src, wantSize, altSize, wantMD5, altMD5); err != nil {
		return CachedExport{}, err
	}
	p, err := copyPlain(src, dir, stem)
	return CachedExport{Kind: Written, Path: p}, err
}

func verifyPayloadBounds(label string, payload []byte, wantSize uint64, wantMD5 string) error {
	return verifyPayloadBoundsMulti(label, payload, wantSize, 0, wantMD5, "")
}

func verifyPayloadBoundsMulti(label string, payload []byte, wantSize, altSize uint64, wantMD5, altMD5 string) error {
	n := uint64(len(payload))
	if wantSize > 0 && n != wantSize && (altSize == 0 || n != altSize) {
		return fmt.Errorf("%w: cached image size mismatch for %s: got %d bytes, want %d", ErrVerificationMismatch, label, len(payload), wantSize)
	}
	hasWantMD5 := IsMediaID(wantMD5)
	hasAltMD5 := IsMediaID(altMD5)
	if hasWantMD5 || hasAltMD5 {
		got := md5BytesHex(payload)
		if !(hasWantMD5 && got == wantMD5) && !(hasAltMD5 && got == altMD5) {
			expect := wantMD5
			if !hasWantMD5 {
				expect = altMD5
			}
			return fmt.Errorf("%w: cached image md5 mismatch for %s: got %s, want %s", ErrVerificationMismatch, label, got, expect)
		}
	}
	return nil
}

// VerifyStickerBounds validates a cached sticker against optional metadata
// size and MD5 bounds. Sticker XML items may record either the AES-CBC
// ciphertext length/digest or the decrypted plaintext length/digest, so a
// match against either representation is accepted.
func VerifyStickerBounds(label string, raw, plain []byte, wantSize uint64, wantMD5 string) error {
	return verifyStickerBounds(label, raw, plain, wantSize, wantMD5)
}

func verifyStickerBounds(label string, raw, plain []byte, wantSize uint64, wantMD5 string) error {
	return verifyStickerBoundsMulti(label, raw, plain, wantSize, wantMD5, "")
}

func verifyStickerBoundsMulti(label string, raw, plain []byte, wantSize uint64, wantMD5, altMD5 string) error {
	isWXGF := DetectExt(plain) == "wxgf"
	if wantSize > 0 && !isWXGF && uint64(len(plain)) != wantSize && uint64(len(raw)) != wantSize {
		return fmt.Errorf("%w: cached sticker size mismatch for %s: got %d bytes, want %d", ErrVerificationMismatch, label, len(plain), wantSize)
	}
	hasWant := IsMediaID(wantMD5)
	hasAlt := IsMediaID(altMD5)
	if hasWant || hasAlt {
		plainMD5 := md5BytesHex(plain)
		rawMD5 := plainMD5
		if !bytes.Equal(raw, plain) {
			rawMD5 = md5BytesHex(raw)
		}
		matchWant := hasWant && (plainMD5 == wantMD5 || rawMD5 == wantMD5)
		matchAlt := hasAlt && (plainMD5 == altMD5 || rawMD5 == altMD5)
		if !matchWant && !matchAlt {
			expect := wantMD5
			if !hasWant {
				expect = altMD5
			}
			return fmt.Errorf("%w: cached sticker md5 mismatch for %s: got %s, want %s", ErrVerificationMismatch, label, plainMD5, expect)
		}
	}
	return nil
}

// DecodeStickerBytes is the unified sticker decoding and verification gate
// shared by `tg media` and `tg export`: it unwraps optional outer V2 encryption
// using ring, unwraps optional inner AES-128-CBC sticker encryption using
// stickerKey, and verifies size/MD5 bounds before returning the decoded bytes
// and detected format extension.
func DecodeStickerBytes(label string, fileData []byte, ring []Keys, stickerKey string, wantSize uint64, wantMD5 string) (plain []byte, ext string, skippedEncrypted bool, err error) {
	return DecodeStickerBytesMulti(label, fileData, ring, stickerKey, wantSize, wantMD5, "")
}

// DecodeStickerBytesMulti is DecodeStickerBytes accepting an optional alternate
// MD5 (such as `<emoji externmd5="..."/>` for WXGF stickers).
func DecodeStickerBytesMulti(label string, fileData []byte, ring []Keys, stickerKey string, wantSize uint64, wantMD5, altMD5 string) (plain []byte, ext string, skippedEncrypted bool, err error) {
	rawBytes := fileData
	if IsV2(fileData) {
		if len(ring) == 0 {
			return nil, "", true, nil
		}
		dec, derr := DecryptV2Any(fileData, ring)
		if derr != nil {
			return nil, "", false, derr
		}
		rawBytes = dec.Data
	}
	ext = DetectExt(rawBytes)
	plain = rawBytes
	if ext == "bin" && stickerKey != "" {
		if dec, ok := DecryptStickerCBC(rawBytes, stickerKey); ok {
			if pExt := DetectExt(dec); pExt != "bin" {
				plain, ext = dec, pExt
			}
		}
	}
	if err := verifyStickerBoundsMulti(label, rawBytes, plain, wantSize, wantMD5, altMD5); err != nil {
		return nil, "", false, err
	}
	if ext == "bin" {
		return nil, "", false, errors.New("cached sticker could not be decoded")
	}
	return plain, ext, false, nil
}

// ExportCachedImage exports an image cache candidate into dir as `<stem>.<ext>`,
// returning an error when src is corrupt or not a recognized image format so
// callers can fall back to lower-tier variants (e.g. `_h.dat` -> `.dat` -> `_t.dat`).
func ExportCachedImage(src, dir, stem string, keys *Keys) (CachedExport, error) {
	return ExportCachedImageVerified(src, dir, stem, keys, 0, "")
}

// ExportCachedImageVerified exports an image or video cover cache candidate into
// dir as `<stem>.<ext>`, optionally verifying the decrypted payload's byte size
// and MD5 digest before WXGF conversion or file output.
func ExportCachedImageVerified(src, dir, stem string, keys *Keys, wantSize uint64, wantMD5 string) (CachedExport, error) {
	return ExportCachedImageBounds(src, dir, stem, keys, wantSize, 0, wantMD5, "")
}

// ExportCachedImageBounds exports an image or video cover cache candidate into
// dir as `<stem>.<ext>`, verifying primary or alternate size/MD5 bounds.
func ExportCachedImageBounds(src, dir, stem string, keys *Keys, wantSize, altSize uint64, wantMD5, altMD5 string) (CachedExport, error) {
	return ExportCachedImageWithRing(src, dir, stem, keysToRing(keys), wantSize, altSize, wantMD5, altMD5)
}

// ExportCachedImageWithRing exports an image or video cover cache candidate into
// dir as `<stem>.<ext>`, trying every V2 key in ring and verifying size/MD5 bounds.
func ExportCachedImageWithRing(src, dir, stem string, ring []Keys, wantSize, altSize uint64, wantMD5, altMD5 string) (CachedExport, error) {
	v2, err := FileIsV2(src)
	if err != nil {
		return CachedExport{}, err
	}
	if !v2 {
		if wantSize > 0 || altSize > 0 || IsMediaID(wantMD5) || IsMediaID(altMD5) {
			raw, err := os.ReadFile(src)
			if err != nil {
				return CachedExport{}, fmt.Errorf("read %s: %w", src, err)
			}
			if err := verifyPayloadBoundsMulti(filepath.Base(src), raw, wantSize, altSize, wantMD5, altMD5); err != nil {
				return CachedExport{}, err
			}
		}
		head, err := readHead(src, 16)
		if err != nil {
			return CachedExport{}, fmt.Errorf("read %s: %w", src, err)
		}
		f := Classify(head)
		if f.Kind == WXGF {
			raw, err := os.ReadFile(src)
			if err != nil {
				return CachedExport{}, fmt.Errorf("read %s: %w", src, err)
			}
			hevc, err := WXGFPartition(raw)
			if err != nil {
				return CachedExport{}, err
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return CachedExport{}, fmt.Errorf("create dir %s: %w", dir, err)
			}
			return CachedExport{Kind: NeedsJPEG, Path: filepath.Join(dir, stem+".jpg"), HEVC: hevc}, nil
		}
		if f.Kind != Plain || !isExportImageExt(f.Ext) {
			return CachedExport{}, fmt.Errorf("unsupported or corrupt cached image: %s", filepath.Base(src))
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return CachedExport{}, fmt.Errorf("cannot create media dir %s: %w", dir, err)
		}
		dest := filepath.Join(dir, stem+"."+f.Ext)
		if err := copyFile(src, dest); err != nil {
			return CachedExport{}, fmt.Errorf("cannot copy media file: %w", err)
		}
		return CachedExport{Kind: Written, Path: dest}, nil
	}
	if len(ring) == 0 {
		return CachedExport{Kind: SkippedEncrypted}, nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return CachedExport{}, fmt.Errorf("read %s: %w", src, err)
	}
	dec, err := DecryptV2Any(data, ring)
	if err != nil {
		return CachedExport{}, fmt.Errorf("decrypt %s: %w", src, err)
	}
	if err := verifyPayloadBoundsMulti(filepath.Base(src), dec.Data, wantSize, altSize, wantMD5, altMD5); err != nil {
		return CachedExport{}, err
	}
	if dec.Format.Kind == WXGF {
		hevc, err := WXGFPartition(dec.Data)
		if err != nil {
			return CachedExport{}, err
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return CachedExport{}, fmt.Errorf("create dir %s: %w", dir, err)
		}
		return CachedExport{Kind: NeedsJPEG, Path: filepath.Join(dir, stem+".jpg"), HEVC: hevc}, nil
	}
	if dec.Format.Kind != Plain || !isExportImageExt(dec.Format.Ext) {
		return CachedExport{}, fmt.Errorf("unsupported or corrupt decrypted image: %s", filepath.Base(src))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return CachedExport{}, fmt.Errorf("create dir %s: %w", dir, err)
	}
	dest := filepath.Join(dir, stem+"."+dec.Format.Ext)
	if err := os.WriteFile(dest, dec.Data, 0o644); err != nil {
		return CachedExport{}, fmt.Errorf("write %s: %w", dest, err)
	}
	return CachedExport{Kind: Written, Path: dest}, nil
}

// copyPlain copies an unencrypted cached file. A `.dat` container holding a
// recognized image or video is saved under the extension its content shows,
// so the export opens in a viewer; anything else keeps its own extension.
// (Added for the Go export: Rust copied plain `.dat` files as `.dat`.)
func copyPlain(src, dir, stem string) (string, error) {
	if _, ext := splitName(filepath.Base(src)); strings.EqualFold(ext, "dat") || ext == "" {
		head, err := readHead(src, 16)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", src, err)
		}
		if f := Classify(head); f.Kind == Plain {
			dest := filepath.Join(dir, stem+"."+f.Ext)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return "", fmt.Errorf("cannot create media dir: %w", err)
			}
			if err := copyFile(src, dest); err != nil {
				return "", fmt.Errorf("cannot copy media file: %w", err)
			}
			return dest, nil
		}
	}
	return CopyFile(src, dir, stem)
}

func readHead(path string, n int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, n)
	m, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:m], nil
}

// CopyFile copies src to `<dir>/<stem>.<ext>`, keeping src's extension
// ("bin" when it has none) and permission bits.
func CopyFile(src, dir, stem string) (string, error) {
	_, ext := splitName(filepath.Base(src))
	if ext == "" {
		ext = "bin"
	}
	dest := filepath.Join(dir, stem+"."+ext)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("cannot create media dir: %w", err)
	}
	if err := copyFile(src, dest); err != nil {
		return "", fmt.Errorf("cannot copy media file: %w", err)
	}
	return dest, nil
}

func copyFile(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, st.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// splitName splits a file name like Rust's Path::file_stem/extension: the
// extension follows the last dot unless that dot starts the name.
func splitName(name string) (stem, ext string) {
	if name == ".." {
		return name, ""
	}
	i := strings.LastIndexByte(name, '.')
	if i <= 0 {
		return name, ""
	}
	return name[:i], name[i+1:]
}

func isDir(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}
