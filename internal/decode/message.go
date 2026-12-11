// Package decode turns raw message rows into display text. It is pure: no
// files, clock, or globals beyond a shared zstd decoder. The XML and
// protobuf readers copy the Rust byte-scanning behaviour so output on
// malformed input matches.
package decode

import (
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/thezzisu/tg/v2/internal/paths"
	"github.com/thezzisu/tg/v2/internal/tgtime"
)

// Type is a message type: local_type truncated to 32 bits (sign-wrapped,
// as the Rust `as i32` cast did).
type Type int64

// Known message types.
const (
	TypeText         Type = 1
	TypeImage        Type = 3
	TypeVoice        Type = 34
	TypeMail         Type = 35
	TypeContactCard  Type = 42
	TypeVideo        Type = 43
	TypeSticker      Type = 47
	TypeLocation     Type = 48
	TypeLink         Type = 49 // links, files, mini programs, music
	TypeCall         Type = 50
	TypeFile         Type = 62
	TypeExternalCard Type = 66
	TypeSystem       Type = 10000
	TypeRevoke       Type = 10002
	TypeNotification Type = 11000
	TypeMusic        Type = 419430449
	TypeRedEnvelope  Type = 436207665
	TypeTransfer     Type = 536870918
)

// TypeOf is the message type of a full 64-bit local_type.
func TypeOf(localType int64) Type { return Type(int32(localType)) }

var typeLabels = map[Type]string{
	TypeText:         "Text",
	TypeImage:        "Image",
	TypeVoice:        "Voice",
	TypeMail:         "Mail",
	TypeSticker:      "Sticker",
	TypeVideo:        "Video",
	TypeLink:         "Link/File/App",
	TypeSystem:       "System",
	TypeNotification: "Notification",
	TypeRedEnvelope:  "Red Packet",
	TypeTransfer:     "Transfer",
	TypeLocation:     "Location",
	TypeContactCard:  "Contact Card",
	TypeFile:         "File",
	TypeCall:         "Call",
	TypeExternalCard: "External Contact",
	TypeMusic:        "Music",
	TypeRevoke:       "Recalled",
}

// Label is the human-readable type name, `Unknown(<n>)` for unknown types.
func (t Type) Label() string {
	if l, ok := typeLabels[t]; ok {
		return l
	}
	return "Unknown(" + itoa(int64(t)) + ")"
}

func (t Type) bracketTag() string {
	return "[" + strings.ToLower(t.Label()) + "]"
}

// IsSystem reports system notices and recalls, which no account sent.
func (t Type) IsSystem() bool { return t == TypeSystem || t == TypeRevoke }

func (t Type) isMedia() bool {
	return t == TypeImage || t == TypeVoice || t == TypeVideo || t == TypeSticker
}

// Raw is one message row's undecoded fields.
type Raw struct {
	LocalType int64  // full 64-bit local_type (subtype in high 32 bits)
	Body      string // already decompressed message body
	Packed    []byte // packed_info_data
	VoiceID   int64  // > 0 when known (enables [voice:id:Ns] tags)
}

// Ctx is what decoding needs from the caller. Decode panics when Bucket is
// unset, or when Loc is nil while Bucket groups by minute, hour, day, month
// or year (tgtime.Minutes(1) matches the Rust default).
type Ctx struct {
	SessionName string         // fallback display name
	Bucket      tgtime.Bucket  // time grouping inside forwarded chat records
	Loc         *time.Location // time zone of forwarded chat record times
	// ResolveName maps a sender account id to a display name; nil leaves
	// ids unchanged.
	ResolveName func(senderID string) string
}

func (c Ctx) resolve(id string) string {
	if c.ResolveName == nil {
		return id
	}
	return c.ResolveName(id)
}

// Message is a decoded message.
type Message struct {
	Type        Type
	Content     string // human-readable text
	DisplayName string // sender display name; `System` for system messages
}

// Decode renders a raw message.
func Decode(r Raw, ctx Ctx) Message {
	if ctx.Bucket.Kind == 0 {
		panic("decode: Ctx.Bucket is unset")
	}
	if needsTimestamp(ctx.Bucket) && ctx.Loc == nil {
		panic("decode: Ctx.Loc is required for time buckets")
	}
	t := TypeOf(r.LocalType)

	if t == TypeSystem || t == TypeRevoke {
		_, clean := ParseSenderPrefix(r.Body)
		return Message{Type: t, Content: sanitizeDecoded(decodeSystemContent(clean, t)), DisplayName: "System"}
	}

	if t.isMedia() {
		sender, clean := ParseSenderPrefix(r.Body)
		return Message{
			Type:        t,
			Content:     sanitizeDecoded(decodeMediaContent(t, clean, r.Packed, r.VoiceID)),
			DisplayName: displayName(sender, ctx),
		}
	}

	if r.Body == "" && t != TypeText {
		return Message{Type: t, Content: sanitizeDecoded(t.bracketTag()), DisplayName: ctx.SessionName}
	}

	sender, clean := ParseSenderPrefix(r.Body)
	return Message{
		Type:        t,
		Content:     sanitizeDecoded(decodeContentByType(t, clean, r.Packed, ctx)),
		DisplayName: displayName(sender, ctx),
	}
}

func displayName(sender string, ctx Ctx) string {
	if sender == "" {
		return ctx.SessionName
	}
	return ctx.resolve(sender)
}

// ParseSenderPrefix splits a group message's `<sender id>:` prefix from its
// body. Only the first `:` counts, and the prefix must be at least 3 bytes
// and look like an account id. senderID is "" when there is no prefix.
func ParseSenderPrefix(body string) (senderID, rest string) {
	i := strings.IndexByte(body, ':')
	if i <= 0 {
		return "", body
	}
	// The client writes group senders as "<id>:\n<content>". Requiring the
	// newline keeps text such as "https://..." or "note:..." intact; measured
	// on real stores, every genuine prefix has it and equals the row sender.
	if i+1 >= len(body) || body[i+1] != '\n' {
		return "", body
	}
	prefix := body[:i]
	isID := strings.HasPrefix(prefix, paths.AccountIDPrefix) || strings.HasPrefix(prefix, "gh_") || isPlainID(prefix)
	if isID && len(prefix) >= 3 {
		return prefix, strings.TrimLeft(body[i+1:], " \n")
	}
	return "", body
}

func isPlainID(s string) bool {
	for _, c := range []byte(s) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '@') {
			return false
		}
	}
	return true
}

// decodeMediaContent prefers packed metadata, then the XML body.
func decodeMediaContent(t Type, raw string, packed []byte, voiceID int64) string {
	switch t {
	case TypeVoice:
		return decodeVoiceContent(raw, packed, voiceID)
	case TypeSticker:
		return ParseStickerInfo(raw).Display()
	case TypeVideo:
		if v, ok := extractVideoDisplay(packed); ok {
			return v
		}
		return ParseVideoInfo(raw).Display()
	case TypeImage:
		if img, ok := extractImageDisplay(packed); ok {
			return img
		}
		return ParseImageInfo(raw).Display()
	}
	return t.bracketTag()
}

func decodeVoiceContent(raw string, packed []byte, voiceID int64) string {
	duration, hasDuration := extractVoiceDurationSecs(raw)
	text, hasText := extractAudioText(packed)

	if voiceID > 0 {
		tag := "[voice:" + itoa(voiceID) + "]"
		if hasDuration {
			tag = "[voice:" + itoa(voiceID) + ":" + itoa(duration) + "s]"
		}
		if hasText {
			return tag + " " + text
		}
		return tag
	}
	if hasText {
		return "[voice] " + text
	}
	if hasDuration {
		return "[voice " + itoa(duration) + "s]"
	}
	return "[voice]"
}

func extractImageDisplay(data []byte) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	if v2, ok := ParsePackedV2(data); ok && v2.Image != nil && v2.Image.Identifier() != "" {
		return v2.Image.Display(), true
	}
	if v1, ok := ParsePackedV1(data); ok {
		return ImageTag(v1.Filename), true
	}
	return "", false
}

func extractVideoDisplay(data []byte) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	if v2, ok := ParsePackedV2(data); ok && v2.Video != nil {
		return v2.Video.Display(), true
	}
	return "", false
}

func extractAudioText(data []byte) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	if v2, ok := ParsePackedV2(data); ok && v2.Audio != nil && v2.Audio.AudioText != "" {
		return v2.Audio.AudioText, true
	}
	return "", false
}

func decodeContentByType(t Type, content string, packed []byte, ctx Ctx) string {
	switch t {
	case TypeLink:
		return decodeLinkContent(content, packed, ctx)
	case TypeMail:
		return decodeMailContent(content)
	case TypeContactCard:
		return decodeContactCardContent(content, "contact card")
	case TypeLocation:
		return decodeLocationContent(content)
	case TypeCall:
		return decodeCallContent(content)
	case TypeFile:
		return decodeFileContent(content, packed)
	case TypeExternalCard:
		return decodeContactCardContent(content, "external contact")
	case TypeMusic:
		return decodeMusicContent(content)
	case TypeRedEnvelope, TypeTransfer:
		return t.bracketTag()
	}
	return decodeTextContent(content, ctx)
}

func decodeTextContent(content string, ctx Ctx) string {
	if decoded, ok := decodeTextWithInternalXML(content, ctx); ok {
		return decoded
	}
	return content
}

func decodeTextWithInternalXML(content string, ctx Ctx) (string, bool) {
	if decoded, ok := decodeInternalXMLFragment(stripDisplayPrefix(content), ctx); ok {
		return decoded, true
	}
	start := findInternalXMLStart(content)
	if start < 0 {
		return "", false
	}
	prefix := trimEnd(content[:start])
	decoded, ok := decodeInternalXMLFragment(content[start:], ctx)
	if !ok {
		return "", false
	}
	if prefix == "" {
		return decoded, true
	}
	return prefix + "\n" + decoded, true
}

func decodeInternalXMLFragment(fragment string, ctx Ctx) (string, bool) {
	fragment = trimStart(stripDisplayPrefix(fragment))
	xml := fragment
	if strings.HasPrefix(fragment, "<?xml") {
		start := strings.Index(fragment, "<msg")
		if start < 0 {
			start = strings.Index(fragment, "<sysmsg")
		}
		if start < 0 {
			return "", false
		}
		xml = fragment[start:]
	}

	if strings.HasPrefix(xml, "&lt;") {
		return "[message]", true
	}
	if !strings.HasPrefix(xml, "<msg") && !strings.HasPrefix(xml, "<sysmsg") {
		return "", false
	}
	switch {
	case strings.Contains(xml, "<appmsg"):
		return decodeLinkContent(xml, nil, ctx), true
	case strings.Contains(xml, "<img"):
		return ParseImageInfo(xml).Display(), true
	case strings.Contains(xml, "<videomsg") || strings.Contains(xml, "<video"):
		return ParseVideoInfo(xml).Display(), true
	case strings.Contains(xml, "<emoji"):
		return ParseStickerInfo(xml).Display(), true
	case strings.HasPrefix(xml, "<sysmsg"):
		return decodeSystemContent(xml, TypeSystem), true
	}
	return decodeGenericXMLFragment(xml), true
}

func trimStart(s string) string { return strings.TrimLeftFunc(s, unicode.IsSpace) }
func trimEnd(s string) string   { return strings.TrimRightFunc(s, unicode.IsSpace) }

func stripDisplayPrefix(content string) string {
	trimmed := trimStart(content)
	for _, prefix := range []string{"[link]", "[card]", "[mini program]", "[file]", "[video]"} {
		if rest, ok := strings.CutPrefix(trimmed, prefix); ok {
			return trimStart(rest)
		}
	}
	return trimmed
}

// Markers that open an embedded XML fragment.
var xmlStartMarkers = []string{"<?xml", "<msg", "<sysmsg", "&lt;?xml", "&lt;msg", "&lt;sysmsg"}

// Markers that show content still carries raw XML.
var xmlContentMarkers = []string{
	"<?xml", "<msg", "<appmsg", "<sysmsg", "<recordinfo", "<datalist", "<dataitem",
	"<img", "<videomsg", "<voicemsg", "<emoji", "<location", "<pushmail",
	"&lt;?xml", "&lt;msg", "&lt;appmsg", "&lt;sysmsg", "&lt;recordinfo", "&lt;dataitem",
}

// firstMarkerAt is the first offset where any needle matches, or -1. Every
// needle starts with `<` or `&`, so only those bytes are candidates.
func firstMarkerAt(content string, needles []string) int {
	for i := 0; i < len(content); i++ {
		if c := content[i]; c != '<' && c != '&' {
			continue
		}
		for _, n := range needles {
			if strings.HasPrefix(content[i:], n) {
				return i
			}
		}
	}
	return -1
}

func findInternalXMLStart(content string) int { return firstMarkerAt(content, xmlStartMarkers) }

func containsInternalXMLMarker(content string) bool {
	return firstMarkerAt(content, xmlContentMarkers) >= 0
}

// sanitizeDecoded replaces any raw XML left in decoded text with a tag.
func sanitizeDecoded(content string) string {
	if !containsInternalXMLMarker(content) {
		return content
	}
	start := findInternalXMLStart(content)
	for _, needle := range []string{"<img", "<emoji", "<appmsg", "<"} {
		if start >= 0 {
			break
		}
		start = strings.Index(content, needle)
	}
	if start < 0 {
		start = len(content)
	}
	prefix := trimEnd(content[:start])
	marker := content[start:]
	var replacement string
	switch {
	case strings.Contains(marker, "<emoji"):
		replacement = ParseStickerInfo(marker).Display()
	case strings.Contains(marker, "<img") || strings.Contains(marker, "&lt;img"):
		replacement = "[img]"
	case strings.Contains(marker, "<videomsg") || strings.Contains(marker, "<video"):
		replacement = "[video]"
	default:
		replacement = "[message]"
	}
	switch prefix {
	case "":
		return replacement
	case ">":
		return "> " + replacement
	}
	return prefix + "\n" + replacement
}

// safeXMLTag is a tag's text unless it is blank or still holds XML,
// truncated to 200 characters.
func safeXMLTag(xml, tag string) (string, bool) {
	v, ok := ExtractXMLTag(xml, tag)
	if !ok {
		return "", false
	}
	return cleanSummaryField(v)
}

func cleanSummaryField(v string) (string, bool) {
	v = trimSpace(v)
	if v == "" || containsInternalXMLMarker(v) {
		return "", false
	}
	return truncateDisplay(v, 200), true
}

func firstSafeTag(xml string, tags ...string) (string, bool) {
	for _, tag := range tags {
		if v, ok := safeXMLTag(xml, tag); ok {
			return v, true
		}
	}
	return "", false
}

func decodeGenericXMLFragment(xml string) string {
	title, hasTitle := safeXMLTag(xml, "title")
	desc, hasDesc := firstSafeTag(xml, "des", "desc", "content")
	switch {
	case hasTitle && hasDesc:
		return "[message] " + title + " - " + desc
	case hasTitle:
		return "[message] " + title
	case hasDesc:
		return "[message] " + desc
	}
	return "[message]"
}

func decodeSystemContent(content string, t Type) string {
	trimmed := trimSpace(content)
	if trimmed == "" {
		return t.bracketTag()
	}

	sysmsgType, _ := ExtractXMLAttr(trimmed, "type")
	if sysmsgType == "revokemsg" || t == TypeRevoke {
		if revoked, ok := ExtractXMLTag(trimmed, "content"); ok {
			return "[recalled] " + revoked
		}
		return "[recalled]"
	}

	if strings.HasPrefix(trimmed, "<") {
		if text, ok := safeXMLTag(trimmed, "content"); ok {
			return text
		}
		if generic := decodeGenericXMLFragment(trimmed); generic != "[message]" {
			return generic
		}
		return t.bracketTag()
	}
	return content
}

func decodeLinkContent(content string, packed []byte, ctx Ctx) string {
	if !strings.HasPrefix(trimStart(content), "<") {
		if len(content) > 200 {
			return "[link] " + truncateDisplay(content, 200)
		}
		return "[link] " + content
	}

	if IsPatAppMessage(content) {
		return decodePatContent(content)
	}

	subType := appMessageType(content)
	switch subType {
	case 5:
		if push, ok := decodeOfficialPush(content); ok {
			return push
		}
		if info, ok := ParseLinkInfo(content); ok {
			return displayLinkInfo(info)
		}
		return "[link]"
	case 33:
		if info, ok := ParseMiniProgramInfo(content); ok {
			return info.Display()
		}
		return "[mini program]"
	case 36:
		if info, ok := ParseMiniProgramInfo(content); ok {
			return info.Display()
		}
		return decodeAppCardFallback(subType, "mini program", content)
	case 4:
		return decodeAppCardFallback(subType, "video", content)
	case 3:
		title, ok := ExtractXMLTag(content, "title")
		if !ok {
			title = "unknown track"
		}
		return "[music] " + title
	case 6, 62:
		return decodeFileContent(content, packed)
	case 19:
		return decodeChatHistoryContent(content, ctx)
	case 57:
		return decodeQuoteContent(content, ctx)
	case 87:
		if notice, ok := decodeGroupNoticeContent(content); ok {
			return notice
		}
		return decodeAppCardFallback(subType, "card", content)
	case 2000:
		if transfer, ok := decodeTransfer(content); ok {
			return transfer
		}
		return decodeAppCardFallback(subType, "transfer", content)
	case 2001:
		if packet, ok := decodeRedPacket(content); ok {
			return packet
		}
		return decodeAppCardFallback(subType, "red packet", content)
	case 51:
		return decodeShortVideoOrLegacyReference(content)
	}
	return decodeAppCardFallback(subType, "card", content)
}

// appMessageType is the first `<type>` as a number, 0 when absent. Some
// clients wrap it in CDATA, as they do every other appmsg field.
func appMessageType(content string) int64 {
	v, ok := ExtractXMLTag(content, "type")
	if !ok {
		return 0
	}
	n, err := strconv.ParseInt(StripCDATA(v), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

func decodePatContent(content string) string {
	if title, ok := firstSafeTag(content, "title", "template"); ok && title != "" {
		return "[pat] " + title
	}
	return "[pat]"
}

func decodeGroupNoticeContent(content string) (string, bool) {
	a, ok := ExtractXMLTag(content, "textannouncement")
	if !ok {
		return "", false
	}
	a = trimSpace(StripCDATA(a))
	if a == "" {
		return "", false
	}
	return "[group notice] " + a, true
}

func displayLinkInfo(info LinkInfo) string {
	display := info.Display()
	url, ok := cleanURLField(info.URL)
	if !ok || strings.Contains(display, url) {
		return display
	}
	return display + "\n  " + url
}

func decodeShortVideoOrLegacyReference(content string) string {
	if info, ok := ParseShortVideoFeedInfo(content); ok {
		return displayShortVideoFeedInfo(info)
	}
	title, ok := ExtractXMLTag(content, "title")
	if !ok {
		title = "Chat History"
	}
	return "[quote: " + title + "]"
}

func displayShortVideoFeedInfo(info ShortVideoFeedInfo) string {
	label := "channel"
	if info.IsVideo() {
		label = "video"
	}
	title := truncateDisplay(trimSpace(info.Title), 200)
	desc := truncateDisplay(trimSpace(info.Description), 200)
	nickname := trimSpace(info.Nickname)

	var summary string
	switch {
	case title != "" && desc != "" && title != desc:
		summary = title + " - " + desc
	case title != "":
		summary = title
	case desc != "":
		summary = desc
	case nickname != "":
		summary = "@" + nickname
	default:
		summary = "channel post"
	}
	if nickname != "" && !strings.Contains(summary, nickname) {
		summary += " - @" + nickname
	}
	return "[" + label + "] " + summary
}

func decodeAppCardFallback(subType int64, label, content string) string {
	title, _ := safeXMLTag(content, "title")
	desc, _ := safeXMLTag(content, "des")
	if label == "card" && subType > 0 {
		label = label + ":" + itoa(subType)
	}
	if title == "" {
		if strings.HasPrefix(label, "card:") {
			title = "unknown card"
		} else {
			title = "unknown " + label
		}
	}
	display := "[" + label + "] " + title
	if desc != "" {
		display += " - " + desc
	}
	if url, ok := safeURLTag(content); ok {
		display += "\n  " + url
	}
	return display
}

func safeURLTag(xml string) (string, bool) {
	url, ok := ExtractXMLTag(xml, "url")
	if !ok {
		return "", false
	}
	return cleanURLField(url)
}

func cleanURLField(v string) (string, bool) {
	v = trimSpace(v)
	if v == "" || strings.ContainsAny(v, "<>") || containsInternalXMLMarker(v) {
		return "", false
	}
	return v, true
}

// optString is an optional string, compared by value.
type optString struct {
	s  string
	ok bool
}

type chatHistoryItem struct {
	sourceName      string
	sourceTime      optString
	sourceTimestamp int64
	hasTimestamp    bool
	body            string
}

// maxChatHistoryDepth is the deepest forwarded record expanded inside
// another; deeper ones render as a `[record]` tag. Each level is a strictly
// smaller slice, so recursion always ends; the bound only keeps hostile
// input from exhausting the stack.
const maxChatHistoryDepth = 32

func decodeChatHistoryContent(content string, ctx Ctx) string {
	title, ok := ExtractXMLTag(content, "title")
	if !ok {
		title = "Chat History"
	}
	var items []chatHistoryItem
	if record, ok := ExtractXMLElement(content, "recorditem"); ok {
		items = parseChatHistoryItems(StripCDATA(record), ctx, 0)
	}
	return renderChatHistory(title, items, func() (string, bool) { return ExtractXMLTag(content, "des") }, ctx)
}

// ownTag reads a tag from around a nested element, so the nested element's
// fields cannot shadow the outer ones.
func ownTag(head, tail, tag string) (string, bool) {
	if v, ok := ExtractXMLTag(head, tag); ok {
		return v, true
	}
	return ExtractXMLTag(tail, tag)
}

// decodeNestedChatHistory expands a `<recordinfo>` nested in a forwarded
// item. Its title and summary sit outside `<datalist>`.
func decodeNestedChatHistory(record string, ctx Ctx, depth int) string {
	head, tail := record, ""
	if list, ok := FindXMLElement(record, "datalist"); ok {
		head, tail = record[:list.Start], record[list.End:]
	}
	title, ok := ownTag(head, tail, "title")
	if !ok {
		title = "Chat History"
	}
	items := parseChatHistoryItems(record, ctx, depth)
	return renderChatHistory(title, items, func() (string, bool) { return ownTag(head, tail, "desc") }, ctx)
}

func renderChatHistory(title string, items []chatHistoryItem, summary func() (string, bool), ctx Ctx) string {
	if len(items) == 0 {
		if desc, ok := summary(); ok {
			return "[chat history] " + title + " - " + desc
		}
		return "[chat history] " + title
	}
	var out strings.Builder
	out.WriteString("[chat history] " + title + " (" + strconv.Itoa(len(items)) + " items)")
	renderChatHistoryItems(&out, items, ctx)
	return out.String()
}

// parseChatHistoryItems returns the items of the record's top-level
// `<datalist>`; items of nested records stay inside their parent item.
// Records without a `<datalist>` are scanned whole.
func parseChatHistoryItems(record string, ctx Ctx, depth int) []chatHistoryItem {
	rest := record
	if list, ok := FindXMLElement(record, "datalist"); ok {
		rest = list.Body(record)
	}
	var items []chatHistoryItem
	for {
		e, ok := FindXMLElement(rest, "dataitem")
		if !ok {
			return items
		}
		if item, ok := parseChatHistoryItem(rest[e.Start:e.End], ctx, depth); ok {
			items = append(items, item)
		}
		rest = rest[e.End:]
	}
}

func parseChatHistoryItem(itemXML string, ctx Ctx, depth int) (chatHistoryItem, bool) {
	// A forwarded record nested in this item carries its own senders, times
	// and titles; read this item's fields from around it.
	nested, hasNested := FindXMLElement(itemXML, "recordxml")
	if !hasNested {
		nested, hasNested = FindXMLElement(itemXML, "recorditem")
	}
	head, tail := itemXML, ""
	if hasNested {
		head, tail = itemXML[:nested.Start], itemXML[nested.End:]
	}

	var item chatHistoryItem
	if name, ok := ownTag(head, tail, "sourcename"); ok {
		item.sourceName = name
	} else if name, ok := ownTag(head, tail, "sourcedisplayname"); ok {
		item.sourceName = name
	} else {
		item.sourceName = "Unknown"
	}
	item.sourceTime.s, item.sourceTime.ok = ownTag(head, tail, "sourcetime")
	if item.sourceTime.ok && needsTimestamp(ctx.Bucket) {
		item.sourceTimestamp, item.hasTimestamp = tgtime.ParseLocalMinutes(item.sourceTime.s, ctx.Loc)
	}

	switch {
	case hasNested && depth < maxChatHistoryDepth:
		record := StripCDATA(nested.Body(itemXML))
		item.body = decodeNestedChatHistory(record, ctx, depth+1)
	case hasNested:
		title, ok := ownTag(head, tail, "datatitle")
		if !ok {
			title, _ = ownTag(head, tail, "title")
		}
		item.body = fallbackTagWithTitle("record", title)
	default:
		var datatype int64
		hasDatatype := false
		if s, ok := ExtractXMLAttr(itemXML, "datatype"); ok {
			if n, err := strconv.ParseInt(s, 10, 64); err == nil {
				datatype, hasDatatype = n, true
			}
		}
		item.body = decodeChatHistoryItemBody(itemXML, datatype, hasDatatype, ctx, depth)
	}
	if item.body == "" {
		return chatHistoryItem{}, false
	}
	return item, true
}

// needsTimestamp reports whether chat record times are rebucketed, the
// only case that reads them as instants.
func needsTimestamp(b tgtime.Bucket) bool {
	return b.Kind != tgtime.BucketPerMessage && b.Kind != tgtime.BucketNone
}

func decodeChatHistoryItemBody(itemXML string, datatype int64, hasDatatype bool, ctx Ctx, depth int) string {
	if desc, ok := ExtractXMLTag(itemXML, "datadesc"); ok {
		if !hasDatatype || (datatype != 4 && datatype != 15) || strings.Contains(desc, "<recordinfo") {
			return decodeEmbeddedHistoryText(desc, ctx, depth)
		}
	}
	title, ok := ExtractXMLTag(itemXML, "datatitle")
	if !ok {
		title, _ = ExtractXMLTag(itemXML, "title")
	}

	if hasDatatype {
		switch datatype {
		case 2:
			return chatHistoryImageTag(itemXML)
		case 3:
			return fallbackTagWithTitle("voice", title)
		case 4, 15:
			return parseForwardedVideoItem("", itemXML, datatype).Display()
		case 5:
			return fallbackTagWithTitle("link", title)
		case 6:
			return fallbackTagWithTitle("location", title)
		case 8:
			return fallbackTagWithTitle("file", title)
		}
	}
	switch {
	case title != "":
		return decodeEmbeddedHistoryText(title, ctx, depth)
	case hasDatatype:
		return "[record:" + itoa(datatype) + "]"
	}
	return "[record]"
}

func decodeEmbeddedHistoryText(value string, ctx Ctx, depth int) string {
	// Some items carry a nested record as entity-escaped text.
	if depth < maxChatHistoryDepth && strings.Contains(value, "<recordinfo") {
		return decodeNestedChatHistory(value, ctx, depth+1)
	}
	if !containsInternalXMLMarker(value) {
		return value
	}
	plain := Ctx{SessionName: ctx.SessionName, Bucket: tgtime.Minutes(1), Loc: ctx.Loc}
	if decoded, ok := decodeTextWithInternalXML(value, plain); ok {
		return decoded
	}
	return "[message]"
}

func chatHistoryImageTag(itemXML string) string {
	return ImageTag(chatHistoryImageID(itemXML))
}

func chatHistoryImageID(itemXML string) string {
	if id, ok := ExtractXMLTag(itemXML, "fullmd5"); ok {
		if id = trimSpace(StripCDATA(id)); id != "" {
			return id
		}
	}
	if id, ok := ExtractXMLTag(itemXML, "thumbfullmd5"); ok {
		if id = trimSpace(StripCDATA(id)); id != "" {
			return id
		}
	}
	if id, ok := ExtractXMLAttr(itemXML, "dataid"); ok {
		return trimSpace(id)
	}
	return ""
}

// ForwardedImage is an image item embedded in a forwarded chat-history record
// (`appmsg` type 19), paired with its positional slot under `Rec/<dir>/Img/`.
type ForwardedImage struct {
	ID        string
	Slot      string
	DataSize  uint64
	ThumbSize uint64
}

// ForwardedFile is a file item (`datatype="8"`) embedded in a forwarded
// chat-history record (`appmsg` type 19), paired with its positional slot
// under `Rec/<dir>/F/<Slot>/`.
type ForwardedFile struct {
	Title    string
	Ext      string
	MD5      string
	Slot     string
	DataSize uint64
}

// ForwardedVideo is a video item (`datatype="4"` or `datatype="15"`) embedded
// in a forwarded chat-history record (`appmsg` type 19), paired with its
// positional slot under `Rec/<dir>/V/<Slot>.mp4` and `Rec/<dir>/Img/<Slot>_t`.
type ForwardedVideo struct {
	DataType     int64
	Slot         string
	FullMD5      string
	ThumbFullMD5 string
	DataID       string
	DataSize     uint64
	ThumbSize    uint64
	DataFmt      string
	Duration     uint32
	Title        string
}

// Identifier returns the primary video id rendered in `[video ... <id>]`.
func (v ForwardedVideo) Identifier() string {
	return firstNonBlank(v.FullMD5, v.ThumbFullMD5, v.DataID)
}

// Display renders `[video MmSSs <fullmd5> cover:<thumbfullmd5>]` (plus optional
// title), omitting absent fields and falling back to `[video]` / `[video] <title>`
// when no structured video fields are present.
func (v ForwardedVideo) Display() string {
	if v.FullMD5 == "" && v.ThumbFullMD5 == "" && v.Duration == 0 && (v.Title != "" || v.DataID == "") {
		return fallbackTagWithTitle("video", v.Title)
	}
	out := "[video"
	if v.Duration > 0 {
		mins := strconv.FormatUint(uint64(v.Duration/60), 10)
		secs := strconv.FormatUint(uint64(v.Duration%60), 10)
		if len(secs) == 1 {
			secs = "0" + secs
		}
		out += " " + mins + "m" + secs + "s"
	}
	switch {
	case v.FullMD5 != "":
		out += " " + v.FullMD5
		if v.ThumbFullMD5 != "" && v.ThumbFullMD5 != v.FullMD5 {
			out += " cover:" + v.ThumbFullMD5
		}
	case v.ThumbFullMD5 != "":
		out += " cover:" + v.ThumbFullMD5
	case v.DataID != "":
		out += " " + v.DataID
	}
	out += "]"
	if v.Title != "" {
		out += " " + v.Title
	}
	return out
}

func parseForwardedVideoItem(slot, itemXML string, datatype int64) ForwardedVideo {
	title, ok := ExtractXMLTag(itemXML, "datatitle")
	if !ok {
		title, ok = ExtractXMLTag(itemXML, "title")
	}
	if !ok {
		if desc, hasDesc := ExtractXMLTag(itemXML, "datadesc"); hasDesc && !strings.Contains(desc, "<recordinfo") {
			title = desc
		}
	}
	fullMD5, ok := ExtractXMLTag(itemXML, "fullmd5")
	if !ok {
		fullMD5, _ = ExtractXMLTag(itemXML, "md5")
	}
	thumbMD5, _ := ExtractXMLTag(itemXML, "thumbfullmd5")
	dataID, _ := ExtractXMLAttr(itemXML, "dataid")
	dataFmt, _ := ExtractXMLTag(itemXML, "datafmt")
	return ForwardedVideo{
		DataType:     datatype,
		Slot:         slot,
		FullMD5:      strings.ToLower(trimSpace(StripCDATA(fullMD5))),
		ThumbFullMD5: strings.ToLower(trimSpace(StripCDATA(thumbMD5))),
		DataID:       trimSpace(dataID),
		DataSize:     tagUint64(itemXML, "datasize"),
		ThumbSize:    tagUint64(itemXML, "thumbsize"),
		DataFmt:      strings.ToLower(strings.TrimLeft(trimSpace(StripCDATA(dataFmt)), ".")),
		Duration:     uint32(tagUint64(itemXML, "duration")),
		Title:        trimSpace(StripCDATA(title)),
	}
}

// ExtractForwardedVideos returns every embedded video item (`datatype` 4 or 15)
// in a forwarded chat-history message, in datalist order, with its zero-based
// slot path.
func ExtractForwardedVideos(localType int64, rawBody string) []ForwardedVideo {
	record, ok := forwardedRecordXML(localType, rawBody)
	if !ok {
		return nil
	}
	var out []ForwardedVideo
	walkForwardedItems(record, "", 0, func(slot, itemXML string, datatype int64) {
		if datatype != 4 && datatype != 15 {
			return
		}
		out = append(out, parseForwardedVideoItem(slot, itemXML, datatype))
	})
	return out
}

// ExtractForwardedImages returns every embedded image item in a forwarded
// chat-history message, in datalist order, with its zero-based slot path
// ("0", "2", "1_0" for nested records, and so on).
func ExtractForwardedImages(localType int64, rawBody string) []ForwardedImage {
	record, ok := forwardedRecordXML(localType, rawBody)
	if !ok {
		return nil
	}
	var out []ForwardedImage
	walkForwardedItems(record, "", 0, func(slot, itemXML string, datatype int64) {
		if datatype != 2 {
			return
		}
		id := chatHistoryImageID(itemXML)
		if id == "" {
			return
		}
		out = append(out, ForwardedImage{
			ID:        id,
			Slot:      slot,
			DataSize:  tagUint64(itemXML, "datasize"),
			ThumbSize: tagUint64(itemXML, "thumbsize"),
		})
	})
	return out
}

// ExtractForwardedFiles returns every embedded file attachment (`datatype="8"`)
// in a forwarded chat-history message, in datalist order, with its zero-based
// slot path.
func ExtractForwardedFiles(localType int64, rawBody string) []ForwardedFile {
	record, ok := forwardedRecordXML(localType, rawBody)
	if !ok {
		return nil
	}
	var out []ForwardedFile
	walkForwardedItems(record, "", 0, func(slot, itemXML string, datatype int64) {
		if datatype != 8 {
			return
		}
		title, ok := ExtractXMLTag(itemXML, "datatitle")
		if !ok {
			title, _ = ExtractXMLTag(itemXML, "title")
		}
		title = trimSpace(StripCDATA(title))
		ext, _ := ExtractXMLTag(itemXML, "datafmt")
		ext = strings.ToLower(strings.TrimLeft(trimSpace(StripCDATA(ext)), "."))
		md5Hex, _ := ExtractXMLTag(itemXML, "fullmd5")
		md5Hex = strings.ToLower(trimSpace(StripCDATA(md5Hex)))
		if title == "" && ext == "" && md5Hex == "" {
			return
		}
		out = append(out, ForwardedFile{
			Title:    title,
			Ext:      ext,
			MD5:      md5Hex,
			Slot:     slot,
			DataSize: tagUint64(itemXML, "datasize"),
		})
	})
	return out
}

func forwardedRecordHasMedia(localType int64, rawBody, want string) bool {
	record, ok := forwardedRecordXML(localType, rawBody)
	if !ok {
		return false
	}
	found := false
	walkForwardedItems(record, "", 0, func(_, _ string, datatype int64) {
		if found {
			return
		}
		var kind string
		switch datatype {
		case 2:
			kind = "image"
		case 3:
			kind = "voice"
		case 4, 15:
			kind = "video"
		case 8:
			kind = "file"
		case 37:
			kind = "sticker"
		}
		if kind == want {
			found = true
		}
	})
	return found
}

func forwardedRecordXML(localType int64, rawBody string) (string, bool) {
	t := TypeOf(localType)
	if t == TypeSystem || t == TypeRevoke || t.isMedia() || rawBody == "" || !strings.Contains(rawBody, "<recorditem") {
		return "", false
	}
	_, clean := ParseSenderPrefix(rawBody)
	var appXML string
	switch t {
	case TypeLink:
		appXML = clean
	case TypeMail, TypeContactCard, TypeLocation, TypeCall, TypeFile, TypeExternalCard, TypeMusic, TypeRedEnvelope, TypeTransfer:
		return "", false
	default:
		var ok bool
		appXML, ok = extractInternalAppMsgXML(clean)
		if !ok {
			return "", false
		}
	}
	if !strings.HasPrefix(trimStart(appXML), "<") || IsPatAppMessage(appXML) || appMessageType(appXML) != 19 {
		return "", false
	}
	record, ok := ExtractXMLElement(appXML, "recorditem")
	if !ok {
		return "", false
	}
	return StripCDATA(record), true
}

func extractInternalAppMsgXML(content string) (string, bool) {
	check := func(fragment string) (string, bool) {
		fragment = trimStart(stripDisplayPrefix(fragment))
		xml := fragment
		if strings.HasPrefix(fragment, "<?xml") {
			start := strings.Index(fragment, "<msg")
			if start < 0 {
				return "", false
			}
			xml = fragment[start:]
		}
		if strings.HasPrefix(xml, "<msg") && strings.Contains(xml, "<appmsg") {
			return xml, true
		}
		return "", false
	}
	if xml, ok := check(content); ok {
		return xml, true
	}
	start := findInternalXMLStart(content)
	if start < 0 {
		return "", false
	}
	return check(content[start:])
}

func walkForwardedItems(record, prefix string, depth int, visit func(slot, itemXML string, datatype int64)) {
	rest := record
	if list, ok := FindXMLElement(record, "datalist"); ok {
		rest = list.Body(record)
	}
	for index := 0; ; index++ {
		e, ok := FindXMLElement(rest, "dataitem")
		if !ok {
			return
		}
		itemXML := rest[e.Start:e.End]
		rest = rest[e.End:]

		slot := strconv.Itoa(index)
		if prefix != "" {
			slot = prefix + "_" + slot
		}

		nested, hasNested := FindXMLElement(itemXML, "recordxml")
		if !hasNested {
			nested, hasNested = FindXMLElement(itemXML, "recorditem")
		}
		if hasNested {
			if depth < maxChatHistoryDepth {
				walkForwardedItems(StripCDATA(nested.Body(itemXML)), slot, depth+1, visit)
			}
			continue
		}
		if desc, ok := ExtractXMLTag(itemXML, "datadesc"); ok && strings.Contains(desc, "<recordinfo") {
			if depth < maxChatHistoryDepth {
				walkForwardedItems(desc, slot, depth+1, visit)
			}
			continue
		}
		s, ok := ExtractXMLAttr(itemXML, "datatype")
		if !ok {
			continue
		}
		datatype, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			continue
		}
		visit(slot, itemXML, datatype)
	}
}

func tagUint64(xml, tag string) uint64 {
	v, ok := ExtractXMLTag(xml, tag)
	if !ok {
		return 0
	}
	n, _ := parseUint(StripCDATA(v), 64)
	return n
}

func fallbackTagWithTitle(label, title string) string {
	if title == "" {
		return "[" + label + "]"
	}
	return "[" + label + "] " + title
}

func renderChatHistoryItems(out *strings.Builder, items []chatHistoryItem, ctx Ctx) {
	if ctx.Bucket.Kind == tgtime.BucketPerMessage {
		for _, item := range items {
			appendChatHistoryItem(out, item, true, item.sourceTime)
		}
		return
	}

	var lastLabel, lastSender optString
	for _, item := range items {
		label := chatHistoryTimeLabel(item, ctx)
		if label != lastLabel {
			if label.ok {
				appendChatHistoryLine(out, "["+label.s+"]")
			}
			lastLabel = label
			lastSender = optString{}
		}
		showSender := lastSender != optString{item.sourceName, true}
		appendChatHistoryItem(out, item, showSender, optString{})
		lastSender = optString{item.sourceName, true}
	}
}

func chatHistoryTimeLabel(item chatHistoryItem, ctx Ctx) optString {
	if !needsTimestamp(ctx.Bucket) {
		return optString{}
	}
	if item.hasTimestamp {
		return optString{tgtime.FormatBucket(item.sourceTimestamp, ctx.Bucket, ctx.Loc), true}
	}
	return item.sourceTime
}

func appendChatHistoryItem(out *strings.Builder, item chatHistoryItem, showSender bool, inlineTime optString) {
	lines := rustLines(item.body)
	if len(lines) == 0 {
		return
	}
	first := lines[0]
	var firstLine string
	switch {
	case inlineTime.ok && showSender:
		firstLine = "[" + inlineTime.s + "] " + item.sourceName + ": " + first
	case inlineTime.ok:
		firstLine = "[" + inlineTime.s + "] " + first
	case showSender:
		firstLine = item.sourceName + ": " + first
	default:
		firstLine = " " + first
	}
	appendChatHistoryLine(out, firstLine)
	for _, line := range lines[1:] {
		if showSender {
			appendChatHistoryLine(out, "  "+line)
		} else {
			appendChatHistoryLine(out, " "+line)
		}
	}
}

// rustLines splits like Rust's str::lines: on `\n`, dropping one trailing
// `\r` per line and no empty final line after a trailing `\n`.
func rustLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

func appendChatHistoryLine(out *strings.Builder, line string) {
	out.WriteString("\n        ")
	out.WriteString(line)
}

func decodeQuoteContent(content string, ctx Ctx) string {
	reply, _ := safeXMLTag(content, "title")
	// The quoted body stays entity-escaped until its own `<content>` is read:
	// decoding the whole `<refermsg>` first would expose the quoted message's
	// own `<type>` and `<content>` tags to the field lookups below.
	quoted := ""
	if e, ok := FindXMLElement(content, "refermsg"); ok {
		quoted = decodeRefermsgContent(e.Body(content), ctx)
	}
	switch {
	case quoted != "" && reply != "":
		return "> " + quoted + "\n " + reply
	case quoted != "":
		return "> " + quoted
	case reply != "":
		return reply
	}
	return "[quote]"
}

func decodeRefermsgContent(refermsg string, ctx Ctx) string {
	// Read the other fields with `<content>` cut out, so a quoted body that
	// arrives unescaped (CDATA) cannot shadow them.
	refContent, fields := "", refermsg
	if e, ok := FindXMLElement(refermsg, "content"); ok {
		refContent = DecodeXMLEntities(StripCDATA(e.Body(refermsg)))
		fields = refermsg[:e.Start] + refermsg[e.End:]
	}
	refType := TypeText
	if n, ok := ExtractXMLTagInt(fields, "type"); ok {
		refType = Type(int32(n))
	}
	contentSender, clean := ParseSenderPrefix(refContent)

	var body string
	switch {
	case clean == "":
		body = refType.bracketTag()
	case refType == TypeText:
		body = decodeTextContent(clean, ctx)
	case refType.isMedia():
		body = decodeMediaContent(refType, clean, nil, 0)
	case refType == TypeLink:
		normalized := stripDisplayPrefix(clean)
		if strings.HasPrefix(trimStart(normalized), "<") {
			body = decodeLinkContent(normalized, nil, ctx)
		} else {
			body = decodeTextContent(clean, ctx)
		}
	case strings.HasPrefix(trimStart(clean), "<"):
		body = refType.bracketTag()
	default:
		body = decodeTextContent(clean, ctx)
	}

	if sender, ok := decodeRefermsgSender(fields, contentSender, ctx); ok {
		return sender + ": " + body
	}
	return body
}

func decodeRefermsgSender(refermsg, contentSender string, ctx Ctx) (string, bool) {
	embedded, hasEmbedded := ExtractXMLTag(refermsg, "displayname")
	embedded = trimSpace(embedded)
	hasEmbedded = hasEmbedded && embedded != ""

	senderID, hasID := contentSender, contentSender != ""
	if !hasID {
		senderID, hasID = ExtractXMLTag(refermsg, "chatusr")
	}
	if !hasID {
		if id, ok := ExtractXMLTag(refermsg, "fromusr"); ok && !strings.Contains(id, "@chatroom") {
			senderID, hasID = id, true
		}
	}

	if hasID {
		sender := ctx.resolve(senderID)
		blank := trimSpace(sender) == ""
		if !blank && sender != senderID {
			return sender, true
		}
		if hasEmbedded {
			return embedded, true
		}
		return sender, !blank
	}
	return embedded, hasEmbedded
}

func decodeLocationContent(content string) string {
	if !strings.HasPrefix(trimStart(content), "<") {
		return "[location] " + content
	}
	pick := func(name string) (string, bool) {
		if v, ok := ExtractXMLAttr(content, name); ok {
			return v, true
		}
		return ExtractXMLTag(content, name)
	}
	if poi, ok := pick("poiname"); ok {
		return "[location] " + poi
	}
	if label, ok := pick("label"); ok {
		return "[location] " + label
	}
	return "[location] unknown location"
}

func decodeCallContent(content string) string {
	// A VoIP bubble message keeps <duration>0</duration> and puts the real,
	// already-formatted length in the <msg> CDATA (e.g. "Duration: 23:39"), or a
	// status phrase for a call that never connected. Other call messages carry
	// the length only in <duration> seconds, so <msg> is preferred but not
	// required.
	if msg, ok := ExtractXMLTag(content, "msg"); ok {
		// Older call messages nest <duration> inside <msg>, so a <msg> that still
		// holds markup is a container, not a summary: fall through to <duration>.
		if msg = trimSpace(StripCDATA(msg)); msg != "" && !strings.Contains(msg, "<") {
			if secs, ok := parseClockDuration(msg); ok {
				return "[call] " + formatCallDuration(secs)
			}
			return "[call] " + msg
		}
	}
	secs, ok := ExtractXMLTagInt(content, "duration")
	if !ok {
		for _, w := range strings.Fields(content) {
			if n, err := strconv.ParseInt(w, 10, 64); err == nil {
				secs, ok = n, true
				break
			}
		}
	}
	if !ok || secs <= 0 {
		return "[call]"
	}
	return "[call] " + formatCallDuration(secs)
}

// formatCallDuration renders a call length in seconds as h/m/s, dropping
// leading zero units.
func formatCallDuration(secs int64) string {
	if h := secs / 3600; h > 0 {
		return itoa(h) + "h" + itoa((secs%3600)/60) + "m" + itoa(secs%60) + "s"
	}
	if m := secs / 60; m > 0 {
		return itoa(m) + "m" + itoa(secs%60) + "s"
	}
	return itoa(secs%60) + "s"
}

// parseClockDuration reads a clock like "23:39" or "1:02:03" from a call's <msg>
// summary (ignoring a label prefix such as "Duration:") and returns the total
// seconds.
func parseClockDuration(s string) (int64, bool) {
	fields := strings.Fields(s)
	for i := len(fields) - 1; i >= 0; i-- {
		if secs, ok := parseColonClock(fields[i]); ok {
			return secs, true
		}
	}
	return 0, false
}

// parseColonClock parses "MM:SS" or "HH:MM:SS" into seconds; it rejects any
// token that is not two or three colon-separated non-negative integers.
func parseColonClock(tok string) (int64, bool) {
	parts := strings.Split(tok, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, false
	}
	var total int64
	for _, p := range parts {
		n, err := strconv.ParseInt(p, 10, 64)
		if err != nil || n < 0 {
			return 0, false
		}
		total = total*60 + n
	}
	return total, true
}

func decodeMailContent(content string) string {
	if !strings.HasPrefix(trimStart(content), "<") {
		if content == "" {
			return "[mail]"
		}
		return "[mail] " + truncateDisplay(content, 120)
	}
	subject, ok := ExtractXMLTag(content, "subject")
	if !ok {
		subject, _ = ExtractXMLTag(content, "title")
	}
	sender, ok := ExtractXMLTag(content, "sender")
	if !ok {
		sender, _ = ExtractXMLTag(content, "name")
	}
	summary := subject
	if summary == "" {
		summary, _ = ExtractXMLTag(content, "digest")
	}
	switch {
	case summary != "" && sender != "":
		return "[mail] " + summary + " - " + sender
	case summary != "":
		return "[mail] " + summary
	case sender != "":
		return "[mail] " + sender
	}
	return "[mail]"
}

func decodeContactCardContent(content, label string) string {
	if !strings.HasPrefix(trimStart(content), "<") {
		if content == "" {
			return "[" + label + "]"
		}
		return "[" + label + "] " + truncateDisplay(content, 120)
	}
	for _, attr := range []string{"nickname", "alias", "username"} {
		if name, ok := ExtractXMLAttr(content, attr); ok {
			return "[" + label + "] " + name
		}
	}
	return "[" + label + "]"
}

func decodeFileContent(content string, packed []byte) string {
	packedName := fileNameFromPacked(packed)
	if strings.HasPrefix(trimStart(content), "<") {
		if info, ok := ParseFileInfo(content); ok {
			return info.Display(packedName)
		}
		if packedName != "" {
			return "[file] " + packedName
		}
		return "[file]"
	}

	name := packedName
	switch {
	case name != "":
	case strings.Contains(content, "/"):
		name = content[strings.LastIndexByte(content, '/')+1:]
	case content != "":
		name = content
	default:
		return "[file]"
	}
	if len(name) > 80 {
		return "[file] " + truncateBytes(name, 77) + "..."
	}
	return "[file] " + name
}

// truncateBytes cuts s to at most n bytes without splitting a UTF-8
// sequence. (Rust sliced at byte n and panicked mid-character.)
func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && n < len(s) && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

func fileNameFromPacked(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	v2, ok := ParsePackedV2(data)
	if !ok || v2.File == nil {
		return ""
	}
	return v2.File.Identifier()
}

func decodeMusicContent(content string) string {
	if content == "" {
		return "[music]"
	}
	return "[music] " + content
}

// extractVoiceDurationSecs reads a voice message's length, stored in
// milliseconds as `voicelength="<ms>"` on <voicemsg> or, in legacy bodies,
// as `<sender>:<ms>:<flag>`. It rounds to the nearest second, at least 1.
// Rust took the first digit run of the body, which is the endflag attribute
// (0 or 1) on current bodies and digits of the sender id on legacy ones.
func extractVoiceDurationSecs(content string) (int64, bool) {
	var field string
	if v, ok := ExtractXMLAttr(content, "voicelength"); ok {
		field = v
	} else if parts := strings.Split(strings.TrimSpace(content), ":"); len(parts) == 3 && parts[0] != "" {
		field = parts[1]
	}
	ms, err := strconv.ParseInt(field, 10, 64)
	if err != nil || ms <= 0 {
		return 0, false
	}
	return max((ms+500)/1000, 1), true
}

// truncateDisplay keeps the first maxChars runes, adding `...` when more
// follow. It slices by byte offsets so invalid UTF-8 passes through intact.
func truncateDisplay(value string, maxChars int) string {
	count := 0
	for i := range value {
		if count == maxChars {
			return value[:i] + "..."
		}
		count++
	}
	return value
}
