package site

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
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
		{"unknown role", "role: object", "role: objects", 0, `"objects" is not a role`},
		{"not a number", "cpus: 8", "cpus: -8", 0, `"-8" is not a whole number above 0`},

		// What is missing.
		{"no name", "name: example\n", "", 0, "name is missing"},
		{"no zone", "zone: platform.example.org ", "zone: ", 0, "zone is missing"},
		{"no version", "kubernetes: v1.38.0", "kubernetes:", 0, "kubernetes is missing"},
		{"no machines' network", "  machines: 192.0.2.0/24\n", "", -1, "network.machines is missing"},
		{"no API address", "api: 192.0.2.64", "api:", 0, "clusters.platform.api is missing"},
		{"no address", "address: 192.0.2.65", "address:", 0, "platform-worker-0 has no address"},
		{"no role", "role: worker", "role:", 0, "platform-worker-0 has no role"},
		{"no memory", "memory_gib: 32", "memory_gib:", 0, "platform-worker-0 has no memory_gib"},
		{"no host address", "address: 192.0.2.2 ", "address: ", 0, "host.address is missing"},

		// Names and versions.
		{"bad site name", "name: example\n", "name: My Site\n", 0, `"My Site" can't be the site's name`},
		{"bad zone", "zone: platform.example.org", "zone: platform..org", 0, `"platform..org" is not a domain name`},
		{"version without patch", "v1.38.0", "v1.38", 0, `"v1.38" is not a version of Kubernetes, such as v1.38.0`},
		{"bad machine name", "name: storage-object-0", "name: Storage_0", 0, `"Storage_0" can't be a host name`},
		{"long machine name", "name: storage-object-0", "name: " + strings.Repeat("a", 52), 0, "has more than 51 characters"},
		{"same name twice", worker, "name: storage-object-0\n", 0, "storage-object-0 is already the name of a machine"},
		{"private key", "- ssh-ed25519 ", "- -----BEGIN OPENSSH PRIVATE KEY----- ", 0, "this is not a public key"},

		// Networks.
		{"pods overlap with machines", "pods: 198.19.0.0/18", "pods: 192.0.0.0/16", 0, "192.0.0.0/16, overlaps with"},
		{"pods of two clusters overlap", "pods: 198.19.0.0/18", "pods: 198.18.128.0/18", 0, "clusters.platform.pods, 198.18.128.0/18, overlaps with clusters.storage.pods, 198.18.128.0/18"},
		{"storage overlaps with uplink", "{network: 203.0.113.0/24, router: 203.0.113.1, gateway: 203.0.113.37}", "{network: 198.51.0.0/16}", 0, "network.uplink.network, 198.51.0.0/16, overlaps with network.storage"},

		// Addresses.
		{"address claimed twice", "address: 192.0.2.65", "address: 192.0.2.90", 0, "192.0.2.90 is already the address of storage-object-0"},
		{"machine with the gateway's address", "address: 192.0.2.65", "address: 192.0.2.1", 0, "192.0.2.1 is already services.gateway"},
		{"API address of a machine", "api: 192.0.2.64", "api: 192.0.2.41", 0, "192.0.2.41 is already the address of management-0"},
		{"served address of the host", "{gateway: 192.0.2.70}", "{gateway: 192.0.2.2}", 0, "192.0.2.2 is already host.address"},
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
		{"bad interface", "rdma_interface: enp4s0", "rdma_interface: enp4s0/1", 0, `"enp4s0/1" is not the name of a network card`},
		{"gateway without a router", "router: 203.0.113.1, ", "", 0, "network.uplink needs both router and gateway, or neither"},
		{"uplink address elsewhere", "gateway: 203.0.113.37", "gateway: 192.0.2.37", 0, "192.0.2.37 is not in network.uplink.network, 203.0.113.0/24"},
		{"gateway with the router's address", "gateway: 203.0.113.37", "gateway: 203.0.113.1", 0, "203.0.113.1 is already network.uplink.router"},
		{"uplink without a network", "network: 203.0.113.0/24, ", "", 0, "network.uplink.network is missing"},
		{"data disk on a control plane", "192.0.2.61, cpus: 4", "192.0.2.61, data_disk_gib: 40, cpus: 4", 0, "platform-0 has a data_disk_gib, and only workers have one"},

		{"bad name of an address", "{s3: 192.0.2.89}", "{s_3: 192.0.2.89}", 0, `"s_3" can't be the name of an address`},

		// Disks.
		{"disk claimed twice", "by-id/nvme-EXAMPLE_PLATFORM", "by-id/ata-EXAMPLE_HOME_1", 0, "ata-EXAMPLE_HOME_1 already belongs to storage-block-0"},
		{"partition of a claimed disk", "by-id/nvme-EXAMPLE_PLATFORM", "by-id/ata-EXAMPLE_HOME_1-part2", 0, "is a part of /dev/disk/by-id/ata-EXAMPLE_HOME_1, which belongs to storage-block-0"},
		{"disk of a claimed partition", "by-id/ata-EXAMPLE_HOME_1", "by-id/nvme-EXAMPLE_PLATFORM-part1", 28, "nvme-EXAMPLE_PLATFORM has a part, /dev/disk/by-id/nvme-EXAMPLE_PLATFORM-part1, which belongs to storage-block-0"},
		{"name that can move", "/dev/disk/by-id/nvme-EXAMPLE_PLATFORM", "/dev/nvme0n1", 0, `"/dev/nvme0n1" can name another disk after a restart`},
		{"path out of by-id", "by-id/nvme-EXAMPLE_PLATFORM", "by-id/../../sda", 0, "can name another disk after a restart"},
		{"nothing said about the data", "ata-EXAMPLE_OBJECT, data: erase", "ata-EXAMPLE_OBJECT", 0, "say what happens to the data on /dev/disk/by-id/ata-EXAMPLE_OBJECT"},
		{"unclear about the data", "ata-EXAMPLE_OBJECT, data: erase", "ata-EXAMPLE_OBJECT, data: yes", 0, `data is "yes": use erase or keep`},
		{"disk without a path", "{path: /dev/disk/by-id/ata-EXAMPLE_OBJECT, data: erase}", "{data: erase}", 0, "a disk of storage-object-0 has no path"},

		// Clusters.
		{"two control planes", "management-2, role: control-plane", "management-2, role: worker", -3, "clusters.management has 2 control planes: use 1, 3 or 5"},
		{"no control plane", "platform-0, role: control-plane", "platform-0, role: worker", -1, "clusters.platform has no control plane"},
		{"small control plane", "192.0.2.61, cpus: 4", "192.0.2.61, cpus: 1", 0, "platform-0 has 1 CPU, and kubeadm wants 2 for a control plane"},
		{"tier on a worker", "role: worker\n", "role: worker\n        tier: home\n", 1, "only block and file machines have a tier"},

		// Services the site has.
		{"unknown service", "  # What the site has already", "  existing: {ntp: 192.0.2.53}\n  # What the site has already", 0, `there is no service "ntp"`},
		{"existing service without a place", "  # What the site has already", "  existing: {dns: }\n  # What the site has already", 0, "services.existing.dns doesn't say where it is"},
		{"gateway missing", "  gateway: 192.0.2.1  #", "  #", -1, "services.gateway is missing"},
		{"keeper missing", "  keeper: 192.0.2.12  #", "  #", -2, "services.keeper is missing"},
		{"machine with the address of the site's DNS", "  # What the site has already", "  existing: {dns: 192.0.2.65}\n  # What the site has already", 58, "192.0.2.65 is already services.existing.dns"},
		{"gateway that nothing needs", "  # What the site has already", "  existing: {router: 192.0.2.3, dhcp: 192.0.2.3, dns: 192.0.2.3, time: 192.0.2.3, git: 'ssh://git.example.org/a', images: 'http://images.example.org'}\n  # What the site has already", -2, "the site has every service of the gateway, so leave out services.gateway"},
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
			if want := fmt.Sprintf("%d: ", line+test.below); !strings.HasPrefix(err.Error(), want) {
				t.Errorf("got %q, want it in line %s", err, want)
			}
		})
	}
}

// One change can make several things wrong.
func TestMistakesThatComeTogether(t *testing.T) {
	tests := []struct{ name, old, new, want string }{
		{"no storage network", "  storage: 198.51.100.0/24", "  #", `21: host.rdma_interface is there, and network.storage is missing
65: storage-block-0 has a storage_address, and network.storage is missing
72: storage-file-0 has a storage_address, and network.storage is missing
92: platform-worker-0 has a storage_address, and network.storage is missing`},
		{"storage role in another cluster", "role: worker\n", "role: object\n", `90: only the storage cluster has machines with the role object
96: platform-worker-0 has a data_disk_gib, and only workers have one`},
		{"halves of two tiers", "role: file, tier: home", "role: file, tier: scratch", `63: the tier home has no file machine
72: the tier scratch has no block machine`},
		{"block machine without a tier", "role: block\n        tier: home\n", "role: block\n", `61: storage-block-0 has no tier
71: the tier home has no block machine`},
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
	text, _ := change(t, string(Example), "  storage: 198.51.100.0/24", "  #")
	_, err := read(t, text)
	const want = "host.rdma_interface is there, and network.storage is missing"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("got %v, want %s", err, want)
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
    alerts: https://alerts.example.org`)
	if _, err := read(t, text); err != nil {
		t.Error(err)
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
erase /dev/disk/by-id/nvme-EXAMPLE_PLATFORM platform-worker-0
`
	if got.String() != want {
		t.Errorf("got\n%swant\n%s", &got, want)
	}
}
