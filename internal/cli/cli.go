// Package cli is the nautikon command line.
package cli

import (
	"context"
	"io"
	"runtime/debug"
	"slices"

	"github.com/spf13/cobra"

	"github.com/jwillson/nautikon/internal/host"
)

// App is the command line, with what it takes from outside.
type App struct {
	Stdout, Stderr io.Writer
	BuildInfo      *debug.BuildInfo // of this program; nil if there is none
	Host           host.System
	Program        string // the path of nautikon itself, which also runs on the gateway
}

// Run runs one command line and returns the exit code.
func (a App) Run(ctx context.Context, args []string) int {
	root := &cobra.Command{
		Use:           "nautikon",
		Short:         "Build a Kubernetes platform from one site file",
		SilenceErrors: true, // printed below, the same way for every command
		SilenceUsage:  true,
	}
	root.AddCommand(initCommand(), checkCommand(), a.doctorCommand(), secretsCommand(), a.applyCommand(), kubeconfigCommand(), renderCommand(), updateCommand(), a.serveCommand(), versionCommand(a.BuildInfo))
	root.SetOut(a.Stdout)
	root.SetErr(a.Stderr)
	// With nil, cobra would read the arguments of the process.
	root.SetArgs(slices.Concat([]string{}, args))

	if err := root.ExecuteContext(ctx); err != nil {
		if ctx.Err() != nil {
			root.PrintErrln("stopped:", err)
			return 130 // what a shell says after Ctrl-C
		}
		root.PrintErrln("ERROR:", err)
		return 1
	}
	return 0
}
