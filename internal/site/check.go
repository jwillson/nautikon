package site

import (
	"cmp"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

var (
	label      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	domainName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)
	release    = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	interfaces = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,14}$`) // Linux allows 15 characters
	iqn        = regexp.MustCompile(`^iqn\.[0-9]{4}-[0-9]{2}(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
	partition  = regexp.MustCompile(`^(.+)-part[0-9]+$`)
)

// Cluster API adds two parts of six characters to a machine's name, and the
// result may have 63.
const longestName = 51

// The names of nautikon's own machines are the site's with up to 10 characters more.
const longestSite = 53

// The file system of a tier has the label san- and its name, and XFS allows 12
// characters.
const longestTier = 8

// The accounts of people in Linux. Those below belong to the system and to
// services such as Slurm.
const firstUID, lastUID, longestUser = 1000, 59999, 32

// machineUsers are on the machines before the admin.
var machineUsers = []string{"root", "nautikon", "git"}

// yamlWords are names that YAML reads as true, false or nothing. A release uses
// names without quotes.
var yamlWords = []string{"y", "n", "yes", "no", "on", "off", "true", "false", "null"}

// badName says what is wrong with a name that goes into a release, or nothing.
func badName(name string) string {
	switch {
	case !label.MatchString(name) || name[0] < 'a':
		return "use small letters, digits and -, and start with a letter"
	case slices.Contains(yamlWords, name):
		return "YAML reads it as something else"
	}
	return ""
}

// The object store's servers, which the release counts.
const objectMachines = 3

// In GiB. In the reference 40 filled up with images, and 60 was enough.
const smallestSystemDisk = 60

// place leads to a value in the file, such as clusters, platform, api.
type place []any

func (p place) to(steps ...any) place { return append(p[:len(p):len(p)], steps...) }

func (p place) String() string {
	words := make([]string, len(p))
	for i, step := range p {
		words[i] = fmt.Sprint(step)
	}
	return strings.Join(words, ".")
}

// checker collects what is wrong.
type checker struct {
	*Site
	root     *yaml.Node
	mistakes []mistake
	claimed  map[netip.Addr]string // who has an address

	onMachines, onStorage []reserved // in the two networks
	fixed                 Network    // in the storage network
}

func (k *checker) add(at place, format string, args ...any) {
	k.mistakes = append(k.mistakes, mistake{line(k.root, at...), fmt.Sprintf(format, args...)})
}

// check looks for values that have the right form and still can't work.
func check(s *Site, root *yaml.Node) []mistake {
	k := &checker{Site: s, root: root, claimed: map[netip.Addr]string{}}
	k.general()
	k.networks()
	k.ranges()
	k.uplink()
	k.services()
	k.names()
	for _, c := range s.InOrder() {
		k.cluster(c)
	}
	k.storage()
	k.disks()
	k.users()
	if len(k.mistakes) == 0 { // or nobody knows yet who has which address
		k.temporary()
	}
	return k.mistakes
}

// temporary finds the addresses for the temporary cluster: the highest ones that nobody has.
func (k *checker) temporary() {
	network, need := k.Network.Machines, 1+len(k.Clusters.Management.Addresses)
	ip := network.Addr().As4()
	binary.BigEndian.PutUint32(ip[:], binary.BigEndian.Uint32(ip[:])|^uint32(0)>>network.Bits())
	// The last address can't belong to a machine, and neither can the first.
	for a := netip.AddrFrom4(ip).Prev(); network.Addr().Less(a) && len(k.spare) < need; a = a.Prev() {
		_, claimed := k.claimed[a]
		if !claimed && !slices.ContainsFunc(k.onMachines, func(r reserved) bool { return r.Contains(Address{a}) }) {
			k.spare = append(k.spare, Address{a})
		}
	}
	if len(k.spare) < need {
		k.add(place{"network", "machines"}, "only %d addresses in %s belong to nobody, and the temporary cluster that installs the first one needs %d", len(k.spare), network, need)
	}
}

func (k *checker) general() {
	if k.Name == "" {
		k.add(place{"name"}, "name is missing")
	} else if bad := badName(k.Name); bad != "" {
		k.add(place{"name"}, "%q can't be the site's name: %s", k.Name, bad)
	} else if len(k.Name) > longestSite {
		k.add(place{"name"}, "%s has more than %d characters", k.Name, longestSite)
	}
	if k.Zone == "" {
		k.add(place{"zone"}, "zone is missing")
	} else if !domainName.MatchString(k.Zone) {
		k.add(place{"zone"}, "%q is not a domain name", k.Zone)
	}
	if k.Kubernetes == "" {
		k.add(place{"kubernetes"}, "kubernetes is missing")
	} else if !release.MatchString(k.Kubernetes) {
		k.add(place{"kubernetes"}, "%q is not a version of Kubernetes, such as v1.38.0", k.Kubernetes)
	}
	if image := k.Image; image != "" && (!path.IsAbs(image) || path.Ext(image) != ".qcow2") {
		k.add(place{"image"}, "%q is not the full path of a .qcow2 file, such as /var/lib/nautikon/node.qcow2", image)
	}
	if k.Admin.User == "" {
		k.add(place{"admin", "user"}, "admin.user is missing")
	} else if bad := badName(k.Admin.User); bad != "" {
		k.add(place{"admin", "user"}, "%q can't be the name of admin.user: %s", k.Admin.User, bad)
	} else if slices.Contains(machineUsers, k.Admin.User) {
		k.add(place{"admin", "user"}, "%q can't be the name of admin.user: every machine has a user of this name already", k.Admin.User)
	}
	if len(k.Admin.SSHKeys) == 0 {
		k.add(place{"admin", "ssh_keys"}, "admin.ssh_keys has no key, so nobody could log in to the machines")
	}
	for i, key := range k.Admin.SSHKeys {
		if !isPublicKey(key) {
			// Without the value: it could be a private key.
			k.add(place{"admin", "ssh_keys", i}, "this is not a public key, such as the line in ~/.ssh/id_ed25519.pub")
		}
	}
	if images := k.Host.Images; images == "" {
		k.add(place{"host", "images"}, "host.images is missing")
	} else if !path.IsAbs(images) || path.Clean(images) == "/" {
		k.add(place{"host", "images"}, "%q is not the full path of a folder, such as /var/lib/nautikon", images)
	} else if strings.ContainsAny(images, " '\"\\$%") {
		// A service runs from there, and systemd reads these characters in its own way.
		k.add(place{"host", "images"}, `host.images can't have a space, a quote, \, $ or %% in it`)
	}
	if card := k.Host.RDMAInterface; card != "" {
		at := place{"host", "rdma_interface"}
		if !interfaces.MatchString(card) {
			k.add(at, "%q is not the name of a network card, such as enp4s0", card)
		}
		if !k.Network.Storage.Network.IsValid() {
			k.add(at, "%s is there, and network.storage is missing", at)
		}
	}
}

// isPublicKey tells if the text is a line such as ssh-ed25519 AAAA... name.
func isPublicKey(text string) bool {
	words := strings.Fields(text)
	if len(words) < 2 || strings.ContainsAny(text, "\r\n") {
		return false
	}
	// The key repeats its type: four bytes with the length, then the type.
	key, err := base64.StdEncoding.DecodeString(words[1])
	return err == nil && len(key) > 4 && strings.HasPrefix(string(key[4:]), words[0])
}

func (k *checker) networks() {
	type network struct {
		at place
		Network
	}
	all := []network{
		{place{"network", "machines"}, k.Network.Machines},
		{place{"network", "storage", "network"}, k.Network.Storage.Network},
		{place{"network", "uplink", "network"}, k.Network.Uplink.Network},
	}
	if !k.Network.Machines.IsValid() {
		k.add(all[0].at, "%s is missing", all[0].at)
	}
	for _, c := range k.InOrder() {
		for _, n := range []network{
			{place{"clusters", c.Name, "pods"}, c.Pods},
			{place{"clusters", c.Name, "services"}, c.Services},
		} {
			if !n.IsValid() {
				k.add(n.at, "%s is missing", n.at)
			}
			all = append(all, n)
		}
	}
	for i, n := range all {
		for _, other := range all[:i] {
			if n.IsValid() && other.IsValid() && n.Overlaps(other.Prefix) {
				k.add(n.at, "%s, %s, overlaps with %s, %s", n.at, n, other.at, other)
			}
		}
	}
}

// reserved is a range from which something else hands out addresses.
type reserved struct {
	name string
	Range
}

func (k *checker) ranges() {
	machines := k.Network.Machines
	k.onMachines = k.reserve(nil, place{"network", "dhcp"}, "the DHCP range", k.Network.DHCP, machines, "network.machines")
	for _, c := range k.InOrder() {
		at := place{"clusters", c.Name, "load_balancers"}
		if c.LoadBalancers != (Range{}) {
			k.onMachines = k.reserve(k.onMachines, at, at.String(), c.LoadBalancers, machines, "network.machines")
		} else if c.Name == platformCluster {
			k.add(at, "%s is missing", at)
		}
	}

	storage := k.Network.Storage
	if !storage.Network.IsValid() {
		if storage.Pods != (Range{}) || storage.Fixed.IsValid() {
			k.add(place{"network", "storage"}, "network.storage.network is missing")
		}
		return
	}
	at := place{"network", "storage", "pods"}
	k.onStorage = k.reserve(nil, at, at.String(), storage.Pods, storage.Network, "network.storage.network")
	if !storage.Fixed.IsValid() {
		return
	}
	at = place{"network", "storage", "fixed"}
	if !storage.Network.Contains(storage.Fixed.Addr()) || storage.Fixed.Bits() <= storage.Network.Bits() {
		k.add(at, "%s is not a part of network.storage.network, %s", storage.Fixed, storage.Network)
		return
	}
	if k.Network.Storage.Fixed.Contains(storage.Pods.First.Addr) || storage.Pods.Contains(Address{storage.Fixed.Addr()}) {
		k.add(at, "%s overlaps with network.storage.pods", at)
	}
	k.fixed = storage.Fixed
}

// reserve checks a range and adds it to the others in the same network.
func (k *checker) reserve(others []reserved, at place, name string, r Range, n Network, network string) []reserved {
	if !r.IsValid() {
		k.add(at, "%s needs first and last", at)
		return others
	}
	first, last := k.inside(at.to("first"), r.First, n, network), k.inside(at.to("last"), r.Last, n, network)
	if !first || !last {
		return others
	}
	if r.Last.Less(r.First.Addr) {
		k.add(at, "%s ends before it starts", name)
		return others
	}
	for _, other := range others {
		if r.overlaps(other.Range) {
			k.add(at, "%s overlaps with %s", name, other.name)
		}
	}
	return append(others, reserved{name, r})
}

func (k *checker) uplink() {
	at := place{"network", "uplink"}
	uplink := k.Network.Uplink
	if name := uplink.Interface; name != "" && !interfaces.MatchString(name) {
		k.add(at.to("interface"), "%q is not the name of a network interface, such as enp1s0", name)
	}
	if slices.Contains(uplink.DNS, Address{}) {
		k.add(at.to("dns"), "%s has an empty line", at.to("dns"))
	}
	if slices.Contains(uplink.Allow, Network{}) {
		k.add(at.to("allow"), "%s has an empty line", at.to("allow"))
	}
	if !uplink.Router.IsValid() && !uplink.Gateway.IsValid() {
		return
	}
	if !uplink.Network.IsValid() {
		k.add(at, "network.uplink.network is missing")
		return
	}
	if !uplink.Router.IsValid() || !uplink.Gateway.IsValid() {
		k.add(at, "network.uplink needs both router and gateway, or neither")
		return
	}
	for _, a := range []struct {
		name string
		Address
	}{{"router", uplink.Router}, {"gateway", uplink.Gateway}} {
		here := at.to(a.name)
		if k.inside(here, a.Address, uplink.Network, "network.uplink.network") {
			k.own(here, a.Address, here.String())
		}
	}
}

// inside reports an address that no machine in the network can have.
func (k *checker) inside(at place, a Address, n Network, name string) bool {
	if !n.IsValid() {
		return false // reported where the network is missing
	}
	if !n.Contains(a.Addr) {
		k.add(at, "%s is not in %s, %s", a, name, n)
		return false
	}
	// The last address is the one whose next is outside.
	if a.Addr == n.Addr() || !n.Contains(a.Next()) {
		k.add(at, "%s can't belong to a machine: it is the first or the last address of %s", a, n)
		return false
	}
	return true
}

// claim gives an address on the machines' network to its owner.
func (k *checker) claim(at place, a Address, owner string) {
	if !k.inside(at, a, k.Network.Machines, "network.machines") {
		return
	}
	k.free(at, a, k.onMachines)
	k.own(at, a, owner)
}

// free reports an address that something else could hand out.
func (k *checker) free(at place, a Address, ranges []reserved) {
	for _, r := range ranges {
		if r.Contains(a) {
			k.add(at, "%s is in %s, so something else could get it", a, r.name)
		}
	}
}

func (k *checker) own(at place, a Address, owner string) {
	if other, ok := k.claimed[a.Addr]; ok {
		k.add(at, "%s is already %s", a, other)
		return
	}
	k.claimed[a.Addr] = owner
}

func (k *checker) services() {
	k.required(place{"host", "address"}, k.Host.Address)
	at := place{"services", "existing"}
	known := slices.Concat(gatewayServices, keeperServices, []Service{watchdog})
	for _, service := range slices.Sorted(maps.Keys(k.Services.Existing)) {
		where := k.Services.Existing[service]
		here := at.to(string(service))
		if !slices.Contains(known, service) {
			k.add(here, "there is no service %q: nautikon knows %s", service, join(known))
		} else if where == "" {
			k.add(here, "%s doesn't say where it is", here)
		} else if service == "git" {
			k.git(here, where)
		} else if slices.Contains([]Service{"images", "unseal", "alerts", watchdog}, service) {
			k.web(here, service, where)
		} else if ip, err := netip.ParseAddr(where); err != nil || !ip.Is4() {
			k.add(here, "%q is not an IPv4 address, and %s has to be one", where, here)
		} else if service == "router" {
			k.inside(here, Address{ip}, k.Network.Machines, "network.machines")
		}
		// One address can have several of the site's services.
		if ip, err := netip.ParseAddr(where); err == nil && k.claimed[ip] == "" {
			k.claimed[ip] = here.String()
		}
	}

	if key := k.Services.GitHostKey; key != "" {
		here := place{"services", "git_host_key"}
		if !strings.HasPrefix(k.Services.Existing["git"], "ssh:") {
			k.add(here, "nothing uses %s: it is for a git server of the site's own that is asked over ssh", here)
		} else if !isPublicKey(key) {
			k.add(here, "%s is not a public ssh key, such as ssh-ed25519 AAAA…", here)
		}
	}
	if prefix := k.Services.AlertsPrefix; prefix != "" {
		if bad := badName(prefix); bad != "" {
			k.add(place{"services", "alerts_prefix"}, "%q can't be services.alerts_prefix: %s", prefix, bad)
		}
	}
	if where := k.Services.Heartbeat; where != "" {
		if address, err := url.Parse(where); err != nil || address.Scheme != "https" && address.Scheme != "http" || address.Hostname() == "" {
			// Without the value, which is secret.
			k.add(place{"services", "heartbeat"}, "services.heartbeat is not an address such as https://heartbeat.example.org/name")
		}
	}
	k.serviceMachine("gateway", k.Services.Gateway, gatewayServices)
	k.serviceMachine("keeper", k.Services.Keeper, keeperServices)
	if _, ok := k.Services.Existing[watchdog]; !ok && !k.Services.Gateway.IsValid() && !k.Services.Keeper.IsValid() {
		k.add(at, "%s is missing, and the site has no gateway or keeper that could run it", at.to(string(watchdog)))
	}
}

// git checks the address that every cluster's Flux reads the repository from.
func (k *checker) git(at place, where string) {
	address, err := url.Parse(where)
	if err != nil || address.Scheme != "ssh" && address.Scheme != "https" || address.Hostname() == "" || strings.Trim(address.Path, "/") == "" {
		// Without the value: a password could be in it.
		k.add(at, "%s is not an address that Flux can read, such as ssh://git@git.example.org/platform.git", at)
	} else if _, ok := address.User.Password(); ok {
		k.add(at, "%s has a password in it, and everybody who reads the site's repository would see it", at)
	} else if address.Scheme == "ssh" && k.Services.GitHostKey == "" {
		k.add(at, "services.git_host_key is missing: the public key by which %s proves who it is. ssh-keyscan -t ed25519 shows it, and whoever runs the server can say whether it is the right one", address.Hostname())
	}
}

// web checks the address of a service that the clusters reach with HTTP.
func (k *checker) web(at place, service Service, where string) {
	scheme := "https"
	if service == "images" {
		scheme = "http" // what it serves is checked by its sum
	}
	address, err := url.Parse(where)
	if err != nil || address.Scheme != "https" && (address.Scheme != "http" || service == "unseal") ||
		address.Hostname() == "" || strings.ContainsAny(where, "?#$ ") {
		// Without the value: a password could be in it.
		k.add(at, "%s is not an address such as %s://%s.example.org", at, scheme, service)
	} else if address.User != nil {
		k.add(at, "%s has a password in it, and everybody who reads the site's repository would see it", at)
	}
}

// serviceMachine checks a machine that nautikon makes only if the site lacks
// one of its services.
func (k *checker) serviceMachine(name string, a Address, services []Service) {
	at := place{"services", name}
	missing := slices.DeleteFunc(slices.Clone(services), func(s Service) bool {
		_, ok := k.Services.Existing[s]
		return ok
	})
	switch {
	case len(missing) == 0 && a.IsValid():
		k.add(at, "the site has every service of the %s, so leave out %s", name, at)
	case len(missing) > 0 && !a.IsValid():
		k.add(at, "%s is missing, and the site has no %s of its own", at, join(missing))
	case a.IsValid():
		k.claim(at, a, at.String())
	}
}

// required claims an address that has to be there.
func (k *checker) required(at place, a Address) {
	if !a.IsValid() {
		k.add(at, "%s is missing", at)
		return
	}
	k.claim(at, a, at.String())
}

func (k *checker) names() {
	clusters := map[string]bool{}
	for _, c := range k.InOrder() {
		at, name := place{"clusters", c.Name, "name"}, c.DisplayName()
		if bad := badName(name); bad != "" {
			k.add(at, "%q can't be the name of a cluster: %s", name, bad)
		} else if clusters[name] {
			k.add(at, "%s is already the name of a cluster", name)
		}
		clusters[name] = true
	}

	taken := map[string]bool{k.Name + temporary: true}
	for _, m := range k.ServiceMachines() {
		taken[m.Name] = true
	}
	for _, c := range k.InOrder() {
		for i, m := range c.Machines {
			at := place{"clusters", c.Name, "machines", i, "name"}
			switch {
			case m.Name == "":
				k.add(at, "this machine has no name")
			case !label.MatchString(m.Name):
				k.add(at, "%q can't be a host name: use small letters, digits and -", m.Name)
			case len(m.Name) > longestName:
				k.add(at, "%s has more than %d characters", m.Name, longestName)
			case taken[m.Name]:
				k.add(at, "%s is already the name of a machine", m.Name)
			case m.Name == "ns": // the gateway answers to it
				k.add(at, "ns.%s is already the name of the site's DNS server", k.Zone)
			}
			taken[m.Name] = true
		}
	}
}

func (k *checker) cluster(c NamedCluster) {
	at := place{"clusters", c.Name}
	k.required(at.to("api"), c.API)
	for _, name := range slices.Sorted(maps.Keys(c.Addresses)) {
		here := at.to("addresses", name)
		// It becomes a part of a variable's name.
		if !label.MatchString(name) {
			k.add(here, "%q can't be the name of an address: use small letters, digits and -", name)
		}
		a := c.Addresses[name]
		switch {
		case !a.IsValid() || !c.LoadBalancers.IsValid() || c.LoadBalancers.Last.Less(c.LoadBalancers.First.Addr):
			k.required(here, a)
		case !c.LoadBalancers.Contains(a):
			k.add(here, "%s is not in %s, where its service gets it from", a, at.to("load_balancers"))
		default:
			k.own(here, a, here.String())
		}
	}

	controlPlanes := 0
	for i, m := range c.Machines {
		if m.Role == ControlPlane {
			controlPlanes++
		}
		k.machine(at.to("machines", i), c.Name, m)
	}
	switch {
	case controlPlanes == 0:
		k.add(at.to("machines"), "%s has no control plane", at)
	case controlPlanes%2 == 0 || controlPlanes > 5:
		// etcd needs more than half of its members, so an even number only
		// adds one that can fail.
		k.add(at.to("machines"), "%s has %d control planes: use 1, 3 or 5", at, controlPlanes)
	}
}

func (k *checker) machine(at place, cluster string, m Machine) {
	name := cmp.Or(m.Name, "this machine")
	if m.Address.IsValid() {
		k.claim(at.to("address"), m.Address, "the address of "+name)
	} else {
		k.add(at.to("address"), "%s has no address", name)
	}
	if m.StorageAddress.IsValid() {
		here := at.to("storage_address")
		if !k.Network.Storage.Network.IsValid() {
			k.add(here, "%s has a storage_address, and network.storage is missing", name)
		} else if k.inside(here, m.StorageAddress, k.Network.Storage.Network, "network.storage.network") {
			k.free(here, m.StorageAddress, k.onStorage)
			if k.fixed.IsValid() && k.fixed.Contains(m.StorageAddress.Addr) {
				k.add(here, "%s is in network.storage.fixed, so something else could get it", m.StorageAddress)
			}
			k.own(here, m.StorageAddress, "the storage_address of "+name)
		}
	}
	for _, size := range []struct {
		field string
		Count
	}{{"cpus", m.CPUs}, {"memory_gib", m.MemoryGiB}, {"system_disk_gib", m.SystemDiskGiB}} {
		if size.Count == 0 {
			k.add(at.to(size.field), "%s has no %s", name, size.field)
		}
	}

	switch m.Role {
	case ControlPlane:
		// kubeadm's own limits, ControlPlaneNumCPU and ControlPlaneMem (1700 MiB).
		if m.CPUs == 1 {
			k.add(at.to("cpus"), "%s has 1 CPU, and kubeadm wants 2 for a control plane", name)
		}
		if m.MemoryGiB == 1 {
			k.add(at.to("memory_gib"), "%s has 1 GiB of memory, and kubeadm wants 1700 MiB for a control plane", name)
		}
	case Worker:
		if cluster == platformCluster && m.SystemDiskGiB > 0 && m.SystemDiskGiB < smallestSystemDisk {
			k.add(at.to("system_disk_gib"), "%s has a system disk of %d GiB, and the images on a platform worker need %d", name, m.SystemDiskGiB, smallestSystemDisk)
		}
	case Block, File, Object:
		if cluster != storageCluster {
			k.add(at.to("role"), "only the storage cluster has machines with the role %s", m.Role)
		}
	default:
		k.add(at.to("role"), "%s has no role", name)
	}
	if m.Role != Worker && m.Role != "" && m.DataDiskGiB > 0 {
		k.add(at.to("data_disk_gib"), "%s has a data_disk_gib, and only workers have one", name)
	}
	if tiered := m.Role == Block || m.Role == File; tiered && m.Tier == "" {
		k.add(at.to("tier"), "%s has no tier", name)
	} else if !tiered && m.Tier != "" {
		k.add(at.to("tier"), "%s has a tier, and only block and file machines have a tier", name)
	}
}

// storage checks what the programs on the storage cluster would refuse.
func (k *checker) storage() {
	cluster := k.Clusters.Storage
	at := place{"clusters", storageCluster}
	if base := cluster.IQNBase; base != "" && !iqn.MatchString(base) {
		k.add(at.to("iqn"), "%q is not the start of iSCSI names, such as iqn.2027-01.org.example", base)
	}

	objects := 0
	machines := map[string]map[Role]string{} // by tier
	for i, m := range cluster.Machines {
		here := at.to("machines", i)
		switch m.Role {
		case Object:
			objects++
			if len(m.Disks) != 1 {
				k.add(here.to("disks"), "%s has %d disks, and an object machine needs exactly 1", m.Name, len(m.Disks))
			}
		case Block, File:
			what := "files"
			if m.Role == Block {
				what = "its disks"
			}
			if !m.StorageAddress.IsValid() {
				k.add(here.to("storage_address"), "%s has no storage_address, and it serves %s there", m.Name, what)
			}
			if m.Tier == "" {
				continue // reported with the machine
			}
			tier, ok := cluster.Tiers[m.Tier]
			if !ok {
				k.add(here.to("tier"), "clusters.storage.tiers has no tier %s", m.Tier)
				continue
			}
			if machines[m.Tier] == nil {
				machines[m.Tier] = map[Role]string{}
			}
			if other := machines[m.Tier][m.Role]; other != "" {
				k.add(here.to("tier"), "the tier %s has a %s machine already, %s", m.Tier, m.Role, other)
			}
			machines[m.Tier][m.Role] = m.Name
			if m.Role == Block {
				k.array(here.to("disks"), m, tier)
			}
		case ControlPlane, Worker:
		}
	}
	if objects != objectMachines {
		k.add(at.to("machines"), "clusters.storage has %d object machines, and the release needs %d", objects, objectMachines)
	}

	for _, name := range slices.Sorted(maps.Keys(cluster.Tiers)) {
		here := at.to("tiers", name)
		if !label.MatchString(name) || len(name) > longestTier {
			k.add(here, "%q can't be the name of a tier: use small letters, digits and -, at most %d", name, longestTier)
		}
		if cluster.Tiers[name].Protect == "" {
			k.add(here, "%s doesn't say how it is protected: use mirror or stripe", here)
		}
		var missing []string
		for _, role := range []Role{Block, File} {
			if machines[name][role] == "" {
				missing = append(missing, fmt.Sprintf("no %s machine", role))
			}
		}
		if len(missing) > 0 {
			k.add(here, "the tier %s has %s", name, strings.Join(missing, " and "))
		}
	}
}

// array checks the disks of a tier.
func (k *checker) array(at place, m Machine, tier Tier) {
	n := len(m.Disks)
	switch {
	case tier.Protect == Mirror && n != 2:
		k.add(at, "%s has %d disks, and a mirror needs exactly 2", m.Name, n)
	case tier.Protect == Stripe && n < 2:
		k.add(at, "%s has %d disks, and a stripe needs 2 or more", m.Name, n)
	}
	for _, d := range m.Disks {
		if d.Data != "" && m.Disks[0].Data != "" && d.Data != m.Disks[0].Data {
			k.add(at, "%s would keep one disk of the tier %s and erase another", m.Name, m.Tier)
			break
		}
	}
}

// disks checks that each disk goes to one machine, and that its name can't come
// to mean another disk. Two names of the same disk look different here: only the
// host knows that.
func (k *checker) disks() {
	owner := map[string]string{} // by path
	part := map[string]string{}  // a claimed partition, by the path of its disk
	for _, c := range k.InOrder() {
		for i, m := range c.Machines {
			for j, d := range m.Disks {
				at := place{"clusters", c.Name, "machines", i, "disks", j}
				if d.Path == "" {
					k.add(at, "a disk of %s has no path", m.Name)
					continue
				}
				if d.Data == "" {
					k.add(at, "say what happens to the data on %s: erase or keep", d.Path)
				}
				dir, _ := path.Split(d.Path)
				if d.Path != path.Clean(d.Path) || dir != "/dev/disk/by-id/" && dir != "/dev/disk/by-partlabel/" {
					k.add(at, "%q can name another disk after a restart: use its name in /dev/disk/by-id or /dev/disk/by-partlabel", d.Path)
					continue
				}

				whole := ""
				if match := partition.FindStringSubmatch(d.Path); match != nil {
					whole = match[1]
				}
				switch {
				case owner[d.Path] != "":
					k.add(at, "%s already belongs to %s", d.Path, owner[d.Path])
				case owner[whole] != "":
					k.add(at, "%s is a part of %s, which belongs to %s", d.Path, whole, owner[whole])
				case part[d.Path] != "":
					k.add(at, "%s has a part, %s, which belongs to %s", d.Path, part[d.Path], owner[part[d.Path]])
				}
				owner[d.Path] = m.Name
				if whole != "" {
					part[whole] = d.Path
				}
			}
		}
	}
}

func (k *checker) users() {
	names, owners := map[string]bool{}, map[Count]string{}
	for i, u := range k.Users {
		at := place{"users", i}
		if u.Name == "" {
			k.add(at, "this user has no name")
		} else if bad := badName(u.Name); bad != "" {
			k.add(at, "%q can't be the name of a user: %s", u.Name, bad)
		} else if len(u.Name) > longestUser {
			k.add(at, "%s has more than %d characters", u.Name, longestUser)
		} else if names[u.Name] {
			k.add(at, "%s is already the name of a user", u.Name)
		}
		names[u.Name] = true

		name := cmp.Or(u.Name, "this user")
		if u.UID == 0 {
			k.add(at, "%s has no uid", name)
		} else if u.UID < firstUID || u.UID > lastUID {
			k.add(at, "%s has the uid %d, and people have %d to %d", name, u.UID, firstUID, lastUID)
		} else if other := owners[u.UID]; other != "" {
			k.add(at, "%s has the uid %d, which belongs to %s", name, u.UID, other)
		}
		owners[u.UID] = name
		if u.SSHKey != "" && !isPublicKey(u.SSHKey) {
			// Without the value: it could be a private key.
			k.add(at, "the ssh_key of %s is not a public key", name)
		}
	}
}

func join(services []Service) string {
	words := make([]string, len(services))
	for i, s := range services {
		words[i] = string(s)
	}
	return strings.Join(words, ", ")
}
