package cli

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/power"
	"github.com/jwillson/nautikon/internal/remote/remotetest"
	program "github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/settings"
	"github.com/jwillson/nautikon/internal/watchdog"
)

// applyTo runs nautikon apply for the site of a host.
func applyTo(t *testing.T, w *hosttest.World, app App, secrets string, more ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errs bytes.Buffer
	app.Stdout, app.Stderr = &out, &errs
	code = app.Run(t.Context(), append([]string{"apply", "--site", w.Path, "--secrets", secrets}, more...))
	return out.String(), errs.String(), code
}

// smallRelease returns the folder of a release with the least that it takes.
func smallRelease(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"clusters/management", "clusters/storage", "clusters/platform", "platform/a"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "platform", "a", "a.yaml"), []byte("zone: ${SITE_ZONE}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestApplyOnAHostThatLacksSomething(t *testing.T) {
	w := hosttest.New(t)
	w.Program = "qemu-img"
	stdout, stderr, code := applyTo(t, w, App{Host: w.System()}, t.TempDir())
	if code != 1 || !strings.Contains(stderr, "nautikon doctor") {
		t.Errorf("code %d, %s", code, stderr)
	}
	if !strings.HasPrefix(stdout, "missing  the programs virsh, qemu-img, git and ssh\n           qemu-img: not found.") || strings.Contains(stdout, "ok  ") {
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

func TestApplyBesideAnotherOne(t *testing.T) {
	w := hosttest.New(t)
	h, _ := host.Examine(t.Context(), w.System(), w.Site)
	unlock, err := h.Lock()
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := applyTo(t, w, App{Host: w.System(), Program: os.DevNull}, t.TempDir())
	if code != 1 || stdout != "" || !strings.Contains(stderr, "another nautikon is building example") {
		t.Errorf("code %d, %s, %s", code, stdout, stderr)
	}
	if err := unlock(); err != nil {
		t.Error(err)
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
	w.Systemd = gateway.OnHost
	system := w.System()
	system.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		real, ok := map[string]netip.AddrPort{"192.0.2.1:22": gateway.Address, "192.0.2.12:22": keeper.Address, "192.0.2.2:8623": gateway.Power}[address]
		if !ok {
			return nil, errors.New("nautikon calls " + address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, real.String())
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

	// git calls the gateway itself, and not through nautikon.
	starts := system.Run
	system.Run = func(ctx context.Context, c program.Cmd) error {
		if c.Args[0] == "git" {
			for i, arg := range c.Args {
				c.Args[i] = strings.Replace(arg, "ssh://git@192.0.2.1/", "ssh://git@"+gateway.Address.String()+"/", 1)
			}
		}
		return starts(ctx, c)
	}

	app := App{Host: system, Program: remotetest.Program(t)}
	stdout, stderr, code := applyTo(t, w, app, folder, "--release", smallRelease(t))
	if code != 0 {
		t.Fatalf("%s\n%s", stdout, stderr)
	}
	stdout = strings.ReplaceAll(regexp.MustCompile(`, in \d+m?\d*s`).ReplaceAllString(stdout, ""), w.Site.Host.Images, "FOLDER")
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
missing  the power control: FOLDER/power/nautikon is not there, or not as it has to be
made     the power control
ok       the way to the power control
missing  the site's git repository: it is empty
made     the site's git repository
missing  the machine management-0: it is not there
made     the machine management-0
missing  the machine management-1: it is not there
made     the machine management-1
missing  the machine management-2: it is not there
made     the machine management-2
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
	// People and nautikon write to the repository, and the clusters only read it.
	git := "restrict " + w.Site.Admin.SSHKeys[0] + "\nrestrict " + key("login").Public + "\n"
	for _, name := range []string{"management", "storage", "platform"} {
		git += `restrict,command="git-upload-pack '/srv/git/gitops.git'" ` + key(name).Public + "\n"
	}
	if got := read("/etc/nautikon/keys/git"); got != git {
		t.Errorf("git knows the keys\n%s\nwant\n%s", got, git)
	}
	if out, err := gateway.In(t.Context(), remotetest.Itself, "git -C /srv/git/gitops.git -c safe.directory='*' show main:platform/a/a.yaml main:site/management/bmc-ca.crt"); err != nil || !strings.HasPrefix(out, "zone: ${SITE_ZONE}\n-----BEGIN CERTIFICATE-----\n") {
		t.Errorf("the repository has %s, %v", out, err)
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

	// Whoever is allowed to can switch on just the machine that nautikon has made.
	control, err := settings.Read[power.Config](filepath.Join(w.Site.Host.Images, "power", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(w.Virsh.Ask(t, "domuuid", "management-0")); got != control.Machines["management-0"] {
		t.Errorf("management-0 is %s, and the power control knows %v", got, control.Machines)
	}

	stdout, stderr, code = applyTo(t, w, app, folder)
	if code != 0 || strings.Contains(stdout, "missing") || strings.Count(stdout, "ok  ") != 26 {
		t.Errorf("the second time: %s\n%s", stdout, stderr)
	}

	// Some hosts have a firewall. nautikon itself gets past it, but no machine does.
	if out, err := gateway.In(t.Context(), remotetest.Host, `nft add table inet firewall
nft add chain inet firewall input '{ type filter hook input priority 0; }'
nft add rule inet firewall input iifname '"bridge"' tcp dport 8623 reject`); err != nil {
		t.Fatal(out, err)
	}
	stdout, stderr, code = applyTo(t, w, app, folder)
	if code != 1 || !strings.Contains(stderr, "sudo ufw allow from 192.0.2.0/24 to 192.0.2.2 port 8623 proto tcp") {
		t.Errorf("behind a firewall: %s\n%s", stdout, stderr)
	}
}
