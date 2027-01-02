package apply

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/remote"
)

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
