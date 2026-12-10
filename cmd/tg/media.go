package main

import (
	"bufio"
	"fmt"
	"os"

	"github.com/xiaotianxt/tg/internal/decode"
	"github.com/xiaotianxt/tg/internal/dict"
	"github.com/xiaotianxt/tg/internal/env"
	"github.com/xiaotianxt/tg/internal/media"
	"github.com/xiaotianxt/tg/internal/render"
	"github.com/xiaotianxt/tg/internal/resolve"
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
	cache, err := media.OpenCache(e, ref.Username, "")
	if err != nil {
		return err
	}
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
				items[i] = map[string]any{"id": id, "saved": false, "error": err.Error()}
			} else {
				fmt.Fprintf(bw, "%s  unavailable: %v\n", id, err)
			}
			continue
		}
		size := decode.FormatFileSize(uint64(len(img.Data)))
		if jsonMode {
			items[i] = map[string]any{"id": id, "saved": true, "variant": img.Variant, "bytes": len(img.Data), "size": size, "path": path}
			continue
		}
		fmt.Fprintf(bw, "%s  %s  %s  %s\n", id, img.Variant, size, path)
		if img.Variant == "thumbnail" {
			fmt.Fprintln(bw, dict.RenderAppNames("  only the thumbnail is cached; open the image in Telegram to download it, then retry"))
		}
	}
	if jsonMode {
		payload := map[string]any{"session": ref.Username, "items": items}
		if unavailable > 0 {
			payload["unavailable"] = unavailable
			payload["error"] = fmt.Sprintf("%d of %d media ids could not be saved", unavailable, len(ids))
			_ = render.WriteJSON(os.Stdout, payload)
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
