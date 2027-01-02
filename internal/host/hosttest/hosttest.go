// Package hosttest is a host for tests on which nautikon lacks nothing. Its libvirt is the
// one that libvirt brings along for tests, and its machines never run.
package hosttest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/libvirt/virttest"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/site"
	"github.com/jwillson/nautikon/internal/steps"
)

// Routes is what the kernel says about routes: the host's network card enp1s0 is in
// 203.0.113.0/24, with a router at .1.
const Routes = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
	"enp1s0\t00000000\t017100CB\t0003\t0\t0\t100\t00000000\t0\t0\t0\n" +
	"enp1s0\t007100CB\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n"

// World is a host for the example site on which nothing is missing.
type World struct {
	Site    *site.Site
	Path    string // of the site file
	Virsh   *virttest.Libvirt
	Files   fstest.MapFS
	Free    int64  // bytes for the machines' disks
	Program string // that is missing
	Refused string // the command that virsh refuses
	Says    string // and why
	Before  func() // is called before each program that runs
	// Systemd runs systemctl and loginctl. Without it the host has none: no test may change
	// that of this computer.
	Systemd run.Func

	t    *testing.T
	text string // the site file
}

// New returns a host for the example site.
func New(t *testing.T) *World {
	t.Helper()
	w := &World{t: t, text: string(site.Example), Virsh: virttest.New(t), Free: 600 << 30, Files: fstest.MapFS{}, Before: func() {}}
	w.Edit("images: /var/lib/nautikon", "images: "+NewFolder(t))
	for name, text := range map[string]string{
		"dev/kvm":                       "",
		"etc/machine-id":                "0123456789abcdef0123456789abcdef\n",
		"etc/os-release":                "PRETTY_NAME=\"Ubuntu 26.04 LTS\"\nID=ubuntu\nID_LIKE=debian\n",
		"etc/resolv.conf":               "nameserver 203.0.113.53\n",
		"proc/meminfo":                  "MemTotal:       131072000 kB\nMemFree:          100000 kB\n",
		"proc/net/route":                Routes,
		"proc/self/mountinfo":           "34 2 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n",
		"proc/swaps":                    "Filename\t\t\t\tType\t\tSize\t\tUsed\t\tPriority\n/dev/sda2                               partition\t8388604\t0\t-2\n",
		"proc/sys/kernel/osrelease":     "7.4.0-10-generic\n",
		"run/systemd/system/init.scope": "",
		"sys/class/net/enp1s0/type":     "1\n",
		"sys/class/net/enp1s0/address":  "00:00:5e:00:53:01\n",
	} {
		w.File(name, text)
	}
	w.Disk("sda", "8:0", "sda1 8:1", "sda2 8:2")
	for i, id := range []string{"ata-EXAMPLE_HOME_1", "ata-EXAMPLE_HOME_2", "ata-EXAMPLE_OBJECT", "ata-EXAMPLE_OBJECT_1", "ata-EXAMPLE_OBJECT_2", "nvme-EXAMPLE_PLATFORM"} {
		name := "sd" + string(rune('b'+i)) // sdb to sdg
		w.Disk(name, fmt.Sprintf("8:%d", 16*(i+1)), fmt.Sprintf("%s1 8:%d", name, 16*(i+1)+1), fmt.Sprintf("%s2 8:%d", name, 16*(i+1)+2))
		w.Link("dev/disk/by-id/"+id, "../../"+name)
	}
	return w
}

// File adds a file, by its path without the first /.
func (w *World) File(name, text string) { w.Files[name] = &fstest.MapFile{Data: []byte(text)} }

// Link adds a symbolic link.
func (w *World) Link(name, to string) {
	w.Files[name] = &fstest.MapFile{Data: []byte(to), Mode: fs.ModeSymlink | 0o777}
}

// Disk adds a disk, with partitions, as the kernel shows them.
func (w *World) Disk(name, number string, partitions ...string) {
	w.File("sys/devices/pci0/block/"+name+"/dev", number+"\n")
	w.Link("sys/class/block/"+name, "../../devices/pci0/block/"+name)
	for _, p := range partitions {
		part, number, _ := strings.Cut(p, " ")
		w.File("sys/devices/pci0/block/"+name+"/"+part+"/dev", number+"\n")
		w.File("sys/devices/pci0/block/"+name+"/"+part+"/partition", "1\n")
		w.Link("sys/class/block/"+part, "../../devices/pci0/block/"+name+"/"+part)
	}
}

// Edit changes something that is in the site file exactly once.
func (w *World) Edit(old, replacement string) {
	w.t.Helper()
	if n := strings.Count(w.text, old); n != 1 {
		w.t.Fatalf("%q is in the site file %d times", old, n)
	}
	w.text = strings.Replace(w.text, old, replacement, 1)
	w.Path = filepath.Join(w.t.TempDir(), "site.yaml")
	if err := os.WriteFile(w.Path, []byte(w.text), 0o600); err != nil {
		w.t.Fatal(err)
	}
	var err error
	if w.Site, err = site.Read(w.Path); err != nil {
		w.t.Fatal(err)
	}
}

// System is what nautikon sees of the host.
func (w *World) System() host.System {
	return host.System{
		Run: func(ctx context.Context, c run.Cmd) error {
			w.Before()
			if c.Args[0] == w.Program {
				return errors.New(w.Program + ": executable file not found in $PATH")
			}
			if w.Refused != "" && slices.Contains(c.Args, w.Refused) {
				return &run.ExitError{Code: 1, Message: "virsh: exit status 1\n" + w.Says}
			}
			switch c.Args[0] {
			case "virsh":
				return w.Virsh.Run(ctx, c)
			case "systemctl", "loginctl":
				if w.Systemd == nil {
					return fmt.Errorf("%s: %w", c.Args[0], run.ErrNotFound)
				}
				return w.Systemd(ctx, c)
			}
			return run.Run(ctx, c)
		},
		Find:  func(program string) bool { return program != w.Program },
		Get:   http.DefaultClient.Do,
		Files: w.Files,
		Free:  func(string) (int64, error) { return w.Free, nil },
	}
}

// Program returns the path of a program that nautikon downloads. It is there for the next
// test too.
func Program(t *testing.T, d host.Download) string {
	t.Helper()
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	cache = filepath.Join(cache, "nautikon-test")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		t.Fatal(err)
	}
	folder, err := os.Open(cache)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := folder.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := syscall.Flock(int(folder.Fd()), syscall.LOCK_EX); err != nil { // other tests wait
		t.Fatal(err)
	}
	w := New(t)
	w.Edit("images: "+w.Site.Host.Images, "images: "+cache)
	h, _ := host.Examine(t.Context(), w.System(), w.Site)
	if err := steps.Run(t.Context(), t.Output(), []steps.Step{h.Download(d)}); err != nil {
		t.Fatal(err)
	}
	return h.File(d)
}

// NewFolder returns a new folder that others can enter, unlike t.TempDir's.
func NewFolder(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}
