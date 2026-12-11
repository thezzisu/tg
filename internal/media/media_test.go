package media

import (
	"bytes"
	"crypto/aes"
	"encoding/binary"
	"errors"
	"fmt"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gen2brain/h265/hevc"
	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/paths"
)

func TestKeysForVector(t *testing.T) {
	k := KeysFor(1020215821, paths.AccountIDPrefix+"7286922865011")
	if got := string(k.AES[:]); got != "68ec773d54b0245b" {
		t.Fatalf("AES key = %q", got)
	}
	if k.XOR != byte(1020215821&0xff) {
		t.Fatalf("XOR key = %#x", k.XOR)
	}
}

func TestKVCommCode(t *testing.T) {
	cases := []struct {
		name string
		code uint64
		ok   bool
	}{
		{"key_1020215821_4066646301_1_1777357465_1581567597_3600_input.statistic", 1020215821, true},
		{"key_reportnow_1020215821_x", 0, false},
		{"key_123", 0, false}, // no separator after the code
		{"config.ini", 0, false},
		{"monitordata_1020215821_20571", 0, false},
		{"key__1", 0, false},
	}
	for _, c := range cases {
		code, ok := kvcommCode(c.name)
		if code != c.code || ok != c.ok {
			t.Errorf("kvcommCode(%q) = %d, %v; want %d, %v", c.name, code, ok, c.code, c.ok)
		}
	}
}

func testAccount() string { return paths.AccountIDPrefix + "1234567" }

func kvcommWith(t *testing.T, codes ...uint64) string {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "config.ini"), nil, 0o600)
	for i, c := range codes {
		name := fmt.Sprintf("key_%d_%d_1_1700000000_1_3600_input.statistic", c, i)
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

var pngHead = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0, 0, 0, 0x0D, 'I', 'H', 'D', 'R'}

// v2File builds a V2 file: plaintext's AES section encrypted with k
// (PKCS#7-padded), then middle in the clear, then tail XORed with k.XOR.
func v2File(k Keys, aesPart, middle, tail []byte) []byte {
	pad := aes.BlockSize - len(aesPart)%aes.BlockSize
	enc := append(slices.Clone(aesPart), bytes.Repeat([]byte{byte(pad)}, pad)...)
	block, _ := aes.NewCipher(k.AES[:])
	for i := 0; i < len(enc); i += aes.BlockSize {
		block.Encrypt(enc[i:i+aes.BlockSize], enc[i:i+aes.BlockSize])
	}
	data := slices.Clone(v2Magic)
	data = binary.LittleEndian.AppendUint32(data, uint32(len(aesPart)))
	data = binary.LittleEndian.AppendUint32(data, uint32(len(tail)))
	data = append(data, 1)
	data = append(data, enc...)
	data = append(data, middle...)
	for _, b := range tail {
		data = append(data, b^k.XOR)
	}
	return data
}

func writeSample(t *testing.T, dir, name string, data []byte) string {
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSelectKeys(t *testing.T) {
	media := t.TempDir()
	plain := writeSample(t, media, "plain.jpg", []byte{0xFF, 0xD8, 0xFF, 0xE0})
	sample := func(name string, code uint64) string {
		return writeSample(t, media, name, v2File(KeysFor(code, testAccount()), pngHead, nil, nil))
	}

	t.Run("single code verified", func(t *testing.T) {
		k, err := SelectKeys(kvcommWith(t, 1111, 1111), testAccount(), []string{sample("a.dat", 1111)})
		if err != nil || k != KeysFor(1111, testAccount()) {
			t.Fatalf("got %v, %v", k, err)
		}
	})
	t.Run("decrypting code wins regardless of order", func(t *testing.T) {
		samples := []string{plain, sample("b.dat", 2222), sample("c.dat", 2222)}
		for _, codes := range [][]uint64{{1111, 2222, 3333}, {3333, 2222, 1111}} {
			k, err := SelectKeys(kvcommWith(t, codes...), testAccount(), samples)
			if err != nil || k != KeysFor(2222, testAccount()) {
				t.Fatalf("codes %v: got %v, %v", codes, k, err)
			}
		}
	})
	t.Run("tie goes to smallest code", func(t *testing.T) {
		samples := []string{sample("d.dat", 5555), sample("e.dat", 4444)}
		k, err := SelectKeys(kvcommWith(t, 5555, 4444), testAccount(), samples)
		if err != nil || k != KeysFor(4444, testAccount()) {
			t.Fatalf("got %v, %v", k, err)
		}
	})
	t.Run("no code decrypts", func(t *testing.T) {
		_, err := SelectKeys(kvcommWith(t, 1111, 3333), testAccount(), []string{sample("f.dat", 2222)})
		if err == nil || !strings.Contains(err.Error(), "none of the 2 media key codes") ||
			strings.Contains(err.Error(), "1111") || strings.Contains(err.Error(), "3333") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("no V2 sample uses smallest", func(t *testing.T) {
		k, err := SelectKeys(kvcommWith(t, 5555, 4444, 6666), testAccount(), []string{plain})
		if err != nil || k != KeysFor(4444, testAccount()) {
			t.Fatalf("got %v, %v", k, err)
		}
	})
	t.Run("short V2 file is not a sample", func(t *testing.T) {
		short := writeSample(t, media, "short.dat", v2Magic)
		k, err := SelectKeys(kvcommWith(t, 7777, 8888), testAccount(), []string{short})
		if err != nil || k != KeysFor(7777, testAccount()) {
			t.Fatalf("got %v, %v", k, err)
		}
	})
	t.Run("no key file", func(t *testing.T) {
		_, err := SelectKeys(kvcommWith(t), testAccount(), nil)
		if err == nil || !strings.Contains(err.Error(), "no key_<code>_*.statistic file") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestDecryptV2(t *testing.T) {
	k := Keys{AES: [16]byte([]byte("0123456789abcdef")), XOR: 0x5c}
	jpg := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{7}, 20)...)

	cases := []struct {
		name               string
		aesPart, mid, tail []byte
		wantKind           Kind
		wantExt            string
	}{
		{"head only", jpg, nil, nil, Plain, "jpg"},
		{"block aligned head gets a padding block", pngHead, []byte("middle"), []byte("tail"), Plain, "png"},
		{"head middle tail", jpg, []byte("plain middle"), []byte("xor tail"), Plain, "jpg"},
		{"wxgf head", append(slices.Clone(wxgfMagic), 1, 2, 3), nil, []byte("t"), WXGF, "wxgf"},
		{"unknown head", []byte("nothing known here"), nil, nil, Unknown, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dec, err := DecryptV2(v2File(k, c.aesPart, c.mid, c.tail), k)
			if err != nil {
				t.Fatal(err)
			}
			want := slices.Concat(c.aesPart, c.mid, c.tail)
			if !bytes.Equal(dec.Data, want) {
				t.Fatalf("data = %q, want %q", dec.Data, want)
			}
			if dec.Format != (Format{c.wantKind, c.wantExt}) {
				t.Fatalf("format = %+v", dec.Format)
			}
		})
	}

	valid := v2File(k, jpg, nil, nil)
	bad := map[string][]byte{
		"too small":         valid[:14],
		"not V2":            append([]byte{0, 0, 0, 0, 0, 0}, valid[6:]...),
		"AES exceeds file":  valid[:len(valid)-1],
		"XOR tail too long": func() []byte { d := slices.Clone(valid); binary.LittleEndian.PutUint32(d[10:], 1<<20); return d }(),
		// One tail byte but no bytes after the AES section.
		"XOR overlaps AES": func() []byte { d := slices.Clone(valid); binary.LittleEndian.PutUint32(d[10:], 1); return d }(),
	}
	for name, data := range bad {
		if _, err := DecryptV2(data, k); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestClassifyAndDetectExt(t *testing.T) {
	cases := []struct {
		data []byte
		want Format
	}{
		{[]byte{0xFF, 0xD8, 0xFF, 0xE0, 0}, Format{Plain, "jpg"}},
		{[]byte{0x89, 0x50, 0x4E, 0x47, 0x0D}, Format{Plain, "png"}},
		{[]byte("GIF89a"), Format{Plain, "gif"}},
		{[]byte("RIFF\x00\x00\x00\x00WEBP"), Format{Plain, "webp"}},
		{[]byte("RIFF\x00\x00\x00\x00WAVE"), Format{Unknown, ""}},
		{[]byte("\x00\x00\x00\x18ftypmp42"), Format{Plain, "mp4"}},
		{[]byte("\x00\x00\x00\x18ftypavif"), Format{Plain, "avif"}},
		{[]byte("\x00\x00\x00\x18ftypmif1"), Format{Plain, "heic"}},
		{[]byte("\x00\x00\x00\x18ftyp"), Format{Unknown, ""}}, // too short for a brand
		{[]byte{0x42, 0x4D, 0}, Format{Plain, "bmp"}},
		{append(slices.Clone(wxgfMagic), 0x13, 0, 0, 0), Format{WXGF, "wxgf"}},
		{slices.Concat(v2Magic, []byte{1, 2}), Format{V2, ""}},
		{[]byte{0xFF}, Format{Unknown, ""}},
		{nil, Format{Unknown, ""}},
	}
	for _, c := range cases {
		if got := Classify(c.data); got != c.want {
			t.Errorf("Classify(%q) = %+v, want %+v", c.data, got, c.want)
		}
	}
}

func TestPKCS7Unpad(t *testing.T) {
	cases := []struct{ in, want string }{
		{"hello\x03\x03\x03", "hello"},
		{"hello\x01", "hello"},
		{"no padding  ", "no padding  "}, // 0x20 > 16
		{"bad\x02\x03\x03", "bad\x02\x03\x03"},
		{"zero\x00", "zero\x00"},
		{"\x05\x05", "\x05\x05"}, // longer than the data
		{"", ""},
		{strings.Repeat("\x10", 16), ""},
	}
	for _, c := range cases {
		if got := string(pkcs7Unpad([]byte(c.in))); got != c.want {
			t.Errorf("pkcs7Unpad(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestWXGFPartition(t *testing.T) {
	hevc := []byte("\x00\x00\x00\x01\x40\x01\x0c\x01")
	short := []byte("\x00\x00\x01\x42")
	wxgf := func(parts ...[]byte) []byte { return slices.Concat(append([][]byte{wxgfMagic}, parts...)...) }
	be := func(n int) []byte { return binary.BigEndian.AppendUint32(nil, uint32(n)) }

	cases := []struct {
		name string
		data []byte
		want []byte
	}{
		{"length-prefixed NAL", wxgf([]byte("\x08abc"), be(len(hevc)), hevc, []byte("tail")), hevc},
		{"longest prefixed NAL wins", wxgf([]byte("\x08abc"), be(len(short)), short, be(len(hevc)), hevc), hevc},
		{"oversized prefix falls back to first start code", wxgf([]byte("\x08abc"), be(999), hevc), hevc},
		{"no start code", wxgf([]byte("\x08abcdefgh")), nil},
		{"not wxgf", slices.Concat([]byte("JUNK\x08abc"), be(len(hevc)), hevc), nil},
	}
	for _, c := range cases {
		got, err := WXGFPartition(c.data)
		if c.want == nil {
			if err == nil {
				t.Errorf("%s: got %q, want error", c.name, got)
			}
			continue
		}
		if err != nil || !bytes.Equal(got, c.want) {
			t.Errorf("%s: got %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

func TestDecryptStickerCBC(t *testing.T) {
	keyHex := "00112233445566778899aabbccddeeff"
	key := []byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
	plain := []byte("GIF89a sticker body")
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	buf := append(slices.Clone(plain), bytes.Repeat([]byte{byte(pad)}, pad)...)
	block, _ := aes.NewCipher(key)
	prev := key
	for i := 0; i < len(buf); i += aes.BlockSize {
		for j := range aes.BlockSize {
			buf[i+j] ^= prev[j]
		}
		block.Encrypt(buf[i:i+aes.BlockSize], buf[i:i+aes.BlockSize])
		prev = buf[i : i+aes.BlockSize]
	}
	if got, ok := DecryptStickerCBC(buf, keyHex); !ok || !bytes.Equal(got, plain) {
		t.Fatalf("got %q, %v", got, ok)
	}
	if _, ok := DecryptStickerCBC(buf, "zz"); ok {
		t.Error("accepted a bad key")
	}
	if _, ok := DecryptStickerCBC(buf[:len(buf)-1], keyHex); ok {
		t.Error("accepted a partial block")
	}
}

func TestParseMediaID(t *testing.T) {
	const id = "00437c16256fa6f2316db8cffcc7dce0"
	for _, raw := range []string{id, " [img:" + id + "] ", "[img:" + id + "]"} {
		if got, err := ParseMediaID(raw); err != nil || got != id {
			t.Errorf("ParseMediaID(%q) = %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{strings.ToUpper(id), id[:31], "[img:../../etc/passwd]", "", "[img:]"} {
		if _, err := ParseMediaID(raw); err == nil {
			t.Errorf("ParseMediaID(%q) accepted", raw)
		}
	}
}

func TestCandidateOrder(t *testing.T) {
	const id = "00437c16256fa6f2316db8cffcc7dce0"
	describe := func(cs []candidate) []string {
		var out []string
		for _, c := range cs {
			out = append(out, strings.TrimPrefix(c.name, id)+"="+c.variant)
		}
		return out
	}
	preview := []string{".dat=standard", "_t.dat=thumbnail", "_h.dat=original", "_thumb.jpg=video cover", ".jpg=large video cover", ".mp4=video"}
	original := []string{"_h.dat=original", ".dat=standard", "_t.dat=thumbnail", ".jpg=large video cover", "_thumb.jpg=video cover", ".mp4=video"}
	if got := describe(candidates(id, Preview)); !slices.Equal(got, preview) {
		t.Errorf("preview = %v", got)
	}
	if got := describe(candidates(id, Original)); !slices.Equal(got, original) {
		t.Errorf("original = %v", got)
	}
}

func TestSelectMonths(t *testing.T) {
	names := []string{"2026-01", "2026-11", "2025-12", "2026-1", "2026_02", "abcd-ef", "2026-02x", "2026-02"}
	if got := selectMonths(names, ""); !slices.Equal(got, []string{"2026-11", "2026-02", "2026-01", "2025-12"}) {
		t.Errorf("no floor = %v", got)
	}
	if got := selectMonths(names, "2026-02"); !slices.Equal(got, []string{"2026-11", "2026-02"}) {
		t.Errorf("floor = %v", got)
	}
}

func TestIndexRankingAndSessionIsolation(t *testing.T) {
	base := t.TempDir()
	img := filepath.Join(base, "msg/attach", md5Hex("session"), "2026-04/Img")
	otherChatImg := filepath.Join(base, "msg/attach", md5Hex("other"), "2026-04/Img")
	os.MkdirAll(img, 0o755)
	os.MkdirAll(otherChatImg, 0o755)
	files := map[string]string{
		"abc_thumb.dat":       "larger thumb",
		"abc.dat":             "full-size",
		"prefix_thumb.dat":    "larger thumb",
		"prefix_full.dat":     "full",
		"x%_needle_thumb.dat": "larger thumb",
		"y%_needle.dat":       "full",
		"big_a.dat":           "aa",
		"big_b.dat":           "bbbb",
		"d2_collision.dat":    "short prefix collision",
	}
	for name, body := range files {
		writeSample(t, img, name, []byte(body))
	}
	writeSample(t, otherChatImg, "leaked_from_other_chat.dat", []byte("other"))
	idx := LoadIndex(base, "session", []Category{Image}, 2)
	cases := map[string]string{
		"abc":      "abc.dat",         // exact stem beats the larger thumbnail
		"ABC.DAT":  "abc.dat",         // case-insensitive exact name
		"abc.jpg":  "abc.dat",         // identifier's own stem
		"prefix":   "prefix_full.dat", // prefix, non-thumbnail first
		"%_needle": "y%_needle.dat",   // substring
		"big_":     "big_b.dat",       // prefix, larger first
	}
	for id, want := range cases {
		got, ok := idx.Find(Image, id)
		if !ok || got != filepath.Join(img, want) {
			t.Errorf("Find(%q) = %q, %v; want %s", id, got, ok, want)
		}
	}
	if _, ok := idx.Find(Image, "leaked_from_other_chat"); ok {
		t.Error("session index leaked an image from another chat's msg/attach folder")
	}
	if _, ok := idx.Find(Image, "d2"); ok {
		t.Error("short 2-char identifier matched unrelated prefix/substring file")
	}
	if _, ok := idx.Find(Image, "missing"); ok {
		t.Error("found a missing id")
	}
	if _, ok := idx.Find(File, "abc"); ok {
		t.Error("found an unindexed category")
	}
}

func TestFileStorageLayoutIsDiscoverable(t *testing.T) {
	base := t.TempDir()
	chatHash := md5Hex("session")
	image := filepath.Join(base, "FileStorage", "Image", "2026-05")
	thumb := filepath.Join(base, "FileStorage", "Image", "Thumb")
	msgThumb := filepath.Join(base, "FileStorage", "MsgAttach", chatHash, "2026-05", "Thumb", "Img")
	video := filepath.Join(base, "FileStorage", "Video", "2026-05")
	messageFile := filepath.Join(base, "FileStorage", "File", "2026-05")
	attachment := filepath.Join(base, "FileStorage", "MsgAttach", chatHash, "2026-05", "F")
	imageAttachment := filepath.Join(base, "FileStorage", "MsgAttach", chatHash, "2026-05", "Img")
	otherAttachment := filepath.Join(base, "FileStorage", "MsgAttach", md5Hex("other-chat"), "2026-05", "Img")
	for _, dir := range []string{image, thumb, msgThumb, video, messageFile, attachment, imageAttachment, otherAttachment} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range map[string]string{
		filepath.Join(image, "image-id.dat"):                   "image",
		filepath.Join(thumb, "image-id.dat"):                   "thumbnail",
		filepath.Join(msgThumb, "attached-image.dat"):          "thumbnail",
		filepath.Join(video, "video-id.mp4"):                   "video",
		filepath.Join(messageFile, "file.pdf"):                 "file",
		filepath.Join(attachment, "attach.pdf"):                "attachment",
		filepath.Join(imageAttachment, "attached-image.dat"):   "image",
		filepath.Join(otherAttachment, "other-chat-image.dat"): "other-chat",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	index := LoadIndex(base, "session", []Category{Image, Video, File}, 2)
	for _, test := range []struct {
		category Category
		id       string
		want     string
	}{
		{Image, "image-id", filepath.Join(image, "image-id.dat")},
		{Image, "attached-image", filepath.Join(imageAttachment, "attached-image.dat")},
		{Video, "video-id", filepath.Join(video, "video-id.mp4")},
		{File, "file", filepath.Join(messageFile, "file.pdf")},
		{File, "attach", filepath.Join(attachment, "attach.pdf")},
	} {
		if got, ok := index.Find(test.category, test.id); !ok || got != test.want {
			t.Errorf("Find(%s, %q) = %q, %v, want %q", test.category, test.id, got, ok, test.want)
		}
	}
	if _, ok := index.Find(Image, "other-chat-image"); ok {
		t.Error("session index matched another chat's MsgAttach image")
	}
	otherIndex := LoadIndex(base, "other-chat", []Category{Image}, 1)
	if got, ok := otherIndex.Find(Image, "other-chat-image"); !ok || got != filepath.Join(otherAttachment, "other-chat-image.dat") {
		t.Errorf("other session MsgAttach image = %q, %v", got, ok)
	}

	const cacheImgID = "00437c16256fa6f2316db8cffcc7dce0"
	if err := os.WriteFile(filepath.Join(imageAttachment, cacheImgID+".dat"), pngHead, 0o600); err != nil {
		t.Fatal(err)
	}
	cache := newCache(env.Env{}, base, "session", "")
	if loc, err := cache.Find(cacheImgID, Original); err != nil || loc.Path != filepath.Join(imageAttachment, cacheImgID+".dat") {
		t.Errorf("Cache.Find on FileStorage = %+v, %v", loc, err)
	}

	outDir := filepath.Join(t.TempDir(), "media-out")
	img := CachedImage{MIME: "image/png", Ext: "png", Data: pngHead, Variant: "standard"}
	if _, err := WritePrivate(outDir, cacheImgID, img); err != nil {
		t.Fatalf("first WritePrivate: %v", err)
	}
	updated := []byte("updated-png")
	img.Data = updated
	img.Ext = "png"
	p, err := WritePrivate(outDir, cacheImgID, img)
	if err != nil {
		t.Fatalf("second WritePrivate replacement failed: %v", err)
	}
	if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, updated) {
		t.Fatalf("replaced WritePrivate content = %v, %v", got, err)
	}
}

func TestPathStem(t *testing.T) {
	cases := map[string]string{"report.pdf": "report", "a/b.pdf": "b", "a/b/": "b", ".hidden": ".hidden", "x.tar.gz": "x.tar", "..": "", "": ""}
	for in, want := range cases {
		if got := pathStem(in); got != want {
			t.Errorf("pathStem(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestExportCachedSkipsUndecryptableV2(t *testing.T) {
	dir := t.TempDir()
	src := writeSample(t, dir, "x.dat", v2File(KeysFor(1, testAccount()), pngHead, nil, nil))
	out := filepath.Join(dir, "out")
	got, err := ExportCached(src, out, "x", nil)
	if err != nil || got.Kind != SkippedEncrypted {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("output dir created: %v", err)
	}
	k := KeysFor(1, testAccount())
	got, err = ExportCached(src, out, "x", &k)
	if err != nil || got.Kind != Written || got.Path != filepath.Join(out, "x.png") {
		t.Fatalf("got %+v, %v", got, err)
	}
}

// encodePureGoHEVC builds a real Annex B HEVC frame in pure Go (no external ffmpeg).
func encodePureGoHEVC(t *testing.T, w, h int, chroma hevc.ChromaFormat, fullRange bool) []byte {
	t.Helper()
	enc, err := hevc.NewEncoder(hevc.EncoderOptions{
		Width:  w,
		Height: h,
		QP:     20,
		Chroma: chroma,
		Color:  hevc.ColorDescription{Matrix: 6, FullRange: fullRange},
	})
	if err != nil {
		t.Fatal(err)
	}
	sw, sh := 1, 1
	if chroma == hevc.Chroma420 {
		sw, sh = 2, 2
	} else if chroma == hevc.Chroma422 {
		sw = 2
	}
	y := make([]uint8, w*h)
	for i := range y {
		y[i] = uint8(64 + (i % 128))
	}
	var cb, cr []uint8
	cw := 0
	if chroma != hevc.ChromaMono {
		cw = w / sw
		ch := h / sh
		cb = make([]uint8, cw*ch)
		cr = make([]uint8, cw*ch)
		for i := range cb {
			cb[i] = 100
			cr[i] = 156
		}
	}
	nals, err := enc.Encode(hevc.Frame{Y: y, Cb: cb, Cr: cr, StrideY: w, StrideC: cw})
	if err != nil {
		t.Fatal(err)
	}
	return hevc.MarshalAnnexB(nals)
}

func TestBuiltInHEVCAndWXGFToJPEG(t *testing.T) {
	if got := ResolveHEVCDecoder(env.Env{}); got != BuiltInHEVCDecoder {
		t.Fatalf("default ResolveHEVCDecoder = %q, want %q", got, BuiltInHEVCDecoder)
	}

	cases := []struct {
		name      string
		w, h      int
		chroma    hevc.ChromaFormat
		fullRange bool
	}{
		{"420 limited range", 64, 48, hevc.Chroma420, false},
		{"420 full range cropped", 66, 34, hevc.Chroma420, true},
		{"444 full range", 40, 40, hevc.Chroma444, true},
	}

	var streams [][]byte
	for _, c := range cases {
		stream := encodePureGoHEVC(t, c.w, c.h, c.chroma, c.fullRange)
		streams = append(streams, stream)

		// Wrap inside a WXGF container and convert with no external ffmpeg.
		wxgf := slices.Concat(
			wxgfMagic,
			[]byte{0x08, 'a', 'b', 'c'},
			binary.BigEndian.AppendUint32(nil, uint32(len(stream))),
			stream,
		)
		jpgBytes, err := WXGFToJPEG(BuiltInHEVCDecoder, wxgf)
		if err != nil {
			t.Fatalf("%s WXGFToJPEG: %v", c.name, err)
		}
		if DetectExt(jpgBytes) != "jpg" {
			t.Fatalf("%s output is not jpg", c.name)
		}
		img, err := jpeg.Decode(bytes.NewReader(jpgBytes))
		if err != nil {
			t.Fatalf("%s jpeg.Decode: %v", c.name, err)
		}
		if img.Bounds().Dx() != c.w || img.Bounds().Dy() != c.h {
			t.Fatalf("%s bounds = %dx%d, want %dx%d", c.name, img.Bounds().Dx(), img.Bounds().Dy(), c.w, c.h)
		}
	}

	results := HEVCsToJPEG(BuiltInHEVCDecoder, streams, 2)
	if len(results) != len(streams) {
		t.Fatalf("HEVCsToJPEG results = %d, want %d", len(results), len(streams))
	}
	for i, r := range results {
		if r.Err != nil || DetectExt(r.JPEG) != "jpg" {
			t.Fatalf("batch result %d: err=%v ext=%s", i, r.Err, DetectExt(r.JPEG))
		}
	}
}

// encodeTestHEVC needs an external ffmpeg with libx265; it reports false otherwise.
func encodeTestHEVC(ffmpeg, size, pixFmt string) ([]byte, bool) {
	out, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin", "-f", "lavfi",
		"-i", "testsrc2=size="+size, "-frames:v", "1", "-pix_fmt", pixFmt, "-c:v", "libx265",
		"-x265-params", "log-level=none", "-f", "hevc", "pipe:1").Output()
	return out, err == nil && len(out) > 0
}

func TestHEVCBatchMatchesSingle(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("external ffmpeg is unavailable")
	}
	var hevcs [][]byte
	for _, c := range [][2]string{{"64x48", "yuv420p"}, {"66x34", "yuvj420p"}, {"40x40", "yuv444p"}} {
		h, ok := encodeTestHEVC(ffmpeg, c[0], c[1])
		if !ok {
			t.Skip("ffmpeg with libx265 is unavailable")
		}
		hevcs = append(hevcs, h)
	}
	batch, err := HEVCBatchToJPEG(ffmpeg, hevcs)
	if err != nil {
		t.Fatal(err)
	}
	for i, h := range hevcs {
		single, err := HEVCToJPEG(ffmpeg, h)
		if err != nil || !bytes.Equal(single, batch[i]) {
			t.Fatalf("image %d differs: %v", i, err)
		}
	}
}

func TestCacheForwardedRecImages(t *testing.T) {
	home := t.TempDir()
	accountID := paths.AccountIDPrefix + "recuser"
	accountDir := accountID + "_a1b2"
	base := filepath.Join(paths.DocumentsAccountFilesDir(home), accountDir)
	chatUser := paths.AccountIDPrefix + "friend"
	chatHash := md5Hex(chatUser)

	kvDirs := paths.KVCommCandidateDirsForAccount(home, base)
	if len(kvDirs) == 0 {
		t.Fatal("no kvcomm candidate directories")
	}
	if err := os.MkdirAll(kvDirs[0], 0o755); err != nil {
		t.Fatal(err)
	}
	const code uint64 = 1020215821
	statFile := filepath.Join(kvDirs[0], fmt.Sprintf("key_%d_0_1_1700000000_1_3600_input.statistic", code))
	if err := os.WriteFile(statFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	keys := KeysFor(code, accountID)
	mainPlain := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x42}, 98257-4)...)
	thumbPlain := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x24}, 4223-4)...)

	mainV2 := v2File(keys, mainPlain[:1024], mainPlain[1024:90000], mainPlain[90000:])
	thumbV2 := v2File(keys, thumbPlain[:1024], nil, thumbPlain[1024:])

	recImgDir := filepath.Join(base, "msg", "attach", chatHash, "2026-04", "Rec", "dc35132fb20339e5", "Img")
	if err := os.MkdirAll(recImgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	mainPath := writeSample(t, recImgDir, "2", mainV2)
	thumbPath := writeSample(t, recImgDir, "2_t", thumbV2)
	nestedThumbPath := writeSample(t, recImgDir, "1_0_t", thumbV2)

	if sz, ok := cachedPayloadSize(mainPath); !ok || sz != 98257 {
		t.Fatalf("main V2 payload size = %d, %v; want 98257", sz, ok)
	}
	if sz, ok := cachedPayloadSize(thumbPath); !ok || sz != 4223 {
		t.Fatalf("thumb V2 payload size = %d, %v; want 4223", sz, ok)
	}
	_ = nestedThumbPath

	const (
		mainID        = "2371d5af5952ac8a4804ef7192ec0e1d"
		nestedThumbID = "11112222333344445555666677778888"
		sizeMatchID   = "aaaabbbbccccddddeeeeffff22223333"
	)

	e := env.Env{Home: home, TempDir: t.TempDir()}
	cache := NewCacheAtBase(e, base, chatUser, "")
	cache.SetForwardedLoader(func() (map[string][]ForwardedRef, error) {
		return map[string][]ForwardedRef{
			mainID: {
				{RecordDir: "dc35132fb20339e5", Month: "2026-04", Slot: "2", DataSize: 98257, ThumbSize: 4223},
			},
			nestedThumbID: {
				{RecordDir: "dc35132fb20339e5", Month: "2026-04", Slot: "1_0", DataSize: 50000, ThumbSize: 4223},
			},
			sizeMatchID: {
				// RecordDir omitted: size-verified fallback must still locate slot 2.
				{RecordDir: "", Month: "2026-04", Slot: "2", DataSize: 98257, ThumbSize: 4223},
			},
		}, nil
	})

	img, err := cache.Load(mainID, Original)
	if err != nil {
		t.Fatalf("Load main forwarded image: %v", err)
	}
	if img.Variant != "original" || img.Ext != "jpg" || !bytes.Equal(img.Data, mainPlain) {
		t.Fatalf("main forwarded image: variant=%q ext=%q len=%d", img.Variant, img.Ext, len(img.Data))
	}

	thumbImg, err := cache.Load(nestedThumbID, Original)
	if err != nil {
		t.Fatalf("Load thumbnail-only forwarded image: %v", err)
	}
	if thumbImg.Variant != "thumbnail" || thumbImg.Ext != "jpg" || !bytes.Equal(thumbImg.Data, thumbPlain) {
		t.Fatalf("thumbnail forwarded image: variant=%q ext=%q len=%d", thumbImg.Variant, thumbImg.Ext, len(thumbImg.Data))
	}

	fallbackImg, err := cache.Load(sizeMatchID, Original)
	if err != nil {
		t.Fatalf("Load size-matched forwarded image: %v", err)
	}
	if fallbackImg.Variant != "original" || !bytes.Equal(fallbackImg.Data, mainPlain) {
		t.Fatalf("size-matched forwarded image: variant=%q len=%d", fallbackImg.Variant, len(fallbackImg.Data))
	}
}

func TestForwardedVideoAndCoverLookupAndVerification(t *testing.T) {
	home := t.TempDir()
	const (
		accountID = "wxid_owner"
		chatUser  = "wxid_peer"
		code      = uint64(1020215821)
		recDir    = "rec_vid_01"
	)
	base := filepath.Join(paths.DocumentsAccountFilesDir(home), accountID+"_abcd")
	kvDir := paths.KVCommCandidateDirsForAccount(home, base)[0]
	if err := os.MkdirAll(kvDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeSample(t, kvDir, "key_1020215821_1_1_1_1_1_input.statistic", nil)

	keys := KeysFor(code, accountID)
	mp4Data := append([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'm', 'p', '4', '2'}, bytes.Repeat([]byte{0x42}, 500)...)
	mp4MD5 := md5BytesHex(mp4Data)
	coverPlain := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x24}, 600)...)
	coverMD5 := md5BytesHex(coverPlain)
	coverV2 := v2File(keys, coverPlain[:256], coverPlain[256:536], coverPlain[536:])

	badMP4 := append([]byte(nil), mp4Data...)
	badMP4[len(badMP4)-1] ^= 0xff
	const badMP4WantMD5 = "ffffffffffffffffffffffffffffffff"
	const badCoverWantMD5 = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

	chatAttach := filepath.Join(base, "msg", "attach", md5Hex(chatUser), "2026-04", "Rec", recDir)
	if err := os.MkdirAll(filepath.Join(chatAttach, "V"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(chatAttach, "Img"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeSample(t, filepath.Join(chatAttach, "V"), "0.mp4", mp4Data)
	writeSample(t, filepath.Join(chatAttach, "Img"), "0_t", coverV2)
	writeSample(t, filepath.Join(chatAttach, "V"), "1.mp4", badMP4)
	writeSample(t, filepath.Join(chatAttach, "Img"), "1_t", coverV2)

	// ParseMediaID accepts bare ids, cover:<id>, and [video ...] tags.
	for raw, want := range map[string]string{
		mp4MD5:              mp4MD5,
		"cover:" + coverMD5: coverMD5,
		"[video 0m12s " + mp4MD5 + " cover:" + coverMD5 + "]": mp4MD5,
		"[video 0m12s cover:" + coverMD5 + "]":                coverMD5,
	} {
		got, err := ParseMediaID(raw)
		if err != nil || got != want {
			t.Fatalf("ParseMediaID(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}

	e := env.Env{Home: home, TempDir: t.TempDir()}
	cache := NewCacheAtBase(e, base, chatUser, "")
	cache.SetForwardedLoader(func() (map[string][]ForwardedRef, error) {
		return map[string][]ForwardedRef{
			mp4MD5: {{
				Kind: ForwardedVideoKind, RecordDir: recDir, Month: "2026-04",
				Slot: "0", DataFmt: "mp4", DataSize: uint64(len(mp4Data)), FullMD5: mp4MD5,
			}},
			coverMD5: {{
				Kind: ForwardedVideoCoverKind, RecordDir: recDir, Month: "2026-04",
				Slot: "0", ThumbSize: uint64(len(coverPlain)), ThumbMD5: coverMD5,
			}},
			badMP4WantMD5: {{
				Kind: ForwardedVideoKind, RecordDir: recDir, Month: "2026-04",
				Slot: "1", DataFmt: "mp4", DataSize: uint64(len(badMP4)), FullMD5: badMP4WantMD5,
			}},
			badCoverWantMD5: {{
				Kind: ForwardedVideoCoverKind, RecordDir: recDir, Month: "2026-04",
				Slot: "1", ThumbSize: uint64(len(coverPlain)), ThumbMD5: badCoverWantMD5,
			}},
		}, nil
	})

	vid, err := cache.Load(mp4MD5, Original)
	if err != nil {
		t.Fatalf("Load forwarded video MP4: %v", err)
	}
	if vid.Variant != "video" || vid.Ext != "mp4" || !bytes.Equal(vid.Data, mp4Data) {
		t.Fatalf("forwarded video: variant=%q ext=%q len=%d", vid.Variant, vid.Ext, len(vid.Data))
	}

	cov, err := cache.Load(coverMD5, Original)
	if err != nil {
		t.Fatalf("Load forwarded video cover: %v", err)
	}
	if cov.Variant != "video cover" || cov.Ext != "jpg" || !bytes.Equal(cov.Data, coverPlain) {
		t.Fatalf("forwarded video cover: variant=%q ext=%q len=%d", cov.Variant, cov.Ext, len(cov.Data))
	}

	if _, err := cache.Load(badMP4WantMD5, Original); !errors.Is(err, ErrVerificationMismatch) {
		t.Fatalf("Load tampered MP4 err = %v, want ErrVerificationMismatch", err)
	}
	if _, err := cache.Load(badCoverWantMD5, Original); !errors.Is(err, ErrVerificationMismatch) {
		t.Fatalf("Load tampered cover err = %v, want ErrVerificationMismatch", err)
	}
}

func TestKeyRingRotationStrictV2PaddingWXGF4ByteStartCodeAndFileCatalog(t *testing.T) {
	acct := paths.AccountIDPrefix + "rotuser"
	k1 := KeysFor(1000001, acct)
	k2 := KeysFor(2000002, acct)
	jpg := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x33}, 48)...)
	v2WithK1 := v2File(k1, jpg[:20], jpg[20:36], jpg[36:])
	v2WithK2 := v2File(k2, pngHead, []byte("mid"), []byte("tail"))

	// 1. Wrong key must fail DecryptV2 with strict PKCS#7 padding error, never returning garbage.
	if _, err := DecryptV2(v2WithK1, k2); err == nil {
		t.Fatal("DecryptV2 accepted wrong key with invalid PKCS#7 padding")
	}
	// 2. DecryptV2Any decrypts files from both rotated keys in the same ring.
	ring := []Keys{k2, k1}
	dec1, err := DecryptV2Any(v2WithK1, ring)
	if err != nil || !bytes.Equal(dec1.Data, jpg) {
		t.Fatalf("DecryptV2Any(v2WithK1) = %v, len=%d", err, len(dec1.Data))
	}
	dec2, err := DecryptV2Any(v2WithK2, ring)
	if err != nil || dec2.Format.Ext != "png" {
		t.Fatalf("DecryptV2Any(v2WithK2) = %+v, %v", dec2.Format, err)
	}

	// 3. WXGFPartition with 4-byte 00 00 00 01 start code + HEVC VPS NAL header (0x40)
	//    must NOT self-overlap at offset+1 as 3-byte 00 00 01 with shifted length.
	hevcVPS := []byte{0x00, 0x00, 0x00, 0x01, 0x40, 0x01, 0x0c, 0x01, 0xff, 0xff}
	wxgf := append([]byte("wxgf\x0c\x00\x00\x00"), make([]byte, 4)...)
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(hevcVPS)))
	wxgf = append(wxgf, lenBuf[:]...)
	wxgf = append(wxgf, hevcVPS...)
	wxgf = append(wxgf, make([]byte, 4096)...) // trailing alpha/padding partition so (len<<8) would still fit!
	gotPart, err := WXGFPartition(wxgf)
	if err != nil || !bytes.Equal(gotPart, hevcVPS) {
		t.Fatalf("WXGFPartition = len %d (%v), want exact %d-byte HEVC VPS stream", len(gotPart), err, len(hevcVPS))
	}

	// 4. FileCatalog handles multi-dot `<fileext>tar.gz</fileext>` and refuses to
	//    cross-assign another month's file when MD5, StoredName, and Size are all absent.
	base := t.TempDir()
	session := paths.AccountIDPrefix + "catpeer"
	aprilDir := filepath.Join(base, "msg", "attach", md5Hex(session), "2026-04", "F")
	if err := os.MkdirAll(aprilDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tarPath := writeSample(t, aprilDir, "backup.tar.gz", []byte("tgz-payload-bytes"))
	writeSample(t, aprilDir, "monthly.pdf", []byte("%PDF-april"))

	cat := NewFileCatalog(base, session)
	resTar := cat.Resolve(FileSpec{Title: "backup.tar.gz", Ext: "tar.gz", Size: 17, Month: "2026-04"})
	if resTar.Status != FileMatched || resTar.Path != tarPath {
		t.Fatalf("Resolve(tar.gz) = %+v, want %s", resTar, tarPath)
	}
	resWrongMonth := cat.Resolve(FileSpec{Title: "monthly.pdf", Ext: "pdf", Month: "2026-03"})
	if resWrongMonth.Status != FileMissing {
		t.Fatalf("Resolve(wrong month without size/md5) = %+v, want FileMissing", resWrongMonth)
	}
}
