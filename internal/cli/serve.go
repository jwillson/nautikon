package cli

import (
	"errors"
	"fmt"
	"net"

	"github.com/spf13/cobra"

	"github.com/jwillson/nautikon/internal/images"
	"github.com/jwillson/nautikon/internal/settings"
	"github.com/jwillson/nautikon/internal/watchdog"
)

// serveCommand is for the machines that nautikon sets up, and not for people.
func serveCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "serve", Hidden: true}
	cmd.AddCommand(serveImagesCommand(), serveWatchdogCommand())
	return cmd
}

func serveImagesCommand() *cobra.Command {
	var listen string
	cmd := &cobra.Command{
		Use:  "images <folder>",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			listener, err := announce(cmd, args[0], listen)
			if err != nil {
				return err
			}
			return images.Serve(cmd.Context(), listener, args[0])
		},
	}
	cmd.Flags().StringVar(&listen, "listen", ":8088", "the address")
	return cmd
}

func serveWatchdogCommand() *cobra.Command {
	var state string
	cmd := &cobra.Command{
		Use:  "watchdog <file>",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			config, err := settings.Read[watchdog.Config](args[0])
			if err != nil {
				return err
			}
			w, err := watchdog.New(config, state, cmd.OutOrStdout(), nil)
			if err != nil {
				return err
			}
			listener, err := announce(cmd, "the watchdog", config.Listen)
			if err != nil {
				return err
			}
			return w.Serve(cmd.Context(), listener)
		},
	}
	cmd.Flags().StringVar(&state, "state", ".", "the folder for what it has to remember")
	return cmd
}

// announce opens an address, and says what is there.
func announce(cmd *cobra.Command, what, address string) (net.Listener, error) {
	listener, err := (&net.ListenConfig{}).Listen(cmd.Context(), "tcp", address)
	if err != nil {
		return nil, err
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s is at http://%s\n", what, listener.Addr()); err != nil {
		return nil, errors.Join(err, listener.Close())
	}
	return listener, nil
}
