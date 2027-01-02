package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/remote/remotetest"
	program "github.com/jwillson/nautikon/internal/run"
)

// TestMain makes this program nautikon itself when TestRealMachines starts it, which wants
// to kill it. All is real but the memory: the computer needn't have enough for the whole site.
func TestMain(m *testing.M) {
	path := os.Getenv("NAUTIKON_TEST_PROGRAM")
	if path == "" {
		os.Exit(m.Run())
	}
	system := host.ThisSystem
	system.Files = largeHost{system.Files}
	os.Exit(App{Stdout: os.Stdout, Stderr: os.Stderr, Host: system, Program: path}.Run(context.Background(), os.Args[1:]))
}

type largeHost struct{ fs.FS }

func (h largeHost) Open(name string) (fs.File, error) {
	if name == "proc/meminfo" {
		return fstest.MapFS{name: {Data: []byte("MemTotal: 67108864 kB\n")}}.Open(name)
	}
	return h.FS.Open(name)
}

// Without it, somebody who wants to know whether a file is there has to open it, which not
// everybody may do with /dev/kvm.
func (h largeHost) Stat(name string) (fs.FileInfo, error) { return fs.Stat(h.FS, name) }

func (h largeHost) ReadLink(name string) (string, error)   { return fs.ReadLink(h.FS, name) }
func (h largeHost) Lstat(name string) (fs.FileInfo, error) { return fs.Lstat(h.FS, name) }

// realHost is a computer on which test/host.sh ran.
type realHost struct {
	*testing.T
	folder, program string
}

// run runs a program, and returns what it prints.
func (h realHost) run(args ...string) (string, error) {
	var out strings.Builder
	err := program.Run(h.Context(), program.Cmd{Args: args, Env: []string{"NAUTIKON_TEST_PROGRAM=" + h.program}, Stdout: &out, Stderr: &out})
	if err != nil {
		err = errors.Join(err, errors.New(out.String()))
	}
	return out.String(), err
}

func (h realHost) must(args ...string) string {
	h.Helper()
	out, err := h.run(args...)
	if err != nil {
		h.Fatal(err)
	}
	return out
}

// nautikon is the command line of this test's nautikon.
func (h realHost) nautikon(command string, more ...string) []string {
	return append([]string{os.Args[0], command, "--site", h.folder + "/site.yaml"}, more...)
}

func (h realHost) apply() []string { return h.nautikon("apply", "--secrets", h.folder+"/secrets") }

// cut turns the gateway off, as a power cut does.
func (h realHost) cut() {
	h.Helper()
	h.must("virsh", "--connect", "qemu:///system", "destroy", "small-gateway")
}

// look shows how the gateway is doing, for somebody who wants to know why the test failed.
func (h realHost) look() {
	out, err := h.run("ssh", "-i", h.folder+"/admin", "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "LogLevel=ERROR", "-o", "ConnectTimeout=10",
		"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "admin@192.0.2.1", "sudo bash -c "+program.Quote(`findmnt /srv
ls -l /srv/git/gitops.git
echo; echo "Files without content:"
find /etc /srv /usr/local /var/lib/nautikon -xdev -type f -empty -mmin -60
echo; echo "Warnings:"
journalctl --boot --priority=warning --no-pager --lines=30`))
	h.Logf("the gateway: %v\n%s", err, out)
}

// behind runs a script in the network behind the gateway.
func (h realHost) behind(script string) string {
	h.Helper()
	return strings.TrimSpace(h.must("sudo", "ip", "netns", "exec", "behind", "bash", "-euo", "pipefail", "-c", script))
}

// works uses everything that the gateway does, as one of the site's machines would.
func (h realHost) works(commits string) {
	h.Helper()
	h.behind("ip address flush dev card; dhcpcd --ipv4only --oneshot --noarp --nohook=resolv.conf --timeout 30 card")
	address := strings.Split(h.behind("ip -4 -o address show dev card | awk '{print $4}'"), "/")[0]
	if ip, err := netip.ParseAddr(address); err != nil || ip.Less(netip.MustParseAddr("192.0.2.150")) || netip.MustParseAddr("192.0.2.200").Less(ip) {
		h.Errorf("DHCP gave the address %q", address)
	}
	if got := h.behind("dig +short storage-object-0.k8s.example.org"); got != "192.0.2.90" {
		h.Errorf("DNS says %q", got)
	}
	h.behind("chronyd -Q -t 20 'server 192.0.2.1 iburst'")
	h.behind("curl --silent --show-error --fail --output /dev/null http://192.0.2.1:8088/")
	h.behind("curl --silent --show-error --fail --output /dev/null https://cloud-images.ubuntu.com/") // the rest of the world
	git := "export GIT_SSH_COMMAND='ssh -i " + h.folder + "/admin -o IdentitiesOnly=yes -o BatchMode=yes -o LogLevel=ERROR -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null'\n" +
		"export GIT_AUTHOR_NAME=x GIT_AUTHOR_EMAIL=x GIT_COMMITTER_NAME=x GIT_COMMITTER_EMAIL=x\n" +
		"rm -rf /tmp/gitops; git clone --quiet ssh://git@192.0.2.1/srv/git/gitops.git /tmp/gitops 2>/tmp/clone || { cat /tmp/clone; exit 1; }; cd /tmp/gitops\n"
	if got := h.behind(git + "{ git log --format=%s --reverse 2>/dev/null || true; } | xargs; git commit --quiet --allow-empty -m another; git push --quiet origin HEAD:main"); got != commits {
		h.Errorf("git has the commits %q, want %q", got, commits)
	}
}

// TestRealMachines builds the site of test/site.yaml with real virtual machines. This needs a
// computer of its own.
func TestRealMachines(t *testing.T) {
	if os.Getenv("NAUTIKON_TEST_MACHINES") == "" {
		t.Skip("only on a computer that test/host.sh has made ready")
	}
	h := realHost{t, t.TempDir(), remotetest.Program(t)}
	h.must("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "admin", "-f", h.folder+"/admin")
	text, err := os.ReadFile("../../test/site.yaml")
	if err != nil {
		t.Fatal(err)
	}
	key, err := os.ReadFile(h.folder + "/admin.pub")
	if err != nil {
		t.Fatal(err)
	}
	text = []byte(strings.Replace(string(text), "ADMIN", strings.TrimSpace(string(key)), 1))
	if err := os.WriteFile(h.folder+"/site.yaml", text, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Log(h.must(h.nautikon("doctor")...))
	h.must(h.nautikon("secrets", "--to", h.folder+"/secrets")...)

	defer func() {
		if t.Failed() {
			h.look()
		}
	}()

	// Nobody knows when the power goes.
	for range 6 {
		after := fmt.Sprintf("%.1f", 1+rand.Float64()*40)
		out, err := h.run(append([]string{"timeout", "--signal=KILL", after}, h.apply()...)...)
		t.Logf("killed after %s seconds:\n%s", after, out)
		// The number depends on who wrote timeout. -1 means that it killed itself too.
		if exit, ok := errors.AsType[*program.ExitError](err); err != nil && (!ok || !slices.Contains([]int{124, 137, -1}, exit.Code)) {
			t.Fatal(err)
		}
		if strings.Contains(out, "access on small-gateway") { // so its first start is over
			// By then the disk has the names of new files, but not yet what is in them.
			time.Sleep(time.Duration(5+rand.IntN(8)) * time.Second)
			h.cut()
		}
	}
	t.Logf("the run that may finish:\n%s", h.must(h.apply()...))
	nothing := func() {
		t.Helper()
		if out := h.must(h.apply()...); strings.Contains(out, "missing") {
			t.Errorf("something is still missing:\n%s", out)
		}
	}
	nothing()

	h.must("bash", "-euc", `
bridge=$(virsh --connect qemu:///system net-info small | sed -n 's/^Bridge: *//p')
sudo ip netns add behind
sudo ip link add behind type veth peer name card netns behind
sudo ip link set behind up master "$bridge"
sudo ip -n behind link set lo up
sudo ip -n behind link set card up
sudo mkdir -p /etc/netns/behind
echo nameserver 192.0.2.1 | sudo tee /etc/netns/behind/resolv.conf >/dev/null`)
	h.works("")

	// It does all of it again after a power cut, without nautikon.
	h.cut()
	h.must("virsh", "--connect", "qemu:///system", "start", "small-gateway")
	h.behind("for i in {1..180}; do dig +time=1 +tries=1 @192.0.2.1 k8s.example.org >/dev/null && curl --silent --max-time 1 --output /dev/null http://192.0.2.1:8088/ && exit; sleep 1; done; echo 'nobody answers'; exit 1")
	h.works("another")
	nothing()

	// A new machine finds the old one's data.
	h.cut()
	h.must("virsh", "--connect", "qemu:///system", "undefine", "small-gateway", "--nvram")
	if err := os.Remove(filepath.Join("/srv/nautikon/machines/small-gateway/system.qcow2")); err != nil {
		t.Fatal(err)
	}
	t.Logf("a new machine:\n%s", h.must(h.apply()...))
	h.works("another another")
	nothing()
}
