package install_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jwillson/nautikon/internal/cluster/clustertest"
	"github.com/jwillson/nautikon/internal/install"
	"github.com/jwillson/nautikon/internal/kube"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/steps"
)

// pair are two clusters that can look after a third one. Cluster API runs on both.
type pair struct {
	t        *testing.T
	c        install.Cluster
	from, to *clustertest.Server
}

// installed is a pair of which the first one has installed the third one. Nobody has to wait
// until the machines are there.
func installed(t *testing.T, from, to *clustertest.Server, c install.Cluster) pair {
	t.Helper()
	p := pair{t, c, from.For(t), to.For(t)}
	for _, o := range c.Objects() {
		p.from.Set("nautikon", o.(object)) //nolint:forcetypeassert // all of them are
	}
	for p.from.Installing(c.Namespace()) {
	}
	return p
}

// api lets nautikon into one of them. When nautikon has changed something there, Cluster API
// needs a while to see it. Until then, nautikon can look a few times.
func (p pair) api(s *clustertest.Server, before func(run.Cmd) (run.Cmd, error)) kube.API {
	looks := 0
	return kube.API{Kubeconfig: s.Kubeconfig, Kubectl: s.Kubectl, Folder: p.t.TempDir(), Run: func(ctx context.Context, c run.Cmd) error {
		c, stop := before(c)
		if c.Args == nil {
			return stop
		}
		if s == p.to && slices.Contains(c.Args, "apply") && !p.resting(p.from) {
			p.t.Error("somebody can still change what nautikon copies")
		}
		if s == p.to && strings.Contains(strings.Join(c.Args, " "), `"paused":null`) && !p.resting(p.to) {
			p.t.Error("it goes on before all controllers have seen what there is")
		}
		err := run.Run(ctx, c)
		if looks++; !slices.Contains(c.Args, "get") {
			looks = 0
		}
		if looks > 3 {
			s.For(p.t).Installing(p.c.Namespace())
		}
		p.check()
		return errors.Join(err, stop)
	}}
}

// resting says whether everybody has seen that the cluster is paused.
func (p pair) resting(on *clustertest.Server) bool {
	for _, o := range p.all(on) {
		for _, condition := range kube.List(o, "status", "conditions") {
			if kube.Text(condition, "type") == "Paused" && kube.Text(condition, "status") != "True" {
				return false
			}
		}
		if slices.Contains([]string{"Cluster", "MachineSet", "MachineDeployment", "KubeadmControlPlane", "KubeadmConfig", "TinkerbellCluster", "TinkerbellMachine"}, kube.Text(o, "kind")) &&
			kube.At(o, "status", "conditions") == nil {
			return false
		}
	}
	return true
}

// check looks for what must never be.
func (p pair) check() {
	p.t.Helper()
	inCharge := func(s *clustertest.Server) bool {
		all := s.List("cluster.x-k8s.io/v1beta2", "Cluster", p.c.Namespace())
		return len(all) > 0 && kube.At(all[0], "spec", "paused") != true
	}
	if inCharge(p.from) && inCharge(p.to) {
		p.t.Error("both look after it")
	}
	// Kubernetes deletes what belongs to something that isn't there.
	there := p.all(p.to)
	ids := map[string]bool{}
	for _, o := range there {
		ids[kube.Text(o, "metadata", "uid")] = true
	}
	for _, o := range there {
		for _, owner := range kube.List(o, "metadata", "ownerReferences") {
			if !ids[kube.Text(owner, "uid")] {
				p.t.Errorf("%s %s belongs to %s %s, which isn't there", kube.Text(o, "kind"), kube.Text(o, "metadata", "name"), kube.Text(owner, "kind"), kube.Text(owner, "name"))
			}
		}
	}
}

// all returns everything that Cluster API and Tinkerbell know about the cluster, apart from
// the installations.
func (p pair) all(on *clustertest.Server) (all []object) {
	for _, kind := range [][2]string{
		{"v1", "Secret"}, {"bmc.tinkerbell.org/v1alpha1", "Machine"}, {"tinkerbell.org/v1alpha1", "Hardware"},
		{"cluster.x-k8s.io/v1beta2", "Cluster"}, {"cluster.x-k8s.io/v1beta2", "Machine"}, {"cluster.x-k8s.io/v1beta2", "MachineDeployment"}, {"cluster.x-k8s.io/v1beta2", "MachineSet"},
		{"controlplane.cluster.x-k8s.io/v1beta2", "KubeadmControlPlane"}, {"bootstrap.cluster.x-k8s.io/v1beta2", "KubeadmConfig"}, {"bootstrap.cluster.x-k8s.io/v1beta2", "KubeadmConfigTemplate"},
		{"infrastructure.cluster.x-k8s.io/v1beta1", "TinkerbellCluster"}, {"infrastructure.cluster.x-k8s.io/v1beta1", "TinkerbellMachine"}, {"infrastructure.cluster.x-k8s.io/v1beta1", "TinkerbellMachineTemplate"},
	} {
		all = append(all, on.List(kind[0], kind[1], p.c.Namespace())...)
	}
	return all
}

// knows returns the same as a text, in which both clusters have to agree: with the name of an
// object where its id is, and without what its controllers find out by themselves.
func (p pair) knows(on *clustertest.Server) string {
	p.t.Helper()
	var lines, ids []string
	all := p.all(on)
	for _, o := range all {
		ids = append(ids, kube.Text(o, "metadata", "uid"), "the-id-of-"+kube.Text(o, "metadata", "name"))
		var managers []any
		for _, m := range kube.List(o, "metadata", "managedFields") {
			if kube.Text(m, "subresource") == "" {
				managers = append(managers, kube.Merge(m, object{"time": nil}))
			}
		}
		slices.SortFunc(managers, func(a, b any) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
		o = kube.Merge(o, object{"status": nil, "metadata": object{"managedFields": managers, "uid": nil, "resourceVersion": nil, "creationTimestamp": nil, "generation": nil}})
		data, err := json.Marshal(o)
		if err != nil {
			p.t.Fatal(err)
		}
		lines = append(lines, string(data))
	}
	return strings.NewReplacer(ids...).Replace(strings.Join(lines, "\n"))
}

func anything(c run.Cmd) (run.Cmd, error) { return c, nil }

func TestTheHandOver(t *testing.T) {
	t.Parallel()
	from, to := clustertest.New(t), clustertest.New(t)
	from.Installers()
	to.Installers()
	for name, changes := range map[string][]string{"three": nil, "one-and-two-workers": workers} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := example(t, changes...)
			c.Name = name
			p := installed(t, from, to, c)
			before := p.knows(p.from)
			if n := strings.Count(before, `"v1alpha1.tinkerbell.org/provisioned":"true"`); n != 3 {
				t.Fatalf("there are %d machines:\n%s", n, before)
			}
			var out strings.Builder
			if err := steps.Run(t.Context(), &out, c.HandOver(p.api(p.from, anything), p.api(p.to, anything))); err != nil {
				t.Fatal(err, out.String())
			}
			want := `missing  the pause before the hand-over: the temporary cluster still looks after the management cluster
made     the pause before the hand-over, in Xs
missing  the copy of what the temporary cluster knows: Namespace cluster-management is not there
made     the copy of what the temporary cluster knows, in Xs
missing  the hand-over to the management cluster: it is still paused
made     the hand-over to the management cluster, in Xs
`
			want = strings.NewReplacer("cluster-management", "cluster-"+name, "the management", "the "+name).Replace(want)
			if got := seconds.ReplaceAllString(out.String(), "in Xs"); got != want {
				t.Errorf("got %s", got)
			}
			if got := p.knows(p.to); got != before {
				t.Errorf("it knows\n%s\n\nand not\n%s", got, before)
			}
			if got := strings.ReplaceAll(p.knows(p.from), `"paused":true,`, ""); !strings.Contains(got, `"kind":"Cluster"`) {
				t.Errorf("the temporary cluster only knows\n%s", got)
			}
			if got := p.to.List("tinkerbell.org/v1alpha1", "Workflow", c.Namespace()); got != nil {
				t.Errorf("a machine gets installed again: %v", got)
			}

			// From then on, the cluster has a life of its own. An old copy would undo what has happened.
			p.to.Do("annotate", "--namespace="+c.Namespace(), "hardware/management-0", "new=yes")
			p.to.Do("delete", "--namespace="+c.Namespace(), "secret", "power")
			before = p.knows(p.to)
			out.Reset()
			err := steps.Run(t.Context(), &out, c.HandOver(p.api(p.from, anything), p.api(p.to, anything)))
			if want := "ok       the pause before the hand-over\nok       the copy of what the temporary cluster knows\nok       the hand-over to the " + name + " cluster\n"; err != nil || out.String() != want {
				t.Errorf("the second time: %v, %s", err, out.String())
			}
			if got := p.knows(p.to); got != before {
				t.Errorf("the second time, it changes something:\n%s\n\nand not\n%s", got, before)
			}

			// All machines can be there, and Cluster API still knows that something is wrong.
			p.to.Set("capi", object{"apiVersion": "cluster.x-k8s.io/v1beta2", "kind": "Cluster", "metadata": object{"name": name, "namespace": c.Namespace()}, "status": object{
				"conditions":         []any{object{"type": "Available", "status": "False", "reason": "Test", "message": "no control plane", "lastTransitionTime": "2027-01-01T00:00:00Z"}},
				"observedGeneration": kube.Number(p.to.List("cluster.x-k8s.io/v1beta2", "Cluster", c.Namespace())[0], "metadata", "generation"),
			}}, "status")
			if got, err := c.TakeOver(p.api(p.to, anything)).Missing(t.Context()); err != nil || got != "the "+name+" cluster is not ready: no control plane" {
				t.Errorf("got %q, %v", got, err)
			}
		})
	}
}

// Somebody can stop nautikon at any time, and the host can lose its power. Here that happens
// again and again: each run gets a little further, and then does half of something.
func TestAnInterruptedHandOver(t *testing.T) {
	t.Parallel()
	from, to := clustertest.New(t), clustertest.New(t)
	from.Installers()
	to.Installers()
	c := example(t, workers...)
	p := installed(t, from, to, c)
	before := p.knows(p.from)
	stopped := errors.New("somebody has stopped it")
	done := 0
	for runs := 0; ; runs++ {
		left := 1 + runs%2
		interrupt := func(c run.Cmd) (run.Cmd, error) {
			if slices.Contains(c.Args, "get") {
				return c, nil
			}
			if left--; left >= 0 {
				done++
				return c, nil
			}
			if c.Stdin == nil {
				return run.Cmd{}, stopped
			}
			var list object
			if err := json.NewDecoder(c.Stdin).Decode(&list); err != nil {
				t.Error(err)
			}
			items := kube.List(list, "items")
			if len(items) < 2 {
				return run.Cmd{}, stopped
			}
			list["items"] = items[:len(items)/2]
			data, err := json.Marshal(list)
			if err != nil {
				t.Error(err)
			}
			c.Stdin = bytes.NewReader(data)
			return c, stopped
		}
		var out strings.Builder
		err := steps.Run(t.Context(), &out, c.HandOver(p.api(p.from, interrupt), p.api(p.to, interrupt)))
		if err == nil {
			t.Logf("after %d runs and %d changes:\n%s", runs, done, out.String())
			break
		}
		if !errors.Is(err, stopped) || runs == 30 {
			t.Fatalf("after %d runs and %d changes: %v, %s", runs, done, err, out.String())
		}
	}
	if got := p.knows(p.to); got != before {
		t.Errorf("it knows\n%s\n\nand not\n%s", got, before)
	}
	if got := p.to.List("tinkerbell.org/v1alpha1", "Workflow", c.Namespace()); got != nil {
		t.Errorf("a machine gets installed again: %v", got)
	}
}

// What a person reads then is what the cluster says, and not the name of the first object that
// waits for its copy.
func TestNobodyAgreesToTheCopy(t *testing.T) {
	t.Parallel()
	const says = `kubectl: exit status 1
Error from server (InternalError): Internal error occurred: failed calling webhook "default.machine.cluster.x-k8s.io": no route to host`
	knows := func(items string) func(run.Cmd) error {
		return func(c run.Cmd) error { _, err := io.WriteString(c.Stdout, `{"items": [`+items+`]}`); return err }
	}
	here := knows(`{"apiVersion": "v1", "kind": "Secret", "metadata": {"name": "management-ca", "namespace": "cluster-management", "uid": "1"}}`)
	c := example(t)
	synctest.Test(t, func(t *testing.T) {
		begin := time.Now()
		from := kube.API{Run: func(_ context.Context, cmd run.Cmd) error { return here(cmd) }}
		to := kube.API{Run: func(_ context.Context, cmd run.Cmd) error {
			if slices.Contains(cmd.Args, "get") {
				return knows("")(cmd)
			}
			return &run.ExitError{Code: 1, Message: says}
		}}
		err := c.HandOver(from, to)[1].Make(t.Context())
		if err == nil || err.Error() != says {
			t.Errorf("got %v", err)
		}
		if took := time.Since(begin); took < time.Minute || took > 3*time.Minute {
			t.Errorf("it took %s", took)
		}
	})
}

func TestAHandOverThatFails(t *testing.T) {
	t.Parallel()
	from, to := clustertest.New(t), clustertest.New(t)
	from.Installers()
	to.Installers()
	for name, test := range map[string]struct {
		before func(pair)                        // the hand-over
		on     func(pair, run.Cmd) (string, int) // what somebody else says about a command on the new cluster, and how often
		says   string
		want   string
	}{
		// Cluster API would install that machine again, and with it lose what the cluster keeps.
		"too-early": {
			before: func(p pair) {
				p.from.Do("annotate", "--namespace="+p.c.Namespace(), "hardware/management-1", "v1alpha1.tinkerbell.org/provisioned-")
			},
			want: "the hand-over to the too-early cluster: Cluster API would install management-1 again, because nobody has noted that it is installed. HOW TO START OVER",
		},
		"never-the-same": {
			on: func(p pair, c run.Cmd) (string, int) {
				if slices.Contains(c.Args, "get") && len(p.to.List("tinkerbell.org/v1alpha1", "Hardware", p.c.Namespace())) > 0 {
					p.to.Do("annotate", "--overwrite", "--namespace="+p.c.Namespace(), "hardware/management-1", "somebody=else")
				}
				return "", 0
			},
			want: "the copy of what the temporary cluster knows: Hardware management-1 does not get the same on the never-the-same cluster",
		},
		"of-somebody-else": {
			before: func(p pair) {
				p.from.Set("somebody", object{"apiVersion": "v1", "kind": "Secret", "metadata": object{"name": "new", "namespace": p.c.Namespace(), "ownerReferences": []any{
					object{"apiVersion": "v1", "kind": "ConfigMap", "name": "gone", "uid": "123"},
				}}})
			},
			want: "the copy of what the temporary cluster knows: Secret new belongs to something that nautikon doesn't know",
		},
		// At the same moment, a controller says something about an object.
		"a-conflict": {
			on: func(_ pair, c run.Cmd) (string, int) {
				if slices.Contains(c.Args, "replace") {
					return "Operation cannot be fulfilled: the object has been modified", 3
				}
				return "", 0
			},
		},
		// A controller can see an object sooner than the cluster to which it belongs.
		"overlooked": {
			before: func(p pair) { p.to.Overlooks = map[string]string{"TinkerbellCluster": ""} },
			says:   "again    the copy of what the temporary cluster knows: the controller of TinkerbellCluster overlooked didn't know that the cluster is paused\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := example(t)
			c.Name, c.StartOver = name, "HOW TO START OVER"
			p := installed(t, from, to, c)
			if test.before != nil {
				test.before(p)
			}
			refused := 0
			somebody := func(c run.Cmd) (run.Cmd, error) {
				if test.on == nil {
					return c, nil
				}
				if says, times := test.on(p, c); refused < times {
					refused++
					return run.Cmd{}, &run.ExitError{Code: 1, Message: says}
				}
				return c, nil
			}
			var out strings.Builder
			err := steps.Run(t.Context(), &out, c.HandOver(p.api(p.from, anything), p.api(p.to, somebody)))
			if test.want == "" && err != nil || test.want != "" && (err == nil || err.Error() != test.want) {
				t.Errorf("got %v, %s", err, out.String())
			}
			if n := strings.Count(out.String(), "again "); !strings.Contains(out.String(), test.says) || (n == 1) != (test.says != "") {
				t.Errorf("it says %s", out.String())
			}
			if all := p.to.List("cluster.x-k8s.io/v1beta2", "Cluster", c.Namespace()); err != nil && len(all) > 0 && kube.At(all[0], "spec", "paused") != true {
				t.Error("it goes on all the same")
			}
		})
	}
}
