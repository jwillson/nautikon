package power

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/libvirt"
	"github.com/jwillson/nautikon/internal/libvirt/virttest"
)

const (
	id0 = "00000000-0000-4000-8000-000000000000"
	id1 = "00000000-0000-4000-8000-000000000001"
	id2 = "00000000-0000-4000-8000-000000000002"
	id3 = "00000000-0000-4000-8000-000000000003"

	management = "192.0.2.41:40000" // who switches the machines
	password   = "correct horse"
)

func machine(name, uuid string) string {
	return "<domain type='test'><name>" + name + "</name><uuid>" + uuid + "</uuid><memory>1</memory><os><type>hvm</type></os></domain>"
}

// world is a host with machines of the site and of somebody else.
type world struct {
	*testing.T
	virsh *virttest.Libvirt
	log   strings.Builder
	all   http.Handler
}

func newWorld(t *testing.T) *world {
	w := &world{T: t, virsh: virttest.New(t,
		machine("storage-0", id0), machine("platform-0", id1), machine("somebody-elses", id2), machine("storage-1", id3))}
	w.all = New(Config{
		Password: Hash(password), From: []string{"192.0.2.41", "192.0.2.42"}, UUID: "00000000-0000-8000-8000-000000000001",
		// The site's storage-1 is another machine, and platform-1 isn't there yet.
		Machines: map[string]string{"storage-0": id0, "platform-0": id1, "storage-1": "00000000-0000-4000-8000-000000000011", "platform-1": "00000000-0000-4000-8000-000000000012"},
	}, libvirt.Host{Run: w.virsh.Run}, &w.log)
	return w
}

// ask sends a request as the management cluster, and returns the answer.
func (w *world) ask(method, path, text string, changes ...func(*http.Request)) *httptest.ResponseRecorder {
	w.Helper()
	r := httptest.NewRequestWithContext(w.Context(), method, path, strings.NewReader(text))
	r.RemoteAddr = management
	r.SetBasicAuth("nautikon", password)
	for _, change := range changes {
		change(r)
	}
	answer := httptest.NewRecorder()
	w.all.ServeHTTP(answer, r)
	if answer.Code >= 400 {
		// Clients show this to people.
		var said struct {
			Error struct{ Code, Message string }
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &said); err != nil || said.Error.Code == "" || said.Error.Message == "" {
			w.Errorf("%s %s: the error is %q", method, path, answer.Body)
		}
	}
	return answer
}

// state is what it says about a machine.
func (w *world) state(name string) string {
	w.Helper()
	answer := w.ask("GET", "/redfish/v1/Systems/"+name, "")
	var system struct{ Name, PowerState string }
	if err := json.Unmarshal(answer.Body.Bytes(), &system); answer.Code != 200 || err != nil || system.Name != name {
		w.Fatalf("%s: got %d, %s, %v", name, answer.Code, answer.Body, err)
	}
	return system.PowerState
}

func (w *world) reset(name, kind string) int {
	w.Helper()
	return w.ask("POST", "/redfish/v1/Systems/"+name+"/Actions/ComputerSystem.Reset", `{"ResetType": "`+kind+`"}`).Code
}

func TestSwitching(t *testing.T) {
	w := newWorld(t)
	for _, test := range []struct{ kind, want, commands string }{
		{"ForceOff", "Off", "destroy"},
		{"ForceOff", "Off", ""}, // it is off
		{"On", "On", "start"},
		{"On", "On", ""},
		{"ForceRestart", "On", "destroy start"},
		{"PowerCycle", "On", "destroy start"},
		{"GracefulShutdown", "Off", "shutdown"},
		{"GracefulShutdown", "Off", ""},
		{"PowerCycle", "On", "start"},
	} {
		w.virsh.Calls = nil
		if got := w.reset("storage-0", test.kind); got != 204 {
			t.Errorf("%s: got %d", test.kind, got)
		}
		var commands []string
		for _, call := range w.virsh.Calls {
			if command, uuid, _ := strings.Cut(call, " "); uuid == id0 && command != "domstate" {
				commands = append(commands, command)
			}
		}
		if got := strings.Join(commands, " "); got != test.commands {
			t.Errorf("%s: virsh got %q, want %q", test.kind, got, test.commands)
		}
		if got := w.state("storage-0"); got != test.want {
			t.Errorf("after %s it is %s", test.kind, got)
		}
		if got := w.state("platform-0"); got != "On" {
			t.Errorf("after %s the other one is %s", test.kind, got)
		}
	}
	// Who did what.
	if got := strings.Count(w.log.String(), "192.0.2.41 switches storage-0: "); got != 9 || !strings.Contains(w.log.String(), "storage-0: ForceOff\n") {
		t.Errorf("the log has %d lines:\n%s", got, w.log.String())
	}

	for _, kind := range []string{"Nmi", ""} {
		if got := w.reset("storage-0", kind); got != 400 {
			t.Errorf("%q: got %d", kind, got)
		}
	}
	if got := w.ask("POST", "/redfish/v1/Systems/storage-0/Actions/ComputerSystem.Reset", "nonsense").Code; got != 400 {
		t.Errorf("nonsense: got %d", got)
	}
	if got := w.state("storage-0"); got != "On" {
		t.Errorf("after nonsense it is %s", got)
	}
}

// The host can have other machines, and even one with the same name.
func TestItKnowsOnlyTheSitesMachines(t *testing.T) {
	w := newWorld(t)
	w.virsh.Ask(t, "destroy", id1) // it is off, and still there
	var all struct {
		Members []struct {
			ID string `json:"@odata.id"`
		}
		Count int `json:"Members@odata.count"`
	}
	answer := w.ask("GET", "/redfish/v1/Systems", "")
	if err := json.Unmarshal(answer.Body.Bytes(), &all); err != nil || answer.Code != 200 {
		t.Fatalf("got %d, %s, %v", answer.Code, answer.Body, err)
	}
	var got []string
	for _, m := range all.Members {
		got = append(got, m.ID)
	}
	if want := []string{"/redfish/v1/Systems/platform-0", "/redfish/v1/Systems/storage-0"}; !slices.Equal(got, want) || all.Count != 2 {
		t.Errorf("got %d: %q, want %q", all.Count, got, want)
	}
	for _, name := range []string{"somebody-elses", "storage-1", "platform-1", id2, id0} {
		if got := w.ask("GET", "/redfish/v1/Systems/"+name, "").Code; got != 404 {
			t.Errorf("GET %s: got %d", name, got)
		}
		if got := w.reset(name, "ForceOff"); got != 404 {
			t.Errorf("switching %s: got %d", name, got)
		}
		if got := w.ask("PATCH", "/redfish/v1/Systems/"+name, `{"Boot": {"BootSourceOverrideTarget": "Pxe"}}`).Code; got != 404 {
			t.Errorf("PATCH %s: got %d", name, got)
		}
	}
	if running := strings.Fields(w.virsh.Ask(t, "list", "--uuid")); len(running) != 3 {
		t.Errorf("only %q still run", running)
	}
}

func TestWhoMaySwitch(t *testing.T) {
	w := newWorld(t)
	for _, test := range []struct {
		who    string
		change func(*http.Request)
		want   int
	}{
		{"another machine of the management cluster", func(r *http.Request) { r.RemoteAddr = "192.0.2.42:40000" }, 200},
		{"without a login", func(r *http.Request) { r.Header.Del("Authorization") }, 401},
		{"another password", func(r *http.Request) { r.SetBasicAuth("nautikon", "wrong") }, 401},
		{"no password", func(r *http.Request) { r.SetBasicAuth("nautikon", "") }, 401},
		{"what the file says instead of the password", func(r *http.Request) { r.SetBasicAuth("nautikon", Hash(password)) }, 401},
		{"another user", func(r *http.Request) { r.SetBasicAuth("admin", password) }, 401},
		// Tinkerbell gives the password to whoever answers at the host's address.
		{"a machine of the platform that knows the password", func(r *http.Request) { r.RemoteAddr = "192.0.2.61:40000" }, 403},
	} {
		for _, path := range []string{"/redfish/v1/Systems", "/redfish/v1/Systems/storage-0"} {
			if got := w.ask("GET", path, "", test.change).Code; got != test.want {
				t.Errorf("%s: %s gives %d, want %d", test.who, path, got, test.want)
			}
		}
		if test.want != 200 {
			if got := w.ask("POST", "/redfish/v1/Systems/storage-0/Actions/ComputerSystem.Reset", `{"ResetType": "ForceOff"}`, test.change).Code; got != test.want {
				t.Errorf("%s: switching gives %d, want %d", test.who, got, test.want)
			}
			answer := w.ask("PATCH", "/redfish/v1/Systems/storage-0", `{"Boot": {"BootSourceOverrideTarget": "Pxe"}}`, test.change)
			if answer.Code != test.want {
				t.Errorf("%s: the start from the network gives %d, want %d", test.who, answer.Code, test.want)
			}
			if asks := answer.Header().Get("WWW-Authenticate") != ""; asks != (test.want == 401) { // so that curl and others log in
				t.Errorf("%s: whether it asks for a login: %t", test.who, asks)
			}
		}
	}
	if got := w.state("storage-0"); got != "On" {
		t.Errorf("somebody made it %s", got)
	}
	// Clients read the first page before they log in.
	answer := w.ask("GET", "/redfish/v1/", "", func(r *http.Request) { r.Header.Del("Authorization") })
	if answer.Code != 200 || !strings.Contains(answer.Body.String(), `"/redfish/v1/Systems"`) || !strings.Contains(answer.Body.String(), `"UUID":"00000000-0000-8000-8000-000000000001"`) {
		t.Errorf("the first page: %d, %s", answer.Code, answer.Body)
	}
	if strings.Contains(w.log.String(), password) || strings.Contains(w.log.String(), "wrong") {
		t.Errorf("a password is in the log:\n%s", w.log.String())
	}
}

// The machines always try the network first, so there is nothing to change.
func TestStartingFromTheNetwork(t *testing.T) {
	w := newWorld(t)
	if got := w.ask("GET", "/redfish/v1/Systems/storage-0", "").Body.String(); !strings.Contains(got, `"BootSourceOverrideTarget":"Pxe"`) {
		t.Errorf("got %s", got)
	}
	for text, want := range map[string]int{
		`{"Boot": {"BootSourceOverrideEnabled": "Once", "BootSourceOverrideMode": "UEFI", "BootSourceOverrideTarget": "Pxe"}}`: 204,
		`{"Boot": {"BootSourceOverrideEnabled": "Once", "BootSourceOverrideTarget": "Pxe"}}`:                                   204,
		`{"Boot": {"BootSourceOverrideEnabled": "Once", "BootSourceOverrideMode": "UEFI", "BootSourceOverrideTarget": "Hdd"}}`: 400,
		`{"Boot": {"BootSourceOverrideMode": "Legacy", "BootSourceOverrideTarget": "Pxe"}}`:                                    400,
		`{"AssetTag": "x"}`: 400,
		`nonsense`:          400,
	} {
		if got := w.ask("PATCH", "/redfish/v1/Systems/storage-0", text).Code; got != want {
			t.Errorf("%s: got %d, want %d", text, got, want)
		}
	}
}

func TestALibvirtThatFails(t *testing.T) {
	w := newWorld(t)
	w.virsh.Broken = "the host has no memory"
	answer := w.ask("POST", "/redfish/v1/Systems/platform-0/Actions/ComputerSystem.Reset", `{"ResetType": "ForceOff"}`)
	if answer.Code != 500 || !strings.Contains(answer.Body.String(), "the host has no memory") || !strings.Contains(w.log.String(), "the host has no memory") {
		t.Errorf("got %d, %s, and the log says\n%s", answer.Code, answer.Body, w.log.String())
	}
}
