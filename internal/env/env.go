// Package env captures the process environment once, at the top of a
// command, so packages below take explicit values instead of reading HOME,
// the clock, or the time zone themselves.
package env

import (
	"os"
	"time"

	"github.com/thezzisu/tg/v2/internal/paths"
)

// Env is everything tg reads from its process environment.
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
}

// FromProcess reads the real process environment.
func FromProcess() Env {
	home, _ := os.UserHomeDir()
	return Env{
		Home:    home,
		StateDB: paths.StateDBPathFor(home, os.Getenv),
		TempDir: os.TempDir(),
		Loc:     time.Local,
		Now:     time.Now,
		Getenv:  os.Getenv,
	}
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
