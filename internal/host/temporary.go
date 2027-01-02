package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/jwillson/nautikon/internal/libvirt"
	"github.com/jwillson/nautikon/internal/remote"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/settings"
	"github.com/jwillson/nautikon/internal/site"
	"github.com/jwillson/nautikon/internal/steps"
)

// forTemporary is the file in which koptes reads what to make. All that belongs to the cluster
// is in the same folder.
func (h *Host) forTemporary() string {
	return filepath.Join(h.site.Host.Images, "temporary", "cluster.yaml")
}

// HasTemporary says whether there is still something of the temporary cluster.
func (h *Host) HasTemporary() bool {
	_, err := os.Stat(h.forTemporary())
	return err == nil
}

// Installing says whether the temporary cluster has something to do, or is still there. Once
// there is something on the disks of the management cluster, nobody installs it again.
func (h *Host) Installing(ctx context.Context) bool {
	return h.HasTemporary() || !slices.ContainsFunc(h.site.Clusters.Management.Machines, func(m site.Machine) bool { return h.Empty(ctx, m) != nil })
}

// EndTemporary is the step that removes the temporary cluster with all that is on it.
func (h *Host) EndTemporary() steps.Step {
	return steps.Step{
		Name: "the end of the temporary cluster",
		Missing: func(context.Context) (string, error) {
			if h.HasTemporary() {
				return "it is still there", nil
			}
			return "", nil
		},
		// koptes leaves the file. So as long as it is there, koptes may not be done.
		Make: func(ctx context.Context) error {
			if err := h.system.Run(ctx, run.Cmd{Args: []string{"koptes", "destroy", "--config", h.forTemporary(), "--yes"}}); err != nil {
				return err
			}
			return os.Remove(h.forTemporary())
		},
	}
}

// StartOver says how a person removes the machines of a cluster, and the temporary cluster with
// them. Then the next run begins again.
func (h *Host) StartOver(machines []site.Machine, temporary bool) string {
	var names []string
	for _, m := range machines {
		names = append(names, m.Name)
	}
	text := "If nothing on " + strings.Join(names, ", ") + " has to stay, these commands remove all of it, and the next nautikon apply begins again:"
	if temporary {
		text += "\n  koptes destroy --config " + h.forTemporary() + " --yes && rm " + h.forTemporary()
	}
	return text + `
  for m in ` + strings.Join(names, " ") + `; do
    virsh --connect qemu:///system destroy $m
    virsh --connect qemu:///system undefine --nvram $m
    rm -rf ` + filepath.Join(h.site.Host.Images, "machines") + `/$m
  done`
}

// Temporary is the step that has koptes make the temporary cluster from an image. It leaves
// the way into the cluster in the file kubeconfig. The cluster has no network yet.
func (h *Host) Temporary(image string, login secrets.SSHKey, kubeconfig string) steps.Step {
	c := h.site.Temporary()
	m := c.Machines[0]
	file := h.forTemporary()
	dir := filepath.Dir(file)
	return steps.Step{
		Name: "the temporary cluster",
		Missing: func(ctx context.Context) (string, error) {
			key, err := known(filepath.Join(dir, "seeds", "known_hosts"), m.Address)
			if err != nil {
				return "", err
			}
			if key == nil {
				return "it is not there", nil
			}
			node := remote.Machine{Name: m.Name, Address: netip.AddrPortFrom(m.Address.Addr, 22), User: "ubuntu", Login: login, HostKey: key, Dial: h.system.Dial}
			config, err := node.Run(ctx, `[ "$(cloud-init status)" != "status: done" ] || cat /home/ubuntu/.kube/config`, nil)
			if _, ok := errors.AsType[*remote.OtherMachineError](err); ok || ctx.Err() != nil {
				return "", err
			}
			if err != nil {
				return err.Error(), nil
			}
			if config == "" {
				return "it is still setting itself up", nil
			}
			return "", os.WriteFile(kubeconfig, []byte(config), 0o600)
		},
		// koptes goes on where it stopped, and starts the machine if it is off.
		Make: func(ctx context.Context) error {
			text := h.forKoptes(c, image, login)
			if slices.ContainsFunc(h.machines, func(found libvirt.Machine) bool { return found.Name == m.Name }) {
				if old, err := os.ReadFile(file); err != nil {
					return err
				} else if !bytes.Equal(old, text) {
					return fmt.Errorf("the site file has changed since koptes made it, and it can't follow. Nothing on it has to stay, so remove it, and nautikon makes a new one:\n  koptes destroy --config %s", file)
				}
			}
			if err := folder(dir); err != nil {
				return err
			}
			if err := write(file, 0o600, func(to io.Writer) error { _, err := to.Write(text); return err }); err != nil {
				return err
			}
			return h.system.Run(ctx, run.Cmd{Args: []string{"koptes", "mint", "--config", file, "--ssh-key", login.File}})
		},
	}
}

// forKoptes returns what koptes reads in that file.
func (h *Host) forKoptes(c site.NamedCluster, image string, login secrets.SSHKey) []byte {
	s, m := h.site, c.Machines[0]
	type object = map[string]any
	return settings.Text(object{
		"name":                c.Name,
		"image":               image,
		"ssh_authorized_keys": append([]string{login.Public}, s.Admin.SSHKeys...),
		// With a gateway and DNS servers, koptes leaves the network as it is.
		"network": object{
			"name": s.Name, "subnet": s.Network.Machines.String(),
			"gateway": s.Server("router").String(), "dns": []string{s.Server("dns").String()},
		},
		"kubeadm":    object{"pod_subnet": c.Pods.String(), "service_subnet": c.Services.String()},
		"cni":        "none",
		"kube_proxy": false,
		"nodes": []object{{
			"name": m.Name, "role": string(m.Role), "ip": m.Address.String(), "mac": h.mac(m.Name, "machines"),
			"cpus": int(m.CPUs), "memory": int(m.MemoryGiB) << 10, "disk": fmt.Sprintf("%dG", m.SystemDiskGiB),
		}},
	})
}

// known returns the key of an address in a file as ssh has it, or nil if there is none.
func known(file string, a site.Address) (ssh.PublicKey, error) {
	text, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for line := range bytes.Lines(text) {
		who, key, _ := bytes.Cut(line, []byte(" "))
		if string(who) != a.String() {
			continue
		}
		public, _, _, _, err := ssh.ParseAuthorizedKey(key)
		if err != nil {
			return nil, fmt.Errorf("%s has no ssh key for %s: %w", file, a, err)
		}
		return public, nil
	}
	return nil, nil
}
