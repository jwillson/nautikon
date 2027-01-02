// Command nautikon builds a Kubernetes platform from one site file.
package main

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/jwillson/nautikon/internal/cli"
)

func main() {
	// The first Ctrl-C lets nautikon clean up. The second one ends it at once.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)

	info, _ := debug.ReadBuildInfo() // nil if there is none
	app := cli.App{Stdout: os.Stdout, Stderr: os.Stderr, BuildInfo: info}
	os.Exit(app.Run(ctx, os.Args[1:]))
}
