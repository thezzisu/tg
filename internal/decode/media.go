package decode

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
)

func trimSpace(s string) string { return strings.TrimSpace(s) }

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// parseUint parses like Rust's unsigned `str::parse`: an optional leading
// `+`, then decimal digits that fit in bits.
func parseUint(s string, bits int) (uint64, bool) {
	s = strings.TrimPrefix(s, "+")
	if s == "" || s[0] == '+' {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, bits)
	return v, err == nil
}

func attrUint(xml, attr string, bits int) (uint64, bool) {
	v, ok := ExtractXMLAttr(xml, attr)
	if !ok {
		return 0, false
	}
	return parseUint(v, bits)
}

// ImageTag renders `[img:<id>]`, or `[img]` when id is blank.
func ImageTag(id string) string {
	if id = trimSpace(id); id != "" {
		return "[img:" + id + "]"
	}
	return "[img]"
}

// StickerTag renders `[sticker:<id>]`, or `[sticker]` when id is blank.
func StickerTag(id string) string {
	if id = trimSpace(id); id != "" {
		return "[sticker:" + id + "]"
	}
	return "[sticker]"
}

func firstNonBlank(values ...string) string {
	for _, v := range values {
		if v = trimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

// ImageInfo is an image message (type 3) read from its XML.
type ImageInfo struct {
	AESKey      string
	MD5         string
	CDNThumbURL string
	CDNMidURL   string
	CDNBigURL   string
	ThumbWidth  uint32
	ThumbHeight uint32
	HDLength    uint64
	Length      uint64
	RawLength   uint64
	ThumbLength uint64
}

// Identifier is the trimmed AES key, else the thumbnail URL; "" when none.
func (i ImageInfo) Identifier() string {
	return NormalizeMediaID(firstNonBlank(i.AESKey, i.CDNThumbURL))
}

// Display is the image tag.
func (i ImageInfo) Display() string { return ImageTag(i.Identifier()) }

// ParseImageInfo reads image attributes from xml.
func ParseImageInfo(xml string) ImageInfo {
	var info ImageInfo
	info.AESKey, _ = ExtractXMLAttr(xml, "aeskey")
	if m, ok := ExtractXMLAttr(xml, "md5"); ok {
		info.MD5 = NormalizeMediaID(m)
	}
	info.CDNThumbURL, _ = ExtractXMLAttr(xml, "cdnthumburl")
	info.CDNMidURL, _ = ExtractXMLAttr(xml, "cdnmidiurl")
	info.CDNBigURL, _ = ExtractXMLAttr(xml, "cdndisplaybackupurl")
	if v, ok := attrUint(xml, "cdnthumbwidth", 32); ok {
		info.ThumbWidth = uint32(v)
	}
	if v, ok := attrUint(xml, "cdnthumbheight", 32); ok {
		info.ThumbHeight = uint32(v)
	}
	for _, attr := range []string{"hdlength", "cdnbigimgsize"} {
		if v, ok := attrUint(xml, attr, 64); ok && v > 0 {
			info.HDLength = v
			break
		}
	}
	for _, attr := range []string{"length", "cdnmidimgsize", "cdnmidimagerawlength"} {
		if v, ok := attrUint(xml, attr, 64); ok && v > 0 {
			info.Length = v
			break
		}
	}
	if v, ok := attrUint(xml, "rawlength", 64); ok {
		info.RawLength = v
	}
	if info.RawLength == 0 {
		info.RawLength = info.Length
	}
	if info.Length == 0 {
		info.Length = info.RawLength
	}
	if v, ok := attrUint(xml, "cdnthumblength", 64); ok {
		info.ThumbLength = v
	}
	return info
}

// VideoInfo is a video message (type 43) read from its XML.
type VideoInfo struct {
	AESKey         string
	MD5            string
	RawMD5         string
	CDNVideoURL    string
	CDNThumbURL    string
	ThumbWidth     uint32
	ThumbHeight    uint32
	PlayLength     uint32
	Length         uint64
	RawVideoLength uint64
	ThumbLength    uint64
}

// Display renders `[video MmSSs WxH]`, omitting unknown parts.
func (v VideoInfo) Display() string {
	out := "[video"
	if v.PlayLength > 0 {
		out += fmt.Sprintf(" %dm%02ds", v.PlayLength/60, v.PlayLength%60)
	}
	if v.ThumbWidth > 0 && v.ThumbHeight > 0 {
		out += fmt.Sprintf(" %dx%d", v.ThumbWidth, v.ThumbHeight)
	}
	return out + "]"
}

// ParseVideoInfo reads video attributes from xml.
func ParseVideoInfo(xml string) VideoInfo {
	var info VideoInfo
	info.AESKey, _ = ExtractXMLAttr(xml, "aeskey")
	if m, ok := ExtractXMLAttr(xml, "md5"); ok {
		info.MD5 = NormalizeMediaID(m)
	}
	if m, ok := ExtractXMLAttr(xml, "rawmd5"); ok {
		info.RawMD5 = NormalizeMediaID(m)
	}
	info.CDNVideoURL, _ = ExtractXMLAttr(xml, "cdnvideourl")
	info.CDNThumbURL, _ = ExtractXMLAttr(xml, "cdnthumburl")
	if v, ok := attrUint(xml, "cdnthumbwidth", 32); ok {
		info.ThumbWidth = uint32(v)
	}
	if v, ok := attrUint(xml, "cdnthumbheight", 32); ok {
		info.ThumbHeight = uint32(v)
	}
	if v, ok := attrUint(xml, "playlength", 32); ok {
		info.PlayLength = uint32(v)
	}
	if v, ok := attrUint(xml, "length", 64); ok {
		info.Length = v
	}
	for _, attr := range []string{"rawvideolength", "rawlength"} {
		if v, ok := attrUint(xml, attr, 64); ok && v > 0 {
			info.RawVideoLength = v
			break
		}
	}
	if v, ok := attrUint(xml, "cdnthumblength", 64); ok {
		info.ThumbLength = v
	}
	return info
}

// StickerInfo is a sticker message (type 47) read from its XML.
type StickerInfo struct {
	MD5         string
	AESKey      string
	ProductID   string
	URL         string
	CDNURL      string
	EncryptURL  string
	ExternURL   string
	ExternMD5   string
	ThumbURL    string
	PackName    string
	PackURL     string
	Len         uint64
	Width       uint32
	Height      uint32
	HasEmojiBuf bool
}

// Identifier is the first non-blank of md5, extern md5, CDN, extern, plain,
// thumbnail and encrypted URLs; "" when none.
func (s StickerInfo) Identifier() string {
	return firstNonBlank(s.MD5, s.ExternMD5, s.CDNURL, s.ExternURL, s.URL, s.ThumbURL, s.EncryptURL)
}

// Display is the sticker tag, or `[sticker <pack>]` (with ` (embedded)` when
// the XML embeds image bytes) when there is no identifier.
func (s StickerInfo) Display() string {
	if id := s.Identifier(); id != "" {
		return StickerTag(id)
	}
	name := ""
	if s.PackName != "" {
		name = " " + s.PackName
	} else if s.ProductID != "" {
		short := s.ProductID[strings.LastIndexByte(s.ProductID, '.')+1:]
		if len(short) <= 30 {
			name = " " + short
		}
	}
	if s.HasEmojiBuf {
		return "[sticker" + name + " (embedded)]"
	}
	return "[sticker" + name + "]"
}

// ParseStickerInfo reads sticker attributes from xml.
func ParseStickerInfo(xml string) StickerInfo {
	var info StickerInfo
	info.MD5, _ = ExtractXMLAttr(xml, "md5")
	info.MD5 = NormalizeMediaID(info.MD5)
	info.AESKey, _ = ExtractXMLAttr(xml, "aeskey")
	info.ProductID, _ = ExtractXMLAttr(xml, "productid")
	info.URL, _ = ExtractXMLAttr(xml, "url")
	info.CDNURL, _ = ExtractXMLAttr(xml, "cdnurl")
	info.EncryptURL, _ = ExtractXMLAttr(xml, "encrypturl")
	info.ExternURL, _ = ExtractXMLAttr(xml, "externurl")
	info.ExternMD5, _ = ExtractXMLAttr(xml, "externmd5")
	info.ExternMD5 = NormalizeMediaID(info.ExternMD5)
	info.ThumbURL, _ = ExtractXMLAttr(xml, "thumburl")
	info.PackName, _ = ExtractXMLTag(xml, "packname")
	info.PackURL, _ = ExtractXMLAttr(xml, "packurl")
	if v, ok := attrUint(xml, "len", 64); ok {
		info.Len = v
	}
	if v, ok := attrUint(xml, "width", 32); ok {
		info.Width = uint32(v)
	}
	if v, ok := attrUint(xml, "height", 32); ok {
		info.Height = uint32(v)
	}
	info.HasEmojiBuf = strings.Contains(xml, "<emojibuf>")
	return info
}

// LinkInfo is a link app message (type 49, subtype 5).
type LinkInfo struct {
	Title, Description, URL string
}

// Display renders `[link] title - desc`, plus the URL on its own line when
// it is shorter than 120 bytes.
func (l LinkInfo) Display() string {
	parts := []string{"[link]"}
	if l.Title != "" {
		parts = append(parts, l.Title)
	}
	if l.Description != "" {
		parts = append(parts, "- "+l.Description)
	}
	if l.URL != "" && len(l.URL) < 120 {
		parts = append(parts, "\n  "+l.URL)
	}
	return strings.Join(parts, " ")
}

// ParseLinkInfo reads a subtype-5 app message; false for other subtypes.
func ParseLinkInfo(xml string) (LinkInfo, bool) {
	if appMessageType(xml) != 5 {
		return LinkInfo{}, false
	}
	outer := outerAppMsgXML(xml)
	var l LinkInfo
	l.Title, _ = ExtractXMLTag(outer, "title")
	l.Title = trimSpace(StripCDATA(l.Title))
	l.Description, _ = ExtractXMLTag(outer, "des")
	l.Description = trimSpace(StripCDATA(l.Description))
	l.URL, _ = ExtractXMLTag(outer, "url")
	l.URL = trimSpace(StripCDATA(l.URL))
	return l, true
}

// MiniProgramInfo is a mini program app message (type 49, subtype 33 or 36).
type MiniProgramInfo struct {
	Title, AppName, PagePath string
}

// Display renders `[mini program] title - app`, plus a path line when it is
// shorter than 80 bytes.
func (m MiniProgramInfo) Display() string {
	title := m.Title
	if title == "" {
		title = "mini program"
	}
	out := "[mini program] " + title
	if m.AppName != "" {
		out += " - " + m.AppName
	}
	if m.PagePath != "" && len(m.PagePath) < 80 {
		out += "\n  path: " + m.PagePath
	}
	return out
}

// ParseMiniProgramInfo reads a subtype-33 or subtype-36 app message; false otherwise.
func ParseMiniProgramInfo(xml string) (MiniProgramInfo, bool) {
	sub := appMessageType(xml)
	if sub != 33 && sub != 36 {
		return MiniProgramInfo{}, false
	}
	outer := outerAppMsgXML(xml)
	var m MiniProgramInfo
	m.Title, _ = ExtractXMLTag(outer, "title")
	m.Title = trimSpace(StripCDATA(m.Title))
	m.AppName, _ = ExtractXMLTag(outer, "appname")
	m.AppName = trimSpace(StripCDATA(m.AppName))
	m.PagePath, _ = ExtractXMLTag(outer, "pagepath")
	m.PagePath = trimSpace(StripCDATA(m.PagePath))
	return m, true
}

// FileInfo is a file attachment app message (type 49, subtype 6 or 62).
type FileInfo struct {
	Title    string
	TotalLen uint64
	FileExt  string
}

// Display renders `[file] name (size)`. The name falls back to fallback,
// then to `unknown_file[.ext]`.
func (f FileInfo) Display(fallback string) string {
	name := firstNonBlank(StripCDATA(f.Title), fallback)
	if name == "" {
		ext := strings.TrimLeft(trimSpace(StripCDATA(f.FileExt)), ".")
		if ext == "" {
			name = "unknown_file"
		} else {
			name = "unknown_file." + ext
		}
	}
	if size := FormatFileSize(f.TotalLen); size != "" {
		return "[file] " + name + " (" + size + ")"
	}
	return "[file] " + name
}

// ParseFileInfo reads a subtype 6/62 app message; false for pats and other
// subtypes.
func ParseFileInfo(xml string) (FileInfo, bool) {
	if IsPatAppMessage(xml) {
		return FileInfo{}, false
	}
	sub := appMessageType(xml)
	if sub != 6 && sub != 62 {
		return FileInfo{}, false
	}
	outer := outerAppMsgXML(xml)
	var f FileInfo
	if title, ok := ExtractXMLTag(outer, "title"); ok {
		f.Title = trimSpace(StripCDATA(title))
	}
	if v, ok := ExtractXMLTag(outer, "totallen"); ok {
		f.TotalLen, _ = parseUint(trimSpace(StripCDATA(v)), 64)
	}
	if ext, ok := ExtractXMLTag(outer, "fileext"); ok {
		f.FileExt = trimSpace(StripCDATA(ext))
	}
	return f, true
}

// ShortVideoFeedInfo is a short video feed app message (type 49, subtype 51).
type ShortVideoFeedInfo struct {
	Title, Nickname, Description string
	feedType, mediaType          int64
	hasFeedType, hasMediaType    bool
}

// IsVideo reports whether the feed item is a video.
func (s ShortVideoFeedInfo) IsVideo() bool {
	return (s.hasMediaType && s.mediaType == 4) || (s.hasFeedType && s.feedType == 4)
}

// ParseShortVideoFeedInfo reads a subtype-51 message with a `finderFeed`;
// false otherwise.
func ParseShortVideoFeedInfo(xml string) (ShortVideoFeedInfo, bool) {
	if appMessageType(xml) != 51 {
		return ShortVideoFeedInfo{}, false
	}
	outer := outerAppMsgXML(xml)
	feed, ok := ExtractXMLTag(outer, "finderFeed")
	if !ok {
		return ShortVideoFeedInfo{}, false
	}
	media, _ := ExtractXMLTag(feed, "media")
	var s ShortVideoFeedInfo
	s.Title = shortVideoTitle(outer, feed, media)
	s.Nickname, _ = extractCleanXMLTag(feed, "nickname")
	s.Description, _ = extractCleanXMLTag(feed, "desc")
	s.feedType, s.hasFeedType = ExtractXMLTagInt(feed, "feedType")
	s.mediaType, s.hasMediaType = ExtractXMLTagInt(media, "mediaType")
	return s, true
}

func extractCleanXMLTag(xml, tag string) (string, bool) {
	v, ok := ExtractXMLTag(xml, tag)
	if !ok {
		return "", false
	}
	v = trimSpace(StripCDATA(v))
	if v == "" || strings.EqualFold(v, "null") {
		return "", false
	}
	return v, true
}

func shortVideoTitle(xml, feed, media string) string {
	if t, ok := extractCleanXMLTag(feed, "title"); ok {
		return t
	}
	if t, ok := extractCleanXMLTag(media, "title"); ok {
		return t
	}
	if t, ok := extractCleanXMLTag(xml, "title"); ok && !isUpgradeTitle(t) {
		return t
	}
	return ""
}

func isUpgradeTitle(v string) bool {
	return strings.Contains(v, "\u4e0d\u652f\u6301\u5c55\u793a\u8be5\u5185\u5bb9") ||
		strings.Contains(v, "\u5347\u7ea7\u81f3\u6700\u65b0\u7248\u672c")
}

// IsShortVideoAppMessage reports a subtype-51 feed message that is a video.
func IsShortVideoAppMessage(xml string) bool {
	info, ok := ParseShortVideoFeedInfo(xml)
	return ok && info.IsVideo()
}

// outerAppMsgXML strips nested <recorditem> and <refermsg> bodies so outer
// <appmsg> fields (<type>, <title>, <des>, <patinfo>) are never shadowed by
// embedded chat-history or quoted message markup.
func outerAppMsgXML(xml string) string {
	for _, nested := range []string{"recorditem", "refermsg"} {
		if e, ok := FindXMLElement(xml, nested); ok {
			xml = xml[:e.Start] + xml[e.End:]
		}
	}
	return xml
}

// IsPatAppMessage reports a pat interaction app message.
func IsPatAppMessage(xml string) bool {
	return strings.Contains(outerAppMsgXML(xml), "<patinfo")
}

// LocalTypeLow32 is the message type stored in local_type's low 32 bits.
func LocalTypeLow32(localType int64) int64 { return int64(uint64(localType) & 0xffff_ffff) }

// AppMessageSubtype is the app message subtype carried in local_type's high
// 32 bits; false unless the low bits are 49 and the subtype is non-zero.
func AppMessageSubtype(localType int64) (int64, bool) {
	encoded := uint64(localType)
	if encoded&0xffff_ffff != 49 {
		return 0, false
	}
	sub := encoded >> 32
	return int64(sub), sub != 0
}

// MediaType classifies a top-level message's media for export and query:
// "image", "voice", "video", "sticker" or "file"; "" when it has none.
func MediaType(localType int64, rawBody string) string {
	for _, a := range ExtractAttachments(Raw{LocalType: localType, Body: rawBody}) {
		if !a.Forwarded {
			return a.Kind.MediaQueryType()
		}
	}
	return ""
}

func isFileAppMessage(localType int64, rawBody string) bool {
	if IsPatAppMessage(rawBody) {
		return false
	}
	if sub, ok := AppMessageSubtype(localType); ok && (sub == 6 || sub == 62) {
		return true
	}
	t := appMessageType(rawBody)
	return t == 6 || t == 62
}

// HasMediaType reports whether a message carries the named media type ("image",
// "voice", "video", "sticker", or "file"), either as a top-level attachment or
// embedded inside a forwarded chat-history record.
func HasMediaType(localType int64, rawBody, want string) bool {
	if want == "" {
		return false
	}
	for _, a := range ExtractAttachments(Raw{LocalType: localType, Body: rawBody}) {
		if a.Kind.MediaQueryType() == want {
			return true
		}
	}
	return false
}

// FileAttachment holds metadata extracted from a top-level file message
// (type 62, or appmsg subtype 6/62) for local file disambiguation.
type FileAttachment struct {
	StoredName string
	Title      string
	Ext        string
	MD5        string
	TotalLen   uint64
}

// ParseFileAttachment extracts disambiguation metadata for a top-level file
// message; ok is false when the message is not a file attachment or names no
// file.
func ParseFileAttachment(localType int64, rawBody string, packed []byte) (FileAttachment, bool) {
	for _, a := range ExtractAttachments(Raw{LocalType: localType, Body: rawBody, Packed: packed}) {
		if !a.Forwarded && a.Kind == AttachmentFile {
			if a.StoredName == "" && a.Title == "" && a.FullMD5 == "" {
				return FileAttachment{}, false
			}
			return FileAttachment{
				StoredName: a.StoredName,
				Title:      a.Title,
				Ext:        a.Ext,
				MD5:        a.FullMD5,
				TotalLen:   a.DataSize,
			}, true
		}
	}
	return FileAttachment{}, false
}

// FormatFileSize renders a byte count as B, whole KB, or MB/GB with one
// decimal; "" for zero.
func FormatFileSize(bytes uint64) string {
	const kb, mb, gb = 1024.0, 1024.0 * 1024.0, 1024.0 * 1024.0 * 1024.0
	switch {
	case bytes == 0:
		return ""
	case bytes >= 1<<30:
		return strconv.FormatFloat(float64(bytes)/gb, 'f', 1, 64) + "GB"
	case bytes >= 1<<20:
		return strconv.FormatFloat(float64(bytes)/mb, 'f', 1, 64) + "MB"
	case bytes >= 1<<10:
		return strconv.FormatUint(uint64(math.Round(float64(bytes)/kb)), 10) + "KB"
	default:
		return strconv.FormatUint(bytes, 10) + "B"
	}
}

// SanitizeFilename replaces every rune that is not alphanumeric (Unicode
// Alphabetic or Numeric), `-` or `_` with `_`.
func SanitizeFilename(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if isAlphanumeric(r) || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// isAlphanumeric matches Rust's char::is_alphanumeric: the Alphabetic
// property (letters, letter numbers, Other_Alphabetic) or a Numeric category.
func isAlphanumeric(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.Other_Alphabetic, r)
}
