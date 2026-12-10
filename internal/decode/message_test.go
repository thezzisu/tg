package decode

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/thezzisu/tg/v2/internal/tgtime"
)

func names(m map[string]string) func(string) string {
	return func(id string) string {
		if n, ok := m[id]; ok {
			return n
		}
		return id
	}
}

func decodeWith(localType int64, body, session string, packed []byte, bucket tgtime.Bucket, resolve func(string) string) Message {
	return Decode(Raw{LocalType: localType, Body: body, Packed: packed},
		Ctx{SessionName: session, Bucket: bucket, Loc: time.UTC, ResolveName: resolve})
}

func decode(localType int64, body, session string, packed []byte) Message {
	return decodeWith(localType, body, session, packed, tgtime.Minutes(1), nil)
}

// packedImage is packed metadata with field1=1 and an image submessage.
func packedImage(img []byte) []byte {
	return append([]byte{8, 1, 26, byte(len(img))}, img...)
}

var imageMetaTestJPG = []byte{8, 0xb8, 0x08, 16, 0x80, 0x0f, 34, 8, 't', 'e', 's', 't', '.', 'j', 'p', 'g'}

func packedFile(name string) []byte {
	inner := append([]byte{8, 0, 18, byte(len(name))}, name...)
	file := append([]byte{10, byte(len(inner))}, inner...)
	return append([]byte{8, 3, 16, 6, 58, byte(len(file))}, file...)
}

func TestTypeLabels(t *testing.T) {
	for _, tc := range []struct {
		t    Type
		want string
	}{
		{TypeText, "Text"},
		{TypeImage, "Image"},
		{TypeMail, "Mail"},
		{TypeContactCard, "Contact Card"},
		{TypeExternalCard, "External Contact"},
		{TypeNotification, "Notification"},
		{Type(123), "Unknown(123)"},
		{TypeOf(-1), "Unknown(-1)"},
	} {
		if got := tc.t.Label(); got != tc.want {
			t.Errorf("%d.Label() = %q; want %q", tc.t, got, tc.want)
		}
	}
	if TypeOf(49|6<<32) != TypeLink {
		t.Error("TypeOf keeps high bits")
	}
	if !TypeSystem.IsSystem() || !TypeRevoke.IsSystem() || TypeText.IsSystem() {
		t.Error("IsSystem")
	}
}

func TestDecodeContent(t *testing.T) {
	upgradeTitle := "\u4e0d\u652f\u6301\u5c55\u793a\u8be5\u5185\u5bb9\uff0c\u8bf7\u5347\u7ea7\u81f3\u6700\u65b0\u7248\u672c\u3002"
	for _, tc := range []struct {
		name      string
		localType int64
		body      string
		packed    []byte
		want      string
	}{
		{"text", 1, "Hello", nil, "Hello"},
		{"system", 10000, "Notice", nil, "Notice"},
		{"revoke system", 10000, `<?xml version="1.0"?><sysmsg type="revokemsg"><revokemsg><content>&quot;Alice&quot; recalled a message</content><revoketime>0</revoketime></sysmsg>`, nil, `[recalled] "Alice" recalled a message`},
		{"system strips sender prefix", 10000, "wxid_abc:\n<sysmsg type=\"revokemsg\"><revokemsg><content>recalled a message</content></revokemsg></sysmsg>", nil, "[recalled] recalled a message"},
		{"red envelope", 436207665, "", nil, "[red packet]"},
		{"notification", 11000, "", nil, "[notification]"},
		{"image packed v2", 3, "", packedImage(imageMetaTestJPG), "[img:test.jpg]"},
		{"image xml", 3, `<msg><img aeskey="abc123" cdnthumbwidth="180" cdnthumbheight="153" rawlength="38186" /></msg>`, nil, "[img:abc123]"},
		{"image packed without name falls back to xml", 3, `<msg><img aeskey="xml-key" /></msg>`, packedImage([]byte{8, 0xb8, 0x08, 16, 0x80, 0x0f}), "[img:xml-key]"},
		{"image packed v1", 3, "", []byte{8, 1, 16, 0, 26, 7, 'p', 'i', 'c', '.', 'p', 'n', 'g'}, "[img:pic.png]"},
		{"image without identifier", 3, `<msg><img cdnthumbwidth="180" cdnthumbheight="153" rawlength="38186" /></msg>`, nil, "[img]"},
		{"voice without id", 34, `<msg><voicemsg endflag="1" voicelength="6600" length="1"/></msg>`, nil, "[voice 7s]"},
		{"voice spaced attribute", 34, `<msg><voicemsg endflag = "1"  voicelength = "300" /></msg>`, nil, "[voice 1s]"},
		{"voice legacy body", 34, "wxid_a7:5683:1\n", nil, "[voice 6s]"},
		{"voice without length", 34, `<msg><voicemsg endflag="1"/></msg>`, nil, "[voice]"},
		{"link", 49, `<msg><appmsg><title>Long Link</title><des>Details</des><type>5</type><url>https://www.example.com/` + strings.Repeat("a", 180) + `</url></appmsg></msg>`, nil,
			"[link] Long Link - Details\n  https://www.example.com/" + strings.Repeat("a", 180)},
		{"short link keeps url in display", 49, `<msg><appmsg><title>T</title><type>5</type><url>https://x.test/a?b=1&amp;c=2</url></appmsg></msg>`, nil, "[link] T \n  https://x.test/a?b=1&c=2"},
		{"app subtype 4 video card", 49, `<?xml version="1.0"?>
<msg>
        <appmsg appid="test" sdkver="0">
                <title>Sample Video Clip</title>
                <des>@studio's note
38.2k Shares</des>
                <type>4</type>
                <url>https://www.example.com/video/1</url>
        </appmsg>
</msg>`, nil, "[video] Sample Video Clip - @studio's note\n38.2k Shares\n  https://www.example.com/video/1"},
		{"subtype 51 short video", 49, `<?xml version="1.0"?>
<msg>
        <appmsg appid="" sdkver="0">
                <title>` + upgradeTitle + `</title>
                <type>51</type>
                <url>https://www.example.com/security/readtemplate?t=upgrade</url>
                <finderFeed>
                        <feedType>4</feedType>
                        <title><![CDATA[Macro Cycle]]></title>
                        <nickname><![CDATA[Analyst]]></nickname>
                        <desc><![CDATA[Macro outlook #AI]]></desc>
                        <mediaList><media><mediaType>4</mediaType></media></mediaList>
                </finderFeed>
        </appmsg>
</msg>`, nil, "[video] Macro Cycle - Macro outlook #AI - @Analyst"},
		{"legacy subtype 51 reference", 49, `<msg><appmsg><title>Chat History</title><type>51</type></appmsg></msg>`, nil, "[quote: Chat History]"},
		{"prefixed app video xml in text", 1, `[video] <?xml version="1.0"?><msg><appmsg><title>Recital Clip</title><type>4</type></appmsg></msg>`, nil, "[video] Recital Clip"},
		{"file with size", 49, `<msg><appmsg><title>report.pdf</title><type>6</type><appattach><totallen>1536</totallen><fileext>pdf</fileext></appattach></appmsg></msg>`, nil, "[file] report.pdf (2KB)"},
		{"app subtype 62 file", 49, `<msg><appmsg><title>report.pdf</title><type>62</type><appattach><totallen>4096</totallen><fileext>pdf</fileext></appattach></appmsg></msg>`, nil, "[file] report.pdf (4KB)"},
		{"pat is not a file", 49, `<msg><appmsg><title>I nudged "Bob"</title><type>62</type><appattach><totallen>0</totallen><fileext></fileext></appattach><patinfo><fromusername>wxid_me</fromusername><pattedusername>wxid_bob</pattedusername><template>I nudged "${wxid_bob}"</template></patinfo></appmsg></msg>`, nil, `[pat] I nudged "Bob"`},
		{"file uses packed name", 49, `<msg><appmsg><type>6</type><appattach><totallen>0</totallen></appattach></appmsg></msg>`, packedFile("fallback.docx"), "[file] fallback.docx"},
		{"plain file path", 62, "/a/b/report.pdf", nil, "[file] report.pdf"},
		{"long multibyte file name", 62, strings.Repeat("\u6587", 30), nil, "[file] " + strings.Repeat("\u6587", 25) + "..."},
		{"mail", 35, `<msg><pushmail><subject>Weekly Update</subject><sender>Alice</sender><digest>short</digest></pushmail></msg>`, nil, "[mail] Weekly Update - Alice"},
		{"contact card", 42, `<msg username="wxid_card" nickname="Alice Card" alias="alice" />`, nil, "[contact card] Alice Card"},
		{"external card", 66, `<msg username="wxid_external" nickname="External Alice" />`, nil, "[external contact] External Alice"},
		{"location", 48, `<msg><location x="1" y="2" label="Street" poiname="Cafe" /></msg>`, nil, "[location] Cafe"},
		{"call", 50, "<msg><duration>125</duration></msg>", nil, "[call] 2m5s"},
		{"voip bubble duration", 50, `<voipmsg type="VoIPBubbleMsg"><VoIPBubbleMsg><msg><![CDATA[Duration: 23:39]]></msg><duration>0</duration></VoIPBubbleMsg></voipmsg>`, nil, "[call] 23m39s"},
		{"voip bubble hours", 50, `<voipmsg><VoIPBubbleMsg><msg><![CDATA[Call duration 1:02:03]]></msg><duration>0</duration></VoIPBubbleMsg></voipmsg>`, nil, "[call] 1h2m3s"},
		{"voip bubble status", 50, `<voipmsg><VoIPBubbleMsg><msg><![CDATA[Canceled]]></msg><duration>0</duration></VoIPBubbleMsg></voipmsg>`, nil, "[call] Canceled"},
		{"call zero duration no msg", 50, "<msg><duration>0</duration></msg>", nil, "[call]"},
		{"unknown app subtype", 49, `<msg><appmsg><title>Special Card</title><des>Details</des><type>87</type></appmsg></msg>`, nil, "[card:87] Special Card - Details"},
		{"group notice", 49, `<msg><appmsg><type>87</type><group_notice_item><announcement><textannouncement><![CDATA[Course slides and exercises are open source]]></textannouncement></announcement></group_notice_item></appmsg></msg>`, nil, "[group notice] Course slides and exercises are open source"},
		{"unknown internal xml", 1, `<msg><quote username="wxid_a" displayname="Alice" /></msg>`, nil, "[message]"},
		{"late internal xml tail", 1, "prefix <msg><emoji /></msg>", nil, "prefix\n[sticker]"},
		{"sticker", 47, `<msg><emoji md5="abc123" /></msg>`, nil, "[sticker:abc123]"},
		{"sticker in text tail", 1, `prefix <msg><emoji md5="abc123" /></msg>`, nil, "prefix\n[sticker:abc123]"},
		{"app fallback drops xml summary", 49, `<msg><appmsg><title>&lt;msg&gt;&lt;quote /&gt;&lt;/msg&gt;</title><type>87</type></appmsg></msg>`, nil, "[card:87] unknown card"},
		{"chat history summary", 49, `<msg><appmsg><title>Chat History</title><des>A: first</des><type>19</type></appmsg></msg>`, nil, "[chat history] Chat History - A: first"},
		{"chat history items", 49, `<msg><appmsg><title>Chat History for A and B</title><des>A: first
B: second</des><type>19</type><recorditem><![CDATA[<recordinfo><datalist count="4"><dataitem datatype="1" dataid="a"><sourcename>A</sourcename><sourcetime>2026-04-29 07:39</sourcetime><datadesc>first</datadesc></dataitem><dataitem datatype="1" dataid="b"><sourcename>B</sourcename><sourcetime>2026-04-29 21:15</sourcetime><datadesc>second line
continues</datadesc></dataitem><dataitem datatype="1" dataid="c"><sourcename>B</sourcename><sourcetime>2026-04-29 21:15</sourcetime><datadesc>follow-up</datadesc></dataitem><dataitem datatype="2" dataid="img123"><sourcename>A</sourcename><sourcetime>2026-04-29 21:16</sourcetime></dataitem></datalist></recordinfo>]]></recorditem></appmsg></msg>`, nil,
			"[chat history] Chat History for A and B (4 items)\n        [2026-04-29 07:39]\n        A: first\n        [2026-04-29 21:15]\n        B: second line\n          continues\n         follow-up\n        [2026-04-29 21:16]\n        A: [img:img123]"},
		{"nested chat history", 49, `<msg><appmsg><title>Outer History</title><type>19</type><recorditem><![CDATA[<recordinfo><datalist count="2"><dataitem datatype="1" dataid="a"><sourcename>A</sourcename><sourcetime>2026-05-01 10:00</sourcetime><datadesc>hello</datadesc></dataitem><dataitem datatype="19" dataid="nested"><sourcename>B</sourcename><sourcetime>2026-05-01 10:05</sourcetime><recorditem><recordinfo><title>Inner Record</title><datalist count="2"><dataitem datatype="1" dataid="x"><sourcename>C</sourcename><sourcetime>2026-05-01 09:00</sourcetime><datadesc>inner msg 1</datadesc></dataitem><dataitem datatype="1" dataid="y"><sourcename>D</sourcename><sourcetime>2026-05-01 09:01</sourcetime><datadesc>inner msg 2</datadesc></dataitem></datalist></recordinfo></recorditem></dataitem></datalist></recordinfo>]]></recorditem></appmsg></msg>`, nil,
			"[chat history] Outer History (2 items)\n        [2026-05-01 10:00]\n        A: hello\n        [2026-05-01 10:05]\n        B: [chat history] Inner Record (2 items)\n                  [2026-05-01 09:00]\n                  C: inner msg 1\n                  [2026-05-01 09:01]\n                  D: inner msg 2"},
		{"quote", 49, `<msg><appmsg><title>Reply body</title><type>57</type><refermsg><type>1</type><displayname>Bob</displayname><content>Quoted body</content></refermsg></appmsg></msg>`, nil, "> Bob: Quoted body\n Reply body"},
		{"quote uses embedded name for unknown sender", 49, `<msg><appmsg><title>Reply body</title><type>57</type><refermsg><type>1</type><displayname>Group Bob</displayname><chatusr>wxid_bob</chatusr><content>Quoted body</content></refermsg></appmsg></msg>`, nil, "> Group Bob: Quoted body\n Reply body"},
		{"quoted link with display prefix", 49, `<msg><appmsg><title>Reply link</title><type>57</type><refermsg><type>49</type><displayname>Bob</displayname><content>[link] &lt;?xml version="1.0"?&gt;&lt;msg&gt;&lt;appmsg&gt;&lt;title&gt;Example&lt;/title&gt;&lt;type&gt;5&lt;/type&gt;&lt;/appmsg&gt;&lt;/msg&gt;</content></refermsg></appmsg></msg>`, nil, "> Bob: [link] Example\n Reply link"},
		// The client writes `<content>` before `<type>`, and the quoted app
		// message carries its own escaped `<type>`.
		{"quoted reply with content before type", 49, `<msg><appmsg><title>Reply body</title><type>57</type><refermsg><content>&lt;msg&gt;&lt;appmsg appid="" sdkver="0"&gt;&lt;title&gt;Nested reply&lt;/title&gt;&lt;type&gt;57&lt;/type&gt;&lt;content&gt;&lt;/content&gt;&lt;/appmsg&gt;&lt;/msg&gt;</content><displayname>Bob</displayname><svrid>1</svrid><type>49</type><chatusr>wxid_bob</chatusr></refermsg></appmsg></msg>`, nil, "> Bob: Nested reply\n Reply body"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := decode(tc.localType, tc.body, "Alice", tc.packed).Content; got != tc.want {
				t.Errorf("content =\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

func TestDecodeDisplayName(t *testing.T) {
	bob := names(map[string]string{"wxid_abc": "Bob"})
	for _, tc := range []struct {
		name        string
		localType   int64
		body        string
		wantName    string
		wantContent string
	}{
		{"text keeps session name", 1, "Hello", "Alice", "Hello"},
		{"system", 10000, "Notice", "System", "Notice"},
		{"group text sender", 1, "wxid_abc:\nHello", "Bob", "Hello"},
		{"group media sender", 3, "wxid_abc:\n", "Bob", "[img]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := decodeWith(tc.localType, tc.body, "Alice", nil, tgtime.Minutes(1), bob)
			if d.DisplayName != tc.wantName || d.Content != tc.wantContent {
				t.Errorf("got (%q, %q); want (%q, %q)", d.DisplayName, d.Content, tc.wantName, tc.wantContent)
			}
		})
	}
}

func TestDecodeVoiceIncludesExportIDAndDuration(t *testing.T) {
	d := Decode(Raw{LocalType: 34, Body: `<msg><voicemsg endflag="1" voicelength="7000"/></msg>`, VoiceID: 42},
		Ctx{SessionName: "Alice", Bucket: tgtime.Minutes(1), Loc: time.UTC})
	if d.Content != "[voice:42:7s]" {
		t.Errorf("content = %q", d.Content)
	}
}

func TestDecodeXMLDeclaredAppLinkFromTextPath(t *testing.T) {
	xml := `<?xml version="1.0"?>
<msg>
        <appmsg appid="test" sdkver="0">
                <title>Best Food Spot Review</title>
                <des>@foodie's note
95 Shares</des>
                <type>5</type>
                <url>https://www.example.com/item/1?x=1&amp;y=2</url>
        </appmsg>
</msg>`
	c := decode(1, xml, "Alice", nil).Content
	if !strings.HasPrefix(c, "[link]") || !strings.Contains(c, "Best Food Spot Review") ||
		!strings.Contains(c, "@foodie's note") || !strings.Contains(c, "https://www.example.com/item/1?x=1&y=2") ||
		strings.Contains(c, "<appmsg") {
		t.Errorf("content = %q", c)
	}
}

func TestLongNonXMLLinkTruncatesOnCharBoundary(t *testing.T) {
	c := decode(49, strings.Repeat("\u597d", 220), "Alice", nil).Content
	if c != "[link] "+strings.Repeat("\u597d", 200)+"..." {
		t.Errorf("content = %q", c)
	}
}

func TestDecodeChatHistoryUsesRequestedBucket(t *testing.T) {
	xml := `<msg><appmsg><title>Chat History</title><type>19</type><recorditem><![CDATA[<recordinfo><datalist count="2"><dataitem datatype="1"><sourcename>A</sourcename><sourcetime>2026-04-29 21:15</sourcetime><datadesc>first</datadesc></dataitem><dataitem datatype="1"><sourcename>B</sourcename><sourcetime>2026-04-29 21:59</sourcetime><datadesc>second</datadesc></dataitem></datalist></recordinfo>]]></recorditem></appmsg></msg>`
	got := decodeWith(49, xml, "Alice", nil, tgtime.Hours(1), nil).Content
	want := "[chat history] Chat History (2 items)\n        [2026-04-29 21:00]\n        A: first\n        B: second"
	if got != want {
		t.Errorf("content =\n%q\nwant\n%q", got, want)
	}
}

func TestDecodeNestedRecordXMLReadsFieldsAroundIt(t *testing.T) {
	// The nested record comes before this item's own sender and time, and
	// its own items carry the same field names.
	xml := `<msg><appmsg><title>Outer</title><type>19</type><recorditem><![CDATA[<recordinfo><datalist count="1"><dataitem datatype="17" dataid="n"><datatitle>Inner</datatitle><recordxml><recordinfo><title>Inner</title><desc>C: hi</desc><datalist count="1"><dataitem datatype="1"><sourcename>C</sourcename><sourcetime>2026-05-01 09:00</sourcetime><datadesc>hi</datadesc></dataitem></datalist></recordinfo></recordxml><sourcename>B</sourcename><sourcetime>2026-05-01 10:05</sourcetime></dataitem></datalist></recordinfo>]]></recorditem></appmsg></msg>`
	got := decodeWith(49, xml, "Alice", nil, tgtime.PerMessage, nil).Content
	want := "[chat history] Outer (1 items)\n        [2026-05-01 10:05] B: [chat history] Inner (1 items)\n                  [2026-05-01 09:00] C: hi"
	if got != want {
		t.Errorf("content =\n%q\nwant\n%q", got, want)
	}
}

func TestDecodeNestedChatHistoryStopsAtDepthLimit(t *testing.T) {
	record := `<dataitem datatype="1"><sourcename>E</sourcename><datadesc>deepest</datadesc></dataitem>`
	for level := maxChatHistoryDepth + 1; level >= 1; level-- {
		record = fmt.Sprintf(`<dataitem datatype="17"><datatitle>L%d</datatitle><recordxml><recordinfo><title>L%d</title><datalist>%s</datalist></recordinfo></recordxml><sourcename>S</sourcename></dataitem>`, level, level, record)
	}
	xml := `<msg><appmsg><title>L0</title><type>19</type><recorditem><![CDATA[<recordinfo><datalist>` + record + `</datalist></recordinfo>]]></recorditem></appmsg></msg>`
	c := decode(49, xml, "Alice", nil).Content
	if !strings.Contains(c, fmt.Sprintf("[chat history] L%d (1 items)", maxChatHistoryDepth)) ||
		!strings.Contains(c, fmt.Sprintf("S: [record] L%d", maxChatHistoryDepth+1)) ||
		strings.Contains(c, "deepest") {
		t.Errorf("content = %s", c)
	}
}

func TestDecodeQuote(t *testing.T) {
	for _, tc := range []struct {
		name, xml, want string
		names           map[string]string
	}{
		{"prefers resolved sender over embedded name",
			`<msg><appmsg><title>Reply body</title><type>57</type><refermsg><type>1</type><displayname>Group Bob</displayname><chatusr>wxid_bob</chatusr><content>Quoted body</content></refermsg></appmsg></msg>`,
			"> Remark Bob: Quoted body\n Reply body", map[string]string{"wxid_bob": "Remark Bob"}},
		{"quoted group image",
			"<msg><appmsg><title>Reply image</title><type>57</type><refermsg><type>3</type><chatusr>wxid_abc</chatusr><content>wxid_abc:\n&lt;msg&gt;&lt;img cdnthumbwidth=\"180\" cdnthumbheight=\"153\" length=\"38186\" /&gt;&lt;/msg&gt;</content></refermsg></appmsg></msg>",
			"> Bob: [img]\n Reply image", map[string]string{"wxid_abc": "Bob"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := decodeWith(49, tc.xml, "Alice", nil, tgtime.Minutes(1), names(tc.names)).Content
			if got != tc.want {
				t.Errorf("content = %q; want %q", got, tc.want)
			}
		})
	}

	quotedFile := `<msg><appmsg><title>Got it</title><type>57</type><refermsg><content>&lt;msg&gt;&lt;appmsg&gt;&lt;title&gt;plan.pdf&lt;/title&gt;&lt;type&gt;6&lt;/type&gt;&lt;appattach&gt;&lt;totallen&gt;2048&lt;/totallen&gt;&lt;fileext&gt;pdf&lt;/fileext&gt;&lt;/appattach&gt;&lt;/appmsg&gt;&lt;/msg&gt;</content><displayname>Bob</displayname><type>49</type></refermsg></appmsg></msg>`
	if c := decode(49, quotedFile, "Alice", nil).Content; !strings.HasPrefix(c, "> Bob: [file] plan.pdf") || strings.Contains(c, "unknown") {
		t.Errorf("quoted file content = %q", c)
	}

	nested := "<msg><appmsg><title>Outer reply text</title><type>57</type><refermsg><type>1</type><displayname>Bob</displayname><content>wxid_bob:\nQuoted placeholder text\n&lt;msg&gt;&lt;appmsg&gt;&lt;title&gt;Nested quote title&lt;/title&gt;&lt;type&gt;57&lt;/type&gt;&lt;refermsg&gt;&lt;type&gt;3&lt;/type&gt;&lt;chatusr&gt;wxid_alice&lt;/chatusr&gt;&lt;content&gt;wxid_alice:\n&amp;lt;msg&amp;gt;&amp;lt;img aeskey=\"img-key\" /&amp;gt;&amp;lt;/msg&amp;gt;&lt;/content&gt;&lt;/refermsg&gt;&lt;/appmsg&gt;&lt;/msg&gt;</content></refermsg></appmsg></msg>"
	c := decodeWith(49, nested, "Alice", nil, tgtime.Minutes(1), names(map[string]string{"wxid_alice": "Alice", "wxid_bob": "Bob"})).Content
	for _, want := range []string{"Quoted placeholder text", "Nested quote title", "Outer reply text"} {
		if !strings.Contains(c, want) {
			t.Errorf("nested quote lacks %q: %q", want, c)
		}
	}
	if strings.Contains(c, "<msg") || strings.Contains(c, "<appmsg") {
		t.Errorf("nested quote keeps raw XML: %q", c)
	}
}

func TestParseSenderPrefix(t *testing.T) {
	for _, tc := range []struct{ in, id, rest string }{
		{"wxid_a:\nHi", "wxid_a", "Hi"},
		{"room@chatroom:\nHi", "room@chatroom", "Hi"},
		{"gh_x y:\nz", "gh_x y", "z"},
		{"a-b@c:\n\nd", "a-b@c", "d"},
		{"plain text", "", "plain text"},
		{"", "", ""},
		{":abc", "", ":abc"},
		{"ab:\nx", "", "ab:\nx"},
		{"a b:\nc", "", "a b:\nc"},
		{"\u4e2d\u6587\u540d:\nx", "", "\u4e2d\u6587\u540d:\nx"},
		{"abc:", "", "abc:"},
		{"https://example.com/a", "", "https://example.com/a"},
		{"note:remember this", "", "note:remember this"},
		{"wxid_a: Hi", "", "wxid_a: Hi"},
		{"x y:abc:\nz", "", "x y:abc:\nz"},
	} {
		id, rest := ParseSenderPrefix(tc.in)
		if id != tc.id || rest != tc.rest {
			t.Errorf("ParseSenderPrefix(%q) = (%q, %q); want (%q, %q)", tc.in, id, rest, tc.id, tc.rest)
		}
	}
}

func zstdFrame(t *testing.T, text []byte) []byte {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	return enc.EncodeAll(text, nil)
}

func skippableFrame(payload []byte) []byte {
	out := []byte{0x50, 0x2A, 0x4D, 0x18}
	out = binary.LittleEndian.AppendUint32(out, uint32(len(payload)))
	return append(out, payload...)
}

func zlibStream(t *testing.T, text []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zlib.NewWriter(&buf)
	if _, err := w.Write(text); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func TestDecompress(t *testing.T) {
	big := strings.Repeat("\u957f\u6d88\u606f", 100_000)
	nihao := zstdFrame(t, []byte("\u4f60\u597d\u4f60\u597d\u4f60\u597d\u4f60\u597d"))
	lone := skippableFrame([]byte("hi"))
	for _, tc := range []struct {
		name string
		in   []byte
		want string
		ok   bool
	}{
		{"zstd", zstdFrame(t, []byte("\u4f60\u597d")), "\u4f60\u597d", true},
		{"zstd large", zstdFrame(t, []byte(big)), big, true},
		{"two zstd frames", cat(zstdFrame(t, []byte("ab")), zstdFrame(t, []byte("cd"))), "abcd", true},
		{"skippable frames", cat(skippableFrame([]byte("xyz")), zstdFrame(t, []byte("ab")), skippableFrame(nil)), "ab", true},
		// Output that is empty, not UTF-8, truncated, or followed by trailing
		// bytes is not zstd text; the raw bytes then decide.
		{"empty zstd frame", zstdFrame(t, nil), "", false},
		{"lone skippable frame is raw utf8", lone, string(lone), true},
		{"zstd non-utf8", zstdFrame(t, []byte{0xff, 0xfe}), "", false},
		{"truncated zstd", nihao[:len(nihao)-1], "", false},
		{"zstd trailing bytes", cat(zstdFrame(t, []byte("ab")), []byte("tail")), "", false},
		{"zstd one trailing byte", cat(zstdFrame(t, []byte("x")), []byte{0x28}), "", false},
		{"empty frame then text", cat(zstdFrame(t, nil), zstdFrame(t, []byte("ok"))), "ok", true},
		{"zlib", zlibStream(t, []byte("\u65e7\u7248")), "\u65e7\u7248", true},
		{"empty zlib", zlibStream(t, nil), "", false},
		{"plain ascii", []byte("plain text"), "plain text", true},
		{"plain utf8", []byte("\u7eaf\u6587\u672c"), "\u7eaf\u6587\u672c", true},
		{"empty", nil, "", false},
		{"binary", []byte{0xff, 0x00}, "", false},
		{"zstd magic only", []byte{0x28, 0xB5, 0x2F, 0xFD}, "", false},
		{"zstd magic and byte", []byte{0x28, 0xB5, 0x2F, 0xFD, 'a'}, "", false},
	} {
		got, ok := Decompress(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: Decompress = (%.40q, %v); want (%.40q, %v)", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}
