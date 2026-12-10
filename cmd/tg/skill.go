package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/xiaotianxt/tg/internal/env"
	"github.com/xiaotianxt/tg/internal/render"
	"github.com/xiaotianxt/tg/internal/skills"
)

func runSkillsList(e env.Env, jsonMode bool) error {
	cat, err := skills.Load(e)
	if err != nil {
		return err
	}
	visible := cat.Visible()
	if jsonMode {
		items := make([]map[string]string, len(visible))
		for i, s := range visible {
			items[i] = map[string]string{"name": s.Name, "description": s.Description}
		}
		return render.WriteJSON(os.Stdout, items)
	}
	if len(visible) == 0 {
		_, err := fmt.Fprintln(os.Stdout, "No skills found")
		return err
	}
	maxName := 0
	for _, s := range visible {
		maxName = max(maxName, len(s.Name))
	}
	bw := bufio.NewWriter(os.Stdout)
	for _, s := range visible {
		fmt.Fprintf(bw, "  %-*s  %s\n", maxName, s.Name, skills.TruncateDescription(s.Description, 70))
	}
	return bw.Flush()
}

func runSkillsGet(e env.Env, names []string, getAll, full bool, refs []string, jsonMode bool) error {
	cat, err := skills.Load(e)
	if err != nil {
		return err
	}
	var targets []skills.Info
	if getAll {
		targets = cat.Visible()
	} else {
		for _, name := range names {
			s, ok := cat.Find(name)
			if !ok {
				return skills.NotFoundError(name)
			}
			targets = append(targets, s)
		}
	}
	if len(targets) == 0 {
		return errors.New("No skill name provided. Usage: tg skills get <name>")
	}

	if len(refs) > 0 {
		if getAll || full || len(targets) != 1 {
			return errors.New("--ref needs exactly one skill name and cannot be combined with --all or --full. Usage: tg skills get <name> --ref <ref>")
		}
		selected, err := skills.ResolveRefs(targets[0], refs)
		if err != nil {
			return err
		}
		if jsonMode {
			return render.WriteJSON(os.Stdout, []map[string]any{{"name": targets[0].Name, "files": selected}})
		}
		bw := bufio.NewWriter(os.Stdout)
		for i, f := range selected {
			if len(selected) > 1 {
				if i > 0 {
					fmt.Fprintln(bw)
				}
				fmt.Fprintf(bw, "--- %s ---\n\n", f.Path)
			}
			writeTrailingNewline(bw, f.Content)
		}
		return bw.Flush()
	}

	if jsonMode {
		items := make([]map[string]any, len(targets))
		for i, s := range targets {
			obj := map[string]any{"name": s.Name, "content": s.Content}
			if full && len(s.Files) > 0 {
				obj["files"] = s.Files
			}
			items[i] = obj
		}
		return render.WriteJSON(os.Stdout, items)
	}

	bw := bufio.NewWriter(os.Stdout)
	for i, s := range targets {
		if i > 0 {
			fmt.Fprint(bw, "\n---\n\n")
		}
		writeTrailingNewline(bw, s.Content)
		if full {
			for _, f := range s.Files {
				fmt.Fprintf(bw, "\n--- %s ---\n\n", f.Path)
				writeTrailingNewline(bw, f.Content)
			}
		}
	}
	return bw.Flush()
}

func writeTrailingNewline(w *bufio.Writer, s string) {
	w.WriteString(s)
	if !strings.HasSuffix(s, "\n") {
		w.WriteByte('\n')
	}
}

func runSkillsPath(e env.Env, args []string, jsonMode bool) error {
	cat, err := skills.Load(e)
	if err != nil {
		return err
	}
	if len(args) == 1 {
		s, ok := cat.Find(args[0])
		if !ok {
			return skills.NotFoundError(args[0])
		}
		if jsonMode {
			return render.WriteJSON(os.Stdout, map[string]string{"name": s.Name, "path": s.FSPath})
		}
		_, err := fmt.Fprintln(os.Stdout, s.FSPath)
		return err
	}
	if jsonMode {
		return render.WriteJSON(os.Stdout, map[string]any{"paths": cat.Roots})
	}
	for _, p := range cat.Roots {
		if _, err := fmt.Fprintln(os.Stdout, p); err != nil {
			return err
		}
	}
	return nil
}

func runSkillsInstall(e env.Env, dir string, stub, jsonMode bool) error {
	path, err := skills.Install(e, dir, stub)
	if err != nil {
		return err
	}
	if jsonMode {
		return render.WriteJSON(os.Stdout, map[string]any{"path": path, "stub": stub})
	}
	_, err = fmt.Fprintf(os.Stdout, "Skill installed to: %s\n", path)
	return err
}
