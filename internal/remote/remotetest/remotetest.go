// Package remotetest starts an Ubuntu machine for tests. It is a container, and its
// networks are inside it, so it needs neither root nor the internet.
package remotetest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/jwillson/nautikon/internal/remote"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
)

// The image has what Ubuntu's image for servers has, as far as nautikon uses it, and
// what the tests need. dnsmasq-base is only in a package source, like on a new machine. Only the
// clusters' machines use containerd.
const containerfile = `
FROM docker.io/library/ubuntu:26.04
RUN export DEBIAN_FRONTEND=noninteractive && apt-get -qq update && apt-get -qq install -y --no-install-recommends \
    systemd systemd-sysv systemd-resolved libpam-systemd dbus openssh-server sudo iproute2 chrony git nftables curl \
    bind9-dnsutils ca-certificates dnsmasq-base dhcpcd-base iputils-ping netcat-openbsd containerd >/dev/null \
 && mkdir /packages && cd /packages && apt-get -qq download dnsmasq-base && dpkg -x *.deb /opt/outside \
 && { dpkg-deb -f *.deb && echo "Filename: ./$(ls *.deb)" && echo "Size: $(stat -c %s *.deb)" \
      && echo "SHA256: $(sha256sum *.deb | cut -d' ' -f1)"; } >Packages \
 && apt-get -qq purge -y dnsmasq-base >/dev/null && rm -r /var/lib/apt/lists /etc/apt/sources.list.d/* /etc/ssh/ssh_host_* \
 && echo 'deb [trusted=yes] file:/packages ./' >/etc/apt/sources.list \
 && systemctl -q mask console-getty systemd-networkd sys-kernel-config.mount sys-kernel-debug.mount sys-kernel-tracing.mount \
    proc-sys-fs-binfmt_misc.automount systemd-modules-load \
 && systemctl -q disable containerd
# Here chrony may not set the clock, and Ubuntu's service wouldn't even start it. It also
# runs from another path: AppArmor would know the real one and keep systemd from stopping it.
RUN cp /usr/sbin/chronyd /opt/chronyd && mkdir /etc/systemd/system/chrony.service.d \
 && printf '[Unit]\nConditionVirtualization=\n[Service]\nExecStart=\nExecStart=!/opt/chronyd -n -x -F 1\n' >/etc/systemd/system/chrony.service.d/test.conf
# This is for the site's host, whose virtual machines are files here: the name is the UUID, and the text says on or off.
# With a file /run/slow, a machine needs a second to go off.
# Only root gets a systemd of its own, because each one needs many inotify instances.
RUN printf '%s\n' '#!/bin/bash' 'mkdir -p /run/virtual; cd /run/virtual' 'case "$3 $4" in' \
    '"list --all") ls;;' '"list --uuid") grep -lx on * || true;;' 'domstate*) sed "s/on/running/; s/off/shut off/" "$4";;' \
    'start*) echo on >"$4";;' 'destroy*|shutdown*) echo off >"$4"; if [ -e /run/slow ]; then sleep 1; fi;;' \
    'dumpxml*) echo "<boot dev='\''hd'\''/><boot dev='\''network'\''/>";;' 'esac' >/usr/local/bin/virsh && chmod +x /usr/local/bin/virsh \
 && sed -i /pam_systemd/d /etc/pam.d/common-session \
 && mkdir -p /etc/systemd/system/user@.service.d && printf '[Service]\nNetworkNamespacePath=/run/netns/host\n' >/etc/systemd/system/user@.service.d/test.conf
# cloud-init has nothing to do here, and says so.
RUN printf '#!/bin/sh\necho "{\\"status\\": \\"done\\"}"\n' >/usr/bin/cloud-init && chmod +x /usr/bin/cloud-init
CMD ["/sbin/init"]
`

// Machine is a service machine of the example site, with three networks around it. One of
// them is the site's host, which has a systemd for root's own services.
type Machine struct {
	remote.Machine
	Power netip.AddrPort // leads to the host's power control, from the host itself
	id    string
}

// The networks.
const (
	Itself  = ""        // only the machine
	Host    = "host"    // the site's host, 192.0.2.2. nautikon logs in from here
	Behind  = "behind"  // a machine of the site that has no address yet
	Outside = "outside" // the rest of the world: 203.0.113.1 and a few other addresses
)

// kind is what makes a machine the gateway or the keeper.
type kind struct{ name, address, networks string }

var (
	gateway = kind{"example-gateway", "192.0.2.1", `
link uplink outside uplink
ip address add 203.0.113.37/24 dev uplink
ip route add default via 203.0.113.1
at outside ip address add 203.0.113.1/24 dev uplink
for a in 198.51.100.7 10.0.0.0 172.16.0.0 192.168.0.0 100.64.0.0; do
	at outside ip address add $a/32 dev lo
done
`}
	// The rest of the world is behind a gateway, which has no other machine here.
	keeper = kind{"example-keeper", "192.0.2.12", `
ip route add default via 192.0.2.1
at host ip link add outside up master bridge type veth peer name card netns outside
at outside ip link set card up
at outside ip address add 192.0.2.1/24 dev card
at outside ip address add 203.0.113.1/32 dev lo
`}
)

// networks takes the address of the machine.
const networks = `
at() { nsenter --net=/run/netns/"$1" "${@:2}"; }
link() { # name, network, its name there
	ip link add "$1" type veth peer name "$3" netns "$2"
	ip link set "$1" up
	at "$2" ip link set "$3" up
}
for n in host behind outside; do
	ip netns add $n
	at $n ip link set lo up
done
link machines host machine
ip address add %s/24 dev machines

at host ip link add bridge up type bridge
at host ip link set machine master bridge
at host ip address add 192.0.2.2/24 dev bridge
at host ip link add behind up master bridge type veth peer name card netns behind
at behind ip link set card up
`

// doors let the test in to the machine's ssh, and to the power control, as if it came from
// the site's host.
const doors = `
door() { systemd-run --quiet --unit="door-$1" --socket-property=ListenStream="/door/$1" nsenter --net=/run/netns/host /usr/lib/systemd/systemd-socket-proxyd "$2"; }
door ssh %s:22
door power 192.0.2.2:8623
`

// Gateway starts the machine with the addresses 192.0.2.1 and 203.0.113.37. It goes when
// the test ends. Without podman the test is skipped, but not in CI.
//
// The keys are the one that it lets in, and its own. Without them, it gets new ones.
func Gateway(t *testing.T, keys ...secrets.SSHKey) *Machine {
	t.Helper()
	return start(t, gateway, keys)
}

// Keeper starts the machine with the address 192.0.2.12, in the same way.
func Keeper(t *testing.T, keys ...secrets.SSHKey) *Machine {
	t.Helper()
	return start(t, keeper, keys)
}

func start(t *testing.T, k kind, keys []secrets.SSHKey) *Machine {
	t.Helper()
	image := build(t)
	if len(keys) == 0 {
		keys = []secrets.SSHKey{newKey(t), newKey(t)}
	}
	login, host := keys[0], keys[1]
	wait(t)
	dir := t.TempDir()
	all := filepath.Dir(dir) // what the test keeps in such folders has the same path in the machine
	// The time limit is for a test that was killed.
	id, err := podman(t.Context(), "", "run", "--detach", "--rm", "--timeout=900", "--privileged", "--systemd=always", "--network=none", "--volume="+dir+":/door", "--volume="+all+":"+all, image)
	if err != nil {
		t.Fatal(err)
	}
	m := &Machine{id: strings.TrimSpace(id)}
	t.Cleanup(func() {
		if _, err := podman(context.Background(), "", "rm", "--force", "--time=0", m.id); err != nil {
			t.Error(err)
		}
	})
	setup := fmt.Sprintf(networks, k.address) + k.networks + `
cat >/etc/ssh/ssh_host_ed25519_key
chmod 600 /etc/ssh/ssh_host_ed25519_key
groupadd --system admin # as in Ubuntu's image for servers
useradd --create-home --shell /bin/bash nautikon
echo 'nautikon ALL=(ALL) NOPASSWD:ALL' >/etc/sudoers.d/nautikon
install -d -o nautikon /home/nautikon/.ssh
echo '` + login.Public + `' >/home/nautikon/.ssh/authorized_keys
mount -t tmpfs data /srv
timeout 60 bash -c 'until busctl status >/dev/null 2>&1; do sleep 0.1; done' ||
	{ echo "systemd doesn't start. Perhaps this user has too many inotify instances: see fs.inotify.max_user_instances"; exit 1; }
systemctl --quiet is-system-running --wait || true
systemctl restart ssh` + fmt.Sprintf(doors, k.address)
	if _, err := podman(t.Context(), host.Private, "exec", "--interactive", m.id, "bash", "-euc", setup); err != nil {
		t.Fatal(err)
	}
	m.Machine = remote.Machine{
		Name: k.name, Address: forward(t, local, "unix", filepath.Join(dir, "ssh")), User: "nautikon", Login: login, HostKey: host.PublicKey(),
	}
	m.Power = forward(t, local, "unix", filepath.Join(dir, "power"))
	return m
}

// atOnce is how many machines may run at the same time, for all tests on this computer.
// systemd needs 8 inotify instances for each, and Linux gives a user only 128.
const atOnce = 6

// wait waits until there is room for one more machine, and keeps it until the test ends.
func wait(t *testing.T) {
	t.Helper()
	for i := 0; ; i++ {
		// An address that no file stands for. It is free again when its program ends.
		place, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", fmt.Sprintf("@nautikon-test-%d", i%atOnce))
		if err == nil {
			t.Cleanup(func() {
				if err := place.Close(); err != nil {
					t.Error(err)
				}
			})
			return
		}
		if !errors.Is(err, syscall.EADDRINUSE) {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Program builds nautikon as a release has it, and returns the path.
func Program(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nautikon")
	err := run.Run(t.Context(), run.Cmd{Args: []string{"go", "build", "-o", path, "github.com/jwillson/nautikon/cmd/nautikon"}, Env: []string{"CGO_ENABLED=0"}})
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// In runs a script in one of the networks and returns what it prints, together with
// its complaints.
func (m *Machine) In(ctx context.Context, network, script string) (string, error) {
	args := []string{"exec", m.id}
	if network != Itself {
		args = append(args, "nsenter", "--net=/run/netns/"+network)
	}
	return podman(ctx, "", append(args, "bash", "-euo", "pipefail", "-c", script)...)
}

// Door returns an address of this computer that leads to the machine's ssh, for somebody who
// can't reach 127.0.0.1.
func (m *Machine) Door(t *testing.T, on netip.Addr) netip.AddrPort {
	t.Helper()
	return forward(t, netip.AddrPortFrom(on, 0), "tcp", m.Address.String())
}

// OnHost is a run.Func that runs a program on the site's host, as root.
func (m *Machine) OnHost(ctx context.Context, c run.Cmd) error {
	args := []string{"podman", "exec", "--interactive"}
	for _, variable := range c.Env {
		args = append(args, "--env="+variable)
	}
	c.Args, c.Env = slices.Concat(args, []string{m.id, "nsenter", "--net=/run/netns/host"}, c.Args), nil
	return run.Run(ctx, c)
}

var local = netip.MustParseAddrPort("127.0.0.1:0")

// forward returns an address that leads somewhere else.
func forward(t *testing.T, on netip.AddrPort, network, to string) netip.AddrPort {
	t.Helper()
	listener, err := net.Listen("tcp", on.String())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			machine, err := net.Dial(network, to)
			if err != nil {
				t.Error(err)
				return
			}
			// Either side can end the connection, and then both ends close.
			pass := func(to, from net.Conn) {
				_, _ = io.Copy(to, from) //nolint:errcheck // see above
				_ = to.Close()           //nolint:errcheck // see above
			}
			wg.Go(func() { pass(machine, conn) })
			wg.Go(func() { pass(conn, machine) })
		}
	})
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
		wg.Wait()
	})
	return netip.MustParseAddrPort(listener.Addr().String())
}

// build returns the name of the image. Podman keeps it for the next time.
func build(t *testing.T) string {
	t.Helper()
	if !run.Find("podman") {
		if os.Getenv("CI") != "" {
			t.Fatal("podman is missing")
		}
		t.Skip("only with podman")
	}
	name := fmt.Sprintf("localhost/nautikon-test:%.6x", sha256.Sum256([]byte(containerfile)))
	if _, err := podman(t.Context(), "", "image", "exists", name); err != nil {
		if _, err := podman(t.Context(), containerfile, "build", "--quiet", "--tag="+name, "-"); err != nil {
			t.Fatal(err)
		}
	}
	return name
}

func podman(ctx context.Context, input string, args ...string) (string, error) {
	var out strings.Builder
	err := run.Run(ctx, run.Cmd{Args: append([]string{"podman"}, args...), Stdin: strings.NewReader(input), Stdout: &out, Stderr: &out})
	if err != nil {
		err = errors.Join(err, errors.New(out.String()))
	}
	return out.String(), err
}

func newKey(t *testing.T) secrets.SSHKey {
	t.Helper()
	_, secret, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewSignerFromKey(secret)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(secret, "")
	if err != nil {
		t.Fatal(err)
	}
	return secrets.SSHKey{Signer: key, Private: string(pem.EncodeToMemory(block)), Public: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key.PublicKey())))}
}
