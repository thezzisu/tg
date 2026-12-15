package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/render"
	"github.com/thezzisu/tg/v2/internal/selfupdate"
)

func updateCmd(e env.Env, jsonMode *bool) *cobra.Command {
	var checkOnly, force bool
	var targetVersion string
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Update tg in place from GitHub Releases",
		Args:  cobra.NoArgs,
		RunE: run(func(_ *cobra.Command, _ []string) error {
			ctx, stop := signalContext()
			defer stop()

			res, err := selfupdate.Run(ctx, selfupdate.Options{
				CurrentVersion: version,
				TargetVersion:  targetVersion,
				CheckOnly:      checkOnly,
				Force:          force,
				BaseURL:        e.Var("TG_UPDATE_BASE_URL"),
			})
			if err != nil {
				return err
			}
			if *jsonMode {
				return render.WriteJSON(os.Stdout, res)
			}
			switch {
			case res.Updated:
				_, err = fmt.Fprintf(os.Stdout, "Updated tg: %s -> %s (%s)\n", res.CurrentVersion, res.TargetVersion, res.Executable)
			case checkOnly && res.UpdateAvailable:
				_, err = fmt.Fprintf(os.Stdout, "Update available: %s -> %s\n", res.CurrentVersion, res.TargetVersion)
			case checkOnly:
				_, err = fmt.Fprintf(os.Stdout, "tg is up to date (%s)\n", res.CurrentVersion)
			default:
				_, err = fmt.Fprintf(os.Stdout, "tg is already up to date (%s)\n", res.CurrentVersion)
			}
			return err
		}),
	}
	f := cmd.Flags()
	f.BoolVar(&checkOnly, "check", false, "Check whether a newer release is available without installing")
	f.StringVar(&targetVersion, "version", "", "Install a specific release version (e.g. v2.0.8)")
	f.BoolVar(&force, "force", false, "Reinstall even if the current version already matches")
	return cmd
}
