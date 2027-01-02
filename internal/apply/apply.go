// Package apply knows what a site is made of, and in which order.
package apply

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/machines"
	"github.com/jwillson/nautikon/internal/power"
	"github.com/jwillson/nautikon/internal/remote"
	"github.com/jwillson/nautikon/internal/repository"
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
	Release string      // a folder, which only a site without a repository needs
	Program string      // the path of nautikon itself, for the machines
	Folder  string      // in which nautikon keeps something until it is done. Only this user may read it
	Dial    remote.Dial // nil means over the network
}

// Steps returns everything that the site needs, one after the other.
func (s Site) Steps() ([]steps.Step, error) {
	services, on, err := s.services()
	if err != nil {
		return nil, err
	}
	control, err := secrets.ForPower(s.Secrets, s.Site)
	if err != nil {
		return nil, err
	}
	all := slices.Concat([]steps.Step{s.Host.Network(), s.Host.Download(host.Kubectl), s.Host.Download(host.Helm)}, services, []steps.Step{s.Host.Power(control, s.Program)})
	if len(on) > 0 {
		all = append(all, s.way(on[0].Name, on[0].Run))
	}
	repository, err := s.repository()
	if err != nil {
		return nil, err
	}
	repository.Then = func(ctx context.Context) ([]steps.Step, error) { return s.clusters(ctx, on) }
	return append(all, repository), nil
}

// clusters returns the steps for what the site's repository describes.
func (s Site) clusters(ctx context.Context, on []remote.Machine) (all []steps.Step, err error) {
	server, err := s.remote()
	if err != nil {
		return nil, err
	}
	now := copied{Remote: server, files: filepath.Join(s.Folder, "repository")}
	if now.commit, err = server.Copy(ctx, now.files); err != nil {
		return nil, err
	}
	management, err := s.management()
	if err != nil {
		return nil, err
	}
	for _, m := range management.Machines {
		all = append(all, s.Host.Node(m, management.Files(m)))
	}
	return append(all, s.image(now, management, on)), nil
}

// copied is the site's repository as it was when nautikon got a copy of it.
type copied struct {
	repository.Remote
	files  string // the folder
	commit string
}

// services returns the steps for what has to run before the first cluster, and the machines
// on which it does.
func (s Site) services() (all []steps.Step, on []remote.Machine, err error) {
	if len(s.ServiceMachines()) == 0 {
		return nil, nil, nil
	}
	keys := map[string]secrets.SSHKey{}
	for _, name := range []string{"login", "gateway", "keeper", "management", "storage", "platform"} {
		if keys[name], err = secrets.SSH(s.Secrets, s.Name, name); err != nil {
			return nil, nil, err
		}
	}
	gateway := machines.Gateway{
		Site: s.Site, DNS: s.Host.DNS(), Program: s.Program,
		Writers: []string{keys["login"].Public},
		Readers: []string{keys["management"].Public, keys["storage"].Public, keys["platform"].Public},
	}
	keeper, err := s.keeper()
	if err != nil {
		return nil, nil, err
	}
	gateway.Token, gateway.CA = keeper.Accounts.Watchdog.Token, keeper.TLS.CA

	// What comes from the internet comes first.
	all = append(all, s.Host.Download(host.Ubuntu))
	if s.Runs("unseal") {
		all = append(all, s.Host.Download(host.OpenBao))
	}
	if s.Runs("alerts") {
		all = append(all, s.Host.Download(host.Ntfy))
	}
	add := func(m site.Machine, itsOwn secrets.SSHKey, services []service.Service) {
		if !m.Address.IsValid() {
			return
		}
		machine := remote.Machine{
			Name: m.Name, Address: netip.AddrPortFrom(m.Address.Addr, 22), User: "nautikon",
			Login: keys["login"], HostKey: itsOwn.PublicKey(), Dial: s.Dial,
		}
		on = append(on, machine)
		all = append(all, s.Host.Machine(m, host.Ubuntu, host.Keys{Login: keys["login"], Machine: itsOwn}), started(m, machine.Run, s.Host.Remake(m)))
		for _, service := range services {
			all = append(all, step(service, machine))
		}
	}
	add(s.Gateway(), keys["gateway"], gateway.Services())
	add(s.Keeper(), keys["keeper"], keeper.Services())
	return all, on, nil
}

// keeper returns what the keeper does and knows. Without one, it knows at most how to tell
// people something, on a server of the site's own.
func (s Site) keeper() (k machines.Keeper, err error) {
	k = machines.Keeper{Site: s.Site, OpenBao: s.Host.File(host.OpenBao), Ntfy: s.Host.File(host.Ntfy), Program: s.Program}
	if k.Accounts, err = secrets.ForAlerts(s.Secrets, s.Site); err != nil {
		return k, err
	}
	if s.Runs("unseal") {
		if k.Unsealer, err = secrets.ForUnsealing(s.Secrets, s.Name); err != nil {
			return k, err
		}
	}
	if s.Services.Keeper.IsValid() {
		k.TLS, err = secrets.ForKeeper(s.Secrets, s.Site)
	}
	return k, err
}

// step is the step that sets a service up.
func step(s service.Service, on remote.Machine) steps.Step {
	return steps.Step{
		Name:    s.Name + " on " + on.Name,
		Missing: func(ctx context.Context) (string, error) { return s.Missing(ctx, on) },
		Make:    func(ctx context.Context) error { return s.Make(ctx, on) },
	}
}

// way is the step that makes sure that the machines get to the power control, and that it
// refuses the one that asks, which isn't of the management cluster.
func (s Site) way(from string, run func(context.Context, string, io.Reader) (string, error)) steps.Step {
	control := netip.AddrPortFrom(s.Site.Host.Address.Addr, power.Port)
	return steps.Step{
		Name: "the way to the power control",
		Missing: func(ctx context.Context) (string, error) {
			code, err := run(ctx, "curl --silent --insecure --max-time 5 --output /dev/null --write-out '%{http_code}' https://"+control.String()+"/redfish/v1/ || true", nil)
			switch {
			case err != nil:
				return "", err
			case code == "000":
				return "", fmt.Errorf(`%[1]s doesn't get through to %[2]s on this host. A firewall here has to let the machines in. With ufw:
  sudo ufw allow from %[3]s to %[4]s port %[5]d proto tcp
With firewalld:
  sudo firewall-cmd --permanent --zone=libvirt --add-port=%[5]d/tcp && sudo firewall-cmd --reload`,
					from, control, s.Network.Machines, control.Addr(), control.Port())
			case code != "403":
				return "", fmt.Errorf("the one at %s answers %s with %s, and not with 403", control, from, code)
			}
			return "", nil
		},
	}
}

// started is the step that waits until a machine has set itself up. It does so at its
// first start, with the files that nautikon gave it, and gets its data disk at each one.
// What it has made is then on its disk, so that it gets over a power cut. The help says what
// a person can do if that never comes to its end.
func started(m site.Machine, run func(context.Context, string, io.Reader) (string, error), help string) steps.Step {
	return steps.Step{
		Name: "the start of " + m.Name,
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
				return "", fmt.Errorf("cloud-init on %s says %q, and not how far it is", m.Name, text)
			}
			switch cloudInit.Status {
			case "done", "disabled":
			case "error":
				return "", fmt.Errorf("%s could not set itself up: %s\n%s", m.Name, strings.Join(cloudInit.Errors, ", "), help)
			default:
				return "it is still setting itself up", nil
			}
			if m.DataDiskGiB > 0 && disk != "yes" {
				return "its data disk is not at /srv", nil
			}
			return "", nil
		},
		Make:   func(context.Context) error { return nil },
		Within: 5 * time.Minute,
		Help:   help,
	}
}
