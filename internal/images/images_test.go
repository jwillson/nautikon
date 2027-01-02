package images_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/images"
)

// serve starts a server for a folder with one image and returns its address.
func serve(t *testing.T) string {
	t.Helper()
	top := t.TempDir()
	dir := filepath.Join(top, "images")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"images/node.raw": "0123456789", "secret": "hunter2"} {
		if err := os.WriteFile(filepath.Join(top, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../secret", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error)
	go func() { ended <- images.Serve(ctx, listener, dir) }()
	t.Cleanup(func() {
		cancel()
		if err := <-ended; err != nil {
			t.Errorf("it ends with %v", err)
		}
	})
	return "http://" + listener.Addr().String()
}

func request(t *testing.T, method, url, part string) (int, string) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	if part != "" {
		r.Header.Set("Range", part)
	}
	answer, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatal(err)
	}
	if err := answer.Body.Close(); err != nil {
		t.Fatal(err)
	}
	return answer.StatusCode, string(body)
}

func TestServe(t *testing.T) {
	top := serve(t)
	for _, test := range []struct {
		method, path, part string
		code               int
		body               string
	}{
		{"GET", "/node.raw", "", 200, "0123456789"},
		{"GET", "/node.raw", "bytes=3-5", 206, "345"}, // a download goes on where it stopped
		{"HEAD", "/node.raw", "", 200, ""},
		{"GET", "/other.raw", "", 404, "404 page not found\n"},
		{"PUT", "/node.raw", "", 405, "Method Not Allowed\n"},
		{"DELETE", "/node.raw", "", 405, "Method Not Allowed\n"},
	} {
		if code, body := request(t, test.method, top+test.path, test.part); code != test.code || body != test.body {
			t.Errorf("%s %s %s: got %d %q", test.method, test.path, test.part, code, body)
		}
	}
	for _, path := range []string{"/link", "/../secret", "/%2e%2e/secret", "/..%2fsecret"} {
		if code, body := request(t, "GET", top+path, ""); code == 200 || strings.Contains(body, "hunter2") {
			t.Errorf("%s: got %d %q", path, code, body)
		}
	}
}

func TestAFolderThatIsNotThere(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := images.Serve(t.Context(), listener, filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("no error")
	}
}
