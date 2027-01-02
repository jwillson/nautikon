package apply

import (
	"context"
	"os"
	"path/filepath"

	"github.com/jwillson/nautikon/internal/cluster"
	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/image"
	"github.com/jwillson/nautikon/internal/install"
	"github.com/jwillson/nautikon/internal/kube"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/steps"
)

// management returns what nautikon knows about the management cluster before it exists.
func (s Site) management() (c install.Cluster, err error) {
	c = install.Cluster{NamedCluster: s.InOrder()[0], Site: s.Site, Consoles: filepath.Join(s.Site.Host.Images, "machines")}
	c.MACs = s.Host.MACs(c.Machines)
	if c.Keys, err = secrets.ForCluster(s.Secrets, s.Site, c.Name); err != nil {
		return c, err
	}
	if c.Power, err = secrets.ForPower(s.Secrets, s.Site); err != nil {
		return c, err
	}
	login, err := secrets.SSH(s.Secrets, s.Name, "login")
	c.Login = login.Public
	return c, err
}

// build returns the steps after which the management cluster is there, and looks after itself.
// The temporary one installs it only once: whatever happens to it later, there is something on
// its disks.
func (s Site) build(ctx context.Context, now copied, i image.Image, c install.Cluster) ([]steps.Step, error) {
	own := s.api(c.Name)
	text, err := c.Keys.Kubeconfig(s.Name+"-"+c.Name, c.API.String())
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(own.Kubeconfig, text, 0o600); err != nil {
		return nil, err
	}
	installs, leftover := s.Host.Installing(ctx), s.Host.HasTemporary()
	if leftover {
		done, err := c.InCharge(ctx, own)
		if err != nil {
			return nil, err
		}
		installs = !done
	}
	c.StartOver = s.Host.StartOver(c.Machines, installs || leftover)
	help := c.StartOver
	if !installs { // the cluster is in use, and a service that fails is no reason to remove it
		help = ""
	}
	services := func(ctx context.Context) ([]steps.Step, error) {
		return s.provide(ctx, now, help, cluster.Cluster{Name: "the management cluster", API: own})
	}
	if !installs {
		on, last := c.On(own, s.Host.Off, s.Host.TurnOn), c.Complete(own)
		on.Then = services
		last.Help = c.Say()
		all := []steps.Step{c.Returns(own, s.Host.TurnOn), on, last}
		if leftover {
			all = append(all, s.Host.EndTemporary())
		}
		return all, nil
	}
	temporary, on, err := s.temporary(now, i, help)
	if err != nil {
		return nil, err
	}
	first := c.Answers(on, own)
	first.Then = services
	all := append([]steps.Step{temporary, c.Describe(on, s.Host.Empty), first, c.Complete(on)}, c.HandOver(on, own)...)
	return append(all, s.Host.EndTemporary()), nil
}

// api returns the way into a cluster, which is in a file of this run.
func (s Site) api(cluster string) kube.API {
	return kube.API{Kubeconfig: filepath.Join(s.Folder, cluster+".kubeconfig"), Kubectl: s.Host.File(host.Kubectl), Folder: s.Folder, Run: s.Host.Run}
}

// provide returns the steps that give a cluster what the repository has for the management
// cluster. If one gets no further, a person reads the help.
func (s Site) provide(ctx context.Context, now copied, help string, c cluster.Cluster) ([]steps.Step, error) {
	reader, err := secrets.SSH(s.Secrets, s.Name, "management")
	if err != nil {
		return nil, err
	}
	c.Helm, c.Of = s.Host.File(host.Helm), "management"
	c.Repository, c.Commit, c.Key, c.HostKey = now.files, now.commit, reader.Private, now.HostKey
	all, err := c.Steps(ctx)
	for i := range all {
		all[i].Help = help
	}
	return all, err
}
