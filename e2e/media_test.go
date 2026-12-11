package e2e

import (
	"bytes"
	"crypto/aes"
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/thezzisu/tg/v2/internal/keys"
	"github.com/thezzisu/tg/v2/internal/media"
	"github.com/thezzisu/tg/v2/internal/paths"
)

const videoID = "aaaabbbbccccddddeeeeffff00001111"

var (
	jpegBytes = append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, []byte(strings.Repeat("j", 2044))...)
	pngBytes  = append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}, []byte(strings.Repeat("p", 92))...)
)

// mediaCache lays out the desktop app's local media cache under e.Home: the
// alice image in original and standard sizes, the group image as a thumbnail
// only, a video cover, and an undecodable file.
func mediaCache(t *testing.T, e *Env) string {
	t.Helper()
	base := filepath.Join(paths.DocumentsAccountFilesDir(e.Home), accountDir)
	chatDir := func(username string) string {
		sum := md5.Sum([]byte(username))
		return filepath.Join(base, "msg", "attach", hex.EncodeToString(sum[:]))
	}
	files := map[string][]byte{
		filepath.Join(chatDir(alice), "2024-06", "Img", imageID+"_h.dat"):               jpegBytes,
		filepath.Join(chatDir(alice), "2024-05", "Img", imageID+".dat"):                 jpegBytes[:100],
		filepath.Join(chatDir(alice), "2024-06", "Img", strings.Repeat("1", 32)+".dat"): []byte("not an image"),
		filepath.Join(chatDir(team), "2024-06", "Img", groupImage+"_t.dat"):             pngBytes,
		filepath.Join(base, "msg", "video", "2024-06", videoID+".jpg"):                  jpegBytes[:300],
	}
	for path, data := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return base
}

func TestMedia(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	mediaCache(t, e)
	out := filepath.Join(e.Tmp, "out")

	// The original copy wins over the standard one; the whole tag is accepted.
	r := e.run(t, fixtureArgs("media", "Ally", "[img:"+imageID+"]", videoID, "--output", out)...).mustSucceed(t)
	want := imageID + "  original  2KB  " + filepath.Join(out, imageID+".jpg") + "\n" +
		videoID + "  large video cover  300B  " + filepath.Join(out, videoID+".jpg") + "\n"
	if r.Stdout != want {
		t.Errorf("stdout:\n%s\nwant:\n%s", r.Stdout, want)
	}
	assertFile(t, filepath.Join(out, imageID+".jpg"), jpegBytes, 0o600)
	assertMode(t, out, 0o700)

	// Only a thumbnail: saved, with a hint to download the full image.
	r = e.run(t, fixtureArgs("media", "team@chatroom", groupImage)...).mustSucceed(t)
	defaultDir := filepath.Join(e.Tmp, "tg-media")
	r.stdoutHas(t, groupImage+"  thumbnail  100B  "+filepath.Join(defaultDir, groupImage+".png")+"\n",
		"only the thumbnail is cached")
	assertFile(t, filepath.Join(defaultDir, groupImage+".png"), pngBytes, 0o600)
}

func TestMediaUnavailable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	mediaCache(t, e)
	out := filepath.Join(e.Tmp, "out")
	missing := strings.Repeat("f", 32)
	junk := strings.Repeat("1", 32)

	// Every id is attempted; the run fails if any could not be saved. Cache
	// directories are per chat, so another chat's image is not found.
	r := e.run(t, fixtureArgs("media", "wxid_alice", missing, imageID, junk, groupImage, "--output", out)...)
	r.mustFail(t, 1, "3 of 4 media ids could not be saved")
	r.stdoutHas(t,
		missing+"  unavailable: not in the local cache (never downloaded, or cleared)\n",
		imageID+"  original  2KB  ",
		junk+"  unavailable: unsupported image format",
		groupImage+"  unavailable: not in the local cache")
	if _, err := os.Stat(filepath.Join(out, imageID+".jpg")); err != nil {
		t.Error(err)
	}
}

func TestMediaErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	// Ids are validated before any database is opened.
	r := e.run(t, "media", "wxid_alice", "../../etc/passwd", "--db-dir", "/nonexistent", "--state-db", "/nonexistent")
	r.mustFail(t, 1, "'../../etc/passwd' is not a media id")
	e.run(t, fixtureArgs("media", "wxid_alice", strings.ToUpper(imageID))...).mustFail(t, 1, "is not a media id")
	e.run(t, fixtureArgs("media", "wxid_alice")...).mustFail(t, 2)

	// No cache at all under HOME.
	r = e.run(t, fixtureArgs("media", "wxid_alice", imageID)...)
	r.mustFail(t, 1, "Local media cache not found")
}

// assertFile checks content, and the permission bits unless mode is 0.
func assertFile(t *testing.T, path string, want []byte, mode os.FileMode) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
		return
	}
	if string(got) != string(want) {
		t.Errorf("%s: content differs (%d bytes, want %d)", path, len(got), len(want))
	}
	if mode != 0 {
		assertMode(t, path, mode)
	}
}

func assertMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Error(err)
		return
	}
	if info.Mode().Perm() != mode {
		t.Errorf("%s: mode %o, want %o", path, info.Mode().Perm(), mode)
	}
}

func packedRecord(dir string) []byte {
	return cat(pbVarint(1, 106), pbVarint(2, 14), pbBytes(9, pbBytes(1, []byte(dir))))
}

func v2EncryptForTest(code uint64, accountID string, plain []byte) []byte {
	k := media.KeysFor(code, accountID)
	aesLen := min(len(plain), 1024)
	head := plain[:aesLen]
	rest := plain[aesLen:]
	pad := aes.BlockSize - len(head)%aes.BlockSize
	enc := append(slices.Clone(head), bytes.Repeat([]byte{byte(pad)}, pad)...)
	block, err := aes.NewCipher(k.AES[:])
	if err != nil {
		panic(err)
	}
	for i := 0; i < len(enc); i += aes.BlockSize {
		block.Encrypt(enc[i:i+aes.BlockSize], enc[i:i+aes.BlockSize])
	}
	v2Magic := []byte{0x07, 0x08, 0x56, 0x32, 0x08, 0x07}
	out := slices.Clone(v2Magic)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(head)))
	out = binary.LittleEndian.AppendUint32(out, uint32(len(rest)))
	out = append(out, 1)
	out = append(out, enc...)
	for _, b := range rest {
		out = append(out, b^k.XOR)
	}
	return out
}

func buildCustomAccountStore(t *testing.T, rootDir, acctFolder, chatUser, chatDisplay string, messages []msg) (dbDir, stateDB string) {
	t.Helper()
	dbDir = filepath.Join(rootDir, acctFolder, "db_storage")
	b := &fixtureBuilder{dbDir: dbDir, keys: keys.KeyMap{}}
	lastAt := ts("2026-04-15 10:00:00")
	if len(messages) > 0 {
		lastAt = messages[len(messages)-1].at
	}
	acctID := paths.AccountID(filepath.Join(rootDir, acctFolder))
	if acctID == "" {
		acctID = ownerID
	}
	if err := b.create("contact/contact.db", func(d *db) {
		d.exec(`CREATE TABLE contact(
			id INTEGER PRIMARY KEY, username TEXT, local_type INTEGER, alias TEXT,
			encrypt_username TEXT, flag INTEGER, delete_flag INTEGER, verify_flag INTEGER,
			remark TEXT, remark_quan_pin TEXT, remark_pin_yin_initial TEXT, nick_name TEXT,
			pin_yin_initial TEXT, quan_pin TEXT, big_head_url TEXT, small_head_url TEXT,
			head_img_md5 TEXT, chat_room_notify INTEGER, is_in_chat_room INTEGER,
			description TEXT, extra_buffer BLOB, chat_room_type INTEGER)`)
		d.exec(`INSERT INTO contact(id, username, local_type, alias, flag, delete_flag, verify_flag, remark, nick_name)
			VALUES (1, ?, 1, '', 3, 0, 0, '', ?)`, chatUser, chatDisplay)
		d.exec(`INSERT INTO contact(id, username, local_type, alias, flag, delete_flag, verify_flag, remark, nick_name)
			VALUES (2, ?, 1, '', 1, 0, 0, '', 'Self')`, acctID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.create("session/session.db", func(d *db) {
		d.exec(`CREATE TABLE SessionTable(username TEXT PRIMARY KEY, type INTEGER, unread_count INTEGER,
			summary TEXT, status INTEGER, last_timestamp INTEGER, sort_timestamp INTEGER)`)
		d.exec(`INSERT INTO SessionTable(username, type, unread_count, summary, status, last_timestamp, sort_timestamp)
			VALUES (?, 0, 0, '', 0, ?, ?)`, chatUser, lastAt, lastAt)
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.create("message/message_0.db", func(d *db) {
		ids := createShard(d, []string{chatUser, acctID})
		insertMessages(d, ids, chatUser, messages)
	}); err != nil {
		t.Fatal(err)
	}
	stateDB = filepath.Join(rootDir, acctFolder+"-state.db")
	if err := writeStateDB(stateDB, dbDir, b.keys); err != nil {
		t.Fatal(err)
	}
	return dbDir, stateDB
}

func TestForwardedRecordMediaQueryAndExport(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	const (
		acctID      = "wxid_fwdowner"
		acctFolder  = acctID + "_c3d4"
		chatUser    = "wxid_peer"
		recDirName  = "dc35132fb20339e5"
		nestedImgID = "11112222333344445555666677778888"
		kvCode      = uint64(1020215821)
	)

	mainJPEG := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x5a}, 98257-4)...)
	mainSum := md5.Sum(mainJPEG)
	mainImgID := hex.EncodeToString(mainSum[:])
	thumbJPEG := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x3c}, 4223-4)...)
	thumbSum := md5.Sum(thumbJPEG)
	thumbImgID := hex.EncodeToString(thumbSum[:])
	pdfBytes := []byte("%PDF-1.7 forwarded spec doc\n")
	pdfSum := md5.Sum(pdfBytes)
	fileMD5 := hex.EncodeToString(pdfSum[:])

	recordXML := `<msg><appmsg><title>Project Chat History</title><type>19</type><recorditem><![CDATA[<recordinfo><title>Project Chat History</title><datalist count="4">` +
		`<dataitem datatype="1" dataid="d0"><sourcename>Peer</sourcename><sourcetime>2026-04-10 09:00</sourcetime><datadesc>intro note</datadesc></dataitem>` +
		`<dataitem datatype="8" dataid="d1"><sourcename>Peer</sourcename><sourcetime>2026-04-10 09:01</sourcetime><datatitle>spec.pdf</datatitle><datafmt>pdf</datafmt><fullmd5>` + fileMD5 + `</fullmd5><datasize>28</datasize></dataitem>` +
		`<dataitem datatype="2" dataid="d2"><sourcename>Peer</sourcename><sourcetime>2026-04-10 09:02</sourcetime><fullmd5>` + mainImgID + `</fullmd5><thumbfullmd5>` + thumbImgID + `</thumbfullmd5><datasize>98257</datasize><thumbsize>4223</thumbsize></dataitem>` +
		`<dataitem datatype="17" dataid="d3"><sourcename>Peer</sourcename><sourcetime>2026-04-10 09:03</sourcetime><recordxml><recordinfo><title>Nested History</title><datalist count="1">` +
		`<dataitem datatype="2" dataid="n0"><sourcename>Carol</sourcename><sourcetime>2026-04-09 18:00</sourcetime><fullmd5>` + nestedImgID + `</fullmd5><thumbfullmd5>` + thumbImgID + `</thumbfullmd5><thumbsize>4223</thumbsize></dataitem>` +
		`</datalist></recordinfo></recordxml></dataitem>` +
		`</datalist></recordinfo>]]></recorditem></appmsg></msg>`

	accountParent := paths.DocumentsAccountFilesDir(e.Home)
	dbDir, stateDB := buildCustomAccountStore(t, accountParent, acctFolder, chatUser, "Peer", []msg{
		{1, 19<<32 | 49, ts("2026-04-10 09:05:00"), chatUser, recordXML, nil, packedRecord(recDirName)},
	})

	// Query --has image and --has file must match the outer forwarded message
	// once purely from message metadata, even BEFORE any local media cache exists!
	for _, kind := range []string{"image", "file"} {
		q := e.run(t, "query", "--session", chatUser, "--has", kind, "--format", "json", "--fields", "timestamp",
			"--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
		if rows := strings.Count(q.Stdout, "\n"); rows != 1 {
			t.Fatalf("query --has %s without cache returned %d rows, want 1:\n%s", kind, rows, q.Stdout)
		}
	}

	// Lay out V2-encrypted Rec/<recDirName>/Img/{2, 2_t, 3_0_t} and F/1/spec.pdf.
	accountBase := filepath.Join(accountParent, acctFolder)
	kvDir := filepath.Join(accountBase, "net", "kvcomm")
	if runtime.GOOS != "windows" {
		kvDirs := paths.KVCommCandidateDirsForAccount(e.Home, accountBase)
		if len(kvDirs) == 0 {
			t.Fatal("no kvcomm candidate dirs")
		}
		kvDir = kvDirs[0]
	}
	if err := os.MkdirAll(kvDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kvDir, fmt.Sprintf("key_%d_0_1_1700000000_1_3600_input.statistic", kvCode)), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	sum := md5.Sum([]byte(chatUser))
	recBase := filepath.Join(accountBase, "msg", "attach", hex.EncodeToString(sum[:]), "2026-04", "Rec", recDirName)
	for path, data := range map[string][]byte{
		filepath.Join(recBase, "Img", "2"):           v2EncryptForTest(kvCode, acctID, mainJPEG),
		filepath.Join(recBase, "Img", "2_t"):         v2EncryptForTest(kvCode, acctID, thumbJPEG),
		filepath.Join(recBase, "Img", "3_0_t"):       v2EncryptForTest(kvCode, acctID, thumbJPEG),
		filepath.Join(recBase, "F", "1", "spec.pdf"): pdfBytes,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 1. `tg media` prefers main image `2` over `2_t`, and falls back to `3_0_t` with `thumbnail`.
	mediaOut := filepath.Join(e.Tmp, "fwd-media")
	mr := e.run(t, "media", chatUser, mainImgID, nestedImgID, "--output", mediaOut, "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	mr.stdoutHas(t,
		mainImgID+"  original  96KB  "+filepath.Join(mediaOut, mainImgID+".jpg")+"\n",
		nestedImgID+"  thumbnail  4KB  "+filepath.Join(mediaOut, nestedImgID+".jpg")+"\n",
		"only the thumbnail is cached")
	assertFile(t, filepath.Join(mediaOut, mainImgID+".jpg"), mainJPEG, 0o600)
	assertFile(t, filepath.Join(mediaOut, nestedImgID+".jpg"), thumbJPEG, 0o600)

	// 2. `tg export --json` exports both embedded images (named by [img:<id>]) and the embedded PDF.
	archiveOut := filepath.Join(e.Tmp, "fwd-archive")
	er := e.run(t, "export", chatUser, "--output", archiveOut, "--json", "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	txt, err := os.ReadFile(filepath.Join(archiveOut, "chat.txt"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"[img:" + mainImgID + "]", "[img:" + nestedImgID + "]", "[file] spec.pdf"} {
		if !strings.Contains(string(txt), tag) {
			t.Errorf("chat.txt missing %q:\n%s", tag, txt)
		}
	}
	assertFile(t, filepath.Join(archiveOut, "media", mainImgID+".jpg"), mainJPEG, 0)
	assertFile(t, filepath.Join(archiveOut, "media", nestedImgID+".jpg"), thumbJPEG, 0)
	assertFile(t, filepath.Join(archiveOut, "media", chatUser+"_File_49_0003.pdf"), pdfBytes, 0)

	var exportDoc struct {
		Success bool `json:"success"`
		Data    struct {
			Status      string           `json:"status"`
			MediaStatus string           `json:"media_status"`
			MediaCount  int              `json:"media_count"`
			Media       []map[string]any `json:"media"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(er.Stdout), &exportDoc); err != nil {
		t.Fatalf("export --json: %v\n%s", err, er.Stdout)
	}
	if !exportDoc.Success || exportDoc.Data.Status != "complete" || exportDoc.Data.MediaStatus != "complete" || exportDoc.Data.MediaCount != 3 {
		t.Fatalf("unexpected export --json summary: %+v\nraw: %s", exportDoc, er.Stdout)
	}
}

func TestFileDisambiguationAndExtensionMismatch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	const (
		acctFolder = "wxid_fileowner_1111"
		chatUser   = "wxid_colleague"
	)
	pdf16 := []byte("%PDF-1.4 short\n!")
	pdf112 := append([]byte("%PDF-1.7 "), bytes.Repeat([]byte("long-body-"), 10)...)
	pdf112 = append(pdf112, '!', '\n', '%') // 9 + 100 + 3 = 112 bytes
	if len(pdf16) != 16 || len(pdf112) != 112 {
		t.Fatalf("bad test fixture lengths: %d, %d", len(pdf16), len(pdf112))
	}

	fileMsg := func(title, ext string, totalLen int) string {
		return fmt.Sprintf(`<?xml version="1.0"?><msg><appmsg><title>%s</title><type>6</type><appattach><totallen>%d</totallen><fileext>%s</fileext></appattach></appmsg></msg>`,
			title, totalLen, ext)
	}
	accountParent := paths.DocumentsAccountFilesDir(e.Home)
	dbDir, stateDB := buildCustomAccountStore(t, accountParent, acctFolder, chatUser, "Colleague", []msg{
		{1, fileAppType, ts("2026-03-10 09:00:00"), chatUser, fileMsg("report.pdf", "pdf", 16), nil, nil},
		{2, fileAppType, ts("2026-04-10 09:00:00"), chatUser, fileMsg("report.pdf", "pdf", 112), nil, nil},
		{3, fileAppType, ts("2026-04-11 09:00:00"), chatUser, fileMsg("proposal.pdf", "pdf", 24), nil, nil},
		{4, fileAppType, ts("2026-04-12 09:00:00"), chatUser, fileMsg("twin.pdf", "pdf", 20), nil, nil},
	})

	fileBase := filepath.Join(accountParent, acctFolder, "msg", "file")
	for path, data := range map[string][]byte{
		filepath.Join(fileBase, "2026-03", "report.pdf"):    pdf16,
		filepath.Join(fileBase, "2026-04", "report.pdf"):    pdf112,
		filepath.Join(fileBase, "2026-04", "proposal.docx"): bytes.Repeat([]byte("w"), 24),
		filepath.Join(fileBase, "2026-04", "twin.pdf"):      []byte("0123456789abcdefghij"),
		filepath.Join(fileBase, "2026-04", "twin(1).pdf"):   []byte("ABCDEFGHIJ0123456789"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	archiveOut := filepath.Join(e.Tmp, "files-archive")
	er := e.run(t, "export", chatUser, "--output", archiveOut, "--json", "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	if !strings.Contains(er.Stderr, "ambiguous") {
		t.Errorf("expected stderr warning for ambiguous twin.pdf, got:\n%s", er.Stderr)
	}
	assertFile(t, filepath.Join(archiveOut, "media", chatUser+"_File_49_0001.pdf"), pdf16, 0)
	assertFile(t, filepath.Join(archiveOut, "media", chatUser+"_File_49_0002.pdf"), pdf112, 0)
	assertDirNames(t, filepath.Join(archiveOut, "media"), chatUser+"_File_49_0001.pdf", chatUser+"_File_49_0002.pdf")

	var doc struct {
		Success bool `json:"success"`
		Data    struct {
			Status           string `json:"status"`
			MediaStatus      string `json:"media_status"`
			MediaCount       int    `json:"media_count"`
			MediaTotal       int    `json:"media_total"`
			MediaUnavailable int    `json:"media_unavailable"`
			Media            []struct {
				Status       string `json:"status"`
				Category     string `json:"category"`
				MessageIndex int    `json:"message_index"`
				OriginalName string `json:"original_name"`
				Name         string `json:"name"`
				Error        string `json:"error"`
			} `json:"media"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(er.Stdout), &doc); err != nil {
		t.Fatalf("export --json: %v\n%s", err, er.Stdout)
	}
	if doc.Data.Status != "partial" || doc.Data.MediaStatus != "partial" ||
		doc.Data.MediaCount != 2 || doc.Data.MediaTotal != 4 || doc.Data.MediaUnavailable != 2 {
		t.Fatalf("unexpected manifest counts: %+v", doc.Data)
	}
	wantStatuses := []string{"exported", "exported", "missing", "ambiguous"}
	wantNames := []string{"report.pdf", "report.pdf", "proposal.pdf", "twin.pdf"}
	for i := range wantStatuses {
		got := doc.Data.Media[i]
		if got.Status != wantStatuses[i] || got.OriginalName != wantNames[i] || got.MessageIndex != i {
			t.Errorf("manifest[%d] = %+v, want status=%s orig=%s msg=%d", i, got, wantStatuses[i], wantNames[i], i)
		}
	}
}

func TestMultiAccountMediaIsolation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	accountParent := paths.DocumentsAccountFilesDir(e.Home)
	const sharedPicID = "aaaa1111bbbb2222cccc3333dddd4444"
	imgMsg := []msg{
		{1, 3, ts("2026-04-01 10:00:00"), alice, `<msg><img aeskey="k"/></msg>`, nil, packedImage(sharedPicID)},
	}
	_, _ = buildCustomAccountStore(t, accountParent, "wxid_accta_1111", alice, "Alice", imgMsg)
	dbDirB, stateB := buildCustomAccountStore(t, accountParent, "wxid_acctb_2222", alice, "Alice B", imgMsg)

	// Populate media cache ONLY for Account A; Account B has no media directory.
	sum := md5.Sum([]byte(alice))
	picA := filepath.Join(accountParent, "wxid_accta_1111", "msg", "attach", hex.EncodeToString(sum[:]), "2026-04", "Img", sharedPicID+".dat")
	if err := os.MkdirAll(filepath.Dir(picA), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(picA, jpegBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// With --db-dir pointing to Account B, neither `tg media` nor `tg export` may touch Account A's cache.
	e.run(t, "media", alice, sharedPicID, "--db-dir", dbDirB, "--state-db", stateB).
		mustFail(t, 1, "Local media cache not found")

	outB := filepath.Join(e.Tmp, "export-b-nocache")
	er := e.run(t, "export", alice, "--output", outB, "--json", "--db-dir", dbDirB, "--state-db", stateB).mustSucceed(t)
	if _, err := os.Stat(filepath.Join(outB, "media")); !os.IsNotExist(err) {
		t.Fatalf("Account B export without cache created media dir: %v", err)
	}
	er.stdoutHas(t, `"media_count":0`, `"media_status":"failed"`, `"status":"partial"`)

	// Now create Account B's own cache with PNG bytes (distinct from Account A's JPEG).
	picB := filepath.Join(accountParent, "wxid_acctb_2222", "msg", "attach", hex.EncodeToString(sum[:]), "2026-04", "Img", sharedPicID+".dat")
	if err := os.MkdirAll(filepath.Dir(picB), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(picB, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	mediaOutB := filepath.Join(e.Tmp, "media-b")
	e.run(t, "media", alice, sharedPicID, "--output", mediaOutB, "--db-dir", dbDirB, "--state-db", stateB).mustSucceed(t)
	assertFile(t, filepath.Join(mediaOutB, sharedPicID+".png"), pngBytes, 0o600)

	outBWithCache := filepath.Join(e.Tmp, "export-b-withcache")
	e.run(t, "export", alice, "--output", outBWithCache, "--db-dir", dbDirB, "--state-db", stateB).mustSucceed(t)
	assertFile(t, filepath.Join(outBWithCache, "media", sharedPicID+".png"), pngBytes, 0)
}

func TestExportOutputReuseCleansStaleMediaAndPreservesUserFiles(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	mediaCache(t, e)
	e.Extra = []string{"TG_VOICE_DECODER=/nonexistent/e2e/voice-decoder"}

	sharedOut := filepath.Join(e.Tmp, "reused-archive")
	e.run(t, fixtureArgs("export", "wxid_alice", "--output", sharedOut)...).mustSucceed(t)
	if _, err := os.Stat(filepath.Join(sharedOut, "media", imageID+".jpg")); err != nil {
		t.Fatalf("first export missing expected image: %v", err)
	}
	userNote := filepath.Join(sharedOut, "my-notes.txt")
	if err := os.WriteFile(userNote, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Second export into the same directory for wxid_bob (0 attachments).
	er := e.run(t, fixtureArgs("export", "wxid_bob", "--output", sharedOut, "--json")...).mustSucceed(t)
	er.stdoutHas(t, `"media_count":0`, `"media_status":"none"`, `"status":"complete"`)
	if _, err := os.Stat(filepath.Join(sharedOut, "media")); !os.IsNotExist(err) {
		t.Fatalf("stale media/ directory survived output directory reuse: %v", err)
	}
	assertFile(t, userNote, []byte("keep me"), 0)
}

func TestImageVariantPriorityAndCorruptFallback(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	const (
		acctFolder  = "wxid_varowner_3333"
		chatUser    = "wxid_varpeer"
		hdVsThumbID = "1234567890abcdef1234567890abcdef"
		corruptHDID = "abcdef1234567890abcdef1234567890"
		absentImgID = "99999999999999999999999999999999"
	)
	accountParent := paths.DocumentsAccountFilesDir(e.Home)
	dbDir, stateDB := buildCustomAccountStore(t, accountParent, acctFolder, chatUser, "VarPeer", []msg{
		{1, 3, ts("2026-04-01 10:00:00"), chatUser, `<msg><img aeskey="k1"/></msg>`, nil, packedImage(hdVsThumbID)},
		{2, 3, ts("2026-04-01 10:01:00"), chatUser, `<msg><img aeskey="k2"/></msg>`, nil, packedImage(corruptHDID)},
	})

	// hdVsThumbID: _h.dat is smaller (100B PNG) than _t.dat (2048B JPEG). Both
	// `tg media` and `tg export` must select _h.dat (100B PNG), not _t.dat!
	// corruptHDID: _h.dat is corrupt garbage, .dat is valid 2048B JPEG. Both
	// commands must fall back to .dat!
	sum := md5.Sum([]byte(chatUser))
	imgDir := filepath.Join(accountParent, acctFolder, "msg", "attach", hex.EncodeToString(sum[:]), "2026-04", "Img")
	if err := os.MkdirAll(imgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		hdVsThumbID + "_h.dat": pngBytes,                    // 100 bytes (HD)
		hdVsThumbID + "_t.dat": jpegBytes,                   // 2048 bytes (larger thumbnail!)
		corruptHDID + "_h.dat": []byte("corrupt-hd-stream"), // corrupt HD
		corruptHDID + ".dat":   jpegBytes,                   // valid standard fallback
	} {
		if err := os.WriteFile(filepath.Join(imgDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	mediaOut := filepath.Join(e.Tmp, "variants-media")
	mr := e.run(t, "media", chatUser, hdVsThumbID, corruptHDID, "--output", mediaOut, "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	mr.stdoutHas(t,
		hdVsThumbID+"  original  100B  "+filepath.Join(mediaOut, hdVsThumbID+".png")+"\n",
		corruptHDID+"  standard  2KB  "+filepath.Join(mediaOut, corruptHDID+".jpg")+"\n")
	assertFile(t, filepath.Join(mediaOut, hdVsThumbID+".png"), pngBytes, 0o600)
	assertFile(t, filepath.Join(mediaOut, corruptHDID+".jpg"), jpegBytes, 0o600)

	// Verify `tg media --json` partial failure and total failure set success:false!
	partial := e.run(t, "media", chatUser, hdVsThumbID, absentImgID, "--json", "--output", filepath.Join(e.Tmp, "m-partial"),
		"--db-dir", dbDir, "--state-db", stateDB)
	if partial.Code != 1 {
		t.Fatalf("partial media --json exit = %d, want 1", partial.Code)
	}
	var partialDoc struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
		Data    struct {
			Status      string `json:"status"`
			Saved       int    `json:"saved"`
			Unavailable int    `json:"unavailable"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(partial.Stdout), &partialDoc); err != nil {
		t.Fatalf("partial JSON: %v\n%s", err, partial.Stdout)
	}
	if partialDoc.Success || partialDoc.Data.Status != "partial" || partialDoc.Data.Saved != 1 || partialDoc.Data.Unavailable != 1 {
		t.Fatalf("partial media --json = %+v, want success=false status=partial", partialDoc)
	}

	failedAll := e.run(t, "media", chatUser, absentImgID, "--json", "--output", filepath.Join(e.Tmp, "m-failed"),
		"--db-dir", dbDir, "--state-db", stateDB)
	if failedAll.Code != 1 {
		t.Fatalf("failed media --json exit = %d, want 1", failedAll.Code)
	}
	var failedDoc struct {
		Success bool `json:"success"`
		Data    struct {
			Status string `json:"status"`
			Saved  int    `json:"saved"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(failedAll.Stdout), &failedDoc); err != nil {
		t.Fatalf("failed JSON: %v\n%s", err, failedAll.Stdout)
	}
	if failedDoc.Success || failedDoc.Data.Status != "failed" || failedDoc.Data.Saved != 0 {
		t.Fatalf("failed media --json = %+v, want success=false status=failed", failedDoc)
	}

	// Verify `tg export` also picks _h.dat (PNG) over larger _t.dat and falls back past corrupt _h.dat to .dat (JPEG).
	exportOut := filepath.Join(e.Tmp, "variants-export")
	e.run(t, "export", chatUser, "--output", exportOut, "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	assertFile(t, filepath.Join(exportOut, "media", hdVsThumbID+".png"), pngBytes, 0)
	assertFile(t, filepath.Join(exportOut, "media", corruptHDID+".jpg"), jpegBytes, 0)
}

func TestForwardedVideosMixedRecordMediaAndExport(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	const (
		acctID     = "wxid_fwdvidowner"
		acctFolder = acctID + "_v202"
		chatUser   = "wxid_vidpeer"
		recDir1    = "rec_mixed_001"
		recDir2    = "rec_videos_002"
		kvCode     = uint64(1020215821)
	)

	md5HexOf := func(b []byte) string {
		s := md5.Sum(b)
		return hex.EncodeToString(s[:])
	}

	imgPlain := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x51}, 4096-4)...)
	imgID := md5HexOf(imgPlain)
	pdfBytes := []byte("%PDF-1.7 mixed forward doc\n")
	pdfMD5 := md5HexOf(pdfBytes)

	// Four forwarded videos covering datatype 4 & 15 and all 4 MP4/cover presence combinations:
	//   v1 (msgIdx=1, slot="2", datatype=4):  MP4 present + Cover present
	//   v2 (msgIdx=1, slot="3", datatype=15): MP4 missing + Cover present
	//   v3 (msgIdx=2, slot="0", datatype=4):  MP4 present + Cover missing
	//   v4 (msgIdx=2, slot="1", datatype=15): MP4 missing + Cover missing
	// Plus v5 (msgIdx=2, slot="2", datatype=4): tampered MP4 digest to verify digest checking rejects corrupt files.
	mp4Header := []byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'm', 'p', '4', '2'}
	v1MP4 := append(append([]byte(nil), mp4Header...), bytes.Repeat([]byte{0x11}, 2048)...)
	v1Cover := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x21}, 1200-4)...)
	v1FullMD5, v1ThumbMD5 := md5HexOf(v1MP4), md5HexOf(v1Cover)

	v2MP4 := append(append([]byte(nil), mp4Header...), bytes.Repeat([]byte{0x12}, 1536)...)
	v2Cover := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x22}, 900-4)...)
	v2FullMD5, v2ThumbMD5 := md5HexOf(v2MP4), md5HexOf(v2Cover)

	v3MP4 := append(append([]byte(nil), mp4Header...), bytes.Repeat([]byte{0x13}, 1024)...)
	v3Cover := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x23}, 800-4)...)
	v3FullMD5, v3ThumbMD5 := md5HexOf(v3MP4), md5HexOf(v3Cover)

	v4FullMD5 := "44444444444444444444444444444444"
	v4ThumbMD5 := "55555555555555555555555555555555"

	v5BadOnDisk := append(append([]byte(nil), mp4Header...), bytes.Repeat([]byte{0x99}, 512)...)
	v5ExpectedMD5 := "66666666666666666666666666666666"
	v5ThumbMD5 := "77777777777777777777777777777777"

	mixedRecordXML := `<msg><appmsg><title>Mixed Forward</title><type>19</type><recorditem><![CDATA[<recordinfo><title>Mixed Forward</title><datalist count="4">` +
		`<dataitem datatype="2" dataid="m0"><sourcename>Peer</sourcename><sourcetime>2026-04-10 11:00</sourcetime><fullmd5>` + imgID + `</fullmd5><datasize>4096</datasize></dataitem>` +
		`<dataitem datatype="8" dataid="m1"><sourcename>Peer</sourcename><sourcetime>2026-04-10 11:01</sourcetime><datatitle>guide.pdf</datatitle><datafmt>pdf</datafmt><fullmd5>` + pdfMD5 + `</fullmd5><datasize>` + fmt.Sprintf("%d", len(pdfBytes)) + `</datasize></dataitem>` +
		`<dataitem datatype="4" dataid="m2"><sourcename>Peer</sourcename><sourcetime>2026-04-10 11:02</sourcetime><fullmd5>` + v1FullMD5 + `</fullmd5><thumbfullmd5>` + v1ThumbMD5 + `</thumbfullmd5><datasize>` + fmt.Sprintf("%d", len(v1MP4)) + `</datasize><thumbsize>` + fmt.Sprintf("%d", len(v1Cover)) + `</thumbsize><datafmt>mp4</datafmt><duration>15</duration></dataitem>` +
		`<dataitem datatype="15" dataid="m3"><sourcename>Peer</sourcename><sourcetime>2026-04-10 11:03</sourcetime><fullmd5>` + v2FullMD5 + `</fullmd5><thumbfullmd5>` + v2ThumbMD5 + `</thumbfullmd5><datasize>` + fmt.Sprintf("%d", len(v2MP4)) + `</datasize><thumbsize>` + fmt.Sprintf("%d", len(v2Cover)) + `</thumbsize><datafmt>mp4</datafmt><duration>8</duration></dataitem>` +
		`</datalist></recordinfo>]]></recorditem></appmsg></msg>`

	secondRecordXML := `<msg><appmsg><title>Video Matrix</title><type>19</type><recorditem><![CDATA[<recordinfo><title>Video Matrix</title><datalist count="3">` +
		`<dataitem datatype="4" dataid="s0"><sourcename>Peer</sourcename><sourcetime>2026-04-10 12:00</sourcetime><fullmd5>` + v3FullMD5 + `</fullmd5><thumbfullmd5>` + v3ThumbMD5 + `</thumbfullmd5><datasize>` + fmt.Sprintf("%d", len(v3MP4)) + `</datasize><thumbsize>` + fmt.Sprintf("%d", len(v3Cover)) + `</thumbsize><datafmt>mp4</datafmt><duration>63</duration></dataitem>` +
		`<dataitem datatype="15" dataid="s1"><sourcename>Peer</sourcename><sourcetime>2026-04-10 12:01</sourcetime><fullmd5>` + v4FullMD5 + `</fullmd5><thumbfullmd5>` + v4ThumbMD5 + `</thumbfullmd5><datasize>4096</datasize><thumbsize>512</thumbsize><datafmt>mp4</datafmt><duration>5</duration></dataitem>` +
		`<dataitem datatype="4" dataid="s2"><sourcename>Peer</sourcename><sourcetime>2026-04-10 12:02</sourcetime><fullmd5>` + v5ExpectedMD5 + `</fullmd5><thumbfullmd5>` + v5ThumbMD5 + `</thumbfullmd5><datasize>` + fmt.Sprintf("%d", len(v5BadOnDisk)) + `</datasize><thumbsize>512</thumbsize><datafmt>mp4</datafmt><duration>3</duration></dataitem>` +
		`</datalist></recordinfo>]]></recorditem></appmsg></msg>`

	accountParent := paths.DocumentsAccountFilesDir(e.Home)
	dbDir, stateDB := buildCustomAccountStore(t, accountParent, acctFolder, chatUser, "VidPeer", []msg{
		{1, 1, ts("2026-04-10 10:55:00"), chatUser, "opening message", nil, nil},
		{2, 19<<32 | 49, ts("2026-04-10 11:05:00"), chatUser, mixedRecordXML, nil, packedRecord(recDir1)},
		{3, 19<<32 | 49, ts("2026-04-10 12:05:00"), chatUser, secondRecordXML, nil, packedRecord(recDir2)},
	})

	// 1. `tg query --has video` finds both forwarded records even before cache layout.
	qv := e.run(t, "query", "--session", chatUser, "--has", "video", "--format", "json", "--fields", "timestamp",
		"--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	if rows := strings.Count(qv.Stdout, "\n"); rows != 2 {
		t.Fatalf("query --has video rows = %d, want 2:\n%s", rows, qv.Stdout)
	}

	// Lay out kvcomm and Rec/<recDir>/{Img,V,F}.
	accountBase := filepath.Join(accountParent, acctFolder)
	kvDir := filepath.Join(accountBase, "net", "kvcomm")
	if runtime.GOOS != "windows" {
		kvDirs := paths.KVCommCandidateDirsForAccount(e.Home, accountBase)
		if len(kvDirs) == 0 {
			t.Fatal("no kvcomm candidate dirs")
		}
		kvDir = kvDirs[0]
	}
	if err := os.MkdirAll(kvDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kvDir, fmt.Sprintf("key_%d_0_1_1700000000_1_3600_input.statistic", kvCode)), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	chatSum := md5.Sum([]byte(chatUser))
	monthRec := filepath.Join(accountBase, "msg", "attach", hex.EncodeToString(chatSum[:]), "2026-04", "Rec")
	for path, data := range map[string][]byte{
		filepath.Join(monthRec, recDir1, "Img", "0"):            v2EncryptForTest(kvCode, acctID, imgPlain),
		filepath.Join(monthRec, recDir1, "F", "1", "guide.pdf"): pdfBytes,
		filepath.Join(monthRec, recDir1, "V", "2.mp4"):          v1MP4,
		filepath.Join(monthRec, recDir1, "Img", "2_t"):          v2EncryptForTest(kvCode, acctID, v1Cover),
		filepath.Join(monthRec, recDir1, "Img", "3_t"):          v2EncryptForTest(kvCode, acctID, v2Cover),
		filepath.Join(monthRec, recDir2, "V", "0.mp4"):          v3MP4,
		filepath.Join(monthRec, recDir2, "V", "2.mp4"):          v5BadOnDisk,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 2. `tg media` saves present forwarded MP4s & covers and rejects missing/tampered items.
	mediaOut := filepath.Join(e.Tmp, "fwd-vid-media")
	mr := e.run(t, "media", chatUser,
		v1FullMD5, "cover:"+v1ThumbMD5, v2ThumbMD5, v3FullMD5,
		"--output", mediaOut, "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	mr.stdoutHas(t,
		v1FullMD5+"  video  ",
		v1ThumbMD5+"  video cover  ",
		v2ThumbMD5+"  video cover  ",
		v3FullMD5+"  video  ",
	)
	assertFile(t, filepath.Join(mediaOut, v1FullMD5+".mp4"), v1MP4, 0o600)
	assertFile(t, filepath.Join(mediaOut, v1ThumbMD5+".jpg"), v1Cover, 0o600)
	assertFile(t, filepath.Join(mediaOut, v2ThumbMD5+".jpg"), v2Cover, 0o600)
	assertFile(t, filepath.Join(mediaOut, v3FullMD5+".mp4"), v3MP4, 0o600)

	// Missing MP4 (v2FullMD5), missing cover (v3ThumbMD5), and tampered MP4 (v5ExpectedMD5) fail cleanly.
	mrMissing := e.run(t, "media", chatUser, v2FullMD5, v3ThumbMD5, v5ExpectedMD5,
		"--output", mediaOut, "--json", "--db-dir", dbDir, "--state-db", stateDB)
	if mrMissing.Code != 1 {
		t.Fatalf("expected non-zero exit for missing/tampered media, got %d:\n%s", mrMissing.Code, mrMissing.Stdout)
	}
	if _, err := os.Stat(filepath.Join(mediaOut, v5ExpectedMD5+".mp4")); err == nil {
		t.Fatalf("tampered MP4 must not be written by tg media")
	}

	// 3. `tg export --json` archives image, PDF, present MP4s, present covers, and tracks missing/failed statuses.
	archiveOut := filepath.Join(e.Tmp, "fwd-vid-export")
	er := e.run(t, "export", chatUser, "--output", archiveOut, "--json", "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)

	txtBytes, err := os.ReadFile(filepath.Join(archiveOut, "chat.txt"))
	if err != nil {
		t.Fatal(err)
	}
	txt := string(txtBytes)
	for _, wantLine := range []string{
		"[img:" + imgID + "]",
		"[file] guide.pdf",
		"[video 0m15s " + v1FullMD5 + " cover:" + v1ThumbMD5 + "]",
		"[video 0m08s " + v2FullMD5 + " cover:" + v2ThumbMD5 + "]",
		"[video 1m03s " + v3FullMD5 + " cover:" + v3ThumbMD5 + "]",
		"[video 0m05s " + v4FullMD5 + " cover:" + v4ThumbMD5 + "]",
	} {
		if !strings.Contains(txt, wantLine) {
			t.Errorf("chat.txt missing %q:\n%s", wantLine, txt)
		}
	}

	assertFile(t, filepath.Join(archiveOut, "media", imgID+".jpg"), imgPlain, 0)
	assertFile(t, filepath.Join(archiveOut, "media", v1FullMD5+".mp4"), v1MP4, 0)
	assertFile(t, filepath.Join(archiveOut, "media", v1ThumbMD5+".jpg"), v1Cover, 0)
	assertFile(t, filepath.Join(archiveOut, "media", v2ThumbMD5+".jpg"), v2Cover, 0)
	assertFile(t, filepath.Join(archiveOut, "media", v3FullMD5+".mp4"), v3MP4, 0)
	if _, err := os.Stat(filepath.Join(archiveOut, "media", v5ExpectedMD5+".mp4")); err == nil {
		t.Fatalf("tampered MP4 must not be written to export media/")
	}

	type manifestItem struct {
		Status            string `json:"status"`
		Category          string `json:"category"`
		MessageIndex      int    `json:"message_index"`
		LocalID           int64  `json:"local_id"`
		ForwardedSlot     string `json:"forwarded_slot"`
		ForwardedDataType int64  `json:"forwarded_datatype"`
		MediaID           string `json:"media_id"`
		OriginalName      string `json:"original_name"`
		ExpectedSize      uint64 `json:"expected_size"`
		Format            string `json:"format"`
		Duration          uint32 `json:"duration"`
		Name              string `json:"name"`
		Error             string `json:"error"`
	}
	var doc struct {
		Success bool `json:"success"`
		Data    struct {
			Status           string         `json:"status"`
			MediaStatus      string         `json:"media_status"`
			MediaCount       int            `json:"media_count"`
			MediaTotal       int            `json:"media_total"`
			MediaUnavailable int            `json:"media_unavailable"`
			Media            []manifestItem `json:"media"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(er.Stdout), &doc); err != nil {
		t.Fatalf("export --json: %v\n%s", err, er.Stdout)
	}
	// Total items = 1 image + 5*2 (video + video_cover) + 1 PDF = 12; exported = 1 image + 2 MP4 + 2 covers + 1 PDF = 6.
	if !doc.Success || doc.Data.Status != "partial" || doc.Data.MediaStatus != "partial" ||
		doc.Data.MediaCount != 6 || doc.Data.MediaTotal != 12 || doc.Data.MediaUnavailable != 6 {
		t.Fatalf("unexpected export --json summary: %+v\nraw:\n%s", doc.Data, er.Stdout)
	}

	byKey := map[string]manifestItem{}
	var pdfName string
	for _, it := range doc.Data.Media {
		byKey[it.Category+":"+it.MediaID] = it
		if it.Category == "file" && it.OriginalName == "guide.pdf" {
			pdfName = it.Name
		}
	}
	if pdfName == "" {
		t.Fatalf("missing exported guide.pdf entry in manifest: %+v", doc.Data.Media)
	}
	assertFile(t, filepath.Join(archiveOut, "media", pdfName), pdfBytes, 0)

	checkEntry := func(key, wantStatus string, wantMsgIdx int, wantSlot string, wantDT int64, wantDur uint32, wantName string) {
		t.Helper()
		it, ok := byKey[key]
		if !ok {
			t.Fatalf("manifest missing key %q in %+v", key, doc.Data.Media)
		}
		if it.Status != wantStatus || it.MessageIndex != wantMsgIdx || it.ForwardedSlot != wantSlot ||
			it.ForwardedDataType != wantDT || it.Duration != wantDur || it.Name != wantName {
			t.Errorf("manifest[%s] = %+v; want status=%s msgIdx=%d slot=%s dt=%d dur=%d name=%s",
				key, it, wantStatus, wantMsgIdx, wantSlot, wantDT, wantDur, wantName)
		}
	}

	// Message index 1 (mixed record: slot 2 datatype 4 both present; slot 3 datatype 15 MP4 missing + cover present).
	checkEntry("video:"+v1FullMD5, "exported", 1, "2", 4, 15, v1FullMD5+".mp4")
	checkEntry("video_cover:"+v1ThumbMD5, "exported", 1, "2", 4, 15, v1ThumbMD5+".jpg")
	checkEntry("video:"+v2FullMD5, "missing", 1, "3", 15, 8, "")
	checkEntry("video_cover:"+v2ThumbMD5, "exported", 1, "3", 15, 8, v2ThumbMD5+".jpg")

	// Message index 2 (slot 0 datatype 4 MP4 present + cover missing; slot 1 datatype 15 both missing; slot 2 tampered MP4).
	checkEntry("video:"+v3FullMD5, "exported", 2, "0", 4, 63, v3FullMD5+".mp4")
	checkEntry("video_cover:"+v3ThumbMD5, "missing", 2, "0", 4, 63, "")
	checkEntry("video:"+v4FullMD5, "missing", 2, "1", 15, 5, "")
	checkEntry("video_cover:"+v4ThumbMD5, "missing", 2, "1", 15, 5, "")
	checkEntry("video:"+v5ExpectedMD5, "failed", 2, "2", 4, 3, "")
	checkEntry("video_cover:"+v5ThumbMD5, "missing", 2, "2", 4, 3, "")
}

func TestCrossPipelineAttachmentConsistency(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	const (
		acctID     = "wxid_unified"
		acctFolder = acctID + "_u203"
		chatUser   = "wxid_matrix"
		otherChat  = "wxid_stranger"
		recDir     = "rec_unified_01"
		kvCode     = uint64(1020215821)
	)

	md5HexOf := func(b []byte) string {
		s := md5.Sum(b)
		return hex.EncodeToString(s[:])
	}

	// Payloads:
	// 1. Top-level image with non-zero high 32-bit local_type (7<<32 | 3) and UPPERCASE hex aeskey.
	topImgBytes := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x31}, 1024-4)...)
	topImgID := md5HexOf(topImgBytes)
	topImgUpper := strings.ToUpper(topImgID)

	// 2. Top-level video (5<<32 | 43) with actual MP4 cached under msg/video/2026-04/<id>.mp4.
	topVidMP4 := append([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'm', 'p', '4', '2'}, bytes.Repeat([]byte{0x44}, 768)...)
	topVidID := md5HexOf(topVidMP4)

	// 3. Top-level AES-CBC encrypted sticker (2<<32 | 47).
	stickerPlain := pngBytes
	stickerKeyHex := "00112233445566778899aabbccddeeff"
	stickerKeyRaw, _ := hex.DecodeString(stickerKeyHex)
	stickerBlk, _ := aes.NewCipher(stickerKeyRaw)
	padLen := aes.BlockSize - (len(stickerPlain) % aes.BlockSize)
	paddedSticker := append(append([]byte(nil), stickerPlain...), bytes.Repeat([]byte{byte(padLen)}, padLen)...)
	stickerEnc := make([]byte, len(paddedSticker))
	// CBC encrypt with IV = key (matching DecryptStickerCBC).
	prev := append([]byte(nil), stickerKeyRaw...)
	for off := 0; off < len(paddedSticker); off += aes.BlockSize {
		xored := make([]byte, aes.BlockSize)
		for j := 0; j < aes.BlockSize; j++ {
			xored[j] = paddedSticker[off+j] ^ prev[j]
		}
		stickerBlk.Encrypt(stickerEnc[off:off+aes.BlockSize], xored)
		copy(prev, stickerEnc[off:off+aes.BlockSize])
	}
	topStickerMD5 := md5HexOf(stickerEnc)

	// 4. Forwarded chat-history wrapped in a text local_type=1 message containing:
	//    - slot 0: datatype 2 image with UPPERCASE fullmd5 + distinct thumbfullmd5
	//    - slot 1: datatype 37 forwarded sticker (cached in Emoticon store)
	//    - slot 2: datatype 3 forwarded AMR voice (cached in Rec/<recDir>/A/2.amr)
	//    - slot 3: datatype 3 forwarded voice (uncached -> must report missing in manifest)
	//    - slot 4: datatype 2 image with only short dataid="d2" (uncached; must NOT collide with otherChat's d2_other.dat)
	fwdImgMain := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x61}, 1500-4)...)
	fwdImgThumb := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x62}, 500-4)...)
	fwdImgID := md5HexOf(fwdImgMain)
	fwdImgThumbID := md5HexOf(fwdImgThumb)

	fwdStickerPlain := append([]byte("GIF89a"), bytes.Repeat([]byte{0x1f}, 120)...)
	fwdStickerMD5 := md5HexOf(fwdStickerPlain)

	fwdVoiceAMR := []byte("#!AMR\nforwarded-amr-frames")
	fwdVoiceMD5 := md5HexOf(fwdVoiceAMR)
	missingVoiceMD5 := "abababababababababababababababab"

	fwdBody := "Forwarded bundle:\n" +
		`<msg><appmsg><title>Team Archive</title><type>19</type><recorditem><![CDATA[<recordinfo><title>Team Archive</title><datalist count="5">` +
		`<dataitem datatype="2" dataid="i0"><sourcename>Peer</sourcename><sourcetime>2026-04-11 09:00</sourcetime><fullmd5>` + strings.ToUpper(fwdImgID) + `</fullmd5><thumbfullmd5>` + strings.ToUpper(fwdImgThumbID) + `</thumbfullmd5><datasize>` + fmt.Sprintf("%d", len(fwdImgMain)) + `</datasize><thumbsize>` + fmt.Sprintf("%d", len(fwdImgThumb)) + `</thumbsize></dataitem>` +
		`<dataitem datatype="37" dataid="st1"><sourcename>Peer</sourcename><sourcetime>2026-04-11 09:01</sourcetime><fullmd5>` + strings.ToUpper(fwdStickerMD5) + `</fullmd5><datasize>` + fmt.Sprintf("%d", len(fwdStickerPlain)) + `</datasize></dataitem>` +
		`<dataitem datatype="3" dataid="vc2"><sourcename>Peer</sourcename><sourcetime>2026-04-11 09:02</sourcetime><fullmd5>` + fwdVoiceMD5 + `</fullmd5><datasize>` + fmt.Sprintf("%d", len(fwdVoiceAMR)) + `</datasize><duration>3000</duration><datafmt>amr</datafmt></dataitem>` +
		`<dataitem datatype="3" dataid="vc3"><sourcename>Peer</sourcename><sourcetime>2026-04-11 09:03</sourcetime><fullmd5>` + missingVoiceMD5 + `</fullmd5><datasize>900</datasize><duration>5</duration></dataitem>` +
		`<dataitem datatype="2" dataid="d2"><sourcename>Peer</sourcename><sourcetime>2026-04-11 09:04</sourcetime></dataitem>` +
		`</datalist></recordinfo>]]></recorditem></appmsg></msg>`

	accountParent := paths.DocumentsAccountFilesDir(e.Home)
	dbDir, stateDB := buildCustomAccountStore(t, accountParent, acctFolder, chatUser, "MatrixPeer", []msg{
		{1, int64(7)<<32 | 3, ts("2026-04-11 08:50:00"), chatUser, `<msg><img aeskey="` + topImgUpper + `" rawlength="1024"/></msg>`, nil, nil},
		{2, int64(5)<<32 | 43, ts("2026-04-11 08:51:00"), chatUser, `<msg><videomsg aeskey="` + topVidID + `" playlength="6" rawvideolength="780"/></msg>`, nil, packedVideo(topVidID, 640, 360)},
		{3, int64(2)<<32 | 47, ts("2026-04-11 08:52:00"), chatUser, `<msg><emoji md5="` + strings.ToUpper(topStickerMD5) + `" aeskey="` + stickerKeyHex + `" len="` + fmt.Sprintf("%d", len(stickerEnc)) + `"/></msg>`, nil, nil},
		{4, 1, ts("2026-04-11 09:05:00"), chatUser, fwdBody, nil, packedRecord(recDir)},
	})

	// 1. `tg query --has` must find the text-wrapped forwarded record (local_type=1) for image, sticker, and voice!
	for kind, wantCount := range map[string]int{"image": 2, "video": 1, "sticker": 2, "voice": 1} {
		qr := e.run(t, "query", "--session", chatUser, "--has", kind, "--format", "json", "--fields", "timestamp",
			"--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
		if got := strings.Count(qr.Stdout, "\n"); got != wantCount {
			t.Fatalf("query --has %s returned %d rows, want %d:\n%s", kind, got, wantCount, qr.Stdout)
		}
	}

	// Lay out media cache (including a trap file in otherChat that must NEVER leak into chatUser).
	accountBase := filepath.Join(accountParent, acctFolder)
	kvDir := filepath.Join(accountBase, "net", "kvcomm")
	if runtime.GOOS != "windows" {
		kvDir = paths.KVCommCandidateDirsForAccount(e.Home, accountBase)[0]
	}
	if err := os.MkdirAll(kvDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kvDir, fmt.Sprintf("key_%d_0_1_1700000000_1_3600_input.statistic", kvCode)), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	chatSum := md5.Sum([]byte(chatUser))
	otherSum := md5.Sum([]byte(otherChat))
	chatAttach := filepath.Join(accountBase, "msg", "attach", hex.EncodeToString(chatSum[:]), "2026-04")
	otherAttach := filepath.Join(accountBase, "msg", "attach", hex.EncodeToString(otherSum[:]), "2026-04")

	for path, data := range map[string][]byte{
		filepath.Join(chatAttach, "Img", topImgID+".dat"):                                            v2EncryptForTest(kvCode, acctID, topImgBytes),
		filepath.Join(chatAttach, "Img", "d2_unrelated.dat"):                                         v2EncryptForTest(kvCode, acctID, topImgBytes),
		filepath.Join(otherAttach, "Img", "d2.dat"):                                                  v2EncryptForTest(kvCode, acctID, topImgBytes),
		filepath.Join(accountBase, "msg", "video", "2026-04", topVidID+".mp4"):                       topVidMP4,
		filepath.Join(accountBase, "cache", "2026-04", "Emoticon", topStickerMD5[:2], topStickerMD5): stickerEnc,
		filepath.Join(accountBase, "cache", "2026-04", "Emoticon", fwdStickerMD5[:2], fwdStickerMD5): fwdStickerPlain,
		filepath.Join(chatAttach, "Rec", recDir, "Img", "0"):                                         v2EncryptForTest(kvCode, acctID, fwdImgMain),
		filepath.Join(chatAttach, "Rec", recDir, "Img", "0_t"):                                       v2EncryptForTest(kvCode, acctID, fwdImgThumb),
		filepath.Join(chatAttach, "Rec", recDir, "A", "2.amr"):                                       fwdVoiceAMR,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 2. `tg messages` must emit lowercase 32-hex tags across all items.
	msgsOut := e.run(t, "messages", chatUser, "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	for _, wantTag := range []string{
		"[img:" + topImgID + "]",
		"[video 640x360 " + topVidID + "]",
		"[sticker:" + topStickerMD5 + "]",
		"[img:" + fwdImgID + "]",
		"[sticker:" + fwdStickerMD5 + "]",
		"[voice 3s " + fwdVoiceMD5 + "]",
	} {
		if !strings.Contains(msgsOut.Stdout, wantTag) {
			t.Errorf("tg messages missing %q:\n%s", wantTag, msgsOut.Stdout)
		}
	}

	// 3. `tg media` resolves top-level image, top-level MP4 video, AES-encrypted sticker,
	// forwarded image, forwarded image's separate thumbfullmd5, and forwarded sticker!
	mediaOut := filepath.Join(e.Tmp, "unified-media")
	mr := e.run(t, "media", chatUser,
		"[img:"+topImgID+"]",
		"[video 640x360 "+topVidID+"]",
		"[sticker:"+topStickerMD5+"]",
		fwdImgID,
		fwdImgThumbID,
		"[sticker:"+fwdStickerMD5+"]",
		"--output", mediaOut, "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	mr.stdoutHas(t,
		topImgID+"  standard  ",
		topVidID+"  video  ",
		topStickerMD5+"  sticker  ",
		fwdImgID+"  original  ",
		fwdImgThumbID+"  thumbnail  ",
		fwdStickerMD5+"  sticker  ",
	)
	assertFile(t, filepath.Join(mediaOut, topImgID+".jpg"), topImgBytes, 0o600)
	assertFile(t, filepath.Join(mediaOut, topVidID+".mp4"), topVidMP4, 0o600)
	assertFile(t, filepath.Join(mediaOut, topStickerMD5+".png"), stickerPlain, 0o600)
	assertFile(t, filepath.Join(mediaOut, fwdImgID+".jpg"), fwdImgMain, 0o600)
	assertFile(t, filepath.Join(mediaOut, fwdImgThumbID+".jpg"), fwdImgThumb, 0o600)
	assertFile(t, filepath.Join(mediaOut, fwdStickerMD5+".gif"), fwdStickerPlain, 0o600)

	// 4. `tg export --json` exports every cached item (including high-32-bit top-level rows,
	// forwarded sticker, and forwarded voice) while reporting `d2` and `missingVoiceMD5` as missing
	// (never colliding with `d2_unrelated.dat` or `otherChat`'s `d2.dat`).
	exportOut := filepath.Join(e.Tmp, "unified-export")
	er := e.run(t, "export", chatUser, "--output", exportOut, "--json", "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)

	var doc struct {
		Success bool `json:"success"`
		Data    struct {
			Status           string `json:"status"`
			MediaStatus      string `json:"media_status"`
			MediaCount       int    `json:"media_count"`
			MediaTotal       int    `json:"media_total"`
			MediaUnavailable int    `json:"media_unavailable"`
			Media            []struct {
				Status        string `json:"status"`
				Category      string `json:"category"`
				MessageIndex  int    `json:"message_index"`
				ForwardedSlot string `json:"forwarded_slot"`
				MediaID       string `json:"media_id"`
				Name          string `json:"name"`
			} `json:"media"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(er.Stdout), &doc); err != nil {
		t.Fatalf("export --json: %v\n%s", err, er.Stdout)
	}
	// Expected manifest:
	//   exported (6): topImgID, fwdImgID, topVidID, topStickerMD5, fwdStickerMD5, fwdVoiceMD5
	//   missing  (2): d2 (slot 4 image), missingVoiceMD5 (slot 3 voice)
	if !doc.Success || doc.Data.Status != "partial" || doc.Data.MediaStatus != "partial" ||
		doc.Data.MediaCount != 6 || doc.Data.MediaTotal != 8 || doc.Data.MediaUnavailable != 2 {
		t.Fatalf("unexpected unified export summary: %+v\nraw:\n%s", doc.Data, er.Stdout)
	}

	gotStatus := map[string]string{}
	for _, it := range doc.Data.Media {
		gotStatus[it.Category+":"+it.MediaID] = it.Status
	}
	for wantKey, wantSt := range map[string]string{
		"image:" + topImgID:        "exported",
		"image:" + fwdImgID:        "exported",
		"image:d2":                 "missing",
		"video:" + topVidID:        "exported",
		"sticker:" + topStickerMD5: "exported",
		"sticker:" + fwdStickerMD5: "exported",
		"voice:" + fwdVoiceMD5:     "exported",
		"voice:" + missingVoiceMD5: "missing",
	} {
		if gotStatus[wantKey] != wantSt {
			t.Errorf("manifest[%s] = %q, want %q (full: %+v)", wantKey, gotStatus[wantKey], wantSt, doc.Data.Media)
		}
	}
}

func TestForwardedRecVerificationStickerSlotVoiceFallbackAndAtomicExport(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	const (
		acctID     = "wxid_hardened"
		acctFolder = acctID + "_h204"
		chatUser   = "wxid_hardpeer"
		recDir     = "rec_hardened_01"
		kvCode     = uint64(1020215821)
	)

	md5HexOf := func(b []byte) string {
		s := md5.Sum(b)
		return hex.EncodeToString(s[:])
	}

	// 1. Two distinct 73-byte JPEGs:
	//    - Slot 0 expects img73GoodMD5, but Rec/<dir>/Img/0 holds img73Wrong (same 73B size, wrong MD5) -> MUST fail!
	//    - Slot 1 expects img73FallbackMD5; Rec/<dir>/Img/1_h holds img73Wrong, while Rec/<dir>/Img/1 holds img73Fallback -> MUST fall back to 1!
	img73Good := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0xAA}, 73-4)...)
	img73Wrong := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0xBB}, 73-4)...)
	img73Fallback := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0xCC}, 73-4)...)
	img73GoodMD5 := md5HexOf(img73Good)
	img73FallbackMD5 := md5HexOf(img73Fallback)

	// 2. Forwarded AES-128-CBC sticker stored ONLY in Rec/<dir>/Img/2 (absent from Emoticon cache).
	recStickerPlain := pngBytes
	recStickerKeyHex := "11223344556677889900aabbccddeeff"
	recStickerKeyRaw, _ := hex.DecodeString(recStickerKeyHex)
	blk, _ := aes.NewCipher(recStickerKeyRaw)
	pad := aes.BlockSize - (len(recStickerPlain) % aes.BlockSize)
	padded := append(append([]byte(nil), recStickerPlain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	recStickerCBC := make([]byte, len(padded))
	iv := append([]byte(nil), recStickerKeyRaw...)
	for off := 0; off < len(padded); off += aes.BlockSize {
		xored := make([]byte, aes.BlockSize)
		for j := 0; j < aes.BlockSize; j++ {
			xored[j] = padded[off+j] ^ iv[j]
		}
		blk.Encrypt(recStickerCBC[off:off+aes.BlockSize], xored)
		copy(iv, recStickerCBC[off:off+aes.BlockSize])
	}
	recStickerMD5 := md5HexOf(recStickerCBC)

	// 3. Forwarded voice where first candidate Rec/<dir>/A/3 is corrupt garbage and
	//    fallback candidate Rec/<dir>/A/3.amr is valid AMR audio.
	corruptVoice := []byte("not-a-valid-voice-stream")
	validAMR := []byte("#!AMR\nvalid-fallback-amr")

	fwdXML := `<msg><appmsg><title>Hardened Record</title><type>19</type><recorditem><![CDATA[<recordinfo><title>Hardened Record</title><datalist count="4">` +
		`<dataitem datatype="2" dataid="h0"><sourcename>Peer</sourcename><sourcetime>2026-04-12 10:00</sourcetime><fullmd5>` + img73GoodMD5 + `</fullmd5><datasize>73</datasize></dataitem>` +
		`<dataitem datatype="2" dataid="h1"><sourcename>Peer</sourcename><sourcetime>2026-04-12 10:01</sourcetime><fullmd5>` + img73FallbackMD5 + `</fullmd5><datasize>73</datasize></dataitem>` +
		`<dataitem datatype="37" dataid="h2"><sourcename>Peer</sourcename><sourcetime>2026-04-12 10:02</sourcetime><fullmd5>` + recStickerMD5 + `</fullmd5><aeskey>` + recStickerKeyHex + `</aeskey><datasize>` + fmt.Sprintf("%d", len(recStickerCBC)) + `</datasize></dataitem>` +
		`<dataitem datatype="3" dataid="h3"><sourcename>Peer</sourcename><sourcetime>2026-04-12 10:03</sourcetime><duration>2000</duration></dataitem>` +
		`</datalist></recordinfo>]]></recorditem></appmsg></msg>`

	accountParent := paths.DocumentsAccountFilesDir(e.Home)
	dbDir, stateDB := buildCustomAccountStore(t, accountParent, acctFolder, chatUser, "HardPeer", []msg{
		{1, 19<<32 | 49, ts("2026-04-12 10:05:00"), chatUser, fwdXML, nil, packedRecord(recDir)},
	})

	accountBase := filepath.Join(accountParent, acctFolder)
	kvDir := filepath.Join(accountBase, "net", "kvcomm")
	if runtime.GOOS != "windows" {
		kvDir = paths.KVCommCandidateDirsForAccount(e.Home, accountBase)[0]
	}
	if err := os.MkdirAll(kvDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kvDir, fmt.Sprintf("key_%d_0_1_1700000000_1_3600_input.statistic", kvCode)), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	chatSum := md5.Sum([]byte(chatUser))
	recRoot := filepath.Join(accountBase, "msg", "attach", hex.EncodeToString(chatSum[:]), "2026-04", "Rec", recDir)
	for path, data := range map[string][]byte{
		filepath.Join(recRoot, "Img", "0"):   v2EncryptForTest(kvCode, acctID, img73Wrong),
		filepath.Join(recRoot, "Img", "1_h"): v2EncryptForTest(kvCode, acctID, img73Wrong),
		filepath.Join(recRoot, "Img", "1"):   v2EncryptForTest(kvCode, acctID, img73Fallback),
		filepath.Join(recRoot, "Img", "2"):   recStickerCBC,
		filepath.Join(recRoot, "A", "3"):     corruptVoice,
		filepath.Join(recRoot, "A", "3.amr"): validAMR,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// A. `tg media` rejects same-size wrong-MD5 image `img73GoodMD5`,
	//    falls back past tampered `1_h` to valid `1` for `img73FallbackMD5`,
	//    and decodes AES-CBC sticker directly from `Rec/<dir>/Img/2`.
	mediaOut := filepath.Join(e.Tmp, "hardened-media")
	mrBad := e.run(t, "media", chatUser, img73GoodMD5, "--output", mediaOut, "--db-dir", dbDir, "--state-db", stateDB)
	mrBad.mustFail(t, 1, "1 of 1 media ids could not be saved")
	if _, err := os.Stat(filepath.Join(mediaOut, img73GoodMD5+".jpg")); err == nil {
		t.Fatalf("tg media silently wrote wrong-digest 73-byte forwarded image")
	}

	mrGood := e.run(t, "media", chatUser, img73FallbackMD5, "[sticker:"+recStickerMD5+"]",
		"--output", mediaOut, "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	mrGood.stdoutHas(t,
		img73FallbackMD5+"  original  ",
		recStickerMD5+"  sticker  ",
	)
	assertFile(t, filepath.Join(mediaOut, img73FallbackMD5+".jpg"), img73Fallback, 0o600)
	assertFile(t, filepath.Join(mediaOut, recStickerMD5+".png"), recStickerPlain, 0o600)

	// B. `tg export --json` rejects `img73GoodMD5` (status=failed, not written),
	//    exports `img73FallbackMD5`, exports AES-CBC Rec sticker, and falls back past
	//    corrupt `A/3` to export `A/3.amr`.
	exportOut := filepath.Join(e.Tmp, "hardened-export")
	er := e.run(t, "export", chatUser, "--output", exportOut, "--json", "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	if _, err := os.Stat(filepath.Join(exportOut, "media", img73GoodMD5+".jpg")); err == nil {
		t.Fatalf("tg export silently wrote wrong-digest 73-byte forwarded image")
	}
	assertFile(t, filepath.Join(exportOut, "media", img73FallbackMD5+".jpg"), img73Fallback, 0)

	var doc struct {
		Success bool `json:"success"`
		Data    struct {
			MediaCount       int `json:"media_count"`
			MediaTotal       int `json:"media_total"`
			MediaUnavailable int `json:"media_unavailable"`
			Media            []struct {
				Status   string `json:"status"`
				Category string `json:"category"`
				MediaID  string `json:"media_id"`
				Name     string `json:"name"`
			} `json:"media"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(er.Stdout), &doc); err != nil {
		t.Fatalf("export --json: %v\n%s", err, er.Stdout)
	}
	if doc.Data.MediaCount != 3 || doc.Data.MediaTotal != 4 || doc.Data.MediaUnavailable != 1 {
		t.Fatalf("unexpected export counts: %+v\nraw:\n%s", doc.Data, er.Stdout)
	}
	for _, it := range doc.Data.Media {
		switch it.Category + ":" + it.MediaID {
		case "image:" + img73GoodMD5:
			if it.Status != "failed" {
				t.Errorf("tampered 73B image status = %q, want failed", it.Status)
			}
		case "image:" + img73FallbackMD5:
			if it.Status != "exported" {
				t.Errorf("fallback 73B image status = %q, want exported", it.Status)
			}
		case "sticker:" + recStickerMD5:
			if it.Status != "exported" {
				t.Errorf("Rec AES-CBC sticker status = %q, want exported", it.Status)
			}
			assertFile(t, filepath.Join(exportOut, "media", it.Name), recStickerPlain, 0)
		case "voice:h3":
			if it.Status != "exported" {
				t.Errorf("fallback forwarded voice status = %q, want exported", it.Status)
			}
			assertFile(t, filepath.Join(exportOut, "media", it.Name), validAMR, 0)
		default:
			t.Errorf("unexpected manifest item: %+v", it)
		}
	}

	// C. On Windows, lock chat.csv open (without FILE_SHARE_DELETE) and verify a
	//    failed second export into the same directory leaves the first archive intact.
	if runtime.GOOS == "windows" {
		lockedDir := filepath.Join(e.Tmp, "locked-archive")
		e.run(t, fixtureArgs("export", "wxid_alice", "--output", lockedDir)...).mustSucceed(t)
		txtBefore, err := os.ReadFile(filepath.Join(lockedDir, "chat.txt"))
		if err != nil {
			t.Fatal(err)
		}
		csvFile, err := os.Open(filepath.Join(lockedDir, "chat.csv"))
		if err != nil {
			t.Fatal(err)
		}
		defer csvFile.Close()

		e.run(t, fixtureArgs("export", "wxid_bob", "--output", lockedDir)...).mustFail(t, 1, "chat.csv")
		txtAfter, err := os.ReadFile(filepath.Join(lockedDir, "chat.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(txtBefore, txtAfter) {
			t.Fatalf("failed export left mixed chat.txt:\nbefore:\n%s\nafter:\n%s", txtBefore, txtAfter)
		}
	}
}

func TestTopLevelIntegrityBoundsAndRemoteVideoManifest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	const (
		acctID     = "wxid_topbounds"
		acctFolder = acctID + "_t205"
		chatMedia  = "wxid_toppeer"
		chatRemote = "wxid_remotepeer"
	)

	md5HexOf := func(b []byte) string {
		s := md5.Sum(b)
		return hex.EncodeToString(s[:])
	}

	// 1. Top-level image declaring 73 bytes: _h.dat is truncated to 40 bytes, .dat is valid 73 bytes.
	img73 := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x77}, 73-4)...)
	img73MD5 := md5HexOf(img73)
	truncImgID := "10101010202020203030303040404040"

	// 2. Top-level image declaring length=73, hdlength=140, but only _t.dat (36B thumbnail) cached:
	//    must NOT falsely reject the thumbnail fallback.
	thumbOnly36 := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x33}, 36-4)...)
	thumbOnlyID := "50505050606060607070707080808080"

	// 3. Top-level video declaring length=120: cached .mp4 is truncated to 40 bytes -> must fail!
	truncMP4_40 := append([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'm', 'p', '4', '2'}, bytes.Repeat([]byte{0x55}, 40-12)...)
	truncVidID := "90909090aaaaaaaabbbbbbbbcccccccc"

	// 4. Top-level sticker declaring md5=expectedStickerMD5, but cache file under that path
	//    decrypts via AES-CBC to a different valid GIF -> must fail!
	expectedStickerMD5 := "ddddddddeeeeeeeeffffffff00001111"
	wrongGIF := append([]byte("GIF89a"), bytes.Repeat([]byte{0x2a}, 42)...)
	stickerKeyHex := "fedcba9876543210fedcba9876543210"
	stickerKeyRaw, _ := hex.DecodeString(stickerKeyHex)
	blk, _ := aes.NewCipher(stickerKeyRaw)
	pad := aes.BlockSize - (len(wrongGIF) % aes.BlockSize)
	padded := append(append([]byte(nil), wrongGIF...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	wrongStickerCBC := make([]byte, len(padded))
	iv := append([]byte(nil), stickerKeyRaw...)
	for off := 0; off < len(padded); off += aes.BlockSize {
		xored := make([]byte, aes.BlockSize)
		for j := 0; j < aes.BlockSize; j++ {
			xored[j] = padded[off+j] ^ iv[j]
		}
		blk.Encrypt(wrongStickerCBC[off:off+aes.BlockSize], xored)
		copy(iv, wrongStickerCBC[off:off+aes.BlockSize])
	}

	accountParent := paths.DocumentsAccountFilesDir(e.Home)
	dbDir, stateDB := buildCustomAccountStore(t, accountParent, acctFolder, chatMedia, "TopPeer", []msg{
		{1, 3, ts("2026-04-15 09:00:00"), chatMedia, `<msg><img aeskey="k1" md5="` + img73MD5 + `" length="73"/></msg>`, nil, packedImage(truncImgID)},
		{2, 3, ts("2026-04-15 09:01:00"), chatMedia, `<msg><img aeskey="k2" length="73" hdlength="140"/></msg>`, nil, packedImage(thumbOnlyID)},
		{3, 43, ts("2026-04-15 09:02:00"), chatMedia, `<msg><videomsg aeskey="kv" playlength="4" length="120"/></msg>`, nil, packedVideo(truncVidID, 320, 240)},
		{4, 47, ts("2026-04-15 09:03:00"), chatMedia, `<msg><emoji md5="` + expectedStickerMD5 + `" aeskey="` + stickerKeyHex + `"/></msg>`, nil, nil},
	})
	remoteDBDir, remoteStateDB := buildCustomAccountStore(t, accountParent, "wxid_remowner_r205", chatRemote, "RemotePeer", []msg{
		{1, 51<<32 | 49, ts("2026-04-15 10:00:00"), chatRemote,
			`<msg><appmsg><title>Channel Clip</title><type>51</type><finderFeed><objectId>123</objectId><nickname>Creator</nickname><desc>Live demo</desc><mediaList><media><mediaType>4</mediaType></media></mediaList></finderFeed></appmsg></msg>`,
			nil, nil},
	})

	accountBase := filepath.Join(accountParent, acctFolder)
	chatSum := md5.Sum([]byte(chatMedia))
	imgDir := filepath.Join(accountBase, "msg", "attach", hex.EncodeToString(chatSum[:]), "2026-04", "Img")
	vidDir := filepath.Join(accountBase, "msg", "video", "2026-04")
	emoPath := filepath.Join(accountBase, "cache", "2026-04", "Emoticon", expectedStickerMD5[:2], expectedStickerMD5)

	for path, data := range map[string][]byte{
		filepath.Join(imgDir, truncImgID+"_h.dat"):  img73[:40],
		filepath.Join(imgDir, truncImgID+".dat"):    img73,
		filepath.Join(imgDir, thumbOnlyID+"_t.dat"): thumbOnly36,
		filepath.Join(vidDir, truncVidID+".mp4"):    truncMP4_40,
		emoPath:                                     wrongStickerCBC,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// A. `tg media`:
	//    - truncImgID skips 40B _h.dat and saves 73B standard .dat!
	//    - thumbOnlyID saves 36B _t.dat thumbnail without false-positive rejection!
	//    - truncVidID (40B != 120B) and expectedStickerMD5 (wrong GIF MD5) both fail!
	mediaOut := filepath.Join(e.Tmp, "topbounds-media")
	mrOK := e.run(t, "media", chatMedia, truncImgID, thumbOnlyID,
		"--output", mediaOut, "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	mrOK.stdoutHas(t,
		truncImgID+"  standard  73B  ",
		thumbOnlyID+"  thumbnail  36B  ",
	)
	assertFile(t, filepath.Join(mediaOut, truncImgID+".jpg"), img73, 0o600)
	assertFile(t, filepath.Join(mediaOut, thumbOnlyID+".jpg"), thumbOnly36, 0o600)

	mrFail := e.run(t, "media", chatMedia, truncVidID, "[sticker:"+expectedStickerMD5+"]",
		"--output", mediaOut, "--db-dir", dbDir, "--state-db", stateDB)
	mrFail.mustFail(t, 1, "2 of 2 media ids could not be saved")
	if _, err := os.Stat(filepath.Join(mediaOut, truncVidID+".mp4")); err == nil {
		t.Fatalf("tg media saved truncated 40-byte MP4")
	}
	if _, err := os.Stat(filepath.Join(mediaOut, expectedStickerMD5+".gif")); err == nil {
		t.Fatalf("tg media saved wrong-MD5 decrypted sticker")
	}

	// B. `tg export --json` on chatMedia:
	//    - truncImgID -> exported (73 bytes, NOT 40 bytes!)
	//    - thumbOnlyID -> exported (36 bytes)
	//    - truncVidID -> failed (not written)
	//    - expectedStickerMD5 -> failed (not written)
	expMediaOut := filepath.Join(e.Tmp, "topbounds-export")
	er := e.run(t, "export", chatMedia, "--output", expMediaOut, "--json", "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	assertFile(t, filepath.Join(expMediaOut, "media", truncImgID+".jpg"), img73, 0)
	assertFile(t, filepath.Join(expMediaOut, "media", thumbOnlyID+".jpg"), thumbOnly36, 0)
	assertDirNames(t, filepath.Join(expMediaOut, "media"), truncImgID+".jpg", thumbOnlyID+".jpg")

	var doc struct {
		Success bool `json:"success"`
		Data    struct {
			Status           string `json:"status"`
			MediaStatus      string `json:"media_status"`
			MediaCount       int    `json:"media_count"`
			MediaTotal       int    `json:"media_total"`
			MediaUnavailable int    `json:"media_unavailable"`
			Media            []struct {
				Status   string `json:"status"`
				Category string `json:"category"`
				MediaID  string `json:"media_id"`
			} `json:"media"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(er.Stdout), &doc); err != nil {
		t.Fatalf("export --json: %v\n%s", err, er.Stdout)
	}
	if doc.Data.Status != "partial" || doc.Data.MediaStatus != "partial" ||
		doc.Data.MediaCount != 2 || doc.Data.MediaTotal != 4 || doc.Data.MediaUnavailable != 2 {
		t.Fatalf("unexpected topbounds export summary: %+v\nraw:\n%s", doc.Data, er.Stdout)
	}
	gotStatuses := map[string]string{}
	for _, it := range doc.Data.Media {
		gotStatuses[it.Category+":"+it.MediaID] = it.Status
	}
	if gotStatuses["image:"+truncImgID] != "exported" ||
		gotStatuses["image:"+thumbOnlyID] != "exported" ||
		gotStatuses["video:"+truncVidID] != "failed" ||
		gotStatuses["sticker:"+expectedStickerMD5] != "failed" {
		t.Fatalf("unexpected item statuses: %+v", gotStatuses)
	}

	// C. Finder remote video card: `query --has video` matches 1 row, and
	//    `export --json` keeps status="complete" while listing category="remote_video", status="remote_only".
	qr := e.run(t, "query", "--session", chatRemote, "--has", "video", "--format", "json", "--fields", "timestamp",
		"--db-dir", remoteDBDir, "--state-db", remoteStateDB).mustSucceed(t)
	if strings.Count(qr.Stdout, "\n") != 1 {
		t.Fatalf("query --has video on remote video chat = %q", qr.Stdout)
	}

	expRemoteOut := filepath.Join(e.Tmp, "remote-export")
	rr := e.run(t, "export", chatRemote, "--output", expRemoteOut, "--json", "--db-dir", remoteDBDir, "--state-db", remoteStateDB).mustSucceed(t)
	var rdoc struct {
		Success bool `json:"success"`
		Data    struct {
			Status           string `json:"status"`
			MediaStatus      string `json:"media_status"`
			MediaCount       int    `json:"media_count"`
			MediaTotal       int    `json:"media_total"`
			MediaUnavailable int    `json:"media_unavailable"`
			MediaRemote      int    `json:"media_remote"`
			Media            []struct {
				Status       string `json:"status"`
				Category     string `json:"category"`
				MessageIndex int    `json:"message_index"`
				OriginalName string `json:"original_name"`
			} `json:"media"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(rr.Stdout), &rdoc); err != nil {
		t.Fatalf("remote export --json: %v\n%s", err, rr.Stdout)
	}
	if !rdoc.Success || rdoc.Data.Status != "complete" || rdoc.Data.MediaStatus != "none" ||
		rdoc.Data.MediaCount != 0 || rdoc.Data.MediaTotal != 0 || rdoc.Data.MediaUnavailable != 0 ||
		rdoc.Data.MediaRemote != 1 || len(rdoc.Data.Media) != 1 ||
		rdoc.Data.Media[0].Category != "remote_video" || rdoc.Data.Media[0].Status != "remote_only" {
		t.Fatalf("unexpected remote video manifest: %+v\nraw:\n%s", rdoc.Data, rr.Stdout)
	}
}

func TestMultiShardVoicesResourcePackedKeyRotationAndNonMD5Isolation(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	const (
		acctID     = "wxid_archroot"
		acctFolder = acctID + "_a206"
		chatUser   = "wxid_archpeer"
		groupChat  = "archteam@chatroom"
		bobUser    = "wxid_archbob"
		codeOld    = uint64(101010101)
		codeNew    = uint64(202020202)
		resImgID   = "aaaa0000bbbb1111cccc2222dddd3333"
		rotImgID   = "eeee4444ffff55550000666611117777"
		grpImgID   = "88889999aaaabbbbccccddddeeeeffff"
		recDirA    = "rec_nomd5_a"
		recDirB    = "rec_nomd5_b"
	)

	resImgPlain := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x41}, 120-4)...)
	rotImgPlain := append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}, bytes.Repeat([]byte{0x42}, 140-8)...)
	nomd5ImgA := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x51}, 90-4)...)
	nomd5ImgB := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x52}, 96-4)...)
	amrShard0 := []byte("#!AMR\nvoice-from-media-0")
	amrShard1 := []byte("#!AMR\nvoice-from-media-1")

	fwdNoMD5 := func(title string) string {
		return `<msg><appmsg><title>` + title + `</title><type>19</type><recorditem><![CDATA[<recordinfo><title>` + title + `</title><datalist count="1">` +
			`<dataitem datatype="2" dataid="0"><sourcename>Peer</sourcename><sourcetime>2026-04-16 09:00</sourcetime></dataitem>` +
			`</datalist></recordinfo>]]></recorditem></appmsg></msg>`
	}

	accountParent := paths.DocumentsAccountFilesDir(e.Home)
	dbDir := filepath.Join(accountParent, acctFolder, "db_storage")
	b := &fixtureBuilder{dbDir: dbDir, keys: keys.KeyMap{}}

	t1 := ts("2026-04-16 08:00:00") // shard 0, local_id=1 (voice in media_0.db)
	t2 := ts("2026-04-16 08:05:00") // shard 0, local_id=2 (top-level image whose packed_info is ONLY in message_resource.db!)
	t3 := ts("2026-04-16 08:10:00") // shard 0, local_id=3 (forwarded record A with MD5-less dataid="0")
	t4 := ts("2026-04-16 09:00:00") // shard 1, local_id=1 (COLLIDING local_id=1! voice in media_1.db)
	t5 := ts("2026-04-16 09:05:00") // shard 1, local_id=2 (rotated kvcomm key image)
	t6 := ts("2026-04-16 09:10:00") // shard 1, local_id=3 (forwarded record B with MD5-less dataid="0")

	if err := b.create("contact/contact.db", func(d *db) {
		d.exec(`CREATE TABLE contact(
			id INTEGER PRIMARY KEY, username TEXT, local_type INTEGER, alias TEXT,
			encrypt_username TEXT, flag INTEGER, delete_flag INTEGER, verify_flag INTEGER,
			remark TEXT, remark_quan_pin TEXT, remark_pin_yin_initial TEXT, nick_name TEXT,
			pin_yin_initial TEXT, quan_pin TEXT, big_head_url TEXT, small_head_url TEXT,
			head_img_md5 TEXT, chat_room_notify INTEGER, is_in_chat_room INTEGER,
			description TEXT, extra_buffer BLOB, chat_room_type INTEGER)`)
		d.exec(`INSERT INTO contact(id, username, local_type, alias, flag, delete_flag, verify_flag, remark, nick_name)
			VALUES (1, ?, 1, '', 3, 0, 0, '', 'ArchPeer'),
			       (2, ?, 1, '', 1, 0, 0, '', 'Self'),
			       (3, ?, 2, '', 1, 0, 0, '', 'ArchTeam'),
			       (4, ?, 1, '', 3, 0, 0, '', 'ArchBob')`, chatUser, acctID, groupChat, bobUser)
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.create("session/session.db", func(d *db) {
		d.exec(`CREATE TABLE SessionTable(username TEXT PRIMARY KEY, type INTEGER, unread_count INTEGER,
			summary TEXT, status INTEGER, last_timestamp INTEGER, sort_timestamp INTEGER)`)
		d.exec(`INSERT INTO SessionTable(username, type, unread_count, summary, status, last_timestamp, sort_timestamp)
			VALUES (?, 0, 0, '', 0, ?, ?), (?, 0, 0, '', 0, ?, ?)`, chatUser, t6, t6, groupChat, t6, t6)
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.create("message/message_0.db", func(d *db) {
		ids := createShard(d, []string{chatUser, acctID, groupChat, bobUser})
		insertMessages(d, ids, chatUser, []msg{
			{1, 34, t1, chatUser, `<msg><voicemsg endflag="1" voicelength="2000"/></msg>`, nil, nil},
			{2, 3, t2, chatUser, `<msg><img length="120"/></msg>`, nil, nil}, // NULL packed_info_data in message_0.db!
			{3, 19<<32 | 49, t3, chatUser, fwdNoMD5("Bundle A"), nil, packedRecord(recDirA)},
		})
		// Group message from ArchBob WITHOUT "wxid_archbob:\n" body prefix (packed-only image):
		// must attribute Sender="ArchBob", NEVER "Me"!
		insertMessages(d, ids, groupChat, []msg{
			{1, 3, t2, bobUser, "", nil, packedImage(grpImgID)},
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.create("message/message_1.db", func(d *db) {
		ids := createShard(d, []string{chatUser, acctID})
		insertMessages(d, ids, chatUser, []msg{
			{1, 34, t4, chatUser, `<msg><voicemsg endflag="1" voicelength="3000"/></msg>`, nil, nil}, // colliding local_id=1!
			{2, 3, t5, chatUser, `<msg><img length="140"/></msg>`, nil, packedImage(rotImgID)},
			{3, 19<<32 | 49, t6, chatUser, fwdNoMD5("Bundle B"), nil, packedRecord(recDirB)},
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.create("message/message_resource.db", func(d *db) {
		fillResources(d)
		d.exec(`INSERT INTO ChatName2Id(rowid, user_name, update_time) VALUES (1, ?, 0)`, chatUser)
		d.exec(`INSERT INTO MessageResourceInfo(chat_id, message_create_time, message_local_id, packed_info)
			VALUES (1, ?, 2, ?)`, t2, packedImage(resImgID))
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.create("message/media_0.db", func(d *db) {
		d.exec(`CREATE TABLE Name2Id(user_name TEXT)`)
		d.exec(`INSERT INTO Name2Id(rowid, user_name) VALUES (1, ?)`, chatUser)
		d.exec(`CREATE TABLE VoiceInfo(chat_name_id INTEGER, create_time INTEGER, local_id INTEGER, svr_id INTEGER, voice_data BLOB)`)
		d.exec(`INSERT INTO VoiceInfo(chat_name_id, create_time, local_id, svr_id, voice_data) VALUES (1, ?, 1, 9001, ?)`, t1, amrShard0)
		// Empty voice_data placeholder row must NOT abort `tg export`!
		d.exec(`INSERT INTO VoiceInfo(chat_name_id, create_time, local_id, svr_id, voice_data) VALUES (1, ?, 999, 9999, NULL)`, t1+1)
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.create("message/media_1.db", func(d *db) {
		d.exec(`CREATE TABLE Name2Id(user_name TEXT)`)
		d.exec(`INSERT INTO Name2Id(rowid, user_name) VALUES (1, ?)`, chatUser)
		d.exec(`CREATE TABLE VoiceInfo(chat_name_id INTEGER, create_time INTEGER, local_id INTEGER, svr_id INTEGER, voice_data BLOB)`)
		d.exec(`INSERT INTO VoiceInfo(chat_name_id, create_time, local_id, svr_id, voice_data) VALUES (1, ?, 1, 9002, ?)`, t4, amrShard1)
	}); err != nil {
		t.Fatal(err)
	}
	stateDB := filepath.Join(accountParent, acctFolder+"-state.db")
	if err := writeStateDB(stateDB, dbDir, b.keys); err != nil {
		t.Fatal(err)
	}

	// Lay out BOTH rotated kvcomm key codes (codeOld and codeNew) + cached media.
	accountBase := filepath.Join(accountParent, acctFolder)
	kvDir := filepath.Join(accountBase, "net", "kvcomm")
	if runtime.GOOS != "windows" {
		kvDir = paths.KVCommCandidateDirsForAccount(e.Home, accountBase)[0]
	}
	if err := os.MkdirAll(kvDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, code := range []uint64{codeOld, codeNew} {
		if err := os.WriteFile(filepath.Join(kvDir, fmt.Sprintf("key_%d_0_1_1700000000_1_3600_input.statistic", code)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	chatSum := md5.Sum([]byte(chatUser))
	attachApr := filepath.Join(accountBase, "msg", "attach", hex.EncodeToString(chatSum[:]), "2026-04")
	for path, data := range map[string][]byte{
		filepath.Join(attachApr, "Img", resImgID+".dat"):     v2EncryptForTest(codeOld, acctID, resImgPlain),
		filepath.Join(attachApr, "Img", rotImgID+".dat"):     v2EncryptForTest(codeNew, acctID, rotImgPlain),
		filepath.Join(attachApr, "Rec", recDirA, "Img", "0"): v2EncryptForTest(codeOld, acctID, nomd5ImgA),
		filepath.Join(attachApr, "Rec", recDirB, "Img", "0"): v2EncryptForTest(codeNew, acctID, nomd5ImgB),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Group unprefixed row attributes to ArchBob, NOT Me.
	grpMsgs := e.run(t, "messages", groupChat, "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	grpMsgs.stdoutHas(t, "ArchBob: [img:"+grpImgID+"]")
	if strings.Contains(grpMsgs.Stdout, "Me: [img:") {
		t.Fatalf("unprefixed group member message misattributed to Me:\n%s", grpMsgs.Stdout)
	}

	// 2. `tg messages` and `tg query --contains` see resImgID hydrated from message_resource.db!
	chatMsgs := e.run(t, "messages", chatUser, "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	chatMsgs.stdoutHas(t, "[img:"+resImgID+"]", "[img:"+rotImgID+"]")
	qr := e.run(t, "query", "--session", chatUser, "--contains", resImgID, "--format", "json", "--fields", "body",
		"--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	if strings.Count(qr.Stdout, "\n") != 1 {
		t.Fatalf("query --contains %s missed message_resource.db packed_info:\n%s", resImgID, qr.Stdout)
	}

	// 3. `tg media` decrypts BOTH rotated-key images in a single invocation!
	mediaOut := filepath.Join(e.Tmp, "arch-media")
	e.run(t, "media", chatUser, resImgID, rotImgID, "--output", mediaOut, "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	assertFile(t, filepath.Join(mediaOut, resImgID+".jpg"), resImgPlain, 0o600)
	assertFile(t, filepath.Join(mediaOut, rotImgID+".png"), rotImgPlain, 0o600)

	// 4. `tg export --json` exports:
	//    - resImgID (hydrated from message_resource.db, decrypted with codeOld)
	//    - rotImgID (decrypted with codeNew)
	//    - BOTH MD5-less dataid="0" forwarded images from Bundle A and Bundle B without collision!
	//    - BOTH voices from media_0.db and media_1.db despite colliding local_id=1, surviving empty placeholder row 999!
	exportOut := filepath.Join(e.Tmp, "arch-export")
	er := e.run(t, "export", chatUser, "--output", exportOut, "--json", "--db-dir", dbDir, "--state-db", stateDB).mustSucceed(t)
	assertFile(t, filepath.Join(exportOut, "media", resImgID+".jpg"), resImgPlain, 0)
	assertFile(t, filepath.Join(exportOut, "media", rotImgID+".png"), rotImgPlain, 0)

	var doc struct {
		Success bool `json:"success"`
		Data    struct {
			MediaCount int `json:"media_count"`
			Media      []struct {
				Status       string `json:"status"`
				Category     string `json:"category"`
				MessageIndex int    `json:"message_index"`
				MediaID      string `json:"media_id"`
				Name         string `json:"name"`
			} `json:"media"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(er.Stdout), &doc); err != nil {
		t.Fatalf("export --json: %v\n%s", err, er.Stdout)
	}
	// 6 exported files: resImgID, rotImgID, 2 distinct dataid="0" forwarded images, and 2 voices (media_0 + media_1).
	if !doc.Success || doc.Data.MediaCount != 6 {
		t.Fatalf("expected 6 exported media files, got %+v\nraw:\n%s", doc.Data, er.Stdout)
	}
	exportedVoices := map[int]string{}
	exportedNoMD5Imgs := map[int]string{}
	for _, it := range doc.Data.Media {
		if it.Status != "exported" {
			continue
		}
		if it.Category == "voice" {
			exportedVoices[it.MessageIndex] = it.Name
		}
		if it.Category == "image" && it.MediaID == "0" {
			exportedNoMD5Imgs[it.MessageIndex] = it.Name
		}
	}
	if len(exportedVoices) != 2 || exportedVoices[0] == "" || exportedVoices[3] == "" {
		t.Fatalf("multi-shard voices not matched to message indices 0 and 3: %+v", doc.Data.Media)
	}
	assertFile(t, filepath.Join(exportOut, "media", exportedVoices[0]), amrShard0, 0)
	assertFile(t, filepath.Join(exportOut, "media", exportedVoices[3]), amrShard1, 0)

	if len(exportedNoMD5Imgs) != 2 || exportedNoMD5Imgs[2] == "" || exportedNoMD5Imgs[5] == "" || exportedNoMD5Imgs[2] == exportedNoMD5Imgs[5] {
		t.Fatalf("MD5-less dataid=0 forwarded images collided or dropped: %+v", doc.Data.Media)
	}
	assertFile(t, filepath.Join(exportOut, "media", exportedNoMD5Imgs[2]), nomd5ImgA, 0)
	assertFile(t, filepath.Join(exportOut, "media", exportedNoMD5Imgs[5]), nomd5ImgB, 0)
}
