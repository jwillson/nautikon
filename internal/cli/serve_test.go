package cli

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/libvirt/virttest"
	"github.com/jwillson/nautikon/internal/power"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/settings"
	"github.com/jwillson/nautikon/internal/watchdog"
)

// serve runs nautikon serve until the test ends, and returns the address that it prints.
func serve(t *testing.T, on host.System, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	out, stdout := io.Pipe()
	ended := make(chan int)
	go func() {
		code := App{Stdout: stdout, Stderr: stdout, Host: on}.Run(ctx, append([]string{"serve"}, args...))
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
	r, err := http.Get(serve(t, host.System{}, "images", dir, "--listen", "127.0.0.1:0") + "/node")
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
	address := serve(t, host.System{}, "watchdog", filepath.Join(dir, "watchdog.yaml"), "--state", dir)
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

func TestServeWithoutItsFile(t *testing.T) {
	for _, what := range []string{"watchdog", "power"} {
		if _, stderr, code := run(t, "serve", what, "none.yaml"); code != 1 || !strings.Contains(stderr, "none.yaml") {
			t.Errorf("%s: got %d, %s", what, code, stderr)
		}
	}
}

// The host runs this.
func TestServePower(t *testing.T) {
	w := hosttest.New(t)
	folder := filepath.Join(t.TempDir(), "secrets")
	if _, stderr, code := run(t, "secrets", "--site", w.Path, "--to", folder); code != 0 {
		t.Fatal(stderr)
	}
	secret, err := secrets.ForPower(folder, w.Site)
	if err != nil {
		t.Fatal(err)
	}
	const id = "00000000-0000-4000-8000-000000000001"
	w.Virsh = virttest.New(t, "<domain type='test'><name>storage-0</name><uuid>"+id+"</uuid><memory>1</memory><os><type>hvm</type><boot dev='hd'/><boot dev='network'/></os></domain>")
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, settings.Text(power.Config{
		Listen: "127.0.0.1:0", Certificate: string(secret.Certificate), From: []string{"127.0.0.1"}, Password: power.Hash(secret.Password), Machines: map[string]string{"storage-0": id},
	}), 0o600); err != nil {
		t.Fatal(err)
	}
	address := serve(t, w.System(), "power", config)

	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(secret.CA)
	client := http.Client{Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "192.0.2.2"}}}
	ask := func(method, path, body string) (int, string) {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), method, address+"/redfish/v1/Systems/storage-0"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.SetBasicAuth("nautikon", secret.Password)
		answer, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(answer.Body)
		if err := errors.Join(err, answer.Body.Close()); err != nil {
			t.Fatal(err)
		}
		return answer.StatusCode, string(text)
	}
	if code, text := ask("GET", "", ""); code != 200 || !strings.Contains(text, `"PowerState":"On"`) {
		t.Errorf("got %d, %s", code, text)
	}
	if code, text := ask("POST", "/Actions/ComputerSystem.Reset", `{"ResetType": "ForceOff"}`); code != 204 {
		t.Errorf("got %d, %s", code, text)
	}
	if code, text := ask("GET", "", ""); code != 200 || !strings.Contains(text, `"PowerState":"Off"`) {
		t.Errorf("got %d, %s", code, text)
	}
}
