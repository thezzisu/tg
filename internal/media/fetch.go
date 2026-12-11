package media

import (
	"crypto/aes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/paths"
)

// Size selects which cached copy of an image Cache.Load prefers.
type Size int

const (
	// Preview is the client's standard-size copy, falling back to the
	// thumbnail.
	Preview Size = iota
	// Original is the full-resolution copy when it was downloaded.
	Original
)

// CachedImage is one image, sticker, video cover, or video read from the cache.
type CachedImage struct {
	MIME string
	// Ext matches MIME: jpg, png, gif, webp, or mp4.
	Ext  string
	Data []byte
	// Variant names the copy used, e.g. "original", "standard", "thumbnail",
	// "video cover", "video", or "sticker".
	Variant string
}

// ForwardedKind selects which Rec subdirectory and verification rules a
// ForwardedRef targets.
type ForwardedKind int

const (
	// ForwardedImageKind locates an embedded image under Rec/<dir>/Img/<slot>[_h|_t].
	ForwardedImageKind ForwardedKind = iota
	// ForwardedImageThumbKind locates an embedded image thumbnail under Rec/<dir>/Img/<slot>_t.
	ForwardedImageThumbKind
	// ForwardedVideoKind locates an embedded video under Rec/<dir>/V/<slot>.mp4.
	ForwardedVideoKind
	// ForwardedVideoCoverKind locates an embedded video cover under Rec/<dir>/Img/<slot>_t.
	ForwardedVideoCoverKind
	// ForwardedVoiceKind locates an embedded voice payload under Rec/<dir>/{A,V,F}/<slot>*.
	ForwardedVoiceKind
	// ForwardedStickerKind locates an embedded sticker in the sticker cache or Rec/<dir>/Img/<slot>.
	ForwardedStickerKind
	// TopLevelImageKind carries XML integrity bounds for a top-level image id.
	TopLevelImageKind
	// TopLevelVideoKind carries XML integrity bounds for a top-level video id.
	TopLevelVideoKind
)

// ForwardedRef locates one image, sticker, video, or video cover embedded inside
// a forwarded chat-history message (or top-level integrity metadata).
type ForwardedRef struct {
	Kind       ForwardedKind
	RecordDir  string
	LocalID    int64
	Month      string
	Slot       string
	DataFmt    string
	HDSize     uint64
	DataSize   uint64
	RawSize    uint64
	ThumbSize  uint64
	FullMD5    string
	RawMD5     string
	ThumbMD5   string
	StickerKey string
}

// IsMediaID reports whether id is a cache id: 32 lowercase hex characters.
// Anything else is rejected before it can reach a path.
func IsMediaID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if c := id[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// ParseMediaID accepts a bare id, `cover:<id>`, `[img:<id>]`, `[sticker:<id>]`,
// or `[video ... <id>]`, which people and models often copy as is.
func ParseMediaID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	for {
		switch {
		case strings.HasPrefix(id, "[img:"):
			id = id[len("[img:"):]
		case strings.HasPrefix(id, "[sticker:"):
			id = id[len("[sticker:"):]
		default:
			goto unwrapped
		}
	}
unwrapped:
	if strings.HasPrefix(id, "[video") {
		inner := strings.TrimRight(strings.TrimPrefix(id, "[video"), "]")
		for _, tok := range strings.Fields(strings.TrimPrefix(inner, ":")) {
			cand := strings.TrimPrefix(tok, "cover:")
			if IsMediaID(cand) {
				return cand, nil
			}
		}
	}
	id = strings.TrimPrefix(id, "cover:")
	id = strings.TrimRight(id, "]")
	if !IsMediaID(id) {
		return "", fmt.Errorf("'%s' is not a media id; pass the 32-character id from [img:<id>], [sticker:<id>], or [video ... <id>]", raw)
	}
	return id, nil
}

// DefaultOutputDir is where `tg media` writes decrypted copies unless told
// otherwise. The system temp directory is per user on macOS and cleaned up
// by the OS.
func DefaultOutputDir(e env.Env) string { return filepath.Join(e.TempDir, "tg-media") }

// WritePrivate writes img to `<dir>/<id>.<ext>` with mode 0600 in a 0700
// directory, replacing an earlier copy of the same id.
func WritePrivate(dir, id string, img CachedImage) (string, error) {
	if err := paths.EnsurePrivateDir(dir); err != nil {
		return "", fmt.Errorf("cannot create %s: %w", dir, err)
	}
	p := filepath.Join(dir, id+"."+img.Ext)
	tmp, err := paths.CreatePrivateTempFile(dir, ".tg-media-*.tmp")
	if err != nil {
		return "", fmt.Errorf("cannot write %s: %w", p, err)
	}
	tmpName := tmp.Name()
	_, writeErr := tmp.Write(img.Data)
	closeErr := tmp.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = os.Remove(tmpName)
		return "", fmt.Errorf("cannot write %s: %w", p, err)
	}
	if err := paths.ReplaceFile(tmpName, p); err != nil {
		_ = os.Remove(tmpName)
		return "", fmt.Errorf("cannot write %s: %w", p, err)
	}
	return p, nil
}

// ErrNoMediaBase means the local media cache directory does not exist.
var ErrNoMediaBase = errors.New("Local media cache not found; images are only available on this computer")

// ErrNotCached means no cached copy of the id exists in any month the cache
// covers.
var ErrNotCached = errors.New("not in the local cache (never downloaded, or cleared)")

// Cache loads cached images of one chat by id for `tg media` and resolves
// forwarded `Rec` image locations for `tg media` and `tg export`.
type Cache struct {
	env  env.Env
	base string
	// attachMonths are per-chat `<YYYY-MM>` attachment directories, newest first.
	attachMonths []string
	// imageDirs are `msg/attach/<md5(chat)>/<YYYY-MM>/Img`, newest first.
	imageDirs []string
	// videoDirs are `msg/video/<YYYY-MM>`, newest first.
	videoDirs []string

	forwardedLoader func() (map[string][]ForwardedRef, error)
	forwardedOnce   sync.Once
	forwardedRefs   map[string][]ForwardedRef
	forwardedErr    error

	keysMu  sync.Mutex
	hasKeys bool
	keys    Keys
}

// OpenCache opens the media cache of username. With minMonth (`YYYY-MM`,
// "" for none), month directories before it are invisible.
func OpenCache(e env.Env, username, minMonth string) (*Cache, error) {
	return OpenCacheForAccount(e, "", "", username, minMonth)
}

// OpenCacheForStore opens the media cache of username for the account owning dbDir.
func OpenCacheForStore(e env.Env, dbDir, username, minMonth string) (*Cache, error) {
	return OpenCacheForAccount(e, dbDir, "", username, minMonth)
}

// OpenCacheForAccount opens the media cache of username restricted to the
// account owning dbDir / accountID.
func OpenCacheForAccount(e env.Env, dbDir, accountID, username, minMonth string) (*Cache, error) {
	base, ok := FindBaseForAccount(e, dbDir, accountID)
	if !ok {
		return nil, ErrNoMediaBase
	}
	return newCache(e, base, username, minMonth), nil
}

// NewCacheAtBase opens a Cache rooted at an already-discovered media base.
func NewCacheAtBase(e env.Env, base, username, minMonth string) *Cache {
	return newCache(e, base, username, minMonth)
}

func newCache(e env.Env, base, username, minMonth string) *Cache {
	chatHash := md5Hex(username)
	chat := filepath.Join(base, "msg/attach", chatHash)
	c := &Cache{env: e, base: base}
	for _, m := range monthDirs(chat, minMonth) {
		c.attachMonths = append(c.attachMonths, m)
		c.imageDirs = append(c.imageDirs, filepath.Join(m, "Img"))
	}
	c.videoDirs = monthDirs(filepath.Join(base, "msg/video"), minMonth)

	fileStorage := filepath.Join(base, "FileStorage")
	if isDir(fileStorage) {
		fsChat := filepath.Join(fileStorage, "MsgAttach", chatHash)
		for _, m := range monthDirs(fsChat, minMonth) {
			c.attachMonths = append(c.attachMonths, m)
			for _, sub := range []string{"Img", "Image"} {
				c.imageDirs = append(c.imageDirs, filepath.Join(m, sub))
			}
		}
		c.imageDirs = append(c.imageDirs, monthDirs(filepath.Join(fileStorage, "Image"), minMonth)...)
		c.videoDirs = append(c.videoDirs, monthDirs(filepath.Join(fileStorage, "Video"), minMonth)...)
	}
	return c
}

// SetForwardedLoader registers a lazy loader for embedded images inside
// forwarded chat-history records, consulted only when top-level cache lookup
// misses.
func (c *Cache) SetForwardedLoader(fn func() (map[string][]ForwardedRef, error)) {
	c.forwardedLoader = fn
}

// Location is a cached file Find chose.
type Location struct {
	Path         string
	Variant      string
	IsVideo      bool
	IsSticker    bool
	StickerKey   string
	WantSize     uint64
	AltSize      uint64
	WantMD5      string
	AltMD5       string
	FallbackScan bool
}

// Find returns the first cached copy of id in variant order.
func (c *Cache) Find(id string, size Size) (Location, error) {
	locs, err := c.FindAll(id, size)
	if err != nil {
		return Location{}, err
	}
	return locs[0], nil
}

// TopImageBoundsForPath computes the expected (wantSize, altSize, wantMD5)
// bounds for one cached top-level image candidate path (`_h.dat`, `.dat`, or
// `_t.dat`) from the image message's XML attributes.
func TopImageBoundsForPath(path, fullMD5 string, hdSize, stdSize, rawSize, thumbSize uint64) (wantSize, altSize uint64, wantMD5 string) {
	lower := strings.ToLower(filepath.Base(path))
	stem, _ := splitName(lower)
	switch {
	case strings.HasSuffix(stem, "_t") || strings.Contains(lower, "thumb") || strings.Contains(lower, ".pic_thm"):
		return thumbSize, 0, ""
	case strings.HasSuffix(stem, "_h"):
		switch {
		case hdSize > 0:
			return hdSize, 0, fullMD5
		case rawSize > 0 && stdSize > 0 && rawSize != stdSize:
			return rawSize, stdSize, fullMD5
		case rawSize > 0:
			return rawSize, 0, fullMD5
		default:
			return stdSize, 0, fullMD5
		}
	default:
		wantMD5 = fullMD5
		if hdSize > 0 && stdSize > 0 && hdSize != stdSize {
			// `<img md5="..."/>` digests the HD original when both HD and mid-size
			// lengths are distinct, so only enforce size on the mid-size `.dat`.
			wantMD5 = ""
		}
		if stdSize > 0 && rawSize > 0 && stdSize != rawSize {
			return stdSize, rawSize, wantMD5
		}
		if stdSize > 0 {
			return stdSize, 0, wantMD5
		}
		return rawSize, 0, wantMD5
	}
}

// TopVideoBoundsForPath computes the expected (wantSize, altSize, wantMD5, altMD5)
// bounds for one cached top-level video or video-cover candidate path.
func TopVideoBoundsForPath(path, fullMD5, rawMD5 string, stdSize, rawSize, thumbSize uint64) (wantSize, altSize uint64, wantMD5, altMD5 string) {
	lower := strings.ToLower(filepath.Base(path))
	_, ext := splitName(lower)
	if isExportImageExt(ext) || strings.Contains(lower, "thumb") {
		if strings.Contains(lower, "_thumb") {
			return thumbSize, 0, "", ""
		}
		// `<id>.jpg` is a large video cover whose size differs from `<id>_thumb.jpg`.
		return 0, 0, "", ""
	}
	switch {
	case stdSize > 0 && rawSize > 0 && stdSize != rawSize:
		wantSize, altSize = stdSize, rawSize
	case stdSize > 0:
		wantSize = stdSize
	default:
		wantSize = rawSize
	}
	switch {
	case IsMediaID(fullMD5) && IsMediaID(rawMD5) && fullMD5 != rawMD5:
		wantMD5, altMD5 = fullMD5, rawMD5
	case IsMediaID(fullMD5):
		wantMD5 = fullMD5
	case IsMediaID(rawMD5):
		wantMD5 = rawMD5
	}
	return wantSize, altSize, wantMD5, altMD5
}

func (c *Cache) loadForwardedRefs() ([]ForwardedRef, map[string][]ForwardedRef, error) {
	if c.forwardedLoader == nil {
		return nil, nil, nil
	}
	c.forwardedOnce.Do(func() {
		c.forwardedRefs, c.forwardedErr = c.forwardedLoader()
	})
	return nil, c.forwardedRefs, c.forwardedErr
}

// FindAll returns every cached copy of id in variant preference order (newest
// month first within each variant), followed by forwarded `Rec` copies when a
// forwarded loader is configured.
func (c *Cache) FindAll(id string, size Size) ([]Location, error) {
	if !IsMediaID(id) {
		panic("media id must be validated by the caller")
	}
	_, refsByID, loaderErr := c.loadForwardedRefs()

	var topImg *ForwardedRef
	var topVid *ForwardedRef
	var stickerMeta *ForwardedRef
	for i := range refsByID[id] {
		r := &refsByID[id][i]
		switch r.Kind {
		case TopLevelImageKind:
			if topImg == nil {
				topImg = r
			}
		case TopLevelVideoKind:
			if topVid == nil {
				topVid = r
			}
		case ForwardedStickerKind:
			if stickerMeta == nil {
				stickerMeta = r
			}
		}
	}

	var out []Location
	seen := map[string]bool{}
	add := func(loc Location) {
		if !seen[loc.Path] {
			seen[loc.Path] = true
			out = append(out, loc)
		}
	}
	for _, cand := range candidates(id, size) {
		dirs := c.imageDirs
		if cand.video {
			dirs = c.videoDirs
		}
		for _, d := range dirs {
			p := filepath.Join(d, cand.name)
			if !isFile(p) {
				continue
			}
			loc := Location{Path: p, Variant: cand.variant, IsVideo: cand.rawVideo}
			if !cand.video && topImg != nil {
				loc.WantSize, loc.AltSize, loc.WantMD5 = TopImageBoundsForPath(
					p, topImg.FullMD5, topImg.HDSize, topImg.DataSize, topImg.RawSize, topImg.ThumbSize,
				)
			} else if cand.video && topVid != nil {
				loc.WantSize, loc.AltSize, loc.WantMD5, loc.AltMD5 = TopVideoBoundsForPath(
					p, topVid.FullMD5, topVid.RawMD5, topVid.DataSize, topVid.RawSize, topVid.ThumbSize,
				)
			}
			add(loc)
		}
	}
	if len(out) == 0 || c.forwardedLoader != nil {
		if loaderErr != nil && len(out) == 0 {
			return nil, loaderErr
		}
		for _, loc := range c.FindAllForwarded(refsByID[id], size) {
			add(loc)
		}
	}
	if p, ok := FindCachedSticker(c.base, id); ok {
		loc := Location{Path: p, Variant: "sticker", IsSticker: true, WantMD5: id}
		if stickerMeta != nil {
			loc.StickerKey = stickerMeta.StickerKey
			loc.WantSize = stickerMeta.DataSize
			if IsMediaID(stickerMeta.FullMD5) {
				loc.WantMD5 = stickerMeta.FullMD5
			}
		}
		add(loc)
	}
	if len(out) == 0 {
		return nil, ErrNotCached
	}
	return out, nil
}

// FindForwarded locates the best cached copy across one or more ForwardedRefs.
func (c *Cache) FindForwarded(refs []ForwardedRef, size Size) (Location, bool) {
	locs := c.FindAllForwarded(refs, size)
	if len(locs) == 0 {
		return Location{}, false
	}
	return locs[0], true
}

// FindAllForwarded lists every cached copy across refs in variant preference
// order (preferred tiers across all refs before thumbnail fallbacks).
func (c *Cache) FindAllForwarded(refs []ForwardedRef, size Size) []Location {
	if c == nil || len(refs) == 0 {
		return nil
	}
	var out []Location
	seen := map[string]bool{}
	add := func(loc Location) {
		if !seen[loc.Path] {
			seen[loc.Path] = true
			out = append(out, loc)
		}
	}

	var imageRefs []ForwardedRef
	for _, ref := range refs {
		switch ref.Kind {
		case ForwardedImageKind:
			if isValidForwardedSlot(ref.Slot) {
				imageRefs = append(imageRefs, ref)
			}
		case ForwardedImageThumbKind:
			if isValidForwardedSlot(ref.Slot) {
				for _, loc := range c.findForwardedImageThumbLocations(ref) {
					add(loc)
				}
			}
		case ForwardedVideoKind:
			if isValidForwardedSlot(ref.Slot) {
				for _, loc := range c.findForwardedVideoLocations(ref) {
					add(loc)
				}
			}
		case ForwardedVideoCoverKind:
			if isValidForwardedSlot(ref.Slot) {
				for _, loc := range c.findForwardedVideoCoverLocations(ref) {
					add(loc)
				}
			}
		case ForwardedVoiceKind:
			if isValidForwardedSlot(ref.Slot) {
				for _, loc := range c.findForwardedVoiceLocations(ref) {
					add(loc)
				}
			}
		case ForwardedStickerKind:
			for _, loc := range c.findForwardedStickerLocations(ref) {
				add(loc)
			}
		}
	}
	if len(imageRefs) > 0 {
		for _, tier := range forwardedTiers(size) {
			for _, ref := range imageRefs {
				for _, loc := range c.findForwardedInTierAll(ref, tier) {
					add(loc)
				}
			}
		}
	}
	return out
}

// FindForwardedRef locates the cached file for one embedded forwarded-record
// image under `<month>/Rec/<record>/Img/<slot>[_t]`.
func (c *Cache) FindForwardedRef(ref ForwardedRef, size Size) (Location, bool) {
	return c.FindForwarded([]ForwardedRef{ref}, size)
}

func (c *Cache) findAllForwardedByID(id string, size Size) ([]Location, error) {
	if c.forwardedLoader == nil {
		return nil, nil
	}
	c.forwardedOnce.Do(func() {
		c.forwardedRefs, c.forwardedErr = c.forwardedLoader()
	})
	if c.forwardedErr != nil {
		return nil, c.forwardedErr
	}
	return c.FindAllForwarded(c.forwardedRefs[id], size), nil
}

type forwardedTier struct {
	suffixes []string
	variant  string
	isThumb  bool
}

func forwardedTiers(size Size) []forwardedTier {
	if size == Preview {
		return []forwardedTier{
			{suffixes: []string{"", ".dat"}, variant: "original", isThumb: false},
			{suffixes: []string{"_t", "_t.dat"}, variant: "thumbnail", isThumb: true},
			{suffixes: []string{"_h", "_h.dat"}, variant: "original", isThumb: false},
		}
	}
	return []forwardedTier{
		{suffixes: []string{"_h", "_h.dat", "", ".dat"}, variant: "original", isThumb: false},
		{suffixes: []string{"_t", "_t.dat"}, variant: "thumbnail", isThumb: true},
	}
}

func (c *Cache) findForwardedInTierAll(ref ForwardedRef, tier forwardedTier) []Location {
	months := c.orderedAttachMonths(ref.Month)
	if len(months) == 0 {
		return nil
	}

	tierWantSize := ref.DataSize
	tierWantMD5 := ref.FullMD5
	siblingSize := ref.ThumbSize
	siblingSuffixes := []string{"_t", "_t.dat"}
	if tier.isThumb {
		tierWantSize = ref.ThumbSize
		tierWantMD5 = ref.ThumbMD5
		siblingSize = ref.DataSize
		siblingSuffixes = []string{"_h", "_h.dat", "", ".dat"}
	}

	var out []Location
	if dir := safeRecordDir(ref.RecordDir); dir != "" {
		for _, m := range months {
			imgDir := filepath.Join(m, "Rec", dir, "Img")
			for _, suf := range tier.suffixes {
				if p := filepath.Join(imgDir, ref.Slot+suf); isFile(p) {
					out = append(out, Location{
						Path:     p,
						Variant:  tier.variant,
						WantSize: tierWantSize,
						WantMD5:  tierWantMD5,
					})
				}
			}
		}
		return out
	}

	if ref.LocalID > 0 {
		prefix := strconv.FormatInt(ref.LocalID, 10) + "_"
		for _, m := range months {
			recRoot := filepath.Join(m, "Rec")
			entries, err := os.ReadDir(recRoot)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if !e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
					continue
				}
				imgDir := filepath.Join(recRoot, e.Name(), "Img")
				for _, suf := range tier.suffixes {
					if p := filepath.Join(imgDir, ref.Slot+suf); isFile(p) {
						out = append(out, Location{
							Path:     p,
							Variant:  tier.variant,
							WantSize: tierWantSize,
							WantMD5:  tierWantMD5,
						})
					}
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}

	if tierWantSize == 0 && !IsMediaID(tierWantMD5) {
		return nil
	}
	for _, m := range months {
		recRoot := filepath.Join(m, "Rec")
		entries, err := os.ReadDir(recRoot)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			imgDir := filepath.Join(recRoot, e.Name(), "Img")
			for _, suf := range tier.suffixes {
				p := filepath.Join(imgDir, ref.Slot+suf)
				if !isFile(p) {
					continue
				}
				if tierWantSize > 0 {
					if sz, ok := cachedPayloadSize(p); !ok || sz != tierWantSize {
						continue
					}
				}
				if siblingSize > 0 && !siblingPayloadMatches(imgDir, ref.Slot, siblingSuffixes, siblingSize) {
					continue
				}
				out = append(out, Location{
					Path:         p,
					Variant:      tier.variant,
					WantSize:     tierWantSize,
					WantMD5:      tierWantMD5,
					FallbackScan: true,
				})
			}
		}
	}
	return out
}

func siblingPayloadMatches(imgDir, slot string, suffixes []string, wantSize uint64) bool {
	for _, suf := range suffixes {
		p := filepath.Join(imgDir, slot+suf)
		if !isFile(p) {
			continue
		}
		sz, ok := cachedPayloadSize(p)
		return ok && sz == wantSize
	}
	return true
}

// cachedPayloadSize returns the decrypted byte size of a V2 cache file (from
// its 15-byte header and file length alone), or the raw file size for plain
// files.
func cachedPayloadSize(path string) (uint64, bool) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() < 0 {
		return 0, false
	}
	total := st.Size()
	head, err := readHead(path, v2HeaderLen)
	if err != nil {
		return 0, false
	}
	if len(head) == v2HeaderLen && IsV2(head) {
		aesLen := int64(binary.LittleEndian.Uint32(head[6:10]))
		xorLen := int64(binary.LittleEndian.Uint32(head[10:14]))
		aesCipherLen := (aesLen/aes.BlockSize + 1) * aes.BlockSize
		if aesLen%aes.BlockSize != 0 {
			aesCipherLen = (aesLen + aes.BlockSize - 1) / aes.BlockSize * aes.BlockSize
		}
		bodyStart := int64(v2HeaderLen) + aesCipherLen
		if bodyStart > total || xorLen > total-bodyStart {
			return 0, false
		}
		return uint64(aesLen + (total - bodyStart)), true
	}
	return uint64(total), true
}

func (c *Cache) orderedAttachMonths(preferMonth string) []string {
	if !isMonthName(preferMonth) || len(c.attachMonths) <= 1 {
		return c.attachMonths
	}
	out := make([]string, 0, len(c.attachMonths))
	for _, m := range c.attachMonths {
		if filepath.Base(m) == preferMonth {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return c.attachMonths
	}
	for _, m := range c.attachMonths {
		if filepath.Base(m) != preferMonth {
			out = append(out, m)
		}
	}
	return out
}

func isValidForwardedSlot(slot string) bool {
	if slot == "" || slot[0] == '_' || slot[len(slot)-1] == '_' {
		return false
	}
	prevUnderscore := false
	for i := 0; i < len(slot); i++ {
		c := slot[i]
		switch {
		case c >= '0' && c <= '9':
			prevUnderscore = false
		case c == '_':
			if prevUnderscore {
				return false
			}
			prevUnderscore = true
		default:
			return false
		}
	}
	return true
}

func safeRecordDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" || dir == "." || dir == ".." {
		return ""
	}
	for i := 0; i < len(dir); i++ {
		switch dir[i] {
		case '/', '\\', ':', 0:
			return ""
		}
	}
	return dir
}

func safeVideoExt(raw string) string {
	ext := strings.ToLower(strings.TrimLeft(strings.TrimSpace(raw), "."))
	if ext == "" || len(ext) > 8 {
		return "mp4"
	}
	for i := 0; i < len(ext); i++ {
		c := ext[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return "mp4"
		}
	}
	return ext
}

func videoSlotFileNames(slot, dataFmt string) []string {
	ext := safeVideoExt(dataFmt)
	if ext == "mp4" {
		return []string{slot + ".mp4"}
	}
	return []string{slot + "." + ext, slot + ".mp4"}
}

func (c *Cache) findForwardedVideoLocations(ref ForwardedRef) []Location {
	months := c.orderedAttachMonths(ref.Month)
	if len(months) == 0 {
		return nil
	}
	names := videoSlotFileNames(ref.Slot, ref.DataFmt)
	var out []Location
	if dir := safeRecordDir(ref.RecordDir); dir != "" {
		for _, m := range months {
			vDir := filepath.Join(m, "Rec", dir, "V")
			for _, name := range names {
				if p := filepath.Join(vDir, name); isFile(p) {
					out = append(out, Location{
						Path:     p,
						Variant:  "video",
						IsVideo:  true,
						WantSize: ref.DataSize,
						WantMD5:  ref.FullMD5,
					})
				}
			}
		}
		return out
	}

	if ref.LocalID > 0 {
		prefix := strconv.FormatInt(ref.LocalID, 10) + "_"
		for _, m := range months {
			recRoot := filepath.Join(m, "Rec")
			entries, err := os.ReadDir(recRoot)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if !e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
					continue
				}
				vDir := filepath.Join(recRoot, e.Name(), "V")
				for _, name := range names {
					if p := filepath.Join(vDir, name); isFile(p) {
						out = append(out, Location{
							Path:     p,
							Variant:  "video",
							IsVideo:  true,
							WantSize: ref.DataSize,
							WantMD5:  ref.FullMD5,
						})
					}
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}

	if ref.DataSize == 0 && !IsMediaID(ref.FullMD5) {
		return nil
	}
	for _, m := range months {
		recRoot := filepath.Join(m, "Rec")
		entries, err := os.ReadDir(recRoot)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			vDir := filepath.Join(recRoot, e.Name(), "V")
			for _, name := range names {
				p := filepath.Join(vDir, name)
				if VerifyForwardedVideoFile(p, ref.DataSize, ref.FullMD5) != nil {
					continue
				}
				out = append(out, Location{
					Path:         p,
					Variant:      "video",
					IsVideo:      true,
					WantSize:     ref.DataSize,
					WantMD5:      ref.FullMD5,
					FallbackScan: true,
				})
			}
		}
	}
	return out
}

func (c *Cache) findForwardedVideoCoverLocations(ref ForwardedRef) []Location {
	return c.findForwardedThumbSlotLocations(ref, "video cover")
}

func (c *Cache) findForwardedImageThumbLocations(ref ForwardedRef) []Location {
	return c.findForwardedThumbSlotLocations(ref, "thumbnail")
}

func (c *Cache) findForwardedStickerLocations(ref ForwardedRef) []Location {
	var out []Location
	if IsMediaID(ref.FullMD5) {
		if p, ok := FindCachedSticker(c.base, ref.FullMD5); ok {
			out = append(out, Location{
				Path:       p,
				Variant:    "sticker",
				IsSticker:  true,
				StickerKey: ref.StickerKey,
				WantSize:   ref.DataSize,
				WantMD5:    ref.FullMD5,
			})
		}
	}
	if isValidForwardedSlot(ref.Slot) {
		for _, tier := range forwardedTiers(Original) {
			for _, loc := range c.findForwardedInTierAll(ref, tier) {
				loc.Variant = "sticker"
				loc.IsSticker = true
				loc.StickerKey = ref.StickerKey
				out = append(out, loc)
			}
		}
		if dir := safeRecordDir(ref.RecordDir); dir != "" {
			for _, m := range c.orderedAttachMonths(ref.Month) {
				for _, p := range stickerSlotExtras(filepath.Join(m, "Rec", dir), ref.Slot) {
					out = append(out, Location{
						Path:       p,
						Variant:    "sticker",
						IsSticker:  true,
						StickerKey: ref.StickerKey,
						WantSize:   ref.DataSize,
						WantMD5:    ref.FullMD5,
					})
				}
			}
		}
	}
	return out
}

func stickerSlotExtras(recDir, slot string) []string {
	var out []string
	for _, sub := range []string{"F", "Emoji", "Emoticon"} {
		d := filepath.Join(recDir, sub)
		if !isDir(d) {
			continue
		}
		if p := filepath.Join(d, slot); isFile(p) {
			out = append(out, p)
		} else if isDir(p) {
			walkRegularFiles(p, false, func(f string) { out = append(out, f) })
		}
	}
	return out
}

func voiceSlotCandidates(recDir, slot, dataFmt string) []string {
	var out []string
	add := func(p string) {
		if isFile(p) {
			out = append(out, p)
		}
	}
	exts := []string{"", ".silk", ".amr", ".aud"}
	if ext := safeVideoExt(dataFmt); dataFmt != "" && ext != "" {
		exts = append([]string{"." + ext}, exts...)
	}
	for _, sub := range []string{"A", "Voice", "V", "F"} {
		dir := filepath.Join(recDir, sub)
		if !isDir(dir) {
			continue
		}
		for _, ext := range exts {
			add(filepath.Join(dir, slot+ext))
		}
		if slotDir := filepath.Join(dir, slot); isDir(slotDir) {
			walkRegularFiles(slotDir, false, add)
		}
	}
	return out
}

func (c *Cache) findForwardedVoiceLocations(ref ForwardedRef) []Location {
	months := c.orderedAttachMonths(ref.Month)
	if len(months) == 0 {
		return nil
	}
	var out []Location
	if dir := safeRecordDir(ref.RecordDir); dir != "" {
		for _, m := range months {
			for _, p := range voiceSlotCandidates(filepath.Join(m, "Rec", dir), ref.Slot, ref.DataFmt) {
				out = append(out, Location{
					Path:     p,
					Variant:  "voice",
					WantSize: ref.DataSize,
					WantMD5:  ref.FullMD5,
				})
			}
		}
		return out
	}

	if ref.LocalID > 0 {
		prefix := strconv.FormatInt(ref.LocalID, 10) + "_"
		for _, m := range months {
			recRoot := filepath.Join(m, "Rec")
			entries, err := os.ReadDir(recRoot)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if !e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
					continue
				}
				for _, p := range voiceSlotCandidates(filepath.Join(recRoot, e.Name()), ref.Slot, ref.DataFmt) {
					out = append(out, Location{
						Path:     p,
						Variant:  "voice",
						WantSize: ref.DataSize,
						WantMD5:  ref.FullMD5,
					})
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}

	if ref.DataSize == 0 && !IsMediaID(ref.FullMD5) {
		return nil
	}
	for _, m := range months {
		recRoot := filepath.Join(m, "Rec")
		entries, err := os.ReadDir(recRoot)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			for _, p := range voiceSlotCandidates(filepath.Join(recRoot, e.Name()), ref.Slot, ref.DataFmt) {
				if VerifyForwardedVideoFile(p, ref.DataSize, ref.FullMD5) != nil {
					continue
				}
				out = append(out, Location{
					Path:         p,
					Variant:      "voice",
					WantSize:     ref.DataSize,
					WantMD5:      ref.FullMD5,
					FallbackScan: true,
				})
			}
		}
	}
	return out
}

func (c *Cache) findForwardedThumbSlotLocations(ref ForwardedRef, variant string) []Location {
	months := c.orderedAttachMonths(ref.Month)
	if len(months) == 0 {
		return nil
	}
	suffixes := []string{"_t", "_t.dat"}
	var out []Location
	if dir := safeRecordDir(ref.RecordDir); dir != "" {
		for _, m := range months {
			imgDir := filepath.Join(m, "Rec", dir, "Img")
			for _, suf := range suffixes {
				if p := filepath.Join(imgDir, ref.Slot+suf); isFile(p) {
					out = append(out, Location{
						Path:     p,
						Variant:  variant,
						WantSize: ref.ThumbSize,
						WantMD5:  ref.ThumbMD5,
					})
				}
			}
		}
		return out
	}

	if ref.LocalID > 0 {
		prefix := strconv.FormatInt(ref.LocalID, 10) + "_"
		for _, m := range months {
			recRoot := filepath.Join(m, "Rec")
			entries, err := os.ReadDir(recRoot)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if !e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
					continue
				}
				imgDir := filepath.Join(recRoot, e.Name(), "Img")
				for _, suf := range suffixes {
					if p := filepath.Join(imgDir, ref.Slot+suf); isFile(p) {
						out = append(out, Location{
							Path:     p,
							Variant:  variant,
							WantSize: ref.ThumbSize,
							WantMD5:  ref.ThumbMD5,
						})
					}
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}

	if ref.ThumbSize == 0 && !IsMediaID(ref.ThumbMD5) {
		return nil
	}
	for _, m := range months {
		recRoot := filepath.Join(m, "Rec")
		entries, err := os.ReadDir(recRoot)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			imgDir := filepath.Join(recRoot, e.Name(), "Img")
			for _, suf := range suffixes {
				p := filepath.Join(imgDir, ref.Slot+suf)
				if !isFile(p) {
					continue
				}
				if ref.ThumbSize > 0 {
					if sz, ok := cachedPayloadSize(p); !ok || sz != ref.ThumbSize {
						continue
					}
				}
				out = append(out, Location{
					Path:         p,
					Variant:      variant,
					WantSize:     ref.ThumbSize,
					WantMD5:      ref.ThumbMD5,
					FallbackScan: true,
				})
			}
		}
	}
	return out
}

// Load returns the image, video cover, or forwarded video cached under id,
// decrypting V2 files, converting WXGF pictures, and falling back to lower-tier
// variants when a preferred copy is corrupt. Errors: ErrNotCached when absent,
// otherwise a description of why no cached copy could be decoded.
func (c *Cache) Load(id string, size Size) (CachedImage, error) {
	locs, err := c.FindAll(id, size)
	if err != nil {
		return CachedImage{}, err
	}
	samples := make([]string, len(locs))
	allFallback := true
	for i, loc := range locs {
		samples[i] = loc.Path
		if !loc.FallbackScan {
			allFallback = false
		}
	}
	var firstErr error
	allMismatch := true
	for _, loc := range locs {
		img, err := c.loadLocation(loc, samples)
		if err == nil {
			return img, nil
		}
		if !errors.Is(err, ErrVerificationMismatch) {
			allMismatch = false
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	if allFallback && allMismatch {
		return CachedImage{}, ErrNotCached
	}
	return CachedImage{}, firstErr
}

func (c *Cache) loadLocation(loc Location, samples []string) (CachedImage, error) {
	if loc.IsVideo {
		if err := VerifyVideoFileBounds(loc.Path, loc.WantSize, loc.AltSize, loc.WantMD5, loc.AltMD5); err != nil {
			return CachedImage{}, err
		}
		v2, err := FileIsV2(loc.Path)
		if err != nil {
			return CachedImage{}, fmt.Errorf("cannot read cached video: %w", err)
		}
		if v2 {
			return CachedImage{}, fmt.Errorf("unexpected V2-encrypted video file: %s", filepath.Base(loc.Path))
		}
		data, err := os.ReadFile(loc.Path)
		if err != nil {
			return CachedImage{}, fmt.Errorf("cannot read cached video: %w", err)
		}
		ext := DetectExt(data)
		if ext != "mp4" {
			return CachedImage{}, fmt.Errorf("unsupported or corrupt cached video: %s", filepath.Base(loc.Path))
		}
		return CachedImage{MIME: "video/mp4", Ext: "mp4", Data: data, Variant: loc.Variant}, nil
	}

	if loc.IsSticker {
		data, err := os.ReadFile(loc.Path)
		if err != nil {
			return CachedImage{}, fmt.Errorf("cannot read cached sticker: %w", err)
		}
		rawBytes := data
		f := Classify(data)
		if f.Kind == V2 {
			keys, err := c.mediaKeys(samples)
			if err != nil {
				return CachedImage{}, fmt.Errorf("cannot derive media keys: %w", err)
			}
			dec, err := DecryptV2(data, keys)
			if err != nil {
				return CachedImage{}, err
			}
			data, rawBytes, f = dec.Data, dec.Data, dec.Format
		}
		ext := f.Ext
		if f.Kind == Unknown {
			ext = "bin"
		}
		plainBytes := data
		if ext == "bin" && loc.StickerKey != "" {
			if plain, ok := DecryptStickerCBC(data, loc.StickerKey); ok {
				if pExt := DetectExt(plain); pExt != "bin" {
					plainBytes, ext = plain, pExt
				}
			}
		}
		if err := verifyStickerBounds(filepath.Base(loc.Path), rawBytes, plainBytes, loc.WantSize, loc.WantMD5); err != nil {
			return CachedImage{}, err
		}
		data = plainBytes
		if ext == "wxgf" {
			ffmpeg, err := FFmpegPath(c.env)
			if err != nil {
				return CachedImage{}, err
			}
			if data, err = WXGFToJPEG(ffmpeg, data); err != nil {
				return CachedImage{}, err
			}
			ext = "jpg"
		}
		mime, ok := imageMIME(ext)
		if !ok {
			return CachedImage{}, fmt.Errorf("cached sticker could not be decoded: %s", ext)
		}
		return CachedImage{MIME: mime, Ext: ext, Data: data, Variant: loc.Variant}, nil
	}

	data, err := os.ReadFile(loc.Path)
	if err != nil {
		return CachedImage{}, fmt.Errorf("cannot read cached file: %w", err)
	}
	f := Classify(data)
	if f.Kind == V2 {
		keys, err := c.mediaKeys(samples)
		if err != nil {
			return CachedImage{}, fmt.Errorf("cannot derive media keys: %w", err)
		}
		dec, err := DecryptV2(data, keys)
		if err != nil {
			return CachedImage{}, err
		}
		data, f = dec.Data, dec.Format
	}
	if err := verifyPayloadBoundsMulti(filepath.Base(loc.Path), data, loc.WantSize, loc.AltSize, loc.WantMD5, loc.AltMD5); err != nil {
		return CachedImage{}, err
	}
	if f.Kind == WXGF {
		ffmpeg, err := FFmpegPath(c.env)
		if err != nil {
			return CachedImage{}, err
		}
		if data, err = WXGFToJPEG(ffmpeg, data); err != nil {
			return CachedImage{}, err
		}
		f = Format{Kind: Plain, Ext: "jpg"}
	}
	mime, ok := imageMIME(f.Ext)
	if f.Kind != Plain || !ok {
		ext := f.Ext
		if f.Kind == Unknown {
			ext = "bin"
		}
		return CachedImage{}, fmt.Errorf("unsupported image format: %s", ext)
	}
	return CachedImage{MIME: mime, Ext: f.Ext, Data: data, Variant: loc.Variant}, nil
}

// mediaKeys derives and caches keys once a valid V2 sample verifies them.
func (c *Cache) mediaKeys(samples []string) (Keys, error) {
	c.keysMu.Lock()
	defer c.keysMu.Unlock()
	if c.hasKeys {
		return c.keys, nil
	}
	keys, err := FindKeys(c.env, c.base, samples)
	if err != nil {
		return Keys{}, err
	}
	c.keys, c.hasKeys = keys, true
	return keys, nil
}

type candidate struct {
	name     string
	variant  string
	video    bool
	rawVideo bool
}

// candidates lists the file names to try, in order: image copies
// (`<id>.dat`, `<id>_t.dat`, `<id>_h.dat`) then video covers and videos
// (`<id>_thumb.jpg`, `<id>.jpg`, `<id>.mp4`), each ordered by size preference.
func candidates(id string, size Size) []candidate {
	type v struct{ suffix, variant string }
	images := []v{{"", "standard"}, {"_t", "thumbnail"}, {"_h", "original"}}
	videos := []v{{"_thumb.jpg", "video cover"}, {".jpg", "large video cover"}}
	if size == Original {
		images = []v{{"_h", "original"}, {"", "standard"}, {"_t", "thumbnail"}}
		videos = []v{{".jpg", "large video cover"}, {"_thumb.jpg", "video cover"}}
	}
	var out []candidate
	for _, i := range images {
		out = append(out, candidate{name: id + i.suffix + ".dat", variant: i.variant})
	}
	for _, i := range videos {
		out = append(out, candidate{name: id + i.suffix, variant: i.variant, video: true})
	}
	out = append(out, candidate{name: id + ".mp4", variant: "video", video: true, rawVideo: true})
	return out
}

// monthDirs lists the `YYYY-MM` subdirectories of dir from minMonth on,
// newest first.
func monthDirs(dir, minMonth string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	months := selectMonths(names, minMonth)
	for i, m := range months {
		months[i] = filepath.Join(dir, m)
	}
	return months
}

// selectMonths keeps month names (`YYYY-MM`) not before minMonth ("" keeps
// all) and sorts them newest first.
func selectMonths(names []string, minMonth string) []string {
	var out []string
	for _, n := range names {
		if isMonthName(n) && n >= minMonth {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	slices.Reverse(out)
	return out
}

func isMonthName(s string) bool {
	if len(s) != 7 || s[4] != '-' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if i != 4 && (s[i] < '0' || s[i] > '9') {
			return false
		}
	}
	return true
}
