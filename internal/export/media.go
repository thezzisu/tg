package export

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	default:
		return "failed"
	}
}

// provenance links an attachment outcome back to the message (and optional
// forwarded-record slot) that referenced it.
type provenance struct {
	Category      string
	MessageIndex  int
	LocalID       int64
	Timestamp     int64
	ForwardedSlot string
	MediaID       string
	OriginalName  string
}

// MediaOutcome is what happened to one media or attachment item.
type MediaOutcome struct {
	Index         int
	Kind          MediaKind
	Path          string
	Err           error
	Category      string
	MessageIndex  int
	LocalID       int64
	Timestamp     int64
	ForwardedSlot string
	MediaID       string
	OriginalName  string

	sticker bool
	hevc    []byte
}

func outcomeFrom(index int, kind MediaKind, path string, err error, p provenance) MediaOutcome {
	return MediaOutcome{
		Index:         index,
		Kind:          kind,
		Path:          path,
		Err:           err,
		Category:      p.Category,
		MessageIndex:  p.MessageIndex,
		LocalID:       p.LocalID,
		Timestamp:     p.Timestamp,
		ForwardedSlot: p.ForwardedSlot,
		MediaID:       p.MediaID,
		OriginalName:  p.OriginalName,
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
	base, ok := media.FindBaseForAccount(e, dbDir, accountID)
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
	jobSticker
)

// mediaJob is one planned media export, numbered from 1.
type mediaJob struct {
	index    int
	order    int
	kind     jobKind
	srcs     []string // candidate source paths in quality fallback order
	category media.Category
	stem     string
	sticker  decode.StickerInfo
	prov     provenance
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

// planMedia inspects every media/attachment reference across msgs, numbering
// exportable jobs from 1 in export order (images, videos, stickers, files) and
// recording explicit missing or ambiguous entries for uncached/conflicting items.
func planMedia(msgs []message, src mediaSources, username string) mediaPlan {
	var plan mediaPlan
	nextOrder := func() int {
		o := plan.total
		plan.total++
		return o
	}
	addJob := func(j mediaJob) {
		j.index = len(plan.jobs) + 1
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

	forwardedByID := map[string][]media.ForwardedRef{}
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		embedded := decode.ExtractForwardedImages(m.Type, m.rawBody)
		if len(embedded) == 0 {
			continue
		}
		recordDir := m.recordDir
		if recordDir == "" {
			recordDir = decode.ExtractRecordDir(m.packed)
		}
		month := messageMonth(m)
		for _, img := range embedded {
			if img.ID == "" || !fileSafeID(img.ID) {
				continue
			}
			forwardedByID[img.ID] = append(forwardedByID[img.ID], media.ForwardedRef{
				RecordDir: recordDir,
				LocalID:   m.localID,
				Month:     month,
				Slot:      img.Slot,
				DataSize:  img.DataSize,
				ThumbSize: img.ThumbSize,
			})
		}
	}

	// 1. Top-level and forwarded images.
	seen := map[string]bool{}
	for msgIdx, m := range msgs {
		if m.Type == 3 {
			id := mediaIdentifier(m)
			if id == "" || !fileSafeID(id) || seen[id] {
				continue
			}
			seen[id] = true
			prov := provenance{
				Category:     "image",
				MessageIndex: msgIdx,
				LocalID:      m.localID,
				Timestamp:    m.Timestamp,
				MediaID:      id,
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
			addJob(mediaJob{kind: jobCached, srcs: cands, category: media.Image, stem: id, prov: prov})
			continue
		}
		for _, img := range decode.ExtractForwardedImages(m.Type, m.rawBody) {
			if img.ID == "" || !fileSafeID(img.ID) || seen[img.ID] {
				continue
			}
			seen[img.ID] = true
			prov := provenance{
				Category:      "image",
				MessageIndex:  msgIdx,
				LocalID:       m.localID,
				Timestamp:     m.Timestamp,
				ForwardedSlot: img.Slot,
				MediaID:       img.ID,
			}
			if !src.ok {
				addSkipped(MediaMissing, missingErr, prov)
				continue
			}
			var cands []string
			for _, loc := range src.cache.FindAllForwarded(forwardedByID[img.ID], media.Original) {
				cands = appendUniquePath(cands, loc.Path)
			}
			if src.index != nil {
				for _, p := range src.index.FindAll(media.Image, img.ID) {
					cands = appendUniquePath(cands, p)
				}
			}
			if len(cands) == 0 {
				addSkipped(MediaMissing, missingErr, prov)
				continue
			}
			addJob(mediaJob{kind: jobCached, srcs: cands, category: media.Image, stem: img.ID, prov: prov})
		}
	}

	// 2. Top-level videos.
	for msgIdx, m := range msgs {
		if m.Type != 43 {
			continue
		}
		id := mediaIdentifier(m)
		if id == "" || !fileSafeID(id) || seen[id] {
			continue
		}
		seen[id] = true
		prov := provenance{
			Category:     "video",
			MessageIndex: msgIdx,
			LocalID:      m.localID,
			Timestamp:    m.Timestamp,
			MediaID:      id,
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
		addJob(mediaJob{kind: jobCached, srcs: cands, category: media.Video, stem: id, prov: prov})
	}

	// 3. Stickers.
	seenStickers := map[string]bool{}
	for msgIdx, m := range msgs {
		if m.Type != 47 {
			continue
		}
		info := decode.ParseStickerInfo(m.rawBody)
		if info.MD5 == "" {
			continue
		}
		id := info.Identifier()
		if id != "" {
			if seenStickers[id] {
				continue
			}
			seenStickers[id] = true
		}
		prov := provenance{
			Category:     "sticker",
			MessageIndex: msgIdx,
			LocalID:      m.localID,
			Timestamp:    m.Timestamp,
			MediaID:      info.MD5,
		}
		if !src.ok {
			addSkipped(MediaMissing, missingErr, prov)
			continue
		}
		if p, ok := media.FindCachedSticker(src.base, info.MD5); ok {
			addJob(mediaJob{kind: jobSticker, srcs: []string{p}, sticker: info, prov: prov})
		} else {
			addSkipped(MediaMissing, missingErr, prov)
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
		if att, ok := decode.ParseFileAttachment(m.Type, m.rawBody, m.packed); ok {
			origName := att.Title
			if origName == "" {
				origName = att.StoredName
			}
			var mediaID string
			if media.IsMediaID(att.MD5) {
				mediaID = att.MD5
			}
			prov := provenance{
				Category:     "file",
				MessageIndex: msgIdx,
				LocalID:      m.localID,
				Timestamp:    m.Timestamp,
				MediaID:      mediaID,
				OriginalName: origName,
			}
			resolveAndPlanFile(media.FileSpec{
				StoredName: att.StoredName,
				Title:      att.Title,
				Ext:        att.Ext,
				Size:       att.TotalLen,
				MD5:        att.MD5,
				Month:      messageMonth(m),
			}, fileExportType(m.Type), prov)
			continue
		}

		fwdFiles := decode.ExtractForwardedFiles(m.Type, m.rawBody)
		if len(fwdFiles) == 0 {
			continue
		}
		recordDir := m.recordDir
		if recordDir == "" {
			recordDir = decode.ExtractRecordDir(m.packed)
		}
		month := messageMonth(m)
		for _, ff := range fwdFiles {
			var mediaID string
			if media.IsMediaID(ff.MD5) {
				mediaID = ff.MD5
			}
			prov := provenance{
				Category:      "file",
				MessageIndex:  msgIdx,
				LocalID:       m.localID,
				Timestamp:     m.Timestamp,
				ForwardedSlot: ff.Slot,
				MediaID:       mediaID,
				OriginalName:  ff.Title,
			}
			resolveAndPlanFile(media.FileSpec{
				Title: ff.Title,
				Ext:   ff.Ext,
				Size:  ff.DataSize,
				MD5:   ff.MD5,
				Month: month,
				Forwarded: &media.ForwardedRef{
					RecordDir: recordDir,
					LocalID:   m.localID,
					Month:     month,
					Slot:      ff.Slot,
					DataSize:  ff.DataSize,
				},
			}, 49, prov)
		}
	}
	return plan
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

// mediaIdentifier is the cache id of an image or video message: the packed
// metadata filename, else the XML aeskey, else the cdnthumburl.
func mediaIdentifier(m message) string {
	if len(m.packed) > 0 {
		if v2, ok := decode.ParsePackedV2(m.packed); ok {
			if v2.Image != nil && v2.Image.Filename != "" {
				return v2.Image.Filename
			}
			if v2.Video != nil && v2.Video.Filename != "" {
				return v2.Video.Filename
			}
		}
		if v1, ok := decode.ParsePackedV1(m.packed); ok && v1.Filename != "" {
			return v1.Filename
		}
	}
	if v, ok := decode.ExtractXMLAttr(m.rawBody, "aeskey"); ok {
		return v
	}
	v, _ := decode.ExtractXMLAttr(m.rawBody, "cdnthumburl")
	return v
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

// fileIdentifier names a file message's attachment: the packed metadata
// filename, else the XML title, else the basename of a plain path body.
func fileIdentifier(m message) string {
	if len(m.packed) > 0 {
		if v2, ok := decode.ParsePackedV2(m.packed); ok && v2.File != nil {
			if id := v2.File.Identifier(); id != "" {
				return id
			}
		}
	}
	if info, ok := decode.ParseFileInfo(m.rawBody); ok && strings.TrimSpace(info.Title) != "" {
		return info.Title
	}
	body := strings.TrimSpace(m.rawBody)
	if body == "" || strings.HasPrefix(body, "<") {
		return ""
	}
	return strings.TrimSpace(body[strings.LastIndexByte(body, '/')+1:])
}

func fileExportType(localType int64) int {
	if sub, ok := decode.AppMessageSubtype(localType); localType == 62 || ok && sub == 62 {
		return 62
	}
	return 49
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

	var keys *media.Keys
	var samples []string
	cached := false
	for _, j := range plan.jobs {
		if j.kind == jobCached {
			cached = true
			if j.category != media.File {
				samples = append(samples, j.srcs...)
			}
		}
	}
	if cached {
		if k, err := media.FindKeys(e, src.base, samples); err != nil {
			logx.Warnf("Cannot derive media decryption keys: %v", err)
		} else {
			keys = &k
		}
	}
	ffmpeg := sync.OnceValues(func() (string, error) { return media.FFmpegPath(e) })

	workers := par.Jobs(jobCount, 8)
	outcomes := par.Map(plan.jobs, workers, func(j mediaJob) MediaOutcome {
		if j.kind == jobSticker {
			o := exportSticker(j, dir, username, ffmpeg)
			o.sticker = true
			return o
		}
		return exportCachedJob(j, dir, keys, ffmpeg)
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

func exportCachedJob(j mediaJob, dir string, keys *media.Keys, ffmpeg func() (string, error)) MediaOutcome {
	var firstErr error
	sawSkippedEncrypted := false
	for idx, src := range j.srcs {
		var c media.CachedExport
		var err error
		if j.category == media.Image {
			c, err = media.ExportCachedImage(src, dir, j.stem, keys)
		} else {
			c, err = media.ExportCached(src, dir, j.stem, keys)
		}
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if c.Kind == media.SkippedEncrypted {
			sawSkippedEncrypted = true
			continue
		}
		if c.Kind == media.NeedsJPEG {
			// When lower-tier fallbacks exist, decode immediately so a corrupt
			// HEVC stream falls back to the next candidate instead of failing late.
			if idx+1 < len(j.srcs) {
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

// exportSticker writes a cached sticker as `<user>_Sticker_47_NNNN.<ext>`.
func exportSticker(j mediaJob, dir, username string, ffmpeg func() (string, error)) MediaOutcome {
	src := j.srcs[0]
	data, err := os.ReadFile(src)
	if err != nil {
		return outcomeFrom(j.index, MediaFailed, "", fmt.Errorf("read cached sticker %s: %w", src, err), j.prov)
	}
	write := func(data []byte, ext string) MediaOutcome {
		if ext == "wxgf" {
			path, err := ffmpeg()
			if err != nil {
				return outcomeFrom(j.index, MediaFailed, "", err, j.prov)
			}
			if data, err = media.WXGFToJPEG(path, data); err != nil {
				return outcomeFrom(j.index, MediaFailed, "", err, j.prov)
			}
			ext = "jpg"
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return outcomeFrom(j.index, MediaFailed, "", fmt.Errorf("cannot create media dir: %w", err), j.prov)
		}
		dest := filepath.Join(dir, fmt.Sprintf("%s_Sticker_47_%04d.%s", decode.SanitizeFilename(username), j.index, ext))
		if err := os.WriteFile(dest, data, 0o644); err != nil {
			return outcomeFrom(j.index, MediaFailed, "", fmt.Errorf("write sticker %s: %w", dest, err), j.prov)
		}
		return outcomeFrom(j.index, MediaWritten, dest, nil, j.prov)
	}
	if ext := media.DetectExt(data); ext != "bin" {
		return write(data, ext)
	}
	if j.sticker.AESKey != "" {
		if plain, ok := media.DecryptStickerCBC(data, j.sticker.AESKey); ok {
			if ext := media.DetectExt(plain); ext != "bin" {
				return write(plain, ext)
			}
		}
	}
	return outcomeFrom(j.index, MediaFailed, "", errors.New("cached sticker could not be decoded"), j.prov)
}

// exportVoices saves the chat's voice messages, numbered from start.
func exportVoices(e env.Env, st *store.Store, username, dir string, start int, msgs []message) ([]MediaOutcome, error) {
	voiceMsgByLocalID := map[int64]int{}
	for idx, m := range msgs {
		if decode.TypeOf(m.Type) == decode.TypeVoice && m.localID > 0 {
			voiceMsgByLocalID[m.localID] = idx
		}
	}

	const mediaDB = "message/media_0.db"
	if !st.Has(mediaDB) {
		logx.Warnf("Voice media database not found; cached voice export skipped")
		var missing []MediaOutcome
		for idx, m := range msgs {
			if decode.TypeOf(m.Type) == decode.TypeVoice {
				missing = append(missing, outcomeFrom(0, MediaMissing, "", errors.New("voice media database not found"), provenance{
					Category:     "voice",
					MessageIndex: idx,
					LocalID:      m.localID,
					Timestamp:    m.Timestamp,
				}))
			}
		}
		return missing, nil
	}
	var dec *voice.Decoder
	if d, err := voice.ResolveDecoder(e); err != nil {
		logx.Warnf("Voice WAV decoder unavailable; preserving native voice files: %v", err)
	} else {
		dec = &d
	}
	conn, err := st.Open(mediaDB)
	if err != nil {
		return nil, err
	}
	rows, err := voice.LoadRows(conn, username)
	conn.Close()
	if err != nil {
		return nil, err
	}
	exportedLocalIDs := map[int64]bool{}
	out := make([]MediaOutcome, 0, len(rows))
	for i, row := range rows {
		index := start + i
		p, ok := voice.Sniff(row.Data)
		if !ok {
			return nil, fmt.Errorf("Voice #%d export failed: Voice data is empty", index)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("Voice #%d export failed: cannot create voice dir: %w", index, err)
		}
		res, err := voice.Export(p, dec, func(ext string) string {
			return filepath.Join(dir, fmt.Sprintf("%s_Voice_34_%04d_%d.%s", decode.SanitizeFilename(username), index, row.LocalID, ext))
		})
		if err != nil {
			return nil, fmt.Errorf("Voice #%d export failed: %w", index, err)
		}
		if res.Outcome == voice.Native && !errors.Is(res.Reason, voice.ErrNoDecoder) {
			logx.Warnf("Voice #%d WAV decode failed; preserving native voice: %v", index, res.Reason)
		}
		prov := provenance{
			Category:     "voice",
			MessageIndex: -1,
			LocalID:      row.LocalID,
		}
		if msgIdx, ok := voiceMsgByLocalID[row.LocalID]; ok {
			prov.MessageIndex = msgIdx
			prov.Timestamp = msgs[msgIdx].Timestamp
		}
		exportedLocalIDs[row.LocalID] = true
		out = append(out, outcomeFrom(index, MediaWritten, res.Path, nil, prov))
	}
	for idx, m := range msgs {
		if decode.TypeOf(m.Type) == decode.TypeVoice && (m.localID == 0 || !exportedLocalIDs[m.localID]) {
			out = append(out, outcomeFrom(0, MediaMissing, "", errors.New("voice payload not found in media database"), provenance{
				Category:     "voice",
				MessageIndex: idx,
				LocalID:      m.localID,
				Timestamp:    m.Timestamp,
			}))
		}
	}
	return out, nil
}
