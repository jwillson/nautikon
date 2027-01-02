package host_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/libvirt/virttest"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/site"
)

// What /etc/os-release says on some systems.
const (
	ubuntu  = "PRETTY_NAME=\"Ubuntu 26.04 LTS\"\nID=ubuntu\nID_LIKE=debian\n"
	fedora  = "NAME=\"Fedora Linux\"\nID=fedora\nVERSION_ID=45\n"
	rocky   = "ID=\"rocky\"\nID_LIKE=\"rhel centos fedora\"\n"
	cachyOS = "NAME=\"CachyOS Linux\"\nID=cachyos\nID_LIKE=arch\n"
	nixOS   = "ID=nixos\n"
)

// What the kernel says about routes: the host's network card enp1s0 is in
// 203.0.113.0/24, with a router at .1.
const routes = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
	"enp1s0\t00000000\t017100CB\t0003\t0\t0\t100\t00000000\t0\t0\t0\n" +
	"enp1s0\t007100CB\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n"

// world is a host for the example site on which nothing is missing.
type world struct {
	t       *testing.T
	text    string // the site file
	site    *site.Site
	virsh   *virttest.Libvirt
	files   fstest.MapFS
	free    int64  // bytes for the machines' disks
	program string // that is missing
	refused string // the command that virsh refuses
	says    string // and why
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, text: string(site.Example), virsh: virttest.New(t), free: 600 << 30, files: fstest.MapFS{}}
	w.edit("images: /var/lib/nautikon", "images: "+newFolder(t))
	for name, text := range map[string]string{
		"dev/kvm":                      "",
		"etc/machine-id":               "0123456789abcdef0123456789abcdef\n",
		"etc/os-release":               ubuntu,
		"etc/resolv.conf":              "nameserver 203.0.113.53\n",
		"proc/meminfo":                 "MemTotal:       131072000 kB\nMemFree:          100000 kB\n",
		"proc/net/route":               routes,
		"proc/self/mountinfo":          "34 2 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n",
		"proc/swaps":                   "Filename\t\t\t\tType\t\tSize\t\tUsed\t\tPriority\n/dev/sda2                               partition\t8388604\t0\t-2\n",
		"proc/sys/kernel/osrelease":    "7.4.0-10-generic\n",
		"sys/class/net/enp1s0/type":    "1\n",
		"sys/class/net/enp1s0/address": "00:00:5e:00:53:01\n",
	} {
		w.file(name, text)
	}
	w.disk("sda", "8:0", "sda1 8:1", "sda2 8:2")
	for i, id := range []string{"ata-EXAMPLE_HOME_1", "ata-EXAMPLE_HOME_2", "ata-EXAMPLE_OBJECT", "ata-EXAMPLE_OBJECT_1", "ata-EXAMPLE_OBJECT_2", "nvme-EXAMPLE_PLATFORM"} {
		name := "sd" + string(rune('b'+i)) // sdb to sdg
		w.disk(name, fmt.Sprintf("8:%d", 16*(i+1)), fmt.Sprintf("%s1 8:%d", name, 16*(i+1)+1), fmt.Sprintf("%s2 8:%d", name, 16*(i+1)+2))
		w.link("dev/disk/by-id/"+id, "../../"+name)
	}
	return w
}

func (w *world) file(name, text string) { w.files[name] = &fstest.MapFile{Data: []byte(text)} }

func (w *world) link(name, to string) {
	w.files[name] = &fstest.MapFile{Data: []byte(to), Mode: fs.ModeSymlink | 0o777}
}

// disk adds a disk, with partitions, as the kernel shows them.
func (w *world) disk(name, number string, partitions ...string) {
	w.file("sys/devices/pci0/block/"+name+"/dev", number+"\n")
	w.link("sys/class/block/"+name, "../../devices/pci0/block/"+name)
	for _, p := range partitions {
		part, number, _ := strings.Cut(p, " ")
		w.file("sys/devices/pci0/block/"+name+"/"+part+"/dev", number+"\n")
		w.file("sys/devices/pci0/block/"+name+"/"+part+"/partition", "1\n")
		w.link("sys/class/block/"+part, "../../devices/pci0/block/"+name+"/"+part)
	}
}

// edit changes something that is in the site file exactly once.
func (w *world) edit(old, replacement string) {
	w.t.Helper()
	if n := strings.Count(w.text, old); n != 1 {
		w.t.Fatalf("%q is in the site file %d times", old, n)
	}
	w.text = strings.Replace(w.text, old, replacement, 1)
	path := filepath.Join(w.t.TempDir(), "site.yaml")
	if err := os.WriteFile(path, []byte(w.text), 0o600); err != nil {
		w.t.Fatal(err)
	}
	var err error
	if w.site, err = site.Read(path); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) system() host.System {
	return host.System{
		Run: func(ctx context.Context, c run.Cmd) error {
			if c.Args[0] == w.program {
				return errors.New(w.program + ": executable file not found in $PATH")
			}
			if w.refused != "" && slices.Contains(c.Args, w.refused) {
				return &run.ExitError{Code: 1, Message: "virsh: exit status 1\n" + w.says}
			}
			if c.Args[0] != "virsh" {
				return run.Run(ctx, c)
			}
			return w.virsh.Run(ctx, c)
		},
		Find:  func(program string) bool { return program != w.program },
		Get:   http.DefaultClient.Do,
		Files: w.files,
		Free:  func(string) (int64, error) { return w.free, nil },
	}
}

// examine returns what is wrong, and the same for what is only worse than it could be.
func (w *world) examine() (missing, worse []error) {
	w.t.Helper()
	_, findings := host.Examine(w.t.Context(), w.system(), w.site)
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
	for _, call := range w.virsh.Calls {
		switch command, _, _ := strings.Cut(call, " "); command {
		case "list", "dumpxml", "net-list", "net-dumpxml", "domcapabilities", "capabilities":
		default:
			w.t.Errorf("virsh got %q, which can change something", call)
		}
	}
	return missing, worse
}

// newFolder returns a new folder that others can enter, unlike t.TempDir's.
func newFolder(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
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
	refuse := func(w *world, command, says string) { w.refused, w.says = command, says }
	noKVM := func(w *world, flags string) {
		w.file("proc/cpuinfo", "processor\t: 0\nflags\t\t: "+flags+"\nbugs\t\t:\n")
		delete(w.files, "dev/kvm")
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
				w.file("run/udev/data/b8:49", "E:ID_FS_LABEL=old\nE:ID_FS_TYPE=zfs_member\n")
				w.file("proc/spl/kstat/zfs/tank/state", "ONLINE\n")
			}, nil,
		},
		"nothing, with a second way to the internet": {
			func(w *world) {
				w.file("proc/net/route", routes+"wlp3s0\t00000000\t0108A8C0\t0003\t0\t0\t600\t00000000\t0\t0\t0\n")
			}, nil,
		},
		"nothing, with a route that is off": {
			func(w *world) {
				w.file("proc/net/route", routes+"tun0\t800200C0\t00000000\t0000\t0\t0\t0\t80FFFFFF\t0\t0\t0\n")
			}, nil,
		},
		"nothing, with a card only for the gateway": {
			func(w *world) {
				w.edit("uplink: {network", "uplink: {interface: enp9s0, network")
				w.file("sys/class/net/enp9s0/type", "1\n")
			}, nil,
		},
		"nothing, with a router of the site's own": {
			func(w *world) {
				w.edit("  gateway: 192.0.2.1  # router, dhcp, dns, time, git, images and watchdog, which notices when alerts stop\n",
					"  existing: {router: 192.0.2.3, dhcp: 192.0.2.3, dns: 192.0.2.3, time: 192.0.2.3, git: 'ssh://git@git.example.org/a.git', images: 'http://images.example.org'}\n")
				w.file("proc/net/route", "")
			}, nil,
		},

		"nothing, with a gateway behind a router of the site's own": {
			func(w *world) {
				w.edit("  # What the site has already", "  existing: {router: 192.0.2.3}\n  # What the site has already")
				w.file("proc/net/route", "")
			}, nil,
		},

		"KVM, on Intel":         {func(w *world) { noKVM(w, "fpu vmx ssse3") }, []string{"\n  sudo modprobe kvm_intel"}},
		"KVM, on AMD":           {func(w *world) { noKVM(w, "fpu svm ssse3") }, []string{"\n  sudo modprobe kvm_amd"}},
		"KVM, by the processor": {func(w *world) { noKVM(w, "fpu ssse3") }, []string{"firmware settings", "nested"}},

		"virsh":               {func(w *world) { w.program = "virsh" }, []string{"virsh: not found", apt, " libvirt-clients "}},
		"qemu-img":            {func(w *world) { w.program = "qemu-img" }, []string{"qemu-img: not found", apt, " qemu-utils "}},
		"qemu-img on Rocky":   {func(w *world) { w.program = "qemu-img"; w.file("etc/os-release", rocky) }, []string{"qemu-img: not found", dnf, " qemu-img "}},
		"qemu-img on CachyOS": {func(w *world) { w.program = "qemu-img"; w.file("etc/os-release", cachyOS) }, []string{"qemu-img: not found", pacman, " qemu-base "}},
		"qemu-img on another": {func(w *world) { w.program = "qemu-img"; w.file("etc/os-release", nixOS) }, []string{"qemu-img: not found", "libvirt", "QEMU", "OVMF"}},
		"sops":                {func(w *world) { w.program = "sops" }, []string{"sops: not found", "https://github.com/getsops/sops"}},

		"libvirt": {func(w *world) { refuse(w, "list", noSocket+"No such file or directory") }, []string{"libvirt: not found", apt, " libvirt-daemon-system "}},
		"libvirt on Fedora": {
			func(w *world) {
				refuse(w, "list", noNewSocket+"No such file or directory")
				w.file("etc/os-release", fedora)
			},
			[]string{"libvirt: not found", dnf, " libvirt "},
		},
		"a running libvirt": {
			func(w *world) {
				refuse(w, "list", noSocket+"Connection refused")
				w.file("usr/lib/systemd/system/libvirtd.socket", "")
			},
			[]string{enable + "libvirtd.socket"},
		},
		"the half of libvirt that has the networks": {
			func(w *world) {
				refuse(w, "net-list", "error: Failed to list networks\nerror: Failed to connect socket to '/var/run/libvirt/virtnetworkd-sock': No such file or directory")
				w.file("usr/lib/systemd/system/virtqemud.socket", "")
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

		"UEFI": {func(w *world) { w.virsh.Firmware = []string{"bios"} }, []string{"UEFI firmware: not found", apt, " ovmf "}},
		"QEMU": {
			func(w *world) {
				refuse(w, "domcapabilities", noEmulator+"unsupported configuration: unable to find any emulator to serve 'x86_64' architecture")
			},
			[]string{"QEMU: not found", apt, " qemu-system-x86 "},
		},

		"room":   {func(w *world) { w.free = 599 << 30 }, []string{"600 GiB", "599 GiB are free"}},
		"memory": {func(w *world) { w.file("proc/meminfo", "MemTotal:       120000000 kB\n") }, []string{"116 GiB", "114 GiB"}},

		"memory for itself": {func(w *world) { w.file("proc/meminfo", "MemTotal:       124000000 kB\n") }, []string{"116 GiB", "about 4 GiB", "118 GiB"}},

		"a disk":              {func(w *world) { delete(w.files, object[1:]) }, []string{object + ", for storage-object-0: the host has no such disk", "ls -l /dev/disk/by-id"}},
		"a file that is none": {func(w *world) { w.link(object[1:], "../../null") }, []string{object, "the host has no such disk"}},
		"a disk that isn't mounted": {
			func(w *world) {
				w.file("proc/self/mountinfo", "34 2 8:1 / / rw shared:1 - ext4 /dev/sda1 rw\n40 34 8:50 / /srv/old\\040photos rw shared:2 - xfs /dev/sdd2 rw\n")
			},
			[]string{object + ", for storage-object-0: the host uses it", "sdd2 is mounted at /srv/old photos"},
		},
		"a disk without swap": {
			func(w *world) {
				w.file("proc/swaps", "Filename\t\t\t\tType\n/dev/sdd1                               partition\t8388604\t0\t-2\n")
			},
			[]string{object, "the host uses it", "sdd1 is swap"},
		},
		"a disk outside of a RAID or LVM": {
			func(w *world) { w.link("sys/devices/pci0/block/sdd/holders/md0", "../../../../virtual/block/md0") },
			[]string{object, "the host uses it", "sdd belongs to md0"},
		},
		"a disk outside of a btrfs": {
			func(w *world) {
				w.link("sys/fs/btrfs/00000000-0000-4000-8000-000000000001/devices/sdd1", "../../../../devices/pci0/block/sdd/sdd1")
			},
			[]string{object, "the host uses it", "sdd1 belongs to a btrfs"},
		},
		"a disk outside of a ZFS pool": {
			func(w *world) {
				w.file("run/udev/data/b8:49", "S:disk/by-id/x\nE:ID_FS_LABEL=tank\nE:ID_FS_TYPE=zfs_member\n")
				w.file("proc/spl/kstat/zfs/tank/state", "ONLINE\n")
			},
			[]string{object, "the host uses it", "sdd1 belongs to the ZFS pool tank"},
		},
		"a disk that no other machine has": {
			func(w *world) {
				w.virsh = virttest.New(w.t, machine("photos", "/dev/disk/by-id/wwn-0x1"))
				w.link("dev/disk/by-id/wwn-0x1", "../../sdd")
			},
			[]string{object, "the virtual machine photos has it"},
		},
		"a disk for each": {
			func(w *world) { w.link("dev/disk/by-id/ata-EXAMPLE_OBJECT_1", "../../sdd") },
			[]string{object + "_1, for storage-object-1: it is the same as " + object + ", for storage-object-0"},
		},
		"a disk that isn't part of another": {
			func(w *world) { w.link("dev/disk/by-id/ata-EXAMPLE_OBJECT_1", "../../sdd1") },
			[]string{object + "_1, for storage-object-1: it is a part of " + object + ", for storage-object-0"},
		},

		"a disk that doesn't contain another": {
			func(w *world) {
				w.link(object[1:], "../../sdd1")
				w.link("dev/disk/by-id/ata-EXAMPLE_OBJECT_1", "../../sdd")
			},
			[]string{object + "_1, for storage-object-1: a part of it is " + object + ", for storage-object-0"},
		},

		"a network of its own": {
			func(w *world) {
				w.file("proc/net/route", routes+"tun0\t800200C0\t00000000\t0001\t0\t0\t0\t80FFFFFF\t0\t0\t0\n")
			},
			[]string{"192.0.2.0/24", "192.0.2.128/25", "tun0"},
		},
		"a network with the site's name": {
			func(w *world) {
				w.virsh = virttest.New(w.t, `<network><name>example</name><forward mode='nat'/><bridge name='virbr0'/><ip address='198.51.100.1' prefix='24'/></network>`)
			},
			[]string{"libvirt has another network called example"},
		},

		"a network without services": {
			func(w *world) {
				w.virsh = virttest.New(w.t, `<network><name>example</name><bridge name='virbr0'/><ip address='192.0.2.2' prefix='24'/></network>`)
			},
			[]string{"libvirt has another network called example"},
		},
		"a network with the host's address": {
			func(w *world) {
				w.virsh = virttest.New(w.t, `<network><name>example</name><bridge name='virbr0'/><dns enable='no'/><ip address='192.0.2.3' prefix='24'/></network>`)
			},
			[]string{"libvirt has another network called example"},
		},

		"a way to the internet": {
			func(w *world) { w.file("proc/net/route", strings.SplitAfter(routes, "\n")[0]) },
			[]string{"network.uplink.interface"},
		},
		"the named network card": {
			func(w *world) { w.edit("uplink: {network", "uplink: {interface: enp9s0, network") },
			[]string{"network.uplink.interface", "the host has no network interface enp9s0"},
		},
		"a cable": {
			func(w *world) {
				w.file("proc/net/route", strings.ReplaceAll(routes, "enp1s0", "wlp3s0"))
				w.file("sys/class/net/wlp3s0/type", "1\n")
				w.file("sys/class/net/wlp3s0/phy80211/name", "phy0\n")
			},
			[]string{"wlp3s0 is a Wi-Fi card", "network.uplink.interface"},
		},
		"a real network card": {
			func(w *world) { w.file("sys/class/net/enp1s0/type", "65534\n") },
			[]string{"enp1s0 is not an Ethernet interface", "network.uplink.interface"},
		},
		"a card that isn't in a bridge": {
			func(w *world) {
				w.edit("uplink: {network", "uplink: {interface: enp1s0, network")
				w.link("sys/class/net/enp1s0/master", "../br0")
				w.file("sys/class/net/enp1s0/brport/state", "3\n")
			},
			[]string{"enp1s0 belongs to the bridge br0", "network.uplink.interface: br0"},
		},
		"the right uplink network": {
			func(w *world) {
				w.edit("uplink: {network: 203.0.113.0/24, router: 203.0.113.1, gateway: 203.0.113.37}", "uplink: {network: 198.19.128.0/24}")
			},
			[]string{"network.uplink.network is 198.19.128.0/24", "enp1s0 is in 203.0.113.0/24"},
		},

		"the right card for the uplink network": {
			func(w *world) {
				w.edit("uplink: {network", "uplink: {interface: enp9s0, network")
				w.file("sys/class/net/enp9s0/type", "1\n")
				w.file("proc/net/route", routes+"enp9s0\t008013C6\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\nenp9s0\t00000008\t018013C6\t0003\t0\t0\t0\t000000FF\t0\t0\t0\n")
			},
			[]string{"network.uplink.network is 203.0.113.0/24, and enp9s0 is in 198.19.128.0/24. Correct"},
		},

		"a free name, whatever folder is called alike": {
			func(w *world) {
				w.virsh = virttest.New(w.t, machine("storage-0", w.site.Host.Images+"-old/machines/storage-0/system.qcow2"))
			},
			[]string{"another virtual machine is called storage-0"},
		},
		"a free name": {
			func(w *world) { w.virsh = virttest.New(w.t, machine("storage-0", "/srv/other.qcow2")) },
			[]string{"another virtual machine is called storage-0"},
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
			w.file("proc/sys/kernel/osrelease", version+"\n")
			w.file("sys/module/kvm/parameters/nx_huge_pages", pages+"\n")
			w.file("sys/module/kvm/parameters/nx_huge_pages_recovery_ratio", ratio+"\n")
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
				w.link("dev/disk/by-id/ata-EXAMPLE_HOME_1", "../../sdb1")
				w.link("dev/disk/by-id/ata-EXAMPLE_HOME_2", "../../sdb2")
			},
			[]string{"both disks of storage-block-0 are on sdb"},
		},
		"a stripe on one disk, which is no less safe": {
			func(w *world) {
				w.edit("home: {protect: mirror}", "home: {protect: stripe}")
				w.link("dev/disk/by-id/ata-EXAMPLE_HOME_1", "../../sdb1")
				w.link("dev/disk/by-id/ata-EXAMPLE_HOME_2", "../../sdb2")
			}, nil,
		},
		"objects on one disk": {
			func(w *world) {
				w.link("dev/disk/by-id/ata-EXAMPLE_OBJECT_1", "../../dm-0")
				w.link("dev/disk/by-id/ata-EXAMPLE_OBJECT_2", "../../dm-1")
				for _, name := range []string{"dm-0", "dm-1"} {
					w.disk(name, "252:"+name[3:])
					w.link("sys/devices/pci0/block/"+name+"/slaves/sde1", "../../../block/sde/sde1")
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
	w.program = "sops"
	w.free = 0
	w.file("proc/meminfo", "MemTotal:       1000 kB\n")
	delete(w.files, "dev/disk/by-id/ata-EXAMPLE_OBJECT")
	delete(w.files, "dev/disk/by-id/ata-EXAMPLE_HOME_1")
	w.refused, w.says = "list", "error: Permission denied"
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
	disks := filepath.Join(w.site.Host.Images, "machines")
	w.virsh = virttest.New(t,
		`<network><name>example</name><bridge name='virbr7'/><dns enable='no'/><ip address='192.0.2.2' prefix='24'/></network>`,
		machine("example-gateway", filepath.Join(disks, "example-gateway", "system.qcow2")),
		machine("storage-object-0", filepath.Join(disks, "storage-object-0", "system.qcow2"), "/dev/disk/by-id/ata-EXAMPLE_OBJECT"),
	)
	w.file("proc/net/route", routes+"virbr7\t000200C0\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n")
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
	w.free = 600<<30 - 1<<20
	if missing, worse := w.examine(); len(missing)+len(worse) > 0 {
		t.Errorf("got %q, %q", missing, worse)
	}
}

func TestTheFolderForTheDisks(t *testing.T) {
	t.Run("isn't there", func(t *testing.T) {
		w := newWorld(t)
		dir := filepath.Join(w.site.Host.Images, "the disks")
		w.edit("images: "+w.site.Host.Images, "images: "+dir)
		missing, _ := w.examine()
		if want := "\n  sudo install -d -o $USER -m 0711 '" + dir + "'"; len(missing) != 1 || !strings.Contains(missing[0].Error(), want) {
			t.Errorf("got %q, want %q", missing, want)
		}
	})
	t.Run("belongs to someone else", func(t *testing.T) {
		if os.Getuid() == 0 {
			t.Skip("root can write everywhere")
		}
		w := newWorld(t)
		w.edit("images: "+w.site.Host.Images, "images: /usr")
		missing, _ := w.examine()
		if want := "\n  sudo chown $USER '/usr'"; len(missing) != 1 || !strings.Contains(missing[0].Error(), want) {
			t.Errorf("got %q, want %q", missing, want)
		}
	})
	t.Run("is a file", func(t *testing.T) {
		w := newWorld(t)
		path := filepath.Join(w.site.Host.Images, "file")
		if err := os.WriteFile(path, nil, 0o700); err != nil {
			t.Fatal(err)
		}
		w.edit("images: "+w.site.Host.Images, "images: "+path)
		if missing, _ := w.examine(); len(missing) != 1 || !strings.Contains(missing[0].Error(), path+" is not a folder") {
			t.Errorf("got %q", missing)
		}
	})
	// QEMU runs as a user of its own, and many systems close home folders to others.
	t.Run("is a link to one that is closed to QEMU", func(t *testing.T) {
		w := newWorld(t)
		link := filepath.Join(w.site.Host.Images, "link")
		target := filepath.Join(newFolder(t), "closed")
		if err := errors.Join(os.Mkdir(target, 0o700), os.Symlink(target, link)); err != nil {
			t.Fatal(err)
		}
		w.virsh.QEMU = "+64055:+992"
		w.edit("images: "+w.site.Host.Images, "images: "+link)
		missing, _ := w.examine()
		if want := "\n  setfacl -m u:64055:x '" + target + "'"; len(missing) != 1 || !strings.Contains(missing[0].Error(), want) {
			t.Errorf("got %q, want %q", missing, want)
		}
	})
	t.Run("is closed to QEMU", func(t *testing.T) {
		w := newWorld(t)
		home := filepath.Join(w.site.Host.Images, "it's home")
		dir := filepath.Join(home, "disks")
		if err := os.MkdirAll(dir, 0o711); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(home, 0o700); err != nil {
			t.Fatal(err)
		}
		w.virsh.QEMU = "+64055:+992"
		w.edit("images: "+w.site.Host.Images, `images: "`+dir+`"`)
		missing, _ := w.examine()
		want := "\n  setfacl -m u:64055:x '" + strings.ReplaceAll(home, "'", `'\''`) + "'"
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
	_, findings := host.Examine(t.Context(), newWorld(t).system(), newWorld(t).site)
	names := map[string]bool{}
	for _, f := range findings {
		names[f.Need] = true
	}
	if len(names) != len(findings) {
		t.Errorf("%d findings have only the names %q", len(findings), slices.Sorted(maps.Keys(names)))
	}
}
