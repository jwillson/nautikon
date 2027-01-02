// Package gateway describes what the gateway of a site does. Its two network cards are
// called machines and uplink.
package gateway

import (
	"bytes"
	"cmp"
	"embed"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strings"
	"text/template"

	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/service"
	"github.com/jwillson/nautikon/internal/site"
)

//go:embed files
var files embed.FS

var templates = template.Must(template.New("").Funcs(template.FuncMap{"join": strings.Join}).ParseFS(files, "files/*"))

// Gateway is a gateway with everything that it needs to know.
type Gateway struct {
	*site.Site
	DNS     []netip.Addr // the servers that it asks
	Writers []string     // public ssh keys that may change the git repository, beside the admin's
	Readers []string     // those that may only read it
	Program []byte       // nautikon itself, which serves the images
}

// Services returns what the gateway does, in the order in which it learns it. The
// firewall comes before everything that it protects.
func (g Gateway) Services() []service.Service {
	all := []service.Service{g.access(), g.firewall()}
	if g.Runs("dhcp") || g.Runs("dns") {
		all = append(all, service.Service{
			Name:     "dhcp and dns",
			Packages: []string{"dnsmasq-base"},
			Files:    []service.File{g.file("/etc/nautikon/dnsmasq.conf"), g.file("/etc/systemd/system/nautikon-dnsmasq.service")},
			Start:    "dnsmasq --test --conf-file=/etc/nautikon/dnsmasq.conf\n" + restart("nautikon-dnsmasq"),
			Check:    active("nautikon-dnsmasq"),
		})
	}
	all = append(all, service.Service{
		Name:     "time",
		Packages: []string{"chrony"},
		Files:    []service.File{g.file("/etc/chrony/conf.d/nautikon.conf", "chrony.conf")},
		Start:    restart("chrony"),
		Check:    active("chrony"),
	})
	if g.Runs("git") {
		all = append(all, g.git())
	}
	if g.Runs("images") {
		all = append(all, service.Service{
			Name: "images",
			Files: []service.File{
				{Path: "/usr/local/bin/nautikon", Mode: 0o755, Data: g.Program},
				g.file("/etc/systemd/system/nautikon-images.service"),
			},
			Start: "mkdir -p /srv/images\n" + restart("nautikon-images"),
			Check: active("nautikon-images") + "\ncurl --silent --show-error --fail --max-time 5 --output /dev/null " + run.Quote(g.URL("images")+"/"),
		})
	}
	return all
}

// access lets the admin in.
func (g Gateway) access() service.Service {
	user := g.Admin.User
	return service.Service{
		Name: "access",
		Files: []service.File{
			g.file("/etc/ssh/sshd_config.d/10-nautikon.conf", "sshd.conf"),
			{Path: "/etc/nautikon/keys/" + user, Data: lines(g.Admin.SSHKeys)},
			{Path: "/etc/sudoers.d/90-nautikon", Mode: 0o440, Data: []byte(user + " ALL=(ALL) NOPASSWD:ALL\n")},
		},
		// Ubuntu's image has a group admin already, but no such user.
		Start: "id " + user + " >/dev/null 2>&1 || useradd --create-home --shell /bin/bash $(getent group " + user + " >/dev/null && echo --gid " + user + ") " + user +
			"\nsshd -t\nsystemctl reload ssh",
		Check: "id " + user + " >/dev/null",
	}
}

func (g Gateway) firewall() service.Service {
	forward := "0"
	if g.Runs("router") {
		forward = "1"
	}
	return service.Service{
		Name:     "firewall",
		Packages: []string{"nftables"},
		Files: []service.File{
			g.file("/etc/nautikon/firewall.nft"),
			g.file("/etc/systemd/system/nftables.service.d/nautikon.conf", "nftables.conf"),
			{Path: "/etc/sysctl.d/90-nautikon.conf", Data: []byte("net.ipv4.ip_forward = " + forward + "\n")},
		},
		// Loading the rules again changes them at one go. Nothing is open in between.
		Start: "nft --check --file /etc/nautikon/firewall.nft\nsysctl --quiet --load /etc/sysctl.d/90-nautikon.conf\n" +
			"systemctl daemon-reload\nsystemctl enable --quiet nftables\nsystemctl reload-or-restart nftables",
		Check: "nft list table inet nautikon >/dev/null\n" +
			`[ "$(sysctl -n net.ipv4.ip_forward)" = ` + forward + ` ] || { echo "net.ipv4.ip_forward is not ` + forward + `" >&2; exit 1; }`,
	}
}

// git keeps the site's repository. Nobody can remove anything from its history.
func (g Gateway) git() service.Service {
	const repository = "/srv/git/gitops.git"
	var keys []string
	for _, key := range slices.Concat(g.Admin.SSHKeys, g.Writers) {
		keys = append(keys, "restrict "+key)
	}
	for _, key := range g.Readers {
		keys = append(keys, `restrict,command="git-upload-pack '`+repository+`'" `+key)
	}
	return service.Service{
		Name:     "git",
		Packages: []string{"git"},
		Files:    []service.File{{Path: "/etc/nautikon/keys/git", Data: lines(keys)}, g.file("/etc/tmpfiles.d/nautikon-git.conf")},
		// The number of the user stays the same, because its files outlive the machine.
		//
		// The power can go at any time. The repository gets its name when all of it is on the
		// disk, because nautikon never makes another one in its place. What a push brings is
		// there before the branch is, and both are there before whoever pushes is told.
		Start: `id git >/dev/null 2>&1 || useradd --uid 2222 --home-dir /srv/git --shell /usr/bin/git-shell git
if ! [ -e ` + repository + ` ]; then
	mkdir -p /srv/git
	rm -rf /srv/git/new
	git init --quiet --bare --initial-branch=main /srv/git/new
	git config --file /srv/git/new/config core.fsync all
	git config --file /srv/git/new/config receive.denyNonFastForwards true
	git config --file /srv/git/new/config receive.denyDeletes true
	git config --file /srv/git/new/config receive.fsckObjects true
	printf '#!/bin/sh\nexec sync --file-system .\n' >/srv/git/new/hooks/post-receive
	chmod +x /srv/git/new/hooks/post-receive
	chown -R git:git /srv/git/new
	sync
	mv /srv/git/new ` + repository + `
fi`,
		Check: "runuser --user git -- git --git-dir=" + repository + " symbolic-ref HEAD >/dev/null",
	}
}

// Allowed returns what the machines reach outside although it is private: what the
// site file allows, and the site's own services whose address it gives.
func (g Gateway) Allowed() []string {
	var all []string
	for _, n := range g.Network.Uplink.Allow {
		all = append(all, n.String())
	}
	for _, where := range g.Site.Services.Existing {
		if address, err := url.Parse(where); err == nil && address.Host != "" {
			where = address.Hostname()
		}
		if ip, err := netip.ParseAddr(where); err == nil && !g.Network.Machines.Contains(ip) {
			all = append(all, ip.String())
		}
	}
	slices.Sort(all)
	return slices.Compact(all)
}

// Served returns the addresses at which the platform serves people.
func (g Gateway) Served() []string {
	var all []string
	for _, a := range g.Clusters.Platform.Addresses {
		all = append(all, a.String())
	}
	slices.Sort(all)
	return all
}

// Name is a name in the site's zone.
type Name struct {
	Name    string
	Address site.Address
}

// Names returns the names of all machines, and of what the clusters serve beside them.
func (g Gateway) Names() []Name {
	var all []Name
	for _, m := range g.ServiceMachines() {
		all = append(all, Name{m.Name, m.Address})
	}
	for _, c := range g.InOrder() {
		for _, m := range c.Machines {
			all = append(all, Name{m.Name, m.Address})
		}
		for _, name := range slices.Sorted(maps.Keys(c.Addresses)) {
			all = append(all, Name{name + "." + c.DisplayName(), c.Addresses[name]})
		}
	}
	return all
}

// Wildcard returns the part of the zone in which every other name is a service behind
// the platform's gateway.
func (g Gateway) Wildcard() *Name {
	platform := g.InOrder()[2]
	address, ok := platform.Addresses["gateway"]
	if !ok {
		return nil
	}
	return &Name{platform.DisplayName(), address}
}

// Netmask is the size of the machines' network, as DHCP writes it.
func (g Gateway) Netmask() string {
	return net.IP(net.CIDRMask(g.Network.Machines.Bits(), 32)).String()
}

// file returns a file from its template, which has the same name or another one.
func (g Gateway) file(to string, name ...string) service.File {
	var text bytes.Buffer
	if err := templates.ExecuteTemplate(&text, cmp.Or(strings.Join(name, ""), path.Base(to)), g); err != nil {
		panic(err) // a mistake in a template, which the tests would have found
	}
	return service.File{Path: to, Data: text.Bytes()}
}

func lines(all []string) []byte { return []byte(strings.Join(all, "\n") + "\n") }

// restart is a script that starts a service again, now and whenever the machine starts.
func restart(unit string) string {
	return "systemctl daemon-reload\nsystemctl enable --quiet " + unit + "\nsystemctl restart " + unit
}

// active is a script that fails if a service isn't running, with its last words.
func active(unit string) string {
	return "systemctl is-active --quiet " + unit + " || { journalctl --unit " + unit + " --lines 5 --no-pager --output cat >&2; echo '" + unit + " is not running' >&2; exit 1; }"
}
