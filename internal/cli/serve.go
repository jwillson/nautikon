package cli

import (
	"errors"
	"fmt"
	"net"

	"github.com/spf13/cobra"

	"github.com/jwillson/nautikon/internal/images"
)

// serveCommand is for the machines that nautikon sets up, and not for people.
func serveCommand() *cobra.Command {
	var listen string
	folder := &cobra.Command{
		Use:  "images <folder>",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			listener, err := (&net.ListenConfig{}).Listen(cmd.Context(), "tcp", listen)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s is at http://%s\n", args[0], listener.Addr()); err != nil {
				return errors.Join(err, listener.Close())
			}
			return images.Serve(cmd.Context(), listener, args[0])
		},
	}
	folder.Flags().StringVar(&listen, "listen", ":8088", "the address")
	cmd := &cobra.Command{Use: "serve", Hidden: true}
	cmd.AddCommand(folder)
	return cmd
}
