// Package env captures the process environment once, at the top of a
// command, so packages below take explicit values instead of reading HOME,
// the clock, or the time zone themselves.
package env

import (
	"os"
	"time"

	"github.com/thezzisu/tg/v2/internal/paths"
)

// Env is a command snapshot, passed by value. Copies share the lazy client
// path lookup until a caller refreshes its own copy.
type Env struct {
	// Home is the user's home directory.
	Home string
	// StateDB is $TG_STATE_DB or the platform's default tg state.db path.
	StateDB string
	// TempDir is os.TempDir().
	TempDir string
	// Loc is the local time zone used for parsing and display.
	Loc *time.Location
	// Now returns the current time.
	Now func() time.Time
	// Getenv reads a variable; tests substitute a map.
	Getenv func(string) string

	mapClientPath func(string) string
}

// FromProcess reads the real process environment.
func FromProcess() Env {
	home, _ := os.UserHomeDir()
	return Env{
		Home:          home,
		StateDB:       paths.StateDBPathFor(home, os.Getenv),
		TempDir:       os.TempDir(),
		Loc:           time.Local,
		Now:           time.Now,
		Getenv:        os.Getenv,
		mapClientPath: clientPathMapper(),
	}
}

// ClientPaths returns a view without triggering filesystem discovery. Obtaining
// a view is safe while building commands that may never open a data source.
func (e Env) ClientPaths() paths.View {
	return paths.View{Home: e.Home, MapPath: e.mapClientPath}
}

// RefreshClientMounts replaces only this copy's lookup. Previously returned
// views and other Env values keep their snapshot.
func (e *Env) RefreshClientMounts() {
	e.mapClientPath = clientPathMapper()
}

// Var reads an environment variable, returning "" when Getenv is nil.
func (e Env) Var(name string) string {
	if e.Getenv == nil {
		return ""
	}
	return e.Getenv(name)
}

// StateDBPath returns the configured state.db path.
func (e Env) StateDBPath() string {
	if e.StateDB != "" {
		return e.StateDB
	}
	return paths.StateDBPathFor(e.Home, e.Getenv)
}
