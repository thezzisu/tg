// Command tg reads chat history from the client's local databases.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/thezzisu/tg/v2/internal/capture"
	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/render"
	"github.com/thezzisu/tg/v2/internal/selfupdate"
)

var errSilentExit = errors.New("silent exit")

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// runError is a failure after arguments parsed (exit 1); anything else
// cobra returns is a usage error (exit 2).
type runError struct{ err error }

func (e runError) Error() string { return e.err.Error() }
func (e runError) Unwrap() error { return e.err }

func main() {
	if len(os.Args) > 1 && os.Args[1] == "__uprobe" {
		ctx, stop := signalContext()
		defer stop()
		if err := capture.RunUprobeHelper(ctx, os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if runtime.GOOS != "windows" && os.Geteuid() == 0 && os.Getenv("SUDO_UID") != "" {
		fmt.Fprintln(os.Stderr, "error: Do not run tg with sudo; run 'tg keys login' directly as your normal user (it invokes sudo internally only for the kernel probe).")
		os.Exit(1)
	}

	selfupdate.CleanupOld()

	cobra.EnableCommandSorting = false
	e := env.FromProcess()
	root, jsonMode := newRoot(e)
	_, err := root.ExecuteC()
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
