package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/spf13/cobra"

	"github.com/jwillson/nautikon/internal/site"
)

func initCommand() *cobra.Command {
	var path string
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Write a site file with comments, to fill in",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// O_EXCL also refuses a link that leads nowhere.
			file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
			if errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("%s exists already, and init never changes a file", path)
			}
			if err != nil {
				return err
			}
			_, err = file.Write(site.Example)
			if err := errors.Join(err, file.Close()); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s is written. Now put in your own site.\n", path)
			return err
		},
	}
	cmd.Flags().StringVar(&path, "site", "site.yaml", "the file to write")
	return cmd
}
