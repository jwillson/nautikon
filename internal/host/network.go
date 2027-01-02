package host

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"path"
	"strconv"
	"strings"
)

// route is a network that the host reaches through one of its interfaces.
type route struct {
	to     netip.Prefix // 0.0.0.0/0 is everything else
	name   string       // of the interface
	direct bool         // the host is in this network itself
	metric int          // the lowest one wins
}

// routes reads the kernel's list, which has addresses as numbers.
func (s System) routes() []route {
	const up = 1
	var all []route
	for line := range strings.Lines(s.read("proc/net/route")) {
		f := strings.Fields(line)
		if len(f) < 8 {
			continue
		}
		to, mask := address(f[1]), address(f[7])
		flags, err := strconv.ParseUint(f[3], 16, 32)
		if !to.IsValid() || !mask.IsValid() || err != nil || flags&up == 0 {
			continue
		}
		bits := 0
		for _, b := range mask.As4() {
			for ; b != 0; b <<= 1 {
				bits++
			}
		}
		metric, err := strconv.Atoi(f[6])
		if err != nil {
			continue
		}
		all = append(all, route{netip.PrefixFrom(to, bits), f[0], f[2] == "00000000", metric})
	}
	return all
}

func address(text string) netip.Addr {
	b, err := hex.DecodeString(text)
	if err != nil || len(b) != 4 {
		return netip.Addr{}
	}
	var ip [4]byte
	binary.LittleEndian.PutUint32(ip[:], binary.BigEndian.Uint32(b))
	return netip.AddrFrom4(ip)
}

// network says whether the machines can have their network.
func (h *Host) network() error {
	machines := h.site.Network.Machines.Prefix
	for _, n := range h.networks {
		if n.Name != h.site.Name {
			continue
		}
		if n.Bare && n.Host == netip.PrefixFrom(h.site.Host.Address.Addr, machines.Bits()) {
			return nil
		}
		return fmt.Errorf("libvirt has another network called %s, and nautikon leaves it alone. Rename it, or the site", n.Name)
	}
	for _, r := range h.system.routes() {
		if r.to.Bits() > 0 && r.to.Overlaps(machines) {
			return fmt.Errorf("the machines' network, %s, overlaps with %s, which this host reaches through %s. Take another one for network.machines", machines, r.to, r.name)
		}
	}
	return nil
}

// Uplink returns the interface through which the gateway gets to the internet.
func (h *Host) Uplink() string {
	if name := h.site.Network.Uplink.Interface; name != "" {
		return name
	}
	best := route{}
	for _, r := range h.system.routes() {
		if r.to.Bits() == 0 && (best.name == "" || r.metric < best.metric) {
			best = r
		}
	}
	return best.name
}

// DNS returns the servers that the gateway asks: those in the site file, or those that
// the host itself asks.
func (h *Host) DNS() []netip.Addr {
	var servers []netip.Addr
	for _, a := range h.site.Network.Uplink.DNS {
		servers = append(servers, a.Addr)
	}
	// Where the host asks systemd-resolved, the first file only names the host itself.
	for _, name := range []string{"etc/resolv.conf", "run/systemd/resolve/resolv.conf"} {
		if len(servers) > 0 {
			break
		}
		for line := range strings.Lines(h.system.read(name)) {
			f := strings.Fields(line)
			if len(f) < 2 || f[0] != "nameserver" {
				continue
			}
			ip, err := netip.ParseAddr(f[1])
			if err == nil && ip.Is4() && !ip.IsLoopback() && ip != h.site.Host.Address.Addr {
				servers = append(servers, ip)
			}
		}
	}
	return servers
}

func (h *Host) dns() error {
	if !h.site.Services.Gateway.IsValid() || len(h.DNS()) > 0 {
		return nil
	}
	return errors.New("this host asks only itself for names, and the gateway can't do that. Name the DNS servers of the network outside in the site file, as network.uplink.dns")
}

// uplink says what is wrong with that interface.
func (h *Host) uplink() error {
	if !h.site.Services.Gateway.IsValid() || !h.site.Runs("router") {
		return nil
	}
	const field = "network.uplink.interface"
	name := h.Uplink()
	if name == "" {
		return errors.New("this host has no way to the internet itself. Name the network card or bridge that leads there in the site file, as " + field)
	}
	s, card := h.system, "sys/class/net/"+name
	switch {
	case !s.exists(card + "/type"):
		return fmt.Errorf("the host has no network interface %s. Correct %s", name, field)
	case s.exists(card + "/phy80211"):
		return fmt.Errorf("%s is a Wi-Fi card, and no virtual machine can share one. Use a cable, or name a bridge as %s", name, field)
	case s.read(card+"/type") != "1":
		return fmt.Errorf("%s is not an Ethernet interface. Name a network card or a bridge as %s", name, field)
	case s.exists(card + "/brport"):
		bridge, err := fs.ReadLink(s.Files, card+"/master")
		if err != nil {
			return err
		}
		return fmt.Errorf("%s belongs to the bridge %s, so the gateway has to use that one. Write %s: %[2]s", name, path.Base(bridge), field)
	}
	want := h.site.Network.Uplink.Network.Prefix
	if !want.IsValid() {
		return nil
	}
	var networks []string
	for _, r := range s.routes() {
		if r.name != name || !r.direct {
			continue
		}
		if r.to == want {
			return nil
		}
		networks = append(networks, r.to.String())
	}
	if len(networks) == 0 {
		return nil // the host has no address there, and doesn't need one
	}
	return fmt.Errorf("network.uplink.network is %s, and %s is in %s. Correct one of them", want, name, strings.Join(networks, ", "))
}
