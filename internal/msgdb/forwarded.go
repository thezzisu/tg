package msgdb

import (
	"slices"
	"strings"

	"github.com/thezzisu/tg/v2/internal/decode"
	"github.com/thezzisu/tg/v2/internal/sqlcipher"
	"github.com/thezzisu/tg/v2/internal/store"
)

const resourceDB = "message/message_resource.db"

// ForwardedImageRecord pairs one embedded image from a forwarded chat-history
// message with the outer message metadata needed to locate its Rec cache file.
type ForwardedImageRecord struct {
	CreateTime int64
	LocalID    int64
	RecordDir  string
	Image      decode.ForwardedImage
}

// ForwardedVideoRecord pairs one embedded video from a forwarded chat-history
// message with the outer message metadata needed to locate its Rec MP4 and
// cover cache files.
type ForwardedVideoRecord struct {
	CreateTime int64
	LocalID    int64
	RecordDir  string
	Video      decode.ForwardedVideo
}

// ForwardedStickerRecord pairs one top-level or embedded sticker with the
// outer message metadata needed to locate and decrypt its cached copy.
type ForwardedStickerRecord struct {
	CreateTime int64
	LocalID    int64
	RecordDir  string
	Sticker    decode.ForwardedSticker
}

// TopLevelImageRecord pairs one top-level image attachment with its integrity
// bounds from message XML.
type TopLevelImageRecord struct {
	ID        string
	FullMD5   string
	HDSize    uint64
	DataSize  uint64
	RawSize   uint64
	ThumbSize uint64
}

// TopLevelVideoRecord pairs one top-level video attachment with its integrity
// bounds from message XML.
type TopLevelVideoRecord struct {
	ID        string
	FullMD5   string
	RawMD5    string
	DataSize  uint64
	RawSize   uint64
	ThumbSize uint64
}

// ForwardedMedia holds all top-level and embedded images, videos, and stickers
// extracted from a session's messages for `tg media` lookup and integrity
// verification.
type ForwardedMedia struct {
	TopImages []TopLevelImageRecord
	TopVideos []TopLevelVideoRecord
	Images    []ForwardedImageRecord
	Videos    []ForwardedVideoRecord
	Stickers  []ForwardedStickerRecord
}

// ReadForwardedImages scans a session's forwarded chat-history rows (newest
// first) and extracts every embedded image item together with its Rec
// attachment directory name.
func ReadForwardedImages(st *store.Store, username string, jobs int) ([]ForwardedImageRecord, error) {
	m, err := ReadForwardedMedia(st, username, jobs)
	if err != nil {
		return nil, err
	}
	return m.Images, nil
}

// ReadForwardedMedia scans a session's media and forwarded chat-history rows
// (newest first) via decode.ExtractAttachments, extracting integrity bounds and
// Rec attachment directories for `tg media`.
func ReadForwardedMedia(st *store.Store, username string, jobs int) (ForwardedMedia, error) {
	rows, err := ReadSession(st, username, jobs, SessionOptions{
		ScanOptions: ScanOptions{
			BodyLike:    []string{"<recorditem", "<emoji", "<img", "<video"},
			BodyLikeAny: true,
			Order:       Newest,
		},
	})
	if err != nil {
		return ForwardedMedia{}, err
	}

	type pendingRow struct {
		createTime  int64
		localID     int64
		hasLocalID  bool
		recordDir   string
		attachments []decode.Attachment
	}
	var pending []pendingRow
	for _, row := range rows.Rows {
		atts := decode.ExtractAttachments(decode.Raw{
			LocalType: row.LocalType,
			Body:      row.Body,
			Packed:    row.Packed,
		})
		if len(atts) == 0 {
			continue
		}
		hasForwarded := false
		keep := false
		for _, a := range atts {
			switch {
			case a.Forwarded && (a.Kind == decode.AttachmentImage || a.Kind == decode.AttachmentVideo || a.Kind == decode.AttachmentSticker):
				hasForwarded = true
				keep = true
			case !a.Forwarded && a.Kind == decode.AttachmentSticker && a.FullMD5 != "":
				keep = true
			case !a.Forwarded && (a.Kind == decode.AttachmentImage || a.Kind == decode.AttachmentVideo) && a.ID != "":
				keep = true
			}
		}
		if !keep {
			continue
		}
		var dir string
		if hasForwarded {
			dir = decode.ExtractRecordDir(row.Packed)
		}
		pending = append(pending, pendingRow{
			createTime:  row.CreateTime,
			localID:     row.LocalID,
			hasLocalID:  row.HasLocalID,
			recordDir:   dir,
			attachments: atts,
		})
	}
	if len(pending) == 0 {
		return ForwardedMedia{}, nil
	}

	var out ForwardedMedia
	for _, p := range pending {
		dir := p.recordDir
		var lid int64
		if p.hasLocalID {
			lid = p.localID
		}
		for _, a := range p.attachments {
			switch {
			case !a.Forwarded && a.Kind == decode.AttachmentImage && a.ID != "":
				out.TopImages = append(out.TopImages, TopLevelImageRecord{
					ID:        a.ID,
					FullMD5:   a.FullMD5,
					HDSize:    a.HDSize,
					DataSize:  a.DataSize,
					RawSize:   a.RawSize,
					ThumbSize: a.ThumbSize,
				})
			case !a.Forwarded && a.Kind == decode.AttachmentVideo && a.ID != "":
				out.TopVideos = append(out.TopVideos, TopLevelVideoRecord{
					ID:        a.ID,
					FullMD5:   a.FullMD5,
					RawMD5:    a.RawMD5,
					DataSize:  a.DataSize,
					RawSize:   a.RawSize,
					ThumbSize: a.ThumbSize,
				})
			case a.Forwarded && a.Kind == decode.AttachmentImage && a.ID != "":
				out.Images = append(out.Images, ForwardedImageRecord{
					CreateTime: p.createTime,
					LocalID:    lid,
					RecordDir:  dir,
					Image: decode.ForwardedImage{
						ID:           a.ID,
						FullMD5:      a.FullMD5,
						ThumbFullMD5: a.ThumbFullMD5,
						DataID:       a.DataID,
						Slot:         a.Slot,
						DataSize:     a.DataSize,
						ThumbSize:    a.ThumbSize,
					},
				})
			case a.Forwarded && a.Kind == decode.AttachmentVideo:
				out.Videos = append(out.Videos, ForwardedVideoRecord{
					CreateTime: p.createTime,
					LocalID:    lid,
					RecordDir:  dir,
					Video: decode.ForwardedVideo{
						DataType:     a.DataType,
						Slot:         a.Slot,
						FullMD5:      a.FullMD5,
						ThumbFullMD5: a.ThumbFullMD5,
						DataID:       a.DataID,
						DataSize:     a.DataSize,
						ThumbSize:    a.ThumbSize,
						DataFmt:      a.Ext,
						Duration:     a.Duration,
						Title:        a.Title,
					},
				})
			case a.Kind == decode.AttachmentSticker && (a.FullMD5 != "" || a.ID != ""):
				out.Stickers = append(out.Stickers, ForwardedStickerRecord{
					CreateTime: p.createTime,
					LocalID:    lid,
					RecordDir:  dir,
					Sticker: decode.ForwardedSticker{
						Slot:         a.Slot,
						ID:           a.ID,
						MD5:          a.FullMD5,
						ThumbFullMD5: a.ThumbFullMD5,
						DataID:       a.DataID,
						AESKey:       a.Sticker.AESKey,
						DataSize:     a.DataSize,
						ThumbSize:    a.ThumbSize,
						DataFmt:      a.Ext,
						Title:        a.Title,
					},
				})
			}
		}
	}
	return out, nil
}

func rowMayUsePackedInfo(r Row) bool {
	switch decode.TypeOf(r.LocalType) {
	case decode.TypeImage, decode.TypeVoice, decode.TypeVideo, decode.TypeLink, decode.TypeFile:
		return true
	case decode.TypeSystem, decode.TypeRevoke:
		return false
	default:
		return strings.Contains(r.Body, "<")
	}
}

type lidTimeKey struct {
	localID    int64
	createTime int64
}

// HydrateResourcePacked fills missing Row.Packed blobs from
// message/message_resource.db for media, file, voice, and forwarded-record rows
// whose own message table packed_info_data column is NULL or empty. It matches
// (message_local_id, message_create_time) first when available to avoid
// cross-shard local_id collisions, failing open if resource tables are absent.
func HydrateResourcePacked(st *store.Store, username string, rows []Row) {
	if st == nil || username == "" || len(rows) == 0 || !st.Has(resourceDB) {
		return
	}
	var missingIDs []int64
	for _, r := range rows {
		if len(r.Packed) == 0 && r.HasLocalID && r.LocalID > 0 && rowMayUsePackedInfo(r) {
			missingIDs = append(missingIDs, r.LocalID)
		}
	}
	if len(missingIDs) == 0 {
		return
	}

	byTime, byID := loadResourcePackedBlobs(st, username, missingIDs)
	if len(byTime) == 0 && len(byID) == 0 {
		return
	}
	for i := range rows {
		r := &rows[i]
		if len(r.Packed) > 0 || !r.HasLocalID || r.LocalID <= 0 {
			continue
		}
		if r.CreateTime > 0 {
			if blob, ok := byTime[lidTimeKey{localID: r.LocalID, createTime: r.CreateTime}]; ok {
				r.Packed = blob
				continue
			}
		}
		if blob, ok := byID[r.LocalID]; ok {
			r.Packed = blob
		}
	}
}

func loadResourcePackedBlobs(st *store.Store, username string, localIDs []int64) (map[lidTimeKey][]byte, map[int64][]byte) {
	if st == nil || username == "" || len(localIDs) == 0 || !st.Has(resourceDB) {
		return nil, nil
	}
	conn, err := st.Open(resourceDB)
	if err != nil {
		return nil, nil
	}
	defer conn.Close()

	if ok, err := conn.TableExists("ChatName2Id"); err != nil || !ok {
		return nil, nil
	}
	if ok, err := conn.TableExists("MessageResourceInfo"); err != nil || !ok {
		return nil, nil
	}

	var chatID int64
	found, err := conn.QueryRow("SELECT rowid FROM ChatName2Id WHERE user_name = ?1", []any{username}, func(s *sqlcipher.Stmt) error {
		chatID = s.ColumnInt64(0)
		return nil
	})
	if err != nil || !found {
		return nil, nil
	}

	hasCreateTime := false
	_ = conn.Query("PRAGMA table_info('MessageResourceInfo')", nil, func(s *sqlcipher.Stmt) error {
		if strings.EqualFold(s.ColumnText(1), "message_create_time") {
			hasCreateTime = true
		}
		return nil
	})

	ids := slices.Clone(localIDs)
	slices.Sort(ids)
	ids = slices.Compact(ids)

	byTime := map[lidTimeKey][]byte{}
	byID := map[int64][]byte{}
	idCount := map[int64]int{}
	const batchSize = 500
	for start := 0; start < len(ids); start += batchSize {
		batch := ids[start:min(start+batchSize, len(ids))]
		args := make([]any, 0, 1+len(batch))
		args = append(args, chatID)
		for _, id := range batch {
			args = append(args, id)
		}
		cols := "message_local_id, 0, packed_info"
		if hasCreateTime {
			cols = "message_local_id, COALESCE(message_create_time, 0), packed_info"
		}
		sql := "SELECT " + cols + " FROM MessageResourceInfo WHERE chat_id = ? AND message_local_id IN (" + placeholders(len(batch)) + ") ORDER BY message_id ASC"
		_ = conn.Query(sql, args, func(s *sqlcipher.Stmt) error {
			lid := s.ColumnInt64(0)
			ct := s.ColumnInt64(1)
			blob := s.ColumnBlob(2)
			if len(blob) == 0 {
				return nil
			}
			cp := slices.Clone(blob)
			if ct > 0 {
				byTime[lidTimeKey{localID: lid, createTime: ct}] = cp
			}
			idCount[lid]++
			byID[lid] = cp
			return nil
		})
	}
	// If multiple shards produced distinct timestamped entries under the same
	// local_id, require exact timestamp matching rather than an arbitrary last write.
	for lid, n := range idCount {
		if n > 1 && len(byTime) > 0 {
			delete(byID, lid)
		}
	}
	return byTime, byID
}

// LoadResourceRecordDirs resolves forwarded-record attachment directory names
// from message/message_resource.db for localIDs when a message row's own
// packed_info_data column is empty. It fails open when the resource database
// or tables are unavailable.
func LoadResourceRecordDirs(st *store.Store, username string, localIDs []int64) map[int64]string {
	_, byID := loadResourcePackedBlobs(st, username, localIDs)
	if len(byID) == 0 {
		return nil
	}
	out := map[int64]string{}
	for lid, blob := range byID {
		if dir := decode.ExtractRecordDir(blob); dir != "" {
			out[lid] = dir
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
