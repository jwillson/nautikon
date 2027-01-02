package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jwillson/nautikon/internal/image"
	"github.com/jwillson/nautikon/internal/libvirt"
	program "github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/seed"
	"github.com/jwillson/nautikon/internal/settings"
)

// koptes stands in for the program of that name, which isn't public yet: it makes a cluster
// with one machine from the file that nautikon writes, and removes it.
type koptes struct {
	Name    string   `yaml:"name"`
	Image   string   `yaml:"image"`
	Keys    []string `yaml:"ssh_authorized_keys"`
	Network struct {
		Name    string       `yaml:"name"`
		Subnet  netip.Prefix `yaml:"subnet"`
		Gateway netip.Addr   `yaml:"gateway"`
		DNS     []netip.Addr `yaml:"dns"`
	} `yaml:"network"`
	Kubeadm struct {
		Pods     string `yaml:"pod_subnet"`
		Services string `yaml:"service_subnet"`
	} `yaml:"kubeadm"`
	CNI       string `yaml:"cni"`
	KubeProxy bool   `yaml:"kube_proxy"`
	Nodes     []struct {
		Name   string     `yaml:"name"`
		Role   string     `yaml:"role"`
		IP     netip.Addr `yaml:"ip"`
		MAC    string     `yaml:"mac"`
		CPUs   int        `yaml:"cpus"`
		Memory int        `yaml:"memory"` // MiB
		Disk   string     `yaml:"disk"`
	} `yaml:"nodes"`

	dir     string // where its files are
	libvirt libvirt.Host
}

// itsUUID is that of the only machine.
const itsUUID = "6b6f7074-6573-4000-8000-000000000001"

// koptesRun is the command line of koptes.
func koptesRun(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("koptes", flag.ContinueOnError)
	config, login := flags.String("config", "", "what to make"), flags.String("ssh-key", "", "the key with which it logs in")
	yes := flags.Bool("yes", false, "don't ask")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	k, err := settings.Read[koptes](*config)
	if err != nil {
		return err
	}
	if k.CNI != "none" || k.KubeProxy || len(k.Nodes) != 1 || k.Nodes[0].Role != "control-plane" {
		return fmt.Errorf("the test can't make this cluster: %+v", k)
	}
	k.dir, k.libvirt = filepath.Dir(*config), libvirt.Host{Run: program.Run}
	machines, err := k.libvirt.Machines(ctx)
	if err != nil {
		return err
	}
	there := slices.IndexFunc(machines, func(m libvirt.Machine) bool { return m.Name == k.Nodes[0].Name })
	switch {
	case args[0] == "destroy" && *yes:
		if there >= 0 {
			if err := k.libvirt.Remove(ctx, itsUUID); err != nil {
				return err
			}
		}
		return errors.Join(os.RemoveAll(k.file("seeds")), os.RemoveAll(k.file("system.qcow2")), os.RemoveAll(k.file("console.log")))
	case args[0] == "mint":
		if there < 0 {
			if err := k.make(ctx); err != nil {
				return err
			}
		}
		if there < 0 || !machines[there].Running {
			if err := k.libvirt.Start(ctx, itsUUID); err != nil {
				return err
			}
		}
		return k.wait(ctx, *login)
	}
	return fmt.Errorf("koptes has no such command: %q", args)
}

func (k koptes) file(name string) string { return filepath.Join(k.dir, filepath.FromSlash(name)) }

// make makes the machine, and all that it needs for its first start.
func (k koptes) make(ctx context.Context) error {
	node := k.Nodes[0]
	with, err := image.Open(k.Image)
	if err != nil {
		return err
	}
	key := k.file("seeds/host")
	if err := errors.Join(os.RemoveAll(k.file("seeds")), os.Mkdir(k.file("seeds"), 0o711), //nolint:gosec // QEMU has to get to the seed
		program.Run(ctx, program.Cmd{Args: []string{"ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", node.Name, "-f", key}}),
		program.Run(ctx, program.Cmd{Args: []string{"qemu-img", "create", "-q", "-f", "qcow2", "-b", k.Image, "-F", "qcow2", k.file("system.qcow2"), node.Disk}}),
		os.WriteFile(k.file("console.log"), nil, 0o600)); err != nil {
		return err
	}
	private, err := os.ReadFile(key)
	if err != nil {
		return err
	}
	public, err := os.ReadFile(key + ".pub")
	if err != nil {
		return err
	}
	files, err := seed.Machine{Name: node.Name, Cards: []seed.Card{{
		Name: "enp1s0", MAC: node.MAC, Address: netip.PrefixFrom(node.IP, k.Network.Subnet.Bits()), Router: k.Network.Gateway, DNS: k.Network.DNS,
	}}}.Files()
	if err != nil {
		return err
	}
	type object = map[string]any
	const admin, init = "ubuntu", "/etc/kubernetes/init.yaml"
	for i := range files {
		if files[i].Name != "user-data" {
			continue
		}
		files[i].Data = slices.Concat([]byte("#cloud-config\n"), settings.Text(object{
			"hostname": node.Name, "manage_etc_hosts": true, "ssh_pwauth": false, "disable_root": true,
			"users":    []object{{"name": admin, "shell": "/bin/bash", "lock_passwd": true, "sudo": "ALL=(ALL) NOPASSWD:ALL", "ssh_authorized_keys": k.Keys}},
			"ssh_keys": object{"ed25519_private": string(private), "ed25519_public": string(public)},
			"write_files": []object{{"path": init, "content": string(slices.Concat(
				settings.Text(object{
					"apiVersion": "kubeadm.k8s.io/v1beta4", "kind": "InitConfiguration", "localAPIEndpoint": object{"advertiseAddress": node.IP.String()},
					"nodeRegistration": object{"taints": []string{}}, "skipPhases": []string{"addon/kube-proxy"},
				}), []byte("---\n"), settings.Text(object{
					"apiVersion": "kubeadm.k8s.io/v1beta4", "kind": "ClusterConfiguration", "clusterName": k.Name, "kubernetesVersion": with.Kubernetes,
					"networking": object{"podSubnet": k.Kubeadm.Pods, "serviceSubnet": k.Kubeadm.Services},
				})))}},
			"runcmd": [][]string{
				{"kubeadm", "init", "--config=" + init},
				{"install", "-D", "--owner=" + admin, "--group=" + admin, "--mode=0600", "/etc/kubernetes/admin.conf", "/home/" + admin + "/.kube/config"},
			},
		}))
	}
	if err := errors.Join(os.WriteFile(k.file("seeds/seed.iso"), seed.Disk(files...), 0o600),
		os.WriteFile(k.file("seeds/known_hosts"), slices.Concat([]byte(node.IP.String()+" "), public), 0o600)); err != nil {
		return err
	}
	return k.libvirt.Define(ctx, libvirt.Spec{
		Name: node.Name, UUID: itsUUID, CPUs: node.CPUs,
		Memory: min(node.Memory>>10, 5), // the computer of the test has 16 GiB for all machines
		Disks:  []libvirt.Disk{{File: k.file("system.qcow2"), Base: k.Image, Serial: "system"}}, Seed: k.file("seeds/seed.iso"),
		Cards: []libvirt.Card{{MAC: node.MAC, Network: k.Network.Name}}, Log: k.file("console.log"),
	})
}

// wait waits until the cluster is there.
func (k koptes) wait(ctx context.Context, login string) error {
	ctx, cancel := context.WithTimeoutCause(ctx, 10*time.Minute, errors.New("the cluster isn't there after 10 minutes"))
	defer cancel()
	for {
		var out strings.Builder
		err := program.Run(ctx, program.Cmd{Stdout: &out, Args: []string{
			"ssh", "-i", login, "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "LogLevel=ERROR", "-o", "ConnectTimeout=5", "-o", "StrictHostKeyChecking=yes",
			"-o", "UserKnownHostsFile=" + k.file("seeds/known_hosts"), "ubuntu@" + k.Nodes[0].IP.String(), "cloud-init status --long"}})
		switch {
		case strings.HasPrefix(out.String(), "status: done"):
			return nil
		case strings.HasPrefix(out.String(), "status: error"):
			return errors.New(out.String())
		case ctx.Err() != nil:
			return fmt.Errorf("%w\n%s", err, out.String())
		}
		time.Sleep(2 * time.Second)
	}
}
