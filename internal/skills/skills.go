// Package skills loads, resolves, renders, and installs bundled or
// directory-overridden agent skills (`tg skills list|get|path|install`).
package skills

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/xiaotianxt/tg"
	"github.com/xiaotianxt/tg/internal/dict"
	"github.com/xiaotianxt/tg/internal/env"
)

var skillDirs = []string{"skills", "skill-data"}

// File is one supplementary reference or template inside a skill directory.
type File struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// Info describes one discovered skill.
type Info struct {
	Name        string
	Description string
	Content     string
	Files       []File
	Hidden      bool
	FSPath      string
}

// Catalog holds all discovered skills in alphabetical order.
type Catalog struct {
	Skills []Info
	Roots  []string
}

// Load discovers skills from $TG_SKILLS_DIR when set, or from the embedded
// binary bundle. All skill text is rendered with the real app name via dict.
func Load(e env.Env) (Catalog, error) {
	if custom := strings.TrimSpace(e.Var("TG_SKILLS_DIR")); custom != "" {
		st, err := os.Stat(custom)
		if err != nil || !st.IsDir() {
			return Catalog{}, fmt.Errorf("Skills directory not found: %s", custom)
		}
		var dirs []string
		for _, sub := range skillDirs {
			if st, err := os.Stat(filepath.Join(custom, sub)); err == nil && st.IsDir() {
				dirs = append(dirs, sub)
			}
		}
		if len(dirs) == 0 {
			dirs = []string{"."}
		}
		return loadFS(os.DirFS(custom), dirs, func(rel string) string {
			return filepath.Join(custom, filepath.FromSlash(rel))
		}), nil
	}
	return loadFS(tg.BundledSkills, skillDirs, func(rel string) string {
		return "builtin:" + rel
	}), nil
}

func loadFS(fsys fs.FS, roots []string, label func(string) string) Catalog {
	var all []Info
	var foundRoots []string
	for _, root := range roots {
		entries, err := fs.ReadDir(fsys, root)
		if err != nil {
			continue
		}
		foundRoots = append(foundRoots, label(root))
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			dir := path.Join(root, entry.Name())
			raw, err := fs.ReadFile(fsys, path.Join(dir, "SKILL.md"))
			if err != nil {
				continue
			}
			rendered := dict.RenderAppNames(string(raw))
			fm, ok := ParseFrontmatter(rendered)
			if !ok {
				continue
			}
			all = append(all, Info{
				Name:        fm.Name,
				Description: strings.Join(strings.Fields(fm.Description), " "),
				Content:     rendered,
				Files:       collectSupplementary(fsys, dir),
				Hidden:      fm.Hidden,
				FSPath:      label(dir),
			})
		}
	}
	slices.SortFunc(all, func(a, b Info) int { return strings.Compare(a.Name, b.Name) })
	return Catalog{Skills: all, Roots: foundRoots}
}

func collectSupplementary(fsys fs.FS, skillDir string) []File {
	var out []File
	for _, sub := range []string{"references", "templates"} {
		subDir := path.Join(skillDir, sub)
		entries, err := fs.ReadDir(fsys, subDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			raw, err := fs.ReadFile(fsys, path.Join(subDir, e.Name()))
			if err != nil {
				continue
			}
			out = append(out, File{
				Path:    sub + "/" + e.Name(),
				Content: dict.RenderAppNames(string(raw)),
			})
		}
	}
	slices.SortFunc(out, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return out
}

func (c Catalog) Visible() []Info {
	var out []Info
	for _, s := range c.Skills {
		if !s.Hidden {
			out = append(out, s)
		}
	}
	return out
}

func (c Catalog) Find(name string) (Info, bool) {
	for _, s := range c.Skills {
		if s.Name == name {
			return s, true
		}
	}
	return Info{}, false
}

func NotFoundError(name string) error {
	return fmt.Errorf("Skill not found: %s. Run `tg skills list` to see available skills.", name)
}

// Frontmatter is the parsed YAML header of a SKILL.md file.
type Frontmatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Hidden      bool   `yaml:"hidden"`
}

// ParseFrontmatter decodes YAML frontmatter using gopkg.in/yaml.v3.
func ParseFrontmatter(content string) (Frontmatter, bool) {
	trimmed := strings.TrimLeft(content, " \t\r\n")
	if !strings.HasPrefix(trimmed, "---") {
		return Frontmatter{}, false
	}
	after := trimmed[3:]
	end := strings.Index(after, "\n---")
	if end < 0 {
		return Frontmatter{}, false
	}
	var fm Frontmatter
	if err := yaml.Unmarshal([]byte(after[:end]), &fm); err != nil || strings.TrimSpace(fm.Name) == "" {
		return Frontmatter{}, false
	}
	fm.Name = strings.TrimSpace(fm.Name)
	return fm, true
}

// ResolveRef matches a `--ref` value by relative path, file name, or stem.
func ResolveRef(files []File, wanted string) (File, error) {
	clean := strings.TrimPrefix(wanted, "./")
	var matches []File
	for _, f := range files {
		base := path.Base(f.Path)
		stem := strings.TrimSuffix(base, path.Ext(base))
		if f.Path == clean || base == clean || stem == clean {
			matches = append(matches, f)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return File{}, fmt.Errorf("Reference not found: %s", wanted)
	default:
		names := make([]string, len(matches))
		for i, m := range matches {
			names[i] = m.Path
		}
		return File{}, fmt.Errorf("Ambiguous reference %s: matches %s", wanted, strings.Join(names, ", "))
	}
}

func ResolveRefs(skill Info, refs []string) ([]File, error) {
	var selected []File
	seen := map[string]bool{}
	for _, wanted := range refs {
		f, err := ResolveRef(skill.Files, wanted)
		if err != nil {
			avail := skill.Name + " has no references"
			if len(skill.Files) > 0 {
				paths := make([]string, len(skill.Files))
				for i, sf := range skill.Files {
					paths[i] = sf.Path
				}
				avail = "Available: " + strings.Join(paths, ", ")
			}
			return nil, fmt.Errorf("%s. %s", err.Error(), avail)
		}
		if !seen[f.Path] {
			seen[f.Path] = true
			selected = append(selected, f)
		}
	}
	return selected, nil
}

func TruncateDescription(desc string, maxRunes int) string {
	runes := []rune(desc)
	if len(runes) <= maxRunes {
		return desc
	}
	cut := string(runes[:maxRunes])
	if idx := strings.LastIndexByte(cut, ' '); idx > 0 {
		return cut[:idx] + "..."
	}
	return cut + "..."
}

// Install writes the rendered SKILL.md (or thin discovery stub when stub=true)
// into dir (default $CODEX_HOME/skills/tg or ~/.codex/skills/tg).
func Install(e env.Env, dir string, stub bool) (string, error) {
	if dir == "" {
		home := e.Var("CODEX_HOME")
		if home == "" {
			if e.Home == "" {
				return "", errors.New("HOME is not set; pass --dir to choose a skill directory")
			}
			home = filepath.Join(e.Home, ".codex")
		}
		dir = filepath.Join(home, "skills", "tg")
	}
	if st, err := os.Lstat(dir); err == nil && st.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%s is a symlink; remove it explicitly or choose --dir", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("Cannot create %s: %w", dir, err)
	}
	template := tg.SkillTemplate
	if stub {
		raw, err := fs.ReadFile(tg.BundledSkills, "skills/tg/SKILL.md")
		if err != nil {
			return "", fmt.Errorf("Read bundled stub skill: %w", err)
		}
		template = string(raw)
	}
	dest := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(dest, []byte(dict.RenderAppNames(template)), 0o644); err != nil {
		return "", fmt.Errorf("Cannot write %s: %w", dest, err)
	}
	return dest, nil
}
