package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/site"
)

func secretsCommand() *cobra.Command {
	var path, to string
	cmd := &cobra.Command{
		Use:   "secrets",
		Short: "Make the secrets that the site doesn't have yet",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := site.Read(path)
			if err != nil {
				return err
			}
			made, err := secrets.Make(cmd.Context(), to, s.Name)
			if err != nil {
				return err
			}
			if len(made) == 0 {
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s has every secret already. Nothing was changed.\n", to)
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), `Made in %s:
  %s

Keep a copy of this folder in a safe place. Without its keys nobody can read the secrets of the site again.
`, to, strings.Join(made, "\n  "))
			return err
		},
	}
	cmd.Flags().StringVar(&path, "site", "site.yaml", "the site file")
	cmd.Flags().StringVar(&to, "to", "", "the folder for the secrets, which only you can read")
	if err := cmd.MarkFlagRequired("to"); err != nil {
		panic(err) // a flag that is not defined above
	}
	return cmd
}
