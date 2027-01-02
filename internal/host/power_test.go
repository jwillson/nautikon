package host_test

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/power"
	"github.com/jwillson/nautikon/internal/remote/remotetest"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/settings"
	"github.com/jwillson/nautikon/internal/steps"
)

// controlled is a host with a systemd, on which nautikon runs the power control.
type controlled struct {
	*world
	machine *remotetest.Machine
	secret  secrets.Power
	ca      string // the path of the CA's certificate, also in the container
	program string
}

// power makes the site's secrets, and returns their folder and those of the power control.
func (w *world) power() (folder string, secret secrets.Power) {
	w.t.Helper()
	folder = filepath.Join(w.t.TempDir(), "secrets")
	if _, err := secrets.Make(w.t.Context(), folder, w.Site); err != nil {
		w.t.Fatal(err)
	}
	secret, err := secrets.ForPower(folder, w.Site)
	if err != nil {
		w.t.Fatal(err)
	}
	return folder, secret
}

func newControlled(t *testing.T) *controlled {
	t.Helper()
	if testing.Short() {
		t.Skip("it starts a container")
	}
	t.Parallel()
	w := newWorld(t)
	kept, secret := w.power()
	c := &controlled{w, remotetest.Gateway(t), secret, filepath.Join(kept, "site/management/bmc-ca.crt"), remotetest.Program(t)}
	w.Systemd = c.machine.OnHost
	return c
}

// system is what nautikon sees of the host.
func (c *controlled) system() host.System {
	system := c.System()
	system.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != "192.0.2.2:8623" {
			return nil, errors.New("nautikon calls " + address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, c.machine.Power.String())
	}
	return system
}

// build is a run of nautikon, as far as the power control goes.
func (c *controlled) build() (string, error) {
	c.t.Helper()
	h, _ := host.Examine(c.t.Context(), c.system(), c.Site)
	var out strings.Builder
	err := steps.Run(c.t.Context(), &out, []steps.Step{h.Power(c.secret, c.program)})
	return out.String(), err
}

// in runs a script in one of the networks.
func (c *controlled) in(network, script string) string {
	c.t.Helper()
	out, err := c.machine.In(c.t.Context(), network, script)
	if err != nil {
		c.t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

// ask asks for a machine as one with this address would, and returns the answer and its
// code, or why there is none.
func (c *controlled) ask(from, name string) string {
	c.t.Helper()
	login := "nautikon:" + c.secret.Password
	return c.in(remotetest.Behind, "ip address replace "+from+"/24 dev card\n"+
		"curl --silent --show-error --max-time 10 --interface "+from+" --user "+login+" --cacert "+c.ca+" --write-out ' %{http_code}' https://192.0.2.2:8623/redfish/v1/Systems/"+name+" || true")
}

func TestThePowerControl(t *testing.T) {
	c := newControlled(t)
	got, err := c.build()
	c.want(got, err, "missing  the power control: "+c.Site.Host.Images+"/power/nautikon is not there, or not as it has to be", "made     the power control")
	config, err := settings.Read[power.Config](filepath.Join(c.Site.Host.Images, "power", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	c.in(remotetest.Itself, "echo off >/run/virtual/"+config.Machines["management-0"])
	manager := "192.0.2.41"
	works := func(when string) {
		t.Helper()
		if got := c.ask(manager, "management-0"); !strings.Contains(got, `"PowerState":"Off"`) {
			t.Errorf("%s, a machine of the management cluster gets %s", when, got)
		}
		if got, err := c.build(); err != nil || got != "ok       the power control\n" {
			t.Errorf("%s, a second run says %s, %v", when, got, err)
		}
	}
	works("at first")
	if got := c.ask("192.0.2.254", "management-0"); !strings.Contains(got, `"PowerState":"Off"`) {
		t.Errorf("the temporary cluster, which installs it, gets %s", got)
	}
	if got := c.ask("192.0.2.65", "management-0"); !strings.Contains(got, "403") {
		t.Errorf("a machine of the platform gets %s", got)
	}
	if got := c.ask("192.0.2.41", "management-1"); !strings.Contains(got, "404") {
		t.Errorf("for a machine that isn't there yet, it says %s", got)
	}
	if mode := c.in(remotetest.Itself, "stat -c %a "+run.Quote(filepath.Join(c.Site.Host.Images, "power", "config.yaml"))); mode != "600" {
		t.Errorf("its settings have the mode %s, and the key of its certificate is in them", mode)
	}

	another := func() { // a new version of nautikon
		t.Helper()
		file, err := os.OpenFile(c.program, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.WriteString("x"); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	service := func(command string) func() {
		return func() {
			c.in(remotetest.Itself, "export XDG_RUNTIME_DIR=/run/user/0\nsystemctl --user "+command+" nautikon-example-power.service 2>&1")
		}
	}
	folder := filepath.Join(c.Site.Host.Images, "power")
	moves := func() {
		t.Helper()
		c.Edit("address: "+manager+",", "address: 192.0.2.48,")
		manager = "192.0.2.48"
	}
	// breaksOff is a run after some change that ends at one of the commands for systemd.
	breaksOff := func(at string, change func()) func() {
		return func() {
			t.Helper()
			change()
			c.Systemd = func(ctx context.Context, cmd run.Cmd) error {
				if slices.Contains(cmd.Args, at) {
					return context.Canceled
				}
				return c.machine.OnHost(ctx, cmd)
			}
			if got, err := c.build(); err == nil {
				t.Errorf("it doesn't break off at %s: %s", at, got)
			}
			c.Systemd = c.machine.OnHost
		}
	}
	for _, test := range []struct {
		when   string
		change func()
		want   string
	}{
		{"with a new version of nautikon", another, folder + "/nautikon is not there, or not as it has to be"},
		{"with a file that others can read", func() {
			if err := os.Chmod(filepath.Join(folder, "config.yaml"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, folder + "/config.yaml is not there, or not as it has to be"},
		{"with the service of an older version", func() {
			c.in(remotetest.Itself, "sed -i s/RestartSec=.*/RestartSec=77/ "+folder+"/nautikon-example-power.service")
			c.in(remotetest.Itself, "XDG_RUNTIME_DIR=/run/user/0 systemctl --user daemon-reload")
			service("restart")()
		}, folder + "/nautikon-example-power.service is not there, or not as it has to be"},
		{"after a run that broke off at the first command", breaksOff("enable-linger", another), "the one that runs still has other settings"},
		{"with another site file, after one that broke off before the last command", breaksOff("restart", moves), "the one that runs still has other settings"},
		{"when somebody has stopped it", service("stop"), "it doesn't answer at 192.0.2.2:8623"},
		{"when somebody has disabled it", service("disable"), "it doesn't start with the host"},
		{"when this user's services end with the login", func() { c.in(remotetest.Itself, "loginctl disable-linger 0") }, "this user's services end when the user logs out"},
	} {
		test.change()
		got, err := c.build()
		c.want(got, err, "missing  the power control: "+test.want, "made     the power control")
		works(test.when)
	}

	if got := c.ask("192.0.2.41", "management-0"); !strings.Contains(got, "403") {
		t.Errorf("an address that the site had before gets %s", got)
	}
	if got := c.in(remotetest.Itself, "XDG_RUNTIME_DIR=/run/user/0 systemctl --user show --property=RestartUSec,NeedDaemonReload nautikon-example-power.service"); !strings.Contains(got, "RestartUSec=2s") || !strings.Contains(got, "NeedDaemonReload=no") {
		t.Errorf("systemd knows it as\n%s", got)
	}

	// The rest works without nautikon.
	comesBack := func(when string) {
		t.Helper()
		for start := time.Now(); !strings.Contains(c.ask(manager, "management-0"), `"PowerState":"Off"`); time.Sleep(200 * time.Millisecond) {
			if time.Since(start) > 30*time.Second {
				t.Fatalf("%s, it doesn't come back", when)
			}
		}
	}
	away := c.program + ".away"
	if err := os.Rename(c.program, away); err != nil {
		t.Fatal(err)
	}
	c.in(remotetest.Itself, "systemctl restart user@0.service")
	comesBack("after the start of the host")
	if err := os.Rename(away, c.program); err != nil {
		t.Fatal(err)
	}
	for range 8 {
		service("restart")()
	}
	service("kill --signal=KILL")()
	comesBack("after a crash")
	// libvirt makes the machines' network later than systemd starts this user's services.
	c.in(remotetest.Host, "ip address del 192.0.2.2/24 dev bridge")
	service("restart")()
	time.Sleep(3 * time.Second)
	c.in(remotetest.Host, "ip address add 192.0.2.2/24 dev bridge")
	comesBack("when its address came late")
	// Nor does a machine stay off when somebody stops the power control in the middle of a restart.
	state := "/run/virtual/" + config.Machines["management-0"]
	login := "nautikon:" + c.secret.Password
	c.in(remotetest.Itself, "touch /run/slow; echo on >"+state)
	c.in(remotetest.Behind, "curl --silent --interface "+manager+" --user "+login+" --cacert "+c.ca+` --data '{"ResetType": "PowerCycle"}' https://192.0.2.2:8623/redfish/v1/Systems/management-0/Actions/ComputerSystem.Reset >/dev/null 2>&1 &
for i in {1..100}; do if grep -q off `+state+`; then exit; fi; sleep 0.05; done; echo 'nobody turns it off'; exit 1`)
	service("restart")()
	if got := c.in(remotetest.Itself, "cat "+state+"; rm /run/slow; echo off >"+state); got != "on" {
		t.Errorf("the machine is %s", got)
	}
	works("in the end")
}

// What nautikon can't repair, it explains.
func TestAPowerControlThatMayNot(t *testing.T) {
	c := newControlled(t)
	if got, err := c.build(); err != nil {
		t.Fatalf("%s, %v", got, err)
	}
	c.in(remotetest.Itself, "printf '#!/bin/sh\necho \"error: Permission denied\" >&2\nexit 1\n' >/usr/local/bin/virsh")
	h, _ := host.Examine(t.Context(), c.system(), c.Site)
	got, err := h.Power(c.secret, c.program).Missing(t.Context())
	if err != nil || !strings.Contains(got, "sudo systemctl restart user@0.service") {
		t.Errorf("got %s, %v", got, err)
	}

	c.Systemd = func(_ context.Context, cmd run.Cmd) error {
		if slices.Contains(cmd.Args, "enable-linger") {
			return &run.ExitError{Code: 1, Message: "loginctl: exit status 1\nCould not enable linger: Access denied"}
		}
		return &run.ExitError{Code: 1, Message: "loginctl: exit status 1"}
	}
	if got, err := c.build(); err == nil || !strings.Contains(err.Error(), "Access denied") || !strings.Contains(err.Error(), "sudo loginctl enable-linger") {
		t.Errorf("got %s, %v", got, err)
	}
}

// Somebody else can have the address, and must not get the password.
func TestAnotherPowerControl(t *testing.T) {
	w := newWorld(t)
	_, secret := w.power()
	w.Systemd = func(_ context.Context, cmd run.Cmd) error {
		if slices.Contains(cmd.Args, "show-user") {
			_, err := io.WriteString(cmd.Stdout, "yes\n")
			return err
		}
		return nil
	}
	other := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("it gets %q", r.Header.Get("Authorization"))
	}))
	other.Config.ErrorLog = log.New(io.Discard, "", 0)
	other.StartTLS()
	defer other.Close()
	system := w.System()
	system.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, other.Listener.Addr().String())
	}
	h, _ := host.Examine(t.Context(), system, w.Site)
	step := h.Power(secret, os.DevNull)
	if err := step.Make(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := step.Missing(t.Context()); err != nil || !strings.HasPrefix(got, "it doesn't answer at 192.0.2.2:8623: tls: failed to verify certificate") || !strings.Contains(got, "journalctl --user --unit nautikon-example-power.service") {
		t.Errorf("got %s, %v", got, err)
	}
}
