package site

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"

	"go.yaml.in/yaml/v4"
)

// The types below refuse a value that has the wrong form, and the YAML library
// adds the line. An empty value is the zero value, as if it were not there.

// Address is an IPv4 address.
type Address struct{ netip.Addr }

// UnmarshalText reads an address.
func (a *Address) UnmarshalText(text []byte) error {
	if len(text) == 0 {
		return nil
	}
	ip, err := netip.ParseAddr(string(text))
	if err != nil || !ip.Is4() {
		return fmt.Errorf("%q is not an IPv4 address", text)
	}
	a.Addr = ip
	return nil
}

// Network is an IPv4 network.
type Network struct{ netip.Prefix }

// UnmarshalText reads a network.
func (n *Network) UnmarshalText(text []byte) error {
	if len(text) == 0 {
		return nil
	}
	network, err := netip.ParsePrefix(string(text))
	if err != nil || !network.Addr().Is4() {
		return fmt.Errorf("%q is not an IPv4 network, such as 192.0.2.0/24", text)
	}
	if network != network.Masked() {
		return fmt.Errorf("%s is an address in a network. The network is %s", network, network.Masked())
	}
	n.Prefix = network
	return nil
}

// Range is a row of addresses, with the first and the last one.
type Range struct {
	First Address `yaml:"first"`
	Last  Address `yaml:"last"`
}

// IsValid tells if the range has both ends.
func (r Range) IsValid() bool { return r.First.IsValid() && r.Last.IsValid() }

// Contains tells if the address is in the range.
func (r Range) Contains(a Address) bool {
	return r.IsValid() && r.First.Compare(a.Addr) <= 0 && a.Compare(r.Last.Addr) <= 0
}

func (r Range) overlaps(other Range) bool {
	return r.IsValid() && other.IsValid() && r.First.Compare(other.Last.Addr) <= 0 && other.First.Compare(r.Last.Addr) <= 0
}

// Count is a whole number above 0.
type Count int

// UnmarshalText reads a number.
func (c *Count) UnmarshalText(text []byte) error {
	if len(text) == 0 {
		return nil
	}
	n, err := strconv.Atoi(string(text))
	if err != nil || n < 1 {
		return fmt.Errorf("%q is not a whole number above 0", text)
	}
	*c = Count(n)
	return nil
}

// Role is what a machine does.
type Role string

// The roles. The last three are only for the storage cluster.
const (
	ControlPlane Role = "control-plane"
	Worker       Role = "worker"
	Block        Role = "block"  // has the disks of a tier of files
	File         Role = "file"   // serves the files of a tier
	Object       Role = "object" // stores objects
)

// UnmarshalText reads a role.
func (r *Role) UnmarshalText(text []byte) error {
	switch role := Role(text); role {
	case ControlPlane, Worker, Block, File, Object, "":
		*r = role
		return nil
	}
	return fmt.Errorf("%q is not a role: use control-plane, worker, block, file or object", text)
}

// Protection is how the disks of a tier work together.
type Protection string

// The protections.
const (
	Mirror Protection = "mirror" // two disks with the same data
	Stripe Protection = "stripe" // every disk has a part, and all are needed
)

// UnmarshalText reads a protection.
func (p *Protection) UnmarshalText(text []byte) error {
	switch protection := Protection(text); protection {
	case Mirror, Stripe, "":
		*p = protection
		return nil
	}
	return fmt.Errorf("%q doesn't protect a tier: use mirror or stripe", text)
}

// Data says what happens to the data on a disk.
type Data string

// What can happen to the data.
const (
	Erase Data = "erase"
	Keep  Data = "keep"
)

// UnmarshalText reads what happens to the data.
func (d *Data) UnmarshalText(text []byte) error {
	switch data := Data(text); data {
	case Erase, Keep, "":
		*d = data
		return nil
	}
	return fmt.Errorf("data is %q: use erase or keep", text)
}

// Service is something that has to run before the first cluster.
type Service string

// What the two service machines do.
var (
	gatewayServices = []Service{"router", "dhcp", "dns", "time", "git", "images"}
	keeperServices  = []Service{"unseal", "alerts"}
)

// watchdog notices when the clusters stop sending alerts. Either machine can
// run it.
const watchdog Service = "watchdog"

// mistake is something in the site file that is wrong.
type mistake struct {
	line int
	text string
}

// parse reads the one document in the file. It also returns the document's
// nodes, which know their lines.
func parse(data []byte) (*Site, *yaml.Node, []mistake) {
	var documents []yaml.Node
	if err := yaml.Load(data, &documents, yaml.WithAllDocuments()); err != nil {
		return nil, nil, fromYAML(err)
	}
	switch len(documents) {
	case 0:
		return nil, nil, []mistake{{1, "the file is empty"}}
	case 1:
	default:
		return nil, nil, []mistake{{line(&documents[1]), "a second document starts here, and nautikon reads only one"}}
	}
	var s Site
	if err := documents[0].Load(&s, yaml.WithKnownFields()); err != nil {
		return nil, nil, fromYAML(err)
	}
	return &s, &documents[0], nil
}

var unknownField = regexp.MustCompile(`^field (.+) not found in type `)

// fromYAML says in nautikon's words what the YAML library found.
func fromYAML(err error) []mistake {
	if all, ok := errors.AsType[*yaml.LoadErrors](err); ok {
		var mistakes []mistake
		for _, e := range all.Errors {
			mistakes = append(mistakes, fromYAML(e)...)
		}
		return mistakes
	}
	e, ok := errors.AsType[*yaml.LoadError](err)
	if !ok {
		return []mistake{{1, err.Error()}}
	}
	text := e.Message
	if m := unknownField.FindStringSubmatch(text); m != nil {
		text = fmt.Sprintf("there is no field %q", m[1])
	} else if e.ContextMsg != "" {
		text = fmt.Sprintf("%s (%s, from line %d)", text, e.ContextMsg, e.ContextMark.Line)
	}
	return []mistake{{e.Mark.Line, text}}
}

// line returns the line of a value in the file. If it is not there, it is the
// line of the closest thing around it that is.
func line(n *yaml.Node, path ...any) int {
	if n.Kind == yaml.DocumentNode {
		n = n.Content[0]
	}
	at := n.Line
	for _, step := range path {
		key, value := child(n, step)
		if value == nil {
			break
		}
		// The key's line: a list or a map starts only in the line below it.
		n, at = value, key.Line
	}
	return at
}

// child returns a value inside another one, and what stands before it: its key,
// or in a list the value itself.
func child(n *yaml.Node, step any) (key, value *yaml.Node) {
	switch step := step.(type) {
	case int:
		if n.Kind == yaml.SequenceNode && step < len(n.Content) {
			return n.Content[step], n.Content[step]
		}
	case string:
		if n.Kind != yaml.MappingNode {
			return nil, nil
		}
		for i := 0; i < len(n.Content); i += 2 {
			if n.Content[i].Value == step {
				return n.Content[i], n.Content[i+1]
			}
		}
	}
	return nil, nil
}
