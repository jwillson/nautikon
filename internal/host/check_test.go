package host_test

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/libvirt/virttest"
	"github.com/jwillson/nautikon/internal/run"
)

// What /etc/os-release says on some systems.
const (
	fedora  = "NAME=\"Fedora Linux\"\nID=fedora\nVERSION_ID=45\n"
	rocky   = "ID=\"rocky\"\nID_LIKE=\"rhel centos fedora\"\n"
	cachyOS = "NAME=\"CachyOS Linux\"\nID=cachyos\nID_LIKE=arch\n"
	nixOS   = "ID=nixos\n"
)

// world is a host for the example site on which nothing is missing.
type world struct {
	t *testing.T
	*hosttest.World
}

func newWorld(t *testing.T) *world {
	t.Helper()
	return &world{t, hosttest.New(t)}
}

// examine returns what is wrong, and the same for what is only worse than it could be.
func (w *world) examine() (missing, worse []error) {
	w.t.Helper()
	_, findings := host.Examine(w.t.Context(), w.System(), w.Site)
	for _, f := range findings {
		if f.Need == "" {
			w.t.Errorf("a finding doesn't say what it is about: %+v", f)
		}
		if f.Err != nil && f.Minor {
			worse = append(worse, f.Err)
		} else if f.Err != nil {
			missing = append(missing, f.Err)
		}
	}
	for _, call := range w.Virsh.Calls {
		switch command, _, _ := strings.Cut(call, " "); command {
		case "list", "dumpxml", "net-list", "net-dumpxml", "domcapabilities", "capabilities":
		default:
			w.t.Errorf("virsh got %q, which can change something", call)
		}
	}
	return missing, worse
}

// machine is the XML of a virtual machine.
func machine(name string, disks ...string) string {
	text := "<domain type='test'><name>" + name + "</name><memory>1024</memory><os><type>hvm</type></os><devices>"
	for i, disk := range disks {
		kind, attribute := "file", "file"
		if strings.HasPrefix(disk, "/dev/") {
			kind, attribute = "block", "dev"
		}
		text += fmt.Sprintf("<disk type='%s' device='disk'><source %s='%s'/><target dev='vd%c' bus='virtio'/></disk>", kind, attribute, disk, 'a'+i)
	}
	return text + "</devices></domain>"
}

// Each of these hosts lacks one thing. What virsh says is from real ones.
func TestExamineNamesWhatHelps(t *testing.T) {
	const (
		apt, dnf, pacman = "\n  sudo apt install ", "\n  sudo dnf install ", "\n  sudo pacman -S --needed "
		enable           = "\n  sudo systemctl enable --now "
		noLibvirt        = "error: failed to connect to the hypervisor\nerror: "
		noSocket         = noLibvirt + "Failed to connect socket to '/var/run/libvirt/libvirt-sock': "
		noNewSocket      = noLibvirt + "Failed to connect socket to '/var/run/libvirt/virtqemud-sock': "
		noEmulator       = "error: failed to get emulator capabilities\nerror: "
		object           = "/dev/disk/by-id/ata-EXAMPLE_OBJECT"
	)
	refuse := func(w *world, command, says string) { w.Refused, w.Says = command, says }
	noKVM := func(w *world, flags string) {
		w.File("proc/cpuinfo", "processor\t: 0\nflags\t\t: "+flags+"\nbugs\t\t:\n")
		delete(w.Files, "dev/kvm")
		refuse(w, "domcapabilities", noEmulator+"invalid argument: the accel 'kvm' is not supported by '/usr/bin/qemu-system-x86_64' on this host")
	}
	for name, tt := range map[string]struct {
		plant func(*world)
		want  []string // in the only error; none for a host on which nothing is missing
	}{
		"nothing": {func(*world) {}, nil},

		// These look like a lack, and are none.
		"nothing, with a disk from an old ZFS pool": {
			func(w *world) {
				w.File("run/udev/data/b8:49", "E:ID_FS_LABEL=old\nE:ID_FS_TYPE=zfs_member\n")
				w.File("proc/spl/kstat/zfs/tank/state", "ONLINE\n")
			}, nil,
		},
		"nothing, with a second way to the internet": {
			func(w *world) {
				w.File("proc/net/route", hosttest.Routes+"wlp3s0\t00000000\t0108A8C0\t0003\t0\t0\t600\t00000000\t0\t0\t0\n")
			}, nil,
		},
		"nothing, with a route that is off": {
			func(w *world) {
				w.File("proc/net/route", hosttest.Routes+"tun0\t800200C0\t00000000\t0000\t0\t0\t0\t80FFFFFF\t0\t0\t0\n")
			}, nil,
		},
		"nothing, with a card only for the gateway": {
			func(w *world) {
				w.Edit("uplink: {network", "uplink: {interface: enp9s0, network")
				w.File("sys/class/net/enp9s0/type", "1\n")
			}, nil,
		},
		"nothing, with a router of the site's own": {
			func(w *world) {
				w.Edit("  gateway: 192.0.2.1  # router, dhcp, dns, time, git, images and watchdog, which notices when alerts stop\n",
					"  existing: {router: 192.0.2.3, dhcp: 192.0.2.3, dns: 192.0.2.3, time: 192.0.2.3, git: 'https://git.example.org/a.git', images: 'http://images.example.org'}\n")
				w.File("proc/net/route", "")
			}, nil,
		},

		"nothing, with a gateway behind a router of the site's own": {
			func(w *world) {
				w.Edit("  # What the site has already", "  existing: {router: 192.0.2.3}\n  # What the site has already")
				w.File("proc/net/route", "")
			}, nil,
		},

		"KVM, on Intel":         {func(w *world) { noKVM(w, "fpu vmx ssse3") }, []string{"\n  sudo modprobe kvm_intel"}},
		"KVM, on AMD":           {func(w *world) { noKVM(w, "fpu svm ssse3") }, []string{"\n  sudo modprobe kvm_amd"}},
		"KVM, by the processor": {func(w *world) { noKVM(w, "fpu ssse3") }, []string{"firmware settings", "nested"}},

		"systemd":             {func(w *world) { delete(w.Files, "run/systemd/system/init.scope") }, []string{"systemd doesn't run here"}},
		"virsh":               {func(w *world) { w.Program = "virsh" }, []string{"virsh: not found", apt, " libvirt-clients "}},
		"qemu-img":            {func(w *world) { w.Program = "qemu-img" }, []string{"qemu-img: not found", apt, " qemu-utils "}},
		"git":                 {func(w *world) { w.Program = "git" }, []string{"git: not found", apt, " git "}},
		"ssh":                 {func(w *world) { w.Program = "ssh" }, []string{"ssh: not found", apt, " openssh-client"}},
		"ssh on Rocky":        {func(w *world) { w.Program = "ssh"; w.File("etc/os-release", rocky) }, []string{"ssh: not found", dnf, " openssh-clients"}},
		"ssh on CachyOS":      {func(w *world) { w.Program = "ssh"; w.File("etc/os-release", cachyOS) }, []string{"ssh: not found", pacman, " openssh"}},
		"qemu-img on Rocky":   {func(w *world) { w.Program = "qemu-img"; w.File("etc/os-release", rocky) }, []string{"qemu-img: not found", dnf, " qemu-img "}},
		"qemu-img on CachyOS": {func(w *world) { w.Program = "qemu-img"; w.File("etc/os-release", cachyOS) }, []string{"qemu-img: not found", pacman, " qemu-base "}},
		"qemu-img on another": {func(w *world) { w.Program = "qemu-img"; w.File("etc/os-release", nixOS) }, []string{"qemu-img: not found", "libvirt", "QEMU", "OVMF"}},
		"sops":                {func(w *world) { w.Program = "sops" }, []string{"sops: not found", "https://github.com/getsops/sops"}},
		"koptes":              {func(w *world) { w.Program = "koptes" }, []string{"koptes: not found", "https://github.com/jwillson/koptes"}},

		"an image, or ktistes": {
			func(w *world) { w.Program = "ktistes" },
			[]string{"ktistes: not found", "https://github.com/jwillson/ktistes", "name it in the site file, as image"},
		},
		"nothing, with an image that ktistes has built": {
			func(w *world) {
				w.Program = "ktistes"
				w.built("1.38.0", w.t.TempDir())
			}, nil,
		},
		"an image with the site's version": {
			func(w *world) {
				w.Program = "ktistes"
				w.built("1.37.4", w.t.TempDir())
			},
			[]string{"ktistes: not found"},
		},
		"nothing, with an image of the site's own": {
			func(w *world) {
				w.Program = "ktistes"
				w.itsOwn("1.38.0")
			}, nil,
		},
		"an image of the site's own with its version": {
			func(w *world) { w.itsOwn("1.37.4") },
			[]string{"node-v1.2.0.qcow2 has Kubernetes v1.37.4, and the site file says v1.38.0"},
		},
		"an image of the site's own, whole": {
			func(w *world) { w.remove(strings.TrimSuffix(w.itsOwn("1.38.0"), ".qcow2") + ".sha256") },
			[]string{"node-v1.2.0.sha256: no such file or directory"},
		},
		"an image that fits on every disk": {
			func(w *world) {
				w.qemuImg("resize", "-q", w.itsOwn("1.38.0"), "40448M")
				w.Edit("192.0.2.61, cpus: 4, memory_gib: 8, system_disk_gib: 40", "192.0.2.61, cpus: 4, memory_gib: 8, system_disk_gib: 39")
			},
			[]string{"the image's disk has 40 GiB, and that of platform-0 only 39. Make its system_disk_gib larger"},
		},
		"disks for the image that ktistes will build": {
			func(w *world) {
				w.Edit("192.0.2.43, cpus: 4, memory_gib: 8, system_disk_gib: 40", "192.0.2.43, cpus: 4, memory_gib: 8, system_disk_gib: 7")
			},
			[]string{"the image's disk has 8 GiB, and that of management-2 only 7"},
		},

		"libvirt": {func(w *world) { refuse(w, "list", noSocket+"No such file or directory") }, []string{"libvirt: not found", apt, " libvirt-daemon-system "}},
		"libvirt on Fedora": {
			func(w *world) {
				refuse(w, "list", noNewSocket+"No such file or directory")
				w.File("etc/os-release", fedora)
			},
			[]string{"libvirt: not found", dnf, " libvirt "},
		},
		"a running libvirt": {
			func(w *world) {
				refuse(w, "list", noSocket+"Connection refused")
				w.File("usr/lib/systemd/system/libvirtd.socket", "")
			},
			[]string{enable + "libvirtd.socket"},
		},
		"the half of libvirt that has the networks": {
			func(w *world) {
				refuse(w, "net-list", "error: Failed to list networks\nerror: Failed to connect socket to '/var/run/libvirt/virtnetworkd-sock': No such file or directory")
				w.File("usr/lib/systemd/system/virtqemud.socket", "")
			},
			[]string{enable + "virtqemud.socket virtnetworkd.socket"},
		},
		"the right to use libvirt": {
			func(w *world) { refuse(w, "list", noSocket+"Permission denied") },
			[]string{"\n  sudo usermod -aG libvirt $USER", "log in again"},
		},
		"the right to use libvirt, with polkit": {
			func(w *world) {
				refuse(w, "list", noLibvirt+"authentication unavailable: no polkit agent available to authenticate action 'org.libvirt.unix.manage'")
			},
			[]string{"\n  sudo usermod -aG libvirt $USER", "log in again"},
		},
		"something else": {func(w *world) { refuse(w, "list", "error: Disk quota exceeded") }, []string{"Disk quota exceeded"}},

		"UEFI": {func(w *world) { w.Virsh.Firmware = []string{"bios"} }, []string{"UEFI firmware: not found", apt, " ovmf "}},
		"QEMU": {
			func(w *world) {
				refuse(w, "domcapabilities", noEmulator+"unsupported configuration: unable to find any emulator to serve 'x86_64' architecture")
			},
			[]string{"QEMU: not found", apt, " qemu-system-x86 "},
		},

		"room":   {func(w *world) { w.Free = 579 << 30 }, []string{"580 GiB", "579 GiB are free"}},
		"memory": {func(w *world) { w.File("proc/meminfo", "MemTotal:       120000000 kB\n") }, []string{"116 GiB", "114 GiB"}},

		"memory for itself": {func(w *world) { w.File("proc/meminfo", "MemTotal:       124000000 kB\n") }, []string{"116 GiB", "about 4 GiB", "118 GiB"}},

		"a disk":              {func(w *world) { delete(w.Files, object[1:]) }, []string{object + ", for storage-object-0: the host has no such disk", "ls -l /dev/disk/by-id"}},
		"a file that is none": {func(w *world) { w.Link(object[1:], "../../null") }, []string{object, "the host has no such disk"}},
		"a disk that isn't mounted": {
			func(w *world) {
				w.File("proc/self/mountinfo", "34 2 8:1 / / rw shared:1 - ext4 /dev/sda1 rw\n40 34 8:50 / /srv/old\\040photos rw shared:2 - xfs /dev/sdd2 rw\n")
			},
			[]string{object + ", for storage-object-0: the host uses it", "sdd2 is mounted at /srv/old photos"},
		},
		"a disk without swap": {
			func(w *world) {
				w.File("proc/swaps", "Filename\t\t\t\tType\n/dev/sdd1                               partition\t8388604\t0\t-2\n")
			},
			[]string{object, "the host uses it", "sdd1 is swap"},
		},
		"a disk outside of a RAID or LVM": {
			func(w *world) { w.Link("sys/devices/pci0/block/sdd/holders/md0", "../../../../virtual/block/md0") },
			[]string{object, "the host uses it", "sdd belongs to md0"},
		},
		"a disk outside of a btrfs": {
			func(w *world) {
				w.Link("sys/fs/btrfs/00000000-0000-4000-8000-000000000001/devices/sdd1", "../../../../devices/pci0/block/sdd/sdd1")
			},
			[]string{object, "the host uses it", "sdd1 belongs to a btrfs"},
		},
		"a disk outside of a ZFS pool": {
			func(w *world) {
				w.File("run/udev/data/b8:49", "S:disk/by-id/x\nE:ID_FS_LABEL=tank\nE:ID_FS_TYPE=zfs_member\n")
				w.File("proc/spl/kstat/zfs/tank/state", "ONLINE\n")
			},
			[]string{object, "the host uses it", "sdd1 belongs to the ZFS pool tank"},
		},
		"a disk that no other machine has": {
			func(w *world) {
				w.Virsh = virttest.New(w.t, machine("photos", "/dev/disk/by-id/wwn-0x1"))
				w.Link("dev/disk/by-id/wwn-0x1", "../../sdd")
			},
			[]string{object, "the virtual machine photos has it"},
		},
		"a disk for each": {
			func(w *world) { w.Link("dev/disk/by-id/ata-EXAMPLE_OBJECT_1", "../../sdd") },
			[]string{object + "_1, for storage-object-1: it is the same as " + object + ", for storage-object-0"},
		},
		"a disk that isn't part of another": {
			func(w *world) { w.Link("dev/disk/by-id/ata-EXAMPLE_OBJECT_1", "../../sdd1") },
			[]string{object + "_1, for storage-object-1: it is a part of " + object + ", for storage-object-0"},
		},

		"a disk that doesn't contain another": {
			func(w *world) {
				w.Link(object[1:], "../../sdd1")
				w.Link("dev/disk/by-id/ata-EXAMPLE_OBJECT_1", "../../sdd")
			},
			[]string{object + "_1, for storage-object-1: a part of it is " + object + ", for storage-object-0"},
		},

		"a network of its own": {
			func(w *world) {
				w.File("proc/net/route", hosttest.Routes+"tun0\t800200C0\t00000000\t0001\t0\t0\t0\t80FFFFFF\t0\t0\t0\n")
			},
			[]string{"192.0.2.0/24", "192.0.2.128/25", "tun0"},
		},
		"a network with the site's name": {
			func(w *world) {
				w.Virsh = virttest.New(w.t, `<network><name>example</name><forward mode='nat'/><bridge name='virbr0'/><ip address='198.51.100.1' prefix='24'/></network>`)
			},
			[]string{"libvirt has another network called example"},
		},

		"a network without services": {
			func(w *world) {
				w.Virsh = virttest.New(w.t, `<network><name>example</name><bridge name='virbr0'/><ip address='192.0.2.2' prefix='24'/></network>`)
			},
			[]string{"libvirt has another network called example"},
		},
		"a network with the host's address": {
			func(w *world) {
				w.Virsh = virttest.New(w.t, `<network><name>example</name><bridge name='virbr0'/><dns enable='no'/><ip address='192.0.2.3' prefix='24'/></network>`)
			},
			[]string{"libvirt has another network called example"},
		},

		"a way to the internet": {
			func(w *world) { w.File("proc/net/route", strings.SplitAfter(hosttest.Routes, "\n")[0]) },
			[]string{"network.uplink.interface"},
		},
		"the named network card": {
			func(w *world) { w.Edit("uplink: {network", "uplink: {interface: enp9s0, network") },
			[]string{"network.uplink.interface", "the host has no network interface enp9s0"},
		},
		"a cable": {
			func(w *world) {
				w.File("proc/net/route", strings.ReplaceAll(hosttest.Routes, "enp1s0", "wlp3s0"))
				w.File("sys/class/net/wlp3s0/type", "1\n")
				w.File("sys/class/net/wlp3s0/phy80211/name", "phy0\n")
			},
			[]string{"wlp3s0 is a Wi-Fi card", "network.uplink.interface"},
		},
		"a real network card": {
			func(w *world) { w.File("sys/class/net/enp1s0/type", "65534\n") },
			[]string{"enp1s0 is not an Ethernet interface", "network.uplink.interface"},
		},
		"a card that isn't in a bridge": {
			func(w *world) {
				w.Edit("uplink: {network", "uplink: {interface: enp1s0, network")
				w.Link("sys/class/net/enp1s0/master", "../br0")
				w.File("sys/class/net/enp1s0/brport/state", "3\n")
			},
			[]string{"enp1s0 belongs to the bridge br0", "network.uplink.interface: br0"},
		},
		"the right uplink network": {
			func(w *world) {
				w.Edit("uplink: {network: 203.0.113.0/24, router: 203.0.113.1, gateway: 203.0.113.37}", "uplink: {network: 198.19.128.0/24}")
			},
			[]string{"network.uplink.network is 198.19.128.0/24", "enp1s0 is in 203.0.113.0/24"},
		},

		"the right card for the uplink network": {
			func(w *world) {
				w.Edit("uplink: {network", "uplink: {interface: enp9s0, network")
				w.File("sys/class/net/enp9s0/type", "1\n")
				w.File("proc/net/route", hosttest.Routes+"enp9s0\t008013C6\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\nenp9s0\t00000008\t018013C6\t0003\t0\t0\t0\t000000FF\t0\t0\t0\n")
			},
			[]string{"network.uplink.network is 203.0.113.0/24, and enp9s0 is in 198.19.128.0/24. Correct"},
		},

		"a free name, whatever folder is called alike": {
			func(w *world) {
				w.Virsh = virttest.New(w.t, machine("storage-0", w.Site.Host.Images+"-old/machines/storage-0/system.qcow2"))
			},
			[]string{"another virtual machine is called storage-0"},
		},
		"a free name": {
			func(w *world) { w.Virsh = virttest.New(w.t, machine("storage-0", "/srv/other.qcow2")) },
			[]string{"another virtual machine is called storage-0"},
		},
		"a free name for the temporary machine": {
			func(w *world) { w.Virsh = virttest.New(w.t, machine("example-temporary", "/srv/other.qcow2")) },
			[]string{"another virtual machine is called example-temporary"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			tt.plant(w)
			missing, worse := w.examine()
			if len(worse) > 0 {
				t.Errorf("it also says %q", worse)
			}
			if len(missing) != min(1, len(tt.want)) {
				t.Fatalf("%d things are missing: %q", len(missing), missing)
			}
			for _, part := range tt.want {
				if !strings.Contains(missing[0].Error(), part) {
					t.Errorf("the error doesn't say %q: %v", part, missing[0])
				}
			}
			if len(missing) > 0 && strings.Contains(missing[0].Error(), "sudo") != strings.Contains(strings.Join(tt.want, ""), "sudo") {
				t.Errorf("there is another command: %v", missing[0])
			}
		})
	}
}

// Everything works on these hosts, only not as well as it could.
func TestExamineSaysWhatIsWorse(t *testing.T) {
	kernel := func(version, pages, ratio string) func(*world) {
		return func(w *world) {
			w.File("proc/sys/kernel/osrelease", version+"\n")
			w.File("sys/module/kvm/parameters/nx_huge_pages", pages+"\n")
			w.File("sys/module/kvm/parameters/nx_huge_pages_recovery_ratio", ratio+"\n")
		}
	}
	for name, tt := range map[string]struct {
		plant func(*world)
		want  []string
	}{
		"a kernel with the fault":         {kernel("7.0.0-56-generic", "Y", "60"), []string{"7.0.0-56-generic", "nx_huge_pages_recovery_ratio", "sudo"}},
		"the first kernel with the fault": {kernel("6.18.0", "Y", "60"), []string{"6.18.0"}},
		"the last one":                    {kernel("7.3.9-200.fc45.x86_64", "Y", "60"), []string{"7.3.9"}},
		"a kernel before it":              {kernel("6.17.13", "Y", "60"), nil},
		"a kernel with the repair":        {kernel("7.4.0-rc1", "Y", "60"), nil},
		"the fault, avoided":              {kernel("7.0.0-56-generic", "Y", "0"), nil},
		"a processor without the fault":   {kernel("7.0.0-56-generic", "N", "60"), nil},

		"a mirror on one disk": {
			func(w *world) {
				w.Link("dev/disk/by-id/ata-EXAMPLE_HOME_1", "../../sdb1")
				w.Link("dev/disk/by-id/ata-EXAMPLE_HOME_2", "../../sdb2")
			},
			[]string{"both disks of storage-block-0 are on sdb"},
		},
		"a stripe on one disk, which is no less safe": {
			func(w *world) {
				w.Edit("home: {protect: mirror}", "home: {protect: stripe}")
				w.Link("dev/disk/by-id/ata-EXAMPLE_HOME_1", "../../sdb1")
				w.Link("dev/disk/by-id/ata-EXAMPLE_HOME_2", "../../sdb2")
			}, nil,
		},
		"objects on one disk": {
			func(w *world) {
				w.Link("dev/disk/by-id/ata-EXAMPLE_OBJECT_1", "../../dm-0")
				w.Link("dev/disk/by-id/ata-EXAMPLE_OBJECT_2", "../../dm-1")
				for _, name := range []string{"dm-0", "dm-1"} {
					w.Disk(name, "252:"+name[3:])
					w.Link("sys/devices/pci0/block/"+name+"/slaves/sde1", "../../../block/sde/sde1")
				}
			},
			[]string{"storage-object-1 and storage-object-2 keep their data on sde"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			tt.plant(w)
			missing, worse := w.examine()
			if len(missing) > 0 {
				t.Errorf("missing: %q", missing)
			}
			if len(worse) != min(1, len(tt.want)) {
				t.Fatalf("it says %q", worse)
			}
			for _, part := range tt.want {
				if !strings.Contains(worse[0].Error(), part) {
					t.Errorf("it doesn't say %q: %v", part, worse[0])
				}
			}
		})
	}
}

// One lack must not hide the others. Only libvirt's answers are hard to do without.
func TestExamineFindsEverythingAtOnce(t *testing.T) {
	w := newWorld(t)
	w.Program = "sops"
	w.Free = 0
	w.File("proc/meminfo", "MemTotal:       1000 kB\n")
	delete(w.Files, "dev/disk/by-id/ata-EXAMPLE_OBJECT")
	delete(w.Files, "dev/disk/by-id/ata-EXAMPLE_HOME_1")
	w.Refused, w.Says = "list", "error: Permission denied"
	missing, _ := w.examine()
	all := fmt.Sprint(missing)
	for _, part := range []string{"sops", "usermod", "are free", "116 GiB", "ata-EXAMPLE_OBJECT,", "ata-EXAMPLE_HOME_1,"} {
		if !strings.Contains(all, part) {
			t.Errorf("it doesn't say %q: %s", part, all)
		}
	}
}

// After a stop, nautikon has to find the host in order with a part of its own things on it.
func TestWhatNautikonMadeIsNotInTheWay(t *testing.T) {
	w := newWorld(t)
	disks := filepath.Join(w.Site.Host.Images, "machines")
	w.Virsh = virttest.New(t,
		`<network><name>example</name><bridge name='virbr7'/><dns enable='no'/><ip address='192.0.2.2' prefix='24'/></network>`,
		machine("example-gateway", filepath.Join(disks, "example-gateway", "system.qcow2")),
		machine("storage-object-0", filepath.Join(disks, "storage-object-0", "system.qcow2"), "/dev/disk/by-id/ata-EXAMPLE_OBJECT"),
		machine("example-temporary", filepath.Join(w.Site.Host.Images, "temporary", "vms", "example-temporary.qcow2")),
	)
	w.File("proc/net/route", hosttest.Routes+"virbr7\t000200C0\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n")
	// Of the 20 GiB that the gateway's disk can have, it has taken 1 MiB already.
	path := filepath.Join(disks, "example-gateway", "system.qcow2")
	if err := os.MkdirAll(filepath.Dir(path), 0o711); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Write(bytes.Repeat([]byte("nautikon"), 1<<17))
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		t.Fatal(err)
	}
	w.Free = 600<<30 - 1<<20
	if missing, worse := w.examine(); len(missing)+len(worse) > 0 {
		t.Errorf("got %q, %q", missing, worse)
	}
}

func TestTheFolderForTheDisks(t *testing.T) {
	t.Run("isn't there", func(t *testing.T) {
		w := newWorld(t)
		dir := filepath.Join(w.Site.Host.Images, "disks")
		w.Edit("images: "+w.Site.Host.Images, "images: "+dir)
		missing, _ := w.examine()
		if want := "\n  sudo install -d -o $USER -m 0711 " + dir; len(missing) != 1 || !strings.Contains(missing[0].Error(), want) {
			t.Errorf("got %q, want %q", missing, want)
		}
	})
	t.Run("belongs to someone else", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root can write everywhere")
		}
		w := newWorld(t)
		w.Edit("images: "+w.Site.Host.Images, "images: /usr")
		missing, _ := w.examine()
		if want := "\n  sudo chown $USER /usr"; len(missing) != 1 || !strings.Contains(missing[0].Error(), want) {
			t.Errorf("got %q, want %q", missing, want)
		}
	})
	t.Run("is a file", func(t *testing.T) {
		w := newWorld(t)
		path := filepath.Join(w.Site.Host.Images, "file")
		if err := os.WriteFile(path, nil, 0o700); err != nil {
			t.Fatal(err)
		}
		w.Edit("images: "+w.Site.Host.Images, "images: "+path)
		if missing, _ := w.examine(); len(missing) != 1 || !strings.Contains(missing[0].Error(), path+" is not a folder") {
			t.Errorf("got %q", missing)
		}
	})
	// QEMU runs as a user of its own, and many systems close home folders to others.
	t.Run("is a link to one that is closed to QEMU", func(t *testing.T) {
		w := newWorld(t)
		link := filepath.Join(w.Site.Host.Images, "link")
		target := filepath.Join(hosttest.NewFolder(t), "it's closed")
		if err := errors.Join(os.Mkdir(target, 0o700), os.Symlink(target, link)); err != nil {
			t.Fatal(err)
		}
		w.Virsh.QEMU = "+64055:+992"
		w.Edit("images: "+w.Site.Host.Images, "images: "+link)
		missing, _ := w.examine()
		if want := "\n  setfacl -m u:64055:x " + run.Quote(target); len(missing) != 1 || !strings.Contains(missing[0].Error(), want) {
			t.Errorf("got %q, want %q", missing, want)
		}
	})
	t.Run("is closed to QEMU", func(t *testing.T) {
		w := newWorld(t)
		home := filepath.Join(w.Site.Host.Images, "home")
		dir := filepath.Join(home, "disks")
		if err := os.MkdirAll(dir, 0o711); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(home, 0o700); err != nil {
			t.Fatal(err)
		}
		w.Virsh.QEMU = "+64055:+992"
		w.Edit("images: "+w.Site.Host.Images, "images: "+dir)
		missing, _ := w.examine()
		want := "\n  setfacl -m u:64055:x " + run.Quote(home)
		if len(missing) != 1 || !strings.HasSuffix(missing[0].Error(), want) {
			t.Fatalf("got %q, want only %q", missing, want)
		}
		// The command has to help.
		command := strings.TrimSpace(want)
		if err := run.Run(t.Context(), run.Cmd{Args: []string{"sh", "-c", command}}); err != nil {
			t.Fatal(err)
		}
		if missing, _ := w.examine(); len(missing) != 0 {
			t.Errorf("after %s: %q", command, missing)
		}
	})
}

// Which of these a test plants is only known if each one has a name of its own.
func TestEveryNeedHasAName(t *testing.T) {
	_, findings := host.Examine(t.Context(), newWorld(t).System(), newWorld(t).Site)
	names := map[string]bool{}
	for _, f := range findings {
		names[f.Need] = true
	}
	if len(names) != len(findings) {
		t.Errorf("%d findings have only the names %q", len(findings), slices.Sorted(maps.Keys(names)))
	}
}
