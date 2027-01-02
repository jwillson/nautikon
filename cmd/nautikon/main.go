// Command nautikon builds a Kubernetes platform from one site file.
package main

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/jwillson/nautikon/internal/cli"
	"github.com/jwillson/nautikon/internal/host"
)

func main() {
	// The first Ctrl-C lets nautikon clean up. The second one ends it at once.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)

	info, _ := debug.ReadBuildInfo() // nil if there is none
	app := cli.App{Stdout: os.Stdout, Stderr: os.Stderr, BuildInfo: info, Host: host.ThisSystem, Program: "/proc/self/exe"}
	os.Exit(app.Run(ctx, os.Args[1:]))
}
