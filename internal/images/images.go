// Package images serves the images from which machines are installed.
package images

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"time"
)

// Serve lets everybody read the files in a folder, and nothing outside it, until the
// context ends.
func Serve(ctx context.Context, listener net.Listener, dir string) error {
	folder, err := os.OpenRoot(dir)
	if err != nil {
		return errors.Join(err, listener.Close())
	}
	files := http.NewServeMux()
	files.Handle("GET /", http.FileServerFS(folder.FS()))
	server := &http.Server{Handler: files, ReadHeaderTimeout: 10 * time.Second}
	stop := context.AfterFunc(ctx, func() {
		_ = server.Close() //nolint:errcheck // Serve returns it too
	})
	defer stop()
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return errors.Join(err, folder.Close())
	}
	return folder.Close()
}
