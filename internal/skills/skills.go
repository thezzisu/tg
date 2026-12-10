// Package skills loads and resolves bundled or directory-overridden agent
// skills (`tg skills list|get|path`).
package skills

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/thezzisu/tg/v2"
	"github.com/thezzisu/tg/v2/internal/env"
)

const skillPrefix = "tg-"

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
	FSPath      string
}

// Catalog holds all discovered skills in alphabetical order.
type Catalog struct {
	Skills []Info
	Root   string
}

// Load discovers skills from $TG_SKILLS_DIR when set, or from the embedded
// `skills/` filesystem. Directory names use `tg-<name>` and expose `<name>`.
func Load(e env.Env) (Catalog, error) {
	if custom := strings.TrimSpace(e.Var("TG_SKILLS_DIR")); custom != "" {
		st, err := os.Stat(custom)
		if err != nil || !st.IsDir() {
			return Catalog{}, fmt.Errorf("Skills directory not found: %s", custom)
		}
		root := "."
		if st, err := os.Stat(filepath.Join(custom, "skills")); err == nil && st.IsDir() {
			root = "skills"
		}
		return loadFS(os.DirFS(custom), root, func(rel string) string {
			if rel == "." {
				return custom
			}
			return filepath.Join(custom, filepath.FromSlash(rel))
		}), nil
	}
	return loadFS(tg.BundledSkills, "skills", func(rel string) string {
		return "builtin:" + rel
	}), nil
}

func loadFS(fsys fs.FS, root string, label func(string) string) Catalog {
	entries, err := fs.ReadDir(fsys, root)
	if err != nil {
		return Catalog{Root: label(root)}
	}
	var all []Info
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := path.Join(root, entry.Name())
		raw, err := fs.ReadFile(fsys, path.Join(dir, "SKILL.md"))
		if err != nil {
			continue
		}
		content := string(raw)
		fm, ok := ParseFrontmatter(content)
		if !ok {
			continue
		}
		name := strings.TrimPrefix(entry.Name(), skillPrefix)
		if name == "" {
			name = strings.TrimPrefix(fm.Name, skillPrefix)
		}
		all = append(all, Info{
			Name:        name,
			Description: strings.Join(strings.Fields(fm.Description), " "),
			Content:     content,
			Files:       collectSupplementary(fsys, dir),
			FSPath:      label(dir),
		})
	}
	slices.SortFunc(all, func(a, b Info) int { return strings.Compare(a.Name, b.Name) })
	return Catalog{Skills: all, Root: label(root)}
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
				Content: string(raw),
			})
		}
	}
	slices.SortFunc(out, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return out
}

func (c Catalog) Find(name string) (Info, bool) {
	key := strings.TrimPrefix(strings.TrimSpace(name), skillPrefix)
	for _, s := range c.Skills {
		if s.Name == key {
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
