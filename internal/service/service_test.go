package service_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/remote/remotetest"
	"github.com/jwillson/nautikon/internal/service"
)

// world is a machine with a service that tells how often it was started.
type world struct {
	*testing.T
	*remotetest.Machine
}

func (w world) missing(s service.Service) string {
	w.Helper()
	missing, err := s.Missing(w.Context(), w.Machine.Machine)
	if err != nil {
		w.Fatal(err)
	}
	return missing
}

func (w world) make(s service.Service) {
	w.Helper()
	if err := s.Make(w.Context(), w.Machine.Machine); err != nil {
		w.Fatal(err)
	}
}

func (w world) run(script string) string {
	w.Helper()
	out, err := w.In(w.Context(), remotetest.Itself, script)
	if err != nil {
		w.Fatal(err)
	}
	return out
}

func (w world) want(s service.Service, part string) {
	w.Helper()
	if got := w.missing(s); !strings.Contains(got, part) || part == "" && got != "" {
		w.Errorf("missing is %q, want %q", got, part)
	}
}

func echo(text string) service.Service {
	return service.Service{
		Name: "echo",
		Files: []service.File{
			{Path: "/etc/nautikon/echo/text", Data: []byte(text)},
			{Path: "/usr/local/bin/echo-text", Mode: 0o755, Data: []byte("#!/bin/sh\ncat /etc/nautikon/echo/text\n")},
		},
		Start: "echo-text >>/var/log/echo",
	}
}

func TestServices(t *testing.T) {
	if testing.Short() {
		t.Skip("it starts a container")
	}
	w := world{t, remotetest.Gateway(t)}

	t.Run("set up", func(t *testing.T) {
		w := world{t, w.Machine}
		s := echo("one\n")
		w.want(s, "/etc/nautikon/echo/text is not there, or not as it has to be")
		w.make(s)
		w.want(s, "")
		if got, want := w.run("cat /var/log/echo; stat -c '%a %U:%G' /etc/nautikon/echo /etc/nautikon/echo/text /usr/local/bin/echo-text"), "one\n755 root:root\n644 root:root\n755 root:root\n"; got != want {
			t.Errorf("got %s", got)
		}
	})

	t.Run("somebody changed a file", func(t *testing.T) {
		w := world{t, w.Machine}
		s := echo("one\n")
		for _, change := range []string{"echo more >>/etc/nautikon/echo/text", "chmod 600 /etc/nautikon/echo/text", "rm /etc/nautikon/echo/text"} {
			w.run(change)
			w.want(s, "/etc/nautikon/echo/text is not there, or not as it has to be")
			w.make(s)
			w.want(s, "")
		}
		if got := w.run("cat /etc/nautikon/echo/text"); got != "one\n" {
			t.Errorf("got %q", got)
		}
	})

	t.Run("the run ended before the service knew its new files", func(t *testing.T) {
		w := world{t, w.Machine}
		broken := func(s service.Service) {
			t.Helper()
			w.run("touch /broken")
			if err := s.Make(t.Context(), w.Machine.Machine); err == nil {
				t.Fatal("no error")
			}
			w.run("rm /broken")
		}
		one := echo("two\n")
		one.Start = "[ ! -e /broken ]"
		broken(one)
		w.want(one, "its settings are not in effect yet")
		w.make(one)
		w.want(one, "")

		// Another way to start it got half way, and then the site file is the old one again.
		other := one
		other.Start = "echo half >/run/echo\n" + one.Start
		broken(other)
		w.want(one, "its settings are not in effect yet")
	})

	t.Run("another way to start it", func(t *testing.T) {
		w := world{t, w.Machine}
		s := echo("one\n")
		w.make(s)
		s.Start += "; true"
		w.want(s, "its settings are not in effect yet")
	})

	t.Run("a package", func(t *testing.T) {
		w := world{t, w.Machine}
		s := service.Service{Name: "names", Packages: []string{"dnsmasq-base"}}
		w.want(s, "the package dnsmasq-base is not installed")
		w.make(s)
		w.want(s, "")
		if got := w.run("command -v dnsmasq"); got != "/usr/sbin/dnsmasq\n" {
			t.Errorf("got %q", got)
		}
		// What is left of a package is not the package.
		w.run("dpkg --remove dnsmasq-base")
		w.want(s, "the package dnsmasq-base is not installed")
	})

	// The power went while packages were being installed.
	t.Run("half of a package", func(t *testing.T) {
		w := world{t, w.Machine}
		w.run("dpkg-query --status tar >/var/lib/dpkg/updates/0000")
		s := service.Service{Name: "names", Packages: []string{"dnsmasq-base"}}
		w.make(s)
		w.want(s, "")
	})

	t.Run("a file of the host", func(t *testing.T) {
		w := world{t, w.Machine}
		path := filepath.Join(t.TempDir(), "program")
		write := func(text string) {
			t.Helper()
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		write(strings.Repeat("large ", 5<<20))
		s := service.Service{Name: "program", Files: []service.File{
			{Path: "/usr/local/bin/program", Mode: 0o755, From: path}, {Path: "/etc/nautikon/program", Data: []byte("small\n")},
		}}
		w.want(s, "/usr/local/bin/program is not there, or not as it has to be")
		w.make(s)
		w.want(s, "")
		if got := w.run("stat -c '%a %s' /usr/local/bin/program; cat /etc/nautikon/program"); got != "755 31457280\nsmall\n" {
			t.Errorf("got %s", got)
		}
		write("another one")
		w.want(s, "/usr/local/bin/program is not there, or not as it has to be")
		w.make(s)
		w.want(s, "")
		if got := w.run("cat /usr/local/bin/program"); got != "another one" {
			t.Errorf("got %s", got)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Missing(t.Context(), w.Machine.Machine); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("got %v", err)
		}
		if err := s.Make(t.Context(), w.Machine.Machine); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("got %v", err)
		}
	})

	t.Run("a file that changes on its way", func(t *testing.T) {
		// Linux says that there is more in this one than there is.
		s := service.Service{Name: "short", Files: []service.File{{Path: "/etc/nautikon/short", From: "/sys/class/net/lo/mtu"}}}
		if err := s.Make(t.Context(), w.Machine.Machine); err == nil || !strings.Contains(err.Error(), "missed writing") {
			t.Errorf("got %v", err)
		}
	})

	t.Run("it does not work", func(t *testing.T) {
		w := world{t, w.Machine}
		s := service.Service{Name: "check", Check: "echo 'nobody answers' >&2; false"}
		w.make(s)
		w.want(s, "nobody answers")
		s.Check = "true"
		w.want(s, "")
	})

	t.Run("the machine is gone", func(t *testing.T) {
		m := w.Machine.Machine
		m.HostKey = m.Login.PublicKey()
		for _, s := range []service.Service{echo("one\n"), {Name: "check"}} {
			if missing, err := s.Missing(t.Context(), m); err == nil {
				t.Errorf("no error, and missing is %q", missing)
			}
		}
	})
}

func TestMain(m *testing.M) { os.Exit(m.Run()) }
