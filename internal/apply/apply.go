// Package apply knows what a site is made of, and in which order.
package apply

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"time"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/machines"
	"github.com/jwillson/nautikon/internal/remote"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/service"
	"github.com/jwillson/nautikon/internal/site"
	"github.com/jwillson/nautikon/internal/steps"
)

// Site is a site with all that it takes to build it.
type Site struct {
	*site.Site
	Host    *host.Host
	Secrets string      // the folder that nautikon secrets made
	Program string      // the path of nautikon itself, for the gateway
	Dial    remote.Dial // nil means over the network
}

// Steps returns everything that the site needs, one after the other.
func (s Site) Steps() ([]steps.Step, error) {
	all := []steps.Step{s.Host.Network()}
	if !s.Services.Gateway.IsValid() {
		return all, nil
	}
	more, err := s.gateway()
	return append(all, more...), err
}

func (s Site) gateway() ([]steps.Step, error) {
	keys := map[string]secrets.SSHKey{}
	for _, name := range []string{"login", "gateway", "management", "storage", "platform"} {
		key, err := secrets.SSH(s.Secrets, s.Name, name)
		if err != nil {
			return nil, err
		}
		keys[name] = key
	}
	m := s.Gateway()
	on := remote.Machine{
		Name: m.Name, Address: netip.AddrPortFrom(m.Address.Addr, 22), User: "nautikon",
		Login: keys["login"], HostKey: keys["gateway"].PublicKey(), Dial: s.Dial,
	}
	all := []steps.Step{
		s.Host.Download(host.Ubuntu),
		s.Host.Machine(m, host.Ubuntu, host.Keys{Login: keys["login"], Machine: keys["gateway"]}),
		started(on.Name, true, on.Run),
	}
	for _, service := range (machines.Gateway{
		Site: s.Site, DNS: s.Host.DNS(), Program: s.Program,
		Writers: []string{keys["login"].Public},
		Readers: []string{keys["management"].Public, keys["storage"].Public, keys["platform"].Public},
	}).Services() {
		all = append(all, step(service, on))
	}
	return all, nil
}

// step is the step that sets a service up.
func step(s service.Service, on remote.Machine) steps.Step {
	return steps.Step{
		Name:    s.Name + " on " + on.Name,
		Missing: func(ctx context.Context) (string, error) { return s.Missing(ctx, on) },
		Make:    func(ctx context.Context) error { return s.Make(ctx, on) },
	}
}

// started is the step that waits until a machine has set itself up. It does so at its
// first start, with the files that nautikon gave it, and gets its data disk at each one.
// What it has made is then on its disk, so that it gets over a power cut.
func started(name string, data bool, run func(context.Context, string, io.Reader) (string, error)) steps.Step {
	return steps.Step{
		Name: "the start of " + name,
		Missing: func(ctx context.Context) (string, error) {
			out, err := run(ctx, "mountpoint --quiet /srv && echo yes || echo no\ncloud-init status --format json || true\nsync", nil)
			if _, ok := errors.AsType[*remote.OtherMachineError](err); ok || ctx.Err() != nil {
				return "", err
			}
			if err != nil {
				return err.Error(), nil
			}
			disk, text, _ := strings.Cut(out, "\n")
			var cloudInit struct {
				Status string   `json:"status"`
				Errors []string `json:"errors"`
			}
			if err := json.Unmarshal([]byte(text), &cloudInit); err != nil {
				return "", fmt.Errorf("cloud-init on %s says %q, and not how far it is", name, text)
			}
			switch cloudInit.Status {
			case "done", "disabled":
			case "error":
				return "", fmt.Errorf("%s could not set itself up: %s", name, strings.Join(cloudInit.Errors, ", "))
			default:
				return "it is still setting itself up", nil
			}
			if data && disk != "yes" {
				return "its data disk is not at /srv", nil
			}
			return "", nil
		},
		Make:   func(context.Context) error { return nil },
		Within: 5 * time.Minute,
	}
}
