// Package site reads the site file, the description of everything nautikon
// builds.
package site

import (
	"cmp"
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"slices"
	"strings"
)

// Example is a site file with comments.
//
//go:embed example.yaml
var Example []byte

// Site is what the site file says.
type Site struct {
	Name       string `yaml:"name"`
	Zone       string `yaml:"zone"`
	Kubernetes string `yaml:"kubernetes"`
	Image      string `yaml:"image"` // the machines start from it. Empty if nautikon has ktistes build one
	Admin      struct {
		User    string   `yaml:"user"`
		SSHKeys []string `yaml:"ssh_keys"`
	} `yaml:"admin"`
	Host struct {
		Address       Address `yaml:"address"`
		Images        string  `yaml:"images"`         // the folder for the machines' own disks
		RDMAInterface string  `yaml:"rdma_interface"` // empty if there is none
	} `yaml:"host"`
	Network struct {
		Machines Network `yaml:"machines"`
		DHCP     Range   `yaml:"dhcp"`
		Storage  struct {
			Network Network `yaml:"network"` // the zero value if there is none
			Pods    Range   `yaml:"pods"`    // the same
			Fixed   Network `yaml:"fixed"`   // the zero value if no pod has a fixed address
		} `yaml:"storage"`
		Uplink struct {
			Interface string    `yaml:"interface"` // empty for the one that the host itself uses
			Network   Network   `yaml:"network"`   // the zero value if the site file has no uplink
			Router    Address   `yaml:"router"`    // the zero value if DHCP decides
			Gateway   Address   `yaml:"gateway"`   // the same
			DNS       []Address `yaml:"dns"`       // empty for the servers that the host itself asks
			Allow     []Network `yaml:"allow"`     // private networks that the machines may reach
		} `yaml:"uplink"`
	} `yaml:"network"`
	Services struct {
		Gateway  Address            `yaml:"gateway"` // the zero value if the site has all its services
		Keeper   Address            `yaml:"keeper"`  // the same
		Existing map[Service]string `yaml:"existing"`
		// By which the site's own git server proves who it is. Empty if it has none that
		// is asked over ssh.
		GitHostKey string `yaml:"git_host_key"`
		// The topics of the alerts start with it. Empty for the site's name.
		AlertsPrefix string `yaml:"alerts_prefix"`
		// An address outside that the watchdog calls. Empty if there is none, and secret
		// otherwise.
		Heartbeat string `yaml:"heartbeat"`
	} `yaml:"services"`
	Clusters struct {
		Management Cluster `yaml:"management"`
		Storage    struct {
			Cluster `yaml:",inline"`
			Tiers   map[string]Tier `yaml:"tiers"`
			IQNBase string          `yaml:"iqn"` // empty for the one that IQN makes
		} `yaml:"storage"`
		Platform Cluster `yaml:"platform"`
	} `yaml:"clusters"`
	Users []User `yaml:"users"`

	spare []Address // that nobody has, for the temporary cluster
}

// User is a person with an account in Slurm and its portal.
type User struct {
	Name   string `yaml:"name"`
	UID    Count  `yaml:"uid"`
	SSHKey string `yaml:"ssh_key"` // empty for somebody who uses only the portal
}

// Cluster is one Kubernetes cluster.
type Cluster struct {
	Name          string             `yaml:"name"` // empty for its name in the site file
	API           Address            `yaml:"api"`
	Pods          Network            `yaml:"pods"`
	Services      Network            `yaml:"services"`
	LoadBalancers Range              `yaml:"load_balancers"` // the zero value if there is none
	Addresses     map[string]Address `yaml:"addresses"`      // what it serves beside its machines
	Machines      []Machine          `yaml:"machines"`
}

// Tier is a part of the storage for files, on disks of its own.
type Tier struct {
	Protect Protection `yaml:"protect"`
}

// Machine is one virtual machine.
type Machine struct {
	Name           string  `yaml:"name"`
	Role           Role    `yaml:"role"`
	Tier           string  `yaml:"tier"` // of files; only for Block and File
	Address        Address `yaml:"address"`
	StorageAddress Address `yaml:"storage_address"` // the zero value if there is none
	CPUs           Count   `yaml:"cpus"`
	MemoryGiB      Count   `yaml:"memory_gib"`
	SystemDiskGiB  Count   `yaml:"system_disk_gib"`
	DataDiskGiB    Count   `yaml:"data_disk_gib"` // 0 if there is none; only for Worker
	Disks          []Disk  `yaml:"disks"`
}

// Disk is a disk or partition of the host that a machine gets.
type Disk struct {
	Path string `yaml:"path"`
	Data Data   `yaml:"data"`
}

// NamedCluster is a cluster with its name in the site file.
type NamedCluster struct {
	Name string
	*Cluster
}

// DisplayName is the name that the cluster has in DNS and on the storage.
func (c NamedCluster) DisplayName() string { return cmp.Or(c.Cluster.Name, c.Name) }

// IQN is the start of the names that the disks of the storage cluster have in
// the network. A running site can't change it. Its date has to be the same
// each time, so it is not today's.
func (s *Site) IQN() string {
	if s.Clusters.Storage.IQNBase != "" {
		return s.Clusters.Storage.IQNBase
	}
	words := strings.Split(s.Zone, ".")
	slices.Reverse(words)
	return "iqn.2027-01." + strings.Join(words, ".") + "." + cmp.Or(s.Clusters.Storage.Name, storageCluster)
}

// URL is where the clusters find a service: the site's own, or the one on
// nautikon's machine. It has no slash at its end.
func (s *Site) URL(service Service) string {
	if url := s.Services.Existing[service]; url != "" {
		return strings.TrimRight(url, "/")
	}
	gateway, keeper := s.Services.Gateway, s.Services.Keeper
	switch service {
	case "git":
		return "ssh://git@" + gateway.String() + "/srv/git/gitops.git"
	case "images":
		return "http://" + gateway.String() + ":8088"
	case "alerts":
		return "http://" + keeper.String() + ":2586"
	case "unseal":
		return "https://" + keeper.String() + ":8200"
	case watchdog:
		// Away from the alerts, so that each can report the other's silence.
		if !gateway.IsValid() {
			gateway = keeper
		}
		return "http://" + gateway.String() + ":9095"
	}
	return ""
}

// AlertsPrefix is the start of the topics of the alerts.
func (s *Site) AlertsPrefix() string { return cmp.Or(s.Services.AlertsPrefix, s.Name) }

// Runs says whether nautikon runs a service, because the site has none of its own.
func (s *Site) Runs(service Service) bool { return s.Services.Existing[service] == "" }

// Server is where the machines find the router, DHCP, DNS or the time.
func (s *Site) Server(service Service) Address {
	if s.Runs(service) {
		return s.Services.Gateway
	}
	return Address{netip.MustParseAddr(s.Services.Existing[service])} // check has parsed it before
}

// InOrder returns the clusters in the order in which they are built.
func (s *Site) InOrder() []NamedCluster {
	return []NamedCluster{
		{"management", &s.Clusters.Management},
		{storageCluster, &s.Clusters.Storage.Cluster},
		{platformCluster, &s.Clusters.Platform},
	}
}

// Gateway returns the machine for the gateway's services. It has no address if the site
// needs none.
func (s *Site) Gateway() Machine {
	// It also keeps the images of all other machines.
	return Machine{Name: s.Name + "-gateway", Address: s.Services.Gateway, CPUs: 2, MemoryGiB: 2, SystemDiskGiB: 20, DataDiskGiB: 40}
}

// Keeper returns the one for the keeper's. It has no data disk, because nautikon can make
// again all that is on it.
func (s *Site) Keeper() Machine {
	return Machine{Name: s.Name + "-keeper", Address: s.Services.Keeper, CPUs: 2, MemoryGiB: 2, SystemDiskGiB: 20}
}

// ServiceMachines returns the machines that nautikon makes for what has to run
// before the first cluster. A site that has all of it gets none.
func (s *Site) ServiceMachines() []Machine {
	return slices.DeleteFunc([]Machine{s.Gateway(), s.Keeper()}, func(m Machine) bool { return !m.Address.IsValid() })
}

// temporary is what the name of the temporary machine has beside the site's.
const temporary = "-temporary"

// Temporary returns the cluster that installs the machines of the first one, and goes away
// when that one can take care of itself. Nobody chooses its addresses. The ranges for pods
// and services are the first one's, because these never leave a cluster.
func (s *Site) Temporary() NamedCluster {
	first := s.Clusters.Management
	own := s.spare[0]
	disk := max(40, first.Machines[0].SystemDiskGiB) // the image fits there
	c := Cluster{API: own, Pods: first.Pods, Services: first.Services, Addresses: map[string]Address{}, Machines: []Machine{
		{Name: s.Name + temporary, Role: ControlPlane, Address: own, CPUs: 4, MemoryGiB: 8, SystemDiskGiB: disk},
	}}
	for i, name := range slices.Sorted(maps.Keys(first.Addresses)) {
		c.Addresses[name] = s.spare[1+i]
	}
	return NamedCluster{"temporary", &c}
}

const (
	storageCluster  = "storage"
	platformCluster = "platform"
)

// MachineDisk is a disk with the name of the machine that gets it.
type MachineDisk struct {
	Disk
	Machine string
}

// Disks returns every disk of the host that the site file names.
func (s *Site) Disks() []MachineDisk {
	var disks []MachineDisk
	for _, c := range s.InOrder() {
		for _, m := range c.Machines {
			for _, d := range m.Disks {
				disks = append(disks, MachineDisk{d, m.Name})
			}
		}
	}
	return disks
}

// Read reads the site file. Its error has a line for every mistake in the
// file, and each line starts with the place: site.yaml:12: ...
func Read(path string) (*Site, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s, root, mistakes := parse(data)
	if len(mistakes) == 0 {
		mistakes = check(s, root)
	}
	if len(mistakes) == 0 {
		return s, nil
	}
	slices.SortStableFunc(mistakes, func(a, b mistake) int { return cmp.Compare(a.line, b.line) })
	errs := make([]error, len(mistakes))
	for i, m := range mistakes {
		errs[i] = fmt.Errorf("%s:%d: %s", path, m.line, m.text)
	}
	return nil, errors.Join(errs...)
}
