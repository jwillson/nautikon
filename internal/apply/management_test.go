package apply

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/cluster/clustertest"
	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/image"
	"github.com/jwillson/nautikon/internal/repository"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/steps"
)

// The wrong choice would install a cluster again that is in use, or wait for one that nobody
// installs.
func TestHowTheManagementClusterComes(t *testing.T) {
	const (
		installs = `the temporary cluster
the description of the management cluster
the API of the management cluster
the machines of the management cluster
the pause before the hand-over
the copy of what the temporary cluster knows
the hand-over to the management cluster
the end of the temporary cluster
`
		itsOwn = "the API of the management cluster\nthe start of the machines of the management cluster\nthe machines of the management cluster\n"
		end    = "the end of the temporary cluster\n"
	)
	none, paused, inCharge := `{"items": []}`, management(true), management(false)
	for name, test := range map[string]struct {
		temporary bool   // is there
		disk      int    // how much of one nobody can read any more, in bytes
		knows     string // what the management cluster says about itself. Empty if it doesn't answer
		want      string
	}{
		"nothing is there":                {want: installs},
		"it has begun":                    {temporary: true, disk: 1 << 20, want: installs},
		"it stopped before the hand-over": {temporary: true, disk: 1 << 20, knows: none, want: installs},
		"it stopped in the hand-over":     {temporary: true, disk: 1 << 20, knows: paused, want: installs},
		"only the end is missing":         {temporary: true, disk: 1 << 20, knows: inCharge, want: itsOwn + end},
		"it is there":                     {disk: 1 << 20, knows: inCharge, want: itsOwn},
		"it is off":                       {disk: 1 << 20, want: itsOwn},
		"somebody else has paused it":     {disk: 1 << 20, knows: paused, want: itsOwn},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newManaged(t)
			w.knows = test.knows
			if test.temporary {
				w.file("temporary/cluster.yaml", 1)
			}
			if test.disk > 0 {
				w.file("machines/management-1/system.qcow2", test.disk)
			}
			all := w.steps()
			got := ""
			for _, s := range all {
				got += s.Name + "\n"
			}
			if got != test.want {
				t.Errorf("got\n%s\nwant\n%s", got, test.want)
			}
			// Before its last machine, the cluster gets its services, which are in the site's repository.
			if i := slices.IndexFunc(all, func(s steps.Step) bool { return s.Name == "the machines of the management cluster" }); all[i-1].Then == nil {
				t.Error("the management cluster gets no services")
			}
		})
	}
}

// management is what a cluster that has been installed says about itself.
func management(paused bool) string {
	type object = map[string]any
	all := []any{object{"kind": "Cluster", "metadata": object{"name": "management"}, "spec": object{"paused": paused}}}
	for _, name := range []string{"management-0", "management-1", "management-2"} {
		all = append(all,
			object{"kind": "Hardware", "metadata": object{"name": name, "annotations": object{"v1alpha1.tinkerbell.org/provisioned": "true"}}},
			object{"apiVersion": "cluster.x-k8s.io/v1beta2", "kind": "Machine", "metadata": object{"name": name}, "status": object{"nodeRef": object{"name": name}, "conditions": []any{object{"type": "Ready", "status": "True"}}}})
	}
	text, err := json.Marshal(object{"items": all})
	if err != nil {
		panic(err)
	}
	return string(text)
}

// managed is a host with what belongs to the management cluster.
type managed struct {
	*hosttest.World
	t          *testing.T
	secrets    string
	repository string // a folder with what the site's repository has, if that matters
	knows      string // the same as in the test above
	calls      []run.Cmd
}

func newManaged(t *testing.T) *managed {
	t.Helper()
	w := &managed{World: hosttest.New(t), t: t, secrets: filepath.Join(t.TempDir(), "secrets")}
	if _, err := secrets.Make(t.Context(), w.secrets, w.Site); err != nil {
		t.Fatal(err)
	}
	return w
}

// file makes one for which only its size matters.
func (w *managed) file(name string, size int) {
	w.t.Helper()
	path := filepath.Join(w.Site.Host.Images, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, make([]byte, size), 0o600)); err != nil {
		w.t.Fatal(err)
	}
}

// steps returns what nautikon does about the cluster, once there is an image.
func (w *managed) steps() []steps.Step {
	w.t.Helper()
	system := w.System()
	others := system.Run
	system.Run = func(ctx context.Context, c run.Cmd) error {
		if !strings.HasSuffix(c.Args[0], ".kubectl") {
			return others(ctx, c)
		}
		if slices.Contains(c.Args, "kustomize") { // this asks no cluster
			c.Args[0] = hosttest.Program(w.t, host.Kubectl)
			return others(ctx, c)
		}
		w.Before()
		w.calls = append(w.calls, c)
		if w.knows == "" {
			return &run.ExitError{Code: 1, Message: "no route to host"}
		}
		_, err := io.WriteString(c.Stdout, w.knows)
		return err
	}
	h, _ := host.Examine(w.t.Context(), system, w.Site)
	s := Site{Site: w.Site, Host: h, Secrets: w.secrets, Folder: w.t.TempDir()}
	c, err := s.management()
	if err != nil {
		w.t.Fatal(err)
	}
	all, err := s.build(w.t.Context(), copied{files: w.repository}, image.Image{Disk: "/images/node.qcow2"}, c)
	if err != nil {
		w.t.Fatal(err)
	}
	return all
}

// If an installation gets no further, a person reads how to start over. Once the cluster looks
// after itself, a service that fails is no reason to remove it.
func TestTheInstallationGetsNoFurther(t *testing.T) {
	for name, test := range map[string]struct {
		inUse bool
		steps []string // which bring services
	}{
		"while it is installed": {steps: []string{"the temporary cluster", "the API of the management cluster"}},
		"later":                 {inUse: true, steps: []string{"the start of the machines of the management cluster"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newManaged(t)
			if test.inUse {
				w.file("machines/management-0/system.qcow2", 1<<20)
				w.knows = management(false)
			}
			files, err := secrets.Read(w.secrets, w.Site.Name)
			if err != nil {
				t.Fatal(err)
			}
			w.repository = filepath.Join(t.TempDir(), "repository")
			if _, err := repository.Write(w.Site, clustertest.SmallRelease(t), files, w.repository); err != nil {
				t.Fatal(err)
			}
			all := w.steps()
			for _, name := range test.steps {
				i := slices.IndexFunc(all, func(s steps.Step) bool { return s.Name == name })
				if i < 0 {
					t.Fatalf("there is no %s", name)
				}
				if name == "the temporary cluster" && !strings.Contains(all[i].Help, "koptes destroy") {
					t.Errorf("if it never comes, it says %q", all[i].Help)
				}
				services, err := all[i].Then(t.Context())
				if err != nil || len(services) < 4 {
					t.Fatalf("it gets %v, %v", services, err)
				}
				if last := all[len(all)-1]; test.inUse && (strings.Contains(last.Help, "undefine") || !strings.Contains(last.Help, "/machines/<name>/console.log")) {
					t.Errorf("if %s never come back, it says %q", last.Name, last.Help)
				}
				for _, s := range services {
					if says := strings.Contains(s.Help, "undefine --nvram $m") && strings.Contains(s.Help, "koptes destroy"); says == test.inUse || test.inUse && s.Help != "" {
						t.Errorf("if %s never comes, it says %q", s.Name, s.Help)
					}
				}
			}
		})
	}
}

// Somebody has turned the whole cluster off, or a part of it.
func TestTheManagementClusterIsOff(t *testing.T) {
	t.Parallel()
	w := newManaged(t)
	w.file("machines/management-0/system.qcow2", 1<<20)
	for _, name := range []string{"management-0", "management-1", "platform-0"} {
		definition := filepath.Join(t.TempDir(), "machine.xml")
		if err := os.WriteFile(definition, []byte("<domain type='test'><name>"+name+"</name><memory>1024</memory><os><type>hvm</type></os><devices><disk type='file' device='disk'>"+
			"<source file='"+w.Site.Host.Images+"/machines/"+name+"/system.qcow2'/><target dev='vda' bus='virtio'/></disk></devices></domain>"), 0o600); err != nil {
			t.Fatal(err)
		}
		w.Virsh.Ask(t, "define", definition)
	}
	running := func() []string {
		all := strings.Fields(w.Virsh.Ask(t, "list", "--name"))
		slices.Sort(all)
		return all
	}
	w.Before = func() {
		if w.knows == "" && len(running()) == 2 {
			w.knows = management(false)
		}
	}
	all := w.steps()
	goes := func(want string) {
		t.Helper()
		var services []string
		for i := range all {
			if all[i].Then != nil {
				// What the repository has isn't the question here. But its services aren't ready before
				// they run on every machine.
				all[i].Then = func(context.Context) ([]steps.Step, error) { services = running(); return nil, nil }
			}
		}
		var out strings.Builder
		if err := steps.Run(t.Context(), &out, all); err != nil || !strings.HasPrefix(out.String(), want) {
			t.Errorf("got %s, %v\nwant %s", out.String(), err, want)
		}
		if want := []string{"management-0", "management-1"}; !slices.Equal(services, want) || !slices.Equal(running(), want) {
			t.Errorf("there are on: %q, and when the services came %q", running(), services)
		}
	}
	goes("missing  the API of the management cluster: no route to host\nmade ")
	w.Virsh.Ask(t, "destroy", "management-1")
	goes("ok       the API of the management cluster\nmissing  the start of the machines of the management cluster: management-1 is off\nmade ")
	if help := all[0].Help; !strings.Contains(help, w.Site.Host.Images+"/machines/<name>/console.log") || !strings.Contains(help, "undefine --nvram $m") || strings.Contains(help, "koptes") {
		t.Errorf("it says %s", help)
	}
}

// nautikon gets into the cluster with what is in the folder of secrets. Nobody has to keep a
// file that the cluster has made.
func TestTheWayIn(t *testing.T) {
	t.Parallel()
	w := newManaged(t)
	w.file("machines/management-0/system.qcow2", 1<<20)
	w.knows = management(false)
	if missing, err := w.steps()[0].Missing(t.Context()); missing != "" || err != nil {
		t.Fatalf("got %q, %v", missing, err)
	}
	file, ok := strings.CutPrefix(w.calls[0].Args[1], "--kubeconfig=")
	if !ok {
		t.Fatalf("kubectl gets %q", w.calls[0].Args)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(file)
	if err != nil || info.Mode().Perm() != 0o600 || !strings.Contains(string(text), "server: https://192.0.2.44:6443\n") {
		t.Errorf("got %v, %v, %s", info.Mode(), err, text)
	}
}
