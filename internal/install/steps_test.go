package install_test

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/cluster/clustertest"
	"github.com/jwillson/nautikon/internal/kube"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/site"
	"github.com/jwillson/nautikon/internal/steps"
)

type object = map[string]any

// newCluster starts the API server of a cluster that can install others. Nobody does it: a
// test says what happens.
func newCluster(t *testing.T) (*clustertest.Server, kube.API) {
	t.Helper()
	s := clustertest.New(t)
	s.Installers()
	return s, kube.API{Kubeconfig: s.Kubeconfig, Kubectl: s.Kubectl, Folder: t.TempDir(), Run: run.Run}
}

func TestTheDescription(t *testing.T) {
	t.Parallel()
	server, api := newCluster(t)
	var asked []string
	full := "management-2"
	empty := func(_ context.Context, m site.Machine) error {
		asked = append(asked, m.Name)
		if m.Name == full {
			return errors.New(m.Name + " has something on its disk")
		}
		return nil
	}
	describe := func(changes ...string) (string, error) {
		t.Helper()
		asked = nil
		c := example(t, changes...)
		c.StartOver = "HOW TO START OVER"
		var out strings.Builder
		err := steps.Run(t.Context(), &out, []steps.Step{c.Describe(api, empty)})
		return out.String(), err
	}
	const name = "the description of the management cluster"

	// Whatever is on the disk of a machine is gone once Cluster API knows it.
	if got, err := describe(); err == nil || !strings.HasSuffix(err.Error(), "management-2 has something on its disk") {
		t.Errorf("got %s, %v", got, err)
	}
	if got := server.Do("get", "namespaces", "cluster-management", "--ignore-not-found"); got != "" {
		t.Errorf("there is something after all: %s", got)
	}

	full = ""
	got, err := describe()
	if err != nil || !strings.HasPrefix(got, "missing  "+name+": it is not there\nmade     "+name) || !slices.Equal(asked, []string{"management-0", "management-1", "management-2"}) {
		t.Errorf("got %s, %v, and looked at %v", got, err, asked)
	}
	if got, err := describe(); err != nil || got != "ok       "+name+"\n" || asked != nil {
		t.Errorf("the second time: %s, %v, and looked at %v", got, err, asked)
	}

	// Somebody has stopped nautikon in the middle. By now, the other machines can have a system,
	// or get one at this moment.
	allow := `--patch=[{"op": "replace", "path": "/spec/interfaces/0/netboot/allowPXE", "value": true}]`
	server.Do("patch", "hardware/management-0", "--namespace=cluster-management", "--type=json", allow)
	server.Do("delete", "--namespace=cluster-management", "hardware/management-1", "clusters.cluster.x-k8s.io/management")
	got, err = describe()
	if err != nil || !strings.HasPrefix(got, "missing  "+name+": Hardware management-1 is not there\nmade  ") || !slices.Equal(asked, []string{"management-1"}) {
		t.Errorf("after half of it: %s, %v, and looked at %v", got, err, asked)
	}
	if got := server.Do("get", "hardware/management-0", "--namespace=cluster-management", "--output=jsonpath={.spec.interfaces[0].netboot.allowPXE}"); got != "true" {
		t.Errorf("a machine can no longer get its system: %s", got)
	}

	// Cluster API can't change a cluster that has no machine to spare.
	before := server.Do("get", "hardware/management-1", "--namespace=cluster-management", "--output=yaml")
	got, err = describe("address: 192.0.2.42,", "address: 192.0.2.48,")
	if err == nil || !strings.Contains(err.Error(), "Hardware management-1") || !strings.HasSuffix(err.Error(), "HOW TO START OVER") || got != "" {
		t.Errorf("with another site file: %s, %v", got, err)
	}
	if after := server.Do("get", "hardware/management-1", "--namespace=cluster-management", "--output=yaml"); after != before {
		t.Errorf("it has changed something:\n%s", after)
	}
}

// reports are what controllers say about the cluster that they install.
type reports struct {
	*clustertest.Server
	t *testing.T
}

func condition(kind, status, message string) object {
	return object{"type": kind, "status": status, "reason": "Test", "message": message, "lastTransitionTime": "2027-01-01T00:00:00Z"}
}

// report makes an object if it isn't there, and sets its status.
func (r reports) report(apiVersion, kind, name string, spec, status object) {
	r.t.Helper()
	o := object{"apiVersion": apiVersion, "kind": kind, "metadata": object{"name": name, "namespace": "cluster-management"}}
	r.Apply("controller", kube.Merge(o, object{"spec": spec}))
	r.Reports(kube.Merge(o, object{"status": status}))
}

// machine is what Cluster API says about one of its machines.
func (r reports) machine(name, node, ready, message string) {
	r.t.Helper()
	status := object{"observedGeneration": 1, "conditions": []any{condition("Ready", ready, message)}}
	if node != "" {
		status["nodeRef"] = object{"name": node}
	}
	r.report("cluster.x-k8s.io/v1beta2", "Machine", name, object{
		"clusterName": "management", "version": "v1.38.0",
		"bootstrap":         object{"dataSecretName": name},
		"infrastructureRef": object{"apiGroup": "infrastructure.cluster.x-k8s.io", "kind": "TinkerbellMachine", "name": name},
	}, status)
}

// workflow is what Tinkerbell says about the installation of a machine.
func (r reports) workflow(name, machine, state string, more object) {
	r.t.Helper()
	r.report("tinkerbell.org/v1alpha1", "Workflow", name, object{"hardwareRef": machine, "templateRef": name}, kube.Merge(object{"state": state}, more))
}

func TestFollowingTheInstallation(t *testing.T) {
	t.Parallel()
	server, temporary := newCluster(t)
	r := reports{server, t}
	r.Do("create", "namespace", "cluster-management")
	answers := false
	own := kube.API{Run: func(_ context.Context, c run.Cmd) error {
		if !slices.Contains(c.Args, "--raw=/readyz") {
			t.Errorf("it asks for %q", c.Args)
		}
		if !answers {
			return &run.ExitError{Code: 1, Message: "no route to host"}
		}
		return nil
	}}
	c := example(t)
	c.Consoles = "/var/lib/nautikon/machines"
	step := c.Answers(temporary, own)
	look := func(want string) {
		t.Helper()
		if got, err := step.Missing(t.Context()); err != nil || got != want {
			t.Errorf("got %q, %v\nwant %q", got, err, want)
		}
	}

	look("it doesn't answer yet: Cluster API has no machine for it")
	r.machine("management-control-plane-a", "", "False", "* InfrastructureReady: no hardware available")
	look("it doesn't answer yet: * InfrastructureReady: no hardware available")
	r.workflow("management-control-plane-a", "management-0", "PREPARING", nil)
	look("it doesn't answer yet: management-0 is being switched on")
	r.workflow("management-control-plane-a", "management-0", "PENDING", nil)
	look("it doesn't answer yet: management-0 has not asked for its system. What it says is in /var/lib/nautikon/machines/management-0/console.log")
	r.workflow("management-control-plane-a", "management-0", "RUNNING", nil)
	look("it doesn't answer yet: management-0 gets its system")
	r.workflow("management-control-plane-a", "management-0", "POST", nil)
	look("it doesn't answer yet: management-0 has its system, and is being switched off and on")
	r.workflow("management-control-plane-a", "management-0", "SUCCESS", nil)
	look("it doesn't answer yet: management-0 has its system, and sets itself up. What it says is in /var/lib/nautikon/machines/management-0/console.log")
	answers = true
	look("")
	answers = false

	// A failure is often over by the next time, and Cluster API makes a new workflow for an old
	// one that is gone. But nobody waits for that without end.
	again := func(want string) {
		t.Helper()
		look(want)
		if got, err := step.Again(t.Context()); err != nil || got != want {
			t.Errorf("got %q, %v\nwant %q", got, err, want)
		}
		if got := r.Do("get", "workflows", "--all-namespaces", "--ignore-not-found"); got != "" {
			t.Errorf("the workflow is still there: %s", got)
		}
	}
	gaveUp := func(want string) {
		t.Helper()
		look(want)
		if _, err := step.Again(t.Context()); err == nil || err.Error() != want {
			t.Errorf("got %v\nwant %q", err, want)
		}
	}
	const first, second = "management-control-plane-a", "management-control-plane-b"
	failed := object{"tasks": []any{object{
		"id": "1", "name": "install", "agentID": "52:54:00:00:00:00",
		"actions": []any{object{"id": "1", "name": "install", "image": "alpine", "timeout": 1800, "state": "FAILED", "message": "exit code 1"}},
	}}}
	if got, err := step.Again(t.Context()); err != nil || got != "" {
		t.Errorf("nothing has failed yet: %q, %v", got, err)
	}
	r.workflow(first, "management-0", "FAILED", failed)
	again("Tinkerbell could not install management-0: exit code 1")
	look("it doesn't answer yet: * InfrastructureReady: no hardware available")
	r.workflow(second, "management-1", "FAILED", failed) // that is another machine
	again("Tinkerbell could not install management-1: exit code 1")
	r.workflow(first, "management-0", "TIMEOUT", nil)
	const tooLong = "Tinkerbell could not install management-0: it took too long. What it says is in /var/lib/nautikon/machines/management-0/console.log"
	gaveUp(tooLong)
	// The next run tries it again.
	step = c.Answers(temporary, own)
	again(tooLong)

	// A machine is quickly switched off and on, so that may fail more often. Sometimes Tinkerbell
	// loses track of its own jobs.
	noJob := object{"conditions": []any{object{"type": "BootJobFailed", "status": "True", "reason": "Error", "message": "job failed"}}}
	job := func(message string) {
		t.Helper()
		r.report("bmc.tinkerbell.org/v1alpha1", "Job", "customboot-preparing-"+first,
			object{"machineRef": object{"name": "management-0", "namespace": "cluster-management"}, "tasks": []any{object{"powerAction": "off"}}},
			object{"conditions": []any{object{"type": "Running", "status": "True"}, object{"type": "Failed", "status": "True", "message": message}}})
	}
	job("task 1 already exists")
	for range 3 {
		r.workflow(first, "management-0", "FAILED", noJob)
		again("Tinkerbell could not install management-0: job failed: task 1 already exists")
	}
	// The power control can also have refused something. Then only the task says what.
	job("task 0 failed")
	r.report("bmc.tinkerbell.org/v1alpha1", "Task", "customboot-preparing-"+first+"-task-0",
		object{"task": object{"powerAction": "off"}, "connection": object{"host": "192.0.2.2", "insecureTLS": false}},
		object{"conditions": []any{object{"type": "Failed", "status": "True", "message": "failed to perform PowerAction: 401"}}})
	r.workflow(first, "management-0", "FAILED", noJob)
	again("Tinkerbell could not install management-0: job failed: failed to perform PowerAction: 401")
	r.workflow(first, "management-0", "FAILED", noJob)
	gaveUp("Tinkerbell could not install management-0: job failed: failed to perform PowerAction: 401")
}

func TestTheWholeCluster(t *testing.T) {
	t.Parallel()
	server, temporary := newCluster(t)
	r := reports{server, t}
	c := example(t)
	r.Apply("nautikon", c.Objects()...)
	step := c.Complete(temporary)
	look := func(want string) {
		t.Helper()
		if got, err := step.Missing(t.Context()); err != nil || got != want {
			t.Errorf("got %q, %v\nwant %q", got, err, want)
		}
	}
	look("management-0 is not there: Cluster API has no machine for it")
	for i, name := range []string{"a", "b", "c"} {
		machine := c.Machines[i].Name
		if i > 0 {
			look(machine + " is not there: Cluster API has no machine for it")
		}
		r.machine("management-control-plane-"+name, "", "False", "* NodeHealthy: waiting")
		look(machine + " is not there: * NodeHealthy: waiting")
		r.workflow("management-control-plane-"+name, machine, "SUCCESS", nil)
		look(machine + " is not there: " + machine + " has its system, and sets itself up. What it says is in " + machine + "/console.log")
		r.machine("management-control-plane-"+name, machine, "False", "* NodeHealthy: no network")
		look(machine + " is not ready: * NodeHealthy: no network")
		r.machine("management-control-plane-"+name, machine, "True", "")
	}
	for _, m := range c.Machines {
		look(m.Name + " isn't noted as installed yet")
		r.Do("annotate", "hardware/"+m.Name, "--namespace=cluster-management", "v1alpha1.tinkerbell.org/provisioned=true")
	}
	look("")

	// The next start of such a machine would be another installation.
	r.Do("patch", "hardware/management-1", "--namespace=cluster-management", "--type=json", `--patch=[{"op": "replace", "path": "/spec/interfaces/0/netboot/allowPXE", "value": true}]`)
	look("management-1 may still start from the network")
	r.workflow("management-control-plane-b", "management-1", "POST", nil)
	look("management-1 has its system, and is being switched off and on")
	r.workflow("management-control-plane-b", "management-1", "FAILED", nil)
	const why = "Tinkerbell could not install management-1: it doesn't say why. What it says is in management-1/console.log"
	look(why)
	if got, err := step.Again(t.Context()); err != nil || got != why {
		t.Errorf("got %q, %v", got, err)
	}
	if got := r.Do("get", "workflows", "--namespace=cluster-management", "--output=name"); strings.Count(got, "\n") != 1 || strings.Contains(got, "plane-b") {
		t.Errorf("there are %s", got)
	}
}

// Later, the cluster looks after itself, and somebody can have turned some of its machines off.
func TestSomeMachinesAreOff(t *testing.T) {
	t.Parallel()
	server, own := newCluster(t)
	r := reports{server, t}
	c := example(t)
	r.Apply("nautikon", c.Objects()...)
	off := []string{"management-1", "management-2"}
	step := c.On(own, func(_ context.Context, machines []site.Machine) (string, error) {
		for _, m := range machines {
			if slices.Contains(off, m.Name) {
				return m.Name, nil
			}
		}
		return "", nil
	}, func(_ context.Context, machines []site.Machine) error {
		off = slices.DeleteFunc(off, func(name string) bool {
			return slices.ContainsFunc(machines, func(m site.Machine) bool { return m.Name == name })
		})
		return nil
	})
	goes := func(want string) {
		t.Helper()
		var out strings.Builder
		if err := steps.Run(t.Context(), &out, []steps.Step{step}); err != nil || seconds.ReplaceAllString(out.String(), "") != want {
			t.Errorf("got %s, %v\nwant %s", out.String(), err, want)
		}
	}
	const name = "the start of the machines of the management cluster"
	// Only Tinkerbell knows when to turn one on that it installs.
	r.workflow("management-control-plane-b", "management-1", "PENDING", nil)
	goes("missing  " + name + ": management-2 is off\nmade     " + name + ", \n")
	if !slices.Equal(off, []string{"management-1"}) {
		t.Errorf("there are off: %q", off)
	}
	goes("ok       " + name + "\n")
	r.workflow("management-control-plane-b", "management-1", "SUCCESS", nil)
	goes("missing  " + name + ": management-1 is off\nmade     " + name + ", \n")
}

var seconds = regexp.MustCompile(`in \d+s`)

// All steps together, with somebody who does what Cluster API and Tinkerbell do.
func TestAnInstallation(t *testing.T) {
	t.Parallel()
	server, api := newCluster(t)
	c := example(t, workers...)
	react := func(ctx context.Context, cmd run.Cmd) error {
		err := run.Run(ctx, cmd)
		server.Installing(c.Namespace())
		return err
	}
	api.Run = react
	own := kube.API{Run: func(context.Context, run.Cmd) error {
		for _, w := range server.List("tinkerbell.org/v1alpha1", "Workflow", c.Namespace()) {
			if kube.Text(w, "status", "state") == "SUCCESS" {
				return nil
			}
		}
		return &run.ExitError{Code: 1, Message: "no route to host"}
	}}
	// Every now and then, Tinkerbell fails.
	server.Stumbles = map[string]int{"management-0": 2, "management-2": 1}
	var out strings.Builder
	empty := func(context.Context, site.Machine) error { return nil }
	if err := steps.Run(t.Context(), &out, []steps.Step{c.Describe(api, empty), c.Answers(api, own), c.Complete(api)}); err != nil {
		t.Fatal(err, out.String())
	}
	for _, line := range []string{"again    the API of the management cluster: Tinkerbell could not install management-0: ", "again    the machines of the management cluster: Tinkerbell could not install management-2: "} {
		if !strings.Contains(out.String(), line) {
			t.Errorf("it doesn't say %q:\n%s", line, out.String())
		}
	}
	if got := len(server.List("tinkerbell.org/v1alpha1", "Workflow", c.Namespace())); got != len(c.Machines) {
		t.Errorf("Tinkerbell has installed %d machines:\n%s", got, out.String())
	}
}

// The management cluster has looked after itself since the hand-over, and then the host has
// started again, or something has gone wrong.
func TestAClusterThatIsThereAlready(t *testing.T) {
	t.Parallel()
	server, api := newCluster(t)
	c := example(t)
	c.StartOver, c.Consoles = "HOW TO START OVER", "/machines"
	off, turnedOn := true, 0
	real := api.Run
	api.Run = func(ctx context.Context, cmd run.Cmd) error {
		if off {
			return &run.ExitError{Code: 1, Message: "no route to host"}
		}
		return real(ctx, cmd)
	}
	turnOn := func(_ context.Context, machines []site.Machine) error {
		off = false
		turnedOn += len(machines)
		return nil
	}
	again := func() (string, error) {
		var out strings.Builder
		err := steps.Run(t.Context(), &out, []steps.Step{c.Returns(api, turnOn)})
		return out.String(), err
	}
	inCharge := func(want bool) {
		t.Helper()
		if got, err := c.InCharge(t.Context(), api); err != nil || got != want {
			t.Errorf("it looks after itself: %v, %v", got, err)
		}
	}
	inCharge(false)

	// Nobody has ever told it anything about itself, and whoever could have is gone.
	got, err := again()
	if err == nil || !strings.Contains(err.Error(), "Cluster API doesn't know the management cluster there") || !strings.HasSuffix(err.Error(), "HOW TO START OVER") {
		t.Errorf("got %s, %v", got, err)
	}
	inCharge(false)

	server.Apply("nautikon", c.Objects()...)
	server.Do("patch", "cluster.cluster.x-k8s.io/management", "--namespace=cluster-management", "--type=merge", `--patch={"spec":{"paused":true}}`)
	got, err = again()
	if err == nil || !strings.Contains(err.Error(), "Cluster API is paused there") || !strings.HasSuffix(err.Error(), `kubectl patch cluster.cluster.x-k8s.io management --namespace=cluster-management --type=merge --patch='{"spec":{"paused":null}}'`) {
		t.Errorf("got %s, %v", got, err)
	}
	inCharge(false)

	server.Do("patch", "cluster.cluster.x-k8s.io/management", "--namespace=cluster-management", "--type=merge", `--patch={"spec":{"paused":null}}`)
	turnedOn = 0
	if got, err = again(); err != nil || got != "ok       the API of the management cluster\n" || turnedOn != 0 {
		t.Errorf("got %s, %v, and it turned %d machines on", got, err, turnedOn)
	}
	inCharge(true)

	// Somebody has changed the site file, and nautikon can't do that to a cluster yet.
	all := c.Machines
	c.Machines = append(slices.Clone(all), site.Machine{Name: "management-3"})
	if got, err = again(); err == nil || !strings.Contains(err.Error(), "management-3 is in the site file, but not in the management cluster") {
		t.Errorf("got %s, %v", got, err)
	}
	c.Machines = all[:2]
	if got, err = again(); err == nil || !strings.Contains(err.Error(), "management-2 is in the management cluster, but not in the site file") {
		t.Errorf("got %s, %v", got, err)
	}
	c.Machines = all
	off = true
	if got, err = again(); err != nil || !strings.HasPrefix(got, "missing  the API of the management cluster: no route to host\nmade  ") || turnedOn != 3 {
		t.Errorf("got %s, %v, and it turned %d machines on", got, err, turnedOn)
	}
	if help := c.Returns(api, turnOn).Help; !strings.Contains(help, "/machines") || !strings.HasSuffix(help, "HOW TO START OVER") {
		t.Errorf("got %q", help)
	}
}
