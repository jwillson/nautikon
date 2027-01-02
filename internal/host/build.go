package host

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/jwillson/nautikon/internal/libvirt"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/seed"
	"github.com/jwillson/nautikon/internal/site"
	"github.com/jwillson/nautikon/internal/steps"
)

// Network is the step that makes the machines' network.
func (h *Host) Network() steps.Step {
	name := h.site.Name
	own := func() *libvirt.Network {
		i := slices.IndexFunc(h.networks, func(n libvirt.Network) bool { return n.Name == name })
		if i < 0 {
			return nil
		}
		return &h.networks[i]
	}
	return steps.Step{
		Name: "the network " + name,
		Missing: func(ctx context.Context) (string, error) {
			if err := cmp.Or(h.look(ctx), h.network()); err != nil {
				return "", err
			}
			switch n := own(); {
			case n == nil:
				return "it is not there", nil
			case !n.Running:
				return "it is off", nil
			case !n.Autostart:
				return "it doesn't start with the host", nil
			}
			return "", nil
		},
		Make: func(ctx context.Context) error {
			n := own()
			if n == nil {
				return h.libvirt.CreateNetwork(ctx, name, netip.PrefixFrom(h.site.Host.Address.Addr, h.site.Network.Machines.Bits()))
			}
			if !n.Autostart {
				if err := h.libvirt.AutostartNetwork(ctx, name); err != nil {
					return err
				}
			}
			if !n.Running {
				return h.libvirt.StartNetwork(ctx, name)
			}
			return nil
		},
	}
}

// Lock makes sure that no other nautikon builds the same site at the same time. It holds
// until this program ends, however that happens, or until unlock.
func (h *Host) Lock() (unlock func() error, err error) {
	folder, err := os.Open(h.site.Host.Images)
	if err != nil {
		return nil, err
	}
	err = syscall.Flock(int(folder.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		err = fmt.Errorf("another nautikon is building %s at this moment", h.site.Name)
	}
	if err != nil {
		return nil, errors.Join(err, folder.Close())
	}
	return folder.Close, nil
}

// Keys are the keys with which nautikon and a machine know each other.
type Keys struct {
	Login   secrets.SSHKey // nautikon's own
	Machine secrets.SSHKey // the machine's
}

// Machine is the step that makes a machine for some of the site's services, and starts it.
func (h *Host) Machine(m site.Machine, i Download, k Keys) steps.Step {
	return h.machine(m, true, func(ctx context.Context) error { return h.defineMachine(ctx, m, i, k) })
}

// Node is the step that makes a machine for one of the clusters. It stays as it is, on or
// off: Cluster API starts it, and Tinkerbell then installs it. The files are for its root
// alone, which finds them under their names in /sys/firmware/qemu_fw_cfg/by_name.
func (h *Host) Node(m site.Machine, files map[string][]byte) steps.Step {
	return h.machine(m, false, func(ctx context.Context) error { return h.defineNode(ctx, m, files) })
}

func (h *Host) machine(m site.Machine, runs bool, define func(context.Context) error) steps.Step {
	var own libvirt.Machine
	return steps.Step{
		Name: "the machine " + m.Name,
		Missing: func(ctx context.Context) (string, error) {
			if err := cmp.Or(h.look(ctx), h.names()); err != nil {
				return "", err
			}
			own = libvirt.Machine{}
			for _, found := range h.machines {
				if found.Name == m.Name {
					own = found
				}
			}
			switch {
			case own.UUID == "":
				return "it is not there", nil
			case runs && !own.Running:
				return "it is off", nil
			case own.Paused:
				return "it is paused, as libvirt does when the host's disk is full", nil
			case !own.Autostart:
				return "it doesn't start with the host", nil
			}
			return "", nil
		},
		Make: func(ctx context.Context) error {
			if own.UUID == "" {
				own.UUID = h.uuid(m.Name)
				if err := define(ctx); err != nil {
					return err
				}
			}
			if !own.Autostart {
				if err := h.libvirt.Autostart(ctx, own.UUID); err != nil {
					return err
				}
			}
			if own.Paused {
				return h.libvirt.Resume(ctx, own.UUID)
			}
			if runs && !own.Running {
				return h.libvirt.Start(ctx, own.UUID)
			}
			return nil
		},
	}
}

// Remake says how a person gets a new machine for services in the place of an old one. A power
// cut in its first start, for example, can leave half a system, which never gets any further.
func (h *Host) Remake(m site.Machine) string {
	const virsh = "\n  virsh --connect qemu:///system "
	return "If it gets no further, these commands remove it, and the next nautikon apply makes it again. A data disk stays as it is:" +
		virsh + "destroy " + m.Name + virsh + "undefine --nvram " + m.Name
}

// defineMachine makes the disks of a machine for services, and then the machine. What is
// on its data disk stays.
func (h *Host) defineMachine(ctx context.Context, m site.Machine, i Download, k Keys) error {
	system := h.disk(m.Name, "system")
	start := filepath.Join(filepath.Dir(system), "seed.iso")
	outside, inside := h.cards(m)
	files, err := seed.Machine{Name: m.Name, Login: k.Login.Public, HostKey: k.Machine.Private, HostPub: k.Machine.Public, Data: m.DataDiskGiB > 0, Cards: inside}.Files()
	if err != nil {
		return err
	}
	if err := folder(filepath.Dir(system)); err != nil {
		return err
	}
	// It has the machine's private key. libvirt gives it to QEMU's user.
	err = write(start, 0o600, func(file io.Writer) error {
		_, err := file.Write(seed.Disk(files...))
		return err
	})
	if err != nil {
		return err
	}
	if err := h.create(ctx, system, m.SystemDiskGiB, "-b", h.File(i), "-F", "qcow2"); err != nil {
		return err
	}
	disks := []libvirt.Disk{{File: system, Base: h.File(i), Serial: "system"}}
	if m.DataDiskGiB > 0 {
		data := h.disk(m.Name, "data")
		disks = append(disks, libvirt.Disk{File: data, Serial: "data"})
		if err := h.keep(ctx, data, m.DataDiskGiB); err != nil {
			return err
		}
	}
	return h.libvirt.Define(ctx, libvirt.Spec{
		Name: m.Name, UUID: h.uuid(m.Name), CPUs: int(m.CPUs), Memory: int(m.MemoryGiB), Disks: disks, Seed: start, Cards: outside,
	})
}

// defineNode makes the disk of a cluster's machine, and then the machine. Once Tinkerbell
// has installed it, the disk has a part of the cluster on it, and it stays.
func (h *Host) defineNode(ctx context.Context, m site.Machine, files map[string][]byte) error {
	system := h.disk(m.Name, "system")
	log := filepath.Join(filepath.Dir(system), "console.log")
	if err := folder(filepath.Dir(system)); err != nil {
		return err
	}
	paths := map[string]string{}
	for name, data := range files {
		paths[name] = filepath.Join(filepath.Dir(system), path.Base(name))
		// libvirt gives it to QEMU's user, as it does with the disks.
		if err := write(paths[name], 0o600, func(file io.Writer) error {
			_, err := file.Write(data)
			return err
		}); err != nil {
			return err
		}
	}
	// libvirt would make it too, but so that only root can read it. It can do that later,
	// when the file gets too long.
	if file, err := os.OpenFile(log, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		if err := file.Close(); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := h.keep(ctx, system, m.SystemDiskGiB); err != nil {
		return err
	}
	outside, _ := h.cards(m)
	return h.libvirt.Define(ctx, libvirt.Spec{
		Name: m.Name, UUID: h.uuid(m.Name), CPUs: int(m.CPUs), Memory: int(m.MemoryGiB), Netboot: true, Log: log,
		Disks: []libvirt.Disk{{File: system, Serial: "system"}}, Cards: outside, Files: paths,
	})
}

// Empty returns an error if there is something on the disk of a cluster's machine, or ever was.
// The first thing that somebody writes makes its file longer. Everybody sees that, also while
// the machine is on and only QEMU may read the file.
func (h *Host) Empty(ctx context.Context, m site.Machine) error {
	disk := h.disk(m.Name, "system")
	its, err := os.Stat(disk)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "nautikon-disk")
	if err != nil {
		return err
	}
	fresh := filepath.Join(dir, "system.qcow2")
	err = h.create(ctx, fresh, m.SystemDiskGiB)
	size := int64(0)
	if info, err := os.Stat(fresh); err == nil {
		size = info.Size()
	}
	if err := errors.Join(err, os.RemoveAll(dir)); err != nil {
		return err
	}
	// A disk of another size differs by 16 bytes per GiB, and a write by more than this.
	if its.Size() >= size+64<<10 {
		return fmt.Errorf("%s has something on its disk, %s", m.Name, disk)
	}
	return nil
}

// Off returns the name of the first of some machines that is off, or nothing if all are on.
func (h *Host) Off(ctx context.Context, machines []site.Machine) (string, error) {
	if err := h.look(ctx); err != nil {
		return "", err
	}
	for _, wanted := range machines {
		if slices.ContainsFunc(h.machines, func(m libvirt.Machine) bool { return m.Name == wanted.Name && !m.Running }) {
			return wanted.Name, nil
		}
	}
	return "", nil
}

// TurnOn starts those of some machines that are off.
func (h *Host) TurnOn(ctx context.Context, machines []site.Machine) error {
	if err := h.look(ctx); err != nil {
		return err
	}
	for _, m := range h.machines {
		if m.Running || !slices.ContainsFunc(machines, func(wanted site.Machine) bool { return wanted.Name == m.Name }) {
			continue
		}
		if err := h.libvirt.Start(ctx, m.UUID); err != nil {
			return err
		}
	}
	return nil
}

// MACs returns the address of each machine's card in the machines' network.
func (h *Host) MACs(machines []site.Machine) map[string]string {
	all := map[string]string{}
	for _, m := range machines {
		all[m.Name] = h.mac(m.Name, "machines")
	}
	return all
}

// keep makes an empty disk if there is none. The machine can be a new one for an old site.
func (h *Host) keep(ctx context.Context, path string, size site.Count) error {
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return h.create(ctx, path, size)
}

// create makes an empty disk, or one that only holds what differs from another.
func (h *Host) create(ctx context.Context, path string, size site.Count, base ...string) error {
	part := path + ".part"
	args := slices.Concat([]string{"qemu-img", "create", "-q", "-f", "qcow2"}, base, []string{part, fmt.Sprintf("%dG", size)})
	if err := h.system.Run(ctx, run.Cmd{Args: args}); err != nil {
		return err
	}
	return os.Rename(part, path)
}

// cards returns the network cards of a machine, as the host makes them and as the
// machine sets them up.
func (h *Host) cards(m site.Machine) (outside []libvirt.Card, inside []seed.Card) {
	s := h.site
	machines := seed.Card{Name: "machines", MAC: h.mac(m.Name, "machines"), Address: netip.PrefixFrom(m.Address.Addr, s.Network.Machines.Bits())}
	outside = []libvirt.Card{{MAC: machines.MAC, Network: s.Name}}
	if m.Address != s.Services.Gateway || !s.Runs("router") {
		machines.Router = s.Server("router").Addr
		machines.DNS = []netip.Addr{s.Server("dns").Addr}
		if m.Address.Addr == machines.DNS[0] {
			machines.DNS = h.DNS() // it can't ask itself before it is set up
		}
		return outside, []seed.Card{machines}
	}
	uplink := seed.Card{Name: "uplink", MAC: h.mac(m.Name, "uplink"), DNS: h.DNS()}
	if u := s.Network.Uplink; u.Gateway.IsValid() {
		uplink.Address, uplink.Router = netip.PrefixFrom(u.Gateway.Addr, u.Network.Bits()), u.Router.Addr
	}
	way := libvirt.Card{MAC: uplink.MAC}
	if name := h.Uplink(); h.system.exists("sys/class/net/" + name + "/bridge") {
		way.Bridge = name
	} else {
		way.Direct = name
	}
	return append(outside, way), []seed.Card{machines, uplink}
}

// fixed returns bytes that are always the same for the same words on this host, and
// others on every other host. They don't tell the host's id, which is nobody's business.
func (h *Host) fixed(words ...string) []byte {
	sum := hmac.New(sha256.New, []byte(h.system.read("etc/machine-id")))
	sum.Write([]byte("nautikon/" + h.site.Name + "/" + strings.Join(words, "/")))
	return sum.Sum(nil)
}

func (h *Host) mac(words ...string) string {
	b := h.fixed(words...)
	return fmt.Sprintf("52:54:00:%02x:%02x:%02x", b[0], b[1], b[2])
}

func (h *Host) uuid(machine string) string { return uuid(h.fixed(machine)) }

// uuid makes one of a sum.
func uuid(b []byte) string {
	b[6], b[8] = b[6]&0x0f|0x80, b[8]&0x3f|0x80 // version 8: whoever makes it says what it means
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// folder makes a folder in the one for the machines' disks. QEMU gets to a file in it
// whose name it knows, and sees nothing else.
func folder(path string) error {
	const mode = 0o711
	for _, dir := range []string{filepath.Dir(path), path} {
		if _, err := os.Stat(dir); err == nil {
			continue
		}
		// The umask can take rights away.
		if err := errors.Join(os.Mkdir(dir, mode), os.Chmod(dir, mode)); err != nil {
			return err
		}
	}
	return nil
}

// write makes a file. At no time is there half of it.
func write(path string, mode fs.FileMode, content func(io.Writer) error) error {
	part := path + ".part"
	if err := os.Remove(part); err != nil && !errors.Is(err, fs.ErrNotExist) { // of a run that was killed
		return err
	}
	file, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = content(file)
	if err = errors.Join(err, file.Chmod(mode), file.Sync(), file.Close()); err == nil {
		err = os.Rename(part, path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(part))
	}
	return nil
}
