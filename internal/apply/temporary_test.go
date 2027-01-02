package apply

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/image"
)

// Only the site's own people can put a file on a server of theirs. nautikon looks whether the
// image is there before it makes the cluster that wants it.
func TestTheImageOnTheSitesOwnServer(t *testing.T) {
	w := hosttest.New(t)
	w.Edit("services:\n", "services:\n  existing: {images: 'http://images.example.org/os/'}\n")
	path := t.TempDir() + "/my node#1.raw.gz"
	if err := os.WriteFile(path, []byte("the disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	const there = "http://images.example.org/os/my%20node%231.raw.gz"
	for _, test := range []struct {
		name, size string // that the server says
		code       int
		want       []string // in the error
	}{
		{name: "it is there", size: "8", code: http.StatusOK},
		{name: "a server that doesn't say how large it is", code: http.StatusOK},
		{name: "it is not there", code: http.StatusNotFound, want: []string{there + ": 404 Not Found", "nautikon can't put it there", path}},
		{name: "half of it is there", size: "4", code: http.StatusOK, want: []string{there + " has 4 bytes", "and not 8", "nautikon can't put it there", path}},
		{name: "nobody is there", want: []string{there, "no route to host"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var asked string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked = r.Method + " " + r.Host + " " + r.URL.EscapedPath()
				if size, err := strconv.Atoi(test.size); err == nil {
					w.Header().Set("Content-Length", strconv.Itoa(size))
				}
				w.WriteHeader(test.code)
			}))
			defer server.Close()
			dial := func(ctx context.Context, network, address string) (net.Conn, error) {
				if address != "images.example.org:80" {
					return nil, errors.New("nautikon calls " + address)
				}
				if test.code == 0 {
					return nil, errors.New("no route to host")
				}
				return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
			}
			step := Site{Site: w.Site, Dial: dial}.offer(image.Image{Compressed: path}, nil)
			missing, err := step.Missing(t.Context())
			if missing != "" || (err == nil) != (test.want == nil) {
				t.Errorf("got %q, %v", missing, err)
			}
			for _, part := range test.want {
				if err != nil && !strings.Contains(err.Error(), part) {
					t.Errorf("got %v, want %q", err, part)
				}
			}
			// Nobody fetches gigabytes only to look.
			if test.code != 0 && asked != "HEAD images.example.org /os/my%20node%231.raw.gz" {
				t.Errorf("the server was asked for %q", asked)
			}
		})
	}
}
