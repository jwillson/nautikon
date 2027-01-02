package install_test

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"text/template"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/jwillson/nautikon/internal/kube"
	"github.com/jwillson/nautikon/internal/run"
)

// action is the one thing that Tinkerbell does on a machine.
type action struct {
	Name, Image string
	Timeout     int
	Command     []string
	Environment map[string]string
}

// workflow fills a template in for a machine, as Tinkerbell does, and returns what it then
// has to do.
func workflow(t *testing.T, text string, hardware any) action {
	t.Helper()
	functions := template.FuncMap{"toJson": func(value any) (string, error) {
		data, err := json.Marshal(value)
		return string(data), err
	}}
	id := kube.At(hardware, "spec", "metadata", "instance", "id")
	var filled bytes.Buffer
	if err := template.Must(template.New("").Option("missingkey=error").Funcs(functions).Parse(text)).Execute(&filled, map[string]any{"hardware": hardware, "device_1": id}); err != nil {
		t.Fatal(err)
	}
	var w struct {
		Version       string
		Name          string
		GlobalTimeout int `yaml:"global_timeout"`
		Tasks         []struct {
			Name, Worker string
			Volumes      []string
			Actions      []action
		}
	}
	if err := yaml.Load(filled.Bytes(), &w, yaml.WithKnownFields()); err != nil {
		t.Fatalf("%v in\n%s", err, filled.String())
	}
	if len(w.Tasks) != 1 || len(w.Tasks[0].Actions) != 1 || w.Version != "0.1" || w.Name == "" || w.Tasks[0].Name == "" || w.Tasks[0].Actions[0].Name == "" {
		t.Fatalf("got %+v", w)
	}
	// The one that runs there has the first card's address as its name.
	if w.Tasks[0].Worker != id || id == nil {
		t.Errorf("it is for %q, and the machine is %v", w.Tasks[0].Worker, id)
	}
	if !slices.Equal(w.Tasks[0].Volumes, []string{"/dev:/dev"}) {
		t.Errorf("it gets at %q", w.Tasks[0].Volumes)
	}
	a := w.Tasks[0].Actions[0]
	if a.Timeout < 1200 || w.GlobalTimeout < a.Timeout+600 {
		t.Errorf("it may take %d s, and all of it %d s", a.Timeout, w.GlobalTimeout)
	}
	return a
}

// machine is one whose disks are files. Tinkerbell's agent installs it in a container.
type machine struct {
	*testing.T
	folder string
}

// newMachine returns one with two disks: vda has somebody's data, and vdb is for the system.
func newMachine(t *testing.T) machine {
	t.Helper()
	m := machine{t, t.TempDir()}
	for name, text := range map[string]string{
		"vda": "somebody's data", "vdb": "nothing",
		"block/loop0/size": "0\n", "block/vda/serial": "systematic", "block/vdb/serial": "system", // Linux writes no line break
		// What needs a real disk only says what it got.
		"bin/blockdev": `#!/bin/sh` + "\n" + `echo "blockdev $*" >>/test/calls; [ "$(wc -l </test/calls)" -gt 1 ] && echo >/dev/vdb1`, // somebody has the disk open at first
		"bin/mount":    `#!/bin/sh` + "\n" + `echo "mount $*" >>/test/calls; [ -e "$3" ]`,
		"bin/umount":   `#!/bin/sh` + "\n" + `echo "umount $*" >>/test/calls`,
		"bin/sleep":    `#!/bin/sh` + "\n" + `echo "sleep $*" >>/test/sleeps; [ "$1" != 1 ] || exec /bin/sleep 0.1`,
	} {
		path := filepath.Join(m.folder, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(text), 0o755)); err != nil { //nolint:gosec // some of them are programs
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(m.folder, "root"), 0o755); err != nil {
		t.Fatal(err)
	}
	return m
}

// installs runs an action as Tinkerbell's agent does.
func (m machine) installs(a action) (string, error) {
	m.Helper()
	needsPodman(m.T)
	args := []string{"podman", "run", "--rm", "--quiet", "--network=host", "--entrypoint=" + a.Command[0], "--env=PATH=/test/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"--volume=" + m.folder + ":/test", "--volume=" + m.folder + "/block:/sys/block:ro", "--volume=" + m.folder + "/root:/mnt",
		"--volume=" + m.folder + "/vda:/dev/vda", "--volume=" + m.folder + "/vdb:/dev/vdb"}
	for name, value := range a.Environment {
		args = append(args, "--env="+name+"="+value)
	}
	var out strings.Builder
	err := run.Run(m.Context(), run.Cmd{Args: slices.Concat(args, []string{a.Image}, a.Command[1:]), Stdout: &out, Stderr: &out})
	return out.String(), err
}

func (m machine) read(name string) string {
	m.Helper()
	data, err := os.ReadFile(filepath.Join(m.folder, name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		m.Fatal(err)
	}
	return string(data)
}

// userData is what Cluster API gives a machine at its first start, with everything that could
// come out changed.
const userData = "## template: jinja\n#cloud-config\n\nwrite_files:\n-   path: /a\n    content: |\n      -----BEGIN \"'$HOME\\n%s `id` <&> \u2028é\n\truncmd: [\"a\\\\b\"]\n\n"

// pack returns the disk of an image as the server has it.
func pack(t *testing.T, disk []byte) []byte {
	t.Helper()
	var packed bytes.Buffer
	zip := gzip.NewWriter(&packed)
	_, err := zip.Write(disk)
	if err := errors.Join(err, zip.Close()); err != nil {
		t.Fatal(err)
	}
	return packed.Bytes()
}

// server hands the image out, unless a test has something else in mind for the first requests.
func server(t *testing.T, packed []byte, others ...http.HandlerFunc) (url, sum string) {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(others) > 0 {
			next := others[0]
			others = others[1:]
			next(w, r)
			return
		}
		if r.URL.EscapedPath() != "/my%20node.raw.gz" {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(packed))
	}))
	t.Cleanup(s.Close)
	return s.URL + "/my%20node.raw.gz", fmt.Sprintf("%x", sha256.Sum256(packed))
}

func TestTheInstallation(t *testing.T) {
	t.Parallel()
	disk := bytes.Repeat([]byte("a new system\n"), 300_000)
	packed := pack(t, disk)
	half := func(w http.ResponseWriter, r *http.Request) { // the connection breaks
		w.Header().Set("Content-Length", "1000000")
		if _, err := w.Write([]byte("half of it")); err != nil {
			t.Error(err)
		}
	}
	changed := func(w http.ResponseWriter, r *http.Request) { // such as another image under the same name
		zip := gzip.NewWriter(w)
		if _, err := zip.Write([]byte("another system")); err != nil {
			t.Error(err)
		}
		if err := zip.Close(); err != nil {
			t.Error(err)
		}
	}
	missing := http.NotFound
	for name, test := range map[string]struct {
		others []http.HandlerFunc // what the server does first
		change func(machine)
		packed []byte // packed if nil
		sleeps int
		fails  string // what it says then
	}{
		"at once":                                      {},
		"after a few downloads that fail":              {others: []http.HandlerFunc{half, changed, missing, half}, sleeps: 4},
		"with another image each time":                 {others: []http.HandlerFunc{changed, changed, changed, changed, changed}, sleeps: 4, fails: "The image didn't arrive as it has to be"},
		"without an image":                             {others: []http.HandlerFunc{missing, missing, missing, missing, missing}, sleeps: 4, fails: "404"},
		"with an image that was broken from the start": {packed: packed[:len(packed)-100], sleeps: 4, fails: "The image didn't arrive as it has to be"},
		"without its disk": {
			change: func(m machine) {
				if err := os.WriteFile(filepath.Join(m.folder, "block/vdb/serial"), []byte("data"), 0o600); err != nil {
					m.Fatal(err)
				}
			},
			fails: "There is no disk called system",
		},
		"with two of them": {
			change: func(m machine) {
				if err := os.WriteFile(filepath.Join(m.folder, "block/vda/serial"), []byte("system"), 0o600); err != nil {
					m.Fatal(err)
				}
			},
			fails: "There is no disk called system",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			if test.change != nil {
				test.change(m)
			}
			c := example(t)
			if test.packed == nil {
				test.packed = packed
			}
			c.Image.URL, c.Image.SHA256 = server(t, test.packed, test.others...)
			objects := c.Objects()
			hardware := kube.Merge(kube.Find(objects, "Hardware", "management-1"), map[string]any{"spec": map[string]any{"userData": userData}})
			a := workflow(t, kube.Text(theOne(t, objects, "TinkerbellMachineTemplate"), "spec", "template", "spec", "templateOverride"), hardware)
			says, err := m.installs(a)

			if got := m.read("vda"); got != "somebody's data" {
				t.Errorf("the other disk has %q now", got)
			}
			if got := strings.Count(m.read("sleeps"), "sleep 10\n"); got != test.sleeps {
				t.Errorf("it has waited %d times, want %d", got, test.sleeps)
			}
			if test.fails != "" {
				if err == nil || !strings.Contains(says, test.fails) || m.read("calls") != "" {
					t.Errorf("got %v, %s, and then %s", err, says, m.read("calls"))
				}
				return
			}
			if err != nil {
				t.Fatalf("%v: %s", err, says)
			}
			if m.read("vdb") != string(disk) {
				t.Errorf("the disk has %.100q", m.read("vdb"))
			}
			if got := m.read("calls"); got != "blockdev --rereadpt /dev/vdb\nblockdev --rereadpt /dev/vdb\nmount -t ext4 /dev/vdb1 /mnt\numount /mnt\n" {
				t.Errorf("it did %s", got)
			}
			const seed = "root/var/lib/cloud/seed/nocloud"
			files, err := os.ReadDir(filepath.Join(m.folder, seed))
			if err != nil || len(files) != 3 {
				t.Fatalf("got %v, %v", files, err)
			}
			for _, file := range files {
				// Only root may read them: there is a key of the cluster in it.
				if info, err := file.Info(); err != nil || info.Mode() != 0o600 {
					t.Errorf("got %v, %v", info, err)
				}
			}
			if got := m.read(seed + "/user-data"); got != userData {
				t.Errorf("got %q\nwant %q", got, userData)
			}
			if strings.Contains(says, "BEGIN") {
				t.Errorf("it says too much: %s", says)
			}
			same(t, m.read(seed+"/meta-data"), "{instance-id: management-1, local-hostname: management-1}")
			same(t, m.read(seed+"/network-config"), `
version: 2
ethernets:
  enp1s0:
    match: {macaddress: '52:54:00:00:00:01'}
    set-name: enp1s0
    addresses: [192.0.2.42/24]
    routes: [{to: default, via: 192.0.2.1}]
    nameservers: {addresses: [192.0.2.1]}
`)
		})
	}
}

// theOne returns the only object of a kind.
func theOne(t *testing.T, objects []any, kind string) any {
	t.Helper()
	found := slices.DeleteFunc(slices.Clone(objects), func(o any) bool { return kube.Text(o, "kind") != kind })
	if len(found) != 1 {
		t.Fatalf("there are %d of the kind %s", len(found), kind)
	}
	return found[0]
}

// same compares two YAML texts by what they mean.
func same(t *testing.T, got, want string) {
	t.Helper()
	var values [2]any
	for i, text := range []string{got, want} {
		if err := yaml.Load([]byte(text), &values[i]); err != nil {
			t.Fatalf("%v in\n%s", err, text)
		}
	}
	if a, b := fmt.Sprint(values[0]), fmt.Sprint(values[1]); a != b {
		t.Errorf("got\n%s\nwant\n%s", a, b)
	}
}
