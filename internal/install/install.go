// Package install describes a cluster to Cluster API and Tinkerbell, which then install its
// machines.
package install

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"
	"text/template"

	"github.com/jwillson/nautikon/internal/kube"
	"github.com/jwillson/nautikon/internal/power"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/site"
)

//go:embed files
var files embed.FS

// Cluster is one whose machines are there, and empty.
type Cluster struct {
	site.NamedCluster
	Site  *site.Site
	Keys  secrets.Cluster
	Power secrets.Power
	Login string // the public ssh key with which nautikon logs in
	Image Image
	MACs  map[string]string // the address of each machine's network card

	// What a person gets to know if it goes wrong.
	StartOver string // how to remove all that is there of this cluster
	Consoles  string // the folder in which each machine has one with its console.log
}

// Image is the one from which the machines start.
type Image struct {
	URL    string
	SHA256 string // of the file there, and not of the disk in it
}

// Namespace is where the objects of the cluster are, on whichever cluster looks after it.
func (c Cluster) Namespace() string { return "cluster-" + c.Name }

// Checksum is the annotation by which nautikon knows whether an object is still the one that
// it would make today.
const Checksum = "nautikon/checksum"

// Objects returns what Cluster API and Tinkerbell have to know about the cluster. What an
// object needs comes before it.
func (c Cluster) Objects() []any {
	objects, err := kube.Parse(c.file("objects.yaml"))
	if err != nil {
		panic(err) // a mistake in a template, which the tests would have found
	}
	for i, o := range objects {
		if kube.Text(o, "kind") != "Namespace" {
			o = kube.Merge(o, map[string]any{"metadata": map[string]any{"namespace": c.Namespace()}})
		}
		sum := fmt.Sprintf("%x", sha256.Sum256([]byte(quoted(o))))
		objects[i] = kube.Merge(o, map[string]any{"metadata": map[string]any{"annotations": map[string]any{Checksum: sum}}})
	}
	return objects
}

// Files returns what a machine gets from the host, by the name under which its root finds it.
func (c Cluster) Files(m site.Machine) map[string][]byte {
	if m.Role != site.ControlPlane {
		return nil
	}
	return map[string][]byte{encryption: []byte(c.file("encryption.yaml"))}
}

// encryption is the name of the key for what a cluster keeps. Cluster API would give it to
// everybody who may look at a machine. QEMU's rules for names ask for a domain.
const encryption = "opt/io.github.jwillson.nautikon/encryption"

// file fills in one of the templates.
func (c Cluster) file(name string) string {
	t := template.New(name).Funcs(template.FuncMap{
		"base64": func(data any) string { return base64.StdEncoding.EncodeToString(fmt.Append(nil, data)) },
		"dict": func(pairs ...any) map[string]any {
			all := map[string]any{}
			for pair := range slices.Chunk(pairs, 2) {
				all[pair[0].(string)] = pair[1] //nolint:forcetypeassert // the same
			}
			return all
		},
		"file": func(name string) string { return quoted(c.file(name)) },
		"json": quoted,
		"script": func(name string) (string, error) {
			data, err := files.ReadFile("files/" + name)
			return quoted(string(data)), err
		},
	})
	if name == workflow {
		t.Delims("[[", "]]") // what is left is for Tinkerbell
	}
	var text bytes.Buffer
	if err := template.Must(t.ParseFS(files, "files/"+name)).Execute(&text, c); err != nil {
		panic(err) // the same
	}
	return text.String()
}

const workflow = "workflow.yaml"

// quoted returns a value as JSON, which is also YAML.
func quoted(value any) string {
	text, err := json.Marshal(value)
	if err != nil {
		panic(err) // the same
	}
	return string(text)
}

// What the templates ask for:

// ControlPlanes returns the machines that run Kubernetes itself.
func (c Cluster) ControlPlanes() []site.Machine { return c.with(true) }

// Workers returns the other ones.
func (c Cluster) Workers() []site.Machine { return c.with(false) }

func (c Cluster) with(controlPlane bool) []site.Machine {
	return slices.DeleteFunc(slices.Clone(c.Machines), func(m site.Machine) bool { return (m.Role == site.ControlPlane) != controlPlane })
}

// Netmask returns the one of the machines' network.
func (c Cluster) Netmask() string {
	return net.IP(net.CIDRMask(c.Site.Network.Machines.Bits(), 32)).String()
}

// PowerPort returns the one of the power control.
func (c Cluster) PowerPort() int { return power.Port }

// PowerUser returns who may use it.
func (c Cluster) PowerUser() string { return power.User }

// Encryption returns the path of the key for what the cluster keeps, on a new machine.
func (c Cluster) Encryption() string {
	return "/sys/firmware/qemu_fw_cfg/by_name/" + encryption + "/raw"
}

// Admins returns who may log in to a machine, with their keys. A key's comment can have
// anything in it, and Cluster API would take some of that for YAML.
func (c Cluster) Admins() map[string][]string {
	all := map[string][]string{"nautikon": {c.Login}, c.Site.Admin.User: c.Site.Admin.SSHKeys}
	for user, keys := range all {
		var short []string
		for _, key := range keys {
			short = append(short, strings.Join(strings.Fields(key)[:2], " "))
		}
		all[user] = short
	}
	return all
}
