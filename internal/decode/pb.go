package decode

import (
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
)

// ImageMeta is packed metadata for image messages.
type ImageMeta struct {
	Width, Height int32
	Filename      string
}

func (m ImageMeta) Identifier() string { return NormalizeMediaID(m.Filename) }
func (m ImageMeta) Display() string    { return ImageTag(m.Identifier()) }

// VideoMeta is packed metadata for video messages.
type VideoMeta struct {
	Width, Height int32
	Filename      string
}

// Display renders `[video WxH name]`, omitting unknown parts.
func (m VideoMeta) Display() string {
	out := "[video"
	if m.Width > 0 && m.Height > 0 {
		out += " " + itoa(int64(m.Width)) + "x" + itoa(int64(m.Height))
	}
	if name := NormalizeMediaID(m.Filename); name != "" {
		out += " " + name
	}
	return out + "]"
}

// AudioMeta is packed metadata for voice messages.
type AudioMeta struct {
	AudioText string
}

// FileMeta is packed metadata for file messages.
type FileMeta struct {
	Filename string
}

func (m FileMeta) Identifier() string { return trimSpace(m.Filename) }

// RecordMeta is packed metadata for forwarded chat-history records (field 9),
// naming the `Rec/<Dir>` attachment subdirectory.
type RecordMeta struct {
	Dir string
}

// Identifier returns Dir when it is a safe single path segment, else "".
func (m RecordMeta) Identifier() string {
	d := trimSpace(m.Dir)
	if d == "" || d == "." || d == ".." {
		return ""
	}
	for i := 0; i < len(d); i++ {
		switch d[i] {
		case '/', '\\', ':', 0:
			return ""
		}
	}
	return d
}

// PackedV2 is the current packed media metadata message.
type PackedV2 struct {
	Field1, Field2 int32
	Image          *ImageMeta
	Video          *VideoMeta
	Audio          *AudioMeta
	File           *FileMeta
	Record         *RecordMeta
}

// ExtractRecordDir returns the forwarded-record attachment directory name from
// packed_info_data (field 9 -> field 1), or "" when absent or invalid.
func ExtractRecordDir(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	if v2, ok := ParsePackedV2(data); ok && v2.Record != nil {
		return v2.Record.Identifier()
	}
	return ""
}

// PackedV1 is the simpler packed metadata of early 4.0 clients.
type PackedV1 struct {
	Field1, Field2 int32
	Filename       string
}

func consumeUTF8(data []byte) (string, int, bool) {
	b, n := protowire.ConsumeBytes(data)
	if n < 0 || !utf8.Valid(b) {
		return "", 0, false
	}
	return string(b), n, true
}

// ParsePackedV2 decodes packed metadata; false when malformed or empty.
func ParsePackedV2(data []byte) (PackedV2, bool) {
	var r PackedV2
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return PackedV2{}, false
		}
		data = data[n:]
		switch {
		case num == 1 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return PackedV2{}, false
			}
			r.Field1, data = int32(v), data[m:]
		case num == 2 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return PackedV2{}, false
			}
			r.Field2, data = int32(v), data[m:]
		case num == 3 && typ == protowire.BytesType:
			r.Image = nil
			if sub, m := protowire.ConsumeBytes(data); m >= 0 {
				data = data[m:]
				if im, ok := parseImageMeta(sub); ok {
					r.Image = &im
				}
			} else {
				data = nil
			}
		case num == 4 && typ == protowire.BytesType:
			r.Video = nil
			if sub, m := protowire.ConsumeBytes(data); m >= 0 {
				data = data[m:]
				if vm, ok := parseVideoMeta(sub); ok {
					r.Video = &vm
				}
			} else {
				data = nil
			}
		case num == 5 && typ == protowire.BytesType:
			r.Audio = nil
			if sub, m := protowire.ConsumeBytes(data); m >= 0 {
				data = data[m:]
				if am, ok := parseAudioMeta(sub); ok {
					r.Audio = &am
				}
			} else {
				data = nil
			}
		case num == 7 && typ == protowire.BytesType:
			r.File = nil
			if sub, m := protowire.ConsumeBytes(data); m >= 0 {
				data = data[m:]
				if fm, ok := parseFileMeta(sub); ok {
					r.File = &fm
				}
			} else {
				data = nil
			}
		case num == 9 && typ == protowire.BytesType:
			r.Record = nil
			if sub, m := protowire.ConsumeBytes(data); m >= 0 {
				data = data[m:]
				if rm, ok := parseRecordMeta(sub); ok {
					r.Record = &rm
				}
			} else {
				if _, vm := protowire.ConsumeVarint(data); vm < 0 {
					return PackedV2{}, false
				}
				data = nil
			}
		default:
			m := protowire.ConsumeFieldValue(num, typ, data)
			if m < 0 {
				return PackedV2{}, false
			}
			data = data[m:]
		}
	}
	if r.Field1 == 0 && r.Field2 == 0 && r.Image == nil && r.Video == nil && r.Audio == nil && r.File == nil && r.Record == nil {
		return PackedV2{}, false
	}
	return r, true
}

// ParsePackedV1 decodes the older packed metadata; false when malformed or
// without a filename.
func ParsePackedV1(data []byte) (PackedV1, bool) {
	var r PackedV1
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return PackedV1{}, false
		}
		data = data[n:]
		switch {
		case num == 1 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return PackedV1{}, false
			}
			r.Field1, data = int32(v), data[m:]
		case num == 2 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return PackedV1{}, false
			}
			r.Field2, data = int32(v), data[m:]
		case num == 3 && typ == protowire.BytesType:
			s, m, ok := consumeUTF8(data)
			if !ok {
				return PackedV1{}, false
			}
			r.Filename, data = s, data[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, data)
			if m < 0 {
				return PackedV1{}, false
			}
			data = data[m:]
		}
	}
	return r, r.Filename != ""
}

func parseImageMeta(data []byte) (ImageMeta, bool) {
	var r ImageMeta
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return ImageMeta{}, false
		}
		data = data[n:]
		switch {
		case num == 1 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return ImageMeta{}, false
			}
			r.Height, data = int32(v), data[m:]
		case num == 2 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return ImageMeta{}, false
			}
			r.Width, data = int32(v), data[m:]
		case num == 4 && typ == protowire.BytesType:
			s, m, ok := consumeUTF8(data)
			if !ok {
				return ImageMeta{}, false
			}
			r.Filename, data = s, data[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, data)
			if m < 0 {
				return ImageMeta{}, false
			}
			data = data[m:]
		}
	}
	return r, true
}

func parseVideoMeta(data []byte) (VideoMeta, bool) {
	var r VideoMeta
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return VideoMeta{}, false
		}
		data = data[n:]
		switch {
		case num == 4 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return VideoMeta{}, false
			}
			r.Height, data = int32(v), data[m:]
		case num == 5 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(data)
			if m < 0 {
				return VideoMeta{}, false
			}
			r.Width, data = int32(v), data[m:]
		case num == 8 && typ == protowire.BytesType:
			s, m, ok := consumeUTF8(data)
			if !ok {
				return VideoMeta{}, false
			}
			r.Filename, data = s, data[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, data)
			if m < 0 {
				return VideoMeta{}, false
			}
			data = data[m:]
		}
	}
	return r, true
}

func parseAudioMeta(data []byte) (AudioMeta, bool) {
	var r AudioMeta
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return AudioMeta{}, false
		}
		data = data[n:]
		switch {
		case num == 2 && typ == protowire.BytesType:
			s, m, ok := consumeUTF8(data)
			if !ok {
				return AudioMeta{}, false
			}
			r.AudioText, data = s, data[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, data)
			if m < 0 {
				return AudioMeta{}, false
			}
			data = data[m:]
		}
	}
	return r, true
}

func parseFileMeta(data []byte) (FileMeta, bool) {
	var r FileMeta
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return FileMeta{}, false
		}
		data = data[n:]
		if num == 1 && typ == protowire.BytesType {
			sub, m := protowire.ConsumeBytes(data)
			if m < 0 {
				continue
			}
			data = data[m:]
			for len(sub) > 0 {
				fNum, fTyp, fn := protowire.ConsumeTag(sub)
				if fn < 0 {
					break
				}
				sub = sub[fn:]
				if fNum == 2 && fTyp == protowire.BytesType {
					if s, fm, ok := consumeUTF8(sub); ok {
						r.Filename, sub = s, sub[fm:]
					} else {
						break
					}
				} else if fm := protowire.ConsumeFieldValue(fNum, fTyp, sub); fm >= 0 {
					sub = sub[fm:]
				} else {
					break
				}
			}
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, data)
		if m < 0 {
			return FileMeta{}, false
		}
		data = data[m:]
	}
	return r, true
}

func parseRecordMeta(data []byte) (RecordMeta, bool) {
	var r RecordMeta
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return RecordMeta{}, false
		}
		data = data[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			s, m, ok := consumeUTF8(data)
			if !ok {
				return RecordMeta{}, false
			}
			r.Dir, data = s, data[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, data)
			if m < 0 {
				return RecordMeta{}, false
			}
			data = data[m:]
		}
	}
	return r, true
}
