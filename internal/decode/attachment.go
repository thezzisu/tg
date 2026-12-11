package decode

import (
	"strconv"
	"strings"
)

// AttachmentKind classifies a structured attachment extracted from a message.
type AttachmentKind string

const (
	AttachmentImage       AttachmentKind = "image"
	AttachmentVideo       AttachmentKind = "video"
	AttachmentVideoCover  AttachmentKind = "video_cover"
	AttachmentSticker     AttachmentKind = "sticker"
	AttachmentFile        AttachmentKind = "file"
	AttachmentVoice       AttachmentKind = "voice"
	AttachmentRemoteVideo AttachmentKind = "remote_video"
)

// MediaQueryType returns the `tg query --has` media category satisfied by k
// ("image", "video", "sticker", "file", or "voice"), or "" if none.
func (k AttachmentKind) MediaQueryType() string {
	switch k {
	case AttachmentImage:
		return "image"
	case AttachmentVideo, AttachmentVideoCover, AttachmentRemoteVideo:
		return "video"
	case AttachmentSticker:
		return "sticker"
	case AttachmentFile:
		return "file"
	case AttachmentVoice:
		return "voice"
	default:
		return ""
	}
}

// Attachment is the unified intermediate representation of one top-level or
// forwarded attachment inside a message, consumed across transcript decoding,
// `tg query --has`, `tg media`, and `tg export`.
type Attachment struct {
	Kind         AttachmentKind
	Forwarded    bool
	Slot         string
	DataType     int64
	ID           string
	FullMD5      string
	RawMD5       string
	ThumbFullMD5 string
	DataID       string
	Title        string
	StoredName   string
	Ext          string
	HDSize       uint64
	DataSize     uint64
	RawSize      uint64
	ThumbSize    uint64
	Duration     uint32
	Sticker      StickerInfo
}

// NormalizeMediaID trims whitespace/CDATA and lowercases 32-character ASCII
// hexadecimal digests so uppercase client MD5s satisfy strict 32-hex checks.
// Non-digest identifiers (filenames, URLs, short dataids) are returned trimmed.
func NormalizeMediaID(raw string) string {
	s := trimSpace(StripCDATA(raw))
	if len(s) != 32 {
		return s
	}
	hasUpper := false
	for i := 0; i < 32; i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
		case c >= 'A' && c <= 'F':
			hasUpper = true
		default:
			return s
		}
	}
	if hasUpper {
		return strings.ToLower(s)
	}
	return s
}

// ForwardedSticker is a sticker item (`datatype="37"`) embedded in a forwarded
// chat-history record (`appmsg` type 19).
type ForwardedSticker struct {
	Slot         string
	ID           string
	MD5          string
	ThumbFullMD5 string
	DataID       string
	AESKey       string
	DataSize     uint64
	ThumbSize    uint64
	DataFmt      string
	Title        string
}

// Display renders `[sticker:<id>]` or `[sticker]` / `[sticker] <title>`.
func (s ForwardedSticker) Display() string {
	if s.ID != "" {
		return StickerTag(s.ID)
	}
	return fallbackTagWithTitle("sticker", s.Title)
}

// ForwardedVoice is a voice item (`datatype="3"`) embedded in a forwarded
// chat-history record (`appmsg` type 19).
type ForwardedVoice struct {
	Slot        string
	FullMD5     string
	DataID      string
	DataSize    uint64
	DataFmt     string
	DurationSec uint32
	Title       string
}

// Display renders `[voice <Ns> <fullmd5>]` (omitting absent fields).
func (v ForwardedVoice) Display() string {
	if v.DurationSec == 0 && v.FullMD5 == "" {
		return fallbackTagWithTitle("voice", v.Title)
	}
	out := "[voice"
	if v.DurationSec > 0 {
		out += " " + strconv.FormatUint(uint64(v.DurationSec), 10) + "s"
	}
	if v.FullMD5 != "" {
		out += " " + v.FullMD5
	}
	out += "]"
	if v.Title != "" {
		out += " " + v.Title
	}
	return out
}

// ExtractAttachments inspects a raw message row once and returns every
// structured attachment it carries, whether top-level, wrapped as internal XML
// inside a text/card row, or embedded at any depth inside a forwarded
// chat-history `<recorditem>`.
func ExtractAttachments(r Raw) []Attachment {
	t := TypeOf(r.LocalType)
	if t == TypeSystem || t == TypeRevoke {
		return nil
	}
	_, clean := ParseSenderPrefix(r.Body)
	if IsPatAppMessage(clean) {
		return nil
	}

	switch t {
	case TypeImage:
		return []Attachment{topLevelImageAttachment(clean, r.Packed)}
	case TypeVoice:
		dur, _ := extractVoiceDurationSecs(clean)
		return []Attachment{{Kind: AttachmentVoice, Duration: uint32(max(dur, 0))}}
	case TypeVideo:
		return []Attachment{topLevelVideoAttachment(clean, r.Packed)}
	case TypeSticker:
		return []Attachment{topLevelStickerAttachment(clean)}
	case TypeFile:
		return []Attachment{topLevelFileAttachment(r.LocalType, clean, r.Packed)}
	case TypeMail, TypeContactCard, TypeLocation, TypeCall, TypeExternalCard, TypeMusic, TypeRedEnvelope, TypeTransfer:
		return nil
	case TypeLink:
		return extractAppOrForwardedAttachments(r.LocalType, clean, r.Packed)
	default:
		return extractEmbeddedXMLAttachments(r.LocalType, clean, r.Packed)
	}
}

// HasForwardedAttachments reports whether a message contains any media or file
// items inside a forwarded chat-history `<recorditem>`.
func HasForwardedAttachments(localType int64, rawBody string) bool {
	for _, a := range ExtractAttachments(Raw{LocalType: localType, Body: rawBody}) {
		if a.Forwarded {
			return true
		}
	}
	return false
}

func topLevelMediaID(clean string, packed []byte) string {
	if len(packed) > 0 {
		if v2, ok := ParsePackedV2(packed); ok {
			if v2.Image != nil && v2.Image.Identifier() != "" {
				return v2.Image.Identifier()
			}
			if v2.Video != nil && trimSpace(v2.Video.Filename) != "" {
				return NormalizeMediaID(v2.Video.Filename)
			}
		}
		if v1, ok := ParsePackedV1(packed); ok && trimSpace(v1.Filename) != "" {
			return NormalizeMediaID(v1.Filename)
		}
	}
	if v, ok := ExtractXMLAttr(clean, "aeskey"); ok {
		return NormalizeMediaID(v)
	}
	v, _ := ExtractXMLAttr(clean, "cdnthumburl")
	return NormalizeMediaID(v)
}

func topLevelImageAttachment(clean string, packed []byte) Attachment {
	id := topLevelMediaID(clean, packed)
	info := ParseImageInfo(clean)
	return Attachment{
		Kind:      AttachmentImage,
		ID:        id,
		FullMD5:   info.MD5,
		HDSize:    info.HDLength,
		DataSize:  info.Length,
		RawSize:   info.RawLength,
		ThumbSize: info.ThumbLength,
	}
}

func topLevelVideoAttachment(clean string, packed []byte) Attachment {
	id := topLevelMediaID(clean, packed)
	info := ParseVideoInfo(clean)
	size := info.Length
	if size == 0 {
		size = info.RawVideoLength
	}
	return Attachment{
		Kind:      AttachmentVideo,
		ID:        id,
		FullMD5:   info.MD5,
		RawMD5:    info.RawMD5,
		DataSize:  size,
		RawSize:   info.RawVideoLength,
		ThumbSize: info.ThumbLength,
		Duration:  info.PlayLength,
	}
}

func topLevelStickerAttachment(clean string) Attachment {
	info := ParseStickerInfo(clean)
	primaryMD5 := firstNonBlank(info.MD5, info.ExternMD5)
	return Attachment{
		Kind:     AttachmentSticker,
		ID:       info.Identifier(),
		FullMD5:  primaryMD5,
		RawMD5:   info.ExternMD5,
		DataSize: info.Len,
		Sticker:  info,
	}
}

func topLevelFileAttachment(localType int64, clean string, packed []byte) Attachment {
	att := extractFileAttachmentFields(clean, packed)
	return Attachment{
		Kind:       AttachmentFile,
		ID:         att.MD5,
		FullMD5:    att.MD5,
		Title:      att.Title,
		StoredName: att.StoredName,
		Ext:        att.Ext,
		DataSize:   att.TotalLen,
		DataType:   LocalTypeLow32(localType),
	}
}

func extractFileAttachmentFields(clean string, packed []byte) FileAttachment {
	var out FileAttachment
	if len(packed) > 0 {
		if v2, ok := ParsePackedV2(packed); ok && v2.File != nil {
			out.StoredName = v2.File.Identifier()
		}
	}
	if info, ok := ParseFileInfo(clean); ok {
		out.Title = trimSpace(StripCDATA(info.Title))
		out.Ext = strings.ToLower(strings.TrimLeft(trimSpace(StripCDATA(info.FileExt)), "."))
		out.TotalLen = info.TotalLen
		if md5Hex, ok := ExtractXMLTag(clean, "md5"); ok {
			out.MD5 = NormalizeMediaID(md5Hex)
		}
	} else {
		body := trimSpace(clean)
		if body != "" && !strings.HasPrefix(body, "<") {
			out.Title = trimSpace(body[strings.LastIndexByte(body, '/')+1:])
		}
	}
	return out
}

func extractAppOrForwardedAttachments(localType int64, clean string, packed []byte) []Attachment {
	trimmed := trimStart(stripDisplayPrefix(clean))
	if strings.HasPrefix(trimmed, "<?xml") {
		if start := strings.Index(trimmed, "<msg"); start >= 0 {
			trimmed = trimmed[start:]
		}
	}
	if strings.HasPrefix(trimmed, "<") && !IsPatAppMessage(trimmed) {
		switch sub := appMessageType(trimmed); sub {
		case 19:
			if record, _, _, ok := extractRecordItemXML(trimmed); ok {
				return extractAttachmentsFromRecordXML(record)
			}
			return nil
		case 6, 62:
			return []Attachment{topLevelFileAttachment(localType, trimmed, packed)}
		case 51:
			if info, ok := ParseShortVideoFeedInfo(trimmed); ok && info.IsVideo() {
				return []Attachment{{Kind: AttachmentRemoteVideo, Title: firstNonBlank(info.Title, info.Description, info.Nickname)}}
			}
			return nil
		default:
			if sub != 0 {
				return nil
			}
		}
	}
	if isFileAppMessage(localType, clean) {
		return []Attachment{topLevelFileAttachment(localType, clean, packed)}
	}
	if info, ok := ParseShortVideoFeedInfo(clean); ok && info.IsVideo() {
		return []Attachment{{Kind: AttachmentRemoteVideo, Title: firstNonBlank(info.Title, info.Description, info.Nickname)}}
	}
	return nil
}

func extractEmbeddedXMLAttachments(localType int64, clean string, packed []byte) []Attachment {
	inspect := func(fragment string) ([]Attachment, bool) {
		xml := trimStart(stripDisplayPrefix(fragment))
		if strings.HasPrefix(xml, "<?xml") {
			start := strings.Index(xml, "<msg")
			if start < 0 {
				return nil, false
			}
			xml = xml[start:]
		}
		if !strings.HasPrefix(xml, "<msg") {
			return nil, false
		}
		switch {
		case strings.Contains(xml, "<appmsg"):
			return extractAppOrForwardedAttachments(localType, xml, packed), true
		case strings.Contains(xml, "<img"):
			return []Attachment{topLevelImageAttachment(xml, packed)}, true
		case strings.Contains(xml, "<videomsg") || strings.Contains(xml, "<video"):
			return []Attachment{topLevelVideoAttachment(xml, packed)}, true
		case strings.Contains(xml, "<emoji"):
			return []Attachment{topLevelStickerAttachment(xml)}, true
		case strings.Contains(xml, "<voicemsg"):
			dur, _ := extractVoiceDurationSecs(xml)
			return []Attachment{{Kind: AttachmentVoice, Duration: uint32(max(dur, 0))}}, true
		}
		return nil, false
	}
	if out, ok := inspect(clean); ok {
		return out
	}
	if start := findInternalXMLStart(clean); start >= 0 {
		if out, ok := inspect(clean[start:]); ok {
			return out
		}
	}
	return nil
}

func extractAttachmentsFromRecordXML(record string) []Attachment {
	var out []Attachment
	walkForwardedItems(record, "", 0, func(slot, itemXML string, datatype int64) {
		switch datatype {
		case 2:
			img := parseForwardedImageItem(slot, itemXML)
			out = append(out, Attachment{
				Kind:         AttachmentImage,
				Forwarded:    true,
				Slot:         slot,
				DataType:     2,
				ID:           img.ID,
				FullMD5:      img.FullMD5,
				ThumbFullMD5: img.ThumbFullMD5,
				DataID:       img.DataID,
				DataSize:     img.DataSize,
				ThumbSize:    img.ThumbSize,
			})
		case 3:
			vc := parseForwardedVoiceItem(slot, itemXML)
			out = append(out, Attachment{
				Kind:      AttachmentVoice,
				Forwarded: true,
				Slot:      slot,
				DataType:  3,
				ID:        firstNonBlank(vc.FullMD5, vc.DataID),
				FullMD5:   vc.FullMD5,
				DataID:    vc.DataID,
				Title:     vc.Title,
				Ext:       vc.DataFmt,
				DataSize:  vc.DataSize,
				Duration:  vc.DurationSec,
			})
		case 4, 15:
			vid := parseForwardedVideoItem(slot, itemXML, datatype)
			out = append(out,
				Attachment{
					Kind:         AttachmentVideo,
					Forwarded:    true,
					Slot:         slot,
					DataType:     datatype,
					ID:           firstNonBlank(vid.FullMD5, vid.DataID),
					FullMD5:      vid.FullMD5,
					ThumbFullMD5: vid.ThumbFullMD5,
					DataID:       vid.DataID,
					Title:        vid.Title,
					Ext:          vid.DataFmt,
					DataSize:     vid.DataSize,
					ThumbSize:    vid.ThumbSize,
					Duration:     vid.Duration,
				},
				Attachment{
					Kind:         AttachmentVideoCover,
					Forwarded:    true,
					Slot:         slot,
					DataType:     datatype,
					ID:           vid.ThumbFullMD5,
					FullMD5:      vid.FullMD5,
					ThumbFullMD5: vid.ThumbFullMD5,
					DataID:       vid.DataID,
					Title:        vid.Title,
					DataSize:     vid.DataSize,
					ThumbSize:    vid.ThumbSize,
					Duration:     vid.Duration,
				},
			)
		case 8:
			ff := parseForwardedFileItem(slot, itemXML)
			out = append(out, Attachment{
				Kind:      AttachmentFile,
				Forwarded: true,
				Slot:      slot,
				DataType:  8,
				ID:        ff.MD5,
				FullMD5:   ff.MD5,
				DataID:    ff.DataID,
				Title:     ff.Title,
				Ext:       ff.Ext,
				DataSize:  ff.DataSize,
			})
		case 37:
			st := parseForwardedStickerItem(slot, itemXML)
			out = append(out, Attachment{
				Kind:         AttachmentSticker,
				Forwarded:    true,
				Slot:         slot,
				DataType:     37,
				ID:           st.ID,
				FullMD5:      st.MD5,
				ThumbFullMD5: st.ThumbFullMD5,
				DataID:       st.DataID,
				Title:        st.Title,
				Ext:          st.DataFmt,
				DataSize:     st.DataSize,
				ThumbSize:    st.ThumbSize,
				Sticker: StickerInfo{
					MD5:    st.MD5,
					AESKey: st.AESKey,
					Len:    st.DataSize,
				},
			})
		}
	})
	return out
}

func parseForwardedItemTitle(itemXML string) string {
	title, ok := ExtractXMLTag(itemXML, "datatitle")
	if !ok {
		title, ok = ExtractXMLTag(itemXML, "title")
	}
	if !ok {
		if desc, hasDesc := ExtractXMLTag(itemXML, "datadesc"); hasDesc && !strings.Contains(desc, "<recordinfo") {
			title = desc
		}
	}
	return trimSpace(StripCDATA(title))
}

func parseForwardedImageItem(slot, itemXML string) ForwardedImage {
	fullMD5, _ := ExtractXMLTag(itemXML, "fullmd5")
	if trimSpace(fullMD5) == "" {
		fullMD5, _ = ExtractXMLTag(itemXML, "md5")
	}
	thumbMD5, _ := ExtractXMLTag(itemXML, "thumbfullmd5")
	dataID, _ := ExtractXMLAttr(itemXML, "dataid")
	fullNorm := NormalizeMediaID(fullMD5)
	thumbNorm := NormalizeMediaID(thumbMD5)
	dataID = trimSpace(dataID)
	return ForwardedImage{
		ID:           firstNonBlank(fullNorm, thumbNorm, dataID),
		FullMD5:      fullNorm,
		ThumbFullMD5: thumbNorm,
		DataID:       dataID,
		Slot:         slot,
		DataSize:     tagUint64(itemXML, "datasize"),
		ThumbSize:    tagUint64(itemXML, "thumbsize"),
	}
}

func parseForwardedFileItem(slot, itemXML string) ForwardedFile {
	title, ok := ExtractXMLTag(itemXML, "datatitle")
	if !ok {
		title, _ = ExtractXMLTag(itemXML, "title")
	}
	title = trimSpace(StripCDATA(title))
	ext, _ := ExtractXMLTag(itemXML, "datafmt")
	ext = strings.ToLower(strings.TrimLeft(trimSpace(StripCDATA(ext)), "."))
	md5Hex, ok := ExtractXMLTag(itemXML, "fullmd5")
	if !ok {
		md5Hex, _ = ExtractXMLTag(itemXML, "md5")
	}
	dataID, _ := ExtractXMLAttr(itemXML, "dataid")
	return ForwardedFile{
		Title:    title,
		Ext:      ext,
		MD5:      NormalizeMediaID(md5Hex),
		DataID:   trimSpace(dataID),
		Slot:     slot,
		DataSize: tagUint64(itemXML, "datasize"),
	}
}

func parseForwardedStickerItem(slot, itemXML string) ForwardedSticker {
	emojiInfo := ParseStickerInfo(itemXML)
	fullMD5, ok := ExtractXMLTag(itemXML, "fullmd5")
	if !ok {
		fullMD5, _ = ExtractXMLTag(itemXML, "md5")
	}
	thumbMD5, _ := ExtractXMLTag(itemXML, "thumbfullmd5")
	dataID, _ := ExtractXMLAttr(itemXML, "dataid")
	dataFmt, _ := ExtractXMLTag(itemXML, "datafmt")
	aesKey := emojiInfo.AESKey
	if aesKey == "" {
		if k, ok := ExtractXMLTag(itemXML, "aeskey"); ok {
			aesKey = trimSpace(StripCDATA(k))
		}
	}
	md5Norm := NormalizeMediaID(firstNonBlank(fullMD5, emojiInfo.MD5, emojiInfo.ExternMD5, thumbMD5))
	thumbNorm := NormalizeMediaID(thumbMD5)
	dataSize := tagUint64(itemXML, "datasize")
	if dataSize == 0 {
		dataSize = emojiInfo.Len
	}
	id := firstNonBlank(md5Norm, emojiInfo.Identifier(), trimSpace(dataID))
	return ForwardedSticker{
		Slot:         slot,
		ID:           id,
		MD5:          md5Norm,
		ThumbFullMD5: thumbNorm,
		DataID:       trimSpace(dataID),
		AESKey:       aesKey,
		DataSize:     dataSize,
		ThumbSize:    tagUint64(itemXML, "thumbsize"),
		DataFmt:      strings.ToLower(strings.TrimLeft(trimSpace(StripCDATA(dataFmt)), ".")),
		Title:        parseForwardedItemTitle(itemXML),
	}
}

func parseForwardedVoiceItem(slot, itemXML string) ForwardedVoice {
	fullMD5, ok := ExtractXMLTag(itemXML, "fullmd5")
	if !ok {
		fullMD5, _ = ExtractXMLTag(itemXML, "md5")
	}
	dataID, _ := ExtractXMLAttr(itemXML, "dataid")
	dataFmt, _ := ExtractXMLTag(itemXML, "datafmt")
	var durSec uint32
	if secs, ok := extractVoiceDurationSecs(itemXML); ok && secs > 0 {
		durSec = uint32(secs)
	} else if rawDur := tagUint64(itemXML, "duration"); rawDur > 0 {
		// Voice messages in the client are 1..60 seconds; values > 60 are milliseconds.
		if rawDur > 60 {
			durSec = uint32(max((rawDur+500)/1000, 1))
		} else {
			durSec = uint32(rawDur)
		}
	}
	return ForwardedVoice{
		Slot:        slot,
		FullMD5:     NormalizeMediaID(fullMD5),
		DataID:      trimSpace(dataID),
		DataSize:    tagUint64(itemXML, "datasize"),
		DataFmt:     strings.ToLower(strings.TrimLeft(trimSpace(StripCDATA(dataFmt)), ".")),
		DurationSec: durSec,
		Title:       parseForwardedItemTitle(itemXML),
	}
}

// ExtractForwardedStickers returns every embedded sticker item (`datatype="37"`)
// in a forwarded chat-history message, in datalist order.
func ExtractForwardedStickers(localType int64, rawBody string) []ForwardedSticker {
	record, ok := forwardedRecordXML(localType, rawBody)
	if !ok {
		return nil
	}
	var out []ForwardedSticker
	walkForwardedItems(record, "", 0, func(slot, itemXML string, datatype int64) {
		if datatype != 37 {
			return
		}
		out = append(out, parseForwardedStickerItem(slot, itemXML))
	})
	return out
}

// ExtractForwardedVoices returns every embedded voice item (`datatype="3"`)
// in a forwarded chat-history message, in datalist order.
func ExtractForwardedVoices(localType int64, rawBody string) []ForwardedVoice {
	record, ok := forwardedRecordXML(localType, rawBody)
	if !ok {
		return nil
	}
	var out []ForwardedVoice
	walkForwardedItems(record, "", 0, func(slot, itemXML string, datatype int64) {
		if datatype != 3 {
			return
		}
		out = append(out, parseForwardedVoiceItem(slot, itemXML))
	})
	return out
}
