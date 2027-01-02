package cli

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/host"
)

// The gateway runs this. Nobody has to know it, so the help doesn't show it.
func TestServeImages(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "node"), []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	out, stdout := io.Pipe()
	ended := make(chan int)
	go func() {
		code := App{Stdout: stdout, Stderr: stdout, Host: host.ThisSystem}.Run(ctx, []string{"serve", "images", dir, "--listen", "127.0.0.1:0"})
		if err := stdout.Close(); err != nil {
			t.Error(err)
		}
		ended <- code
	}()
	lines := bufio.NewScanner(out)
	lines.Scan()
	address, ok := strings.CutPrefix(lines.Text(), dir+" is at http://")
	if !ok {
		t.Fatalf("it says %q", lines.Text())
	}
	r, err := http.Get("http://" + address + "/node")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(r.Body)
	if err != nil || string(body) != "image" {
		t.Errorf("got %q, %v", body, err)
	}
	if err := r.Body.Close(); err != nil {
		t.Error(err)
	}
	cancel()
	if code := <-ended; code != 0 {
		t.Errorf("it ends with %d", code)
	}
	if help, _, _ := run(t, "--help"); strings.Contains(help, "serve") {
		t.Errorf("the help shows it:\n%s", help)
	}
}
