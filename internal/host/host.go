// Package host looks at the Linux host that nautikon runs on.
package host

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/jwillson/nautikon/internal/libvirt"
	"github.com/jwillson/nautikon/internal/remote"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/site"
)

// System is what nautikon needs from the host it runs on.
type System struct {
	Run   run.Func                  // starts other programs
	Find  func(program string) bool // whether it is installed
	Get   func(*http.Request) (*http.Response, error)
	Dial  remote.Dial                      // nil means over the network
	Files fs.FS                            // from the top folder on
	Free  func(path string) (int64, error) // bytes, on the disk with this folder
	User  int                              // the number of the user who runs nautikon
}

// ThisSystem is the real host.
var ThisSystem = System{Run: run.Run, Find: run.Find, Get: http.DefaultClient.Do, Files: os.DirFS("/"), Free: free, User: os.Getuid()}

func free(path string) (int64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, fmt.Errorf("the free space of %s: %w", path, err)
	}
	return int64(s.Bavail) * s.Bsize, nil
}

// read returns a file of the host, or nothing if there is none.
func (s System) read(name string) string {
	text, err := fs.ReadFile(s.Files, name)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(text))
}

func (s System) exists(name string) bool {
	_, err := fs.Stat(s.Files, name)
	return err == nil
}

// list returns the names in a folder, or nothing if there is none.
func (s System) list(name string) []string {
	entries, err := fs.ReadDir(s.Files, name)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// Host is what the host has for a site.
type Host struct {
	system   System
	libvirt  libvirt.Host
	site     *site.Site
	machines []libvirt.Machine // all of the host
	networks []libvirt.Network
}

// look reads what libvirt has.
func (h *Host) look(ctx context.Context) (err error) {
	if h.machines, err = h.libvirt.Machines(ctx); err != nil {
		return h.system.explain(err)
	}
	if h.networks, err = h.libvirt.Networks(ctx); err != nil {
		return h.system.explain(err)
	}
	return nil
}

// Run starts a program on the host.
func (h *Host) Run(ctx context.Context, c run.Cmd) error { return h.system.Run(ctx, c) }

// wanted returns every machine that the site needs.
func (h *Host) wanted() []site.Machine {
	all := h.site.ServiceMachines()
	for _, c := range h.site.InOrder() {
		all = append(all, c.Machines...)
	}
	return all
}

// owns says whether nautikon made a machine. libvirt tells machines apart by name
// only, and somebody else can have taken the name.
func (h *Host) owns(m libvirt.Machine) bool {
	return slices.ContainsFunc(m.Disks, func(disk string) bool {
		return strings.HasPrefix(disk, h.site.Host.Images+"/")
	})
}

// disk is where one of a machine's own disks is: system or data.
func (h *Host) disk(machine, name string) string {
	return filepath.Join(h.site.Host.Images, "machines", machine, name+".qcow2")
}
