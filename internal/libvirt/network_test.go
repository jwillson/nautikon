package libvirt_test

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/libvirt"
	"github.com/jwillson/nautikon/internal/libvirt/virttest"
	"github.com/jwillson/nautikon/internal/run"
)

func networks(t *testing.T, h libvirt.Host) []libvirt.Network {
	t.Helper()
	got, err := h.Networks(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// virsh lists them by their UUIDs, which libvirt makes.
	slices.SortFunc(got, func(a, b libvirt.Network) int { return strings.Compare(a.Name, b.Name) })
	return got
}

// Only one of these leaves everything to another machine.
func TestNetworks(t *testing.T) {
	const host = `<ip address='192.0.2.2' prefix='24'/>`
	h := libvirt.Host{Run: virttest.New(t,
		`<network><name>a</name><bridge name='virbr0'/><dns enable='no'/>`+host+`</network>`,
		`<network><name>b</name><bridge name='virbr1'/><dns enable='no'/><ip address='192.0.2.2' netmask='255.255.255.0'><dhcp><range start='192.0.2.3' end='192.0.2.9'/></dhcp></ip></network>`,
		`<network><name>c</name><bridge name='virbr2'/>`+host+`</network>`,
		`<network><name>d</name><bridge name='virbr3'/><dns enable='no'/><forward mode='nat'/>`+host+`</network>`,
		`<network><name>e</name><forward mode='bridge'/><bridge name='br0'/></network>`,
		`<network><name>f</name><bridge name='virbr4'/><dns enable='no'/><ip family='ipv6' address='2001:db8::1' prefix='64'/></network>`,
	).Run}
	prefix := netip.MustParsePrefix("192.0.2.2/24")
	want := []libvirt.Network{
		{Name: "a", Running: true, Host: prefix, Bare: true},
		{Name: "b", Running: true, Host: prefix},
		{Name: "c", Running: true, Host: prefix},
		{Name: "d", Running: true, Host: prefix},
		{Name: "e", Running: true},
		{Name: "f", Running: true, Bare: true},
	}
	if got := networks(t, h); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestANetworkThatCannotBeReadIsNotLeftOut(t *testing.T) {
	virsh := virttest.New(t, `<network><name>net</name></network>`)
	h := libvirt.Host{Run: func(ctx context.Context, c run.Cmd) error {
		if slices.Contains(c.Args, "net-dumpxml") {
			return errors.New("not today")
		}
		return virsh.Run(ctx, c)
	}}
	if got, err := h.Networks(t.Context()); err == nil {
		t.Errorf("got %+v and no error", got)
	}
}

func TestCreateNetwork(t *testing.T) {
	virsh := virttest.New(t)
	h := libvirt.Host{Run: virsh.Run}
	prefix := netip.MustParsePrefix("192.0.2.2/24")
	if err := h.CreateNetwork(t.Context(), "a & b", prefix); err != nil {
		t.Fatal(err)
	}
	want := []libvirt.Network{{Name: "a & b", Running: true, Autostart: true, Host: prefix, Bare: true}}
	if got := networks(t, h); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if call := virsh.Calls[0]; !strings.Contains(call, "net-define") || !strings.Contains(call, "--validate") {
		t.Errorf("virsh got %q", call)
	}
	virsh.Ask(t, "net-autostart", "--disable", "a & b")
	want[0].Autostart = false
	if got := networks(t, h); !reflect.DeepEqual(got, want) {
		t.Errorf("after somebody changed it: got  %+v\nwant %+v", got, want)
	}
	if err := h.AutostartNetwork(t.Context(), "a & b"); err != nil || !networks(t, h)[0].Autostart {
		t.Errorf("the network is gone after the host restarts, %v", err)
	}
}

// libvirt notices only at the start that the addresses are taken.
func TestANetworkThatCannotStartIsNotLeftBehind(t *testing.T) {
	virsh := virttest.New(t)
	ctx, cancel := context.WithCancel(t.Context())
	h := libvirt.Host{Run: func(ctx context.Context, c run.Cmd) error {
		if slices.Contains(c.Args, "net-start") {
			cancel() // as if someone pressed Ctrl-C at the same moment
			return errors.New("Network is already in use by interface eth0")
		}
		return virsh.Run(ctx, c)
	}}
	err := h.CreateNetwork(ctx, "net", netip.MustParsePrefix("192.0.2.2/24"))
	if err == nil || !strings.Contains(err.Error(), "eth0") {
		t.Errorf("error %v, want libvirt's", err)
	}
	if got := networks(t, h); len(got) != 0 {
		t.Errorf("there is still %+v", got)
	}
}

func TestStartNetwork(t *testing.T) {
	virsh := virttest.New(t, `<network><name>net</name><bridge name='virbr0'/><ip address='192.0.2.1' prefix='24'/></network>`)
	h := libvirt.Host{Run: virsh.Run}
	virsh.Ask(t, "net-destroy", "net")
	if networks(t, h)[0].Running {
		t.Error("the network runs, although it was stopped")
	}
	if err := h.StartNetwork(t.Context(), "net"); err != nil {
		t.Fatal(err)
	}
	if !networks(t, h)[0].Running {
		t.Error("the network doesn't run")
	}
}
