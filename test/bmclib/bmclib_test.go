// Package bmclib tries nautikon's power control with the client that Tinkerbell uses. It is a
// module of its own, so that nautikon doesn't depend on that client and all that it needs.
package bmclib

import (
	"context"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bmc-toolbox/bmclib/v2"
	"github.com/go-logr/logr"

	"github.com/jwillson/nautikon/internal/libvirt"
	"github.com/jwillson/nautikon/internal/libvirt/virttest"
	"github.com/jwillson/nautikon/internal/power"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/site"
)

const (
	id0 = "00000000-0000-4000-8000-000000000000"
	id1 = "00000000-0000-4000-8000-000000000001"
)

func TestTinkerbellSwitchesMachines(t *testing.T) {
	s, err := site.Read("../../internal/site/example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// Here the host is this computer.
	s.Network.Machines = site.Network{Prefix: netip.MustParsePrefix("127.0.0.0/8")}
	s.Host.Address = site.Address{Addr: netip.MustParseAddr("127.0.0.1")}
	folder := filepath.Join(t.TempDir(), "secrets")
	if _, err := secrets.Make(t.Context(), folder, s); err != nil {
		t.Fatal(err)
	}
	secret, err := secrets.ForPower(folder, s)
	if err != nil {
		t.Fatal(err)
	}
	machine := func(name, uuid string) string {
		return "<domain type='test'><name>" + name + "</name><uuid>" + uuid + "</uuid><memory>1</memory><os><type>hvm</type><boot dev='hd'/><boot dev='network'/></os></domain>"
	}
	virsh := virttest.New(t, machine("storage-0", id0), machine("somebody-elses", id1))

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error)
	go func() {
		ended <- power.Serve(ctx, listener, power.Config{
			Certificate: string(secret.Certificate), Password: power.Hash(secret.Password),
			From: []string{"127.0.0.1"}, Machines: map[string]string{"storage-0": id0},
		}, libvirt.Host{Run: virsh.Run}, io.Discard)
	}()
	defer func() {
		cancel()
		if err := <-ended; err != nil {
			t.Error(err)
		}
	}()

	// As rufio/internal/controller/client.go does it, in Tinkerbell 0.25.
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(secret.CA)
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	connect := func(name, password string, more ...bmclib.Option) *bmclib.Client {
		client := bmclib.NewClient("127.0.0.1", power.User, password, append(more, bmclib.WithRedfishPort(port), bmclib.WithRedfishUseBasicAuth(true),
			bmclib.WithRedfishSystemName(name), bmclib.WithLogger(logr.Discard()))...)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		client.Registry.Drivers = client.Registry.PreferDriver("gofish")
		if err := client.Open(ctx); err != nil {
			t.Fatal(err)
		}
		return client
	}

	for version, options := range map[string][]bmclib.Option{
		"0.25, which believes every certificate": nil, "later ones": {bmclib.WithSecureTLS(roots)},
	} {
		client := connect("storage-0", secret.Password, options...)
		// An installation begins with the first three, and ends with the next two.
		for i, step := range []struct {
			do         func(context.Context) (bool, error)
			want, from string // from is what it starts from, now or the next time if it is off
		}{
			{func(ctx context.Context) (bool, error) { return client.SetPowerState(ctx, "off") }, "Off", "hd"},
			{func(ctx context.Context) (bool, error) { return client.SetBootDevice(ctx, "pxe", false, true) }, "Off", "network"},
			{func(ctx context.Context) (bool, error) { return client.SetPowerState(ctx, "on") }, "On", "network"},
			{func(ctx context.Context) (bool, error) { return client.SetPowerState(ctx, "off") }, "Off", "hd"},
			{func(ctx context.Context) (bool, error) { return client.SetPowerState(ctx, "on") }, "On", "hd"},
			{func(ctx context.Context) (bool, error) { return client.SetBootDevice(ctx, "pxe", false, true) }, "On", "hd"},
			{func(ctx context.Context) (bool, error) { return client.SetPowerState(ctx, "cycle") }, "On", "network"},
			{func(ctx context.Context) (bool, error) { return client.SetPowerState(ctx, "reset") }, "On", "hd"},
		} {
			if ok, err := step.do(t.Context()); err != nil || !ok || client.GetMetadata().SuccessfulProvider != "gofish" {
				t.Errorf("Tinkerbell %s, step %d: %t, %v, by %s", version, i, ok, err, client.GetMetadata().SuccessfulProvider)
			}
			if got, err := client.GetPowerState(t.Context()); err != nil || got != step.want {
				t.Errorf("Tinkerbell %s, step %d: it is %q, %v", version, i, got, err)
			}
			if runs := strings.Contains(virsh.Ask(t, "list", "--uuid"), id0); fmt.Sprint(runs) != map[string]string{"On": "true", "Off": "false"}[step.want] {
				t.Errorf("Tinkerbell %s, step %d: whether it runs: %t", version, i, runs)
			}
			if text := virsh.Ask(t, "dumpxml", id0); strings.Index(text, "<boot dev='"+step.from+"'/>") != strings.Index(text, "<boot dev=") {
				t.Errorf("Tinkerbell %s, step %d: it doesn't start from %s:\n%s", version, i, step.from, text)
			}
		}
	}

	for name, client := range map[string]*bmclib.Client{
		"somebody else's machine": connect("somebody-elses", secret.Password), "another password": connect("storage-0", "wrong"),
	} {
		if ok, err := client.SetPowerState(t.Context(), "off"); ok || err == nil {
			t.Errorf("%s: it can be switched", name)
		}
	}
	if running := strings.Fields(virsh.Ask(t, "list", "--uuid")); len(running) != 2 {
		t.Errorf("only %q still run", running)
	}
}
