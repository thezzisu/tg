package main

import (
	"bufio"
	"fmt"
	"os"
	"time"

	"github.com/thezzisu/tg/v2/internal/decode"
	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/media"
	"github.com/thezzisu/tg/v2/internal/msgdb"
	"github.com/thezzisu/tg/v2/internal/render"
	"github.com/thezzisu/tg/v2/internal/resolve"
)

// runMedia saves each cached image id of one chat and prints one line per
// id (or structured JSON with --json). Every id is attempted; the command
// fails when any could not be saved.
func runMedia(e env.Env, src *sourceFlags, session string, rawIDs []string, output string, jsonMode bool) error {
	ids := make([]string, len(rawIDs))
	for i, raw := range rawIDs {
		id, err := media.ParseMediaID(raw)
		if err != nil {
			return err
		}
		ids[i] = id
	}
	st, err := src.open()
	if err != nil {
		return err
	}
	defer st.Close()
	ref, err := resolve.SessionFromStore(st, session, resolve.Options{Activity: true, Jobs: int(src.jobs), Loc: e.Loc})
	if err != nil {
		return err
	}
	cache, err := media.OpenCacheForAccount(e, st.Root, st.AccountUsername(), ref.Username, "")
	if err != nil {
		return err
	}
	loc := e.Loc
	if loc == nil {
		loc = time.UTC
	}
	cache.SetForwardedLoader(func() (map[string][]media.ForwardedRef, error) {
		fwd, err := msgdb.ReadForwardedMedia(st, ref.Username, int(src.jobs))
		if err != nil {
			return nil, err
		}
		refs := map[string][]media.ForwardedRef{}
		formatMonth := func(ts int64) string {
			if ts <= 0 {
				return ""
			}
			return time.Unix(ts, 0).In(loc).Format("2006-01")
		}
		for _, rec := range fwd.TopImages {
			if !media.IsMediaID(rec.ID) {
				continue
			}
			refs[rec.ID] = append(refs[rec.ID], media.ForwardedRef{
				Kind:      media.TopLevelImageKind,
				FullMD5:   rec.FullMD5,
				HDSize:    rec.HDSize,
				DataSize:  rec.DataSize,
				RawSize:   rec.RawSize,
				ThumbSize: rec.ThumbSize,
			})
		}
		for _, rec := range fwd.TopVideos {
			if !media.IsMediaID(rec.ID) {
				continue
			}
			refs[rec.ID] = append(refs[rec.ID], media.ForwardedRef{
				Kind:      media.TopLevelVideoKind,
				FullMD5:   rec.FullMD5,
				RawMD5:    rec.RawMD5,
				DataSize:  rec.DataSize,
				RawSize:   rec.RawSize,
				ThumbSize: rec.ThumbSize,
			})
		}
		for _, rec := range fwd.Images {
			month := formatMonth(rec.CreateTime)
			refs[rec.Image.ID] = append(refs[rec.Image.ID], media.ForwardedRef{
				Kind:      media.ForwardedImageKind,
				RecordDir: rec.RecordDir,
				LocalID:   rec.LocalID,
				Month:     month,
				Slot:      rec.Image.Slot,
				DataSize:  rec.Image.DataSize,
				ThumbSize: rec.Image.ThumbSize,
				FullMD5:   rec.Image.FullMD5,
				ThumbMD5:  rec.Image.ThumbFullMD5,
			})
			if media.IsMediaID(rec.Image.ThumbFullMD5) && rec.Image.ThumbFullMD5 != rec.Image.ID {
				refs[rec.Image.ThumbFullMD5] = append(refs[rec.Image.ThumbFullMD5], media.ForwardedRef{
					Kind:      media.ForwardedImageThumbKind,
					RecordDir: rec.RecordDir,
					LocalID:   rec.LocalID,
					Month:     month,
					Slot:      rec.Image.Slot,
					ThumbSize: rec.Image.ThumbSize,
					ThumbMD5:  rec.Image.ThumbFullMD5,
				})
			}
		}
		for _, rec := range fwd.Videos {
			month := formatMonth(rec.CreateTime)
			if media.IsMediaID(rec.Video.FullMD5) {
				refs[rec.Video.FullMD5] = append(refs[rec.Video.FullMD5], media.ForwardedRef{
					Kind:      media.ForwardedVideoKind,
					RecordDir: rec.RecordDir,
					LocalID:   rec.LocalID,
					Month:     month,
					Slot:      rec.Video.Slot,
					DataFmt:   rec.Video.DataFmt,
					DataSize:  rec.Video.DataSize,
					FullMD5:   rec.Video.FullMD5,
				})
			}
			if media.IsMediaID(rec.Video.ThumbFullMD5) {
				refs[rec.Video.ThumbFullMD5] = append(refs[rec.Video.ThumbFullMD5], media.ForwardedRef{
					Kind:      media.ForwardedVideoCoverKind,
					RecordDir: rec.RecordDir,
					LocalID:   rec.LocalID,
					Month:     month,
					Slot:      rec.Video.Slot,
					ThumbSize: rec.Video.ThumbSize,
					ThumbMD5:  rec.Video.ThumbFullMD5,
				})
			}
		}
		for _, rec := range fwd.Stickers {
			month := formatMonth(rec.CreateTime)
			key := rec.Sticker.MD5
			if !media.IsMediaID(key) {
				continue
			}
			refs[key] = append(refs[key], media.ForwardedRef{
				Kind:       media.ForwardedStickerKind,
				RecordDir:  rec.RecordDir,
				LocalID:    rec.LocalID,
				Month:      month,
				Slot:       rec.Sticker.Slot,
				DataSize:   rec.Sticker.DataSize,
				ThumbSize:  rec.Sticker.ThumbSize,
				FullMD5:    key,
				ThumbMD5:   rec.Sticker.ThumbFullMD5,
				StickerKey: rec.Sticker.AESKey,
			})
		}
		return refs, nil
	})
	dir := output
	if dir == "" {
		dir = media.DefaultOutputDir(e)
	}

	items := make([]map[string]any, len(ids))
	bw := bufio.NewWriter(os.Stdout)
	unavailable := 0
	for i, id := range ids {
		img, err := cache.Load(id, media.Original)
		path := ""
		if err == nil {
			path, err = media.WritePrivate(dir, id, img)
		}
		if err != nil {
			unavailable++
			if jsonMode {
				items[i] = map[string]any{"id": id, "saved": false, "status": "failed", "error": err.Error()}
			} else {
				fmt.Fprintf(bw, "%s  unavailable: %v\n", id, err)
			}
			continue
		}
		size := decode.FormatFileSize(uint64(len(img.Data)))
		if jsonMode {
			items[i] = map[string]any{
				"id": id, "saved": true, "status": "saved",
				"variant": img.Variant, "bytes": len(img.Data), "size": size, "path": path,
			}
			continue
		}
		fmt.Fprintf(bw, "%s  %s  %s  %s\n", id, img.Variant, size, path)
		if img.Variant == "thumbnail" {
			fmt.Fprintln(bw, "  only the thumbnail is cached; open the image in the desktop client to download it, then retry")
		}
	}
	if jsonMode {
		saved := len(ids) - unavailable
		status := "complete"
		switch {
		case unavailable == 0:
			status = "complete"
		case saved > 0:
			status = "partial"
		default:
			status = "failed"
		}
		payload := map[string]any{
			"status":      status,
			"session":     ref.Username,
			"saved":       saved,
			"unavailable": unavailable,
			"items":       items,
		}
		if unavailable > 0 {
			errMsg := fmt.Sprintf("%d of %d media ids could not be saved", unavailable, len(ids))
			payload["error"] = errMsg
			_ = render.WriteJSONResult(os.Stdout, false, payload, errMsg)
			return errSilentExit
		}
		return render.WriteJSON(os.Stdout, payload)
	}
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("Write output: %w", err)
	}
	if unavailable > 0 {
		return fmt.Errorf("%d of %d media ids could not be saved", unavailable, len(ids))
	}
	return nil
}
