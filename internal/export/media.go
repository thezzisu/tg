package export

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/thezzisu/tg/v2/internal/decode"
	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/logx"
	"github.com/thezzisu/tg/v2/internal/media"
	"github.com/thezzisu/tg/v2/internal/par"
	"github.com/thezzisu/tg/v2/internal/store"
	"github.com/thezzisu/tg/v2/internal/voice"
)

// MediaKind is the state of one media item in the export pipeline.
type MediaKind int

const (
	// MediaWritten: the file is at Path.
	MediaWritten MediaKind = iota
	// MediaNeedsJPEG: an HEVC picture waits for the JPEG stage, which
	// writes it to Path. No outcome leaves exportMedia in this state.
	MediaNeedsJPEG
	// MediaSkippedEncrypted: a V2-encrypted file that could not be
	// decrypted because media keys were unavailable; nothing was written.
	MediaSkippedEncrypted
	// MediaMissing: referenced by a message, but absent from the local cache.
	MediaMissing
	// MediaAmbiguous: multiple distinct cached files matched and could not
	// be disambiguated safely; nothing was written.
	MediaAmbiguous
	// MediaRemoteOnly: a cloud-hosted video feed card (e.g. finderFeed) that
	// matches `query --has video` by design but carries no local file attachment.
	MediaRemoteOnly
	// MediaFailed: Err says why nothing was written.
	MediaFailed
)

// StatusString is the machine-readable status label emitted by `tg export --json`.
func (k MediaKind) StatusString() string {
	switch k {
	case MediaWritten:
		return "exported"
	case MediaMissing:
		return "missing"
	case MediaAmbiguous:
		return "ambiguous"
	case MediaSkippedEncrypted:
		return "skipped_encrypted"
	case MediaRemoteOnly:
		return "remote_only"
	default:
		return "failed"
	}
}

// provenance links an attachment outcome back to the message (and optional
// forwarded-record slot) that referenced it.
type provenance struct {
	Category          string
	MessageIndex      int
	LocalID           int64
	Timestamp         int64
	ForwardedSlot     string
	ForwardedDataType int64
	MediaID           string
	OriginalName      string
	ExpectedSize      uint64
	Format            string
	Duration          uint32
}

// MediaOutcome is what happened to one media or attachment item.
type MediaOutcome struct {
	Index             int
	Kind              MediaKind
	Path              string
	Err               error
	Category          string
	MessageIndex      int
	LocalID           int64
	Timestamp         int64
	ForwardedSlot     string
	ForwardedDataType int64
	MediaID           string
	OriginalName      string
	ExpectedSize      uint64
	Format            string
	Duration          uint32

	sticker bool
	hevc    []byte
}

func outcomeFrom(index int, kind MediaKind, path string, err error, p provenance) MediaOutcome {
	return MediaOutcome{
		Index:             index,
		Kind:              kind,
		Path:              path,
		Err:               err,
		Category:          p.Category,
		MessageIndex:      p.MessageIndex,
		LocalID:           p.LocalID,
		Timestamp:         p.Timestamp,
		ForwardedSlot:     p.ForwardedSlot,
		ForwardedDataType: p.ForwardedDataType,
		MediaID:           p.MediaID,
		OriginalName:      p.OriginalName,
		ExpectedSize:      p.ExpectedSize,
		Format:            p.Format,
		Duration:          p.Duration,
	}
}

// jpegDone moves a MediaNeedsJPEG outcome to Written or Failed.
func (m *MediaOutcome) jpegDone(jpeg []byte, err error) {
	if m.Kind != MediaNeedsJPEG {
		panic("jpegDone on an outcome that is not waiting for JPEG")
	}
	m.hevc = nil
	if err == nil {
		if werr := os.WriteFile(m.Path, jpeg, 0o644); werr != nil {
			err = fmt.Errorf("write %s: %w", m.Path, werr)
		}
	}
	if err != nil {
		m.Kind, m.Path, m.Err = MediaFailed, "", err
		return
	}
	m.Kind = MediaWritten
}

// mediaSources is the local media cache of one chat, when present.
type mediaSources struct {
	base  string
	ok    bool
	index *media.Index
	cache *media.Cache
}

func findMediaSources(e env.Env, dbDir, accountID, username string, jobs int) mediaSources {
	base, ok := media.FindBaseForAccount(e.ClientPaths(), dbDir, accountID)
	if !ok {
		return mediaSources{}
	}
	return mediaSources{
		base:  base,
		ok:    true,
		index: media.LoadIndex(base, username, []media.Category{media.Image, media.Video}, jobs),
		cache: media.NewCacheAtBase(e, base, username, ""),
	}
}

// jobKind is what a media job exports.
type jobKind int

const (
	jobCached jobKind = iota
	jobForwardedVideo
	jobSticker
)

type mediaCandidate struct {
	path     string
	wantSize uint64
	altSize  uint64
	wantMD5  string
	altMD5   string
	fallback bool
}

// mediaJob is one planned media export, numbered from 1.
type mediaJob struct {
	index       int
	order       int
	kind        jobKind
	srcs        []string // candidate source paths in quality fallback order
	cands       []mediaCandidate
	allFallback bool
	category    media.Category
	stem        string
	wantSize    uint64
	wantMD5     string
	sticker     decode.StickerInfo
	prov        provenance
}

type plannedEntry struct {
	order   int
	outcome MediaOutcome
}

type mediaPlan struct {
	total   int
	jobs    []mediaJob
	skipped []plannedEntry
}

func messageAttachments(m message) []decode.Attachment {
	if m.attachments != nil {
		return m.attachments
	}
	return decode.ExtractAttachments(decode.Raw{
		LocalType: m.Type,
		Body:      m.rawBody,
		Packed:    m.packed,
	})
}

// planMedia inspects every attachment across msgs via decode.ExtractAttachments,
// numbering exportable jobs from 1 in export order (images, videos, stickers,
// files) and recording explicit missing or ambiguous entries for uncached or
// conflicting items.
func planMedia(msgs []message, src mediaSources, username string) mediaPlan {
	var plan mediaPlan
	nextOrder := func() int {
		o := plan.total
		plan.total++
		return o
	}
	usedStems := map[string]bool{}
	addJob := func(j mediaJob) {
		j.index = len(plan.jobs) + 1
		if j.stem != "" {
			stem := j.stem
			for n := 2; usedStems[strings.ToLower(stem)]; n++ {
				stem = fmt.Sprintf("%s_%d", j.stem, n)
			}
			j.stem = stem
			usedStems[strings.ToLower(stem)] = true
		}
		j.order = nextOrder()
		plan.jobs = append(plan.jobs, j)
	}
	addSkipped := func(kind MediaKind, err error, p provenance) {
		plan.skipped = append(plan.skipped, plannedEntry{
			order:   nextOrder(),
			outcome: outcomeFrom(0, kind, "", err, p),
		})
	}
	missingErr := errors.New("not in the local cache")
	if !src.ok {
		missingErr = errors.New("local media cache directory not found")
	}

	perMsg := make([][]decode.Attachment, len(msgs))
	forwardedImagesByID := map[string][]media.ForwardedRef{}
	forwardedVideosByMD5 := map[string][]media.ForwardedRef{}
	forwardedCoversByMD5 := map[string][]media.ForwardedRef{}

	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		atts := messageAttachments(m)
		perMsg[i] = atts
		if len(atts) == 0 {
			continue
		}
		recordDir := m.recordDir
		if recordDir == "" {
			recordDir = decode.ExtractRecordDir(m.packed)
		}
		month := messageMonth(m)
		for _, a := range atts {
			if !a.Forwarded {
				continue
			}
			switch a.Kind {
			case decode.AttachmentImage:
				if media.IsMediaID(a.ID) {
					forwardedImagesByID[a.ID] = append(forwardedImagesByID[a.ID], media.ForwardedRef{
						Kind:      media.ForwardedImageKind,
						RecordDir: recordDir,
						LocalID:   m.localID,
						Month:     month,
						Slot:      a.Slot,
						DataSize:  a.DataSize,
						ThumbSize: a.ThumbSize,
						FullMD5:   a.FullMD5,
						ThumbMD5:  a.ThumbFullMD5,
					})
				}
			case decode.AttachmentVideo:
				if media.IsMediaID(a.FullMD5) {
					forwardedVideosByMD5[a.FullMD5] = append(forwardedVideosByMD5[a.FullMD5], media.ForwardedRef{
						Kind:      media.ForwardedVideoKind,
						RecordDir: recordDir,
						LocalID:   m.localID,
						Month:     month,
						Slot:      a.Slot,
						DataFmt:   a.Ext,
						DataSize:  a.DataSize,
						FullMD5:   a.FullMD5,
					})
				}
			case decode.AttachmentVideoCover:
				if media.IsMediaID(a.ThumbFullMD5) {
					forwardedCoversByMD5[a.ThumbFullMD5] = append(forwardedCoversByMD5[a.ThumbFullMD5], media.ForwardedRef{
						Kind:      media.ForwardedVideoCoverKind,
						RecordDir: recordDir,
						LocalID:   m.localID,
						Month:     month,
						Slot:      a.Slot,
						ThumbSize: a.ThumbSize,
						ThumbMD5:  a.ThumbFullMD5,
					})
				}
			}
		}
	}

	// 1. Top-level and forwarded images.
	seenImages := map[string]bool{}
	for msgIdx, m := range msgs {
		for _, a := range perMsg[msgIdx] {
			if a.Kind != decode.AttachmentImage {
				continue
			}
			if !a.Forwarded {
				id := a.ID
				if id == "" || !fileSafeID(id) || seenImages[id] {
					continue
				}
				seenImages[id] = true
				expectedSize := a.HDSize
				if expectedSize == 0 {
					expectedSize = a.DataSize
				}
				prov := provenance{
					Category:     "image",
					MessageIndex: msgIdx,
					LocalID:      m.localID,
					Timestamp:    m.Timestamp,
					MediaID:      id,
					ExpectedSize: expectedSize,
				}
				if !src.ok {
					addSkipped(MediaMissing, missingErr, prov)
					continue
				}
				cands := resolveImageCandidates(src, id)
				if len(cands) == 0 {
					addSkipped(MediaMissing, missingErr, prov)
					continue
				}
				mcands := make([]mediaCandidate, len(cands))
				for i, p := range cands {
					ws, as, wm := media.TopImageBoundsForPath(p, a.FullMD5, a.HDSize, a.DataSize, a.RawSize, a.ThumbSize)
					mcands[i] = mediaCandidate{path: p, wantSize: ws, altSize: as, wantMD5: wm}
				}
				addJob(mediaJob{kind: jobCached, srcs: cands, cands: mcands, category: media.Image, stem: id, prov: prov})
				continue
			}

			if a.ID == "" || !fileSafeID(a.ID) {
				continue
			}
			imgDedupKey := a.ID
			imgStem := a.ID
			if !media.IsMediaID(a.ID) {
				slotTag := strings.ReplaceAll(a.Slot, "_", "-")
				imgDedupKey = fmt.Sprintf("fwd_img_%d_%s_%s", msgIdx, a.Slot, a.ID)
				imgStem = fmt.Sprintf("%s_Image_m%d_%s_%s", decode.SanitizeFilename(username), msgIdx+1, slotTag, a.ID)
			}
			if seenImages[imgDedupKey] {
				continue
			}
			seenImages[imgDedupKey] = true
			prov := provenance{
				Category:          "image",
				MessageIndex:      msgIdx,
				LocalID:           m.localID,
				Timestamp:         m.Timestamp,
				ForwardedSlot:     a.Slot,
				ForwardedDataType: a.DataType,
				MediaID:           a.ID,
				ExpectedSize:      a.DataSize,
			}
			if !src.ok {
				addSkipped(MediaMissing, missingErr, prov)
				continue
			}
			refs := forwardedImagesByID[a.ID]
			if !media.IsMediaID(a.ID) {
				recordDir := m.recordDir
				if recordDir == "" {
					recordDir = decode.ExtractRecordDir(m.packed)
				}
				refs = []media.ForwardedRef{{
					Kind:      media.ForwardedImageKind,
					RecordDir: recordDir,
					LocalID:   m.localID,
					Month:     messageMonth(m),
					Slot:      a.Slot,
					DataSize:  a.DataSize,
					ThumbSize: a.ThumbSize,
					FullMD5:   a.FullMD5,
					ThumbMD5:  a.ThumbFullMD5,
				}}
			}
			var cands []string
			var mcands []mediaCandidate
			seenCand := map[string]bool{}
			allFallback := true
			for _, loc := range src.cache.FindAllForwarded(refs, media.Original) {
				if seenCand[loc.Path] {
					continue
				}
				seenCand[loc.Path] = true
				cands = append(cands, loc.Path)
				mcands = append(mcands, mediaCandidate{
					path:     loc.Path,
					wantSize: loc.WantSize,
					wantMD5:  loc.WantMD5,
					fallback: loc.FallbackScan,
				})
				if !loc.FallbackScan {
					allFallback = false
				}
			}
			if src.index != nil && media.IsMediaID(a.ID) {
				for _, p := range src.index.FindAll(media.Image, a.ID) {
					if seenCand[p] {
						continue
					}
					seenCand[p] = true
					cands = append(cands, p)
					mcands = append(mcands, mediaCandidate{path: p, wantMD5: a.ID})
					allFallback = false
				}
			}
			if len(cands) == 0 {
				addSkipped(MediaMissing, missingErr, prov)
				continue
			}
			addJob(mediaJob{
				kind:        jobCached,
				srcs:        cands,
				cands:       mcands,
				allFallback: allFallback,
				category:    media.Image,
				stem:        imgStem,
				prov:        prov,
			})
		}
	}

	// 2. Top-level and forwarded videos (plus forwarded video covers).
	seenVideos := map[string]bool{}
	seenCovers := map[string]bool{}
	for msgIdx, m := range msgs {
		recordDir := m.recordDir
		if recordDir == "" {
			recordDir = decode.ExtractRecordDir(m.packed)
		}
		month := messageMonth(m)
		for _, a := range perMsg[msgIdx] {
			switch {
			case !a.Forwarded && a.Kind == decode.AttachmentRemoteVideo:
				addSkipped(MediaRemoteOnly, nil, provenance{
					Category:     "remote_video",
					MessageIndex: msgIdx,
					LocalID:      m.localID,
					Timestamp:    m.Timestamp,
					OriginalName: a.Title,
				})

			case !a.Forwarded && a.Kind == decode.AttachmentVideo:
				id := a.ID
				if id == "" || !fileSafeID(id) || seenVideos[id] {
					continue
				}
				seenVideos[id] = true
				prov := provenance{
					Category:     "video",
					MessageIndex: msgIdx,
					LocalID:      m.localID,
					Timestamp:    m.Timestamp,
					MediaID:      id,
					ExpectedSize: a.DataSize,
					Duration:     a.Duration,
				}
				if !src.ok {
					addSkipped(MediaMissing, missingErr, prov)
					continue
				}
				var cands []string
				if src.index != nil {
					cands = src.index.FindAll(media.Video, id)
				}
				if len(cands) == 0 {
					addSkipped(MediaMissing, missingErr, prov)
					continue
				}
				mcands := make([]mediaCandidate, len(cands))
				for i, p := range cands {
					ws, as, wm, am := media.TopVideoBoundsForPath(p, a.FullMD5, a.RawMD5, a.DataSize, a.RawSize, a.ThumbSize)
					mcands[i] = mediaCandidate{path: p, wantSize: ws, altSize: as, wantMD5: wm, altMD5: am}
				}
				addJob(mediaJob{kind: jobCached, srcs: cands, cands: mcands, category: media.Video, stem: id, prov: prov})

			case a.Forwarded && a.Kind == decode.AttachmentVideo:
				videoStem, _ := forwardedVideoStemsFromAttachment(a, username, msgIdx)
				if seenVideos[videoStem] {
					continue
				}
				seenVideos[videoStem] = true
				videoFmt := a.Ext
				if videoFmt == "" {
					videoFmt = "mp4"
				}
				videoMediaID := a.FullMD5
				if videoMediaID == "" {
					videoMediaID = videoStem
				}
				videoProv := provenance{
					Category:          "video",
					MessageIndex:      msgIdx,
					LocalID:           m.localID,
					Timestamp:         m.Timestamp,
					ForwardedSlot:     a.Slot,
					ForwardedDataType: a.DataType,
					MediaID:           videoMediaID,
					OriginalName:      a.Title,
					ExpectedSize:      a.DataSize,
					Format:            videoFmt,
					Duration:          a.Duration,
				}
				if !src.ok {
					addSkipped(MediaMissing, missingErr, videoProv)
					continue
				}
				refs := []media.ForwardedRef{{
					Kind:      media.ForwardedVideoKind,
					RecordDir: recordDir,
					LocalID:   m.localID,
					Month:     month,
					Slot:      a.Slot,
					DataFmt:   a.Ext,
					DataSize:  a.DataSize,
					FullMD5:   a.FullMD5,
				}}
				if media.IsMediaID(a.FullMD5) {
					refs = append(refs, forwardedVideosByMD5[a.FullMD5]...)
				}
				var cands []string
				for _, loc := range src.cache.FindAllForwarded(refs, media.Original) {
					cands = appendUniquePath(cands, loc.Path)
				}
				if len(cands) == 0 {
					addSkipped(MediaMissing, missingErr, videoProv)
					continue
				}
				addJob(mediaJob{
					kind:     jobForwardedVideo,
					srcs:     cands,
					category: media.Video,
					stem:     videoStem,
					wantSize: a.DataSize,
					wantMD5:  a.FullMD5,
					prov:     videoProv,
				})

			case a.Forwarded && a.Kind == decode.AttachmentVideoCover:
				_, coverStem := forwardedVideoStemsFromAttachment(a, username, msgIdx)
				if seenCovers[coverStem] {
					continue
				}
				seenCovers[coverStem] = true
				coverMediaID := a.ThumbFullMD5
				if coverMediaID == "" {
					coverMediaID = coverStem
				}
				coverProv := provenance{
					Category:          "video_cover",
					MessageIndex:      msgIdx,
					LocalID:           m.localID,
					Timestamp:         m.Timestamp,
					ForwardedSlot:     a.Slot,
					ForwardedDataType: a.DataType,
					MediaID:           coverMediaID,
					OriginalName:      a.Title,
					ExpectedSize:      a.ThumbSize,
					Duration:          a.Duration,
				}
				if !src.ok {
					addSkipped(MediaMissing, missingErr, coverProv)
					continue
				}
				refs := []media.ForwardedRef{{
					Kind:      media.ForwardedVideoCoverKind,
					RecordDir: recordDir,
					LocalID:   m.localID,
					Month:     month,
					Slot:      a.Slot,
					ThumbSize: a.ThumbSize,
					ThumbMD5:  a.ThumbFullMD5,
				}}
				if media.IsMediaID(a.ThumbFullMD5) {
					refs = append(refs, forwardedCoversByMD5[a.ThumbFullMD5]...)
				}
				var cands []string
				allFallback := true
				for _, loc := range src.cache.FindAllForwarded(refs, media.Original) {
					cands = appendUniquePath(cands, loc.Path)
					if !loc.FallbackScan {
						allFallback = false
					}
				}
				if len(cands) == 0 {
					addSkipped(MediaMissing, missingErr, coverProv)
					continue
				}
				addJob(mediaJob{
					kind:        jobCached,
					srcs:        cands,
					allFallback: allFallback,
					category:    media.Image,
					stem:        coverStem,
					wantSize:    a.ThumbSize,
					wantMD5:     a.ThumbFullMD5,
					prov:        coverProv,
				})
			}
		}
	}

	// 3. Top-level and forwarded stickers.
	seenStickers := map[string]bool{}
	for msgIdx, m := range msgs {
		recordDir := m.recordDir
		if recordDir == "" {
			recordDir = decode.ExtractRecordDir(m.packed)
		}
		month := messageMonth(m)
		for _, a := range perMsg[msgIdx] {
			if a.Kind != decode.AttachmentSticker {
				continue
			}
			if !a.Forwarded {
				info := a.Sticker
				stickerMD5 := a.FullMD5
				if stickerMD5 == "" {
					continue
				}
				dedupKey := a.ID
				if dedupKey == "" {
					dedupKey = stickerMD5
				}
				if seenStickers[dedupKey] {
					continue
				}
				seenStickers[dedupKey] = true
				prov := provenance{
					Category:     "sticker",
					MessageIndex: msgIdx,
					LocalID:      m.localID,
					Timestamp:    m.Timestamp,
					MediaID:      stickerMD5,
					ExpectedSize: a.DataSize,
				}
				if !src.ok {
					addSkipped(MediaMissing, missingErr, prov)
					continue
				}
				p, ok := media.FindCachedSticker(src.base, stickerMD5)
				if !ok && info.ExternMD5 != "" && info.ExternMD5 != stickerMD5 {
					p, ok = media.FindCachedSticker(src.base, info.ExternMD5)
				}
				if ok {
					addJob(mediaJob{
						kind:     jobSticker,
						srcs:     []string{p},
						cands:    []mediaCandidate{{path: p, wantSize: a.DataSize, wantMD5: stickerMD5, altMD5: info.ExternMD5}},
						sticker:  info,
						wantSize: a.DataSize,
						wantMD5:  stickerMD5,
						prov:     prov,
					})
				} else {
					addSkipped(MediaMissing, missingErr, prov)
				}
				continue
			}

			dedupKey := a.ID
			if !media.IsMediaID(dedupKey) {
				dedupKey = fmt.Sprintf("fwd_sticker_%d_%s_%s", msgIdx, a.Slot, a.ID)
			}
			if seenStickers[dedupKey] {
				continue
			}
			seenStickers[dedupKey] = true
			prov := provenance{
				Category:          "sticker",
				MessageIndex:      msgIdx,
				LocalID:           m.localID,
				Timestamp:         m.Timestamp,
				ForwardedSlot:     a.Slot,
				ForwardedDataType: a.DataType,
				MediaID:           a.ID,
				OriginalName:      a.Title,
				ExpectedSize:      a.DataSize,
				Format:            a.Ext,
			}
			if !src.ok {
				addSkipped(MediaMissing, missingErr, prov)
				continue
			}
			var stickerCands []string
			var stickerMCands []mediaCandidate
			seenStickerPath := map[string]bool{}
			allFallback := true
			for _, loc := range src.cache.FindAllForwarded([]media.ForwardedRef{{
				Kind:       media.ForwardedStickerKind,
				RecordDir:  recordDir,
				LocalID:    m.localID,
				Month:      month,
				Slot:       a.Slot,
				DataSize:   a.DataSize,
				ThumbSize:  a.ThumbSize,
				FullMD5:    a.FullMD5,
				ThumbMD5:   a.ThumbFullMD5,
				StickerKey: a.Sticker.AESKey,
			}}, media.Original) {
				if seenStickerPath[loc.Path] {
					continue
				}
				seenStickerPath[loc.Path] = true
				stickerCands = append(stickerCands, loc.Path)
				stickerMCands = append(stickerMCands, mediaCandidate{
					path:     loc.Path,
					wantSize: loc.WantSize,
					wantMD5:  loc.WantMD5,
					fallback: loc.FallbackScan,
				})
				if !loc.FallbackScan {
					allFallback = false
				}
			}
			if len(stickerCands) == 0 {
				addSkipped(MediaMissing, missingErr, prov)
				continue
			}
			addJob(mediaJob{
				kind:        jobSticker,
				srcs:        stickerCands,
				cands:       stickerMCands,
				allFallback: allFallback,
				sticker:     a.Sticker,
				wantSize:    a.DataSize,
				wantMD5:     a.FullMD5,
				prov:        prov,
			})
		}
	}

	// 4. Top-level and forwarded file attachments (disambiguated by path, month,
	// extension, byte size, and MD5).
	var fileCat *media.FileCatalog
	ensureFileCatalog := func() *media.FileCatalog {
		if fileCat == nil && src.ok {
			fileCat = media.NewFileCatalog(src.base, username)
		}
		return fileCat
	}
	resolveAndPlanFile := func(spec media.FileSpec, exportType int, prov provenance) {
		if !src.ok {
			addSkipped(MediaMissing, missingErr, prov)
			return
		}
		res := ensureFileCatalog().Resolve(spec)
		switch res.Status {
		case media.FileMatched:
			stem := fmt.Sprintf("%s_File_%d_%04d", decode.SanitizeFilename(username), exportType, len(plan.jobs)+1)
			addJob(mediaJob{kind: jobCached, srcs: []string{res.Path}, category: media.File, stem: stem, prov: prov})
		case media.FileAmbiguous:
			label := prov.OriginalName
			if label == "" {
				label = "attachment"
			}
			err := fmt.Errorf("ambiguous cached file for %q: %d distinct candidates match", label, res.Candidates)
			logx.Warnf("  Skipping %s", err)
			addSkipped(MediaAmbiguous, err, prov)
		default:
			addSkipped(MediaMissing, missingErr, prov)
		}
	}

	for msgIdx, m := range msgs {
		recordDir := m.recordDir
		if recordDir == "" {
			recordDir = decode.ExtractRecordDir(m.packed)
		}
		month := messageMonth(m)
		for _, a := range perMsg[msgIdx] {
			if a.Kind != decode.AttachmentFile {
				continue
			}
			if !a.Forwarded {
				if a.StoredName == "" && a.Title == "" && a.FullMD5 == "" {
					continue
				}
				origName := a.Title
				if origName == "" {
					origName = a.StoredName
				}
				var mediaID string
				if media.IsMediaID(a.FullMD5) {
					mediaID = a.FullMD5
				}
				prov := provenance{
					Category:     "file",
					MessageIndex: msgIdx,
					LocalID:      m.localID,
					Timestamp:    m.Timestamp,
					MediaID:      mediaID,
					OriginalName: origName,
					ExpectedSize: a.DataSize,
					Format:       a.Ext,
				}
				resolveAndPlanFile(media.FileSpec{
					StoredName: a.StoredName,
					Title:      a.Title,
					Ext:        a.Ext,
					Size:       a.DataSize,
					MD5:        a.FullMD5,
					Month:      month,
				}, fileExportType(m.Type), prov)
				continue
			}

			if a.Title == "" && a.Ext == "" && a.FullMD5 == "" {
				continue
			}
			var mediaID string
			if media.IsMediaID(a.FullMD5) {
				mediaID = a.FullMD5
			}
			prov := provenance{
				Category:          "file",
				MessageIndex:      msgIdx,
				LocalID:           m.localID,
				Timestamp:         m.Timestamp,
				ForwardedSlot:     a.Slot,
				ForwardedDataType: a.DataType,
				MediaID:           mediaID,
				OriginalName:      a.Title,
				ExpectedSize:      a.DataSize,
				Format:            a.Ext,
			}
			resolveAndPlanFile(media.FileSpec{
				Title: a.Title,
				Ext:   a.Ext,
				Size:  a.DataSize,
				MD5:   a.FullMD5,
				Month: month,
				Forwarded: &media.ForwardedRef{
					RecordDir: recordDir,
					LocalID:   m.localID,
					Month:     month,
					Slot:      a.Slot,
					DataSize:  a.DataSize,
				},
			}, 49, prov)
		}
	}
	return plan
}

func forwardedVideoStemsFromAttachment(a decode.Attachment, username string, msgIdx int) (videoStem, coverStem string) {
	slotTag := strings.ReplaceAll(a.Slot, "_", "-")
	switch {
	case media.IsMediaID(a.FullMD5):
		videoStem = a.FullMD5
	case a.DataID != "" && fileSafeID(a.DataID):
		videoStem = fmt.Sprintf("%s_Video_%d_m%d_%s_%s", decode.SanitizeFilename(username), a.DataType, msgIdx+1, slotTag, a.DataID)
	default:
		videoStem = fmt.Sprintf("%s_Video_%d_m%d_%s", decode.SanitizeFilename(username), a.DataType, msgIdx+1, slotTag)
	}
	if media.IsMediaID(a.ThumbFullMD5) && a.ThumbFullMD5 != videoStem {
		coverStem = a.ThumbFullMD5
	} else {
		coverStem = videoStem + "_cover"
	}
	return videoStem, coverStem
}

func resolveImageCandidates(src mediaSources, id string) []string {
	var cands []string
	if media.IsMediaID(id) && src.cache != nil {
		if locs, err := src.cache.FindAll(id, media.Original); err == nil {
			for _, loc := range locs {
				cands = appendUniquePath(cands, loc.Path)
			}
		}
	}
	if src.index != nil {
		for _, p := range src.index.FindAll(media.Image, id) {
			cands = appendUniquePath(cands, p)
		}
	}
	return cands
}

func appendUniquePath(list []string, p string) []string {
	for _, existing := range list {
		if existing == p {
			return list
		}
	}
	return append(list, p)
}

func messageMonth(m message) string {
	if len(m.Time) >= 7 {
		return m.Time[:7]
	}
	return ""
}

// fileSafeID reports whether a media id can be a file name as is.
func fileSafeID(id string) bool {
	if len(id) > 128 || strings.HasPrefix(id, ".") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func fileExportType(localType int64) int {
	if sub, ok := decode.AppMessageSubtype(localType); decode.LocalTypeLow32(localType) == 62 || ok && sub == 62 {
		return 62
	}
	return 49
}

// fileIdentifier names a file message's attachment via decode.ParseFileAttachment.
func fileIdentifier(m message) string {
	localType := m.Type
	if localType == 0 {
		localType = 62
	}
	att, ok := decode.ParseFileAttachment(localType, m.rawBody, m.packed)
	if !ok {
		return ""
	}
	if att.StoredName != "" {
		return att.StoredName
	}
	return att.Title
}

// exportMedia runs the planned jobs into dir, converts pending HEVC pictures
// in one batched JPEG stage, merges skipped/missing/ambiguous entries in plan
// order, and warns about what was not saved.
func exportMedia(e env.Env, src mediaSources, plan mediaPlan, dir, username string, jobCount int) []MediaOutcome {
	if !src.ok {
		logx.Warnf("Client data directory not found, cached image/video/file export skipped")
	}
	if plan.total == 0 {
		return nil
	}
	all := make([]MediaOutcome, plan.total)
	for _, s := range plan.skipped {
		all[s.order] = s.outcome
	}
	if len(plan.jobs) == 0 {
		return all
	}

	var keyRing []media.Keys
	var samples []string
	needKeys := false
	for _, j := range plan.jobs {
		if (j.kind == jobCached && j.category != media.File) || j.kind == jobSticker {
			needKeys = true
			samples = append(samples, j.srcs...)
		}
	}
	if needKeys {
		if ring, err := media.FindKeyRing(e, src.base, samples); err != nil {
			logx.Warnf("Cannot derive media decryption keys: %v", err)
		} else {
			keyRing = ring
		}
	}
	ffmpeg := sync.OnceValues(func() (string, error) { return media.FFmpegPath(e) })

	workers := par.Jobs(jobCount, 8)
	outcomes := par.Map(plan.jobs, workers, func(j mediaJob) MediaOutcome {
		if j.kind == jobSticker {
			o := exportSticker(j, dir, username, keyRing, ffmpeg)
			o.sticker = true
			return o
		}
		return exportCachedJob(j, dir, keyRing, ffmpeg)
	})

	convertJPEGs(outcomes, ffmpeg, workers)

	var stickerFailures, encrypted int
	var firstStickerErr error
	for _, o := range outcomes {
		switch o.Kind {
		case MediaFailed:
			if o.sticker {
				stickerFailures++
				if firstStickerErr == nil {
					firstStickerErr = o.Err
				}
			} else {
				logx.Warnf("  Media #%d export failed: %v", o.Index, o.Err)
			}
		case MediaSkippedEncrypted:
			encrypted++
		}
	}
	if stickerFailures > 0 {
		logx.Warnf("Skipped %d cached stickers: %v", stickerFailures, firstStickerErr)
	}
	if encrypted > 0 {
		logx.Warnf("Skipped %d encrypted media files: media decryption keys are unavailable", encrypted)
	}

	for i, j := range plan.jobs {
		all[j.order] = outcomes[i]
	}
	return all
}

func jobCandidates(j mediaJob) []mediaCandidate {
	if len(j.cands) > 0 {
		return j.cands
	}
	out := make([]mediaCandidate, len(j.srcs))
	for i, p := range j.srcs {
		out[i] = mediaCandidate{path: p, wantSize: j.wantSize, wantMD5: j.wantMD5}
	}
	return out
}

func exportCachedJob(j mediaJob, dir string, ring []media.Keys, ffmpeg func() (string, error)) MediaOutcome {
	cands := jobCandidates(j)
	var firstErr error
	sawSkippedEncrypted := false
	allMismatch := true
	for idx, cand := range cands {
		src := cand.path
		var c media.CachedExport
		var err error
		switch {
		case j.kind == jobForwardedVideo || j.category == media.Video:
			c, err = media.ExportCachedVideoWithRing(src, dir, j.stem, ring, cand.wantSize, cand.altSize, cand.wantMD5, cand.altMD5)
		case j.category == media.Image:
			c, err = media.ExportCachedImageWithRing(src, dir, j.stem, ring, cand.wantSize, cand.altSize, cand.wantMD5, cand.altMD5)
		default:
			c, err = media.ExportCachedWithRing(src, dir, j.stem, ring)
		}
		if err != nil {
			if !errors.Is(err, media.ErrVerificationMismatch) {
				allMismatch = false
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		allMismatch = false
		if c.Kind == media.SkippedEncrypted {
			sawSkippedEncrypted = true
			continue
		}
		if c.Kind == media.NeedsJPEG {
			// When lower-tier fallbacks exist, decode immediately so a corrupt
			// HEVC stream falls back to the next candidate instead of failing late.
			if idx+1 < len(cands) {
				decPath, ferr := ffmpeg()
				if ferr != nil {
					if firstErr == nil {
						firstErr = ferr
					}
					continue
				}
				jpg, jerr := media.HEVCToJPEG(decPath, c.HEVC)
				if jerr != nil {
					if firstErr == nil {
						firstErr = jerr
					}
					continue
				}
				if werr := os.WriteFile(c.Path, jpg, 0o644); werr != nil {
					if firstErr == nil {
						firstErr = fmt.Errorf("write %s: %w", c.Path, werr)
					}
					continue
				}
				return outcomeFrom(j.index, MediaWritten, c.Path, nil, j.prov)
			}
			out := outcomeFrom(j.index, MediaNeedsJPEG, c.Path, nil, j.prov)
			out.hevc = c.HEVC
			return out
		}
		return outcomeFrom(j.index, MediaWritten, c.Path, nil, j.prov)
	}
	if sawSkippedEncrypted && firstErr == nil {
		return outcomeFrom(j.index, MediaSkippedEncrypted, "", errors.New("media decryption keys are unavailable"), j.prov)
	}
	if j.allFallback && allMismatch && errors.Is(firstErr, media.ErrVerificationMismatch) {
		return outcomeFrom(0, MediaMissing, "", errors.New("not in the local cache"), j.prov)
	}
	return outcomeFrom(j.index, MediaFailed, "", firstErr, j.prov)
}

// convertJPEGs is the JPEG stage: every MediaNeedsJPEG outcome is converted
// (batched per ffmpeg process) and becomes Written or Failed.
func convertJPEGs(outcomes []MediaOutcome, ffmpeg func() (string, error), jobs int) {
	var pending []int
	var hevcs [][]byte
	for i, o := range outcomes {
		if o.Kind == MediaNeedsJPEG {
			pending = append(pending, i)
			hevcs = append(hevcs, o.hevc)
		}
	}
	if len(pending) == 0 {
		return
	}
	path, err := ffmpeg()
	if err != nil {
		for _, i := range pending {
			outcomes[i].jpegDone(nil, err)
		}
		return
	}
	for k, res := range media.HEVCsToJPEG(path, hevcs, jobs) {
		outcomes[pending[k]].jpegDone(res.JPEG, res.Err)
	}
}

// exportSticker writes a cached sticker as `<user>_Sticker_47_NNNN.<ext>`,
// delegating decryption and bounds verification to media.DecodeStickerBytes.
func exportSticker(j mediaJob, dir, username string, ring []media.Keys, ffmpeg func() (string, error)) MediaOutcome {
	cands := jobCandidates(j)
	var firstErr error
	sawSkippedEncrypted := false
	allMismatch := true

	write := func(data []byte, ext string) (MediaOutcome, error) {
		if ext == "wxgf" {
			path, err := ffmpeg()
			if err != nil {
				return MediaOutcome{}, err
			}
			if data, err = media.WXGFToJPEG(path, data); err != nil {
				return MediaOutcome{}, err
			}
			ext = "jpg"
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return MediaOutcome{}, fmt.Errorf("cannot create media dir: %w", err)
		}
		dest := filepath.Join(dir, fmt.Sprintf("%s_Sticker_47_%04d.%s", decode.SanitizeFilename(username), j.index, ext))
		if err := os.WriteFile(dest, data, 0o644); err != nil {
			return MediaOutcome{}, fmt.Errorf("write sticker %s: %w", dest, err)
		}
		return outcomeFrom(j.index, MediaWritten, dest, nil, j.prov), nil
	}

	for _, cand := range cands {
		src := cand.path
		fileData, err := os.ReadFile(src)
		if err != nil {
			allMismatch = false
			if firstErr == nil {
				firstErr = fmt.Errorf("read cached sticker %s: %w", src, err)
			}
			continue
		}
		plainBytes, ext, skippedEnc, derr := media.DecodeStickerBytesMulti(
			filepath.Base(src), fileData, ring, j.sticker.AESKey, cand.wantSize, cand.wantMD5, cand.altMD5,
		)
		if skippedEnc {
			allMismatch = false
			sawSkippedEncrypted = true
			continue
		}
		if derr != nil {
			if !errors.Is(derr, media.ErrVerificationMismatch) {
				allMismatch = false
			}
			if firstErr == nil {
				firstErr = derr
			}
			continue
		}
		allMismatch = false
		out, werr := write(plainBytes, ext)
		if werr != nil {
			if firstErr == nil {
				firstErr = werr
			}
			continue
		}
		return out
	}

	if sawSkippedEncrypted && firstErr == nil {
		return outcomeFrom(j.index, MediaSkippedEncrypted, "", errors.New("media decryption keys are unavailable"), j.prov)
	}
	if j.allFallback && allMismatch && errors.Is(firstErr, media.ErrVerificationMismatch) {
		return outcomeFrom(0, MediaMissing, "", errors.New("not in the local cache"), j.prov)
	}
	if firstErr == nil {
		firstErr = errors.New("cached sticker could not be decoded")
	}
	return outcomeFrom(j.index, MediaFailed, "", firstErr, j.prov)
}

// exportVoices saves the chat's top-level voices across every media_N.db shard
// and forwarded voice messages from Rec/<dir>/, numbered from start.
func exportVoices(e env.Env, st *store.Store, src mediaSources, username, dir string, start int, msgs []message) ([]MediaOutcome, error) {
	type voiceTimeKey struct {
		localID    int64
		createTime int64
	}
	voiceMsgByTime := map[voiceTimeKey]int{}
	voiceMsgByID := map[int64][]int{}
	for idx, m := range msgs {
		for _, a := range messageAttachments(m) {
			if !a.Forwarded && a.Kind == decode.AttachmentVoice && m.localID > 0 {
				if m.Timestamp > 0 {
					voiceMsgByTime[voiceTimeKey{localID: m.localID, createTime: m.Timestamp}] = idx
				}
				voiceMsgByID[m.localID] = append(voiceMsgByID[m.localID], idx)
			}
		}
	}

	var dec *voice.Decoder
	decResolved := false
	getDecoder := func() *voice.Decoder {
		if !decResolved {
			decResolved = true
			if d, err := voice.ResolveDecoder(e); err != nil {
				logx.Warnf("Voice WAV decoder unavailable; preserving native voice files: %v", err)
			} else {
				dec = &d
			}
		}
		return dec
	}

	mediaShards := st.MediaShards()
	var out []MediaOutcome
	exportedMsgIdx := map[int]bool{}
	exportedLocalIDs := map[int64]bool{}
	nextIndex := start

	if len(mediaShards) == 0 {
		logx.Warnf("Voice media database not found; cached voice export skipped")
		for idx, m := range msgs {
			for _, a := range messageAttachments(m) {
				if !a.Forwarded && a.Kind == decode.AttachmentVoice {
					out = append(out, outcomeFrom(0, MediaMissing, "", errors.New("voice media database not found"), provenance{
						Category:     "voice",
						MessageIndex: idx,
						LocalID:      m.localID,
						Timestamp:    m.Timestamp,
						Duration:     a.Duration,
					}))
				}
			}
		}
	} else {
		var rows []voice.Row
		for _, shard := range mediaShards {
			conn, err := st.Open(shard)
			if err != nil {
				return nil, err
			}
			part, err := voice.LoadRows(conn, username)
			conn.Close()
			if err != nil {
				return nil, err
			}
			rows = append(rows, part...)
		}
		slices.SortStableFunc(rows, func(a, b voice.Row) int {
			if c := cmp.Compare(a.CreateTime, b.CreateTime); c != 0 {
				return c
			}
			if c := cmp.Compare(a.LocalID, b.LocalID); c != 0 {
				return c
			}
			return cmp.Compare(a.SvrID, b.SvrID)
		})
		rows = slices.CompactFunc(rows, func(a, b voice.Row) bool {
			if a.SvrID > 0 && b.SvrID > 0 && a.SvrID == b.SvrID {
				return true
			}
			return a.CreateTime == b.CreateTime && a.LocalID == b.LocalID && a.SvrID == b.SvrID
		})

		matchVoiceMsg := func(row voice.Row) int {
			if row.CreateTime > 0 {
				if idx, ok := voiceMsgByTime[voiceTimeKey{localID: row.LocalID, createTime: row.CreateTime}]; ok && !exportedMsgIdx[idx] {
					return idx
				}
			}
			if cands := voiceMsgByID[row.LocalID]; len(cands) == 1 && !exportedMsgIdx[cands[0]] {
				return cands[0]
			}
			return -1
		}

		for _, row := range rows {
			matchedIdx := matchVoiceMsg(row)
			prov := provenance{
				Category:     "voice",
				MessageIndex: matchedIdx,
				LocalID:      row.LocalID,
				Timestamp:    row.CreateTime,
			}
			if matchedIdx >= 0 {
				prov.Timestamp = msgs[matchedIdx].Timestamp
				exportedMsgIdx[matchedIdx] = true
			}
			exportedLocalIDs[row.LocalID] = true

			p, ok := voice.Sniff(row.Data)
			if !ok {
				logx.Warnf("  Skipping empty voice payload (local_id=%d)", row.LocalID)
				out = append(out, outcomeFrom(0, MediaMissing, "", errors.New("voice payload is empty"), prov))
				continue
			}
			index := nextIndex
			nextIndex++
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("Voice #%d export failed: cannot create voice dir: %w", index, err)
			}
			res, err := voice.Export(p, getDecoder(), func(ext string) string {
				return filepath.Join(dir, fmt.Sprintf("%s_Voice_34_%04d_%d.%s", decode.SanitizeFilename(username), index, row.LocalID, ext))
			})
			if err != nil {
				logx.Warnf("  Voice #%d export failed: %v", index, err)
				out = append(out, outcomeFrom(index, MediaFailed, "", err, prov))
				continue
			}
			if res.Outcome == voice.Native && !errors.Is(res.Reason, voice.ErrNoDecoder) {
				logx.Warnf("Voice #%d WAV decode failed; preserving native voice: %v", index, res.Reason)
			}
			out = append(out, outcomeFrom(index, MediaWritten, res.Path, nil, prov))
		}
		for idx, m := range msgs {
			for _, a := range messageAttachments(m) {
				if !a.Forwarded && a.Kind == decode.AttachmentVoice && !exportedMsgIdx[idx] && (m.localID == 0 || !exportedLocalIDs[m.localID] || len(voiceMsgByID[m.localID]) > 1) {
					out = append(out, outcomeFrom(0, MediaMissing, "", errors.New("voice payload not found in media database"), provenance{
						Category:     "voice",
						MessageIndex: idx,
						LocalID:      m.localID,
						Timestamp:    m.Timestamp,
						Duration:     a.Duration,
					}))
				}
			}
		}
	}

	// Forwarded voices (`datatype="3"` inside chat-history records).
	for idx, m := range msgs {
		recordDir := m.recordDir
		if recordDir == "" {
			recordDir = decode.ExtractRecordDir(m.packed)
		}
		month := messageMonth(m)
		for _, a := range messageAttachments(m) {
			if !a.Forwarded || a.Kind != decode.AttachmentVoice {
				continue
			}
			prov := provenance{
				Category:          "voice",
				MessageIndex:      idx,
				LocalID:           m.localID,
				Timestamp:         m.Timestamp,
				ForwardedSlot:     a.Slot,
				ForwardedDataType: a.DataType,
				MediaID:           a.ID,
				OriginalName:      a.Title,
				ExpectedSize:      a.DataSize,
				Format:            a.Ext,
				Duration:          a.Duration,
			}
			if !src.ok || src.cache == nil {
				out = append(out, outcomeFrom(0, MediaMissing, "", errors.New("local media cache directory not found"), prov))
				continue
			}
			locs := src.cache.FindAllForwarded([]media.ForwardedRef{{
				Kind:      media.ForwardedVoiceKind,
				RecordDir: recordDir,
				LocalID:   m.localID,
				Month:     month,
				Slot:      a.Slot,
				DataFmt:   a.Ext,
				DataSize:  a.DataSize,
				FullMD5:   a.FullMD5,
			}}, media.Original)
			if len(locs) == 0 {
				out = append(out, outcomeFrom(0, MediaMissing, "", errors.New("not in the local cache"), prov))
				continue
			}
			allFallback := true
			for _, loc := range locs {
				if !loc.FallbackScan {
					allFallback = false
					break
				}
			}

			var firstErr error
			allMismatch := true
			exported := false
			for _, loc := range locs {
				if err := media.VerifyForwardedVideoFile(loc.Path, a.DataSize, a.FullMD5); err != nil {
					if firstErr == nil {
						firstErr = err
					}
					continue
				}
				allMismatch = false
				rawVoice, err := os.ReadFile(loc.Path)
				if err != nil {
					if firstErr == nil {
						firstErr = err
					}
					continue
				}
				p, ok := voice.Sniff(rawVoice)
				if !ok {
					if firstErr == nil {
						firstErr = errors.New("forwarded voice file is empty")
					}
					continue
				}
				// Reject unrecognizable/corrupt non-SILK/non-AMR garbage when later
				// candidates exist, or try WAV decode immediately when native SILK.
				if p.Format == voice.Raw {
					if firstErr == nil {
						firstErr = fmt.Errorf("unrecognized voice format in %s", filepath.Base(loc.Path))
					}
					continue
				}
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return nil, fmt.Errorf("cannot create voice dir: %w", err)
				}
				slotTag := strings.ReplaceAll(a.Slot, "_", "-")
				tryIndex := nextIndex
				res, err := voice.Export(p, getDecoder(), func(ext string) string {
					return filepath.Join(dir, fmt.Sprintf("%s_Voice_34_%04d_m%d_%s.%s", decode.SanitizeFilename(username), tryIndex, idx+1, slotTag, ext))
				})
				if err != nil {
					if firstErr == nil {
						firstErr = err
					}
					continue
				}
				// If native SILK failed WAV decoding and more candidates exist, remove
				// the fallback .silk and try the next candidate first.
				if res.Outcome == voice.Native && !errors.Is(res.Reason, voice.ErrNoDecoder) && len(locs) > 1 {
					_ = os.Remove(res.Path)
					if firstErr == nil {
						firstErr = res.Reason
					}
					continue
				}
				nextIndex++
				if res.Outcome == voice.Native && !errors.Is(res.Reason, voice.ErrNoDecoder) {
					logx.Warnf("Voice #%d WAV decode failed; preserving native voice: %v", tryIndex, res.Reason)
				}
				out = append(out, outcomeFrom(tryIndex, MediaWritten, res.Path, nil, prov))
				exported = true
				break
			}
			if !exported {
				if allFallback && allMismatch && errors.Is(firstErr, media.ErrVerificationMismatch) {
					out = append(out, outcomeFrom(0, MediaMissing, "", errors.New("not in the local cache"), prov))
				} else {
					out = append(out, outcomeFrom(0, MediaFailed, "", firstErr, prov))
				}
			}
		}
	}
	return out, nil
}
