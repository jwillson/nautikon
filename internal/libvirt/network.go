package libvirt

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// Network is a virtual network of libvirt.
type Network struct {
	Name      string
	Running   bool
	Autostart bool         // it starts with the host
	Host      netip.Prefix // the host's IPv4 address in it, and its size; invalid if it has none
	Bare      bool         // libvirt offers nothing in it: no addresses, no names and no way out
}

// Networks returns all virtual networks of the host.
func (h Host) Networks(ctx context.Context) ([]Network, error) {
	all, err := h.virsh(ctx, nil, "net-list", "--all", "--uuid")
	if err != nil {
		return nil, err
	}
	running, err := h.virsh(ctx, nil, "net-list", "--uuid")
	if err != nil {
		return nil, err
	}
	autostart, err := h.virsh(ctx, nil, "net-list", "--all", "--autostart", "--uuid")
	if err != nil {
		return nil, err
	}
	var networks []Network
	for _, id := range strings.Fields(all) {
		text, err := h.virsh(ctx, nil, "net-dumpxml", id)
		if err != nil {
			return nil, err
		}
		var definition struct {
			Name    string    `xml:"name"`
			Forward *struct{} `xml:"forward"`
			DNS     struct {
				Enable string `xml:"enable,attr"`
			} `xml:"dns"`
			IPs []struct {
				Address netip.Addr `xml:"address,attr"`
				Bits    int        `xml:"prefix,attr"` // or a netmask
				Netmask string     `xml:"netmask,attr"`
				DHCP    *struct{}  `xml:"dhcp"`
			} `xml:"ip"`
		}
		if err := xml.Unmarshal([]byte(text), &definition); err != nil {
			return nil, fmt.Errorf("the definition of the network %s: %w", id, err)
		}
		n := Network{
			Name:      definition.Name,
			Running:   slices.Contains(strings.Fields(running), id),
			Autostart: slices.Contains(strings.Fields(autostart), id),
			Bare:      definition.Forward == nil && definition.DNS.Enable == "no",
		}
		for _, ip := range definition.IPs {
			if ip.DHCP != nil {
				n.Bare = false
			}
			if ip.Address.Is4() && !n.Host.IsValid() {
				if mask := net.ParseIP(ip.Netmask).To4(); mask != nil {
					ip.Bits, _ = net.IPMask(mask).Size()
				}
				n.Host = netip.PrefixFrom(ip.Address, ip.Bits)
			}
		}
		networks = append(networks, n)
	}
	return networks, nil
}

// CreateNetwork adds a bare network and starts it, now and whenever the host
// starts. The host gets the address.
func (h Host) CreateNetwork(ctx context.Context, name string, host netip.Prefix) error {
	text, err := render(el("network")(
		el("name")(name),
		el("dns", "enable", "no")(),
		el("ip", "address", host.Addr().String(), "prefix", strconv.Itoa(host.Bits()))(),
	))
	if err != nil {
		return err
	}
	if _, err := h.virsh(ctx, text, "net-define", "--validate", "/dev/stdin"); err != nil {
		return err
	}
	err = h.AutostartNetwork(ctx, name)
	if err == nil {
		err = h.StartNetwork(ctx, name)
	}
	if err != nil {
		// libvirt notices only now if the addresses are taken.
		_, undo := h.virsh(context.WithoutCancel(ctx), nil, "net-undefine", name)
		return errors.Join(err, undo)
	}
	return nil
}

// AutostartNetwork makes a network start with the host from now on.
func (h Host) AutostartNetwork(ctx context.Context, name string) error {
	_, err := h.virsh(ctx, nil, "net-autostart", name)
	return err
}

// StartNetwork starts a network until the host stops.
func (h Host) StartNetwork(ctx context.Context, name string) error {
	_, err := h.virsh(ctx, nil, "net-start", name)
	return err
}
