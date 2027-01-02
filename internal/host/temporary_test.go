package host_test

import (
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
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/settings"
	"github.com/jwillson/nautikon/internal/steps"
)

// withKoptes is a host on which a stand-in for koptes makes the temporary cluster.
type withKoptes struct {
	*world
	*hosttest.Koptes
	login      secrets.SSHKey
	kubeconfig string       // where nautikon puts the way in
	off        bool         // the machine
	koptes     func() error // what it does
	calls      []string
}

func newWithKoptes(t *testing.T) *withKoptes {
	t.Helper()
	if testing.Short() {
		t.Skip("it starts a container")
	}
	t.Parallel()
	w := newWorld(t)
	folder, _ := w.power()
	var keys []secrets.SSHKey
	for _, name := range []string{"login", "gateway"} {
		key, err := secrets.SSH(folder, "example", name)
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	k := &withKoptes{world: w, Koptes: hosttest.NewKoptes(t, w.World, keys[0], keys[1]), login: keys[0], kubeconfig: filepath.Join(t.TempDir(), "kubeconfig")}
	k.koptes = k.mint
	return k
}

// mint also starts a machine that is off.
func (k *withKoptes) mint() error {
	k.off = false
	return k.Mint()
}

// build is a run of nautikon, as far as the temporary cluster goes.
func (k *withKoptes) build() (string, error) {
	k.t.Helper()
	system := k.System()
	others := system.Run
	system.Run = func(ctx context.Context, c run.Cmd) error {
		if c.Args[0] != "koptes" {
			return others(ctx, c)
		}
		k.calls = append(k.calls, strings.Join(c.Args[1:], " "))
		return k.koptes()
	}
	system.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "192.0.2.254:22" {
			return nil, errors.New("nautikon calls " + address)
		}
		if k.off {
			return nil, errors.New("no route to host")
		}
		return (&net.Dialer{}).DialContext(ctx, network, k.Machine.Address.String())
	}
	if err := os.RemoveAll(k.kubeconfig); err != nil {
		k.t.Fatal(err)
	}
	k.calls = nil
	h, _ := host.Examine(k.t.Context(), system, k.Site)
	var out strings.Builder
	err := steps.Run(k.t.Context(), &out, []steps.Step{h.Temporary("/images/node.qcow2", k.login, k.kubeconfig)})
	return out.String(), err
}

// wantIn says whether the way into the cluster is there, and only for this user.
func (k *withKoptes) wantIn() {
	k.t.Helper()
	text, err := os.ReadFile(k.kubeconfig)
	if err != nil || string(text) != "the way in\n" {
		k.t.Errorf("got %q, %v", text, err)
	}
	if info, err := os.Stat(k.kubeconfig); err != nil || info.Mode() != 0o600 {
		k.t.Errorf("got %v, %v", info, err)
	}
}

// file returns what koptes reads, in one layout and without the address of the network card.
func (k *withKoptes) file() string {
	k.t.Helper()
	text, err := os.ReadFile(filepath.Join(k.Site.Host.Images, "temporary", "cluster.yaml"))
	if err != nil {
		k.t.Fatal(err)
	}
	return inOneLayout(k.t, regexp.MustCompile(`"?52:54:00:[0-9a-f]{2}:[0-9a-f]{2}:[0-9a-f]{2}"?`).ReplaceAllString(string(text), "MAC"))
}

func inOneLayout(t *testing.T, text string) string {
	t.Helper()
	var all map[string]any
	if err := yaml.Load([]byte(text), &all); err != nil {
		t.Fatal(err)
	}
	return string(settings.Text(all))
}

func TestTheTemporaryCluster(t *testing.T) {
	k := newWithKoptes(t)
	dir := filepath.Join(k.Site.Host.Images, "temporary")
	got, err := k.build()
	k.want(got, err, "missing  the temporary cluster: it is not there\n", "made     the temporary cluster, in ")
	k.wantIn()
	mint := "mint --config " + dir + "/cluster.yaml --ssh-key " + k.login.File
	if strings.Join(k.calls, "\n") != mint {
		t.Errorf("koptes got %q", k.calls)
	}
	want := inOneLayout(t, `
name: temporary
image: /images/node.qcow2
ssh_authorized_keys: ["`+k.login.Public+`", "`+k.Site.Admin.SSHKeys[0]+`"]
network: {name: example, subnet: 192.0.2.0/24, gateway: 192.0.2.1, dns: [192.0.2.1]}
kubeadm: {pod_subnet: 198.18.0.0/18, service_subnet: 198.18.64.0/20}
cni: none
kube_proxy: false
nodes: [{name: example-temporary, role: control-plane, ip: 192.0.2.254, mac: MAC, cpus: 4, memory: 8192, disk: 40G}]
`)
	if got := k.file(); got != want {
		t.Errorf("koptes reads\n%s\nwant\n%s", got, want)
	}
	// QEMU has to get to the disk.
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o711 {
		t.Errorf("got %v, %v", info, err)
	}

	got, err = k.build()
	k.want(got, err, "ok       the temporary cluster\n")
	k.wantIn()
	if len(k.calls) > 0 {
		t.Errorf("koptes got %q", k.calls)
	}

	// koptes knows what to wait for, and how to start the machine.
	k.In("echo running >/run/status")
	got, err = k.build()
	k.want(got, err, "missing  the temporary cluster: it is still setting itself up\n", "made  ")
	k.wantIn()
	k.off = true
	got, err = k.build()
	k.want(got, err, "missing  the temporary cluster: example-temporary doesn't answer at 192.0.2.254:22: no route to host\n", "made  ")
	k.wantIn()
	k.In("rm /home/ubuntu/.kube/config")
	got, err = k.build()
	k.want(got, err, "No such file or directory", "made  ")
	k.wantIn()
	if strings.Join(k.calls, "\n") != mint {
		t.Errorf("koptes got %q", k.calls)
	}
}

func TestATemporaryClusterThatFails(t *testing.T) {
	k := newWithKoptes(t)
	k.koptes = func() error { return errors.New("koptes: no luck") }
	if _, err := k.build(); err == nil || err.Error() != "the temporary cluster: koptes: no luck" {
		t.Errorf("got %v", err)
	}
	if _, err := os.Stat(k.kubeconfig); err == nil {
		t.Error("there is a way into no cluster")
	}
	k.koptes = k.mint
	if _, err := k.build(); err != nil {
		t.Fatal(err)
	}

	// Whoever answers there now gets nothing.
	known := filepath.Join(k.Site.Host.Images, "temporary", "seeds", "known_hosts")
	right, err := os.ReadFile(known)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(known, []byte("192.0.2.254 "+k.login.Public+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := k.build(); err == nil || !strings.Contains(err.Error(), "another machine than example-temporary answers at 192.0.2.254") || len(k.calls) > 0 {
		t.Errorf("got %s, %v, calls %q", got, err, k.calls)
	}
	if err := os.WriteFile(known, right, 0o600); err != nil {
		t.Fatal(err)
	}

	// A machine can't get another address, and there is nothing on it that has to stay.
	before := k.file()
	k.Edit("address: 192.0.2.61,", "address: 192.0.2.254,")
	got, err := k.build()
	help := "koptes destroy --config " + filepath.Join(k.Site.Host.Images, "temporary", "cluster.yaml")
	if err == nil || !strings.Contains(err.Error(), "the site file has changed since koptes made it") || !strings.Contains(err.Error(), help) || len(k.calls) > 0 {
		t.Errorf("got %s, %v, calls %q", got, err, k.calls)
	}
	if k.file() != before {
		t.Error("koptes would no longer find its machine")
	}
	k.Virsh.Ask(t, "undefine", "example-temporary")
	k.koptes = func() error { return errors.New("koptes: this is enough") }
	if _, err := k.build(); err == nil || !strings.Contains(err.Error(), "this is enough") || !strings.Contains(k.file(), "ip: 192.0.2.253\n") {
		t.Errorf("got %v, and koptes reads\n%s", err, k.file())
	}
}
