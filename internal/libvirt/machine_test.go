package libvirt_test

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jwillson/nautikon/internal/libvirt"
	"github.com/jwillson/nautikon/internal/libvirt/virttest"
	"github.com/jwillson/nautikon/internal/run"
)

const (
	id1 = "00000000-0000-4000-8000-000000000001"
	id2 = "00000000-0000-4000-8000-000000000002"
)

// spec is a machine of nautikon. Its folder has characters that mean something in XML.
func spec(name, uuid string) libvirt.Spec {
	const folder = `/srv/<a> & 'b' "c"/`
	return libvirt.Spec{
		Name: name, UUID: uuid, CPUs: 3, Memory: 2,
		Disks: []libvirt.Disk{
			{File: folder + "system.qcow2", Base: folder + "image.qcow2", Serial: "system"},
			{File: folder + "data.qcow2", Serial: "data"},
		},
		Seed: folder + "seed.iso",
		Cards: []libvirt.Card{
			{MAC: "52:54:00:00:00:01", Network: "default"},
			{MAC: "52:54:00:00:00:02", Bridge: "br0"},
			{MAC: "52:54:00:00:00:03", Direct: "enp1s0"},
		},
	}
}

// machine is the XML of someone else's virtual machine.
func machine(name, uuid, disk string) string {
	return `<domain type='test'><name>` + name + `</name><uuid>` + uuid + `</uuid><memory>1</memory><os><type>hvm</type></os>
		<devices>
			<disk type='file' device='disk'><source file='` + disk + `'/><target dev='vda'/></disk>
			<disk type='file' device='cdrom'><target dev='sda'/></disk>
			<disk type='block' device='disk'><source dev='/dev/disk/by-id/of-` + name + `'/><target dev='vdb'/></disk>
		</devices></domain>`
}

func machines(t *testing.T, h libvirt.Host) []libvirt.Machine {
	t.Helper()
	got, err := h.Machines(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestMachines(t *testing.T) {
	virsh := virttest.New(t, machine("other", id1, "/srv/a disk.qcow2"))
	h := libvirt.Host{Run: virsh.Run}
	keeper := spec("keeper", id2)
	if err := h.Define(t.Context(), keeper); err != nil {
		t.Fatal(err)
	}
	want := []libvirt.Machine{
		{Name: "other", UUID: id1, Running: true, Disks: []string{"/srv/a disk.qcow2", "/dev/disk/by-id/of-other"}},
		{Name: "keeper", UUID: id2, Disks: []string{keeper.Disks[0].File, keeper.Disks[1].File, keeper.Seed}},
	}
	if got := machines(t, h); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}

	if err := h.Start(t.Context(), id2); err != nil {
		t.Fatal(err)
	}
	want[1].Running = true
	if got := machines(t, h); !reflect.DeepEqual(got, want) {
		t.Errorf("after the start: got  %+v\nwant %+v", got, want)
	}

	if err := h.Autostart(t.Context(), id2); err != nil {
		t.Fatal(err)
	}
	want[1].Autostart = true
	if got := machines(t, h); !reflect.DeepEqual(got, want) {
		t.Errorf("when it starts with the host: got  %+v\nwant %+v", got, want)
	}

	virsh.Ask(t, "suspend", id2)
	want[1].Paused = true
	if got := machines(t, h); !reflect.DeepEqual(got, want) {
		t.Errorf("when it is paused: got  %+v\nwant %+v", got, want)
	}
	if err := h.Resume(t.Context(), id2); err != nil {
		t.Fatal(err)
	}
	want[1].Paused = false
	if got := machines(t, h); !reflect.DeepEqual(got, want) {
		t.Errorf("when it goes on: got  %+v\nwant %+v", got, want)
	}
}

func TestWhatRuns(t *testing.T) {
	virsh := virttest.New(t, machine("a", id1, "/srv/a"), machine("b", id2, "/srv/b"))
	h := libvirt.Host{Run: virsh.Run}
	want := func(want map[string]bool) {
		t.Helper()
		if got, err := h.Running(t.Context()); err != nil || !maps.Equal(got, want) {
			t.Errorf("got %v, %v, want %v", got, err, want)
		}
	}
	want(map[string]bool{id1: true, id2: true})
	virsh.Ask(t, "suspend", id1) // it is on, and stands still
	if err := h.Shutdown(t.Context(), id2); err != nil {
		t.Fatal(err)
	}
	want(map[string]bool{id1: true, id2: false})
}

func TestAHostWithoutMachines(t *testing.T) {
	if got := machines(t, libvirt.Host{Run: virttest.New(t).Run}); len(got) != 0 {
		t.Errorf("got %+v", got)
	}
}

// No answer must never pass for "there is no such machine".
func TestALibvirtThatDoesNotAnswer(t *testing.T) {
	t.Run("because it isn't there", func(t *testing.T) {
		h := libvirt.Host{Run: func(ctx context.Context, c run.Cmd) error {
			c.Args = append([]string{"virsh", "--connect", "qemu+unix:///system?socket=" + t.TempDir() + "/none"}, c.Args[3:]...)
			return run.Run(ctx, c)
		}}
		if got, err := h.Machines(t.Context()); err == nil || !strings.Contains(err.Error(), "failed to connect") {
			t.Errorf("got %+v and the error %v, want libvirt's own", got, err)
		}
	})
	t.Run("because it hangs", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h := libvirt.Host{Run: func(ctx context.Context, _ run.Cmd) error {
				<-ctx.Done()
				return context.Cause(ctx)
			}}
			start := time.Now()
			if got, err := h.Machines(t.Context()); err == nil || !strings.Contains(err.Error(), "has not answered") {
				t.Errorf("got %+v and the error %v, want that libvirt has not answered", got, err)
			}
			if took := time.Since(start); took > 2*time.Minute {
				t.Errorf("nautikon waited %v", took)
			}
		})
	})
}

// It could be one with the name that nautikon wants for its own.
func TestAMachineThatCannotBeReadIsNotLeftOut(t *testing.T) {
	virsh := virttest.New(t, machine("keeper", id1, "/srv/other.qcow2"))
	h := libvirt.Host{Run: func(ctx context.Context, c run.Cmd) error {
		if slices.Contains(c.Args, "dumpxml") {
			return errors.New("not today")
		}
		return virsh.Run(ctx, c)
	}}
	if got, err := h.Machines(t.Context()); err == nil {
		t.Errorf("got %+v and no error", got)
	}
}

func TestRemove(t *testing.T) {
	const (
		ns  = ` xmlns:test='http://libvirt.org/schemas/domain/test/1.0'`
		off = `<test:runstate` + ns + `>5</test:runstate>`
		// virsh managedsave does the same, but sometimes hangs: it can miss that its
		// second thread is done.
		saved = off + `<test:hasmanagedsave` + ns + `/>`
	)
	for state, tt := range map[string]struct {
		xml     string // for libvirt's test driver
		command []string
	}{
		"off":                    {off, nil},
		"running":                {"", nil},
		"off, with a snapshot":   {off, []string{"snapshot-create-as", id2, "before"}},
		"off, with saved memory": {saved, nil},
	} {
		t.Run(state, func(t *testing.T) {
			virsh := virttest.New(t,
				machine("other", id1, "/srv/other.qcow2"),
				// virsh would take the name 1 for the running machine with that number.
				strings.Replace(machine("1", id2, "/srv/1.qcow2"), "<devices>", tt.xml+"<devices>", 1))
			h := libvirt.Host{Run: virsh.Run}
			if tt.command != nil {
				virsh.Ask(t, tt.command...)
			}
			before := machines(t, h)
			if err := h.Remove(t.Context(), before[1].UUID); err != nil {
				t.Fatal(err)
			}
			if after := machines(t, h); !reflect.DeepEqual(after, before[:1]) {
				t.Errorf("left are %+v, want %+v", after, before[:1])
			}
			i := slices.IndexFunc(virsh.Calls, func(call string) bool { return strings.HasPrefix(call, "undefine ") })
			if i < 0 || !strings.Contains(virsh.Calls[i], "--nvram") {
				t.Errorf("virsh got %q, which would leave the firmware's settings behind", virsh.Calls)
			}
		})
	}
}

func TestDefineNeverReplacesAnotherMachine(t *testing.T) {
	h := libvirt.Host{Run: virttest.New(t, machine("keeper", id1, "/srv/other.qcow2")).Run}
	before := machines(t, h)
	if err := h.Define(t.Context(), spec("keeper", id2)); err == nil || !strings.Contains(err.Error(), id1) {
		t.Errorf("error %v, want libvirt's", err)
	}
	if after := machines(t, h); !reflect.DeepEqual(after, before) {
		t.Errorf("there are now %+v, want %+v", after, before)
	}
}

func TestWhatAMachineHas(t *testing.T) {
	virsh := virttest.New(t)
	h := libvirt.Host{Run: virsh.Run}
	if err := h.Define(t.Context(), spec("keeper", id1)); err != nil {
		t.Fatal(err)
	}
	// libvirt ignores what it doesn't know, unless it checks the definition.
	if call := virsh.Calls[0]; !strings.Contains(call, "--validate") {
		t.Errorf("virsh got %q", call)
	}
	text := virsh.Ask(t, "dumpxml", id1)
	for what, part := range map[string]string{
		"2 GiB of memory": "<memory unit='KiB'>2097152</memory>",
		"3 CPUs":          "<vcpu placement='static'>3</vcpu>",
		"the host's CPU":  "<cpu mode='host-passthrough'",
		"UEFI":            "<os firmware='efi'>",
		"ACPI, which UEFI and virsh shutdown need": "<acpi/>",
		"a clock in UTC, as Linux expects":         "<clock offset='utc'>",
		"a start after it crashed":                 "<on_crash>restart</on_crash>",
		"a disk that it starts from":               "<boot dev='hd'/>",
		"a disk that gives back what it frees":     "<driver name='qemu' type='qcow2' discard='unmap'/>",
		"its system disk":                          "<target dev='vda' bus='virtio'/>\n      <serial>system</serial>",
		"its data disk":                            "<target dev='vdb' bus='virtio'/>\n      <serial>data</serial>",
		"its first-boot files, read-only":          "<target dev='vdc' bus='virtio'/>\n      <readonly/>",
		"a card on libvirt's network":              "<mac address='52:54:00:00:00:01'/>\n      <source network='default'/>",
		"a card on the host's bridge":              "<mac address='52:54:00:00:00:02'/>\n      <source bridge='br0'/>",
		"a card that shares the host's":            "<mac address='52:54:00:00:00:03'/>\n      <source dev='enp1s0' mode='bridge'/>",
		"a console for virsh console":              "<console type='pty'",
		"a channel for the guest agent":            "name='org.qemu.guest_agent.0'",
		"random numbers for the first start":       "<rng model='virtio'>",
	} {
		if !strings.Contains(text, part) {
			t.Errorf("the machine doesn't have %s: no %s in\n%s", what, part, text)
		}
	}
	if n := strings.Count(text, "<model type='virtio'/>"); n != 3 {
		t.Errorf("%d of 3 cards are fast", n)
	}
	// Servers start without them, and a TPM needs a program more on the host. UEFI reads
	// a CD while it starts, and that can take very long.
	for _, part := range []string{"<tpm", "<video", "<graphics", "cdrom"} {
		if strings.Contains(text, part) {
			t.Errorf("the machine has %s", part)
		}
	}
}

// Tinkerbell installs such a machine.
func TestAMachineThatStartsFromTheNetwork(t *testing.T) {
	virsh := virttest.New(t)
	h := libvirt.Host{Run: virsh.Run}
	node := libvirt.Spec{
		Name: "platform-0", UUID: id1, CPUs: 2, Memory: 4, Netboot: true, Log: `/srv/<a> & 'b' "c"/console.log`,
		Disks: []libvirt.Disk{{File: "/srv/system.qcow2", Serial: "system"}}, Cards: []libvirt.Card{{MAC: "52:54:00:00:00:01", Network: "default"}},
		Files: map[string]string{"opt/org.example/two": "/srv/two", "opt/org.example/one": `/srv/<a> & 'b' "c"/one`},
	}
	if err := h.Define(t.Context(), node); err != nil {
		t.Fatal(err)
	}
	text := virsh.Ask(t, "dumpxml", id1)
	for what, part := range map[string]string{
		"its disk, and the network if that is empty":        "<boot dev='hd'/>\n    <boot dev='network'/>",
		"firmware that starts programs without a signature": "<feature enabled='no' name='secure-boot'/>",
		"a file with what it says":                          "<log file='/srv/&lt;a&gt; &amp; &apos;b&apos; &quot;c&quot;/console.log' append='on'/>",
		"a console for virsh console":                       "<console type='pty'",
		"its disk":                                          "<target dev='vda' bus='virtio'/>\n      <serial>system</serial>",
		"files that only it can read": "<sysinfo type='fwcfg'>\n    <entry name='opt/org.example/one' file='/srv/&lt;a&gt; &amp; &apos;b&apos; &quot;c&quot;/one'/>\n" +
			"    <entry name='opt/org.example/two' file='/srv/two'/>\n  </sysinfo>",
	} {
		if !strings.Contains(text, part) {
			t.Errorf("the machine doesn't have %s: no %s in\n%s", what, part, text)
		}
	}
	if n := strings.Count(text, "<disk "); n != 1 {
		t.Errorf("it has %d disks:\n%s", n, text)
	}
	if err := h.Define(t.Context(), spec("keeper", id2)); err != nil {
		t.Fatal(err)
	}
	text = virsh.Ask(t, "dumpxml", id2)
	for _, part := range []string{"<boot dev='network'", "secure-boot", "<log ", "<sysinfo"} {
		if strings.Contains(text, part) {
			t.Errorf("the keeper, which starts from its disk, has %s", part)
		}
	}
}

// A server does this for one start, and a virtual machine keeps its order. So it has to change
// before the start, and back again after it.
func TestTheNetworkFirst(t *testing.T) {
	virsh := virttest.New(t)
	h := libvirt.Host{Run: virsh.Run}
	node := libvirt.Spec{
		Name: "platform-0", UUID: id1, CPUs: 2, Memory: 4, Netboot: true, Log: "/srv/console.log",
		Disks: []libvirt.Disk{{File: "/srv/system.qcow2", Serial: "system"}}, Cards: []libvirt.Card{{MAC: "52:54:00:00:00:01", Network: "default"}},
	}
	if err := h.Define(t.Context(), node); err != nil {
		t.Fatal(err)
	}
	before := virsh.Ask(t, "dumpxml", "--inactive", id1)
	const disk, network = "    <boot dev='hd'/>\n", "    <boot dev='network'/>\n"
	set := func(first bool, calls int) {
		t.Helper()
		virsh.Calls = nil
		if err := h.NetworkFirst(t.Context(), id1, first); err != nil {
			t.Fatal(err)
		}
		if len(virsh.Calls) != calls {
			t.Errorf("virsh got %q", virsh.Calls)
		}
		want := before
		if first {
			want = strings.Replace(before, disk+network, network+disk, 1)
		}
		if got := virsh.Ask(t, "dumpxml", "--inactive", id1); got != want {
			t.Errorf("at the next start it is\n%s\nand not\n%s", got, want)
		}
		if got, err := h.AsksNetworkFirst(t.Context(), id1); err != nil || got != first {
			t.Errorf("it says %t, %v", got, err)
		}
	}
	set(false, 1) // nothing to do
	set(true, 2)
	set(true, 1)
	if err := h.Start(t.Context(), id1); err != nil {
		t.Fatal(err)
	}
	set(false, 2)
	// This time it still asks the network first.
	if now := virsh.Ask(t, "dumpxml", id1); !strings.Contains(now, network+disk) || !strings.Contains(now, "<domain type='kvm' id='") {
		t.Errorf("now it is\n%s", now)
	}

	if err := h.Define(t.Context(), spec("keeper", id2)); err != nil {
		t.Fatal(err)
	}
	for _, uuid := range []string{id2, "00000000-0000-4000-8000-000000000009"} {
		if err := h.NetworkFirst(t.Context(), uuid, true); err == nil || !strings.Contains(err.Error(), uuid) {
			t.Errorf("%s: got %v", uuid, err)
		}
	}
}
