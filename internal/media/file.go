package media

import (
	"crypto/md5"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// FileMatchStatus describes the outcome of resolving one file attachment.
type FileMatchStatus int

const (
	FileMatched FileMatchStatus = iota
	FileMissing
	FileAmbiguous
)

// FileSpec carries all metadata known for one file attachment (top-level or
// embedded in a forwarded chat-history record) so identically named files can
// be disambiguated by path scope, month, extension, byte length, and MD5.
type FileSpec struct {
	StoredName string
	Title      string
	Ext        string
	Size       uint64
	MD5        string
	Month      string
	Forwarded  *ForwardedRef
}

// FileResolution is what FileCatalog.Resolve found for one FileSpec.
type FileResolution struct {
	Status     FileMatchStatus
	Path       string
	Candidates int
}

// FileCatalog indexes cached file attachments of one account/session for
// disambiguated file export.
type FileCatalog struct {
	base         string
	attachMonths []string
	files        []*catalogFile
}

type catalogFile struct {
	path          string
	baseName      string
	lowerName     string
	lowerStem     string
	lowerExt      string
	month         string
	sessionScoped bool

	statOnce sync.Once
	size     int64
	statOK   bool

	md5Once sync.Once
	digest  string
}

func (f *catalogFile) fileSize() (int64, bool) {
	f.statOnce.Do(func() {
		if st, err := os.Stat(f.path); err == nil && st.Mode().IsRegular() && st.Size() >= 0 {
			f.size, f.statOK = st.Size(), true
		}
	})
	return f.size, f.statOK
}

func (f *catalogFile) fileMD5() string {
	f.md5Once.Do(func() {
		f.digest = md5FileHex(f.path)
	})
	return f.digest
}

// NewFileCatalog indexes session-scoped and shared file attachment directories
// under base.
func NewFileCatalog(base, sessionID string) *FileCatalog {
	chatHash := md5Hex(sessionID)
	cat := &FileCatalog{base: base}

	attachChat := filepath.Join(base, "msg/attach", chatHash)
	cat.attachMonths = append(cat.attachMonths, monthDirs(attachChat, "")...)

	fileStorage := filepath.Join(base, "FileStorage")
	if isDir(fileStorage) {
		fsChat := filepath.Join(fileStorage, "MsgAttach", chatHash)
		cat.attachMonths = append(cat.attachMonths, monthDirs(fsChat, "")...)
	}

	seen := map[string]bool{}
	addFile := func(p string, sessionScoped bool) {
		if seen[p] {
			return
		}
		seen[p] = true
		baseName := filepath.Base(p)
		lower := strings.ToLower(baseName)
		stem, ext := splitName(lower)
		cat.files = append(cat.files, &catalogFile{
			path:          p,
			baseName:      baseName,
			lowerName:     lower,
			lowerStem:     stem,
			lowerExt:      ext,
			month:         extractPathMonth(base, p),
			sessionScoped: sessionScoped,
		})
	}

	// 1. Session-scoped file directories.
	if d := filepath.Join(base, "Message/MessageTemp", sessionID, "File"); isDir(d) {
		walkRegularFiles(d, false, func(p string) { addFile(p, true) })
	}
	if isDir(attachChat) {
		var fDirs []dirSpec
		walkAttachFileDirs(attachChat, &fDirs)
		for _, d := range fDirs {
			walkRegularFiles(d.path, true, func(p string) { addFile(p, true) })
		}
	}
	if isDir(fileStorage) {
		fsChat := filepath.Join(fileStorage, "MsgAttach", chatHash)
		var fDirs []dirSpec
		walkNamedMediaDirs(fsChat, []string{"File", "F"}, File, false, &fDirs)
		for _, d := range fDirs {
			walkRegularFiles(d.path, true, func(p string) { addFile(p, true) })
		}
	}

	// 2. Shared account file directories.
	if d := filepath.Join(base, "msg/file"); isDir(d) {
		walkRegularFiles(d, false, func(p string) { addFile(p, false) })
	}
	if d := filepath.Join(fileStorage, "File"); isDir(d) {
		walkRegularFiles(d, false, func(p string) { addFile(p, false) })
	}
	return cat
}

// Resolve locates the cached file matching spec, rejecting wrong extensions or
// mismatched sizes/digests and reporting FileAmbiguous when multiple distinct
// files remain indistinguishable.
func (cat *FileCatalog) Resolve(spec FileSpec) FileResolution {
	if cat == nil {
		return FileResolution{Status: FileMissing}
	}
	stored := strings.TrimSpace(spec.StoredName)
	title := strings.TrimSpace(spec.Title)
	ext := strings.ToLower(strings.TrimLeft(strings.TrimSpace(spec.Ext), "."))
	if strings.Contains(ext, ".") {
		_, ext = splitName("x." + ext)
	}
	if ext == "" && stored != "" {
		_, ext = splitName(strings.ToLower(stored))
	}
	if ext == "" && title != "" {
		_, ext = splitName(strings.ToLower(title))
	}
	md5Want := strings.ToLower(strings.TrimSpace(spec.MD5))
	if !IsMediaID(md5Want) {
		md5Want = ""
	}

	if spec.Forwarded != nil && isValidForwardedSlot(spec.Forwarded.Slot) {
		if res, handled := cat.resolveForwarded(spec, stored, title, ext, md5Want); handled {
			return res
		}
	}

	if stored == "" && title == "" && md5Want == "" {
		return FileResolution{Status: FileMissing}
	}

	var matches []*catalogFile
	for _, f := range cat.files {
		if ext != "" && f.lowerExt != ext {
			continue
		}
		if stored != "" || title != "" {
			if !matchesTargetFileName(f.lowerName, f.lowerStem, f.lowerExt, stored, title) {
				continue
			}
		}
		sz, ok := f.fileSize()
		if !ok {
			continue
		}
		if spec.Size > 0 && uint64(sz) != spec.Size {
			continue
		}
		if md5Want != "" && f.fileMD5() != md5Want {
			continue
		}
		matches = append(matches, f)
	}
	if len(matches) == 0 {
		return FileResolution{Status: FileMissing}
	}

	// Narrow by session-scoped attachment directory first.
	if narrowed := filterCatalogFiles(matches, func(f *catalogFile) bool { return f.sessionScoped }); len(narrowed) > 0 {
		matches = narrowed
	}
	// Narrow by exact packed stored filename when available.
	if stored != "" {
		if narrowed := filterCatalogFiles(matches, func(f *catalogFile) bool { return strings.EqualFold(f.baseName, stored) }); len(narrowed) > 0 {
			matches = narrowed
		}
	}
	// Narrow by the message's YYYY-MM month when at least one candidate lies in that month.
	month := spec.Month
	if month == "" && spec.Forwarded != nil {
		month = spec.Forwarded.Month
	}
	if isMonthName(month) {
		if narrowed := filterCatalogFiles(matches, func(f *catalogFile) bool { return f.month == month }); len(narrowed) > 0 {
			matches = narrowed
		} else if md5Want == "" && stored == "" && spec.Size == 0 {
			// Without MD5, packed stored name, or byte length, never cross-assign a
			// file explicitly scoped to a different YYYY-MM directory.
			matches = filterCatalogFiles(matches, func(f *catalogFile) bool { return f.month == "" })
			if len(matches) == 0 {
				return FileResolution{Status: FileMissing}
			}
		}
	}

	return deduplicateByContent(matches)
}

func (cat *FileCatalog) resolveForwarded(spec FileSpec, stored, title, ext, md5Want string) (FileResolution, bool) {
	ref := spec.Forwarded
	month := ref.Month
	if month == "" {
		month = spec.Month
	}
	months := orderedMonths(cat.attachMonths, month)
	if len(months) == 0 {
		return FileResolution{}, false
	}

	knownRecordDir := safeRecordDir(ref.RecordDir)
	var slotDirs []string
	var directFiles []string

	collectSlot := func(recDir string) {
		fRoot := filepath.Join(recDir, "F")
		slotPath := filepath.Join(fRoot, ref.Slot)
		if isDir(slotPath) {
			slotDirs = append(slotDirs, slotPath)
		} else if isFile(slotPath) {
			directFiles = append(directFiles, slotPath)
		}
		if ext != "" {
			if p := slotPath + "." + ext; isFile(p) {
				directFiles = append(directFiles, p)
			}
		}
	}

	if knownRecordDir != "" {
		for _, m := range months {
			collectSlot(filepath.Join(m, "Rec", knownRecordDir))
		}
	} else if ref.LocalID > 0 {
		prefix := strconv.FormatInt(ref.LocalID, 10) + "_"
		for _, m := range months {
			recRoot := filepath.Join(m, "Rec")
			entries, err := os.ReadDir(recRoot)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if e.IsDir() && strings.HasPrefix(e.Name(), prefix) {
					collectSlot(filepath.Join(recRoot, e.Name()))
				}
			}
		}
	} else if spec.Size > 0 || md5Want != "" {
		for _, m := range months {
			recRoot := filepath.Join(m, "Rec")
			entries, err := os.ReadDir(recRoot)
			if err != nil {
				continue
			}
			for _, e := range entries {
				if e.IsDir() {
					collectSlot(filepath.Join(recRoot, e.Name()))
				}
			}
		}
	}

	var rawPaths []string
	rawPaths = append(rawPaths, directFiles...)
	for _, d := range slotDirs {
		walkRegularFiles(d, true, func(p string) { rawPaths = append(rawPaths, p) })
	}
	if len(rawPaths) == 0 {
		return FileResolution{}, false
	}

	var cands []*catalogFile
	seen := map[string]bool{}
	for _, p := range rawPaths {
		if seen[p] {
			continue
		}
		seen[p] = true
		baseName := filepath.Base(p)
		lower := strings.ToLower(baseName)
		stem, cExt := splitName(lower)
		// Direct extensionless slot file (`F/<slot>`) is allowed when RecordDir is explicit.
		if ext != "" && cExt != "" && cExt != ext {
			continue
		}
		if knownRecordDir == "" && (stored != "" || title != "") {
			if !matchesTargetFileName(lower, stem, cExt, stored, title) {
				continue
			}
		}
		cf := &catalogFile{
			path:      p,
			baseName:  baseName,
			lowerName: lower,
			lowerStem: stem,
			lowerExt:  cExt,
		}
		sz, ok := cf.fileSize()
		if !ok {
			continue
		}
		if spec.Size > 0 && uint64(sz) != spec.Size {
			continue
		}
		if md5Want != "" && cf.fileMD5() != md5Want {
			continue
		}
		cands = append(cands, cf)
	}
	if len(cands) == 0 {
		if knownRecordDir != "" {
			return FileResolution{Status: FileMissing}, true
		}
		return FileResolution{}, false
	}
	if title != "" || stored != "" {
		if named := filterCatalogFiles(cands, func(f *catalogFile) bool {
			return matchesTargetFileName(f.lowerName, f.lowerStem, f.lowerExt, stored, title)
		}); len(named) > 0 {
			cands = named
		}
	}
	return deduplicateByContent(cands), true
}

func deduplicateByContent(matches []*catalogFile) FileResolution {
	if len(matches) == 1 {
		return FileResolution{Status: FileMatched, Path: matches[0].path}
	}
	var distinct []string
	seenDigest := map[string]bool{}
	firstPath := matches[0].path
	for _, m := range matches {
		d := m.fileMD5()
		if d == "" {
			// Unreadable mid-flight; count its path as distinct so we fail closed.
			d = "path:" + m.path
		}
		if !seenDigest[d] {
			seenDigest[d] = true
			distinct = append(distinct, d)
		}
	}
	if len(distinct) == 1 {
		return FileResolution{Status: FileMatched, Path: firstPath}
	}
	return FileResolution{Status: FileAmbiguous, Candidates: len(distinct)}
}

func filterCatalogFiles(in []*catalogFile, keep func(*catalogFile) bool) []*catalogFile {
	var out []*catalogFile
	for _, f := range in {
		if keep(f) {
			out = append(out, f)
		}
	}
	return out
}

func matchesTargetFileName(candLower, candStem, candExt, stored, title string) bool {
	for _, target := range []string{stored, title} {
		target = strings.ToLower(strings.TrimSpace(target))
		if target == "" {
			continue
		}
		if candLower == target {
			return true
		}
		tStem, tExt := splitName(target)
		if tStem == "" {
			continue
		}
		if tExt != "" && candExt != tExt {
			continue
		}
		if candStem == tStem || isNumberedDuplicateStem(candStem, tStem) {
			return true
		}
	}
	return false
}

// isNumberedDuplicateStem matches browser/client duplicate download suffixes
// such as `report(1)` or `report (1)` for base stem `report`.
func isNumberedDuplicateStem(candStem, baseStem string) bool {
	rest, ok := strings.CutPrefix(candStem, baseStem)
	if !ok || rest == "" {
		return false
	}
	rest = strings.TrimPrefix(rest, " ")
	if !strings.HasPrefix(rest, "(") || !strings.HasSuffix(rest, ")") {
		return false
	}
	digits := rest[1 : len(rest)-1]
	if digits == "" {
		return false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return false
		}
	}
	return true
}

func orderedMonths(attachMonths []string, prefer string) []string {
	if !isMonthName(prefer) || len(attachMonths) <= 1 {
		return attachMonths
	}
	var out []string
	for _, m := range attachMonths {
		if filepath.Base(m) == prefer {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return attachMonths
	}
	for _, m := range attachMonths {
		if filepath.Base(m) != prefer {
			out = append(out, m)
		}
	}
	return out
}

func extractPathMonth(base, fullPath string) string {
	rel, err := filepath.Rel(base, fullPath)
	if err != nil {
		rel = fullPath
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if isMonthName(part) {
			return part
		}
	}
	return ""
}

func walkRegularFiles(dir string, skipRec bool, fn func(string)) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if skipRec && strings.EqualFold(e.Name(), "Rec") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if e.IsDir() {
			walkRegularFiles(p, skipRec, fn)
			continue
		}
		if e.Type().IsRegular() {
			fn(p)
		}
	}
}

func md5FileHex(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := md5.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func md5BytesHex(data []byte) string {
	sum := md5.Sum(data)
	return hex.EncodeToString(sum[:])
}
