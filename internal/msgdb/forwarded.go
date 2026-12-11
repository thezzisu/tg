package msgdb

import (
	"slices"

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
	var missingLocalIDs []int64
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
			if dir == "" && row.HasLocalID && row.LocalID > 0 {
				missingLocalIDs = append(missingLocalIDs, row.LocalID)
			}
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

	var fallbackDirs map[int64]string
	if len(missingLocalIDs) > 0 {
		fallbackDirs = LoadResourceRecordDirs(st, username, missingLocalIDs)
	}

	var out ForwardedMedia
	for _, p := range pending {
		dir := p.recordDir
		if dir == "" && p.hasLocalID && fallbackDirs != nil {
			dir = fallbackDirs[p.localID]
		}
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

// LoadResourceRecordDirs resolves forwarded-record attachment directory names
// from message/message_resource.db for localIDs when a message row's own
// packed_info_data column is empty. It fails open when the resource database
// or tables are unavailable.
func LoadResourceRecordDirs(st *store.Store, username string, localIDs []int64) map[int64]string {
	if st == nil || username == "" || len(localIDs) == 0 || !st.Has(resourceDB) {
		return nil
	}
	conn, err := st.Open(resourceDB)
	if err != nil {
		return nil
	}
	defer conn.Close()

	if ok, err := conn.TableExists("ChatName2Id"); err != nil || !ok {
		return nil
	}
	if ok, err := conn.TableExists("MessageResourceInfo"); err != nil || !ok {
		return nil
	}

	var chatID int64
	found, err := conn.QueryRow("SELECT rowid FROM ChatName2Id WHERE user_name = ?1", []any{username}, func(s *sqlcipher.Stmt) error {
		chatID = s.ColumnInt64(0)
		return nil
	})
	if err != nil || !found {
		return nil
	}

	ids := slices.Clone(localIDs)
	slices.Sort(ids)
	ids = slices.Compact(ids)

	out := map[int64]string{}
	const batchSize = 500
	for start := 0; start < len(ids); start += batchSize {
		batch := ids[start:min(start+batchSize, len(ids))]
		args := make([]any, 0, 1+len(batch))
		args = append(args, chatID)
		for _, id := range batch {
			args = append(args, id)
		}
		sql := "SELECT message_local_id, packed_info FROM MessageResourceInfo WHERE chat_id = ? AND message_local_id IN (" + placeholders(len(batch)) + ") ORDER BY message_id ASC"
		_ = conn.Query(sql, args, func(s *sqlcipher.Stmt) error {
			lid := s.ColumnInt64(0)
			if dir := decode.ExtractRecordDir(s.ColumnBlob(1)); dir != "" {
				out[lid] = dir
			}
			return nil
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
