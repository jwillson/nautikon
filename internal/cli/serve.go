package cli

import (
	"errors"
	"fmt"
	"net"

	"github.com/spf13/cobra"

	"github.com/jwillson/nautikon/internal/images"
	"github.com/jwillson/nautikon/internal/libvirt"
	"github.com/jwillson/nautikon/internal/power"
	"github.com/jwillson/nautikon/internal/settings"
	"github.com/jwillson/nautikon/internal/watchdog"
)

// serveCommand is for the services that nautikon sets up, and not for people.
func (a App) serveCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "serve", Hidden: true}
	cmd.AddCommand(serveImagesCommand(), serveWatchdogCommand(), a.servePowerCommand())
	return cmd
}

func serveImagesCommand() *cobra.Command {
	var listen string
	cmd := &cobra.Command{
		Use:  "images <folder>",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			listener, err := announce(cmd, args[0], "http", listen)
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
			listener, err := announce(cmd, "the watchdog", "http", config.Listen)
			if err != nil {
				return err
			}
			return w.Serve(cmd.Context(), listener)
		},
	}
	cmd.Flags().StringVar(&state, "state", ".", "the folder for what it has to remember")
	return cmd
}

func (a App) servePowerCommand() *cobra.Command {
	return &cobra.Command{
		Use:  "power <file>",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			config, err := settings.Read[power.Config](args[0])
			if err != nil {
				return err
			}
			listener, err := announce(cmd, "the power control", "https", config.Listen)
			if err != nil {
				return err
			}
			return power.Serve(cmd.Context(), listener, config, libvirt.Host{Run: a.Host.Run}, cmd.OutOrStdout())
		},
	}
}

// announce opens an address, and says what is there.
func announce(cmd *cobra.Command, what, scheme, address string) (net.Listener, error) {
	listener, err := (&net.ListenConfig{}).Listen(cmd.Context(), "tcp", address)
	if err != nil {
		return nil, err
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s is at %s://%s\n", what, scheme, listener.Addr()); err != nil {
		return nil, errors.Join(err, listener.Close())
	}
	return listener, nil
}
