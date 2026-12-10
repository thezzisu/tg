// Package keys manages tg's SQLite state database (`state.db`), SQLCipher
// page-1 HMAC verification, and PBKDF2-HMAC-SHA512 database key derivation.
package keys

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha512"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/thezzisu/tg/v2/internal/par"
	"github.com/thezzisu/tg/v2/internal/paths"
)

// PageSize is the SQLCipher page size of every source database.
const PageSize = 4096

var sqliteHeader = []byte("SQLite format 3\x00")

const (
	saltSize      = 16
	ivSize        = 16
	hmacSize      = 64
	keySize       = 32
	kdfRounds     = 256_000
	deriveAutoCap = 8
)

// DerivedKey holds the 16-byte page-1 salt and verified 32-byte encryption key
// for one encrypted source database.
type DerivedKey struct {
	Salt [16]byte
	Key  [32]byte
}

// KeyMap maps a database's relative path under db_storage to its DerivedKey.
type KeyMap map[string]DerivedKey

// Wipe zeroes every key in km.
func (km KeyMap) Wipe() {
	for k, v := range km {
		clear(v.Key[:])
		clear(v.Salt[:])
		km[k] = v
	}
}

// SourceDatabase is one cataloged *.db file under db_storage.
type SourceDatabase struct {
	RelPath  string
	FullPath string
}

// CollectSourceDatabases lists every *.db file under root, sorted by relative path.
func CollectSourceDatabases(root string) ([]SourceDatabase, error) {
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return nil, errors.New("Source database directory does not exist")
	}
	var out []SourceDatabase
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			rel, _ := filepath.Rel(root, p)
			return fmt.Errorf("Cannot read source directory %s: %w", rel, err)
		}
		if d.Type().IsRegular() && filepath.Ext(p) == ".db" {
			rel, _ := filepath.Rel(root, p)
			out = append(out, SourceDatabase{RelPath: filepath.ToSlash(rel), FullPath: p})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RelPath < out[j].RelPath })
	return out, nil
}

// ReadPage1 reads the first page of a database file.
func ReadPage1(path, label string) ([]byte, error) {
	f, err := paths.OpenSharedRead(path)
	if err != nil {
		return nil, fmt.Errorf("Cannot open source database %s: %w", label, err)
	}
	defer f.Close()
	page := make([]byte, PageSize)
	if _, err := io.ReadFull(f, page); err != nil {
		return nil, fmt.Errorf("Cannot read page 1 from %s: %w", label, err)
	}
	return page, nil
}

// KeyStatus is one database's key outcome.
type KeyStatus int

const (
	StatusMissing KeyStatus = iota
	StatusReused
	StatusDerived
)

func (s KeyStatus) String() string {
	switch s {
	case StatusReused:
		return "reused"
	case StatusDerived:
		return "derived"
	default:
		return "missing"
	}
}

// DatabaseOutcome is the per-database result of a derivation.
type DatabaseOutcome struct {
	RelPath string
	Status  KeyStatus
}

// Derivation is the result of deriving keys for one db_storage tree.
type Derivation struct {
	Outcomes     []DatabaseOutcome
	Keys         KeyMap
	DerivedSalts int
}

func (d Derivation) Total() int   { return len(d.Outcomes) }
func (d Derivation) Reused() int  { return d.count(StatusReused) }
func (d Derivation) Derived() int { return d.count(StatusDerived) }

func (d Derivation) count(status KeyStatus) int {
	n := 0
	for _, o := range d.Outcomes {
		if o.Status == status {
			n++
		}
	}
	return n
}

func (d Derivation) Missing() []string {
	var out []string
	for _, o := range d.Outcomes {
		if o.Status == StatusMissing {
			out = append(out, o.RelPath)
		}
	}
	return out
}

func (d Derivation) IsComplete() bool {
	return d.Total() > 0 && len(d.Missing()) == 0
}

type encryptedPage struct {
	rel   string
	page1 []byte
	salt  [16]byte
}

// DeriveFromStorage reads every encrypted database under dbStorage and returns
// verified keys, reusing still-valid existing keys and running PBKDF2 once per
// distinct new salt.
func DeriveFromStorage(material *[32]byte, dbStorage string, existing KeyMap, jobs int) (Derivation, error) {
	pages, err := loadEncryptedPages(dbStorage)
	if err != nil {
		return Derivation{}, err
	}
	return deriveForPages(material, pages, existing, jobs), nil
}

// ValidatesAgainstStorage reports whether material derives a key that verifies
// against at least one encrypted database under dbStorage.
func ValidatesAgainstStorage(material *[32]byte, dbStorage string) (bool, error) {
	pages, err := loadEncryptedPages(dbStorage)
	if err != nil {
		return false, err
	}
	for _, p := range pages {
		key := deriveEncryptionKey(material, &p.salt)
		ok := keyMatchesPage1(key[:], p.page1)
		clear(key[:])
		if ok {
			return true, nil
		}
	}
	return false, nil
}

// MatchStorage reports whether km holds at least one key that verifies against
// page 1 of an encrypted database under dbStorage.
func MatchStorage(km KeyMap, dbStorage string) (bool, error) {
	sources, err := CollectSourceDatabases(dbStorage)
	if err != nil {
		return false, err
	}
	for _, src := range sources {
		dk, ok := km[src.RelPath]
		if !ok {
			continue
		}
		page1, err := ReadPage1(src.FullPath, src.RelPath)
		if err != nil {
			continue
		}
		if len(page1) >= len(sqliteHeader) &&
			subtle.ConstantTimeCompare(page1[:len(sqliteHeader)], sqliteHeader) == 1 {
			continue
		}
		if keyMatchesPage1(dk.Key[:], page1) {
			return true, nil
		}
	}
	return false, nil
}

func loadEncryptedPages(dbStorage string) ([]encryptedPage, error) {
	sources, err := CollectSourceDatabases(dbStorage)
	if err != nil {
		return nil, err
	}
	var pages []encryptedPage
	for _, src := range sources {
		page1, err := ReadPage1(src.FullPath, src.RelPath)
		if err != nil {
			return nil, err
		}
		if len(page1) >= len(sqliteHeader) &&
			subtle.ConstantTimeCompare(page1[:len(sqliteHeader)], sqliteHeader) == 1 {
			continue
		}
		var p encryptedPage
		p.rel = src.RelPath
		p.page1 = page1
		copy(p.salt[:], page1[:saltSize])
		pages = append(pages, p)
	}
	return pages, nil
}

type saltGroup struct {
	salt    [16]byte
	sources []encryptedPage
}

func deriveForPages(material *[32]byte, pages []encryptedPage, existing KeyMap, jobs int) Derivation {
	outKeys := KeyMap{}
	status := make(map[string]KeyStatus, len(pages))
	allPaths := make([]string, 0, len(pages))

	grouped := map[[16]byte][]encryptedPage{}
	var order [][16]byte
	for _, p := range pages {
		allPaths = append(allPaths, p.rel)
		status[p.rel] = StatusMissing
		if dk, ok := existing[p.rel]; ok && keyMatchesPage1(dk.Key[:], p.page1) {
			outKeys[p.rel] = DerivedKey{Salt: p.salt, Key: dk.Key}
			status[p.rel] = StatusReused
			continue
		}
		if _, seen := grouped[p.salt]; !seen {
			order = append(order, p.salt)
		}
		grouped[p.salt] = append(grouped[p.salt], p)
	}

	sort.Slice(order, func(i, j int) bool {
		return lessBytes(order[i][:], order[j][:])
	})
	groups := make([]saltGroup, len(order))
	for i, salt := range order {
		groups[i] = saltGroup{salt: salt, sources: grouped[salt]}
	}

	type derived struct {
		group saltGroup
		key   [32]byte
	}
	results := par.Map(groups, par.Jobs(jobs, deriveAutoCap), func(g saltGroup) derived {
		return derived{group: g, key: deriveEncryptionKey(material, &g.salt)}
	})

	derivedSalts := 0
	for i := range results {
		key := results[i].key
		salt := results[i].group.salt
		matched := false
		for _, src := range results[i].group.sources {
			if !keyMatchesPage1(key[:], src.page1) {
				continue
			}
			matched = true
			outKeys[src.rel] = DerivedKey{Salt: salt, Key: key}
			status[src.rel] = StatusDerived
		}
		if matched {
			derivedSalts++
		}
		clear(key[:])
		clear(results[i].key[:])
	}

	sort.Strings(allPaths)
	outcomes := make([]DatabaseOutcome, len(allPaths))
	for i, rel := range allPaths {
		outcomes[i] = DatabaseOutcome{RelPath: rel, Status: status[rel]}
	}
	return Derivation{Outcomes: outcomes, Keys: outKeys, DerivedSalts: derivedSalts}
}

func deriveEncryptionKey(material *[32]byte, salt *[16]byte) [32]byte {
	out, _ := pbkdf2.Key(sha512.New, string(material[:]), salt[:], kdfRounds, keySize)
	var key [32]byte
	copy(key[:], out)
	clear(out)
	return key
}

func keyMatchesPage1(key, page1 []byte) bool {
	if len(key) != keySize || len(page1) < PageSize {
		return false
	}
	var macSalt [saltSize]byte
	for i := 0; i < saltSize; i++ {
		macSalt[i] = page1[i] ^ 0x3a
	}
	macKey, err := pbkdf2.Key(sha512.New, string(key), macSalt[:], 2, keySize)
	if err != nil {
		return false
	}
	defer clear(macKey)
	mac := hmac.New(sha512.New, macKey)
	reserve := ivSize + hmacSize
	mac.Write(page1[saltSize : PageSize-reserve+ivSize])
	mac.Write([]byte{1, 0, 0, 0})
	return hmac.Equal(mac.Sum(nil), page1[PageSize-hmacSize:PageSize])
}

func lessBytes(a, b []byte) bool {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return len(a) < len(b)
}
