package apply

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/remote"
	"github.com/jwillson/nautikon/internal/secrets"
)

// nautikon makes only what the site hasn't got already.
func TestSteps(t *testing.T) {
	const (
		gateway = "  gateway: 192.0.2.1  # router, dhcp, dns, time, git, images and watchdog, which notices when alerts stop\n"
		keeper  = "  keeper: 192.0.2.12  # unseal and alerts. Their topics start with the site's name, or with an optional alerts_prefix\n"
		itsOwn  = "router: 192.0.2.1, dhcp: 192.0.2.3, dns: 192.0.2.4, time: 192.0.2.5, git: 'ssh://git@git.example.org/a', images: 'http://images.example.org'"
		own     = "unseal: 'https://unseal.example.org', alerts: 'https://alerts.example.org'"

		network      = "the network example\n"
		itsMachine   = "the machine example-gateway\nthe start of example-gateway\naccess on example-gateway\nfirewall on example-gateway\n"
		itsServices  = "dhcp and dns on example-gateway\ntime on example-gateway\ngit on example-gateway\nimages on example-gateway\nwatchdog on example-gateway\n"
		other        = "the machine example-keeper\nthe start of example-keeper\naccess on example-keeper\nfirewall on example-keeper\ntime on example-keeper\n"
		otherUnseal  = "unseal on example-keeper\n"
		otherAlerts  = "alerts on example-keeper\n"
		otherWatches = "watchdog on example-keeper\n"
	)
	for _, test := range []struct {
		name     string
		old, new string
		want     string
	}{
		{"both", "", "", network + "Ubuntu 26.04\nOpenBao 2.7.4\nntfy 2.41.0\n" + itsMachine + itsServices + other + otherUnseal + otherAlerts},
		{"no gateway", gateway, "  existing: {" + itsOwn + "}\n", network + "Ubuntu 26.04\nOpenBao 2.7.4\nntfy 2.41.0\n" + other + otherUnseal + otherAlerts + otherWatches},
		{"no keeper", keeper, "  existing: {" + own + "}\n", network + "Ubuntu 26.04\n" + itsMachine + itsServices},
		{"only unsealing", keeper, keeper + "  existing: {alerts: 'https://alerts.example.org'}\n", network + "Ubuntu 26.04\nOpenBao 2.7.4\n" + itsMachine + itsServices + other + otherUnseal},
		{"only alerts", keeper, keeper + "  existing: {unseal: 'https://unseal.example.org'}\n", network + "Ubuntu 26.04\nntfy 2.41.0\n" + itsMachine + itsServices + other + otherAlerts},
		{"nothing", gateway + keeper, "  existing: {" + itsOwn + ", " + own + ", watchdog: 'https://watchdog.example.org'}\n", network},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := hosttest.New(t)
			if test.old != "" {
				w.Edit(test.old, test.new)
			}
			h, _ := host.Examine(t.Context(), w.System(), w.Site)
			folder := filepath.Join(t.TempDir(), "secrets")
			if _, err := secrets.Make(t.Context(), folder, w.Site); err != nil {
				t.Fatal(err)
			}
			all, err := Site{Site: w.Site, Host: h, Secrets: folder, Program: os.DevNull}.Steps()
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, s := range all {
				got += s.Name + "\n"
			}
			if got != test.want {
				t.Errorf("got\n%s\nwant\n%s", got, test.want)
			}
		})
	}
}

func TestStarted(t *testing.T) {
	for _, test := range []struct {
		name, says string // the machine
		noDisk     bool
		err        error
		missing    string
		want       string // in the error
	}{
		{name: "all is there", says: "yes\n{\n\"errors\": [], \"status\": \"done\"\n}\n"},
		{name: "without cloud-init since then", says: "yes\n{\"status\": \"disabled\"}\n"},
		{name: "it is at it", says: "no\n{\"status\": \"running\"}\n", missing: "it is still setting itself up"},
		{name: "before it is at it", says: "no\n{\"status\": \"not started\"}\n", missing: "it is still setting itself up"},
		{name: "the disk is not there", says: "no\n{\"status\": \"done\"}\n", missing: "its data disk is not at /srv"},
		{name: "it needs none", noDisk: true, says: "no\n{\"status\": \"done\"}\n"},
		{name: "it failed", says: "no\n{\"status\": \"error\", \"errors\": [\"no space\", \"no luck\"]}\n", want: "no space, no luck"},
		{name: "nobody knows", says: "yes\nsomething else\n", want: "something else"},
		{name: "it is off", err: errors.New("it doesn't answer"), missing: "it doesn't answer"},
		{name: "another machine", err: &remote.OtherMachineError{Name: "example-gateway", Address: netip.MustParseAddr("192.0.2.1")}, want: "another machine than example-gateway"},
	} {
		step := started("example-gateway", !test.noDisk, func(context.Context, string, io.Reader) (string, error) { return test.says, test.err })
		missing, err := step.Missing(t.Context())
		if missing != test.missing || (err == nil) != (test.want == "") || err != nil && !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: got %q, %v, want %q and %q", test.name, missing, err, test.missing, test.want)
		}
		// There is nothing to do but wait.
		if err := step.Make(t.Context()); err != nil {
			t.Error(err)
		}
	}
}
