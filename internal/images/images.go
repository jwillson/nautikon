// Package images serves the images from which machines are installed.
package images

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"

	"github.com/jwillson/nautikon/internal/web"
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
	return errors.Join(web.Serve(ctx, listener, files), folder.Close())
}
