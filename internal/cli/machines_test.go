package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jwillson/nautikon/internal/cluster/clustertest"
	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/image/imagetest"
	"github.com/jwillson/nautikon/internal/remote/remotetest"
	program "github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/site"
)

// TestMain makes this program nautikon itself when a test with real machines starts it, which
// wants to kill it. All is real but the memory: the computer needn't have enough for the whole
// site. It can also be koptes, which nautikon starts.
func TestMain(m *testing.M) {
	if os.Getenv("NAUTIKON_TEST_KOPTES") != "" {
		if err := koptesRun(context.Background(), os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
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

// The machines that nautikon makes there, with their addresses.
var realMachines = map[string]string{"small-gateway": "192.0.2.1", "small-keeper": "192.0.2.12"}

// newHost returns this computer, with a folder for a site and the key of its admin.
func newHost(t *testing.T) realHost {
	t.Helper()
	h := realHost{t, t.TempDir(), remotetest.Program(t)}
	h.must("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "admin", "-f", h.folder+"/admin")
	return h
}

// describes writes the site file for an image, with some changes, and what koptes does. Then it
// makes the secrets.
func (h realHost) describes(image, koptes string, changes ...string) {
	h.Helper()
	text, err := os.ReadFile("../../test/site.yaml")
	if err != nil {
		h.Fatal(err)
	}
	key, err := os.ReadFile(h.folder + "/admin.pub")
	if err != nil {
		h.Fatal(err)
	}
	text = []byte(strings.NewReplacer(append([]string{"ADMIN", strings.TrimSpace(string(key)), "IMAGE", image}, changes...)...).Replace(string(text)))
	if err := errors.Join(
		os.WriteFile(h.folder+"/site.yaml", text, 0o600),
		os.Mkdir(h.folder+"/bin", 0o700),
		os.WriteFile(h.folder+"/bin/koptes", []byte("#!/bin/sh\n"+koptes+"\n"), 0o700),
	); err != nil {
		h.Fatal(err)
	}
	h.Log(h.must(h.nautikon("doctor")...))
	h.must(h.nautikon("secrets", "--to", h.folder+"/secrets")...)
}

// run runs a program, and returns what it prints.
func (h realHost) run(args ...string) (string, error) { return h.show(io.Discard, args...) }

// show does the same, and shows at once what it prints.
func (h realHost) show(to io.Writer, args ...string) (string, error) {
	var out strings.Builder
	both := io.MultiWriter(&out, to)
	err := program.Run(h.Context(), program.Cmd{
		Args: args, Env: []string{"NAUTIKON_TEST_PROGRAM=" + h.program, "PATH=" + h.folder + "/bin:" + os.Getenv("PATH")}, Stdout: both, Stderr: both,
	})
	if err != nil {
		err = errors.Join(err, errors.New(out.String()))
	}
	return out.String(), err
}

// stopped runs nautikon, and kills it after some time. It says whether nautikon was still at it.
func (h realHost) stopped(after time.Duration, nautikon []string) (out string, killed bool, err error) {
	out, err = h.run(append([]string{"timeout", "--signal=KILL", fmt.Sprintf("%.1f", after.Seconds())}, nautikon...)...)
	h.Logf("killed after %s:\n%s", after, out)
	// The number depends on who wrote timeout. -1 means that it killed itself too.
	if exit, ok := errors.AsType[*program.ExitError](err); ok && slices.Contains([]int{124, 137, -1}, exit.Code) {
		return out, true, nil
	}
	return out, false, err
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

// site reads the site file again.
func (h realHost) site() *site.Site {
	h.Helper()
	s, err := site.Read(h.folder + "/site.yaml")
	if err != nil {
		h.Fatal(err)
	}
	return s
}

func (h realHost) apply(more ...string) []string {
	return h.nautikon("apply", append([]string{"--secrets", h.folder + "/secrets"}, more...)...)
}

// noKoptes is what the koptes of this test says. The real one isn't public yet.
const noKoptes = "this test has no koptes"

// builds runs nautikon apply until it comes to the temporary cluster, and returns what it says
// before.
func (h realHost) builds(apply []string) string {
	h.Helper()
	out, err := h.run(apply...)
	before, after, found := strings.Cut(out, "missing  the temporary cluster: it is not there\n")
	if err == nil || !found || !strings.Contains(after, noKoptes) {
		h.Fatalf("%v\n%s", err, out)
	}
	return before
}

func (h realHost) virsh(args ...string) {
	h.Helper()
	h.must(append([]string{"virsh", "--connect", "qemu:///system"}, args...)...)
}

// look shows how the machines are doing, for somebody who wants to know why the test failed.
func (h realHost) look() {
	for name, address := range realMachines {
		out, err := h.run("ssh", "-i", h.folder+"/admin", "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "LogLevel=ERROR", "-o", "ConnectTimeout=10",
			"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "admin@"+address, "sudo bash -c "+program.Quote(`findmnt /srv
ls -l /srv/git/gitops.git
echo; echo "Files without content:"
find /etc /srv /usr/local /var/lib/nautikon -xdev -type f -empty -mmin -60
echo; echo "Warnings:"
journalctl --boot --priority=warning --no-pager --lines=30
echo; echo "nautikon's services:"
systemctl --no-pager --lines=0 status 'nautikon-*'
journalctl --boot --unit='nautikon-*' --no-pager --lines=60 | grep -v '{"auth"'`))
		h.Logf("%s: %v\n%s", name, err, out)
	}
	out, err := h.run("bash", "-c", `sudo journalctl --no-pager --lines=40 _SYSTEMD_USER_UNIT=nautikon-small-power.service
echo; echo "What management-0 says:"
tail -c 4000 /srv/nautikon/machines/management-0/console.log | cat -v`)
	h.Logf("the host: %v\n%s", err, out)
}

// The networks of the test: behind the gateway, where the site's machines are, and
// outside, where people are.
const (
	behind = "behind"
	people = "people"
)

// in runs a script in one of the networks.
func (h realHost) in(network, script string) string {
	h.Helper()
	return strings.TrimSpace(h.must("sudo", "ip", "netns", "exec", network, "bash", "-euo", "pipefail", "-c", script))
}

// works uses everything that the gateway does, as one of the site's machines would.
func (h realHost) works(commits string) {
	h.Helper()
	h.in(behind, "ip address flush dev card; dhcpcd --ipv4only --oneshot --noarp --nohook=resolv.conf --timeout 30 card")
	address := strings.Split(h.in(behind, "ip -4 -o address show dev card | awk '{print $4}'"), "/")[0]
	if ip, err := netip.ParseAddr(address); err != nil || ip.Less(netip.MustParseAddr("192.0.2.150")) || netip.MustParseAddr("192.0.2.200").Less(ip) {
		h.Errorf("DHCP gave the address %q", address)
	}
	if got := h.in(behind, "dig +short storage-object-0.k8s.example.org"); got != "192.0.2.90" {
		h.Errorf("DNS says %q", got)
	}
	h.in(behind, "chronyd -Q -t 20 'server 192.0.2.1 iburst'")
	sum := h.must("sha256sum", h.folder+"/node.raw.gz")
	h.in(behind, "curl --silent --show-error --fail --output /dev/null http://192.0.2.1:8088/node."+sum[:12]+".raw.gz")
	h.in(behind, "curl --silent --show-error --fail --output /dev/null https://cloud-images.ubuntu.com/") // the rest of the world
	git := "export GIT_SSH_COMMAND='ssh -i " + h.folder + "/admin -o IdentitiesOnly=yes -o BatchMode=yes -o LogLevel=ERROR -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null'\n" +
		"export GIT_AUTHOR_NAME=x GIT_AUTHOR_EMAIL=x GIT_COMMITTER_NAME=x GIT_COMMITTER_EMAIL=x\n" +
		"rm -rf /tmp/gitops; git clone --quiet ssh://git@192.0.2.1/srv/git/gitops.git /tmp/gitops 2>/tmp/clone || { cat /tmp/clone; exit 1; }; cd /tmp/gitops\n"
	if got := h.in(behind, git+"git log --format=%s --reverse | xargs; git commit --quiet --allow-empty -m another; git push --quiet origin HEAD:main"); got != commits {
		h.Errorf("git has the commits %q, want %q", got, commits)
	}
}

// tells sends an alert as the platform does. People read it outside, by the keeper's name.
func (h realHost) tells(text string) {
	h.Helper()
	accounts, err := secrets.ForAlerts(h.folder+"/secrets", h.site())
	if err != nil {
		h.Fatal(err)
	}
	// The keeper can still be starting.
	h.in(behind, "curl --silent --show-error --fail --retry 90 --retry-delay 1 --retry-all-errors --connect-timeout 2 --output /dev/null "+
		"--header 'Authorization: Bearer "+accounts.Platform.Token+"' --data "+program.Quote(text)+" http://192.0.2.12:2586/small-critical")
	login := "admin:" + accounts.Admin.Password
	got := h.in(people, "curl --silent --show-error --fail --user "+login+" --cacert "+h.folder+"/secrets/site/platform/unsealer-ca.crt "+
		"'https://small-keeper.k8s.example.org/small-critical/json?poll=1'")
	if !strings.Contains(got, `"message":"`+text+`"`) {
		h.Errorf("people read\n%s", got)
	}
}

// opens starts the platform's store, and says whether it opens by itself. The store is the
// same each time.
func (h realHost) opens() bool {
	h.Helper()
	unsealer, err := secrets.ForUnsealing(h.folder+"/secrets", "small")
	if err != nil {
		h.Fatal(err)
	}
	out := h.in(behind, `ip address flush dev card; ip address add 192.0.2.61/24 dev card # a machine of the platform
mkdir -p /tmp/store; cd /tmp/store
install /srv/nautikon/base/*.bao bao
cat >config.hcl <<'END'
storage "pebbledb" {
  path = "/tmp/store/data"
}
listener "tcp" {
  address = "127.0.0.1:8200"
  tls_disable = true
}
seal "transit" {
  address = "https://192.0.2.12:8200"
  mount_path = "transit/"
  key_name = "platform"
  tls_ca_cert = "`+h.folder+`/secrets/site/platform/unsealer-ca.crt"
}
END
export BAO_ADDR=http://127.0.0.1:8200
BAO_TOKEN=`+program.Quote(unsealer.Token)+` ./bao server -config=config.hcl >log 2>&1 &
server=$!
for i in {1..150}; do
	status=0
	./bao status >/dev/null 2>&1 || status=$?
	if [ $status = 0 ]; then echo "it opens"; break; fi
	if ! kill -0 $server 2>/dev/null; then tail -n 5 log; break; fi
	if [ $status = 2 ] && ! [ -e made ]; then ./bao operator init -recovery-shares=1 -recovery-threshold=1 >made; fi
	sleep 0.2
done
kill $server 2>/dev/null || true
wait $server || true`)
	h.Logf("the platform's store: %s", out)
	return out == "it opens"
}

// watchdog waits until the watchdog knows something, or doesn't know it any more. It looks
// at everything once a minute.
func (h realHost) watchdog(knows bool, what string) {
	h.Helper()
	not := ""
	if !knows {
		not = "! "
	}
	h.in(behind, "for i in {1..120}; do page=$(curl --silent --show-error --fail http://192.0.2.1:9095/); if "+not+"grep --quiet --fixed-strings "+program.Quote(what)+` <<<"$page"; then exit; fi; sleep 1; done; echo "the watchdog says: $page"; exit 1`)
}

// switches turns the management cluster's machine on and off, as Tinkerbell does. Its disk is
// empty, and nobody in the network has something for it, so it says what it tries.
func (h realHost) switches() {
	h.Helper()
	secret, err := secrets.ForPower(h.folder+"/secrets", h.site())
	if err != nil {
		h.Fatal(err)
	}
	login := "nautikon:" + secret.Password
	ask := func(method, path, text string) {
		h.Helper()
		h.in(behind, "ip address flush dev card; ip address add 192.0.2.41/24 dev card\n"+
			"curl --silent --show-error --fail --user "+login+" --cacert "+h.folder+"/secrets/site/management/bmc-ca.crt --request "+method+" --data "+program.Quote(text)+
			" https://192.0.2.2:8623/redfish/v1/Systems/management-0"+path)
	}
	const reset = "/Actions/ComputerSystem.Reset"
	log := "/srv/nautikon/machines/management-0/console.log"
	// tries returns what it tries before the network.
	tries := func() string {
		h.Helper()
		if err := os.Truncate(log, 0); err != nil {
			h.Fatal(err)
		}
		ask("POST", reset, `{"ResetType": "On"}`)
		said := h.must("bash", "-c", "for i in {1..60}; do if grep -a -q 'PXE over IPv4' "+log+`; then break; fi; sleep 1; done
tr -d '\0\r' <`+log+` | sed 's/\x1b\[[0-9;]*[A-Za-z]//g'`)
		ask("POST", reset, `{"ResetType": "ForceOff"}`)
		if state := h.must("virsh", "--connect", "qemu:///system", "domstate", "management-0"); !strings.Contains(state, "shut off") {
			h.Errorf("management-0 is %s", state)
		}
		before, _, network := strings.Cut(said, "PXE over IPv4")
		if !network {
			h.Errorf("management-0 doesn't ask the network:\n%s", said)
		}
		h.Logf("before the network, management-0 says\n%s", before)
		return before
	}
	ask("PATCH", "", `{"Boot": {"BootSourceOverrideEnabled": "Once", "BootSourceOverrideMode": "UEFI", "BootSourceOverrideTarget": "Pxe"}}`)
	if said := tries(); strings.Contains(said, "failed to load") {
		h.Errorf("to be installed, management-0 first tries something else than the network:\n%s", said)
	}
	if said := tries(); !strings.Contains(said, "failed to load") {
		h.Errorf("management-0 doesn't try its disk before the network:\n%s", said)
	}
}

// TestRealMachines builds the site of test/site.yaml with real virtual machines. This needs a
// computer of its own.
func TestRealMachines(t *testing.T) {
	if os.Getenv("NAUTIKON_TEST_MACHINES") == "" {
		t.Skip("only on a computer that test/host.sh has made ready")
	}
	h := newHost(t)
	h.describes(imagetest.New(t, h.folder, "node", "1.38.0"), "echo '"+noKoptes+"' >&2\nexit 1")

	defer func() {
		if t.Failed() {
			h.look()
		}
	}()

	// Nobody knows when the power goes.
	withRelease := h.apply("--release", clustertest.SmallRelease(t))
	for range 8 {
		out, killed, err := h.stopped(time.Second+rand.N(40*time.Second), withRelease)
		if !killed && !strings.Contains(out, noKoptes) {
			t.Fatal(err)
		}
		var started []string // those whose first start is over
		for name := range realMachines {
			if strings.Contains(out, "access on "+name) {
				started = append(started, name)
			}
		}
		if len(started) > 0 {
			// By then a disk has the names of new files, but not yet what is in them.
			time.Sleep(time.Duration(5+rand.IntN(8)) * time.Second)
		}
		for _, name := range started {
			h.virsh("destroy", name)
		}
	}
	t.Logf("the run that may finish:\n%s", h.builds(withRelease))
	nothing := func() {
		t.Helper()
		if out := h.builds(h.apply()); strings.Contains(out, "missing") {
			t.Errorf("something is still missing:\n%s", out)
		}
	}
	nothing()

	h.must("bash", "-euc", `
add() { # network, bridge, DNS server
	sudo ip netns add "$1"
	sudo ip link add "$1" type veth peer name card netns "$1"
	sudo ip link set "$1" up master "$2"
	sudo ip -n "$1" link set lo up
	sudo ip -n "$1" link set card up
	sudo mkdir -p "/etc/netns/$1"
	echo "nameserver $3" | sudo tee "/etc/netns/$1/resolv.conf" >/dev/null
}
add behind "$(virsh --connect qemu:///system net-info small | sed -n 's/^Bridge: *//p')" 192.0.2.1
add people outside 203.0.113.37
sudo ip -n people address add 203.0.113.50/24 dev card
sudo ip -n people route add 192.0.2.0/24 via 203.0.113.37`)
	const first = "The first files of the site small"
	h.works(first)
	h.tells("one")
	if !h.opens() {
		t.Error("the platform's store doesn't open by itself")
	}
	h.watchdog(false, "[keeper]")
	h.switches()

	// The gateway does all of it again after a power cut, without nautikon.
	h.virsh("destroy", "small-gateway")
	h.virsh("start", "small-gateway")
	h.in(behind, "for i in {1..180}; do dig +time=1 +tries=1 @192.0.2.1 k8s.example.org >/dev/null && curl --silent --max-time 1 --output /dev/null http://192.0.2.1:8088/ && exit; sleep 1; done; echo 'nobody answers'; exit 1")
	h.works(first + " another")
	nothing()

	// The keeper brings alerts again, but has lost its key. The watchdog notices it, and
	// nautikon brings it back.
	h.virsh("destroy", "small-keeper")
	h.virsh("start", "small-keeper")
	h.tells("two")
	if h.opens() {
		t.Error("the platform's store opens without the key")
	}
	h.watchdog(true, "[keeper] opens no stores")
	if out := h.builds(h.apply()); strings.Count(out, "missing") != 1 || !strings.Contains(out, "made     unseal on small-keeper") {
		t.Errorf("after the keeper's restart:\n%s", out)
	}
	if !h.opens() {
		t.Error("the platform's store doesn't open any more")
	}
	h.watchdog(false, "[keeper]")

	// A new gateway finds the old one's data. A new keeper needs only the folder of secrets.
	for name := range realMachines {
		h.virsh("destroy", name)
		h.virsh("undefine", name, "--nvram")
		if err := os.Remove("/srv/nautikon/machines/" + name + "/system.qcow2"); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("new machines:\n%s", h.builds(h.apply()))
	h.works(first + " another another")
	h.tells("three")
	if !h.opens() {
		t.Error("a new keeper doesn't open the platform's store")
	}
	nothing()
}
