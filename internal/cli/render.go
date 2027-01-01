package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/jwillson/nautikon/internal/repository"
	"github.com/jwillson/nautikon/internal/site"
)

func renderCommand() *cobra.Command {
	var path, release, to string
	cmd := &cobra.Command{
		Use:   "render",
		Short: "Make the files of the site's git repository from a release",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := site.Read(path)
			if err != nil {
				return err
			}
			if err := repository.Write(s, release, to); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s is written, with the values of %s in site/site.yaml.\n", to, s.Name)
			return err
		},
	}
	cmd.Flags().StringVar(&path, "site", "site.yaml", "the site file")
	cmd.Flags().StringVar(&release, "release", "", "the folder of the release, with clusters and platform")
	cmd.Flags().StringVar(&to, "to", "", "the folder to make")
	if err := errors.Join(cmd.MarkFlagRequired("release"), cmd.MarkFlagRequired("to")); err != nil {
		panic(err) // a flag that is not defined above
	}
	return cmd
}
