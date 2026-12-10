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
		var mediaFiles []map[string]any
		for _, m := range r.Media {
			if m.Kind == export.MediaWritten {
				mediaFiles = append(mediaFiles, map[string]any{"index": m.Index, "name": filepath.Base(m.Path), "path": m.Path})
			}
		}
		files := make([]map[string]string, len(r.Files))
		for i, f := range r.Files {
			files[i] = map[string]string{"format": f.Format, "path": f.Path}
		}
		return render.WriteJSON(os.Stdout, map[string]any{
			"username": r.Username, "display_name": r.DisplayName,
			"messages": r.Messages, "media_count": len(mediaFiles),
			"media": mediaFiles, "files": files,
		})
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
