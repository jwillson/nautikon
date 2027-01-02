package site

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// read writes the text to a file and reads it as a site file.
func read(t *testing.T, text string) (*Site, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "site.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Read(path)
	if err != nil {
		err = fmt.Errorf("%s", strings.ReplaceAll(err.Error(), path+":", ""))
	}
	return s, err
}

// change replaces a part of the example that is there exactly once, and
// returns the line it is in.
func change(t *testing.T, text, old, replacement string) (string, int) {
	t.Helper()
	if n := strings.Count(text, old); n != 1 {
		t.Fatalf("%q is in the example %d times", old, n)
	}
	before, _, _ := strings.Cut(text, old)
	return strings.Replace(text, old, replacement, 1), 1 + strings.Count(before, "\n")
}

func TestTheExampleIsInOrder(t *testing.T) {
	if _, err := read(t, string(Example)); err != nil {
		t.Error(err)
	}
}

func TestMistakes(t *testing.T) {
	const worker = "name: platform-worker-0\n"
	tests := []struct {
		name     string
		old, new string
		below    int // how many lines under old the mistake is reported
		want     string
	}{
		// The form of the file.
		{"unknown field", "host:\n", "hosts: 1\nhost:\n", 0, `there is no field "hosts"`},
		{"second document", "clusters:\n", "---\nclusters:\n", 1, "a second document starts here"},
		{"not an address", "api: 192.0.2.64", "api: 192.0.2.640", 0, `"192.0.2.640" is not an IPv4 address`},
		{"not a network", "pods: 198.19.0.0/18", "pods: 198.19.0.0", 0, `"198.19.0.0" is not an IPv4 network`},
		{"network with a machine's address", "machines: 192.0.2.0/24", "machines: 192.0.2.7/24", 0, "192.0.2.7/24 is an address in a network. The network is 192.0.2.0/24"},
		{"unknown role", "role: block", "role: blocks", 0, `"blocks" is not a role`},
		{"not a number", "cpus: 8", "cpus: -8", 0, `"-8" is not a whole number above 0`},

		// What is missing.
		{"no name", "name: example\n", "", 0, "name is missing"},
		{"no zone", "zone: k8s.example.org ", "zone: ", 0, "zone is missing"},
		{"no version", "kubernetes: v1.38.0", "kubernetes:", 0, "kubernetes is missing"},
		{"no machines' network", "  machines: 192.0.2.0/24\n", "", -1, "network.machines is missing"},
		{"no API address", "api: 192.0.2.64", "api:", 0, "clusters.platform.api is missing"},
		{"no address", "address: 192.0.2.65", "address:", 0, "platform-worker-0 has no address"},
		{"no role", "role: worker", "role:", 0, "platform-worker-0 has no role"},
		{"no memory", "memory_gib: 32", "memory_gib:", 0, "platform-worker-0 has no memory_gib"},
		{"no host address", "address: 192.0.2.2 ", "address: ", 0, "host.address is missing"},

		// Names and versions.
		{"bad site name", "name: example\n", "name: My Site\n", 0, `"My Site" can't be the site's name`},
		{"bad zone", "zone: k8s.example.org", "zone: platform..org", 0, `"platform..org" is not a domain name`},
		{"version without patch", "v1.38.0", "v1.38", 0, `"v1.38" is not a version of Kubernetes, such as v1.38.0`},
		{"name of a user that the machines have", "user: admin", "user: git", 0, `"git" can't be the name of admin.user: every machine has a user of this name already`},
		{"bad machine name", "name: storage-object-0", "name: Storage_0", 0, `"Storage_0" can't be a host name`},
		{"long machine name", "name: storage-object-0", "name: " + strings.Repeat("a", 52), 0, "has more than 51 characters"},
		{"same name twice", worker, "name: storage-object-0\n", 0, "storage-object-0 is already the name of a machine"},
		{"name of a service machine", worker, "name: example-gateway\n", 0, "example-gateway is already the name of a machine"},
		{"name of the temporary machine", worker, "name: example-temporary\n", 0, "example-temporary is already the name of a machine"},
		{"name of the DNS server", worker, "name: ns\n", 0, "ns.k8s.example.org is already the name of the site's DNS server"},
		{"long site name", "name: example\n", "name: " + strings.Repeat("a", 54) + "\n", 0, "has more than 53 characters"},
		{"private key", "- ssh-ed25519 ", "- -----BEGIN OPENSSH PRIVATE KEY----- ", 0, "this is not a public key"},

		// Networks.
		{"pods overlap with machines", "pods: 198.19.0.0/18", "pods: 192.0.0.0/16", 0, "192.0.0.0/16, overlaps with"},
		{"pods of two clusters overlap", "pods: 198.19.0.0/18", "pods: 198.18.128.0/18", 0, "clusters.platform.pods, 198.18.128.0/18, overlaps with clusters.storage.pods, 198.18.128.0/18"},
		{"storage overlaps with uplink", "{network: 203.0.113.0/24, router: 203.0.113.1, gateway: 203.0.113.37}", "{network: 198.51.0.0/16}", 0, "network.uplink.network, 198.51.0.0/16, overlaps with network.storage.network"},

		// Addresses.
		{"address claimed twice", "address: 192.0.2.65", "address: 192.0.2.90", 0, "192.0.2.90 is already the address of storage-object-0"},
		{"machine with the gateway's address", "address: 192.0.2.65", "address: 192.0.2.1", 0, "192.0.2.1 is already services.gateway"},
		{"API address of a machine", "api: 192.0.2.64", "api: 192.0.2.41", 0, "192.0.2.41 is already the address of management-0"},
		{"served address of the host", "{s3: 192.0.2.89}", "{s3: 192.0.2.2}", 0, "192.0.2.2 is already host.address"},
		{"storage address claimed twice", "storage_address: 198.51.100.65", "storage_address: 198.51.100.85", 0, "198.51.100.85 is already the storage_address of storage-block-0"},
		{"API address in the DHCP range", "api: 192.0.2.64", "api: 192.0.2.150", 0, "192.0.2.150 is in the DHCP range"},
		{"machine at the end of the DHCP range", "address: 192.0.2.65", "address: 192.0.2.200", 0, "192.0.2.200 is in the DHCP range"},
		{"address of another network", "address: 192.0.2.65", "address: 203.0.113.65", 0, "203.0.113.65 is not in network.machines, 192.0.2.0/24"},
		{"broadcast address", "address: 192.0.2.65", "address: 192.0.2.255", 0, "192.0.2.255 can't belong to a machine"},
		{"network's own address", "address: 192.0.2.65", "address: 192.0.2.0", 0, "192.0.2.0 can't belong to a machine"},
		{"DHCP range backwards", "first: 192.0.2.150", "first: 192.0.2.201", 0, "the DHCP range ends before it starts"},
		{"DHCP range elsewhere", "last: 192.0.2.200", "last: 198.51.100.200", 0, "198.51.100.200 is not in network.machines"},
		{"no end of the DHCP range", ", last: 192.0.2.200", "", 0, "network.dhcp needs first and last"},

		// The host and its uplink.
		{"no folder for images", "images: /var/lib/nautikon", "images:", 0, "host.images is missing"},
		{"folder that depends on where one is", "images: /var/lib/nautikon", "images: nautikon", 0, `"nautikon" is not the full path of a folder`},
		{"root folder", "images: /var/lib/nautikon", "images: /", 0, `"/" is not the full path of a folder`},
		{"folder with a space", "images: /var/lib/nautikon", "images: /var/my disks", 0, `host.images can't have a space, a quote, \, $ or % in it`},
		{"folder with a quote", "images: /var/lib/nautikon", "images: /var/it's", 0, `host.images can't have a space, a quote, \, $ or % in it`},
		{"folder with two quotes", "images: /var/lib/nautikon", `images: /var/"a"`, 0, `host.images can't have a space, a quote, \, $ or % in it`},
		{"folder with a variable", "images: /var/lib/nautikon", "images: /var/$USER", 0, `host.images can't have a space, a quote, \, $ or % in it`},
		{"folder with a percent sign", "images: /var/lib/nautikon", "images: /var/100%", 0, `host.images can't have a space, a quote, \, $ or % in it`},
		{"folder with a backslash", "images: /var/lib/nautikon", `images: /var/a\b`, 0, `host.images can't have a space, a quote, \, $ or % in it`},
		{"image that depends on where one is", "kubernetes: v1.38.0\n", "kubernetes: v1.38.0\nimage: node.qcow2\n", 1, `"node.qcow2" is not the full path of a .qcow2 file, such as /var/lib/nautikon/node.qcow2`},
		{"image for real machines", "kubernetes: v1.38.0\n", "kubernetes: v1.38.0\nimage: /srv/node.raw.gz\n", 1, `"/srv/node.raw.gz" is not the full path of a .qcow2 file`},
		{"bad interface", "rdma_interface: enp4s0", "rdma_interface: enp4s0/1", 0, `"enp4s0/1" is not the name of a network card`},
		{"gateway without a router", "router: 203.0.113.1, ", "", 0, "network.uplink needs both router and gateway, or neither"},
		{"uplink address elsewhere", "gateway: 203.0.113.37", "gateway: 192.0.2.37", 0, "192.0.2.37 is not in network.uplink.network, 203.0.113.0/24"},
		{"gateway with the router's address", "gateway: 203.0.113.37", "gateway: 203.0.113.1", 0, "203.0.113.1 is already network.uplink.router"},
		{"uplink without a network", "network: 203.0.113.0/24, ", "", 0, "network.uplink.network is missing"},
		{"uplink through no interface", "uplink: {network", "uplink: {interface: a/b, network", 0, `"a/b" is not the name of a network interface`},
		{"DNS server by name", "gateway: 203.0.113.37}", "gateway: 203.0.113.37, dns: [dns.example.org]}", 0, `"dns.example.org" is not an IPv4 address`},
		{"DNS server that is empty", "gateway: 203.0.113.37}", "gateway: 203.0.113.37, dns: ['']}", 0, "network.uplink.dns has an empty line"},
		{"one address instead of a network", "gateway: 203.0.113.37}", "gateway: 203.0.113.37, allow: [203.0.113.9]}", 0, `"203.0.113.9" is not an IPv4 network`},
		{"network that is empty", "gateway: 203.0.113.37}", "gateway: 203.0.113.37, allow: ['']}", 0, "network.uplink.allow has an empty line"},
		{"data disk on a control plane", "192.0.2.61, cpus: 4", "192.0.2.61, data_disk_gib: 40, cpus: 4", 0, "platform-0 has a data_disk_gib, and only workers have one"},

		{"bad name of an address", "{s3: 192.0.2.89}", "{s_3: 192.0.2.89}", 0, `"s_3" can't be the name of an address`},

		// Ranges.
		{"no range for load balancers", "    load_balancers: {first: 192.0.2.70, last: 192.0.2.79}", "    #", -5, "clusters.platform.load_balancers is missing"},
		{"range backwards", "{first: 192.0.2.70, last: 192.0.2.79}", "{first: 192.0.2.70, last: 192.0.2.69}", 0, "clusters.platform.load_balancers ends before it starts"},
		{"half a range", "{first: 192.0.2.70, last: 192.0.2.79}", "{first: 192.0.2.70}", 0, "clusters.platform.load_balancers needs first and last"},
		{"load balancers over a machine", "last: 192.0.2.79", "last: 192.0.2.81", -35, "192.0.2.81 is in clusters.platform.load_balancers, so something else could get it"},
		{"served address outside its range", "{gateway: 192.0.2.70,", "{gateway: 192.0.2.69,", 0, "192.0.2.69 is not in clusters.platform.load_balancers"},
		{"storage pods over a machine", "{first: 198.51.100.160,", "{first: 198.51.100.87,", 54, "198.51.100.87 is in network.storage.pods, so something else could get it"},
		{"machine with a pod's fixed address", "storage_address: 198.51.100.65", "storage_address: 198.51.100.193", 0, "198.51.100.193 is in network.storage.fixed, so something else could get it"},
		{"fixed addresses elsewhere", "fixed: 198.51.100.192/29", "fixed: 203.0.113.192/29", 0, "203.0.113.192/29 is not a part of network.storage.network, 198.51.100.0/24"},
		{"fixed addresses over the pods", "fixed: 198.51.100.192/29", "fixed: 198.51.100.184/29", 0, "network.storage.fixed overlaps with network.storage.pods"},
		{"no range for storage pods", "    pods: {first: 198.51.100.160, last: 198.51.100.191}", "    #", -2, "network.storage.pods needs first and last"},

		// What a tier needs.
		{"file machine without a storage address", "address: 192.0.2.87, storage_address: 198.51.100.87", "address: 192.0.2.87", 0, "storage-file-0 has no storage_address, and it serves files there"},

		{"block machine without a storage address", "        storage_address: 198.51.100.85\n", "", -4, "storage-block-0 has no storage_address, and it serves its disks there"},
		{"mirror of one disk", "          - {path: /dev/disk/by-id/ata-EXAMPLE_HOME_2, data: keep}\n", "", -2, "storage-block-0 has 1 disks, and a mirror needs exactly 2"},
		{"mirror of old and new", "ata-EXAMPLE_HOME_2, data: keep", "ata-EXAMPLE_HOME_2, data: erase", -2, "storage-block-0 would keep one disk of the tier home and erase another"},
		{"nothing said about protection", "{protect: mirror}", "{}", 0, "clusters.storage.tiers.home doesn't say how it is protected: use mirror or stripe"},
		{"unknown protection", "{protect: mirror}", "{protect: raid6}", 0, `"raid6" doesn't protect a tier: use mirror or stripe`},
		{"tier without machines", "{protect: mirror}", "{protect: mirror}\n      fast: {protect: stripe}", 1, "the tier fast has no block machine and no file machine"},
		{"tiers of another cluster", "    load_balancers:", "    tiers: {}\n    load_balancers:", 0, `there is no field "tiers"`},

		// Object machines: the release has three servers, with a disk each.
		{"two object machines", "      - {name: storage-object-2, role: object, ", "      - {name: storage-object-2, role: worker, ", -25, "clusters.storage has 2 object machines, and the release needs 3"},
		{"object machine without a disk", ", disks: [{path: /dev/disk/by-id/ata-EXAMPLE_OBJECT_2, data: erase}]", "", 0, "storage-object-2 has 0 disks, and an object machine needs exactly 1"},

		// Names that other names are made of.
		{"bad cluster name", "name: platform  #", "name: My_Platform  #", 0, `"My_Platform" can't be the name of a cluster`},
		{"two clusters of one name", "name: platform  #", "name: storage  #", 0, "storage is already the name of a cluster"},
		{"bad name for disks in the network", "    tiers:\n", "    iqn: iqn.example.org\n    tiers:\n", 0, `"iqn.example.org" is not the start of iSCSI names, such as iqn.2027-01.org.example`},

		// YAML reads these as something else, where a release has no quotes.
		{"cluster with a number for a name", "name: platform  #", "name: '42'  #", 0, `"42" can't be the name of a cluster: use small letters, digits and -, and start with a letter`},
		{"cluster with a word of YAML for a name", "name: platform  #", "name: 'on'  #", 0, `"on" can't be the name of a cluster: YAML reads it as something else`},
		{"site with a number for a name", "name: example\n", "name: 1e3\n", 0, `"1e3" can't be the site's name: use small letters, digits and -, and start with a letter`},
		{"admin with a number for a name", "  user: admin\n", "  user: '7'\n", 0, `"7" can't be the name of admin.user: use small letters`},

		// The people.
		{"bad name of a user", "name: alice", "name: Alice", 0, `"Alice" can't be the name of a user: use small letters`},
		{"user without a name", "name: alice, ", "", 0, "this user has no name"},
		{"user without a uid", "uid: 2001, ", "", 0, "alice has no uid"},
		{"uid of the system", "uid: 2001", "uid: 401", 0, "alice has the uid 401, and people have 1000 to 59999"},
		{"uid above the people's", "uid: 2001", "uid: 60000", 0, "alice has the uid 60000, and people have 1000 to 59999"},
		{"user twice", "users:\n", "users:\n  - {name: alice, uid: 2002}\n", 2, "alice is already the name of a user"},
		{"uid twice", "users:\n", "users:\n  - {name: bob, uid: 2001}\n", 2, "alice has the uid 2001, which belongs to bob"},
		{"private key of a user", "ssh_key: ssh-ed25519 ", "ssh_key: SECRET ", 0, "the ssh_key of alice is not a public key"},

		// 40 GiB was too small for the images, and 60 was enough.
		{"small system disk", "system_disk_gib: 60", "system_disk_gib: 40", 0, "platform-worker-0 has a system disk of 40 GiB, and the images on a platform worker need 60"},

		// Disks.
		{"disk claimed twice", "by-id/nvme-EXAMPLE_PLATFORM", "by-id/ata-EXAMPLE_HOME_1", 0, "ata-EXAMPLE_HOME_1 already belongs to storage-block-0"},
		{"partition of a claimed disk", "by-id/nvme-EXAMPLE_PLATFORM", "by-id/ata-EXAMPLE_HOME_1-part2", 0, "is a part of /dev/disk/by-id/ata-EXAMPLE_HOME_1, which belongs to storage-block-0"},
		{"disk of a claimed partition", "by-id/ata-EXAMPLE_HOME_1", "by-id/nvme-EXAMPLE_PLATFORM-part1", 36, "nvme-EXAMPLE_PLATFORM has a part, /dev/disk/by-id/nvme-EXAMPLE_PLATFORM-part1, which belongs to storage-block-0"},
		{"name that can move", "/dev/disk/by-id/nvme-EXAMPLE_PLATFORM", "/dev/nvme0n1", 0, `"/dev/nvme0n1" can name another disk after a restart`},
		{"path out of by-id", "by-id/nvme-EXAMPLE_PLATFORM", "by-id/../../sda", 0, "can name another disk after a restart"},
		{"nothing said about the data", "ata-EXAMPLE_OBJECT, data: erase", "ata-EXAMPLE_OBJECT", 0, "say what happens to the data on /dev/disk/by-id/ata-EXAMPLE_OBJECT"},
		{"unclear about the data", "ata-EXAMPLE_OBJECT, data: erase", "ata-EXAMPLE_OBJECT, data: yes", 0, `data is "yes": use erase or keep`},
		{"disk without a path", "{path: /dev/disk/by-id/ata-EXAMPLE_OBJECT, data: erase}", "{data: erase}", 0, "a disk of storage-object-0 has no path"},

		// Clusters.
		{"two control planes", "management-2, role: control-plane", "management-2, role: worker", -3, "clusters.management has 2 control planes: use 1, 3 or 5"},
		{"small control plane", "192.0.2.61, cpus: 4", "192.0.2.61, cpus: 1", 0, "platform-0 has 1 CPU, and kubeadm wants 2 for a control plane"},
		{"tier on a worker", "role: worker\n", "role: worker\n        tier: home\n", 1, "only block and file machines have a tier"},

		// Services the site has.
		{"unknown service", "  # What the site has already", "  existing: {ntp: 192.0.2.53}\n  # What the site has already", 0, `there is no service "ntp"`},
		{"existing service without a place", "  # What the site has already", "  existing: {dns: }\n  # What the site has already", 0, "services.existing.dns doesn't say where it is"},
		{"git address in git's short form", "  # What the site has already", "  existing: {git: 'git@git.example.org:platform.git'}\n  # What the site has already", 0, "services.existing.git is not an address that Flux can read, such as ssh://git@git.example.org/platform.git"},
		{"git address without a path", "  # What the site has already", "  existing: {git: 'ssh://git@git.example.org'}\n  # What the site has already", 0, "services.existing.git is not an address that Flux can read"},
		{"password in the git address", "  # What the site has already", "  existing: {git: 'https://me:secret@git.example.org/a.git'}\n  # What the site has already", 0, "services.existing.git has a password in it, and everybody who reads the site's repository would see it"},
		{"git server without its host key", "  # What the site has already", "  existing: {git: 'ssh://git@git.example.org:2222/a.git'}\n  # What the site has already", 0, "services.git_host_key is missing: the public key by which git.example.org proves who it is"},
		{"host key with the name of the server", "  # What the site has already", "  existing: {git: 'ssh://git@git.example.org/a.git'}\n  git_host_key: git.example.org ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICeOTAUHd09ihGvavRve0oOCLmaOjApzeP89v7etgMOJ\n  # What the site has already", 1, "services.git_host_key is not a public ssh key, such as ssh-ed25519 AAAA"},
		{"host key that nothing needs", "  # What the site has already", "  existing: {git: 'https://git.example.org/a.git'}\n  git_host_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICeOTAUHd09ihGvavRve0oOCLmaOjApzeP89v7etgMOJ\n  # What the site has already", 1, "nothing uses services.git_host_key"},
		{"bad prefix for the topics", "services:\n", "services:\n  alerts_prefix: My/Site\n", 1, `"My/Site" can't be services.alerts_prefix: use small letters`},
		{"heartbeat without http", "  # What the site has already", "  heartbeat: 'outside.example.org/SECRET'\n  # What the site has already", 0, "services.heartbeat is not an address such as https://heartbeat.example.org/name"},
		{"images without http", "  # What the site has already", "  existing: {images: 192.0.2.53}\n  # What the site has already", 0, "services.existing.images is not an address such as http://images.example.org"},
		{"alerts with a password", "  # What the site has already", "  existing: {alerts: 'https://me:secret@alerts.example.org'}\n  # What the site has already", 0, "services.existing.alerts has a password in it"},
		{"address with a query", "  # What the site has already", "  existing: {watchdog: 'https://watchdog.example.org/?a=b'}\n  # What the site has already", 0, "services.existing.watchdog is not an address such as https://watchdog.example.org"},
		{"router by name", "  # What the site has already", "  existing: {router: router.example.org}\n  # What the site has already", 0, `"router.example.org" is not an IPv4 address, and services.existing.router has to be one`},
		{"DHCP server by name", "  # What the site has already", "  existing: {dhcp: dhcp.example.org}\n  # What the site has already", 0, `"dhcp.example.org" is not an IPv4 address`},
		{"DNS server by name among the services", "  # What the site has already", "  existing: {dns: '2001:db8::53'}\n  # What the site has already", 0, `"2001:db8::53" is not an IPv4 address`},
		{"time server by name", "  # What the site has already", "  existing: {time: pool.example.org}\n  # What the site has already", 0, `"pool.example.org" is not an IPv4 address`},
		{"router elsewhere", "  # What the site has already", "  existing: {router: 203.0.113.1}\n  # What the site has already", 0, "203.0.113.1 is not in network.machines, 192.0.2.0/24"},
		{"unsealing without encryption", "  # What the site has already", "  existing: {unseal: 'http://unseal.example.org'}\n  # What the site has already", 0, "services.existing.unseal is not an address such as https://unseal.example.org"},
		{"gateway missing", "  gateway: 192.0.2.1  #", "  #", -1, "services.gateway is missing"},
		{"keeper missing", "  keeper: 192.0.2.12  #", "  #", -2, "services.keeper is missing"},
		{"machine with the address of the site's DNS", "  # What the site has already", "  existing: {dns: 192.0.2.65}\n  # What the site has already", 67, "192.0.2.65 is already services.existing.dns"},
		{"gateway that nothing needs", "  # What the site has already", "  existing: {router: 192.0.2.3, dhcp: 192.0.2.3, dns: 192.0.2.3, time: 192.0.2.3, git: 'https://git.example.org/a', images: 'http://images.example.org'}\n  # What the site has already", -4, "the site has every service of the gateway, so leave out services.gateway"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			text, line := change(t, string(Example), test.old, test.new)
			_, err := read(t, text)
			if err == nil {
				t.Fatalf("no error, want: %s", test.want)
			}
			if strings.Contains(err.Error(), "\n") {
				t.Errorf("more than one mistake:\n%v", err)
			}
			if !strings.Contains(err.Error(), test.want) {
				t.Errorf("got  %v\nwant %s", err, test.want)
			}
			if strings.Contains(err.Error(), "SECRET") {
				t.Errorf("a secret is in it: %v", err)
			}
			if want := fmt.Sprintf("%d: ", line+test.below); !strings.HasPrefix(err.Error(), want) {
				t.Errorf("got %q, want it in line %s", err, want)
			}
		})
	}
}

const storageNetwork = `  storage:  # optional: a second network, only for storage
    network: 198.51.100.0/24
    pods: {first: 198.51.100.160, last: 198.51.100.191}  # for pods that use it. Machines stay outside
    fixed: 198.51.100.192/29  # optional: for pods that always have the same address
`

// One change can make several things wrong.
func TestMistakesThatComeTogether(t *testing.T) {
	tests := []struct{ name, old, new, want string }{
		{"no storage network", storageNetwork, "", `22: host.rdma_interface is there, and network.storage is missing
72: storage-block-0 has a storage_address, and network.storage is missing
79: storage-file-0 has a storage_address, and network.storage is missing
107: platform-worker-0 has a storage_address, and network.storage is missing`},
		{"storage role in another cluster", "role: worker\n", "role: object\n", `109: only the storage cluster has machines with the role object
115: platform-worker-0 has a data_disk_gib, and only workers have one`},
		{"load balancers over DHCP", "last: 192.0.2.79", "last: 192.0.2.160", `64: 192.0.2.84 is in clusters.platform.load_balancers, so something else could get it
67: 192.0.2.89 is in clusters.platform.load_balancers, so something else could get it
69: 192.0.2.81 is in clusters.platform.load_balancers, so something else could get it
75: 192.0.2.85 is in clusters.platform.load_balancers, so something else could get it
83: 192.0.2.87 is in clusters.platform.load_balancers, so something else could get it
86: 192.0.2.90 is in clusters.platform.load_balancers, so something else could get it
92: 192.0.2.91 is in clusters.platform.load_balancers, so something else could get it
93: 192.0.2.92 is in clusters.platform.load_balancers, so something else could get it
104: clusters.platform.load_balancers overlaps with the DHCP range`},
		{"no control plane", "platform-0, role: control-plane", "platform-0, role: worker", `106: clusters.platform has no control plane
107: platform-0 has a system disk of 40 GiB, and the images on a platform worker need 60`},
		{"two file machines of one tier", "name: storage-0, role: control-plane", "name: storage-0, role: file, tier: home, storage_address: 198.51.100.81", `68: clusters.storage has no control plane
83: the tier home has a file machine already, storage-0`},
		{"halves of two tiers", "role: file, tier: home", "role: file, tier: scratch", `83: clusters.storage.tiers has no tier scratch
97: the tier home has no file machine`},
		{"block machine without a tier", "role: block\n        tier: home\n", "role: block\n", `72: storage-block-0 has no tier
96: the tier home has no block machine`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			text, _ := change(t, string(Example), test.old, test.new)
			if _, err := read(t, text); err == nil || err.Error() != test.want {
				t.Errorf("got\n%v\nwant\n%s", err, test.want)
			}
		})
	}
}

func TestRDMANeedsAStorageNetwork(t *testing.T) {
	text, _ := change(t, string(Example), storageNetwork, "")
	_, err := read(t, text)
	const want = "host.rdma_interface is there, and network.storage is missing"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("got %v, want %s", err, want)
	}
}

func TestATierHasAPlainShortName(t *testing.T) {
	// The label of its file system is san- and the name, and XFS allows 12.
	for _, name := range []string{"Home_1", "ninechars"} {
		text := strings.NewReplacer("tier: home", "tier: "+name, "home: {protect", name+": {protect").Replace(string(Example))
		_, err := read(t, text)
		if want := `"` + name + `" can't be the name of a tier`; err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "\n") {
			t.Errorf("got %v, want %s", err, want)
		}
	}
	text := strings.NewReplacer("tier: home", "tier: eightchr", "home: {protect", "eightchr: {protect").Replace(string(Example))
	if _, err := read(t, text); err != nil {
		t.Error(err)
	}
}

func TestAStripeNeedsTwoDisksOrMore(t *testing.T) {
	stripe, _ := change(t, string(Example), "protect: mirror", "protect: stripe")
	const second = "          - {path: /dev/disk/by-id/ata-EXAMPLE_HOME_2, data: keep}\n"
	one, _ := change(t, stripe, second, "")
	if _, err := read(t, one); err == nil || !strings.Contains(err.Error(), "storage-block-0 has 1 disks, and a stripe needs 2 or more") {
		t.Errorf("got %v", err)
	}
	three, _ := change(t, stripe, second, second+strings.Replace(second, "HOME_2", "HOME_3", 1))
	if _, err := read(t, three); err != nil {
		t.Error(err)
	}
}

func TestNamesThatFollowFromTheSite(t *testing.T) {
	s, err := read(t, string(Example))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.IQN(); got != "iqn.2027-01.org.example.k8s.storage" {
		t.Errorf("got %s", got)
	}
	if got := s.InOrder()[0].DisplayName(); got != "management" {
		t.Errorf("got %s", got)
	}
	text, _ := change(t, string(Example), "    tiers:\n", "    name: san\n    iqn: iqn.2026-11.org.example.old\n    tiers:\n")
	if s, err = read(t, text); err != nil {
		t.Fatal(err)
	}
	if got := s.IQN(); got != "iqn.2026-11.org.example.old" {
		t.Errorf("got %s", got)
	}
	if got := s.InOrder()[1].DisplayName(); got != "san" {
		t.Errorf("got %s", got)
	}
}

func TestEveryMistakeIsReportedInOrder(t *testing.T) {
	text, _ := change(t, string(Example), "api: 192.0.2.64", "api: 192.0.2.150")
	text, _ = change(t, text, "v1.38.0", "1.38")
	_, err := read(t, text)
	if err == nil {
		t.Fatal("no error")
	}
	lines := strings.Split(err.Error(), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "version of Kubernetes") || !strings.Contains(lines[1], "DHCP range") {
		t.Errorf("got %v", err)
	}
}

func TestAKeyIsNeverShown(t *testing.T) {
	text, _ := change(t, string(Example), "- ssh-ed25519 ", "- SECRET ")
	if _, err := read(t, text); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("got %v", err)
	}
}

func TestASiteWithoutUsers(t *testing.T) {
	text, _, _ := strings.Cut(string(Example), "\n# optional: who has an account")
	s, err := read(t, text)
	if err != nil || len(s.Users) != 0 {
		t.Errorf("got %v, %v", s, err)
	}
}

func TestAnEmptyFileIsRefused(t *testing.T) {
	for _, text := range []string{"", "# only a comment\n"} {
		if _, err := read(t, text); err == nil || !strings.Contains(err.Error(), "the file is empty") {
			t.Errorf("%q: got %v", text, err)
		}
	}
}

func TestASiteWithAllServicesNeedsNoMachineForThem(t *testing.T) {
	text, _ := change(t, string(Example), "  gateway: 192.0.2.1  #", "  #")
	text, _ = change(t, text, "  keeper: 192.0.2.12  # unseal and alerts", `  existing:
    router: 192.0.2.3
    dhcp: 192.0.2.3
    dns: 192.0.2.3
    time: 192.0.2.3
    git: ssh://git@git.example.org/platform.git
    images: http://images.example.org
    unseal: https://unseal.example.org
    alerts: https://alerts.example.org
  git_host_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICeOTAUHd09ihGvavRve0oOCLmaOjApzeP89v7etgMOJ  #`)
	// Nothing would notice when the clusters stop sending alerts.
	if _, err := read(t, text); err == nil || !strings.Contains(err.Error(), "services.existing.watchdog is missing, and the site has no gateway or keeper that could run it") {
		t.Errorf("got %v", err)
	}
	text, _ = change(t, text, "    alerts: https", "    watchdog: https://watchdog.example.org\n    alerts: https")
	if _, err := read(t, text); err != nil {
		t.Error(err)
	}
}

// The host can do a part of the work, or a server of the site can do several.
func TestServicesOfOneMachine(t *testing.T) {
	for _, where := range []string{"192.0.2.2", "192.0.2.3"} {
		text, _ := change(t, string(Example), "  # What the site has already", "  existing: {router: "+where+", dns: "+where+", time: 198.51.100.3}\n  # What the site has already")
		s, err := read(t, text)
		if err != nil {
			t.Error(err)
			continue
		}
		for service, want := range map[Service]string{"router": where, "dns": where, "time": "198.51.100.3", "dhcp": "192.0.2.1"} {
			if got := s.Server(service).String(); got != want {
				t.Errorf("%s is %s, want %s", service, got, want)
			}
			if got := s.Runs(service); got != (service == "dhcp") {
				t.Errorf("nautikon runs %s: %v", service, got)
			}
		}
	}
}

// nautikon makes only the machines that the site needs.
func TestServiceMachines(t *testing.T) {
	gateway, _ := change(t, string(Example), "  # What the site has already", "  existing: {unseal: 'https://unseal.example.org', alerts: 'https://alerts.example.org'}\n  # What the site has already")
	gateway, _ = change(t, gateway, "  keeper: 192.0.2.12  #", "  #")
	for text, want := range map[string]string{
		string(Example): "example-gateway 192.0.2.1, example-keeper 192.0.2.12",
		gateway:         "example-gateway 192.0.2.1",
	} {
		s, err := read(t, text)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range s.ServiceMachines() {
			got = append(got, m.Name+" "+m.Address.String())
			if m.CPUs == 0 || m.MemoryGiB == 0 || m.SystemDiskGiB == 0 {
				t.Errorf("%s has no size: %+v", m.Name, m)
			}
			// nautikon can make everything again that is on the keeper.
			if data := m.DataDiskGiB > 0; data != (m.Name == "example-gateway") {
				t.Errorf("%s has a data disk: %v", m.Name, data)
			}
		}
		if strings.Join(got, ", ") != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// The cluster that installs the first one is there for an hour, so nobody has to choose
// addresses for it.
func TestTheTemporaryCluster(t *testing.T) {
	const own = "  # What the site has already"
	for _, test := range []struct{ name, old, new, want string }{
		{"the highest ones", "", "", "192.0.2.254, boot 192.0.2.253, boot-source 192.0.2.252, files 192.0.2.251"},
		{"not those of machines", "address: 192.0.2.61,", "address: 192.0.2.253,", "192.0.2.254, boot 192.0.2.252, boot-source 192.0.2.251, files 192.0.2.250"},
		{"not those that DHCP gives", "last: 192.0.2.200", "last: 192.0.2.252", "192.0.2.254, boot 192.0.2.253, boot-source 192.0.2.149, files 192.0.2.148"},
		{"not those of load balancers", "{first: 192.0.2.70, last: 192.0.2.79}  # what services can get\n    addresses: {gateway: 192.0.2.70, slurm-login: 192.0.2.71}", "{first: 192.0.2.252, last: 192.0.2.254}\n    addresses: {gateway: 192.0.2.252}", "192.0.2.251, boot 192.0.2.250, boot-source 192.0.2.249, files 192.0.2.248"},
		{"not those of what the site has", own, "  existing: {time: 192.0.2.254}\n" + own, "192.0.2.253, boot 192.0.2.252, boot-source 192.0.2.251, files 192.0.2.250"},
		{"as many as the management cluster has", "boot-source: 192.0.2.47}", "boot-source: 192.0.2.47, mirror: 192.0.2.48}", "192.0.2.254, boot 192.0.2.253, boot-source 192.0.2.252, files 192.0.2.251, mirror 192.0.2.250"},
	} {
		t.Run(test.name, func(t *testing.T) {
			text := string(Example)
			if test.old != "" {
				text, _ = change(t, text, test.old, test.new)
			}
			s, err := read(t, text)
			if err != nil {
				t.Fatal(err)
			}
			c := s.Temporary()
			if c.Name != "temporary" || len(c.Machines) != 1 {
				t.Fatalf("got %+v", c)
			}
			m := c.Machines[0]
			got := m.Address.String()
			for _, name := range slices.Sorted(maps.Keys(c.Addresses)) {
				got += ", " + name + " " + c.Addresses[name].String()
			}
			if got != test.want || c.API != m.Address {
				t.Errorf("got  %s, api %s\nwant %s", got, c.API, test.want)
			}
			// These never leave a cluster.
			if first := s.Clusters.Management; c.Pods != first.Pods || c.Services != first.Services {
				t.Errorf("got %s and %s", c.Pods, c.Services)
			}
			if m.Name != "example-temporary" || m.Role != ControlPlane || m.CPUs < 2 || m.MemoryGiB < 2 || m.SystemDiskGiB == 0 {
				t.Errorf("got %+v", m)
			}
		})
	}
}

// Each machine has a disk for the image, and this one starts from it too.
func TestTheTemporaryMachinesDisk(t *testing.T) {
	for disk, want := range map[string]Count{"20": 40, "40": 40, "80": 80} {
		text, _ := change(t, string(Example), "192.0.2.41, cpus: 4, memory_gib: 8, system_disk_gib: 40", "192.0.2.41, cpus: 4, memory_gib: 8, system_disk_gib: "+disk)
		s, err := read(t, text)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.Temporary().Machines[0].SystemDiskGiB; got != want {
			t.Errorf("beside a disk of %s GiB, it has %d, want %d", disk, got, want)
		}
	}
}

func TestNoRoomForTheTemporaryCluster(t *testing.T) {
	text, line := string(Example), 0
	values := regexp.MustCompile(`#.*`).ReplaceAllString(text, "")
	var all []string
	for i := 3; i < 255; i++ {
		a := fmt.Sprintf("192.0.2.%d", i)
		// The ranges for DHCP and for load balancers.
		if i >= 70 && i < 80 || i >= 150 && i <= 200 || regexp.MustCompile(`\b`+regexp.QuoteMeta(a)+`\b`).MatchString(values) {
			continue
		}
		all = append(all, fmt.Sprintf("a%d: %s", i, a))
	}
	few := len(all) - 3
	for n, want := range map[int]string{
		len(all): fmt.Sprintf("only 0 addresses in 192.0.2.0/24 belong to nobody, and the temporary cluster that installs the first one needs %d", 4+len(all)),
		few:      fmt.Sprintf("only 3 addresses in 192.0.2.0/24 belong to nobody, and the temporary cluster that installs the first one needs %d", 4+few),
	} {
		changed, _ := change(t, text, "boot-source: 192.0.2.47}", "boot-source: 192.0.2.47, "+strings.Join(all[:n], ", ")+"}")
		_, line = change(t, changed, "  machines: 192.0.2.0/24", "")
		if _, err := read(t, changed); err == nil || err.Error() != fmt.Sprintf("%d: %s", line, want) {
			t.Errorf("got  %v\nwant %d: %s", err, line, want)
		}
	}
}

func TestAnImageOfTheSitesOwn(t *testing.T) {
	text, _ := change(t, string(Example), "kubernetes: v1.38.0\n", "kubernetes: v1.38.0\nimage: /srv/images/node.qcow2\n")
	if s, err := read(t, text); err != nil || s.Image != "/srv/images/node.qcow2" {
		t.Errorf("got %+v, %v", s, err)
	}
}

func TestDisksSayWhatIsErased(t *testing.T) {
	s, err := read(t, string(Example))
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	for _, d := range s.Disks() {
		fmt.Fprintln(&got, d.Data, d.Path, d.Machine)
	}
	const want = `keep /dev/disk/by-id/ata-EXAMPLE_HOME_1 storage-block-0
keep /dev/disk/by-id/ata-EXAMPLE_HOME_2 storage-block-0
erase /dev/disk/by-id/ata-EXAMPLE_OBJECT storage-object-0
erase /dev/disk/by-id/ata-EXAMPLE_OBJECT_1 storage-object-1
erase /dev/disk/by-id/ata-EXAMPLE_OBJECT_2 storage-object-2
erase /dev/disk/by-id/nvme-EXAMPLE_PLATFORM platform-worker-0
`
	if got.String() != want {
		t.Errorf("got\n%swant\n%s", &got, want)
	}
}
