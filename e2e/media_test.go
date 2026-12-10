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
		mainImgID   = "2371d5af5952ac8a4804ef7192ec0e1d"
		nestedImgID = "11112222333344445555666677778888"
		kvCode      = uint64(1020215821)
	)

	mainJPEG := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x5a}, 98257-4)...)
	thumbJPEG := append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, bytes.Repeat([]byte{0x3c}, 4223-4)...)
	pdfBytes := []byte("%PDF-1.7 forwarded spec doc\n")
	pdfSum := md5.Sum(pdfBytes)
	fileMD5 := hex.EncodeToString(pdfSum[:])

	recordXML := `<msg><appmsg><title>Project Chat History</title><type>19</type><recorditem><![CDATA[<recordinfo><title>Project Chat History</title><datalist count="4">` +
		`<dataitem datatype="1" dataid="d0"><sourcename>Peer</sourcename><sourcetime>2026-04-10 09:00</sourcetime><datadesc>intro note</datadesc></dataitem>` +
		`<dataitem datatype="8" dataid="d1"><sourcename>Peer</sourcename><sourcetime>2026-04-10 09:01</sourcetime><datatitle>spec.pdf</datatitle><datafmt>pdf</datafmt><fullmd5>` + fileMD5 + `</fullmd5><datasize>28</datasize></dataitem>` +
		`<dataitem datatype="2" dataid="d2"><sourcename>Peer</sourcename><sourcetime>2026-04-10 09:02</sourcetime><fullmd5>` + mainImgID + `</fullmd5><thumbfullmd5>99999999999999999999999999999999</thumbfullmd5><datasize>98257</datasize><thumbsize>4223</thumbsize></dataitem>` +
		`<dataitem datatype="17" dataid="d3"><sourcename>Peer</sourcename><sourcetime>2026-04-10 09:03</sourcetime><recordxml><recordinfo><title>Nested History</title><datalist count="1">` +
		`<dataitem datatype="2" dataid="n0"><sourcename>Carol</sourcename><sourcetime>2026-04-09 18:00</sourcetime><fullmd5>` + nestedImgID + `</fullmd5><thumbsize>4223</thumbsize></dataitem>` +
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
