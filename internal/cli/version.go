package cli

import (
	"fmt"
	"runtime/debug"

	"github.com/spf13/cobra"
)

func versionCommand(info *debug.BuildInfo) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Show the version of nautikon and the commit it was built from",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), versionText(info))
			return err
		},
	}
}

func versionText(info *debug.BuildInfo) string {
	if info == nil {
		return "nautikon, unknown version"
	}
	text := "nautikon " + info.Main.Version
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			text += fmt.Sprintf(" (commit %.12s)", s.Value)
		}
	}
	return text
}
