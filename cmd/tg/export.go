package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"

	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/export"
	"github.com/thezzisu/tg/v2/internal/render"
)

func runExport(e env.Env, src *sourceFlags, session, output string, jsonMode bool) error {
	st, err := src.open()
	if err != nil {
		return err
	}
	defer st.Close()
	r, err := export.Run(st, export.Options{Session: session, OutputDir: output, Jobs: int(src.jobs), Env: e})
	if err != nil {
		return err
	}
	if jsonMode {
		mediaItems := make([]map[string]any, 0, len(r.Media))
		writtenCount, unavailableCount, remoteCount := 0, 0, 0
		for _, m := range r.Media {
			item := map[string]any{
				"status":   m.Kind.StatusString(),
				"category": m.Category,
			}
			if m.MessageIndex >= 0 {
				item["message_index"] = m.MessageIndex
			}
			if m.LocalID > 0 {
				item["local_id"] = m.LocalID
			}
			if m.Timestamp > 0 {
				item["timestamp"] = m.Timestamp
			}
			if m.ForwardedSlot != "" {
				item["forwarded_slot"] = m.ForwardedSlot
			}
			if m.ForwardedDataType > 0 {
				item["forwarded_datatype"] = m.ForwardedDataType
			}
			if m.MediaID != "" {
				item["media_id"] = m.MediaID
			}
			if m.OriginalName != "" {
				item["original_name"] = m.OriginalName
			}
			if m.ExpectedSize > 0 {
				item["expected_size"] = m.ExpectedSize
			}
			if m.Format != "" {
				item["format"] = m.Format
			}
			if m.Duration > 0 {
				item["duration"] = m.Duration
			}
			switch m.Kind {
			case export.MediaWritten:
				writtenCount++
				item["index"] = m.Index
				item["name"] = filepath.Base(m.Path)
				item["path"] = m.Path
			case export.MediaRemoteOnly:
				remoteCount++
			default:
				unavailableCount++
				if m.Index > 0 {
					item["index"] = m.Index
				}
				if m.Err != nil {
					item["error"] = m.Err.Error()
				}
			}
			mediaItems = append(mediaItems, item)
		}

		localTotal := writtenCount + unavailableCount
		status := "complete"
		if unavailableCount > 0 {
			status = "partial"
		}
		mediaStatus := "none"
		switch {
		case localTotal == 0:
			mediaStatus = "none"
		case unavailableCount == 0:
			mediaStatus = "complete"
		case writtenCount > 0:
			mediaStatus = "partial"
		default:
			mediaStatus = "failed"
		}

		files := make([]map[string]string, len(r.Files))
		for i, f := range r.Files {
			files[i] = map[string]string{"format": f.Format, "path": f.Path}
		}
		payload := map[string]any{
			"status":            status,
			"media_status":      mediaStatus,
			"username":          r.Username,
			"display_name":      r.DisplayName,
			"messages":          r.Messages,
			"media_count":       writtenCount,
			"media_total":       localTotal,
			"media_unavailable": unavailableCount,
			"media":             mediaItems,
			"files":             files,
		}
		if remoteCount > 0 {
			payload["media_remote"] = remoteCount
		}
		return render.WriteJSON(os.Stdout, payload)
	}

	w := bufio.NewWriter(os.Stdout)
	saved := 0
	for _, m := range r.Media {
		if m.Kind == export.MediaWritten {
			fmt.Fprintf(w, "  Media #%d: %s\n", m.Index, filepath.Base(m.Path))
			saved++
		}
	}
	if saved > 0 {
		fmt.Fprintf(w, "Exported %d media files\n", saved)
	}
	fmt.Fprintf(w, "Exported %d messages for %s (%s)\n", r.Messages, r.DisplayName, r.Username)
	fmt.Fprintln(w, "Exported to:")
	for _, f := range r.Files {
		fmt.Fprintf(w, "  [%s] %s\n", f.Format, f.Path)
	}
	if err := w.Flush(); err != nil {
		return fmt.Errorf("Write output: %w", err)
	}
	return nil
}
