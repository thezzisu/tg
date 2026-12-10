package skills

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaotianxt/tg/internal/env"
)

func TestParseFrontmatter(t *testing.T) {
	fm, ok := ParseFrontmatter("---\nname: core\ndescription: First line\n  second line\n---\n# Core\n")
	if !ok || fm.Name != "core" || fm.Description != "First line second line" || fm.Hidden {
		t.Fatalf("got %+v ok=%v", fm, ok)
	}
	fm, ok = ParseFrontmatter("---\nname: stub\ndescription: Stub.\nhidden: true\n---\n")
	if !ok || !fm.Hidden {
		t.Fatalf("expected hidden=true, ok=%v", ok)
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
	for _, f := range core.Files {
		if strings.HasPrefix(f.Path, "references/") {
			needle := "`" + f.Path + "`"
			if !strings.Contains(core.Content, needle) {
				t.Errorf("core SKILL.md does not route to %s", f.Path)
			}
		}
	}
	for _, s := range cat.Visible() {
		if s.Name == "core" {
			continue
		}
		needle := "| `" + s.Name + "` |"
		if !strings.Contains(core.Content, needle) {
			t.Errorf("core SKILL.md does not route to visible skill %q", s.Name)
		}
	}
	// The discovery stub exists by name (`tg`) but stays hidden from Visible().
	stub, ok := cat.Find("tg")
	if !ok || !stub.Hidden {
		t.Fatalf("expected hidden discovery stub 'tg', got %+v, %v", stub, ok)
	}
	for _, v := range cat.Visible() {
		if v.Name == "tg" {
			t.Fatal("hidden discovery stub appeared in Visible()")
		}
	}
}

func TestOverrideSkillsDir(t *testing.T) {
	dir := t.TempDir()
	sdir := filepath.Join(dir, "custom", "references")
	if err := os.MkdirAll(sdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "custom", "SKILL.md"), []byte("---\nname: custom\ndescription: Custom Telegram guide\n---\n# Custom\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sdir, "notes.md"), []byte("Telegram notes\n"), 0o644); err != nil {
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
	if len(cat.Visible()) != 1 || cat.Visible()[0].Name != "custom" {
		t.Fatalf("got %+v", cat.Visible())
	}
	// Cover names in custom skills are rendered to real app names too.
	if strings.Contains(cat.Visible()[0].Description, "Telegram") {
		t.Fatalf("description was not rendered through dict: %q", cat.Visible()[0].Description)
	}
}
