package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thezzisu/tg/v2/internal/env"
)

func TestParseFrontmatter(t *testing.T) {
	fm, ok := ParseFrontmatter("---\nname: tg-core\ndescription: First line\n  second line\n---\n# Core\n")
	if !ok || fm.Name != "tg-core" || fm.Description != "First line second line" {
		t.Fatalf("got %+v ok=%v", fm, ok)
	}
	if _, ok := ParseFrontmatter("# No frontmatter"); ok {
		t.Fatal("accepted missing frontmatter")
	}
	if _, ok := ParseFrontmatter("---\ndescription: Missing name\n---\n"); ok {
		t.Fatal("accepted frontmatter without name")
	}
}

func TestResolveRef(t *testing.T) {
	files := []File{
		{Path: "references/commands.md", Content: "# Commands"},
		{Path: "references/setup-and-keys.md", Content: "# Setup"},
		{Path: "templates/commands.sh", Content: "#!/bin/sh"},
	}
	for _, q := range []string{"references/setup-and-keys.md", "./references/setup-and-keys.md", "setup-and-keys.md", "setup-and-keys"} {
		f, err := ResolveRef(files, q)
		if err != nil || f.Path != "references/setup-and-keys.md" {
			t.Fatalf("ResolveRef(%q) = %+v, %v", q, f, err)
		}
	}
	if _, err := ResolveRef(files, "commands"); err == nil || !strings.Contains(err.Error(), "Ambiguous") {
		t.Fatalf("expected ambiguous error, got %v", err)
	}
	for _, bad := range []string{"missing", "../SKILL.md", "/etc/passwd"} {
		if _, err := ResolveRef(files, bad); err == nil {
			t.Fatalf("ResolveRef(%q) succeeded", bad)
		}
	}
}

func TestBundledCoreSkillRoutesEveryReferenceAndSkill(t *testing.T) {
	cat, err := Load(env.Env{})
	if err != nil {
		t.Fatal(err)
	}
	core, ok := cat.Find("core")
	if !ok {
		t.Fatal("bundled core skill not found")
	}
	if byPrefixed, ok := cat.Find("tg-core"); !ok || byPrefixed.Name != "core" {
		t.Fatalf("Find(tg-core) = %+v, %v", byPrefixed, ok)
	}
	if !strings.Contains(core.Content, "The Chinese Green App") {
		t.Fatal("core skill must identify The Chinese Green App")
	}
	for _, f := range core.Files {
		if strings.HasPrefix(f.Path, "references/") {
			needle := "`" + f.Path + "`"
			if !strings.Contains(core.Content, needle) {
				t.Errorf("core SKILL.md does not route to %s", f.Path)
			}
		}
	}
	for _, s := range cat.Skills {
		if s.Name == "core" {
			continue
		}
		needle := "| `" + s.Name + "` |"
		if !strings.Contains(core.Content, needle) {
			t.Errorf("core SKILL.md does not route to skill %q", s.Name)
		}
	}
}

func TestOverrideSkillsDir(t *testing.T) {
	dir := t.TempDir()
	sdir := filepath.Join(dir, "tg-custom", "references")
	if err := os.MkdirAll(sdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tg-custom", "SKILL.md"), []byte("---\nname: tg-custom\ndescription: Custom guide\n---\n# Custom\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sdir, "notes.md"), []byte("Custom notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := env.Env{Getenv: func(k string) string {
		if k == "TG_SKILLS_DIR" {
			return dir
		}
		return ""
	}}
	cat, err := Load(e)
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Skills) != 1 || cat.Skills[0].Name != "custom" {
		t.Fatalf("got %+v", cat.Skills)
	}
}
