// Package web runs the small web servers of nautikon.
package web

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

// Serve answers requests until the context ends.
func Serve(ctx context.Context, listener net.Listener, handler http.Handler) error {
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	stop := context.AfterFunc(ctx, func() {
		_ = server.Close() //nolint:errcheck // Serve returns it too
	})
	defer stop()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
