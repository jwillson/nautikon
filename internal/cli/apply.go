package cli

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/jwillson/nautikon/internal/apply"
	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/site"
	"github.com/jwillson/nautikon/internal/steps"
)

func (a App) applyCommand() *cobra.Command {
	var path, from string
	cmd := &cobra.Command{
		Use:   "apply",
		Short: "Build the site, or whatever is missing of it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) (err error) {
			s, err := site.Read(path)
			if err != nil {
				return err
			}
			out, ready := cmd.OutOrStdout(), true
			h, findings := host.Examine(cmd.Context(), a.Host, s)
			for _, f := range findings {
				if !lacks(f) {
					continue
				}
				ready = false
				if err := show(out, f); err != nil {
					return err
				}
			}
			if !ready {
				return fmt.Errorf("this host lacks something, so nothing was changed. nautikon doctor says when it has all that %s needs", s.Name)
			}
			unlock, err := h.Lock()
			if err != nil {
				return err
			}
			defer func() { err = errors.Join(err, unlock()) }()
			program, err := os.ReadFile(a.Program)
			if err != nil {
				return err
			}
			all, err := (apply.Site{Site: s, Host: h, Secrets: from, Program: program, Dial: a.Host.Dial}).Steps()
			if err != nil {
				return err
			}
			return steps.Run(cmd.Context(), out, all)
		},
	}
	cmd.Flags().StringVar(&path, "site", "site.yaml", "the site file")
	cmd.Flags().StringVar(&from, "secrets", "", "the folder that nautikon secrets made")
	if err := cmd.MarkFlagRequired("secrets"); err != nil {
		panic(err) // a flag that is not defined above
	}
	return cmd
}
