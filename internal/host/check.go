package host

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/jwillson/nautikon/internal/libvirt"
	"github.com/jwillson/nautikon/internal/site"
)

// Finding is one thing that a site needs from this host.
type Finding struct {
	Need  string
	Err   error // nil if it is there. Otherwise it says what helps.
	Minor bool  // everything works without it, only not as well
}

const gib = 1 << 30

// forTheHost is the memory in GiB that stays for the host itself, and for what
// QEMU needs beside the machines' own memory.
const forTheHost = 4

// Examine looks for everything that a site needs from this host, and changes
// nothing. It looks for as much as it can, whatever is missing.
func Examine(ctx context.Context, s System, site *site.Site) (*Host, []Finding) {
	h := &Host{system: s, libvirt: libvirt.Host{Run: s.Run}, site: site}
	kvm := s.kvm()
	all := []Finding{
		{Need: "KVM, which runs the machines", Err: kvm},
		{Need: "systemd, which runs the power control", Err: s.systemd()},
		{Need: "the programs virsh, qemu-img, git and ssh", Err: s.programs("virsh", "qemu-img", "git", "ssh")},
		{Need: "sops, which encrypts the site's secrets", Err: s.sops()},
		{Need: "an image for the clusters' machines, or ktistes, which builds one", Err: h.canStart(ctx)},
	}
	if h.Installing(ctx) {
		all = append(all, Finding{Need: "koptes, which makes the temporary cluster", Err: s.koptes()})
	}
	known := false // what libvirt has
	if s.Find("virsh") {
		err := h.look(ctx)
		known = err == nil
		all = append(all, Finding{Need: "libvirt, and the right to use it", Err: err})
	}
	if known && kvm == nil { // without it, libvirt says nothing about the rest
		all = append(all, Finding{Need: "QEMU with KVM and UEFI firmware", Err: h.uefi(ctx)})
	}
	disks := h.disks()
	all = append(all,
		Finding{Need: "a folder for the machines' disks", Err: h.folder(ctx, known)},
		Finding{Need: "room for those disks", Err: h.room()},
		Finding{Need: "memory for the machines", Err: h.memory()},
		Finding{Need: "the disks of the host that the machines get", Err: disks},
		Finding{Need: "a way to the internet for the gateway", Err: h.uplink()},
		Finding{Need: "DNS servers that the gateway can ask", Err: h.dns()},
	)
	if known {
		all = append(all,
			Finding{Need: "a network that only the machines use", Err: h.network()},
			Finding{Need: "names that no other virtual machine has", Err: h.names()},
		)
	}
	if disks == nil {
		all = append(all, Finding{Need: "disks that don't fail together", Err: h.together(), Minor: true})
	}
	return h, append(all, Finding{Need: "KVM without a fault that costs the machines time", Err: s.fault(), Minor: true})
}

func (s System) kvm() error {
	if s.exists("dev/kvm") {
		return nil
	}
	flags := strings.Fields(s.read("proc/cpuinfo"))
	for flag, module := range map[string]string{"vmx": "kvm_intel", "svm": "kvm_amd"} {
		if slices.Contains(flags, flag) {
			return fmt.Errorf("KVM isn't loaded. To load it:\n  sudo modprobe %s", module)
		}
	}
	return errors.New("the processor offers no virtualization. Switch on VT-x, or AMD-V (also called SVM), in the computer's firmware settings. If this is a virtual machine itself, its host has to allow nested virtualization")
}

func (s System) systemd() error {
	if s.exists("run/systemd/system") {
		return nil
	}
	return errors.New("systemd doesn't run here. nautikon needs a Linux that starts with it, such as Ubuntu, Debian, Fedora or Arch")
}

func (s System) programs(names ...string) error {
	return s.lacks(slices.DeleteFunc(names, s.Find)...)
}

// lacks is the error for programs and packages that are missing.
func (s System) lacks(names ...string) error {
	if len(names) == 0 {
		return nil
	}
	var systems []string
	for line := range strings.Lines(s.read("etc/os-release")) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		if key == "ID" || key == "ID_LIKE" {
			systems = append(systems, strings.Fields(strings.Trim(value, `"'`))...)
		}
	}
	install := " Install libvirt, QEMU, UEFI firmware for it (OVMF), git, ssh and the program setfacl"
	for system, command := range map[string]string{
		"debian": "apt install libvirt-daemon-system libvirt-clients qemu-system-x86 qemu-utils ovmf acl git openssh-client",
		"fedora": "dnf install libvirt qemu-kvm qemu-img edk2-ovmf acl git openssh-clients",
		"arch":   "pacman -S --needed libvirt qemu-base edk2-ovmf acl git openssh",
	} {
		if slices.Contains(systems, system) {
			install = " To install all that nautikon needs:\n  sudo " + command
		}
	}
	return fmt.Errorf("%s: not found.%s", strings.Join(names, ", "), install)
}

func (s System) sops() error {
	if s.Find("sops") {
		return nil
	}
	return errors.New("sops: not found. Get version 3.13 or later from https://github.com/getsops/sops/releases")
}

func (s System) koptes() error {
	if s.Find("koptes") {
		return nil
	}
	return errors.New("koptes: not found. Get it from https://github.com/jwillson/koptes/releases")
}

// explain adds what helps to an error of libvirt's.
func (s System) explain(err error) error {
	text := err.Error()
	units := ""
	switch {
	case strings.Contains(text, "/libvirt-sock'"):
		units = "libvirtd.socket"
	case strings.Contains(text, "/virtqemud-sock'"), strings.Contains(text, "/virtnetworkd-sock'"):
		units = "virtqemud.socket virtnetworkd.socket"
	}
	if strings.Contains(text, "Permission denied") || strings.Contains(text, "authenticat") || strings.Contains(text, "access denied") {
		return fmt.Errorf("%w\nThis user may not use libvirt. To change that, run this and then log in again:\n  sudo usermod -aG libvirt $USER", err)
	}
	if units == "" {
		return err
	}
	if !s.exists("usr/lib/systemd/system/" + strings.Fields(units)[0]) {
		return s.lacks("libvirt")
	}
	return fmt.Errorf("%w\nlibvirt isn't running. To start it, now and whenever the computer starts:\n  sudo systemctl enable --now %s", err, units)
}

func (h *Host) uefi(ctx context.Context) error {
	found, err := h.libvirt.UEFI(ctx)
	switch {
	case err != nil && strings.Contains(err.Error(), "unable to find any emulator"):
		return h.system.lacks("QEMU")
	case err != nil:
		return err
	case !found:
		return h.system.lacks("UEFI firmware")
	}
	return nil
}

// folder says whether nautikon can write to the folder for the disks, and QEMU can
// get there.
func (h *Host) folder(ctx context.Context, known bool) error {
	dir := h.site.Host.Images
	info, err := os.Stat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%s isn't there. To make it:\n  sudo install -d -o $USER -m 0711 %[1]s", dir)
	case err != nil:
		return err
	case !info.IsDir():
		return fmt.Errorf("%s is not a folder", dir)
	}
	const write, enter = 2, 1
	if err := syscall.Access(dir, write|enter); err != nil {
		return fmt.Errorf("this user can't write to %s. If it is only for nautikon, this changes it:\n  sudo chown $USER %[1]s", dir)
	}
	if !known {
		return nil
	}
	return h.access(ctx)
}

// room says whether the machines' own disks fit, also when all of them are full.
func (h *Host) room() error {
	var need int64
	for _, m := range h.wanted() {
		for name, size := range map[string]site.Count{"system": m.SystemDiskGiB, "data": m.DataDiskGiB} {
			need += int64(size) * gib
			if info, err := os.Stat(h.disk(m.Name, name)); err == nil {
				need -= info.Sys().(*syscall.Stat_t).Blocks * 512
			}
		}
	}
	// A folder that isn't there yet will be on the same disk as the one above it.
	dir := h.site.Host.Images
	for ; dir != "/"; dir = filepath.Dir(dir) {
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			break
		}
	}
	free, err := h.system.Free(dir)
	if err != nil {
		return err
	}
	if free < need {
		return fmt.Errorf("the machines' own disks can grow by %d GiB together, and only %d GiB are free in %s. Use a larger disk, or make system_disk_gib and data_disk_gib smaller", (need+gib-1)/gib, free/gib, dir)
	}
	return nil
}

func (h *Host) memory() error {
	need := 0
	for _, m := range h.wanted() {
		need += int(m.MemoryGiB)
	}
	var total int // KiB
	for line := range strings.Lines(h.system.read("proc/meminfo")) {
		if _, err := fmt.Sscanf(line, "MemTotal: %d kB", &total); err == nil {
			break
		}
	}
	if has := total >> 20; has < need+forTheHost {
		return fmt.Errorf("the machines get %d GiB together, and the host itself needs about %d GiB, but it has only %d GiB. Make memory_gib smaller, or leave out machines", need, forTheHost, has)
	}
	return nil
}

func (h *Host) names() error {
	var errs []error
	wanted := append(h.wanted(), h.site.Temporary().Machines...)
	for _, m := range h.machines {
		if !h.owns(m) && slices.ContainsFunc(wanted, func(w site.Machine) bool { return w.Name == m.Name }) {
			errs = append(errs, fmt.Errorf("another virtual machine is called %s, and nautikon leaves it alone. Rename it, or the one in the site file", m.Name))
		}
	}
	return errors.Join(errs...)
}

// fault looks for a wrong counter in KVM. Since Linux 6.18 it makes the kernel
// throw away the page tables of a machine once a minute, until 31adfe155db6 in 7.4.
func (s System) fault() error {
	const parameters = "sys/module/kvm/parameters/nx_huge_pages"
	version := s.read("proc/sys/kernel/osrelease")
	var major, minor int
	if _, err := fmt.Sscanf(version, "%d.%d", &major, &minor); err != nil {
		return nil // nobody knows, so there is nothing to say
	}
	number := major*1000 + minor
	if number < 6018 || number >= 7004 || s.read(parameters) != "Y" || s.read(parameters+"_recovery_ratio") == "0" {
		return nil
	}
	return fmt.Errorf("the kernel of this host, %s, has a fault: once a minute, KVM forgets where the machines' memory is, and finding out again costs them time. Linux 7.4 repairs it. This avoids it, now and after each start:\n"+
		"  echo 0 | sudo tee /%s_recovery_ratio\n"+
		"  echo options kvm nx_huge_pages_recovery_ratio=0 | sudo tee /etc/modprobe.d/nautikon.conf", version, parameters)
}
