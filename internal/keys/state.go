package keys

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/thezzisu/tg/v2/internal/paths"
	"github.com/thezzisu/tg/v2/internal/sqlcipher"
)

const stateSchemaSQL = `
CREATE TABLE IF NOT EXISTS accounts (
	storage_dir TEXT PRIMARY KEY,
	material    BLOB NOT NULL CHECK(length(material) = 32),
	updated_at  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS db_keys (
	storage_dir TEXT NOT NULL,
	rel_path    TEXT NOT NULL,
	salt        BLOB NOT NULL CHECK(length(salt) = 16),
	enc_key     BLOB NOT NULL CHECK(length(enc_key) = 32),
	PRIMARY KEY (storage_dir, rel_path)
);
`

// CachedAccount is one account's cached 32-byte key material in state.db.
type CachedAccount struct {
	StorageDir string
	Material   [32]byte
	UpdatedAt  int64
}

// State is the in-memory view of tg's SQLite state database (`state.db`).
type State struct {
	accounts []CachedAccount
	keys     map[string]KeyMap
}

// NewState returns an empty State.
func NewState() *State {
	return &State{keys: map[string]KeyMap{}}
}

// Wipe zeroes all sensitive material and derived keys held in memory.
func (s *State) Wipe() {
	if s == nil {
		return
	}
	for i := range s.accounts {
		clear(s.accounts[i].Material[:])
	}
	for _, km := range s.keys {
		km.Wipe()
	}
}

// LoadState opens path read-only and loads cached account materials and
// derived database keys. It returns (nil, nil) when path does not exist.
func LoadState(path string) (*State, error) {
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("Cannot inspect state database %s: %w", path, err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("State database path is not a regular file: %s", path)
	}
	if err := paths.CheckPrivateAccess(path, st, 0o700); err != nil {
		return nil, fmt.Errorf("State database is not private: %w", err)
	}

	conn, err := sqlcipher.Open(path, sqlcipher.OpenOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("Invalid state database %s: %w", path, err)
	}
	defer conn.Close()

	// Verify file header / schema immediately so a non-SQLite file fails here.
	hasAccounts, err := conn.TableExists("accounts")
	if err != nil {
		return nil, fmt.Errorf("Invalid state database %s: %w", path, err)
	}
	hasKeys, err := conn.TableExists("db_keys")
	if err != nil {
		return nil, fmt.Errorf("Invalid state database %s: %w", path, err)
	}

	state := NewState()
	if hasAccounts {
		err = conn.Query(`SELECT storage_dir, material, updated_at FROM accounts ORDER BY updated_at DESC, storage_dir ASC`, nil,
			func(stmt *sqlcipher.Stmt) error {
				dir := normalizeStoragePath(stmt.ColumnText(0))
				blob := stmt.ColumnBlob(1)
				if len(blob) != 32 {
					return fmt.Errorf("corrupt 32-byte account material in %s", path)
				}
				var entry CachedAccount
				entry.StorageDir = dir
				copy(entry.Material[:], blob)
				entry.UpdatedAt = stmt.ColumnInt64(2)
				state.accounts = append(state.accounts, entry)
				return nil
			})
		if err != nil {
			state.Wipe()
			return nil, fmt.Errorf("Invalid state database %s: %w", path, err)
		}
	}

	if hasKeys {
		err = conn.Query(`SELECT storage_dir, rel_path, salt, enc_key FROM db_keys`, nil,
			func(stmt *sqlcipher.Stmt) error {
				dir := normalizeStoragePath(stmt.ColumnText(0))
				rel := filepath.ToSlash(stmt.ColumnText(1))
				saltBlob := stmt.ColumnBlob(2)
				keyBlob := stmt.ColumnBlob(3)
				if len(saltBlob) != 16 || len(keyBlob) != 32 {
					return fmt.Errorf("corrupt database key row for %s in %s", rel, path)
				}
				var dk DerivedKey
				copy(dk.Salt[:], saltBlob)
				copy(dk.Key[:], keyBlob)
				km := state.keys[dir]
				if km == nil {
					km = KeyMap{}
					state.keys[dir] = km
				}
				km[rel] = dk
				return nil
			})
		if err != nil {
			state.Wipe()
			return nil, fmt.Errorf("Invalid state database %s: %w", path, err)
		}
	}
	return state, nil
}

// CachedAccounts returns cached account materials, most recently updated first.
func (s *State) CachedAccounts() []CachedAccount {
	if s == nil {
		return nil
	}
	return s.accounts
}

// Accounts lists storage_dir paths that hold derived database keys, sorted.
func (s *State) Accounts() []string {
	if s == nil {
		return nil
	}
	var out []string
	for dir, km := range s.keys {
		if len(km) > 0 {
			out = append(out, dir)
		}
	}
	sort.Strings(out)
	return out
}

// TotalKeys counts every stored database key across all accounts.
func (s *State) TotalKeys() int {
	if s == nil {
		return 0
	}
	n := 0
	for _, km := range s.keys {
		n += len(km)
	}
	return n
}

// Resolve returns the KeyMap that opens dbStorage: exact path bucket first,
// then content-verified fallback across other stored buckets.
func (s *State) Resolve(dbStorage string) (KeyMap, bool) {
	if s == nil {
		return nil, false
	}
	norm := normalizeStoragePath(dbStorage)
	if km, ok := s.keys[norm]; ok && len(km) > 0 {
		return km, true
	}
	for _, dir := range s.Accounts() {
		km := s.keys[dir]
		if ok, err := MatchStorage(km, dbStorage); err == nil && ok {
			return km, true
		}
	}
	return nil, false
}

// SaveAccount writes an account's optional 32-byte key material and derived
// database keys into the SQLite state database at path in one ACID transaction.
func SaveAccount(path, dbStorage string, material *[32]byte, km KeyMap, updatedAt int64) error {
	if err := ensurePrivateStateDB(path); err != nil {
		return err
	}

	existing, err := LoadState(path)
	if err != nil {
		return err
	}
	defer existing.Wipe()

	target := normalizeStoragePath(dbStorage)
	var staleDirs []string
	var carriedMaterial *[32]byte
	if existing != nil {
		for _, other := range existing.Accounts() {
			if other == target {
				continue
			}
			if ok, merr := MatchStorage(existing.keys[other], dbStorage); merr == nil && ok {
				staleDirs = append(staleDirs, other)
			}
		}
		if material == nil {
			for i := range existing.accounts {
				a := &existing.accounts[i]
				if a.StorageDir == target {
					break
				}
				for _, stale := range staleDirs {
					if a.StorageDir == stale {
						var copyMat [32]byte
						copyMat = a.Material
						carriedMaterial = &copyMat
						defer clear(copyMat[:])
						break
					}
				}
			}
		}
	}
	if material == nil && carriedMaterial != nil {
		material = carriedMaterial
	}

	conn, err := sqlcipher.Open(path, sqlcipher.OpenOptions{})
	if err != nil {
		return fmt.Errorf("Cannot open state database %s: %w", path, err)
	}
	defer conn.Close()

	if err := conn.Exec("PRAGMA journal_mode = DELETE; PRAGMA synchronous = FULL; PRAGMA busy_timeout = 5000;"); err != nil {
		return fmt.Errorf("Configure state database %s: %w", path, err)
	}
	if err := conn.Exec(stateSchemaSQL); err != nil {
		return fmt.Errorf("Initialize state database %s: %w", path, err)
	}
	if err := conn.Exec("BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("Begin transaction on %s: %w", path, err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = conn.Exec("ROLLBACK")
		}
	}()

	for _, stale := range staleDirs {
		if err := execBound(conn, "DELETE FROM db_keys WHERE storage_dir = ?1", stale); err != nil {
			return err
		}
		if err := execBound(conn, "DELETE FROM accounts WHERE storage_dir = ?1", stale); err != nil {
			return err
		}
	}

	if material != nil {
		if err := execBound(conn,
			`INSERT INTO accounts(storage_dir, material, updated_at) VALUES (?1, ?2, ?3)
			 ON CONFLICT(storage_dir) DO UPDATE SET material = excluded.material, updated_at = excluded.updated_at`,
			target, material[:], updatedAt); err != nil {
			return err
		}
	}

	if err := execBound(conn, "DELETE FROM db_keys WHERE storage_dir = ?1", target); err != nil {
		return err
	}

	rels := make([]string, 0, len(km))
	for rel := range km {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	if len(rels) > 0 {
		stmt, err := conn.Prepare("INSERT INTO db_keys(storage_dir, rel_path, salt, enc_key) VALUES (?1, ?2, ?3, ?4)")
		if err != nil {
			return err
		}
		defer stmt.Finalize()
		for _, rel := range rels {
			dk := km[rel]
			if err := stmt.Bind(target, filepath.ToSlash(rel), dk.Salt[:], dk.Key[:]); err != nil {
				return err
			}
			if _, err := stmt.Step(); err != nil {
				return err
			}
			stmt.Reset()
		}
	}

	if err := conn.Exec("COMMIT"); err != nil {
		return fmt.Errorf("Commit state database %s: %w", path, err)
	}
	committed = true
	return nil
}

func execBound(conn *sqlcipher.Conn, sql string, args ...any) error {
	stmt, err := conn.Prepare(sql)
	if err != nil {
		return err
	}
	defer stmt.Finalize()
	if err := stmt.Bind(args...); err != nil {
		return err
	}
	_, err = stmt.Step()
	return err
}

func ensurePrivateStateDB(path string) error {
	st, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		dir := filepath.Dir(path)
		if dir != "" && dir != "." {
			if err := paths.EnsurePrivateDir(dir); err != nil {
				return fmt.Errorf("Cannot create state directory %s: %w", dir, err)
			}
		}
		f, err := paths.CreatePrivateFile(path, 0o600)
		if err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("Cannot create private state database %s: %w", path, err)
		}
		if f != nil {
			_ = f.Close()
		}
		return nil
	case err != nil:
		return fmt.Errorf("Cannot inspect state database %s: %w", path, err)
	case !st.Mode().IsRegular():
		return fmt.Errorf("State database path is not a regular file: %s", path)
	default:
		return paths.CheckPrivateAccess(path, st, 0o700)
	}
}

func normalizeStoragePath(dbStorage string) string {
	if dbStorage == "" {
		return ""
	}
	if abs, err := filepath.Abs(dbStorage); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(dbStorage)
}
