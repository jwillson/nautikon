package cli

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/remote/remotetest"
	program "github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/watchdog"
)

// applyTo runs nautikon apply for the site of a host.
func applyTo(t *testing.T, w *hosttest.World, app App, secrets string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errs bytes.Buffer
	app.Stdout, app.Stderr = &out, &errs
	code = app.Run(t.Context(), []string{"apply", "--site", w.Path, "--secrets", secrets})
	return out.String(), errs.String(), code
}

func TestApplyOnAHostThatLacksSomething(t *testing.T) {
	w := hosttest.New(t)
	w.Program = "qemu-img"
	stdout, stderr, code := applyTo(t, w, App{Host: w.System()}, t.TempDir())
	if code != 1 || !strings.Contains(stderr, "nautikon doctor") {
		t.Errorf("code %d, %s", code, stderr)
	}
	if !strings.HasPrefix(stdout, "missing  the programs virsh and qemu-img\n           qemu-img: not found.") || strings.Contains(stdout, "ok  ") {
		t.Errorf("got %s", stdout)
	}
	if nets := strings.TrimSpace(w.Virsh.Ask(t, "net-list", "--all", "--name")); nets != "" {
		t.Errorf("there is a network now: %s", nets)
	}
}

func TestApplyWithoutSecrets(t *testing.T) {
	w := hosttest.New(t)
	folder := filepath.Join(t.TempDir(), "none")
	stdout, stderr, code := applyTo(t, w, App{Host: w.System(), Program: os.DevNull}, folder)
	if code != 1 || !strings.Contains(stderr, folder+" has no secrets yet: make them with nautikon secrets") {
		t.Errorf("code %d, %s", code, stderr)
	}
	if nets := strings.TrimSpace(w.Virsh.Ask(t, "net-list", "--all", "--name")); nets != "" || stdout != "" {
		t.Errorf("it went on: %s\n%s", stdout, nets)
	}
}

func TestApply(t *testing.T) {
	if testing.Short() {
		t.Skip("it starts a container")
	}
	t.Parallel()
	w := hosttest.New(t)
	folder := filepath.Join(t.TempDir(), "secrets")
	if _, stderr, code := run(t, "secrets", "--site", w.Path, "--to", folder); code != 0 {
		t.Fatal(stderr)
	}
	key := func(name string) secrets.SSHKey {
		k, err := secrets.SSH(folder, "example", name)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	// libvirt's test driver only says that it starts the machines. These are there.
	gateway, keeper := remotetest.Gateway(t, key("login"), key("gateway")), remotetest.Keeper(t, key("login"), key("keeper"))
	system := w.System()
	system.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		m, ok := map[string]*remotetest.Machine{"192.0.2.1:22": gateway, "192.0.2.12:22": keeper}[address]
		if !ok {
			return nil, errors.New("nautikon calls " + address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, m.Address.String())
	}
	h, _ := host.Examine(t.Context(), system, w.Site)
	image := h.File(host.Ubuntu)
	if err := os.MkdirAll(filepath.Dir(image), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := program.Run(t.Context(), program.Cmd{Args: []string{"qemu-img", "create", "-q", "-f", "qcow2", image, "3G"}}); err != nil {
		t.Fatal(err)
	}
	for _, d := range []host.Download{host.OpenBao, host.Ntfy} {
		if err := os.Symlink(hosttest.Program(t, d), h.File(d)); err != nil {
			t.Fatal(err)
		}
	}

	app := App{Host: system, Program: remotetest.Program(t)}
	stdout, stderr, code := applyTo(t, w, app, folder)
	if code != 0 {
		t.Fatalf("%s\n%s", stdout, stderr)
	}
	stdout = regexp.MustCompile(`, in \d+m?\d*s`).ReplaceAllString(stdout, "")
	const want = `missing  the network example: it is not there
made     the network example
ok       Ubuntu 26.04
ok       OpenBao 2.7.4
ok       ntfy 2.41.0
missing  the machine example-gateway: it is not there
made     the machine example-gateway
ok       the start of example-gateway
missing  access on example-gateway: /etc/ssh/sshd_config.d/10-nautikon.conf is not there, or not as it has to be
made     access on example-gateway
missing  firewall on example-gateway: /etc/nautikon/firewall.nft is not there, or not as it has to be
made     firewall on example-gateway
missing  dhcp and dns on example-gateway: the package dnsmasq-base is not installed
made     dhcp and dns on example-gateway
missing  time on example-gateway: /etc/chrony/conf.d/nautikon.conf is not there, or not as it has to be
made     time on example-gateway
missing  git on example-gateway: /etc/nautikon/keys/git is not there, or not as it has to be
made     git on example-gateway
missing  images on example-gateway: /usr/local/bin/nautikon is not there, or not as it has to be
made     images on example-gateway
missing  watchdog on example-gateway: /etc/nautikon/watchdog.yaml is not there, or not as it has to be
made     watchdog on example-gateway
missing  the machine example-keeper: it is not there
made     the machine example-keeper
ok       the start of example-keeper
missing  access on example-keeper: /etc/ssh/sshd_config.d/10-nautikon.conf is not there, or not as it has to be
made     access on example-keeper
missing  firewall on example-keeper: /etc/nautikon/firewall.nft is not there, or not as it has to be
made     firewall on example-keeper
missing  time on example-keeper: /etc/chrony/conf.d/nautikon.conf is not there, or not as it has to be
made     time on example-keeper
missing  unseal on example-keeper: /etc/nautikon/keeper.pem is not there, or not as it has to be
made     unseal on example-keeper
missing  alerts on example-keeper: /usr/local/bin/ntfy is not there, or not as it has to be
made     alerts on example-keeper
`
	if stdout != want {
		t.Errorf("got\n%s\nwant\n%s", stdout, want)
	}
	read := func(path string) string {
		t.Helper()
		got, err := gateway.In(t.Context(), remotetest.Itself, "cat "+path)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := read("/etc/nautikon/keys/git")
	// nautikon writes to the repository, and the clusters only read it.
	for line, name := range map[string]string{"restrict ": "login", `restrict,command="git-upload-pack '/srv/git/gitops.git'" `: "storage"} {
		if !strings.Contains(got, line+key(name).Public+"\n") {
			t.Errorf("the key %s isn't there as %s:\n%s", name, line, got)
		}
	}
	// The gateway's watchdog can tell people something on the keeper, and knows it from others.
	accounts, err := secrets.ForAlerts(folder, w.Site)
	if err != nil {
		t.Fatal(err)
	}
	tls, err := secrets.ForKeeper(folder, w.Site)
	if err != nil {
		t.Fatal(err)
	}
	var config watchdog.Config
	if err := yaml.Load([]byte(read("/etc/nautikon/watchdog.yaml")), &config); err != nil || config.Token != accounts.Watchdog.Token || config.CA != string(tls.CA) {
		t.Errorf("the watchdog knows %+v, %v", config, err)
	}

	stdout, stderr, code = applyTo(t, w, app, folder)
	if code != 0 || strings.Contains(stdout, "missing") || strings.Count(stdout, "ok  ") != 20 {
		t.Errorf("the second time: %s\n%s", stdout, stderr)
	}
}
