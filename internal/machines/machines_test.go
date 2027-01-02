package machines_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jwillson/nautikon/internal/remote/remotetest"
	"github.com/jwillson/nautikon/internal/service"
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

// world is a machine with its networks.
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

// setUp makes what is missing of a machine's services, or only of some, and says what that
// was.
func (w world) setUp(m interface{ Services() []service.Service }, only ...string) (made []string) {
	w.Helper()
	for _, s := range m.Services() {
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

// comesBack checks that systemd starts a program again after a crash. It also gives up one
// that it has started often, unless it is told not to.
func (w world) comesBack(unit string) {
	w.Helper()
	w.in(remotetest.Itself, `for i in {1..8}; do systemctl restart `+unit+`; done
systemctl kill --signal=KILL `+unit+`
sleep 1
for i in {1..50}; do systemctl --quiet is-active `+unit+` && exit; sleep 0.2; done; exit 1`)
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

// keys makes ssh keys in the folder /keys, and returns the public ones.
func (w world) keys(names ...string) []string {
	w.Helper()
	return strings.Split(w.in(remotetest.Itself, "mkdir /keys\nfor k in "+strings.Join(names, " ")+`; do
	ssh-keygen -q -t ed25519 -N '' -C $k -f /keys/$k
	cat /keys/$k.pub
done`), "\n")
}

// logIn is the admin who logs in to a machine with a key and becomes root.
func (w world) logIn(key, address string) string {
	return "ssh -i /keys/" + key + " -o IdentitiesOnly=yes -o BatchMode=yes -o LogLevel=ERROR -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null admin@" + address + " sudo -n id -u"
}
