package install_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/cluster/clustertest"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/install"
	"github.com/jwillson/nautikon/internal/kube"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/site"
)

const password = "the password"

var encryptionKey = base64.StdEncoding.EncodeToString([]byte("a key for a test, with 32 bytes."))

// example is the management cluster of the example site, after some changes to the site file:
// what is there, and what comes in its place.
func example(t *testing.T, changes ...string) install.Cluster {
	t.Helper()
	w := hosttest.New(t)
	for i := 0; i < len(changes); i += 2 {
		w.Edit(changes[i], changes[i+1])
	}
	return describe(w.Site, w.Site.InOrder()[0])
}

func describe(s *site.Site, c site.NamedCluster) install.Cluster {
	all := install.Cluster{
		NamedCluster: c, Site: s,
		Keys:  secrets.Cluster{Certificate: []byte("the certificate\n"), Key: []byte("the CA's key\n"), Encryption: encryptionKey},
		Power: secrets.Power{Password: password},
		Login: "ssh-ed25519 AAAALOGIN nautikon: example #1",
		Image: install.Image{URL: "http://192.0.2.1:8088/node.raw.gz", SHA256: strings.Repeat("0", 64)},
		MACs:  map[string]string{},
	}
	for i, m := range c.Machines {
		all.MACs[m.Name] = fmt.Sprintf("52:54:00:00:00:%02x", i)
	}
	return all
}

// with two workers, because the site file allows that for every cluster.
var workers = []string{
	"management-1, role: control-plane, address: 192.0.2.42, cpus: 4, memory_gib: 8, system_disk_gib: 40}\n      - {name: management-2, role: control-plane",
	"management-1, role: worker, address: 192.0.2.42, cpus: 4, memory_gib: 8, system_disk_gib: 40}\n      - {name: management-2, role: worker",
}

func TestTheAPIServerTakesTheObjects(t *testing.T) {
	t.Parallel()
	server := clustertest.New(t)
	server.Installers()
	for name, changes := range map[string][]string{"three control planes": nil, "one, and two workers": workers} {
		objects := example(t, changes...).Objects()
		data, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "List", "items": objects})
		if err != nil {
			t.Fatal(err)
		}
		// It refuses a field that it doesn't know.
		if got, err := server.Try(string(data), "apply", "--server-side", "--filename=-"); err != nil || strings.Count(got, "serverside-applied") != len(objects) {
			t.Errorf("%s: %v: %s", name, err, got)
		}
		// So does it with what a machine starts before it has an API server.
		for _, path := range []string{"/etc/kubernetes/manifests/kube-vip.yaml", "/etc/kubernetes/manifests/apiserver-proxy.yaml"} {
			if got, err := server.Try(files(t, objects, controlPlane)[path], "create", "--dry-run=server", "--filename=-"); err != nil {
				t.Errorf("%s: %s: %v: %s", name, path, err, got)
			}
		}
	}
}

// Where the settings of a machine are, in the objects for control planes and for workers.
var (
	controlPlane = []string{"KubeadmControlPlane", "management-control-plane", "spec", "kubeadmConfigSpec"}
	worker       = []string{"KubeadmConfigTemplate", "management-1", "spec", "template", "spec"}
)

func settings(t *testing.T, objects []any, at []string) any {
	t.Helper()
	found := kube.At(kube.Find(objects, at[0], at[1]), at[2:]...)
	if found == nil {
		t.Fatalf("there is no %s %s", at[0], at[1])
	}
	return found
}

// files returns what a machine finds on its disk, by the path.
func files(t *testing.T, objects []any, at []string) map[string]string {
	t.Helper()
	all := map[string]string{}
	for _, f := range kube.List(settings(t, objects, at), "files") {
		// Nobody but root has to read them. Only the proxy isn't root.
		readers := "0600"
		if kube.Text(f, "path") == "/etc/kubernetes/apiserver-proxy/haproxy.cfg" {
			readers = "0644"
		}
		if kube.Text(f, "owner") != "root:root" || kube.Text(f, "permissions") != readers {
			t.Errorf("%s belongs to %s, with the rights %s", kube.Text(f, "path"), kube.Text(f, "owner"), kube.Text(f, "permissions"))
		}
		all[kube.Text(f, "path")] = kube.Text(f, "content")
	}
	return all
}

// rights returns who may read one of these files.
func rights(t *testing.T, objects []any, at []string, path string) fs.FileMode {
	t.Helper()
	for _, f := range kube.List(settings(t, objects, at), "files") {
		if kube.Text(f, "path") == path {
			mode, err := strconv.ParseUint(kube.Text(f, "permissions"), 8, 32)
			if err != nil {
				t.Fatal(err)
			}
			return fs.FileMode(mode)
		}
	}
	t.Fatalf("there is no %s", path)
	return 0
}

// walk calls a function for everything in an object that has a name.
func walk(value any, name string, found func(name string, value any)) {
	found(name, value)
	switch value := value.(type) {
	case map[string]any:
		for name, inner := range value {
			walk(inner, name, found)
		}
	case []any:
		for _, inner := range value {
			walk(inner, name, found)
		}
	}
}

func TestTheObjectsBelongTogether(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		changes  []string
		machines map[string][]string // that a template can get
		kinds    map[string]int
	}{
		"three control planes": {
			machines: map[string][]string{"management-control-plane": {"management-0", "management-1", "management-2"}},
			kinds: map[string]int{
				"Namespace": 1, "Secret": 2, "Machine": 3, "Hardware": 3, "TinkerbellCluster": 1, "Cluster": 1,
				"KubeadmControlPlane": 1, "TinkerbellMachineTemplate": 1,
			},
		},
		"one, and two workers": {
			changes:  workers,
			machines: map[string][]string{"management-control-plane": {"management-0"}, "management-1": {"management-1"}, "management-2": {"management-2"}},
			kinds: map[string]int{
				"Namespace": 1, "Secret": 2, "Machine": 3, "Hardware": 3, "TinkerbellCluster": 1, "Cluster": 1,
				"KubeadmControlPlane": 1, "TinkerbellMachineTemplate": 3, "KubeadmConfigTemplate": 2, "MachineDeployment": 2,
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			objects := example(t, test.changes...).Objects()
			kinds, seen := map[string]int{}, map[string]bool{}
			for _, o := range objects {
				kind := kube.Text(o, "kind")
				kinds[kind]++
				if namespace := kube.Text(o, "metadata", "namespace"); namespace != "cluster-management" && kind != "Namespace" {
					t.Errorf("%s %s is in %q", kind, kube.Text(o, "metadata", "name"), namespace)
				}
				walk(o, "", func(name string, value any) {
					wanted := kube.Text(value, "kind")
					if name == "authSecretRef" {
						wanted = "Secret"
					}
					// What an object needs comes before it, so nobody misses anything.
					if strings.HasSuffix(name, "Ref") && !seen[wanted+" "+kube.Text(value, "name")] {
						t.Errorf("%s %s needs %s %s, which is not there before", kind, kube.Text(o, "metadata", "name"), wanted, kube.Text(value, "name"))
					}
				})
				seen[kind+" "+kube.Text(o, "metadata", "name")] = true
			}
			if !maps.Equal(kinds, test.kinds) {
				t.Errorf("got %v\nwant %v", kinds, test.kinds)
			}
			if kube.Text(objects[0], "metadata", "name") != "cluster-management" || kube.Text(objects[len(objects)-1], "kind") != "Cluster" {
				t.Error("they start with something else than the namespace, or nobody waits for the cluster")
			}

			got := map[string][]string{}
			for _, o := range objects {
				if kube.Text(o, "kind") != "TinkerbellMachineTemplate" {
					continue
				}
				terms := kube.List(o, "spec", "template", "spec", "hardwareAffinity", "required")
				if len(terms) != 1 {
					t.Fatalf("got %v", terms)
				}
				labels, _ := kube.At(terms[0], "labelSelector", "matchLabels").(map[string]any)
				for _, h := range objects {
					has, _ := kube.At(h, "metadata", "labels").(map[string]any)
					if kube.Text(h, "kind") == "Hardware" && len(labels) > 1 && !slices.ContainsFunc(slices.Collect(maps.Keys(labels)), func(l string) bool { return labels[l] != has[l] }) {
						got[kube.Text(o, "metadata", "name")] = append(got[kube.Text(o, "metadata", "name")], kube.Text(h, "metadata", "name"))
					}
				}
			}
			if !maps.EqualFunc(got, test.machines, slices.Equal) {
				t.Errorf("the templates get %v\nwant %v", got, test.machines)
			}
			if n := kube.At(kube.Find(objects, "KubeadmControlPlane", "management-control-plane"), "spec", "replicas"); fmt.Sprint(n) != fmt.Sprint(len(test.machines["management-control-plane"])) {
				t.Errorf("it has %v control planes", n)
			}
		})
	}
}

// Whoever may read the objects, other than the Secrets, must not get a key. Cluster API puts
// the one of the CA somewhere else, and nautikon has no way to change that.
func TestKeysAreOnlyInSecrets(t *testing.T) {
	t.Parallel()
	for _, o := range example(t).Objects() {
		data, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"the CA's key", password, encryptionKey} {
			for _, form := range []string{secret, base64.StdEncoding.EncodeToString([]byte(secret)), base64.StdEncoding.EncodeToString([]byte(secret + "\n"))} {
				if strings.Contains(string(data), form) && (kube.Text(o, "kind") != "Secret" || secret == encryptionKey) {
					t.Errorf("%s %s has %q", kube.Text(o, "kind"), kube.Text(o, "metadata", "name"), secret)
				}
			}
		}
	}
}

func TestTheSecrets(t *testing.T) {
	t.Parallel()
	objects := example(t).Objects()
	decoded := func(name string) map[string]string {
		t.Helper()
		all := map[string]string{}
		data, _ := kube.At(kube.Find(objects, "Secret", name), "data").(map[string]any)
		for key := range data {
			value, err := base64.StdEncoding.DecodeString(kube.Text(data, key))
			if err != nil {
				t.Fatal(err)
			}
			all[key] = string(value)
		}
		return all
	}
	// Cluster API makes a CA of its own if it doesn't find one with exactly this name, type and label.
	ca := kube.Find(objects, "Secret", "management-ca")
	if kube.Text(ca, "type") != "cluster.x-k8s.io/secret" || kube.Text(ca, "metadata", "labels", "cluster.x-k8s.io/cluster-name") != "management" {
		t.Errorf("got %v", ca)
	}
	if got := decoded("management-ca"); !maps.Equal(got, map[string]string{"tls.crt": "the certificate\n", "tls.key": "the CA's key\n"}) {
		t.Errorf("got %q", got)
	}
	if got := decoded("power"); !maps.Equal(got, map[string]string{"username": "nautikon", "password": password}) {
		t.Errorf("got %q", got)
	}
}

func TestWhatTinkerbellKnowsOfAMachine(t *testing.T) {
	t.Parallel()
	objects := example(t).Objects()
	// Until Tinkerbell has something to do with it, the machine must get no system over the network.
	same(t, text(t, kube.At(kube.Find(objects, "Hardware", "management-1"), "spec")), `
auto: {enrollmentEnabled: false}
bmcRef: {apiGroup: bmc.tinkerbell.org, kind: Machine, name: management-1}
disks: [{device: /dev/vda}]
interfaces:
- dhcp:
    arch: x86_64
    hostname: management-1
    ip: {address: 192.0.2.42, gateway: 192.0.2.1, netmask: 255.255.255.0}
    mac: '52:54:00:00:00:01'
    name_servers: [192.0.2.1]
    uefi: true
  netboot: {allowPXE: false, allowWorkflow: true}
metadata: {instance: {hostname: management-1, id: '52:54:00:00:00:01'}}
`)
	same(t, text(t, kube.At(kube.Find(objects, "Machine", "management-1"), "spec")), `
connection:
  authSecretRef: {name: power, namespace: cluster-management}
  host: 192.0.2.2
  insecureTLS: false
  port: 8623
  providerOptions: {preferredOrder: [gofish], redfish: {port: 8623, systemName: management-1, useBasicAuth: true}}
`)
	// It starts from the network once. Then it is switched off, because only a new start gives
	// it the order back in which its disk is the first.
	same(t, text(t, kube.At(kube.Find(objects, "TinkerbellMachineTemplate", "management-control-plane"), "spec", "template", "spec", "bootOptions")), `
bootMode: customboot
custombootConfig:
  preparingActions: [{powerAction: 'off'}, {oneTimeBootDeviceAction: {device: [pxe], efiBoot: true}}, {powerAction: 'on'}]
  postActions: [{powerAction: 'off'}, {powerAction: 'on'}]
`)
}

// Without workers, somebody else has to do the work.
func TestWhereTheWorkIsDone(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		changes []string
		want    string
	}{
		"only control planes": {want: "{taints: []}"},
		"with workers":        {changes: workers, want: "null"}, // what kubeadm does by itself
	} {
		all := settings(t, example(t, test.changes...).Objects(), controlPlane)
		for _, start := range []string{"initConfiguration", "joinConfiguration"} {
			t.Log(name, start)
			same(t, text(t, kube.At(all, start, "nodeRegistration")), test.want)
		}
	}
}

// There is no spare machine. So a new one can only come when an old one has gone.
func TestHowMachinesAreReplaced(t *testing.T) {
	t.Parallel()
	same(t, text(t, kube.At(kube.Find(example(t).Objects(), "KubeadmControlPlane", "management-control-plane"), "spec", "rollout")), "{strategy: {type: RollingUpdate, rollingUpdate: {maxSurge: 0}}}")
	objects := example(t, workers...).Objects()
	// Cluster API refuses this for less than three.
	same(t, text(t, kube.At(kube.Find(objects, "KubeadmControlPlane", "management-control-plane"), "spec", "rollout")), "null")
	same(t, text(t, kube.At(kube.Find(objects, "MachineDeployment", "management-1"), "spec", "rollout")), "{strategy: {type: RollingUpdate, rollingUpdate: {maxSurge: 0, maxUnavailable: 1}}}")
}

func text(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
