// Command tg reads chat history from the client's local databases.
package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/xiaotianxt/tg/internal/env"
	"github.com/xiaotianxt/tg/internal/render"
)

// retiredCommands are former subcommands. They stay out of the default
// `messages` rewrite so they fail as unknown subcommands instead of being
// read as session names.
var retiredCommands = []string{"decrypt", "refresh", "sql", "image", "file", "sticker", "emoji", "voice"}

func isKnownCommand(root *cobra.Command, name string) bool {
	if name == cobra.ShellCompRequestCmd || name == cobra.ShellCompNoDescRequestCmd {
		return true
	}
	for _, c := range root.Commands() {
		if c.Name() == name || slices.Contains(c.Aliases, name) {
			return true
		}
	}
	return false
}

// firstPositionalIndex finds the first non-flag argument after optional
// leading `--json` so both `tg <chat> --json` and `tg --json <chat>` work.
func firstPositionalIndex(args []string) int {
	for i := 1; i < len(args); i++ {
		a := args[i]
		if a == "--json" || strings.HasPrefix(a, "--json=") {
			continue
		}
		if strings.HasPrefix(a, "-") {
			return -1
		}
		return i
	}
	return -1
}

// rewriteArgs inserts `messages` when the first positional argument is neither
// a known subcommand nor a retired subcommand, so `tg <chat>` reads that chat.
func rewriteArgs(args []string, known func(string) bool) []string {
	idx := firstPositionalIndex(args)
	if idx < 0 {
		return args
	}
	first := args[idx]
	if first == "help" || known(first) || slices.Contains(retiredCommands, first) {
		return args
	}
	return slices.Concat(args[:idx], []string{"messages"}, args[idx:])
}

// runError is a failure after arguments parsed (exit 1); anything else
// cobra returns is a usage error (exit 2).
type runError struct{ err error }

func (e runError) Error() string { return e.err.Error() }
func (e runError) Unwrap() error { return e.err }

func main() {
	cobra.EnableCommandSorting = false
	e := env.FromProcess()
	root, jsonMode := newRoot(e)
	known := func(name string) bool { return isKnownCommand(root, name) }
	args := rewriteArgs(os.Args, known)
	var err error
	if pos := firstPositionalIndex(args); pos >= 1 && slices.Contains(retiredCommands, args[pos]) {
		err = fmt.Errorf("unrecognized subcommand '%s'", args[pos])
	} else {
		root.SetArgs(args[1:])
		_, err = root.ExecuteC()
	}
	if err == nil {
		return
	}
	if errors.Is(err, errSilentExit) {
		os.Exit(1)
	}
	var re runError
	if *jsonMode {
		_ = render.WriteJSONError(os.Stdout, err.Error())
		if errors.As(err, &re) {
			os.Exit(1)
		}
		os.Exit(2)
	}
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
	if errors.As(err, &re) {
		os.Exit(1)
	}
	fmt.Fprintln(os.Stderr, "\nFor more information, try '--help'.")
	os.Exit(2)
}
