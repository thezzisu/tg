// Package sqlcipher wraps the SQLCipher module embedded in tg.
// A Conn is used by one goroutine at a time.
package sqlcipher

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	sqlite3 "github.com/ncruces/go-sqlite3"
)

//go:generate ../../wasm/sqlcipher/build.sh
//go:embed sqlcipher.wasm
var binary []byte

func init() {
	sqlite3.Binary = binary
}

// Error is a SQLite result code with the connection's message.
type Error struct {
	Code int
	// Op is the failed operation ("" when Msg already names it); Msg is
	// SQLite's message, which user-facing errors show alone.
	Op  string
	Msg string
}

func (e *Error) Error() string {
	if e.Op != "" {
		return fmt.Sprintf("%s: %s (SQLite code %d)", e.Op, e.Msg, e.Code)
	}
	return fmt.Sprintf("%s (SQLite code %d)", e.Msg, e.Code)
}

// Result codes callers branch on.
const (
	CodeNotADB  = int(sqlite3.NOTADB)
	CodeCorrupt = int(sqlite3.CORRUPT)
)

// IsCode reports whether err is a SQLite error with the given primary code.
func IsCode(err error, code int) bool {
	var e *Error
	return errors.As(err, &e) && e.Code&0xff == code
}

// interruptContext lets Interrupt signal the currently running operation
// without accessing the WASM instance from another goroutine.
type interruptContext struct {
	context.Context
	epoch   atomic.Uint64
	current uint64
}

func (c *interruptContext) Err() error {
	if c.current != c.epoch.Load() {
		return context.Canceled
	}
	return nil
}

// Conn is one open SQLite connection.
type Conn struct {
	db        *sqlite3.Conn
	interrupt interruptContext
	stmts     int
	closing   bool
}

// OpenOptions selects how a database is opened.
type OpenOptions struct {
	// ReadOnly opens with SQLITE_OPEN_READONLY and sets query_only.
	ReadOnly bool
	// Key is a SQLCipher key spec such as x'<64 hex key><32 hex salt>'. Empty
	// opens a plaintext database.
	Key []byte
}

// Open opens path. With a key it applies SQLCipher 4 defaults before any
// schema read, so a wrong key surfaces on the first query as CodeNotADB.
func Open(path string, opts OpenOptions) (*Conn, error) {
	flags := sqlite3.OPEN_NOMUTEX | sqlite3.OPEN_URI
	if opts.ReadOnly {
		flags |= sqlite3.OPEN_READONLY
	} else {
		flags |= sqlite3.OPEN_READWRITE | sqlite3.OPEN_CREATE
	}
	db, err := sqlite3.OpenFlags(path, flags)
	if err != nil {
		return nil, wrapError("open "+path, err)
	}
	c := &Conn{db: db}
	c.interrupt.Context = context.Background()
	db.SetInterrupt(&c.interrupt)
	if err := c.configure(opts); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (c *Conn) configure(opts OpenOptions) error {
	if len(opts.Key) > 0 {
		if err := c.Exec("PRAGMA key = " + sqlite3.Quote(string(opts.Key))); err != nil {
			return err
		}
		if err := c.Exec("PRAGMA cipher_compatibility = 4"); err != nil {
			return err
		}
	}
	pragmas := "PRAGMA temp_store = MEMORY"
	if opts.ReadOnly {
		pragmas += "; PRAGMA query_only = true"
	}
	return c.Exec(pragmas)
}

// Close releases the connection. Unfinalized statements keep it alive until
// they are finalized.
func (c *Conn) Close() error {
	c.closing = true
	if c.stmts == 0 {
		return wrapError("close database", c.db.Close())
	}
	return nil
}

// Interrupt aborts the statement running on c from another goroutine.
func (c *Conn) Interrupt() { c.interrupt.epoch.Add(1) }

// Exec runs one or more statements that return no rows.
func (c *Conn) Exec(sql string) error {
	c.interrupt.current = c.interrupt.epoch.Load()
	return wrapError("exec", c.db.Exec(sql))
}

// RegisterCompatibleTokenizer registers the upstream FTS tokenizer name as an
// alias of unicode61 so FTS5 MATCH works on upstream tables.
func (c *Conn) RegisterCompatibleTokenizer() error {
	return c.Exec("SELECT tg_register_tokenizer()")
}

// Stmt is a prepared statement.
type Stmt struct {
	conn *Conn
	s    *sqlite3.Stmt
}

// Prepare compiles one statement.
func (c *Conn) Prepare(sql string) (*Stmt, error) {
	c.interrupt.current = c.interrupt.epoch.Load()
	s, _, err := c.db.Prepare(sql)
	if err != nil {
		return nil, wrapError("prepare", err)
	}
	if s == nil {
		return nil, wrapError("prepare", sqlite3.MISUSE)
	}
	c.stmts++
	return &Stmt{conn: c, s: s}, nil
}

// Bind binds positional args (1-based in SQL). Supported: nil, int, int64,
// string, []byte, bool.
func (st *Stmt) Bind(args ...any) error {
	for i, arg := range args {
		idx := i + 1
		var err error
		switch v := arg.(type) {
		case nil:
			err = st.s.BindNull(idx)
		case int:
			err = st.s.BindInt(idx, v)
		case int64:
			err = st.s.BindInt64(idx, v)
		case bool:
			err = st.s.BindBool(idx, v)
		case string:
			err = st.s.BindText(idx, v)
		case []byte:
			if len(v) == 0 {
				err = st.s.BindNull(idx)
			} else {
				err = st.s.BindBlob(idx, v)
			}
		default:
			panic(fmt.Sprintf("sqlcipher: unsupported bind type %T", arg))
		}
		if err != nil {
			return wrapError("bind", err)
		}
	}
	return nil
}

// Step advances to the next row. It returns false when the statement is done.
func (st *Stmt) Step() (bool, error) {
	st.conn.interrupt.current = st.conn.interrupt.epoch.Load()
	ok := st.s.Step()
	return ok, wrapError("step", st.s.Err())
}

// Reset rewinds the statement and clears its bindings for reuse.
func (st *Stmt) Reset() {
	_ = st.s.Reset()
	_ = st.s.ClearBindings()
}

// Finalize releases the statement.
func (st *Stmt) Finalize() {
	if st.s == nil {
		return
	}
	_ = st.s.Close()
	st.s = nil
	st.conn.stmts--
	if st.conn.closing {
		_ = st.conn.Close()
	}
}

// Column types returned by ColumnType.
const (
	TypeInteger = int(sqlite3.INTEGER)
	TypeFloat   = int(sqlite3.FLOAT)
	TypeText    = int(sqlite3.TEXT)
	TypeBlob    = int(sqlite3.BLOB)
	TypeNull    = int(sqlite3.NULL)
)

func (st *Stmt) ColumnCount() int          { return st.s.ColumnCount() }
func (st *Stmt) ColumnType(i int) int      { return int(st.s.ColumnType(i)) }
func (st *Stmt) ColumnInt64(i int) int64   { return st.s.ColumnInt64(i) }
func (st *Stmt) ColumnIsNull(i int) bool   { return st.ColumnType(i) == TypeNull }
func (st *Stmt) ColumnName(i int) string   { return st.s.ColumnName(i) }
func (st *Stmt) ColumnFloat(i int) float64 { return st.s.ColumnFloat(i) }

// ColumnText returns the column as text (SQLite converts other types).
func (st *Stmt) ColumnText(i int) string { return st.s.ColumnText(i) }

// ColumnBlob returns a copy of the column bytes, nil for NULL.
func (st *Stmt) ColumnBlob(i int) []byte { return st.s.ColumnBlob(i, nil) }

// Value is one column of the current row, filled by Stmt.Row. Text and
// blob values point into SQLite memory valid until the next Step, Reset or
// Finalize. Text and Blob copy it out.
type Value struct {
	typ int
	n   int64
	raw []byte
}

// Type is the column's storage class (TypeInteger, TypeText, ...).
func (v *Value) Type() int { return v.typ }

// Int64 is the value of an integer column, 0 otherwise.
func (v *Value) Int64() int64 { return v.n }

// Text copies a text or blob column as a string, "" otherwise.
func (v *Value) Text() string { return string(v.raw) }

// Blob copies a text or blob column. It is nil only for other types.
func (v *Value) Blob() []byte {
	if v.typ == TypeBlob || v.typ == TypeText {
		if len(v.raw) == 0 {
			return []byte{}
		}
		return bytes.Clone(v.raw)
	}
	return nil
}

// Row fills dst with the first len(dst) columns of the current row.
// Floats read as TypeFloat with no value.
func (st *Stmt) Row(dst []Value) {
	for i := range dst {
		v := Value{typ: st.ColumnType(i)}
		switch v.typ {
		case TypeInteger:
			v.n = st.ColumnInt64(i)
		case TypeText:
			v.raw = st.s.ColumnRawText(i)
		case TypeBlob:
			v.raw = st.s.ColumnRawBlob(i)
		}
		dst[i] = v
	}
}

// Query prepares sql, binds args, and calls fn for each row.
func (c *Conn) Query(sql string, args []any, fn func(*Stmt) error) error {
	st, err := c.Prepare(sql)
	if err != nil {
		return err
	}
	defer st.Finalize()
	if err := st.Bind(args...); err != nil {
		return err
	}
	for {
		ok, err := st.Step()
		if err != nil || !ok {
			return err
		}
		if err := fn(st); err != nil {
			return err
		}
	}
}

// QueryRow runs sql and calls fn for the first row. It reports whether a row
// existed.
func (c *Conn) QueryRow(sql string, args []any, fn func(*Stmt) error) (bool, error) {
	st, err := c.Prepare(sql)
	if err != nil {
		return false, err
	}
	defer st.Finalize()
	if err := st.Bind(args...); err != nil {
		return false, err
	}
	ok, err := st.Step()
	if err != nil || !ok {
		return false, err
	}
	return true, fn(st)
}

// TableExists reports whether a table or virtual table named name exists.
func (c *Conn) TableExists(name string) (bool, error) {
	return c.QueryRow("SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?1", []any{name}, func(*Stmt) error { return nil })
}

func wrapError(op string, err error) error {
	if err == nil {
		return nil
	}
	var code sqlite3.ExtendedErrorCode
	if !errors.As(err, &code) {
		return fmt.Errorf("%s: %w", op, err)
	}
	return &Error{Code: int(code), Op: op, Msg: strings.TrimPrefix(err.Error(), "sqlite3: ")}
}
