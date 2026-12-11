package decode

import (
	"strings"
	"testing"
)

func TestFindXMLElementBalancesNestedTags(t *testing.T) {
	xml := `x<item a="1"><itemx/><item>in</item><item/>t</item><item>2</item>`
	e, ok := FindXMLElement(xml, "item")
	if !ok {
		t.Fatal("not found")
	}
	if got := xml[e.Start:e.End]; got != `<item a="1"><itemx/><item>in</item><item/>t</item>` {
		t.Errorf("element = %q", got)
	}
	if got := e.Body(xml); got != "<itemx/><item>in</item><item/>t" {
		t.Errorf("body = %q", got)
	}

	e, ok = FindXMLElement("</a><a/><a>x</a>", "a")
	if !ok || e != (Element{Start: 4, BodyStart: 8, BodyEnd: 8, End: 8}) {
		t.Errorf("self-closing = %+v, %v", e, ok)
	}
	if _, ok := FindXMLElement("<a><a></a>", "a"); ok {
		t.Error("unclosed element found")
	}
	if _, ok := FindXMLElement("<ab>x</ab>", "a"); ok {
		t.Error("prefix tag matched")
	}
}

func TestDecodeXMLEntities(t *testing.T) {
	for in, want := range map[string]string{
		"plain \u6587\u672c":    "plain \u6587\u672c",
		"a&amp;b":               "a&b",
		"&amp;lt;x&amp;gt;":     "<x>",
		"&amp;amp;":             "&amp;",
		"&lt;&amp;quot;&gt;":    "<\">",
		"&apos;&quot;&lt;&gt;&": "'\"<>&",
		"&gt&lt;&unknown;":      "&gt<&unknown;",
		"&amp;apos;&amp;quot;":  "'\"",
		"":                      "",
	} {
		if got := DecodeXMLEntities(in); got != want {
			t.Errorf("DecodeXMLEntities(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestExtractXMLTag(t *testing.T) {
	for _, tc := range []struct {
		xml, tag, want string
		ok             bool
	}{
		{"<title> a &amp; b </title>", "title", "a & b", true},
		{"<subtype>1</subtype><type>2</type>", "type", "2", true},
		{"</type><type>3</type>", "type", "3", true},
		{"<title></title>", "title", "", false},
		{"<title>open", "title", "", false},
		{"<title>", "title", "", false},
		{"<a><a>x</a></a>", "a", "<a>x", true},
	} {
		got, ok := ExtractXMLTag(tc.xml, tc.tag)
		if got != tc.want || ok != tc.ok {
			t.Errorf("ExtractXMLTag(%q, %q) = (%q, %v); want (%q, %v)", tc.xml, tc.tag, got, ok, tc.want, tc.ok)
		}
	}
	if n, ok := ExtractXMLTagInt("<type>-5</type>", "type"); !ok || n != -5 {
		t.Errorf("ExtractXMLTagInt = %d, %v", n, ok)
	}
	if got, ok := ExtractXMLElement("<r> <a><r>in</r></a> </r>", "r"); !ok || got != "<a><r>in</r></a>" {
		t.Errorf("ExtractXMLElement = %q, %v", got, ok)
	}
}

func TestFindWrapped(t *testing.T) {
	inputs := []string{"", "<a>", "<<a>>", "</a</a>", "<aa><a>", "a><a>", "<a<a>",
		"<title>\u6587\u672c</title><title>", "<subtype>1</subtype><type>2</type>", "</type><type>"}
	for _, h := range inputs {
		for _, tag := range []string{"a", "aa", "type", "title", ""} {
			for _, prefix := range []string{"<", "</"} {
				if got, want := findWrapped(h, prefix, tag), strings.Index(h, prefix+tag+">"); got != want {
					t.Errorf("findWrapped(%q, %q, %q) = %d; want %d", h, prefix, tag, got, want)
				}
			}
		}
	}
}

func TestExtractXMLAttr(t *testing.T) {
	xml := `<emoji productid="" cdnurl="http://x.test/a?m=1&amp;n=2" externurl=""></emoji>`
	if _, ok := ExtractXMLAttr(xml, "productid"); ok {
		t.Error("empty value found")
	}
	if _, ok := ExtractXMLAttr(xml, "url"); ok {
		t.Error("attribute suffix matched")
	}
	if got, _ := ExtractXMLAttr(xml, "cdnurl"); got != "http://x.test/a?m=1&n=2" {
		t.Errorf("cdnurl = %q", got)
	}

	spaced := `<emoji cdnurl = "http://x.test/a?m=1&amp;n=2" aeskey= 'abc123'></emoji>`
	if got, _ := ExtractXMLAttr(spaced, "cdnurl"); got != "http://x.test/a?m=1&n=2" {
		t.Errorf("spaced cdnurl = %q", got)
	}
	if got, _ := ExtractXMLAttr(spaced, "aeskey"); got != "abc123" {
		t.Errorf("single-quoted aeskey = %q", got)
	}
	if _, ok := ExtractXMLAttr(`<a md5="open`, "md5"); ok {
		t.Error("unclosed quote found")
	}
}

func TestStripCDATA(t *testing.T) {
	for in, want := range map[string]string{
		" <![CDATA[ x ]]> ": " x ",
		"<![CDATA[x":        "<![CDATA[x",
		"  plain ":          "plain",
	} {
		if got := StripCDATA(in); got != want {
			t.Errorf("StripCDATA(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestParseStickerInfo(t *testing.T) {
	info := ParseStickerInfo(`<emoji md5="abc123" len="4963" cdnurl="http://x.test/a.gif" encrypturl="http://x.test/e" aeskey="00112233445566778899aabbccddeeff" width="48" height="47"></emoji>`)
	want := StickerInfo{MD5: "abc123", AESKey: "00112233445566778899aabbccddeeff", CDNURL: "http://x.test/a.gif",
		EncryptURL: "http://x.test/e", Len: 4963, Width: 48, Height: 47}
	if info != want {
		t.Errorf("info = %+v", info)
	}
	if info.Identifier() != "abc123" || info.Display() != "[sticker:abc123]" {
		t.Errorf("identifier %q display %q", info.Identifier(), info.Display())
	}

	for xml, want := range map[string]string{
		`<emoji productid="com.test.pack"><packname>fun</packname><emojibuf>abc</emojibuf></emoji>`: "[sticker fun (embedded)]",
		`<emoji><emojibuf>abc</emojibuf></emoji>`:                                                   "[sticker (embedded)]",
		`<emoji productid="com.test.pack"></emoji>`:                                                 "[sticker pack]",
	} {
		info := ParseStickerInfo(xml)
		if info.Identifier() != "" || info.Display() != want {
			t.Errorf("%s: identifier %q display %q; want %q", xml, info.Identifier(), info.Display(), want)
		}
	}
}

func TestParseImageAndVideoInfo(t *testing.T) {
	info := ParseImageInfo(`<msg><img aeskey="abc123" cdnthumbwidth="180" cdnthumbheight="153" rawlength="38186" /></msg>`)
	if info.Identifier() != "abc123" || info.Display() != "[img:abc123]" || info.ThumbWidth != 180 || info.RawLength != 38186 {
		t.Errorf("image = %+v", info)
	}
	info = ParseImageInfo(`<msg><img cdnthumbwidth="+180" cdnthumbheight="-153" /></msg>`)
	if info.Identifier() != "" || info.Display() != "[img]" || info.ThumbWidth != 180 || info.ThumbHeight != 0 {
		t.Errorf("image without identifier = %+v", info)
	}
	video := ParseVideoInfo(`<msg><videomsg playlength="75" cdnthumbwidth="320" cdnthumbheight="240" /></msg>`)
	if got := video.Display(); got != "[video 1m15s 320x240]" {
		t.Errorf("video display = %q", got)
	}
}

func TestParseFileInfo(t *testing.T) {
	info, ok := ParseFileInfo(`<msg><appmsg><title>report.pdf</title><type>6</type><appattach><totallen>1536000</totallen><fileext>pdf</fileext><md5>abc</md5></appattach></appmsg></msg>`)
	if !ok || info != (FileInfo{Title: "report.pdf", TotalLen: 1536000, FileExt: "pdf"}) {
		t.Fatalf("info = %+v, %v", info, ok)
	}
	if got := info.Display(""); got != "[file] report.pdf (1.5MB)" {
		t.Errorf("display = %q", got)
	}
	if got := (FileInfo{FileExt: ".zip"}).Display(" "); got != "[file] unknown_file.zip" {
		t.Errorf("unnamed display = %q", got)
	}
}

func TestMediaType(t *testing.T) {
	upgradeTitle := "\u4e0d\u652f\u6301\u5c55\u793a\u8be5\u5185\u5bb9\uff0c\u8bf7\u5347\u7ea7\u81f3\u6700\u65b0\u7248\u672c\u3002"
	short := `<msg><appmsg><title>` + upgradeTitle + `</title><type>51</type><finderFeed><feedType>4</feedType><title><![CDATA[Short Title]]></title><nickname><![CDATA[Alice]]></nickname><desc><![CDATA[short clip]]></desc><mediaList><media><mediaType>4</mediaType></media></mediaList></finderFeed></appmsg></msg>`
	legacy51 := `<msg><appmsg><title>Chat History</title><type>51</type></appmsg></msg>`
	pat := `<msg><appmsg><title>I nudged "Bob"</title><type>62</type><appattach><totallen>0</totallen></appattach><patinfo><template>I nudged "${wxid_bob}"</template></patinfo></appmsg></msg>`
	for _, tc := range []struct {
		localType int64
		body      string
		want      string
	}{
		{34, "", "voice"},
		{3, "", "image"},
		{47, "", "sticker"},
		{43, "", "video"},
		{62, "", "file"},
		{6<<32 | 49, "", "file"},
		{49, "<msg><appmsg><title>report.pdf</title><type>6</type></appmsg></msg>", "file"},
		{49, "<msg><appmsg><type>5</type></appmsg></msg>", ""},
		{51<<32 | 49, short, "video"},
		{51<<32 | 49, legacy51, ""},
		{62<<32 | 49, pat, ""},
		{1, "", ""},
	} {
		if got := MediaType(tc.localType, tc.body); got != tc.want {
			t.Errorf("MediaType(%#x, %.30q) = %q; want %q", tc.localType, tc.body, got, tc.want)
		}
	}
	if _, ok := ParseFileInfo(pat); ok {
		t.Error("pat parsed as file")
	}
	if _, ok := ParseShortVideoFeedInfo(legacy51); ok {
		t.Error("legacy subtype 51 parsed as feed")
	}
}

func TestParseShortVideoFeedInfo(t *testing.T) {
	upgradeTitle := "\u4e0d\u652f\u6301\u5c55\u793a\u8be5\u5185\u5bb9\uff0c\u8bf7\u5347\u7ea7\u81f3\u6700\u65b0\u7248\u672c\u3002"
	info, ok := ParseShortVideoFeedInfo(`<msg><appmsg><title>` + upgradeTitle + `</title><type>51</type><finderFeed><feedType>4</feedType><title><![CDATA[Short Title]]></title><nickname><![CDATA[Alice]]></nickname><desc><![CDATA[short clip]]></desc><mediaList><media><mediaType>4</mediaType></media></mediaList></finderFeed></appmsg></msg>`)
	if !ok || info.Title != "Short Title" || info.Nickname != "Alice" || info.Description != "short clip" || !info.IsVideo() {
		t.Errorf("info = %+v, %v", info, ok)
	}
	// The upgrade placeholder is not a title.
	info, ok = ParseShortVideoFeedInfo(`<msg><appmsg><title>` + upgradeTitle + `</title><type>51</type><finderFeed><feedType>4</feedType><nickname>Alice</nickname><desc>short clip</desc><mediaList><media><mediaType>4</mediaType></media></mediaList></finderFeed></appmsg></msg>`)
	if !ok || info.Title != "" || info.Description != "short clip" {
		t.Errorf("placeholder info = %+v, %v", info, ok)
	}
}

func TestLocalTypeHelpers(t *testing.T) {
	if got := LocalTypeLow32(-1); got != 0xffff_ffff {
		t.Errorf("LocalTypeLow32(-1) = %#x", got)
	}
	if sub, ok := AppMessageSubtype(57<<32 | 49); !ok || sub != 57 {
		t.Errorf("AppMessageSubtype = %d, %v", sub, ok)
	}
	if _, ok := AppMessageSubtype(49); ok {
		t.Error("zero subtype reported")
	}
	if _, ok := AppMessageSubtype(57<<32 | 3); ok {
		t.Error("subtype of non-app message reported")
	}
}

func TestFormatFileSize(t *testing.T) {
	for in, want := range map[uint64]string{
		0:          "",
		512:        "512B",
		1023:       "1023B",
		1024:       "1KB",
		1536:       "2KB",
		1536000:    "1.5MB",
		1 << 20:    "1.0MB",
		3 << 30:    "3.0GB",
		1288490189: "1.2GB",
	} {
		if got := FormatFileSize(in); got != want {
			t.Errorf("FormatFileSize(%d) = %q; want %q", in, got, want)
		}
	}
}

func TestSanitizeFilename(t *testing.T) {
	for in, want := range map[string]string{
		"\u7fa4\u804a A/B:c-d_e.txt": "\u7fa4\u804a_A_B_c-d_e_txt",
		"\u216b\u00b2":               "\u216b\u00b2",
		"":                           "",
	} {
		if got := SanitizeFilename(in); got != want {
			t.Errorf("SanitizeFilename(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestParsePacked(t *testing.T) {
	v2, ok := ParsePackedV2(packedImage(imageMetaTestJPG))
	if !ok || v2.Field1 != 1 || v2.Image == nil {
		t.Fatalf("v2 = %+v, %v", v2, ok)
	}
	if *v2.Image != (ImageMeta{Height: 1080, Width: 1920, Filename: "test.jpg"}) || v2.Image.Display() != "[img:test.jpg]" {
		t.Errorf("image = %+v", *v2.Image)
	}

	v1, ok := ParsePackedV1([]byte{8, 1, 16, 0, 26, 7, 'p', 'i', 'c', '.', 'p', 'n', 'g'})
	if !ok || v1.Filename != "pic.png" {
		t.Errorf("v1 = %+v, %v", v1, ok)
	}

	v2, ok = ParsePackedV2(packedFile("report.pdf"))
	if !ok || v2.File == nil || v2.File.Identifier() != "report.pdf" {
		t.Errorf("file = %+v, %v", v2, ok)
	}

	video := []byte{8, 1, 34, 6, 32, 0xf0, 0x01, 40, 0x80, 0x02}
	v2, ok = ParsePackedV2(video)
	if !ok || v2.Video == nil || v2.Video.Display() != "[video 256x240]" {
		t.Errorf("video = %+v, %v", v2, ok)
	}

	for _, bad := range [][]byte{{}, {8}, {8, 0}, {0x1b}} {
		if _, ok := ParsePackedV2(bad); ok {
			t.Errorf("ParsePackedV2(%v) accepted", bad)
		}
	}

	// Field 9 (0x4a) -> nested field 1 (0x0a) holds the Rec subdirectory name.
	recPacked := append([]byte{0x08, 0x6a, 0x10, 0x0e, 0x4a, 0x12, 0x0a, 0x10}, []byte("dc35132fb20339e5")...)
	if got := ExtractRecordDir(recPacked); got != "dc35132fb20339e5" {
		t.Fatalf("ExtractRecordDir = %q, want dc35132fb20339e5", got)
	}
	for _, unsafeDir := range []string{"..", "../escape", "a/b", `a\b`, "C:bad"} {
		inner := append([]byte{0x0a, byte(len(unsafeDir))}, []byte(unsafeDir)...)
		raw := append([]byte{0x4a, byte(len(inner))}, inner...)
		if got := ExtractRecordDir(raw); got != "" {
			t.Errorf("ExtractRecordDir(%q) = %q, want rejected", unsafeDir, got)
		}
	}
}

func TestExtractForwardedImages(t *testing.T) {
	xml := `wxid_alice:
<msg><appmsg><title>Chat History</title><type>19</type><recorditem><![CDATA[<recordinfo><title>Chat History</title><datalist count="4">` +
		`<dataitem datatype="1" dataid="a"><sourcename>A</sourcename><datadesc>first</datadesc></dataitem>` +
		`<dataitem datatype="17" dataid="n"><sourcename>B</sourcename><recordxml><recordinfo><datalist count="1">` +
		`<dataitem datatype="2" dataid="nested0"><sourcename>C</sourcename><fullmd5>11112222333344445555666677778888</fullmd5><datasize>4096</datasize><thumbsize>512</thumbsize></dataitem>` +
		`</datalist></recordinfo></recordxml></dataitem>` +
		`<dataitem datatype="2" dataid="item2"><sourcename>A</sourcename><fullmd5>2371d5af5952ac8a4804ef7192ec0e1d</fullmd5><thumbfullmd5>99999999999999999999999999999999</thumbfullmd5><datasize>98257</datasize><thumbsize>4223</thumbsize></dataitem>` +
		`<dataitem datatype="2" dataid="thumbonly"><sourcename>B</sourcename><thumbfullmd5>aaaabbbbccccddddeeeeffff22223333</thumbfullmd5><thumbsize>1024</thumbsize></dataitem>` +
		`</datalist></recordinfo>]]></recorditem></appmsg></msg>`

	got := ExtractForwardedImages(19<<32|49, xml)
	want := []ForwardedImage{
		{ID: "11112222333344445555666677778888", FullMD5: "11112222333344445555666677778888", DataID: "nested0", Slot: "1_0", DataSize: 4096, ThumbSize: 512},
		{ID: "2371d5af5952ac8a4804ef7192ec0e1d", FullMD5: "2371d5af5952ac8a4804ef7192ec0e1d", ThumbFullMD5: "99999999999999999999999999999999", DataID: "item2", Slot: "2", DataSize: 98257, ThumbSize: 4223},
		{ID: "aaaabbbbccccddddeeeeffff22223333", ThumbFullMD5: "aaaabbbbccccddddeeeeffff22223333", DataID: "thumbonly", Slot: "3", DataSize: 0, ThumbSize: 1024},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("item %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestExtractAndDecodeForwardedVideos(t *testing.T) {
	const (
		vid4Full   = "aaaa1111bbbb2222cccc3333dddd4444"
		vid4Thumb  = "eeee5555ffff66660000777711118888"
		vid15Full  = "12121212343434345656565678787878"
		vid15Thumb = "90909090ababababcbcbcbcbdfdfdfdf"
	)
	xml := `wxid_alice:
<msg><appmsg><title>Chat History</title><type>19</type><recorditem><![CDATA[<recordinfo><title>Chat History</title><datalist count="4">` +
		`<dataitem datatype="4" dataid="v0"><sourcename>A</sourcename><sourcetime>2026-04-10 10:00</sourcetime><fullmd5>` + vid4Full + `</fullmd5><thumbfullmd5>` + vid4Thumb + `</thumbfullmd5><datasize>204800</datasize><thumbsize>8192</thumbsize><datafmt>mp4</datafmt><duration>75</duration></dataitem>` +
		`<dataitem datatype="17" dataid="n"><sourcename>B</sourcename><sourcetime>2026-04-10 10:01</sourcetime><recordxml><recordinfo><title>Nested</title><datalist count="1">` +
		`<dataitem datatype="15" dataid="v15"><sourcename>C</sourcename><sourcetime>2026-04-10 09:30</sourcetime><datadesc>demo clip</datadesc><fullmd5>` + vid15Full + `</fullmd5><thumbfullmd5>` + vid15Thumb + `</thumbfullmd5><datasize>65536</datasize><thumbsize>4096</thumbsize><datafmt>.MP4</datafmt><duration>9</duration></dataitem>` +
		`</datalist></recordinfo></recordxml></dataitem>` +
		`<dataitem datatype="4" dataid="legacy"><sourcename>A</sourcename><sourcetime>2026-04-10 10:02</sourcetime></dataitem>` +
		`<dataitem datatype="4"><sourcename>A</sourcename><sourcetime>2026-04-10 10:03</sourcetime></dataitem>` +
		`</datalist></recordinfo>]]></recorditem></appmsg></msg>`

	got := ExtractForwardedVideos(19<<32|49, xml)
	want := []ForwardedVideo{
		{
			DataType:     4,
			Slot:         "0",
			FullMD5:      vid4Full,
			ThumbFullMD5: vid4Thumb,
			DataID:       "v0",
			DataSize:     204800,
			ThumbSize:    8192,
			DataFmt:      "mp4",
			Duration:     75,
		},
		{
			DataType:     15,
			Slot:         "1_0",
			FullMD5:      vid15Full,
			ThumbFullMD5: vid15Thumb,
			DataID:       "v15",
			DataSize:     65536,
			ThumbSize:    4096,
			DataFmt:      "mp4",
			Duration:     9,
			Title:        "demo clip",
		},
		{
			DataType: 4,
			Slot:     "2",
			DataID:   "legacy",
		},
		{
			DataType: 4,
			Slot:     "3",
		},
	}
	if len(got) != len(want) {
		t.Fatalf("ExtractForwardedVideos got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("video[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}

	msg := decode(19<<32|49, xml, "", nil)
	for _, sub := range []string{
		"[video 1m15s " + vid4Full + " cover:" + vid4Thumb + "]",
		"[video 0m09s " + vid15Full + " cover:" + vid15Thumb + "] demo clip",
		"[video legacy]",
		"[video]",
	} {
		if !strings.Contains(msg.Content, sub) {
			t.Errorf("decoded content missing %q:\n%s", sub, msg.Content)
		}
	}
}

func TestUnifiedAttachmentIRMatrix(t *testing.T) {
	const (
		upperImgID     = "ABCDEF0123456789ABCDEF0123456789"
		lowerImgID     = "abcdef0123456789abcdef0123456789"
		upperStickerID = "FEDCBA9876543210FEDCBA9876543210"
		lowerStickerID = "fedcba9876543210fedcba9876543210"
		voiceMD5       = "0102030405060708090a0b0c0d0e0f10"
	)

	// 1. Forwarded record carrying uppercase image MD5, sticker (datatype 37), and voice (datatype 3),
	// wrapped in a non-standard outer subtype (99<<32 | 49) to verify subtype-agnostic extraction.
	fwdXML := `<msg><appmsg><title>Full Matrix</title><type>19</type><recorditem><![CDATA[<recordinfo><title>Full Matrix</title><datalist count="3">` +
		`<dataitem datatype="2" dataid="i0"><sourcename>A</sourcename><fullmd5>` + upperImgID + `</fullmd5><datasize>4096</datasize></dataitem>` +
		`<dataitem datatype="37" dataid="st0"><sourcename>B</sourcename><fullmd5>` + upperStickerID + `</fullmd5><aeskey>00112233445566778899aabbccddeeff</aeskey><datasize>2048</datasize></dataitem>` +
		`<dataitem datatype="3" dataid="vc0"><sourcename>C</sourcename><fullmd5>` + voiceMD5 + `</fullmd5><duration>4200</duration><datasize>1024</datasize><datafmt>silk</datafmt></dataitem>` +
		`</datalist></recordinfo>]]></recorditem></appmsg></msg>`

	localType := int64(99)<<32 | 49
	atts := ExtractAttachments(Raw{LocalType: localType, Body: fwdXML})
	if len(atts) != 3 {
		t.Fatalf("ExtractAttachments count = %d, want 3: %+v", len(atts), atts)
	}
	if atts[0].Kind != AttachmentImage || atts[0].ID != lowerImgID {
		t.Errorf("image attachment = %+v, want normalized lowercase id %s", atts[0], lowerImgID)
	}
	if atts[1].Kind != AttachmentSticker || atts[1].ID != lowerStickerID || atts[1].Sticker.AESKey != "00112233445566778899aabbccddeeff" {
		t.Errorf("sticker attachment = %+v", atts[1])
	}
	if atts[2].Kind != AttachmentVoice || atts[2].Duration != 4 || atts[2].FullMD5 != voiceMD5 {
		t.Errorf("voice attachment = %+v, want 4s duration and md5 %s", atts[2], voiceMD5)
	}

	for _, kind := range []string{"image", "sticker", "voice"} {
		if !HasMediaType(localType, fwdXML, kind) {
			t.Errorf("HasMediaType(%q) = false, want true", kind)
		}
	}

	decoded := decode(localType, fwdXML, "", nil)
	for _, wantSub := range []string{
		"[img:" + lowerImgID + "]",
		"[sticker:" + lowerStickerID + "]",
		"[voice 4s " + voiceMD5 + "]",
	} {
		if !strings.Contains(decoded.Content, wantSub) {
			t.Errorf("decoded forwarded record missing %q:\n%s", wantSub, decoded.Content)
		}
	}

	// 2. Top-level rows with non-zero high-32-bit flags still classify and normalize IDs identically.
	hiImgType := int64(7)<<32 | 3
	imgXML := `<msg><img aeskey="` + upperImgID + `" rawlength="8192"/></msg>`
	if !HasMediaType(hiImgType, imgXML, "image") {
		t.Errorf("HasMediaType on high-32-bit image = false")
	}
	topDecoded := decode(hiImgType, imgXML, "", nil)
	if topDecoded.Content != "[img:"+lowerImgID+"]" {
		t.Errorf("top-level uppercase image decoded to %q, want [img:%s]", topDecoded.Content, lowerImgID)
	}
}

func TestXMLQuotedAnglesCDATAAndNestedTagIsolation(t *testing.T) {
	// 1. FindXMLElement skips `>` and `/>` inside quoted attributes.
	withQuotedAngles := `<datalist><dataitem note="a>b" trail="x/>" datatype="2" dataid="q0"><fullmd5>0123456789abcdef0123456789abcdef</fullmd5></dataitem></datalist>`
	e, ok := FindXMLElement(withQuotedAngles, "dataitem")
	if !ok || !strings.Contains(e.Body(withQuotedAngles), "<fullmd5>") {
		t.Fatalf("FindXMLElement failed on quoted > and />: ok=%v body=%q", ok, e.Body(withQuotedAngles))
	}

	// 2. CDATA-wrapped <recorditem> does NOT double-entity-decode inner user text
	//    (`&lt;/datadesc&gt;` and `&lt;patinfo&gt;` stay text, and <recorditem> before
	//    outer <title> does not let inner <recordinfo><title> shadow outer <title>).
	fwd := `<msg><appmsg><type><![CDATA[19]]></type><recorditem><![CDATA[<recordinfo><title>Inner Title</title><datalist count="2">` +
		`<dataitem datatype="1" dataid="t0"><sourcename>Alice</sourcename><datadesc>literal &lt;/datadesc&gt; and &lt;patinfo&gt; tag</datadesc></dataitem>` +
		`<dataitem datatype="2" note="x/>" dataid="t1"><sourcename>Bob</sourcename><fullmd5>11112222333344445555666677778888</fullmd5></dataitem>` +
		`</datalist></recordinfo>]]></recorditem><title><![CDATA[Outer Bundle]]></title></appmsg></msg>`

	decoded := decode(19<<32|49, fwd, "Alice", nil)
	for _, want := range []string{
		"[chat history] Outer Bundle (2 items)",
		"literal </datadesc> and <patinfo> tag",
		"[img:11112222333344445555666677778888]",
	} {
		if !strings.Contains(decoded.Content, want) {
			t.Errorf("decoded forwarded record missing %q:\n%s", want, decoded.Content)
		}
	}
	if atts := ExtractAttachments(Raw{LocalType: 19<<32 | 49, Body: fwd}); len(atts) != 1 || atts[0].ID != "11112222333344445555666677778888" {
		t.Fatalf("ExtractAttachments on CDATA record = %+v", atts)
	}

	// 3. CDATA-wrapped subtype-6 file and subtype-36 mini program, plus quote reply
	//    (`<type>57</type>`) quoting a short-video `<type>51</type><finderFeed>` card.
	cdataFile := `<msg><appmsg><title><![CDATA[archive.tar.gz]]></title><type><![CDATA[6]]></type><appattach><totallen><![CDATA[1024]]></totallen><fileext><![CDATA[tar.gz]]></fileext></appattach></appmsg></msg>`
	if fa, ok := ParseFileAttachment(49, cdataFile, nil); !ok || fa.Title != "archive.tar.gz" || fa.TotalLen != 1024 || fa.Ext != "tar.gz" {
		t.Fatalf("ParseFileAttachment on CDATA file = %+v, %v", fa, ok)
	}
	if got := decode(49, cdataFile, "Alice", nil).Content; got != "[file] archive.tar.gz (1KB)" {
		t.Errorf("decode CDATA file = %q", got)
	}

	sub36 := `<msg><appmsg><title><![CDATA[ Shop Page ]]></title><type>36</type><appname><![CDATA[Mall]]></appname><pagepath><![CDATA[/items/1]]></pagepath></appmsg></msg>`
	if got := decode(36<<32|49, sub36, "Alice", nil).Content; !strings.Contains(got, "[mini program] Shop Page - Mall") {
		t.Errorf("decode subtype-36 mini program = %q", got)
	}

	quoteWithFinder := `<msg><appmsg><type>57</type><refermsg><type>49</type><displayname>Bob</displayname><content><![CDATA[<msg><appmsg><title>Inner Clip</title><type>51</type><finderFeed><mediaList><media><mediaType>4</mediaType></media></mediaList></finderFeed></appmsg></msg>]]></content></refermsg><title><![CDATA[My reply]]></title></appmsg></msg>`
	if HasMediaType(57<<32|49, quoteWithFinder, "video") {
		t.Errorf("quote reply quoting finderFeed falsely matched --has video")
	}
	if got := decode(57<<32|49, quoteWithFinder, "Alice", nil).Content; !strings.Contains(got, "My reply") {
		t.Errorf("quote reply with trailing <title> decoded to %q", got)
	}
}
