package libvirt

import (
	"cmp"
	"context"
	"encoding/xml"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Machine is a virtual machine. virsh can confuse a name with the number of a
// running machine, so nautikon always calls a machine by its UUID.
type Machine struct {
	Name    string
	UUID    string
	Running bool     // also if it is paused
	Paused  bool     // by libvirt, when it wants to write and the host's disk is full, or by somebody
	Disks   []string // the host's files and devices that are its disks

	Autostart bool // it starts with the host
}

// Machines returns all virtual machines of the host. A machine that is not
// among them does not exist. No other answer means that, and no error does.
func (h Host) Machines(ctx context.Context) ([]Machine, error) {
	uuids, err := h.virsh(ctx, nil, "list", "--all", "--uuid")
	if err != nil {
		return nil, err
	}
	autostart, err := h.virsh(ctx, nil, "list", "--all", "--autostart", "--uuid")
	if err != nil {
		return nil, err
	}
	paused, err := h.virsh(ctx, nil, "list", "--state-paused", "--uuid")
	if err != nil {
		return nil, err
	}
	var machines []Machine
	for _, uuid := range strings.Fields(uuids) {
		text, err := h.virsh(ctx, nil, "dumpxml", uuid)
		if err != nil {
			return nil, err
		}
		var domain struct {
			ID    string `xml:"id,attr"` // only a running machine has one
			Name  string `xml:"name"`
			Disks []struct {
				Source struct {
					File   string `xml:"file,attr"`
					Device string `xml:"dev,attr"`
				} `xml:"source"`
			} `xml:"devices>disk"`
		}
		if err := xml.Unmarshal([]byte(text), &domain); err != nil {
			return nil, fmt.Errorf("the definition of the machine %s: %w", uuid, err)
		}
		m := Machine{
			Name: domain.Name, UUID: uuid, Running: domain.ID != "",
			Paused: slices.Contains(strings.Fields(paused), uuid), Autostart: slices.Contains(strings.Fields(autostart), uuid),
		}
		for _, disk := range domain.Disks {
			if source := cmp.Or(disk.Source.File, disk.Source.Device); source != "" {
				m.Disks = append(m.Disks, source)
			}
		}
		machines = append(machines, m)
	}
	return machines, nil
}

// Running says for each virtual machine of the host, by its UUID, whether it is on.
func (h Host) Running(ctx context.Context) (map[string]bool, error) {
	all, err := h.virsh(ctx, nil, "list", "--all", "--uuid")
	if err != nil {
		return nil, err
	}
	on, err := h.virsh(ctx, nil, "list", "--uuid")
	if err != nil {
		return nil, err
	}
	running := map[string]bool{}
	for _, uuid := range strings.Fields(all) {
		running[uuid] = slices.Contains(strings.Fields(on), uuid)
	}
	return running, nil
}

// Spec is a machine that nautikon makes.
type Spec struct {
	Name   string
	UUID   string
	CPUs   int
	Memory int    // GiB
	Disks  []Disk // the machine starts from the first one
	Seed   string // the path of a disk with the files for the first boot, if it needs one
	Cards  []Card

	// Netboot lets it start from the network too, as long as its disk is empty or when
	// NetworkFirst wants that. Tinkerbell installs a machine that way.
	Netboot bool
	Log     string // the path of a file that gets what the machine says on its console

	// Files are the paths of files that root on the machine can read, by the names under which
	// Linux shows them in /sys/firmware/qemu_fw_cfg/by_name.
	Files map[string]string
}

// Disk is a disk of a machine.
type Disk struct {
	File   string // the path of a qcow2 file
	Base   string // the path of another one, if the disk only holds what differs from it
	Serial string // the machine finds the disk as /dev/disk/by-id/virtio- with this
}

// Card is a network card of a machine. One of its last three fields says where it
// leads.
type Card struct {
	MAC     string
	Network string // a network of libvirt
	Bridge  string // a bridge of the host
	Direct  string // a network card of the host, which both then use
}

// Define adds a machine, which is then off. libvirt refuses a name that another
// machine has.
func (h Host) Define(ctx context.Context, s Spec) error {
	text, err := render(s.xml())
	if err != nil {
		return err
	}
	_, err = h.virsh(ctx, text, "define", "--validate", "/dev/stdin")
	return err
}

// xml describes the machine. libvirt picks the firmware for UEFI, with Secure Boot
// if the host has one, unless the machine can start from the network: what Tinkerbell sends
// has no signature.
func (s Spec) xml() element {
	devices := []any{}
	letter := 'a'
	add := func(file, format string, more ...any) {
		devices = append(devices, el("disk", "type", "file", "device", "disk")(append([]any{
			el("driver", "name", "qemu", "type", format, "discard", "unmap")(),
			el("source", "file", file)(),
			el("target", "dev", "vd"+string(letter), "bus", "virtio")(),
		}, more...)...))
		letter++
	}
	for _, d := range s.Disks {
		more := []any{el("serial")(d.Serial)}
		if d.Base != "" {
			more = append(more, el("backingStore", "type", "file")(el("format", "type", "qcow2")(), el("source", "file", d.Base)(), el("backingStore")()))
		}
		add(d.File, "qcow2", more...)
	}
	// Not a CD: UEFI reads one while it starts, and that can take very long.
	if s.Seed != "" {
		add(s.Seed, "raw", el("readonly")())
	}
	for _, c := range s.Cards {
		kind, source := "network", el("source", "network", c.Network)()
		switch {
		case c.Bridge != "":
			kind, source = "bridge", el("source", "bridge", c.Bridge)()
		case c.Direct != "":
			kind, source = "direct", el("source", "dev", c.Direct, "mode", "bridge")()
		}
		devices = append(devices, el("interface", "type", kind)(el("mac", "address", c.MAC)(), source, el("model", "type", "virtio")()))
	}
	console := el("console", "type", "pty")() // for virsh console
	if s.Log != "" {
		console = el("serial", "type", "pty")(el("log", "file", s.Log, "append", "on")()) // libvirt makes the same console of it
	}
	start := []any{el("type", "arch", "x86_64", "machine", "q35")("hvm")}
	if s.Netboot {
		start = append(start, el("firmware")(el("feature", "enabled", "no", "name", "secure-boot")()))
	}
	start = append(start, el("boot", "dev", "hd")())
	if s.Netboot {
		start = append(start, el("boot", "dev", "network")())
	}
	devices = append(devices,
		console,
		el("channel", "type", "unix")(el("target", "type", "virtio", "name", "org.qemu.guest_agent.0")()),
		el("rng", "model", "virtio")(el("backend", "model", "random")("/dev/urandom")),
	)
	var files []any
	for _, name := range slices.Sorted(maps.Keys(s.Files)) {
		files = append(files, el("entry", "name", name, "file", s.Files[name])())
	}
	about := []any{
		el("name")(s.Name),
		el("uuid")(s.UUID),
		el("memory", "unit", "GiB")(strconv.Itoa(s.Memory)),
		el("vcpu")(strconv.Itoa(s.CPUs)),
		el("os", "firmware", "efi")(start...),
		el("features")(el("acpi")(), el("apic")()),
		el("cpu", "mode", "host-passthrough")(),
		el("clock", "offset", "utc")(
			el("timer", "name", "rtc", "tickpolicy", "catchup")(),
			el("timer", "name", "pit", "tickpolicy", "delay")(),
			el("timer", "name", "hpet", "present", "no")(),
		),
		el("on_crash")("restart"),
		el("devices")(devices...),
	}
	if files != nil {
		about = append(about, el("sysinfo", "type", "fwcfg")(files...))
	}
	return el("domain", "type", "kvm")(about...)
}

// bootOrder is the part of a definition that says from what a machine starts, if it can do so
// from its disk and from the network.
var bootOrder = regexp.MustCompile(`(<boot dev='(?:hd|network)'/>)(\s*)(<boot dev='(?:hd|network)'/>)`)

// bootsFrom returns the definition that a machine has the next time it is turned on, and
// whether it then asks the network before its disk.
func (h Host) bootsFrom(ctx context.Context, uuid string) (definition string, network bool, err error) {
	definition, err = h.virsh(ctx, nil, "dumpxml", "--inactive", "--security-info", uuid)
	if err != nil {
		return "", false, err
	}
	order := bootOrder.FindStringSubmatch(definition)
	if order == nil {
		return "", false, fmt.Errorf("the machine %s can't start both from its disk and from the network", uuid)
	}
	return definition, order[1] == "<boot dev='network'/>", nil
}

// AsksNetworkFirst says whether a machine asks the network before its disk the next time it is
// turned on.
func (h Host) AsksNetworkFirst(ctx context.Context, uuid string) (bool, error) {
	_, network, err := h.bootsFrom(ctx, uuid)
	return network, err
}

// NetworkFirst changes that. A machine that is on keeps its order until it is turned off, also
// when it restarts by itself.
func (h Host) NetworkFirst(ctx context.Context, uuid string, first bool) error {
	definition, network, err := h.bootsFrom(ctx, uuid)
	if err != nil || network == first {
		return err
	}
	_, err = h.virsh(ctx, []byte(bootOrder.ReplaceAllString(definition, "$3$2$1")), "define", "/dev/stdin")
	return err
}

// Autostart makes a machine start with the host from now on.
func (h Host) Autostart(ctx context.Context, uuid string) error {
	_, err := h.virsh(ctx, nil, "autostart", uuid)
	return err
}

// Start turns a machine on.
func (h Host) Start(ctx context.Context, uuid string) error {
	_, err := h.virsh(ctx, nil, "start", uuid)
	return err
}

// Resume lets a paused machine go on.
func (h Host) Resume(ctx context.Context, uuid string) error {
	_, err := h.virsh(ctx, nil, "resume", uuid)
	return err
}

// Shutdown asks a machine to turn itself off.
func (h Host) Shutdown(ctx context.Context, uuid string) error {
	_, err := h.virsh(ctx, nil, "shutdown", uuid)
	return err
}

// Stop turns a machine off at once, if it is on.
func (h Host) Stop(ctx context.Context, uuid string) error {
	state, err := h.virsh(ctx, nil, "domstate", uuid)
	if err != nil || strings.TrimSpace(state) == "shut off" {
		return err
	}
	_, err = h.virsh(ctx, nil, "destroy", uuid)
	return err
}

// Remove turns a machine off at once and deletes it. Its disks stay.
func (h Host) Remove(ctx context.Context, uuid string) error {
	// One that is on would go on without a definition.
	if err := h.Stop(ctx, uuid); err != nil {
		return err
	}
	_, err := h.virsh(ctx, nil, "undefine", uuid, "--nvram", "--managed-save", "--snapshots-metadata")
	return err
}
