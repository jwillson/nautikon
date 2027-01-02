package machines

import (
	"maps"
	"net"
	"net/netip"
	"net/url"
	"slices"

	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/service"
	"github.com/jwillson/nautikon/internal/site"
)

// Gateway is a gateway with everything that it needs to know. Its two network cards are
// called machines and uplink.
type Gateway struct {
	*site.Site
	DNS     []netip.Addr // the servers that it asks
	Writers []string     // public ssh keys that may change the git repository, beside the admin's
	Readers []string     // those that may only read it
	Program string       // the path of nautikon itself
	Token   string       // with which the watchdog sends alerts
	CA      []byte       // who signed the keeper's certificate
}

// Services returns what the gateway does, in the order in which it learns it. The
// firewall comes before everything that it protects.
func (g Gateway) Services() []service.Service {
	file := with(g, "both", "gateway")
	all := []service.Service{access(g.Site, file), firewall(file, g.Runs("router"))}
	if g.Runs("dhcp") || g.Runs("dns") {
		all = append(all, service.Service{
			Name:     "dhcp and dns",
			Packages: []string{"dnsmasq-base"},
			Files:    []service.File{file("/etc/nautikon/dnsmasq.conf"), file("/etc/systemd/system/nautikon-dnsmasq.service")},
			Start:    "dnsmasq --test --conf-file=/etc/nautikon/dnsmasq.conf\n" + restart("nautikon-dnsmasq"),
			Check:    active("nautikon-dnsmasq"),
		})
	}
	all = append(all, clock(file))
	if g.Runs("git") {
		all = append(all, g.git(file))
	}
	if g.Runs("images") {
		all = append(all, service.Service{
			Name:  "images",
			Files: []service.File{nautikon(g.Program), file("/etc/systemd/system/nautikon-images.service")},
			Start: "mkdir -p /srv/images\n" + restart("nautikon-images"),
			Check: active("nautikon-images") + "\ncurl --silent --show-error --fail --max-time 5 --output /dev/null " + run.Quote(g.URL("images")+"/"),
		})
	}
	if g.Runs("watchdog") {
		all = append(all, guard(g.Site, file, g.Program, g.Token, g.CA))
	}
	return all
}

// git keeps the site's repository. Nobody can remove anything from its history.
func (g Gateway) git(file maker) service.Service {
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
		Files:    []service.File{{Path: "/etc/nautikon/keys/git", Data: lines(keys)}, file("/etc/tmpfiles.d/nautikon-git.conf")},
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
