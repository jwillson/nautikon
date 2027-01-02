package cli

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/settings"
	"github.com/jwillson/nautikon/internal/watchdog"
)

// serve runs nautikon serve until the test ends, and returns the address that it prints.
func serve(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	out, stdout := io.Pipe()
	ended := make(chan int)
	go func() {
		code := App{Stdout: stdout, Stderr: stdout, Host: host.ThisSystem}.Run(ctx, append([]string{"serve"}, args...))
		if err := stdout.Close(); err != nil {
			t.Error(err)
		}
		ended <- code
	}()
	lines := bufio.NewScanner(out)
	lines.Scan()
	_, address, ok := strings.Cut(lines.Text(), " is at ")
	if !ok {
		t.Fatalf("it says %q", lines.Text())
	}
	go func() {
		for lines.Scan() { // what it says later
		}
	}()
	t.Cleanup(func() {
		cancel()
		if code := <-ended; code != 0 {
			t.Errorf("it ends with %d", code)
		}
	})
	return address
}

// The gateway runs this. Nobody has to know it, so the help doesn't show it.
func TestServeImages(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "node"), []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := http.Get(serve(t, "images", dir, "--listen", "127.0.0.1:0") + "/node")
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
	if help, _, _ := run(t, "--help"); strings.Contains(help, "serve") {
		t.Errorf("the help shows it:\n%s", help)
	}
}

func TestServeWatchdog(t *testing.T) {
	told := make(chan string, 1)
	ntfy := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if body, err := io.ReadAll(r.Body); err != nil {
			t.Error(err)
		} else if r.Method == "POST" {
			told <- r.Header.Get("Authorization") + " " + string(body)
		}
	}))
	defer ntfy.Close()
	dir := t.TempDir()
	config := watchdog.Config{Listen: "127.0.0.1:0", Alerts: ntfy.URL, Prefix: "example", Token: "tk_1", Clusters: []watchdog.Cluster{{Name: "storage", Machines: []string{"127.0.0.1"}}}}
	if err := os.WriteFile(filepath.Join(dir, "watchdog.yaml"), settings.Text(config), 0o600); err != nil {
		t.Fatal(err)
	}
	address := serve(t, "watchdog", filepath.Join(dir, "watchdog.yaml"), "--state", dir)
	r, err := http.Post(address+"/alert", "application/json", strings.NewReader(`{"status": "firing", "alerts": [{"status": "firing", "labels": {"alertname": "DiskFull", "severity": "warning"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Body.Close(); err != nil {
		t.Error(err)
	}
	if r.StatusCode != 200 {
		t.Errorf("got %s", r.Status)
	}
	if got := <-told; !strings.HasPrefix(got, "Bearer tk_1 ") || !strings.Contains(got, `"[storage] WARNING: DiskFull"`) {
		t.Errorf("ntfy got %s", got)
	}
}

func TestServeWatchdogWithoutItsFile(t *testing.T) {
	if _, stderr, code := run(t, "serve", "watchdog", "none.yaml", "--state", t.TempDir()); code != 1 || !strings.Contains(stderr, "none.yaml") {
		t.Errorf("got %d, %s", code, stderr)
	}
}
