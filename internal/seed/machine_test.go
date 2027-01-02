package seed_test

import (
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/jwillson/nautikon/internal/seed"
)

func address(text string) netip.Addr { return netip.MustParseAddr(text) }

func gateway() seed.Machine {
	return seed.Machine{
		Name:    "example-gateway",
		Login:   "ssh-ed25519 AAAA nautikon",
		HostKey: "-----BEGIN OPENSSH PRIVATE KEY-----\nAAAA\n-----END OPENSSH PRIVATE KEY-----\n",
		HostPub: "ssh-ed25519 BBBB example-gateway",
		Data:    true,
		Cards: []seed.Card{
			{Name: "uplink", MAC: "52:54:00:00:00:01", Address: netip.MustParsePrefix("203.0.113.37/24"), Router: address("203.0.113.1"), DNS: []netip.Addr{address("198.51.100.53")}},
			{Name: "machines", MAC: "52:54:00:00:00:02", Address: netip.MustParsePrefix("192.0.2.1/24")},
		},
	}
}

// files returns what a machine gets, by name.
func files(t *testing.T, m seed.Machine) map[string][]byte {
	t.Helper()
	all, err := m.Files()
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string][]byte{}
	for _, f := range all {
		byName[f.Name] = f.Data
	}
	return byName
}

// parse returns a YAML file as maps and lists.
func parse(t *testing.T, data []byte) any {
	t.Helper()
	var v any
	if err := yaml.Load(data, &v); err != nil {
		t.Fatalf("%v in\n%s", err, data)
	}
	return v
}

func same(t *testing.T, got []byte, want string) {
	t.Helper()
	if !reflect.DeepEqual(parse(t, got), parse(t, []byte(want))) {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestFilesForTheFirstStart(t *testing.T) {
	got := files(t, gateway())
	if len(got) != 3 {
		t.Errorf("there are %d files", len(got))
	}
	same(t, got["meta-data"], `
instance-id: example-gateway
local-hostname: example-gateway
`)
	same(t, got["network-config"], `
version: 2
ethernets:
  uplink:
    match: {macaddress: "52:54:00:00:00:01"}
    set-name: uplink
    addresses: [203.0.113.37/24]
    routes: [{to: default, via: 203.0.113.1}]
    nameservers: {addresses: [198.51.100.53]}
  machines:
    match: {macaddress: "52:54:00:00:00:02"}
    set-name: machines
    addresses: [192.0.2.1/24]
`)
	if !strings.HasPrefix(string(got["user-data"]), "#cloud-config\n") {
		t.Errorf("cloud-init takes user-data only with its first line:\n%s", got["user-data"])
	}
	same(t, got["user-data"], `
hostname: example-gateway
manage_etc_hosts: true
users:
  - name: nautikon
    shell: /bin/bash
    lock_passwd: true
    sudo: ALL=(ALL) NOPASSWD:ALL
    ssh_authorized_keys: [ssh-ed25519 AAAA nautikon]
ssh_pwauth: false
disable_root: true
ssh_keys:
  ed25519_private: |
    -----BEGIN OPENSSH PRIVATE KEY-----
    AAAA
    -----END OPENSSH PRIVATE KEY-----
  ed25519_public: ssh-ed25519 BBBB example-gateway
write_files:
  - path: /etc/fstab
    append: true
    content: |
      /dev/disk/by-id/virtio-data /srv ext4 x-systemd.makefs,x-systemd.growfs 0 2
runcmd:
  - [systemctl, daemon-reload]
  - [systemctl, start, srv.mount]
`)
}

// Then DHCP also says which DNS servers there are.
func TestACardWithoutAnAddressAsksForOne(t *testing.T) {
	m := gateway()
	m.Cards = []seed.Card{{Name: "uplink", MAC: "52:54:00:00:00:01"}}
	same(t, files(t, m)["network-config"], `
version: 2
ethernets:
  uplink:
    match: {macaddress: "52:54:00:00:00:01"}
    set-name: uplink
    dhcp4: true
`)
}

// cloud-init ignores what it doesn't know, and a machine without a login is the result.
func TestCloudInitAcceptsTheFiles(t *testing.T) {
	m := gateway()
	m.Cards = append(m.Cards, seed.Card{Name: "other", MAC: "52:54:00:00:00:03"})
	for name, data := range files(t, m) {
		if name == "meta-data" {
			continue // it has no form
		}
		kind := strings.ReplaceAll(name, "user-data", "cloud-config")
		output(t, "cloud-init", "schema", "--schema-type", kind, "--config-file", write(t, name, data))
	}
}
