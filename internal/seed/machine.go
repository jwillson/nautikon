// Package seed makes the disk from which cloud-init sets up a machine at its first
// start.
package seed

import (
	"net/netip"

	"go.yaml.in/yaml/v4"
)

// Machine is a service machine, with only what nautikon needs to reach it. The
// rest comes over ssh.
type Machine struct {
	Name    string
	Login   string // the public key with which nautikon logs in, as the user nautikon
	HostKey string // the private ssh key of the machine, so that nobody can pose as it
	HostPub string // and the public one
	Data    bool   // whether it has a data disk, which goes to /srv
	Cards   []Card
}

// Card is a network card. Without an address, the machine asks for one.
type Card struct {
	Name    string // that it gets in the machine
	MAC     string
	Address netip.Prefix
	Router  netip.Addr // the zero value if this card doesn't lead to other networks
	DNS     []netip.Addr
}

// Files returns what cloud-init reads.
func (m Machine) Files() ([]File, error) {
	type user struct {
		Name       string   `yaml:"name"`
		Shell      string   `yaml:"shell"`
		LockPasswd bool     `yaml:"lock_passwd"`
		Sudo       string   `yaml:"sudo"`
		Keys       []string `yaml:"ssh_authorized_keys"`
	}
	type file struct {
		Path    string `yaml:"path"`
		Append  bool   `yaml:"append"`
		Content string `yaml:"content"`
	}
	var files []file
	var commands [][]string
	if m.Data {
		// systemd makes a file system only on a disk that is empty. So a new system disk
		// finds the data of the old one.
		files = []file{{"/etc/fstab", true, "/dev/disk/by-id/virtio-data /srv ext4 x-systemd.makefs,x-systemd.growfs 0 2\n"}}
		commands = [][]string{{"systemctl", "daemon-reload"}, {"systemctl", "start", "srv.mount"}}
	}
	userData, err := yaml.Dump(struct {
		Hostname    string            `yaml:"hostname"`
		Hosts       bool              `yaml:"manage_etc_hosts"`
		Users       []user            `yaml:"users"`
		Passwords   bool              `yaml:"ssh_pwauth"`
		DisableRoot bool              `yaml:"disable_root"`
		Keys        map[string]string `yaml:"ssh_keys"`
		Files       []file            `yaml:"write_files,omitempty"`
		Commands    [][]string        `yaml:"runcmd,omitempty"`
	}{
		Hostname: m.Name, Hosts: true,
		Users:       []user{{"nautikon", "/bin/bash", true, "ALL=(ALL) NOPASSWD:ALL", []string{m.Login}}},
		DisableRoot: true,
		Keys:        map[string]string{"ed25519_private": m.HostKey, "ed25519_public": m.HostPub},
		Files:       files, Commands: commands,
	})
	if err != nil {
		return nil, err
	}
	metaData, err := yaml.Dump(map[string]string{"instance-id": m.Name, "local-hostname": m.Name})
	if err != nil {
		return nil, err
	}
	network, err := m.network()
	return []File{{"meta-data", metaData}, {"network-config", network}, {"user-data", append([]byte("#cloud-config\n"), userData...)}}, err
}

func (m Machine) network() ([]byte, error) {
	type route struct {
		To  string `yaml:"to"`
		Via string `yaml:"via"`
	}
	type servers struct {
		Addresses []string `yaml:"addresses"`
	}
	type card struct {
		Match   map[string]string `yaml:"match"`
		Name    string            `yaml:"set-name"`
		DHCP    bool              `yaml:"dhcp4,omitempty"`
		Address []string          `yaml:"addresses,omitempty"`
		Routes  []route           `yaml:"routes,omitempty"`
		DNS     *servers          `yaml:"nameservers,omitempty"`
	}
	cards := map[string]card{}
	for _, c := range m.Cards {
		made := card{Match: map[string]string{"macaddress": c.MAC}, Name: c.Name, DHCP: !c.Address.IsValid()}
		if c.Address.IsValid() {
			made.Address = []string{c.Address.String()}
		}
		if c.Router.IsValid() {
			made.Routes = []route{{"default", c.Router.String()}}
		}
		if len(c.DNS) > 0 {
			made.DNS = &servers{}
			for _, server := range c.DNS {
				made.DNS.Addresses = append(made.DNS.Addresses, server.String())
			}
		}
		cards[c.Name] = made
	}
	return yaml.Dump(map[string]any{"version": 2, "ethernets": cards})
}
