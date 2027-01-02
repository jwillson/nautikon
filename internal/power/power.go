// Package power lets Cluster API switch the site's machines on and off, as it does with real
// servers. It speaks Redfish, as much of it as Tinkerbell uses, and knows no other machine.
package power

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"

	"github.com/jwillson/nautikon/internal/libvirt"
	"github.com/jwillson/nautikon/internal/web"
)

// Port is where it listens. An ordinary user can't have 623, where servers do.
const Port = 8623

// User is the name that belongs to the password.
const User = "nautikon"

// Hash is what the power control knows of the password. Nobody can guess a random one.
func Hash(password string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(password))) }

// Config is all that the power control knows.
type Config struct {
	Listen      string `yaml:"listen"`
	Certificate string `yaml:"certificate"` // and its key
	// Those who may switch machines. The password alone is not enough, because Tinkerbell up
	// to 0.26 gives it to whoever answers at this address, with any certificate.
	From     []string          `yaml:"from"`
	Password string            `yaml:"password"` // only its hash
	Machines map[string]string `yaml:"machines"` // the UUID of each, by its name
	UUID     string            `yaml:"uuid"`     // of the power control itself, with just these settings
}

const systems = "/redfish/v1/Systems"

// Control is the power control.
type Control struct {
	Config
	host libvirt.Host
	log  *log.Logger
	lock sync.Mutex // one machine is switched at a time
	all  http.ServeMux
}

// Serve answers until the context ends. A machine that it was switching then is on or off, as
// it has to be.
func Serve(ctx context.Context, listener net.Listener, c Config, host libvirt.Host, output io.Writer) error {
	certificate, err := tls.X509KeyPair([]byte(c.Certificate), []byte(c.Certificate))
	if err != nil {
		return err
	}
	listener = tls.NewListener(listener, &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS13})
	p := New(c, host, output)
	err = web.Serve(ctx, listener, p)
	p.lock.Lock() // for good
	return err
}

// New returns what answers the requests.
func New(c Config, host libvirt.Host, output io.Writer) *Control {
	p := &Control{Config: c, host: host, log: log.New(output, "", 0)}
	p.all.HandleFunc("GET /redfish/v1/{$}", p.root)
	p.all.HandleFunc("GET "+systems, p.login(p.list))
	p.all.HandleFunc("GET "+systems+"/{name}", p.login(p.show))
	p.all.HandleFunc("PATCH "+systems+"/{name}", p.login(p.boot))
	p.all.HandleFunc("POST "+systems+"/{name}/Actions/ComputerSystem.Reset", p.login(p.reset))
	return p
}

// ServeHTTP answers a request.
func (p *Control) ServeHTTP(answer http.ResponseWriter, r *http.Request) {
	if !slices.Contains(p.From, sender(r)) {
		refuse(answer, http.StatusForbidden, "only the management cluster may switch machines")
		return
	}
	p.all.ServeHTTP(answer, r)
}

// sender returns the address from which a request comes.
func sender(r *http.Request) string {
	from, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return ""
	}
	return from.Addr().String()
}

// login lets only those through who know the password.
func (p *Control) login(next http.HandlerFunc) http.HandlerFunc {
	return func(answer http.ResponseWriter, r *http.Request) {
		user, password, _ := r.BasicAuth()
		if subtle.ConstantTimeCompare([]byte(user+":"+Hash(password)), []byte(User+":"+p.Password)) != 1 {
			answer.Header().Set("WWW-Authenticate", `Basic realm="nautikon"`)
			refuse(answer, http.StatusUnauthorized, "the user or the password is wrong")
			return
		}
		next(answer, r)
	}
}

type object map[string]any

func tell(answer http.ResponseWriter, code int, what object) {
	answer.Header().Set("Content-Type", "application/json")
	answer.WriteHeader(code)
	_ = json.NewEncoder(answer).Encode(what) //nolint:errcheck // nobody is there any more
}

func refuse(answer http.ResponseWriter, code int, format string, args ...any) {
	tell(answer, code, object{"error": object{"code": "Base.1.0.GeneralError", "message": fmt.Sprintf(format, args...)}})
}

// root is the first page. Clients read it before they log in.
func (p *Control) root(answer http.ResponseWriter, _ *http.Request) {
	tell(answer, http.StatusOK, object{
		"@odata.id": "/redfish/v1/", "@odata.type": "#ServiceRoot.v1_5_0.ServiceRoot", "Id": "RootService", "Name": "nautikon",
		"UUID": p.UUID, "RedfishVersion": "1.6.0", "Systems": object{"@odata.id": systems},
	})
}

func (p *Control) list(answer http.ResponseWriter, r *http.Request) {
	running, err := p.host.Running(r.Context())
	if err != nil {
		p.fail(answer, "the machines", err)
		return
	}
	members := []object{}
	for _, name := range slices.Sorted(maps.Keys(p.Machines)) {
		if _, ok := running[p.Machines[name]]; ok {
			members = append(members, object{"@odata.id": systems + "/" + name})
		}
	}
	tell(answer, http.StatusOK, object{
		"@odata.id": systems, "@odata.type": "#ComputerSystemCollection.ComputerSystemCollection", "Name": "the machines",
		"Members@odata.count": len(members), "Members": members,
	})
}

// find returns the machine that a request is about, and whether it is on. If there is none,
// the client already knows that.
func (p *Control) find(answer http.ResponseWriter, r *http.Request) (name, uuid string, on, ok bool) {
	name = r.PathValue("name")
	running, err := p.host.Running(r.Context())
	if err != nil {
		p.fail(answer, name, err)
		return name, "", false, false
	}
	uuid = p.Machines[name]
	if on, ok = running[uuid]; !ok {
		refuse(answer, http.StatusNotFound, "the site has no machine %q on this host", name)
	}
	return name, uuid, on, ok
}

func (p *Control) fail(answer http.ResponseWriter, what string, err error) {
	p.log.Printf("%s: %v", what, err)
	refuse(answer, http.StatusInternalServerError, "%s: %v", what, err)
}

func (p *Control) show(answer http.ResponseWriter, r *http.Request) {
	name, uuid, on, ok := p.find(answer, r)
	if !ok {
		return
	}
	network, err := p.host.AsksNetworkFirst(r.Context(), uuid)
	if err != nil {
		p.fail(answer, name, err)
		return
	}
	state, enabled, target := "Off", "Disabled", "None"
	if on {
		state = "On"
	}
	if network {
		enabled, target = "Once", "Pxe"
	}
	path := systems + "/" + name
	tell(answer, http.StatusOK, object{
		"@odata.id": path, "@odata.type": "#ComputerSystem.v1_10_0.ComputerSystem", "Id": name, "Name": name, "SystemType": "Virtual",
		"PowerState": state,
		"Boot": object{
			"BootSourceOverrideEnabled": enabled, "BootSourceOverrideMode": "UEFI", "BootSourceOverrideTarget": target,
			"BootSourceOverrideTarget@Redfish.AllowableValues": []string{"None", "Pxe", "Hdd"},
		},
		"Actions": object{"#ComputerSystem.Reset": object{
			"target":                            path + "/Actions/ComputerSystem.Reset",
			"ResetType@Redfish.AllowableValues": []string{"On", "ForceOff", "GracefulShutdown", "ForceRestart", "PowerCycle"},
		}},
	})
}

// boot sets from what a machine starts the next time it is turned on. Otherwise that is its
// disk, so that no restart waits for somebody in the network, or gets something from there.
func (p *Control) boot(answer http.ResponseWriter, r *http.Request) {
	var wish struct {
		Boot struct {
			Enabled string `json:"BootSourceOverrideEnabled"`
			Target  string `json:"BootSourceOverrideTarget"`
			Mode    string `json:"BootSourceOverrideMode"`
		}
	}
	err := json.NewDecoder(http.MaxBytesReader(answer, r.Body, largest)).Decode(&wish)
	network := wish.Boot.Enabled == "Once" && wish.Boot.Target == "Pxe"
	disk := wish.Boot.Enabled == "Disabled" || wish.Boot.Target == "None" || wish.Boot.Target == "Hdd"
	if err != nil || !network && !disk || wish.Boot.Mode != "" && wish.Boot.Mode != "UEFI" {
		refuse(answer, http.StatusBadRequest, "a machine starts from its disk, or once from the network (Pxe), and always with UEFI")
		return
	}
	p.lock.Lock()
	defer p.lock.Unlock()
	name, uuid, _, ok := p.find(answer, r)
	if !ok {
		return
	}
	if err := p.host.NetworkFirst(r.Context(), uuid, network); err != nil {
		p.fail(answer, name, err)
		return
	}
	if network {
		p.log.Printf("%s lets %s start from the network once", sender(r), name)
	}
	answer.WriteHeader(http.StatusNoContent)
}

// largest is how long a request may be.
const largest = 1 << 16

func (p *Control) reset(answer http.ResponseWriter, r *http.Request) {
	var wish struct{ ResetType string }
	err := json.NewDecoder(http.MaxBytesReader(answer, r.Body, largest)).Decode(&wish)
	if err != nil {
		refuse(answer, http.StatusBadRequest, "there is no ResetType")
		return
	}
	p.lock.Lock()
	defer p.lock.Unlock()
	name, uuid, on, ok := p.find(answer, r)
	if !ok {
		return
	}
	switch kind := wish.ResetType; kind {
	case "On", "ForceOff", "GracefulShutdown", "ForceRestart", "PowerCycle":
		p.log.Printf("%s switches %s: %s", sender(r), name, kind)
		// Tinkerbell's client waits for ten seconds. What it began doesn't end with that.
		err = p.change(context.WithoutCancel(r.Context()), name, uuid, kind, on)
	default:
		refuse(answer, http.StatusBadRequest, "the machines don't know the ResetType %q", kind)
		return
	}
	if err != nil {
		p.fail(answer, name, err)
		return
	}
	answer.WriteHeader(http.StatusNoContent)
}

// change switches a machine that is on or off.
func (p *Control) change(ctx context.Context, name, uuid, kind string, on bool) error {
	if kind == "GracefulShutdown" && on {
		return p.host.Shutdown(ctx, uuid)
	}
	if kind != "On" && on {
		if err := p.host.Stop(ctx, uuid); err != nil {
			return err
		}
		on = false
	}
	if on || kind == "ForceOff" || kind == "GracefulShutdown" {
		return nil
	}
	if err := p.host.Start(ctx, uuid); err != nil {
		return err
	}
	// The network was only for this start.
	if err := p.host.NetworkFirst(ctx, uuid, false); err != nil {
		p.log.Printf("%s may start from the network once more: %v", name, err)
	}
	return nil
}
