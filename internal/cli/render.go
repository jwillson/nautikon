package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jwillson/nautikon/internal/repository"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/site"
)

func renderCommand() *cobra.Command {
	var path, release, from, to string
	cmd := &cobra.Command{
		Use:   "render",
		Short: "Make the files of the site's git repository from a release",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := site.Read(path)
			if err != nil {
				return err
			}
			var files map[string][]byte
			if from != "" {
				if files, err = secrets.Read(from, s.Name); err != nil {
					return err
				}
			}
			missing, err := repository.Write(s, release, files, to)
			if err != nil {
				return err
			}
			text := fmt.Sprintf("%s is written, with the values of %s in site/site.yaml.\n", to, s.Name)
			if len(missing) > 0 {
				text += "\nThese files are still missing, and what reads them can't start:\n  " + strings.Join(missing, "\n  ") + "\n"
			}
			_, err = fmt.Fprint(cmd.OutOrStdout(), text)
			return err
		},
	}
	cmd.Flags().StringVar(&path, "site", "site.yaml", "the site file")
	cmd.Flags().StringVar(&release, "release", "", "the folder of the release, with clusters and platform")
	cmd.Flags().StringVar(&from, "secrets", "", "the folder that nautikon secrets made")
	cmd.Flags().StringVar(&to, "to", "", "the folder to make")
	if err := errors.Join(cmd.MarkFlagRequired("release"), cmd.MarkFlagRequired("to")); err != nil {
		panic(err) // a flag that is not defined above
	}
	return cmd
}
