package gateway_test

import (
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jwillson/nautikon/internal/gateway"
	"github.com/jwillson/nautikon/internal/remote/remotetest"
	"github.com/jwillson/nautikon/internal/site"
)

// example returns the example site with some changes, given as pairs of old and new.
func example(t *testing.T, changes ...string) *site.Site {
	t.Helper()
	text := string(site.Example)
	for i := 0; i < len(changes); i += 2 {
		if strings.Count(text, changes[i]) != 1 {
			t.Fatalf("%q is not in the example once", changes[i])
		}
		text = strings.Replace(text, changes[i], changes[i+1], 1)
	}
	path := filepath.Join(t.TempDir(), "site.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := site.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func program(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(remotetest.Program(t))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// world is a gateway with its networks.
type world struct {
	*testing.T
	*remotetest.Machine
}

// in runs a script in a network, and it has to succeed.
func (w world) in(network, script string) string {
	w.Helper()
	out, err := w.In(w.Context(), network, script)
	if err != nil {
		w.Errorf("%s: %s\n%v", network, script, err)
	}
	return strings.TrimSpace(out)
}

// fails runs a script that has to fail with these words.
func (w world) fails(network, script, want string) {
	w.Helper()
	if out, err := w.In(w.Context(), network, script); err == nil || !strings.Contains(out, want) {
		w.Errorf("%s: %s\ngot %q, %v, want %q", network, script, out, err, want)
	}
}

// setUp makes what is missing of a gateway, or only of some of its services, and says
// what that was.
func (w world) setUp(g gateway.Gateway, only ...string) (made []string) {
	w.Helper()
	for _, s := range g.Services() {
		if len(only) > 0 && !slices.Contains(only, s.Name) {
			continue
		}
		missing, err := s.Missing(w.Context(), w.Machine.Machine)
		if err != nil {
			w.Fatal(s.Name, err)
		}
		if missing == "" {
			continue
		}
		made = append(made, s.Name)
		if err := s.Make(w.Context(), w.Machine.Machine); err != nil {
			w.Fatal(s.Name, err)
		}
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			if missing, err = s.Missing(w.Context(), w.Machine.Machine); err != nil {
				w.Fatal(s.Name, err)
			}
			if missing == "" {
				break
			}
			if time.Now().After(end) {
				w.Fatal(s.Name, missing)
			}
		}
	}
	return made
}

// reach says which web addresses answer in a network.
func (w world) reach(network string, addresses ...string) []string {
	w.Helper()
	script := ""
	for _, a := range addresses {
		script += fmt.Sprintf("{ curl --silent --output /dev/null --max-time 2 http://%s/ && echo %[1]s; } &\n", a)
	}
	got := strings.Fields(w.in(network, script+"wait"))
	slices.SortFunc(got, func(a, b string) int { return slices.Index(addresses, a) - slices.Index(addresses, b) })
	return got
}

func (w world) want(what string, got []string, want ...string) {
	w.Helper()
	if !slices.Equal(got, want) {
		w.Errorf("%s: got %q, want %q", what, got, want)
	}
}

// populate gives the machine behind the gateway its addresses, and everybody a web
// server at each address that somebody might want to reach.
func (w world) populate() {
	w.Helper()
	w.in(remotetest.Gateway, `mkdir -p /srv/images && echo image >/srv/images/node
serve() { systemd-run --quiet --property=Restart=always nsenter --net=/run/netns/"$1" /usr/local/bin/nautikon serve images /srv/images --listen :80; }
serve outside; serve behind; serve host`)
	w.in(remotetest.Behind, "for a in 65 70 71; do ip address add 192.0.2.$a/24 dev card; done")
	w.in(remotetest.Behind, "ip route add default via 192.0.2.1")
}

// start starts a machine, and returns what it has to do as the gateway of the example.
func start(t *testing.T) (world, gateway.Gateway) {
	t.Helper()
	if testing.Short() {
		t.Skip("it starts a container")
	}
	t.Parallel()
	w := world{t, remotetest.Start(t)}
	s := example(t, "gateway: 203.0.113.37}", "gateway: 203.0.113.37, allow: [172.16.0.0/24]}")

	// The writer's key is the admin's, and the reader's is a cluster's.
	keys := strings.Split(w.in(remotetest.Gateway, `
mkdir /keys
for k in writer reader stranger; do ssh-keygen -q -t ed25519 -N '' -C $k -f /keys/$k; cat /keys/$k.pub; done`), "\n")
	s.Admin.SSHKeys = keys[:1]
	g := gateway.Gateway{Site: s, DNS: []netip.Addr{netip.MustParseAddr("203.0.113.1")}, Readers: keys[1:2], Program: program(t)}

	// The DNS of the rest of the world.
	w.in(remotetest.Outside, `systemd-run --quiet nsenter --net=/run/netns/outside /opt/outside/usr/sbin/dnsmasq --keep-in-foreground --conf-file=/dev/null \
  --no-resolv --no-hosts --pid-file --interface=uplink --bind-interfaces --address=/example.com/198.51.100.7 --log-queries --log-facility=/var/log/outside-dns`)

	// cloud-init writes this on a real machine.
	w.in(remotetest.Gateway, "echo 127.0.1.1 example-gateway.k8s.example.org example-gateway >>/etc/hosts")

	return w, g
}

func TestGateway(t *testing.T) {
	w, g := start(t)
	s := g.Site
	all := []string{"access", "firewall", "dhcp and dns", "time", "git", "images"}
	w.want("made at first", w.setUp(g), all...)
	w.want("made again", w.setUp(g))

	w.populate()
	// heard returns what arrives at an address in a network while a script sends it.
	heard := func(w world, network, address, from, script string) string {
		w.in(remotetest.Gateway, "systemd-run --quiet --unit=listener-"+network+" nsenter --net=/run/netns/"+network+" bash -c 'nc -u -l "+address+" 9999 >/tmp/heard'")
		w.in(from, script)
		return w.in(remotetest.Gateway, "cat /tmp/heard; systemctl stop listener-"+network)
	}

	t.Run("the way out", func(t *testing.T) {
		w := world{t, w.Machine}
		// Nobody outside knows the way to the machines' network.
		w.want("a machine reaches", w.reach(remotetest.Behind, "198.51.100.7", "203.0.113.1", "10.0.0.0", "172.16.0.0", "192.168.0.0", "100.64.0.0"), "198.51.100.7", "172.16.0.0")
		// Nobody waits for an answer that never comes.
		w.fails(remotetest.Behind, "timeout 1 curl --silent --show-error http://10.0.0.0/", "Could not connect")
		// A machine could pretend to be somebody outside.
		if got := heard(w, remotetest.Outside, "198.51.100.7", remotetest.Behind, `ip address add 203.0.113.99/32 dev lo
for from in 203.0.113.99 192.0.2.70; do echo "from $from" | nc -u -w 1 -s $from 198.51.100.7 9999; done
ip address del 203.0.113.99/32 dev lo`); got != "from 192.0.2.70" {
			t.Errorf("the outside heard %q", got)
		}
	})

	t.Run("the way in", func(t *testing.T) {
		w := world{t, w.Machine}
		w.in(remotetest.Outside, "ip route add 192.0.2.0/24 via 203.0.113.37")
		// What the platform serves, and neither its machines nor the gateway.
		w.want("outside reaches", w.reach(remotetest.Outside, "192.0.2.70", "192.0.2.71", "192.0.2.65", "192.0.2.2", "192.0.2.1:8088", "203.0.113.37:8088", "192.0.2.1:22", "203.0.113.37:22"), "192.0.2.70", "192.0.2.71")
		// Somebody outside could pretend to be a machine.
		if got := heard(w, remotetest.Behind, "192.0.2.70", remotetest.Outside, `ip address add 192.0.2.77/32 dev lo
for from in 192.0.2.77 203.0.113.1; do echo "from $from" | nc -u -w 1 -s $from 192.0.2.70 9999; done
ip address del 192.0.2.77/32 dev lo`); got != "from 203.0.113.1" {
			t.Errorf("a machine heard %q", got)
		}
	})

	t.Run("dns", func(t *testing.T) {
		t.Parallel()
		w := world{t, w.Machine}
		ask := func(network, server string, names map[string]string) {
			script, asked := "", slices.Sorted(maps.Keys(names))
			for _, name := range asked {
				script += "dig +time=2 +tries=1 +noall +answer +comments @" + server + " " + name + "; echo NEXT\n"
			}
			answers := strings.Split(w.in(network, script), "NEXT")
			for i, name := range asked {
				if !strings.Contains(answers[i], names[name]) || strings.Contains(answers[i], "127.0.") {
					t.Errorf("in %s, %s: got %s, want %s", network, name, answers[i], names[name])
				}
			}
		}
		ask(remotetest.Behind, "192.0.2.1", map[string]string{
			"example-gateway.k8s.example.org":      "192.0.2.1",
			"example-keeper.k8s.example.org":       "192.0.2.12",
			"storage-object-0.k8s.example.org":     "192.0.2.90",
			"s3.storage.k8s.example.org":           "192.0.2.89",
			"boot.management.k8s.example.org":      "192.0.2.45",
			"slurm-login.platform.k8s.example.org": "192.0.2.71",
			"ondemand.platform.k8s.example.org":    "192.0.2.70",
			"www.example.com":                      "198.51.100.7",
			"-x 192.0.2.90":                        "storage-object-0.k8s.example.org.",
			// Names that nobody has.
			"storage-object-9.k8s.example.org": "NXDOMAIN",
			"other.storage.k8s.example.org":    "NXDOMAIN",
			"-x 10.0.0.0":                      "NXDOMAIN",
			"storage-object-0":                 "NXDOMAIN",
		})
		// A new address of a machine is known everywhere after a minute.
		if got := w.in(remotetest.Behind, "dig +noall +answer @192.0.2.1 example-keeper.k8s.example.org | awk '{print $2}'"); got != "60" {
			t.Errorf("a name lives for %s seconds", got)
		}
		if got := w.in(remotetest.Gateway, "grep -c example.org /var/log/outside-dns || true; grep -c example.com /var/log/outside-dns"); !strings.HasPrefix(got, "0\n") {
			t.Errorf("the outside was asked about the site's own names: %s", got)
		}
		// The site's DNS hands the zone over, and gets answers about nothing else.
		ask(remotetest.Outside, "203.0.113.37", map[string]string{
			"ondemand.platform.k8s.example.org":    "192.0.2.70",
			"slurm-login.platform.k8s.example.org": "192.0.2.71",
			"storage-object-0.k8s.example.org":     "192.0.2.90",
			"ns.k8s.example.org":                   "203.0.113.37",
			"k8s.example.org NS":                   "ns.k8s.example.org.",
			"storage-object-9.k8s.example.org":     "NXDOMAIN",
			"www.example.com":                      "REFUSED",
		})
	})

	t.Run("dhcp", func(t *testing.T) {
		t.Parallel()
		w := world{t, w.Machine}
		w.in(remotetest.Gateway, "nsenter --net=/run/netns/host ip link add new up master bridge type veth peer name new netns behind")
		got := w.in(remotetest.Behind, `ip link set new up
dhcpcd --ipv4only --test --timeout 10 new || true # it can crash when it ends
dhcpcd --ipv4only --oneshot --hostname=intruder --noarp --nohook=resolv.conf --timeout 15 new >/dev/null 2>&1
ip address show new | grep -o 'inet [0-9.]*'
ip link del new
echo "the intruder has [$(dig +short @192.0.2.1 intruder)]"`)
		for _, want := range []string{"ip_address='192.0.2.1", "subnet_cidr='24'", "routers='192.0.2.1'", "domain_name_servers='192.0.2.1'", "ntp_servers='192.0.2.1'", "dhcp_lease_time='3600'", "inet 192.0.2.1", "the intruder has []"} {
			if !strings.Contains(got, want) {
				t.Errorf("there is no %s in\n%s", want, got)
			}
		}
	})

	t.Run("time", func(t *testing.T) {
		t.Parallel()
		w := world{t, w.Machine}
		w.in(remotetest.Behind, "chronyd -Q -t 10 'server 192.0.2.1 iburst'")
		w.fails(remotetest.Outside, "chronyd -Q -t 3 'server 203.0.113.37 iburst'", "Timeout reached")
	})

	t.Run("git", func(t *testing.T) {
		t.Parallel()
		w := world{t, w.Machine}
		as := func(key, script string) string {
			return "export GIT_SSH_COMMAND='ssh -i /keys/" + key + " -o IdentitiesOnly=yes -o BatchMode=yes -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=/tmp/known'\n" +
				"export GIT_AUTHOR_NAME=x GIT_AUTHOR_EMAIL=x GIT_COMMITTER_NAME=x GIT_COMMITTER_EMAIL=x\n" + script
		}
		url := s.URL("git")
		w.in(remotetest.Behind, as("writer", "git clone --quiet "+url+" /tmp/w && cd /tmp/w && git commit --quiet --allow-empty -m one && git push --quiet origin main"))
		if got := w.in(remotetest.Behind, as("reader", "git clone --quiet "+url+" /tmp/r && git -C /tmp/r log --format=%s origin/main")); got != "one" {
			t.Errorf("a reader gets %q", got)
		}
		w.fails(remotetest.Behind, as("reader", "cd /tmp/r && git commit --quiet --allow-empty -m two && git push origin main"), "fatal")
		w.fails(remotetest.Behind, as("stranger", "git ls-remote "+url), "Permission denied")
		// History stays.
		w.fails(remotetest.Behind, as("writer", "cd /tmp/w && git commit --quiet --amend --allow-empty -m other && git push --force origin main"), "non-fast-forward")
		w.fails(remotetest.Behind, as("writer", "cd /tmp/w && git push origin :main"), "deletion prohibited")
		// A commit without a date, which git itself never makes.
		w.fails(remotetest.Behind, as("writer", `cd /tmp/w
bad=$(printf 'tree %s\nauthor x <x> 0 +0000\ncommitter x\n\nbad\n' "$(git rev-parse 'origin/main^{tree}')" | git hash-object -t commit -w --stdin --literally)
git push origin "$bad:refs/heads/bad"`), "fsck error")
		// What a push leaves when the power goes. git would refuse every other push because of it.
		if got := w.in(remotetest.Gateway, `cd /srv/git/gitops.git; mkdir refs/heads/a; touch HEAD.lock objects/maintenance.lock refs/heads/main.lock refs/heads/a/b.lock
systemd-tmpfiles --boot --remove --prefix=/srv/git # as at each start
find . -name '*.lock'`); got != "" {
			t.Errorf("there is still %q", got)
		}
		// It is for git, and for nothing else.
		for _, key := range []string{"writer", "reader"} {
			w.fails(remotetest.Behind, as(key, "$GIT_SSH_COMMAND git@192.0.2.1 id"), "")
			w.fails(remotetest.Behind, as(key, "$GIT_SSH_COMMAND -o ExitOnForwardFailure=yes -W 192.0.2.12:22 git@192.0.2.1"), "administratively prohibited")
		}
		if got := w.in(remotetest.Gateway, "git -C /srv/git/gitops.git -c safe.directory='*' log --format=%s main"); got != "one" {
			t.Errorf("the repository has %q", got)
		}
	})

	t.Run("images", func(t *testing.T) {
		t.Parallel()
		w := world{t, w.Machine}
		if got := w.in(remotetest.Behind, "curl --silent --fail "+s.URL("images")+"/node"); got != "image" {
			t.Errorf("got %q", got)
		}
	})

	t.Run("the admin", func(t *testing.T) {
		t.Parallel()
		w := world{t, w.Machine}
		const ssh = "ssh -i /keys/%s -o IdentitiesOnly=yes -o BatchMode=yes -o LogLevel=ERROR -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null admin@192.0.2.1 sudo -n id -u"
		if got := w.in(remotetest.Host, fmt.Sprintf(ssh, "writer")); got != "0" {
			t.Errorf("got %q", got)
		}
		w.fails(remotetest.Host, fmt.Sprintf(ssh, "reader"), "Permission denied")
	})
}

func TestChangesOfTheGateway(t *testing.T) {
	w, g := start(t)
	w.setUp(g)
	w.populate()
	t.Run("only what changed starts again", func(t *testing.T) {
		w := world{t, w.Machine}
		const since = "systemctl show -P ActiveEnterTimestampMonotonic nautikon-dnsmasq chrony nautikon-images"
		before := strings.Fields(w.in(remotetest.Gateway, since))
		changed := g
		changed.DNS = append(changed.DNS, netip.MustParseAddr("203.0.113.9"))
		w.want("made", w.setUp(changed), "dhcp and dns")
		after := strings.Fields(w.in(remotetest.Gateway, since))
		if len(before) != 3 || len(after) != 3 || before[0] == after[0] || before[1] != after[1] || before[2] != after[2] {
			t.Errorf("started at %v, and then at %v", before, after)
		}
	})

	t.Run("what somebody broke", func(t *testing.T) {
		w := world{t, w.Machine}
		w.setUp(g)
		for _, test := range []struct{ broken, service string }{
			{"nft flush ruleset", "firewall"},
			{"sysctl -q net.ipv4.ip_forward=0", "firewall"},
			{"systemctl stop nautikon-dnsmasq", "dhcp and dns"},
			{"systemctl stop chrony", "time"},
			{"systemctl stop nautikon-images", "images"},
			{"rm -r /srv/git/gitops.git; mkdir /srv/git/new", "git"}, // and a run was killed while it made one
			{"userdel --remove admin", "access"},
		} {
			w.in(remotetest.Gateway, test.broken)
			made := w.setUp(g, test.service)
			w.want("made after "+test.broken, made, test.service)
		}
		w.want("made in the end", w.setUp(g))
		if got := w.in(remotetest.Gateway, "ls /srv/git"); got != "gitops.git" {
			t.Errorf("there is %q", got)
		}
		w.want("a machine still reaches", w.reach(remotetest.Behind, "198.51.100.7", "10.0.0.0"), "198.51.100.7")
	})
}

// nautikon says so, and doesn't throw away what could be somebody's work.
func TestABrokenRepository(t *testing.T) {
	w, g := start(t)
	w.setUp(g)
	w.in(remotetest.Gateway, "truncate --size=0 /srv/git/gitops.git/HEAD")
	for _, s := range g.Services() {
		if s.Name != "git" {
			continue
		}
		if err := s.Make(t.Context(), w.Machine.Machine); err != nil {
			t.Fatal(err)
		}
		missing, err := s.Missing(t.Context(), w.Machine.Machine)
		if err != nil || !strings.Contains(missing, "not a git repository: '/srv/git/gitops.git'") {
			t.Errorf("got %q, %v", missing, err)
		}
	}
	if got := w.in(remotetest.Gateway, "ls /srv/git/gitops.git"); !strings.Contains(got, "objects") {
		t.Errorf("there is only %q", got)
	}
}

// A site can have some of it already.
func TestASiteWithARouterAndDNS(t *testing.T) {
	if testing.Short() {
		t.Skip("it starts a container")
	}
	t.Parallel()
	w := world{t, remotetest.Start(t)}
	s := example(t, "  # What the site has already", "  existing: {router: 192.0.2.3, dns: 192.0.2.4, time: 192.0.2.5, git: 'ssh://git@git.example.org/a'}\n  # What the site has already")
	g := gateway.Gateway{Site: s, DNS: []netip.Addr{netip.MustParseAddr("203.0.113.1")}, Program: program(t)}
	w.want("made", w.setUp(g), "access", "firewall", "dhcp and dns", "time", "images")

	got := w.in(remotetest.Behind, "dhcpcd --ipv4only --test --timeout 10 card || true") // it can crash when it ends
	for _, want := range []string{"routers='192.0.2.3'", "domain_name_servers='192.0.2.4'", "ntp_servers='192.0.2.5'"} {
		if !strings.Contains(got, want) {
			t.Errorf("there is no %s in\n%s", want, got)
		}
	}
	w.in(remotetest.Behind, "ip address add 192.0.2.65/24 dev card; ip route add default via 192.0.2.1")
	w.fails(remotetest.Behind, "dig +time=1 +tries=1 @192.0.2.1 example-gateway.k8s.example.org", "")
	w.fails(remotetest.Behind, "chronyd -Q -t 3 'server 192.0.2.1 iburst'", "Timeout reached")
	w.fails(remotetest.Behind, "ping -c 1 -W 1 198.51.100.7", "100% packet loss")
	if got := w.in(remotetest.Gateway, "chronyc -n sources"); !strings.Contains(got, "192.0.2.5") {
		t.Errorf("the gateway's own time comes from\n%s", got)
	}
	w.in(remotetest.Gateway, "! id git 2>/dev/null; ! test -e /srv/git")
}

func TestAllowed(t *testing.T) {
	s := example(t, "gateway: 203.0.113.37}", "gateway: 203.0.113.37, allow: [203.0.113.0/28]}",
		"  # What the site has already", "  existing: {router: 192.0.2.2, dns: 203.0.113.53, time: 203.0.113.53, git: 'ssh://git@198.51.100.5:2222/a', images: 'http://images.example.org'}\n  # What the site has already")
	// Nobody knows the address of a name, and what is among the machines needs no way out.
	if got, want := strings.Join(gateway.Gateway{Site: s}.Allowed(), " "), "198.51.100.5 203.0.113.0/28 203.0.113.53"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}
