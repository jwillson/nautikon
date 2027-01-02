package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/site"
)

func (a App) doctorCommand() *cobra.Command {
	var path string
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Say what this host lacks to build the site, and what helps. Changes nothing",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := site.Read(path)
			if err != nil {
				return err
			}
			_, findings := host.Examine(cmd.Context(), a.Host, s)
			out, ready := cmd.OutOrStdout(), true
			for _, f := range findings {
				word := "ok"
				switch {
				case f.Err == nil:
				case f.Minor:
					word = "better"
				default:
					word, ready = "missing", false
				}
				text := fmt.Sprintf("%-8s %s", word, f.Need)
				if f.Err != nil {
					text += "\n" + f.Err.Error()
				}
				if _, err := fmt.Fprintln(out, strings.ReplaceAll(text, "\n", "\n           ")); err != nil {
					return err
				}
			}
			if !ready {
				return fmt.Errorf("nautikon can't build %s on this host yet. Run nautikon doctor again after each change, because one thing that is missing can hide another", s.Name)
			}
			_, err = fmt.Fprintf(out, "\nThis host has everything that %s needs.\n", s.Name)
			return err
		},
	}
	cmd.Flags().StringVar(&path, "site", "site.yaml", "the site file")
	return cmd
}
