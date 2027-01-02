package host_test

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/site"
	"github.com/jwillson/nautikon/internal/steps"
)

// build runs steps, and returns what they say.
func (w *world) build(list func(*host.Host) []steps.Step) (string, error) {
	w.t.Helper()
	h, _ := host.Examine(w.t.Context(), w.System(), w.Site)
	w.Virsh.Calls = nil
	var out strings.Builder
	err := steps.Run(w.t.Context(), &out, list(h))
	return out.String(), err
}

// changes returns the commands so far that change something.
func (w *world) changes() string {
	var all []string
	for _, call := range w.Virsh.Calls {
		switch command, _, _ := strings.Cut(call, " "); command {
		case "list", "dumpxml", "net-list", "net-dumpxml":
		default:
			all = append(all, command)
		}
	}
	return strings.Join(all, " ")
}

func (w *world) want(got string, err error, parts ...string) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
	for _, part := range parts {
		if !strings.Contains(got, part) {
			w.t.Errorf("there is no %q in\n%s", part, got)
		}
	}
}

func network(h *host.Host) []steps.Step { return []steps.Step{h.Network()} }

func TestTheMachinesNetwork(t *testing.T) {
	w := newWorld(t)
	got, err := w.build(network)
	w.want(got, err, "missing  the network example: it is not there\n", "made     the network example, in ")
	w.want(w.Virsh.Ask(t, "net-dumpxml", "example"), nil, "address='192.0.2.2'", "prefix='24'", "<dns enable='no'/>")

	got, err = w.build(network)
	w.want(got, err, "ok       the network example\n")
	if w.changes() != "" {
		t.Errorf("it changed something: %s", w.changes())
	}

	w.Virsh.Ask(t, "net-destroy", "example")
	got, err = w.build(network)
	w.want(got, err, "missing  the network example: it is off\n", "made ")
	if w.changes() != "net-start" {
		t.Errorf("it did more than start it: %s", w.changes())
	}
}

func TestTheNetworkOfSomebodyElse(t *testing.T) {
	w := newWorld(t)
	other := filepath.Join(t.TempDir(), "other.xml")
	if err := os.WriteFile(other, []byte("<network><name>example</name><forward mode='nat'/><ip address='198.51.100.1' prefix='24'/></network>"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.Virsh.Ask(t, "net-define", other)
	if got, err := w.build(network); err == nil || !strings.Contains(err.Error(), "another network called example") || w.changes() != "" {
		t.Errorf("got %s, %v, changes %s", got, err, w.changes())
	}
}

// server offers one file, and counts how often somebody asks for it.
func server(t *testing.T, content []byte, answer http.HandlerFunc) (image host.Download, asked *int) {
	t.Helper()
	asked = new(int)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*asked++
		if r.Header.Get("User-Agent") != "nautikon" {
			t.Errorf("the server hears from %q", r.Header.Get("User-Agent"))
		}
		answer(w, r)
	}))
	t.Cleanup(s.Close)
	return host.Download{Name: "Ubuntu", URL: s.URL + "/ubuntu.img", SHA256: fmt.Sprintf("%x", sha256.Sum256(content))}, asked
}

func TestDownload(t *testing.T) {
	w := newWorld(t)
	content := bytes.Repeat([]byte("Ubuntu "), 100_000)
	image, asked := server(t, content, func(a http.ResponseWriter, _ *http.Request) {
		if _, err := a.Write(content); err != nil {
			t.Error(err)
		}
	})
	download := func(h *host.Host) []steps.Step { return []steps.Step{h.Download(image)} }
	got, err := w.build(download)
	w.want(got, err, "missing  Ubuntu: it is not there\n", "made     Ubuntu, in ")
	files := list(t, w.Site.Host.Images)
	if len(files) != 1 || !strings.Contains(files[0], image.SHA256) {
		t.Fatalf("the folder has %q", files)
	}
	path := filepath.Join(w.Site.Host.Images, files[0])
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, content) {
		t.Errorf("got %d bytes, %v", len(data), err)
	}
	// Every machine reads it, and so does QEMU, which has another user.
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o444 {
		t.Errorf("got %v, %v", info.Mode(), err)
	}
	if got, err = w.build(download); err != nil || got != "ok       Ubuntu\n" || *asked != 1 {
		t.Errorf("the second time: got %s, %v, asked %d times", got, err, *asked)
	}
}

// archive is what a project publishes: its program, and a few things around it, such as a
// folder with the same name.
func archive(t *testing.T) []byte {
	t.Helper()
	var data bytes.Buffer
	zipped := gzip.NewWriter(&data)
	files := tar.NewWriter(zipped)
	for _, f := range [][2]string{{"tool/", ""}, {"tool/README.md", "about the tool"}, {"tool/etc/not-the-tool", "x"}, {"tool/tool", "the tool"}, {"tool/LICENSE", "free"}} {
		if err := files.WriteHeader(&tar.Header{Name: f[0], Mode: 0o755, Size: int64(len(f[1]))}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(files, f[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(files.Close(), zipped.Close()); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func TestAProgramFromAnArchive(t *testing.T) {
	w := newWorld(t)
	content := archive(t)
	tool, asked := server(t, content, func(a http.ResponseWriter, _ *http.Request) {
		if _, err := a.Write(content); err != nil {
			t.Error(err)
		}
	})
	tool.Name, tool.Program = "tool 1.0", "tool"
	tool.URL = strings.Replace(tool.URL, "ubuntu.img", "tool.tar.gz", 1)
	// A run that was killed can leave the archive, and half of the program.
	base := filepath.Join(w.Site.Host.Images, "base")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".tool.tar.gz", ".tool.tar.gz.part", ".tool.part"} {
		if err := os.WriteFile(filepath.Join(base, tool.SHA256+name), []byte("half"), 0o444); err != nil {
			t.Fatal(err)
		}
	}
	download := func(h *host.Host) []steps.Step { return []steps.Step{h.Download(tool)} }
	got, err := w.build(download)
	w.want(got, err, "missing  tool 1.0: it is not there\n", "made     tool 1.0, in ")
	h, _ := host.Examine(t.Context(), w.System(), w.Site)
	if data, err := os.ReadFile(h.File(tool)); err != nil || string(data) != "the tool" {
		t.Errorf("got %q, %v", data, err)
	}
	if info, err := os.Stat(h.File(tool)); err != nil || info.Mode().Perm() != 0o555 {
		t.Errorf("nobody can run it: %v, %v", info.Mode(), err)
	}
	if files := list(t, w.Site.Host.Images); len(files) != 1 {
		t.Errorf("the folder has %q", files)
	}
	if got, err = w.build(download); err != nil || got != "ok       tool 1.0\n" || *asked != 1 {
		t.Errorf("the second time: got %s, %v, asked %d times", got, err, *asked)
	}

	tool.Program = "other"
	if _, err := w.build(download); err == nil || !strings.Contains(err.Error(), "there is no other in it") {
		t.Errorf("got %v", err)
	}
	if files := list(t, w.Site.Host.Images); len(files) != 1 {
		t.Errorf("the folder has %q", files)
	}
}

// Some projects publish their program as it is.
func TestAProgramWithoutAnArchive(t *testing.T) {
	w := newWorld(t)
	const text = "#!/bin/sh\necho it runs\n"
	tool, _ := server(t, []byte(text), func(a http.ResponseWriter, _ *http.Request) {
		if _, err := io.WriteString(a, text); err != nil {
			t.Error(err)
		}
	})
	tool.Name, tool.Program = "tool 1.0", "tool"
	got, err := w.build(func(h *host.Host) []steps.Step { return []steps.Step{h.Download(tool)} })
	w.want(got, err, "missing  tool 1.0: it is not there\n", "made     tool 1.0, in ")
	h, _ := host.Examine(t.Context(), w.System(), w.Site)
	var out strings.Builder
	if err := run.Run(t.Context(), run.Cmd{Args: []string{h.File(tool)}, Stdout: &out}); err != nil || out.String() != "it runs\n" {
		t.Errorf("got %q, %v", out.String(), err)
	}
	if files := list(t, w.Site.Host.Images); len(files) != 1 {
		t.Errorf("the folder has %q", files)
	}
}

// A run that was killed can leave half a file.
func TestHalfAFile(t *testing.T) {
	w := newWorld(t)
	content := []byte("Ubuntu")
	image, _ := server(t, content, func(a http.ResponseWriter, _ *http.Request) {
		if _, err := a.Write(content); err != nil {
			t.Error(err)
		}
	})
	w.qemuImg("--version")
	for name, mode := range map[string]os.FileMode{
		"base/" + image.SHA256 + ".qcow2.part": 0o444, "machines/example-gateway/seed.iso.part": 0o600,
		"machines/example-gateway/system.qcow2.part": 0o644, "machines/example-gateway/data.qcow2.part": 0o644,
	} {
		path := filepath.Join(w.Site.Host.Images, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte("half"), mode)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := w.build(func(h *host.Host) []steps.Step { return []steps.Step{h.Download(image)} })
	w.want(got, err, "made ")
	got, err = w.gateway(w.image())
	w.want(got, err, "made ")
	if files := list(t, w.Site.Host.Images); len(files) != 5 || strings.Contains(strings.Join(files, " "), ".part") {
		t.Errorf("there is %q", files)
	}
}

func TestADownloadThatFails(t *testing.T) {
	content := bytes.Repeat([]byte("Ubuntu "), 100_000)
	for _, test := range []struct {
		name   string
		answer http.HandlerFunc
		want   string
	}{
		{"it is not there", func(a http.ResponseWriter, _ *http.Request) { a.WriteHeader(http.StatusNotFound) }, "404 Not Found"},
		{"another file", func(a http.ResponseWriter, _ *http.Request) {
			if _, err := io.WriteString(a, "a login page"); err != nil {
				t.Error(err)
			}
		}, "it is another file than the one that nautikon knows"},
		{"it breaks off", func(a http.ResponseWriter, _ *http.Request) {
			a.Header().Set("Content-Length", fmt.Sprint(len(content)))
			if _, err := a.Write(content[:1000]); err != nil {
				t.Error(err)
			}
		}, "unexpected EOF"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := newWorld(t)
			image, _ := server(t, content, test.answer)
			_, err := w.build(func(h *host.Host) []steps.Step { return []steps.Step{h.Download(image)} })
			if err == nil || !strings.Contains(err.Error(), test.want) || !strings.Contains(err.Error(), image.URL) {
				t.Errorf("got %v, want %s", err, test.want)
			}
			if files := list(t, w.Site.Host.Images); len(files) != 0 {
				t.Errorf("there is %q", files)
			}
		})
	}
}

// A server can stop sending without hanging up.
func TestADownloadThatStops(t *testing.T) {
	w := newWorld(t)
	system, client := w.System(), http.Client{}
	system.Get = func(r *http.Request) (*http.Response, error) { return client.Do(r) }
	h, _ := host.Examine(t.Context(), system, w.Site)
	for _, test := range []struct {
		answer string
		pieces int
	}{{"", 0}, {"HTTP/1.1 200 OK\r\nContent-Length: 1000\r\n\r\n", 5}} {
		t.Run(fmt.Sprintf("after %d pieces", test.pieces), func(t *testing.T) { stall(t, h, &client, test.answer, test.pieces) })
	}
	if files := list(t, w.Site.Host.Images); len(files) != 0 {
		t.Errorf("there is %q", files)
	}
}

func stall(t *testing.T, h *host.Host, client *http.Client, answer string, pieces int) {
	synctest.Test(t, func(t *testing.T) {
		near, far := net.Pipe()
		client.Transport = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return near, nil }}
		var wg sync.WaitGroup
		wg.Go(func() {
			if _, err := http.ReadRequest(bufio.NewReader(far)); err != nil {
				t.Error(err)
			}
			if _, err := io.WriteString(far, answer); err != nil {
				t.Error(err)
			}
			for range pieces {
				time.Sleep(50 * time.Second) // slow, but something comes
				if _, err := io.WriteString(far, "Ubuntu"); err != nil {
					t.Error(err)
				}
			}
			if _, err := io.Copy(io.Discard, far); err != nil { // until the other side hangs up
				t.Error(err)
			}
		})
		begin := time.Now()
		err := h.Download(host.Download{Name: "Ubuntu", URL: "http://example.org/ubuntu.img"}).Make(t.Context())
		if err == nil || !strings.Contains(err.Error(), "nothing has come for 1m0s") || time.Since(begin) != time.Duration(pieces)*50*time.Second+time.Minute {
			t.Errorf("got %v after %v", err, time.Since(begin))
		}
		wg.Wait()
	})
}

// list returns the files in a folder and below.
func list(t *testing.T, dir string) []string {
	t.Helper()
	var all []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			all = append(all, strings.TrimPrefix(path, dir+"/"))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

// image is a small disk in place of Ubuntu's, which is there already.
func (w *world) image() host.Download {
	w.t.Helper()
	i := host.Download{Name: "Ubuntu", SHA256: strings.Repeat("ab", 32)}
	h, _ := host.Examine(w.t.Context(), w.System(), w.Site)
	path := h.File(i)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		w.t.Fatal(err)
	}
	w.qemuImg("create", "-q", "-f", "qcow2", path, "3G")
	return i
}

func (w *world) qemuImg(args ...string) string {
	w.t.Helper()
	if !run.Find("qemu-img") && os.Getenv("CI") == "" {
		w.t.Skip("only with qemu-img")
	}
	var out strings.Builder
	if err := run.Run(w.t.Context(), run.Cmd{Args: append([]string{"qemu-img"}, args...), Stdout: &out}); err != nil {
		w.t.Fatal(err)
	}
	return out.String()
}

var keys = host.Keys{
	Login:   secrets.SSHKey{Public: "ssh-ed25519 LOGIN"},
	Machine: secrets.SSHKey{Private: "the private key", Public: "ssh-ed25519 MACHINE"},
}

func (w *world) gateway(i host.Download) (string, error) {
	return w.build(func(h *host.Host) []steps.Step {
		return []steps.Step{h.Network(), h.Machine(w.Site.ServiceMachines()[0], i, keys)}
	})
}

// seed returns the text on the disk from which the gateway sets itself up.
func (w *world) seed() string {
	w.t.Helper()
	disk, err := os.ReadFile(filepath.Join(w.Site.Host.Images, "machines", "example-gateway", "seed.iso"))
	if err != nil {
		w.t.Fatal(err)
	}
	return strings.ToValidUTF8(strings.ReplaceAll(string(disk), "\x00", ""), "")
}

func TestTheGatewaysMachine(t *testing.T) {
	// On some systems, others have no rights to a new file. QEMU needs them.
	defer syscall.Umask(syscall.Umask(0o077))
	w := newWorld(t)
	i := w.image()
	got, err := w.gateway(i)
	w.want(got, err, "missing  the machine example-gateway: it is not there\n", "made     the machine example-gateway, in ")

	dir := filepath.Join(w.Site.Host.Images, "machines", "example-gateway")
	definition := w.Virsh.Ask(t, "dumpxml", "example-gateway")
	w.want(definition, nil,
		"<vcpu placement='static'>2</vcpu>", "<memory unit='KiB'>2097152</memory>",
		"<source file='"+dir+"/system.qcow2'/>", "<serial>data</serial>", "<source file='"+dir+"/data.qcow2'/>", "<source file='"+dir+"/seed.iso'/>",
		"<source dev='enp1s0' mode='bridge'/>", "<source network='example'/>")
	w.want(w.Virsh.Ask(t, "dominfo", "example-gateway"), nil, "State:          running", "Autostart:      enable")

	for name, want := range map[string]struct {
		size int64
		base string
	}{"system": {20 << 30, i.SHA256}, "data": {40 << 30, ""}} {
		var info struct {
			Size int64  `json:"virtual-size"`
			Base string `json:"backing-filename"`
		}
		if err := json.Unmarshal([]byte(w.qemuImg("info", "--output=json", filepath.Join(dir, name+".qcow2"))), &info); err != nil {
			t.Fatal(err)
		}
		if info.Size != want.size || !strings.Contains(info.Base, want.base) || want.base == "" && info.Base != "" {
			t.Errorf("the %s disk is %+v", name, info)
		}
	}
	// QEMU has to get to the disks. The seed has a private key in it.
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o711 {
		t.Errorf("got %v, %v", info.Mode(), err)
	}
	if info, err := os.Stat(filepath.Join(dir, "seed.iso")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("got %v, %v", info.Mode(), err)
	}
	seed := w.seed()
	w.want(seed, nil, "ssh-ed25519 LOGIN", "the private key", "ssh-ed25519 MACHINE", "192.0.2.1/24", "203.0.113.37/24", "via: 203.0.113.1", "203.0.113.53")
	// Both cards have the same address in the definition as in the machine's own settings.
	cards := regexp.MustCompile(`<mac address='(52:54:00:[0-9a-f:]+)'/>`).FindAllStringSubmatch(definition, -1)
	if len(cards) != 2 || cards[0][1] == cards[1][1] {
		t.Fatalf("the cards are %q", cards)
	}
	w.want(seed, nil, cards[0][1], cards[1][1])

	got, err = w.gateway(i)
	w.want(got, err, "ok       the machine example-gateway\n")
	if w.changes() != "" {
		t.Errorf("it changed something: %s", w.changes())
	}
}

// It has nothing that would have to outlive it, and one way to the world.
func TestTheKeepersMachine(t *testing.T) {
	w := newWorld(t)
	i := w.image()
	got, err := w.build(func(h *host.Host) []steps.Step { return []steps.Step{h.Network(), h.Machine(w.Site.Keeper(), i, keys)} })
	w.want(got, err, "missing  the machine example-keeper: it is not there\n", "made     the machine example-keeper, in ")
	files := list(t, filepath.Join(w.Site.Host.Images, "machines"))
	if strings.Join(files, " ") != "example-keeper/seed.iso example-keeper/system.qcow2" {
		t.Errorf("there is %q", files)
	}
	definition := w.Virsh.Ask(t, "dumpxml", "example-keeper")
	if strings.Count(definition, "<disk ") != 2 || strings.Count(definition, "<interface ") != 1 || !strings.Contains(definition, "<source network='example'/>") {
		t.Errorf("got %s", definition)
	}
	disk, err := os.ReadFile(filepath.Join(w.Site.Host.Images, "machines/example-keeper/seed.iso"))
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"- 192.0.2.12/24", "via: 192.0.2.1", "hostname: example-keeper"} {
		if !bytes.Contains(disk, []byte(part)) {
			t.Errorf("there is no %q on the disk for its first start", part)
		}
	}
	if bytes.Contains(disk, []byte("/srv")) {
		t.Error("it waits for a data disk")
	}
}

// hidden is what only the cluster's machine may read.
var hidden = map[string][]byte{"opt/org.example/secret": []byte("hunter2")}

// node makes the first machine of the management cluster.
func (w *world) node() (string, error) {
	return w.build(func(h *host.Host) []steps.Step {
		return []steps.Step{h.Network(), h.Node(w.Site.Clusters.Management.Machines[0], hidden)}
	})
}

// Cluster API turns it on, and Tinkerbell installs it. Here it only gets ready for that.
func TestTheMachineOfACluster(t *testing.T) {
	w := newWorld(t)
	w.qemuImg("--version")
	got, err := w.node()
	w.want(got, err, "missing  the machine management-0: it is not there\n", "made     the machine management-0, in ")
	dir := filepath.Join(w.Site.Host.Images, "machines", "management-0")
	definition := w.Virsh.Ask(t, "dumpxml", "management-0")
	w.want(definition, nil,
		"<vcpu placement='static'>4</vcpu>", "<memory unit='KiB'>8388608</memory>", "<boot dev='hd'/>\n    <boot dev='network'/>",
		"<source file='"+dir+"/system.qcow2'/>", "<log file='"+dir+"/console.log' append='on'/>", "<source network='example'/>",
		"<entry name='opt/org.example/secret' file='"+dir+"/secret'/>")
	if strings.Count(definition, "<disk ") != 1 || strings.Count(definition, "<interface ") != 1 {
		t.Errorf("got %s", definition)
	}
	w.want(w.Virsh.Ask(t, "dominfo", "management-0"), nil, "State:          shut off", "Autostart:      enable")
	w.want(w.qemuImg("info", filepath.Join(dir, "system.qcow2")), nil, "virtual size: 40 GiB")
	secret := filepath.Join(dir, "secret")
	secretIsThere := func() {
		t.Helper()
		info, err := os.Stat(secret)
		if err != nil || info.Mode() != 0o600 {
			t.Errorf("got %v, %v", info, err)
		}
		if text, err := os.ReadFile(secret); err != nil || string(text) != "hunter2" {
			t.Errorf("got %q, %v", text, err)
		}
	}
	secretIsThere()
	// Otherwise libvirt would make it, and only root could read it.
	log := filepath.Join(dir, "console.log")
	if info, err := os.Stat(log); err != nil || info.Mode() != 0o600 {
		t.Errorf("got %v, %v", info, err)
	}

	fine := func(when string) {
		t.Helper()
		got, err := w.node()
		w.want(got, err, "ok       the machine management-0\n")
		if w.changes() != "" {
			t.Errorf("%s, it changed something: %s", when, w.changes())
		}
	}
	fine("while it is off")
	w.Virsh.Ask(t, "start", "management-0")
	fine("while it is on")

	w.Virsh.Ask(t, "suspend", "management-0")
	got, err = w.node()
	w.want(got, err, "missing  the machine management-0: it is paused, as libvirt does when the host's disk is full\n", "made  ")
	if w.changes() != "resume" {
		t.Errorf("it did more than let it go on: %s", w.changes())
	}

	// The cluster is on its disk. What it said last can tell why the machine is gone.
	w.qemuImg("resize", "-q", filepath.Join(dir, "system.qcow2"), "+1G")
	if err := errors.Join(os.WriteFile(log, []byte("its last words"), 0o600), os.Chmod(log, 0o400)); err != nil {
		t.Fatal(err)
	}
	// While it is on, libvirt gives this file to QEMU's user.
	if err := errors.Join(os.WriteFile(secret, []byte("an older one"), 0o600), os.Chmod(secret, 0)); err != nil {
		t.Fatal(err)
	}
	w.Virsh.Ask(t, "destroy", "management-0")
	w.Virsh.Ask(t, "undefine", "management-0")
	got, err = w.node()
	w.want(got, err, "missing  the machine management-0: it is not there\n", "made  ")
	w.want(w.qemuImg("info", filepath.Join(dir, "system.qcow2")), nil, "virtual size: 41 GiB")
	if text, err := os.ReadFile(log); err != nil || string(text) != "its last words" {
		t.Errorf("got %q, %v", text, err)
	}
	if again := w.Virsh.Ask(t, "dumpxml", "management-0"); again != definition {
		t.Errorf("first it was\n%s\nand then\n%s", definition, again)
	}
	secretIsThere()
}

// Tinkerbell erases a machine's disk. So nautikon has to know for sure that there is nothing.
func TestAnEmptyDisk(t *testing.T) {
	w := newWorld(t)
	w.qemuImg("--version")
	temporary := t.TempDir()
	t.Setenv("TMPDIR", temporary)
	m := w.Site.Clusters.Management.Machines[0]
	empty := func() error {
		h, _ := host.Examine(t.Context(), w.System(), w.Site)
		return h.Empty(t.Context(), m)
	}
	if err := empty(); err != nil {
		t.Errorf("a machine that isn't there: %v", err)
	}
	got, err := w.node()
	w.want(got, err, "made  ")
	if err := empty(); err != nil {
		t.Errorf("a new machine: %v", err)
	}
	disk := filepath.Join(w.Site.Host.Images, "machines", "management-0", "system.qcow2")
	// While the machine is on, only QEMU's user can read its disk.
	if err := os.Chmod(disk, 0); err != nil {
		t.Fatal(err)
	}
	if err := empty(); err != nil {
		t.Errorf("a new machine that is on: %v", err)
	}
	for _, size := range []site.Count{20, 400} { // somebody has changed the site file
		m.SystemDiskGiB = size
		if err := empty(); err != nil {
			t.Errorf("a new machine that should have %d GiB: %v", size, err)
		}
	}
	if err := os.Chmod(disk, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run.Run(t.Context(), run.Cmd{Args: []string{"qemu-io", "-c", "write 20G 512", disk}}); err != nil {
		t.Fatal(err)
	}
	if err := empty(); err == nil || err.Error() != "management-0 has something on its disk, "+disk {
		t.Errorf("a machine with a single sector on its disk: %v", err)
	}
	if files := list(t, temporary); len(files) > 0 {
		t.Errorf("there is still %q", files)
	}
}

func TestTheAddressesOfTheCards(t *testing.T) {
	w := newWorld(t)
	w.qemuImg("--version")
	if _, err := w.node(); err != nil {
		t.Fatal(err)
	}
	h, _ := host.Examine(t.Context(), w.System(), w.Site)
	all := h.MACs(w.Site.Clusters.Management.Machines)
	if len(all) != 3 || !strings.Contains(w.Virsh.Ask(t, "dumpxml", "management-0"), "<mac address='"+all["management-0"]+"'/>") || all["management-0"] == all["management-1"] {
		t.Errorf("got %v", all)
	}
}

// The host has started again, or somebody has turned the machines off.
func TestTurningMachinesOn(t *testing.T) {
	w := newWorld(t)
	w.qemuImg("--version")
	machines := w.Site.Clusters.Management.Machines
	_, err := w.build(func(h *host.Host) []steps.Step {
		return []steps.Step{h.Network(), h.Node(machines[0], nil), h.Node(machines[1], nil), h.Node(w.Site.Clusters.Platform.Machines[0], nil)}
	})
	if err != nil {
		t.Fatal(err)
	}
	h, _ := host.Examine(t.Context(), w.System(), w.Site)
	off := func(want string) {
		t.Helper()
		if got, err := h.Off(t.Context(), machines); err != nil || got != want {
			t.Errorf("there is off: %q, %v, and not %q", got, err, want)
		}
	}
	off("management-0")
	w.Virsh.Ask(t, "start", "management-0")
	off("management-1")
	w.Virsh.Calls = nil
	if err := h.TurnOn(t.Context(), machines); err != nil || w.changes() != "start" {
		t.Errorf("got %v, and it did %q", err, w.changes())
	}
	off("")
	w.want(w.Virsh.Ask(t, "dominfo", "management-0"), nil, "State:          running")
	w.want(w.Virsh.Ask(t, "dominfo", "platform-0"), nil, "State:          shut off")
}

func TestAMachineWithoutSecrets(t *testing.T) {
	w := newWorld(t)
	w.qemuImg("--version")
	got, err := w.build(func(h *host.Host) []steps.Step {
		return []steps.Step{h.Network(), h.Node(w.Site.Clusters.Platform.Machines[0], nil)}
	})
	w.want(got, err, "made     the machine platform-0, in ")
	if definition := w.Virsh.Ask(t, "dumpxml", "platform-0"); strings.Contains(definition, "sysinfo") {
		t.Errorf("got %s", definition)
	}
}

func TestAMachineThatIsOff(t *testing.T) {
	w := newWorld(t)
	i := w.image()
	if _, err := w.gateway(i); err != nil {
		t.Fatal(err)
	}
	w.Virsh.Ask(t, "destroy", "example-gateway")
	files := list(t, w.Site.Host.Images)
	got, err := w.gateway(i)
	w.want(got, err, "missing  the machine example-gateway: it is off\n")
	if w.changes() != "start" || strings.Join(files, " ") != strings.Join(list(t, w.Site.Host.Images), " ") {
		t.Errorf("it did more than start it: %s", w.changes())
	}
}

// virsh says that such a machine is running.
func TestAMachineThatIsPaused(t *testing.T) {
	w := newWorld(t)
	i := w.image()
	if _, err := w.gateway(i); err != nil {
		t.Fatal(err)
	}
	w.Virsh.Ask(t, "suspend", "example-gateway")
	got, err := w.gateway(i)
	w.want(got, err, "missing  the machine example-gateway: it is paused, as libvirt does when the host's disk is full\n", "made  ")
	if w.changes() != "resume" {
		t.Errorf("it did more than let it go on: %s", w.changes())
	}
}

// The machine is gone, or the last run ended before it was there. What is on the data
// disk stays, and the rest is made anew.
func TestTheDataOutlivesTheMachine(t *testing.T) {
	w := newWorld(t)
	i := w.image()
	if _, err := w.gateway(i); err != nil {
		t.Fatal(err)
	}
	first := w.Virsh.Ask(t, "dumpxml", "--inactive", "example-gateway")
	w.Virsh.Ask(t, "destroy", "example-gateway")
	w.Virsh.Ask(t, "undefine", "example-gateway")
	dir := filepath.Join(w.Site.Host.Images, "machines", "example-gateway")
	data, system := filepath.Join(dir, "data.qcow2"), filepath.Join(dir, "system.qcow2")
	w.qemuImg("resize", "-q", data, "+1G")
	w.qemuImg("resize", "-q", system, "+1G")
	if _, err := w.gateway(i); err != nil {
		t.Fatal(err)
	}
	w.want(w.qemuImg("info", data), nil, "virtual size: 41 GiB")
	w.want(w.qemuImg("info", system), nil, "virtual size: 20 GiB")
	// It is the same machine for everybody: DHCP gives it the same address again.
	if again := w.Virsh.Ask(t, "dumpxml", "--inactive", "example-gateway"); again != first {
		t.Errorf("first it was\n%s\nand then\n%s", first, again)
	}
}

// What nautikon tells a person to do about a machine that doesn't come up has to work, and
// nothing that somebody needs is gone then.
func TestAMachineThatDoesNotComeUp(t *testing.T) {
	w := newWorld(t)
	i := w.image()
	if _, err := w.gateway(i); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(w.Site.Host.Images, "machines", "example-gateway")
	data, system := filepath.Join(dir, "data.qcow2"), filepath.Join(dir, "system.qcow2")
	w.qemuImg("resize", "-q", data, "+1G")
	w.qemuImg("resize", "-q", system, "+1G")

	h, _ := host.Examine(t.Context(), w.System(), w.Site)
	says, script, _ := strings.Cut(h.Remake(w.Site.Gateway()), "\n")
	if !strings.Contains(says, "A data disk stays") {
		t.Errorf("it says %q", says)
	}
	for _, args := range asked(t, script, "virsh") {
		if slices.Contains(args, "undefine") && !slices.Contains(args, "--nvram") {
			t.Errorf("libvirt refuses %q for a machine with UEFI", args)
		}
		if err := w.Virsh.Run(t.Context(), run.Cmd{Args: args}); err != nil {
			t.Error(err)
		}
	}
	out, err := w.gateway(i)
	w.want(out, err, "missing  the machine example-gateway: it is not there")
	w.want(w.qemuImg("info", data), nil, "virtual size: 41 GiB")
	w.want(w.qemuImg("info", system), nil, "virtual size: 20 GiB")
}

func TestTheMachineOfSomebodyElse(t *testing.T) {
	w := newWorld(t)
	i := w.image()
	path := filepath.Join(t.TempDir(), "other.xml")
	if err := os.WriteFile(path, []byte(machine("example-gateway", "/srv/other.qcow2")), 0o600); err != nil {
		t.Fatal(err)
	}
	w.Virsh.Ask(t, "define", path)
	_, err := w.gateway(i)
	if err == nil || !strings.Contains(err.Error(), "another virtual machine is called example-gateway") || strings.Contains(w.changes(), "start") && !strings.HasSuffix(w.changes(), "net-start") {
		t.Errorf("got %v, changes %s", err, w.changes())
	}
}

// Two hosts can have a site of the same name, and their gateways can be in one network.
func TestEachHostHasItsOwnNetworkCards(t *testing.T) {
	seen := map[string]bool{}
	for _, id := range []string{"0123456789abcdef0123456789abcdef\n", "fedcba9876543210fedcba9876543210\n"} {
		w := newWorld(t)
		w.File("etc/machine-id", id)
		if _, err := w.gateway(w.image()); err != nil {
			t.Fatal(err)
		}
		definition := w.Virsh.Ask(t, "dumpxml", "example-gateway")
		if strings.Contains(definition, strings.TrimSpace(id)) {
			t.Error("the definition shows the host's id")
		}
		for _, found := range regexp.MustCompile(`<mac address='([^']+)'/>|<uuid>([^<]+)</uuid>`).FindAllStringSubmatch(definition, -1) {
			if seen[found[1]+found[2]] {
				t.Errorf("both hosts have %s", found[0])
			}
			seen[found[1]+found[2]] = true
		}
	}
	if len(seen) != 6 {
		t.Errorf("got %v", seen)
	}
}

func TestWhereTheCardsLead(t *testing.T) {
	for _, test := range []struct {
		name     string
		old, new string
		files    []string
		want     []string // in the definition
		seed     []string
		not      string
	}{
		{"a bridge", "uplink: {", "uplink: {interface: br0, ", []string{"sys/class/net/br0/type", "sys/class/net/br0/bridge/bridge_id"}, []string{"<source bridge='br0'/>"}, []string{"203.0.113.37/24"}, "mode='bridge'"},
		{"an address from DHCP", ", router: 203.0.113.1, gateway: 203.0.113.37}", "}", nil, []string{"<source dev='enp1s0' mode='bridge'/>"}, []string{"dhcp4: true"}, ""},
		{"DNS servers of its own", "gateway: 203.0.113.37}", "gateway: 203.0.113.37, dns: [198.51.100.53]}", nil, nil, []string{"198.51.100.53"}, ""},
		{"the site has a router", "  # What the site has already", "  existing: {router: 192.0.2.3}\n  # What the site has already", nil, []string{"<source network='example'/>"}, []string{"via: 192.0.2.3", "203.0.113.53"}, "enp1s0"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := newWorld(t)
			w.Edit(test.old, test.new)
			for _, name := range test.files {
				w.File(name, "1\n")
			}
			if _, err := w.gateway(w.image()); err != nil {
				t.Fatal(err)
			}
			definition := w.Virsh.Ask(t, "dumpxml", "example-gateway")
			w.want(definition, nil, test.want...)
			if test.not != "" && strings.Contains(definition, test.not) {
				t.Errorf("there is %q in\n%s", test.not, definition)
			}
			w.want(w.seed(), nil, test.seed...)
		})
	}
}

func TestDNSServers(t *testing.T) {
	const own = "nameserver 127.0.0.53\noptions edns0\nsearch example.org\n"
	for _, test := range []struct {
		name, resolv, resolved string
		old, new               string
		want                   string
	}{
		{"the file that everybody has", "# a comment\nnameserver 203.0.113.53\nnameserver\t198.51.100.53\n", "", "", "", "203.0.113.53 198.51.100.53"},
		{"behind systemd-resolved", own, "nameserver 203.0.113.54\n", "", "", "203.0.113.54"},
		{"beside systemd-resolved", "nameserver 203.0.113.53\n", "nameserver 203.0.113.54\n", "", "", "203.0.113.53"},
		{"without the site's own", own, "nameserver 203.0.113.54\n", "gateway: 203.0.113.37}", "gateway: 203.0.113.37, dns: [198.51.100.1, 198.51.100.2]}", "198.51.100.1 198.51.100.2"},
		{"not the host itself, and no IPv6", "nameserver 127.0.0.1\nnameserver 2001:db8::53\nnameserver 192.0.2.2\nnameserver 203.0.113.55\n", "", "", "", "203.0.113.55"},
		{"none", own, "", "", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := newWorld(t)
			if test.old != "" {
				w.Edit(test.old, test.new)
			}
			w.File("etc/resolv.conf", test.resolv)
			delete(w.Files, "run/systemd/resolve/resolv.conf")
			if test.resolved != "" {
				w.File("run/systemd/resolve/resolv.conf", test.resolved)
			}
			h, _ := host.Examine(t.Context(), w.System(), w.Site)
			var got []string
			for _, a := range h.DNS() {
				got = append(got, a.String())
			}
			if strings.Join(got, " ") != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
			missing, _ := w.examine()
			if test.want != "" && len(missing) != 0 || test.want == "" && (len(missing) != 1 || !strings.Contains(missing[0].Error(), "network.uplink.dns")) {
				t.Errorf("doctor says %v", missing)
			}
		})
	}
}

// end is what a run panics with that is killed. Nothing after that place runs any more.
type end struct{}

// each makes one machine of each kind.
func (w *world) each(i host.Download) func(*host.Host) []steps.Step {
	return func(h *host.Host) []steps.Step {
		return []steps.Step{h.Network(), h.Machine(w.Site.Gateway(), i, keys), h.Node(w.Site.Clusters.Management.Machines[0], hidden)}
	}
}

// until does what each does, but the run is killed before its n-th command. It says
// whether the run got that far.
func (w *world) until(n int, i host.Download) (killed bool) {
	w.t.Helper()
	h, _ := host.Examine(w.t.Context(), w.System(), w.Site)
	w.Before = func() {
		if n--; n < 0 {
			panic(end{})
		}
	}
	defer func() {
		w.Before = func() {}
		if r := recover(); r != nil {
			if r != (end{}) {
				panic(r)
			}
			killed = true
		}
	}()
	if err := steps.Run(w.t.Context(), io.Discard, w.each(i)(h)); err != nil {
		w.t.Fatal(err)
	}
	return false
}

// state is everything that a run leaves on the host.
func (w *world) state() string {
	w.t.Helper()
	text := w.Virsh.Ask(w.t, "net-dumpxml", "example") + w.Virsh.Ask(w.t, "net-info", "example")
	for _, name := range []string{"example-gateway", "management-0"} {
		text += w.Virsh.Ask(w.t, "dumpxml", "--inactive", name) + w.Virsh.Ask(w.t, "dominfo", name)
	}
	text += strings.Join(list(w.t, w.Site.Host.Images), "\n")
	text = strings.ReplaceAll(text, w.Site.Host.Images, "FOLDER")
	return regexp.MustCompile(`(?m)^.*(<uuid>|UUID:|CPU time).*\n|<mac address='52:54:00:[0-9a-f:]+'/>`).ReplaceAllString(text, "")
}

// The power can go at any time. The next run finishes what the last one began.
func TestARunThatIsKilledAnywhere(t *testing.T) {
	whole := newWorld(t)
	if whole.until(1000, whole.image()) {
		t.Fatal("a run needs more than 1000 commands")
	}
	want := whole.state()
	for n := 0; ; n++ {
		w := newWorld(t)
		i := w.image()
		killed := w.until(n, i)
		if _, err := w.build(w.each(i)); err != nil {
			t.Errorf("killed before command %d: %v", n, err)
		} else if got := w.state(); got != want {
			t.Errorf("killed before command %d: got\n%s\nwant\n%s", n, got, want)
		}
		if !killed {
			t.Logf("killed before each of %d commands", n)
			return
		}
	}
}

func TestOneRunAtATime(t *testing.T) {
	w := newWorld(t)
	h, _ := host.Examine(t.Context(), w.System(), w.Site)
	unlock, err := h.Lock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Lock(); err == nil || !strings.Contains(err.Error(), "another nautikon is building example") {
		t.Errorf("got %v", err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	if unlock, err = h.Lock(); err != nil {
		t.Fatal(err)
	}
	if err := unlock(); err != nil {
		t.Error(err)
	}
}
