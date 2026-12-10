package media

import (
	"crypto/md5"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/thezzisu/tg/v2/internal/par"
)

// Category is a kind of cached media the export index covers.
type Category string

const (
	Image Category = "Image"
	Video Category = "Video"
	File  Category = "File"
)

// Index is export's fuzzy lookup of cached media files for one chat.
type Index struct {
	categories map[Category]*categoryIndex
}

type indexedFile struct {
	path      string
	lowerName string
	lowerStem string
	rank      int // 2 = original (_h), 1 = standard, 0 = thumbnail (_t / thumb / .pic_thm)
	// size+1 once read, 0 before. Only files that compete for one key need
	// it, and statting every cached file dominated the directory walk.
	size atomic.Int64
}

func (f *indexedFile) len() int64 {
	if v := f.size.Load(); v > 0 {
		return v - 1
	}
	var n int64
	if st, err := os.Lstat(f.path); err == nil {
		n = st.Size()
	}
	f.size.Store(n + 1)
	return n
}

// better prefers higher-resolution variants (_h > standard > thumbnail), then
// larger files within the same variant tier.
func (f *indexedFile) better(than *indexedFile) bool {
	if f.rank != than.rank {
		return f.rank > than.rank
	}
	return f.len() > than.len()
}

type categoryIndex struct {
	files       []*indexedFile
	exactNames  map[string][]int
	exactStems  map[string][]int
	sortedNames []int // indices into files, by lowerName
}

type dirSpec struct {
	path     string
	category Category
}

// LoadIndex scans the media directories of sessionID for categories: 3.x
// `Message/MessageTemp/<session>/<category>`, 4.x `msg/attach/*/*/Img` for
// images, `msg/file` and `msg/attach/<md5(session)>/**/F` for files,
// `msg/video/*` for videos, and the Windows 4.x `FileStorage` trees. Missing
// directories are skipped.
func LoadIndex(base, sessionID string, categories []Category, jobs int) *Index {
	jobs = par.Jobs(jobs, 8)
	dirs := discoverMediaDirs(base, sessionID, categories, jobs)
	scanned := par.Map(dirs, jobs, func(d dirSpec) []*indexedFile {
		var files []*indexedFile
		scanFiles(d.path, &files)
		return files
	})
	byCategory := map[Category][]*indexedFile{}
	for i, files := range scanned {
		byCategory[dirs[i].category] = append(byCategory[dirs[i].category], files...)
	}
	idx := &Index{categories: map[Category]*categoryIndex{}}
	for c, files := range byCategory {
		idx.categories[c] = newCategoryIndex(files)
	}
	return idx
}

// Find returns the best cached file for identifier in category.
func (idx *Index) Find(category Category, identifier string) (string, bool) {
	all := idx.FindAll(category, identifier)
	if len(all) == 0 {
		return "", false
	}
	return all[0], true
}

// FindAll returns every matching cached file for identifier in category,
// ordered from best variant (`_h` > standard > thumbnail, then larger size)
// down to fallback copies.
func (idx *Index) FindAll(category Category, identifier string) []string {
	if idx == nil {
		return nil
	}
	c := idx.categories[category]
	if c == nil {
		return nil
	}
	return c.findAll(category, identifier)
}

func newCategoryIndex(files []*indexedFile) *categoryIndex {
	c := &categoryIndex{
		files:       files,
		exactNames:  map[string][]int{},
		exactStems:  map[string][]int{},
		sortedNames: make([]int, len(files)),
	}
	for i, f := range files {
		c.exactNames[f.lowerName] = append(c.exactNames[f.lowerName], i)
		c.exactStems[f.lowerStem] = append(c.exactStems[f.lowerStem], i)
		c.sortedNames[i] = i
	}
	slices.SortStableFunc(c.sortedNames, func(a, b int) int {
		return strings.Compare(files[a].lowerName, files[b].lowerName)
	})
	return c
}

func (c *categoryIndex) findAll(category Category, identifier string) []string {
	lower := strings.ToLower(strings.TrimSpace(identifier))
	if lower == "" {
		return nil
	}
	_, wantExt := splitName(lower)
	requireExt := category == File && wantExt != ""

	if out := c.rankCandidates(c.exactMatches(lower, category != File), wantExt, requireExt); len(out) > 0 {
		return out
	}
	if !requireExt {
		if stem := pathStem(lower); stem != "" && stem != lower {
			if out := c.rankCandidates(c.exactMatches(stem, category != File), "", false); len(out) > 0 {
				return out
			}
		}
	}
	if out := c.rankCandidates(c.prefixMatches(lower), wantExt, requireExt); len(out) > 0 {
		return out
	}
	return c.rankCandidates(c.containsMatches(lower), wantExt, requireExt)
}

func (c *categoryIndex) exactMatches(needle string, includeImageVariants bool) []int {
	var cands []int
	cands = append(cands, c.exactNames[needle]...)
	cands = append(cands, c.exactStems[needle]...)
	if includeImageVariants {
		cands = append(cands, c.exactStems[needle+"_h"]...)
		cands = append(cands, c.exactStems[needle+"_t"]...)
	}
	return cands
}

func (c *categoryIndex) prefixMatches(needle string) []int {
	start, _ := slices.BinarySearchFunc(c.sortedNames, needle, func(i int, n string) int {
		return strings.Compare(c.files[i].lowerName, n)
	})
	var cands []int
	for _, i := range c.sortedNames[start:] {
		if !strings.HasPrefix(c.files[i].lowerName, needle) {
			break
		}
		cands = append(cands, i)
	}
	return cands
}

func (c *categoryIndex) containsMatches(needle string) []int {
	var cands []int
	for i, f := range c.files {
		if strings.Contains(f.lowerName, needle) {
			cands = append(cands, i)
		}
	}
	return cands
}

func (c *categoryIndex) rankCandidates(cands []int, wantExt string, requireExt bool) []string {
	if len(cands) == 0 {
		return nil
	}
	seenIdx := make(map[int]bool, len(cands))
	filtered := make([]int, 0, len(cands))
	for _, idx := range cands {
		if seenIdx[idx] {
			continue
		}
		seenIdx[idx] = true
		if requireExt {
			if _, ext := splitName(c.files[idx].lowerName); ext != wantExt {
				continue
			}
		}
		filtered = append(filtered, idx)
	}
	if len(filtered) == 0 {
		return nil
	}
	slices.SortStableFunc(filtered, func(a, b int) int {
		fa, fb := c.files[a], c.files[b]
		if fa.better(fb) {
			return -1
		}
		if fb.better(fa) {
			return 1
		}
		return 0
	})
	var out []string
	seenPath := map[string]bool{}
	for _, idx := range filtered {
		p := c.files[idx].path
		if !seenPath[p] && isFile(p) {
			seenPath[p] = true
			out = append(out, p)
		}
	}
	return out
}

// pathStem is Rust's Path::file_stem of an identifier: the last path
// component without its extension, "" when there is no component.
func pathStem(p string) string {
	p = strings.TrimRight(p, "/")
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		p = p[i+1:]
	}
	if p == "" || p == "." || p == ".." {
		return ""
	}
	stem, _ := splitName(p)
	return stem
}

// discoverMediaDirs lists candidate directories. A candidate may be missing
// or not a directory; scanning it then finds nothing.
func discoverMediaDirs(base, sessionID string, categories []Category, jobs int) []dirSpec {
	var dirs []dirSpec
	for _, c := range categories {
		if d := filepath.Join(base, "Message/MessageTemp", sessionID, string(c)); isDir(d) {
			dirs = append(dirs, dirSpec{d, c})
		}
	}
	attach := filepath.Join(base, "msg/attach")
	if slices.Contains(categories, Image) && isDir(attach) {
		dirs = append(dirs, discoverAttachImageDirs(attach, jobs)...)
	}
	if slices.Contains(categories, File) {
		if d := filepath.Join(base, "msg/file"); isDir(d) {
			dirs = append(dirs, dirSpec{d, File})
		}
		if session := filepath.Join(attach, md5Hex(sessionID)); isDir(session) {
			walkAttachFileDirs(session, &dirs)
		}
	}
	if slices.Contains(categories, Video) {
		videos := filepath.Join(base, "msg/video")
		entries, _ := os.ReadDir(videos)
		for _, e := range entries {
			if d := filepath.Join(videos, e.Name()); isDir(d) {
				dirs = append(dirs, dirSpec{d, Video})
			}
		}
	}
	if isDir(filepath.Join(base, "FileStorage")) {
		appendFileStorageDirs(base, sessionID, categories, &dirs)
	}
	slices.SortFunc(dirs, func(a, b dirSpec) int {
		if c := strings.Compare(a.path, b.path); c != 0 {
			return c
		}
		return strings.Compare(string(a.category), string(b.category))
	})
	return slices.Compact(dirs)
}

func appendFileStorageDirs(base, sessionID string, categories []Category, dirs *[]dirSpec) {
	fileStorage := filepath.Join(base, "FileStorage")
	msgAttach := filepath.Join(fileStorage, "MsgAttach", md5Hex(sessionID))
	if slices.Contains(categories, Image) {
		appendMediaMonthDirs(filepath.Join(fileStorage, "Image"), Image, []string{"Thumb"}, dirs)
		walkNamedMediaDirs(msgAttach, []string{"Image", "Img"}, Image, true, dirs)
	}
	if slices.Contains(categories, Video) {
		appendMediaMonthDirs(filepath.Join(fileStorage, "Video"), Video, nil, dirs)
		walkNamedMediaDirs(msgAttach, []string{"Video"}, Video, false, dirs)
	}
	if slices.Contains(categories, File) {
		appendMediaMonthDirs(filepath.Join(fileStorage, "File"), File, nil, dirs)
		walkNamedMediaDirs(msgAttach, []string{"File", "F"}, File, false, dirs)
	}
}

func appendMediaMonthDirs(root string, category Category, excluded []string, dirs *[]dirSpec) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || hasDirectoryName(entry.Name(), excluded) {
			continue
		}
		*dirs = append(*dirs, dirSpec{filepath.Join(root, entry.Name()), category})
	}
}

func walkNamedMediaDirs(root string, names []string, category Category, excludeThumbnails bool, dirs *[]dirSpec) {
	if !isDir(root) {
		return
	}
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if path == root || !entry.IsDir() {
			return nil
		}
		if strings.EqualFold(entry.Name(), "Rec") {
			return filepath.SkipDir
		}
		if !hasDirectoryName(entry.Name(), names) {
			return nil
		}
		if excludeThumbnails && strings.EqualFold(filepath.Base(filepath.Dir(path)), "Thumb") {
			return filepath.SkipDir
		}
		*dirs = append(*dirs, dirSpec{path, category})
		return filepath.SkipDir
	})
}

func hasDirectoryName(name string, candidates []string) bool {
	for _, candidate := range candidates {
		if strings.EqualFold(name, candidate) {
			return true
		}
	}
	return false
}

// discoverAttachImageDirs lists `<chat>/<month>/Img` for every chat without
// statting each Img: the scan's own ReadDir rejects missing ones, in
// parallel. Listing months needs one directory open per chat, so that runs
// in parallel too. ReadDir follows symlinks and fails on non-directories.
func discoverAttachImageDirs(attach string, jobs int) []dirSpec {
	chats, err := os.ReadDir(attach)
	if err != nil {
		return nil
	}
	chatPaths := make([]string, len(chats))
	for i, c := range chats {
		chatPaths[i] = filepath.Join(attach, c.Name())
	}
	perChat := par.Map(chatPaths, jobs, func(chat string) []dirSpec {
		months, _ := os.ReadDir(chat)
		out := make([]dirSpec, len(months))
		for i, m := range months {
			out[i] = dirSpec{filepath.Join(chat, m.Name(), "Img"), Image}
		}
		return out
	})
	var dirs []dirSpec
	for _, d := range perChat {
		dirs = append(dirs, d...)
	}
	return dirs
}

// walkAttachFileDirs collects every directory named F below dir, following
// symlinked directories.
func walkAttachFileDirs(dir string, dirs *[]dirSpec) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		isDirectory := e.IsDir()
		if e.Type()&os.ModeSymlink != 0 {
			isDirectory = isDir(p)
		}
		if !isDirectory {
			continue
		}
		if strings.EqualFold(e.Name(), "Rec") {
			continue
		}
		if e.Name() == "F" {
			*dirs = append(*dirs, dirSpec{p, File})
		} else {
			walkAttachFileDirs(p, dirs)
		}
	}
}

// scanFiles indexes regular files below dir. Entries are not followed
// through symlinks.
func scanFiles(dir string, files *[]*indexedFile) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			scanFiles(p, files)
			continue
		}
		if !e.Type().IsRegular() {
			continue
		}
		lower := strings.ToLower(e.Name())
		stem, _ := splitName(lower)
		*files = append(*files, &indexedFile{
			path:      p,
			lowerName: lower,
			lowerStem: stem,
			rank:      variantRank(lower, stem),
		})
	}
}

func variantRank(lowerName, lowerStem string) int {
	if strings.Contains(lowerName, ".pic_thm") || strings.Contains(lowerName, "thumb") || strings.HasSuffix(lowerStem, "_t") {
		return 0
	}
	if strings.HasSuffix(lowerStem, "_h") {
		return 2
	}
	return 1
}

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}
