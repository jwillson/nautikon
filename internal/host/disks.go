package host

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/jwillson/nautikon/internal/site"
)

// The kernel knows disks and partitions by names such as sda and sda1, and has a
// folder for each. Those names can change whenever the host starts, so the site
// file has other ones, which are links.

const blocks = "sys/class/block/"

// device returns the kernel's name of a disk or partition, if the host has it.
func (s System) device(file string) (string, bool) {
	name := strings.TrimPrefix(file, "/")
	if target, err := fs.ReadLink(s.Files, name); err == nil {
		name = target
	} else if !s.exists(name) {
		return "", false
	}
	name = path.Base(name)
	return name, s.exists(blocks + name)
}

// whole returns the disk that a partition is on, or nothing for a whole disk.
func (s System) whole(name string) string {
	if !s.exists(blocks + name + "/partition") {
		return ""
	}
	target, err := fs.ReadLink(s.Files, blocks+name)
	if err != nil {
		return ""
	}
	return path.Base(path.Dir(target))
}

// physical returns the disks that one is made of in the end. LVM and RAID make new
// ones from others.
func (s System) physical(name string) []string {
	if whole := s.whole(name); whole != "" {
		return s.physical(whole)
	}
	below := s.list(blocks + name + "/slaves")
	if len(below) == 0 {
		return []string{name}
	}
	var all []string
	for _, b := range below {
		all = append(all, s.physical(b)...)
	}
	slices.Sort(all)
	return slices.Compact(all)
}

// use says what the host itself does with a disk or one of its partitions, or
// nothing if it doesn't use them.
func (s System) use(name string) string {
	parts := []string{name}
	for _, part := range s.list(blocks + name) {
		if s.exists(blocks + name + "/" + part + "/partition") {
			parts = append(parts, part)
		}
	}
	for _, part := range parts {
		number := s.read(blocks + part + "/dev")
		for line := range strings.Lines(s.read("proc/self/mountinfo")) {
			if f := strings.Fields(line); len(f) > 4 && f[2] == number {
				return part + " is mounted at " + unescape(f[4])
			}
		}
		for line := range strings.Lines(s.read("proc/swaps")) {
			if f := strings.Fields(line); len(f) > 0 && f[0] == "/dev/"+part {
				return part + " is swap"
			}
		}
		if holders := s.list(blocks + part + "/holders"); len(holders) > 0 {
			return part + " belongs to " + strings.Join(holders, ", ")
		}
		// Neither of the next two has a holder, and a mount names at most one disk.
		if found, err := fs.Glob(s.Files, "sys/fs/btrfs/*/devices/"+part); err == nil && len(found) > 0 {
			return part + " belongs to a btrfs"
		}
		if pool := s.pool(number); pool != "" {
			return part + " belongs to the ZFS pool " + pool
		}
	}
	return ""
}

// pool returns the ZFS pool in use that has a disk or partition.
func (s System) pool(number string) string {
	known := map[string]string{} // by udev, which has read the disk
	for line := range strings.Lines(s.read("run/udev/data/b" + number)) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		known[key] = value
	}
	if name := known["E:ID_FS_LABEL"]; known["E:ID_FS_TYPE"] == "zfs_member" && name != "" && s.exists("proc/spl/kstat/zfs/"+name) {
		return name
	}
	return ""
}

// unescape puts the spaces back that the kernel writes as numbers.
func unescape(path string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(path)
}

// disks says what is wrong with the disks of the host that the machines get.
func (h *Host) disks() error {
	type owned struct{ device, who string }
	var earlier []owned
	for _, m := range h.machines {
		if h.owns(m) {
			continue
		}
		for _, disk := range m.Disks {
			if name, ok := h.system.device(disk); ok {
				earlier = append(earlier, owned{name, "the virtual machine " + m.Name + " has it"})
			}
		}
	}

	var errs []error
	unknown := false
	for _, d := range h.site.Disks() {
		who := d.Path + ", for " + d.Machine
		name, ok := h.system.device(d.Path)
		if !ok {
			unknown = true
			errs = append(errs, fmt.Errorf("%s: the host has no such disk", who))
			continue
		}
		if use := h.system.use(name); use != "" {
			errs = append(errs, fmt.Errorf("%s: the host uses it: %s", who, use))
		}
		for _, e := range earlier {
			other, foreign := strings.CutSuffix(e.who, " has it")
			switch {
			case e.device != name && h.system.whole(name) != e.device && h.system.whole(e.device) != name:
			case foreign:
				errs = append(errs, fmt.Errorf("%s: %s has it", who, other))
			case e.device == name:
				errs = append(errs, fmt.Errorf("%s: it is the same as %s", who, e.who))
			case h.system.whole(name) == e.device:
				errs = append(errs, fmt.Errorf("%s: it is a part of %s", who, e.who))
			default:
				errs = append(errs, fmt.Errorf("%s: a part of it is %s", who, e.who))
			}
		}
		earlier = append(earlier, owned{name, who})
	}
	err := errors.Join(errs...)
	if unknown {
		return fmt.Errorf("%w\nTo see the disks that there are:\n  ls -l /dev/disk/by-id", err)
	}
	return err
}

// together looks for copies of the same data that one broken disk would take.
func (h *Host) together() error {
	on := map[string][]string{} // the machines and disks with copies, by physical disk
	storage := h.site.Clusters.Storage
	var errs []error
	objects := map[string]string{} // the machine with a copy, by physical disk
	for _, m := range storage.Machines {
		clear(on)
		for _, d := range m.Disks {
			name, ok := h.system.device(d.Path)
			if !ok {
				continue
			}
			for _, disk := range h.system.physical(name) {
				on[disk] = append(on[disk], d.Path)
				if m.Role != site.Object {
					continue
				}
				if other := cmp.Or(objects[disk], m.Name); other != m.Name {
					errs = append(errs, fmt.Errorf("%s and %s keep their data on %s. If it breaks, the copies on both are lost", other, m.Name, disk))
				}
				objects[disk] = m.Name
			}
		}
		for disk, paths := range on {
			if m.Role == site.Block && storage.Tiers[m.Tier].Protect == site.Mirror && len(paths) > 1 {
				errs = append(errs, fmt.Errorf("both disks of %s are on %s. If it breaks, the mirror doesn't help", m.Name, disk))
			}
		}
	}
	return errors.Join(errs...)
}
