package install

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jwillson/nautikon/internal/kube"
	"github.com/jwillson/nautikon/internal/site"
	"github.com/jwillson/nautikon/internal/steps"
)

func (c Cluster) called() string { return "the " + c.Name + " cluster" }

// Describe is the step that tells Cluster API and Tinkerbell on another cluster all about this
// one. They begin at once, and then nothing that was on a machine's disk is left. So empty looks
// at a machine first, and returns an error if there is something.
func (c Cluster) Describe(on kube.API, empty func(context.Context, site.Machine) error) steps.Step {
	wanted := c.Objects()
	look := func(ctx context.Context) (missing []any, silent string, err error) {
		there, silent, err := on.Objects(ctx, c.Namespace(), kinds(wanted))
		if err != nil || silent != "" {
			return nil, silent, err
		}
		for _, o := range wanted {
			found := like(there, o)
			if found == nil {
				missing = append(missing, o)
				continue
			}
			if kube.Text(found, "metadata", "annotations", Checksum) != kube.Text(o, "metadata", "annotations", Checksum) {
				return nil, "", fmt.Errorf("%s has changed since the installation began, by the site file, the image or nautikon itself. "+
					"Cluster API can't change a cluster that is being installed. Undo the change, or start over. %s", what(o), c.StartOver)
			}
		}
		return missing, "", nil
	}
	return steps.Step{
		Name: "the description of " + c.called(),
		Missing: func(ctx context.Context) (string, error) {
			missing, silent, err := look(ctx)
			switch {
			case err != nil || silent != "" || missing == nil:
				return silent, err
			case len(missing) == len(wanted):
				return "it is not there", nil
			}
			return what(missing[0]) + " is not there", nil
		},
		Make: func(ctx context.Context) error {
			missing, silent, err := look(ctx)
			if err != nil {
				return err
			}
			if silent != "" {
				return errors.New(silent)
			}
			for _, m := range c.Machines {
				if kube.Find(missing, "Hardware", m.Name) == nil {
					continue // it can have its system already
				}
				if err := empty(ctx, m); err != nil {
					return err
				}
			}
			return on.Apply(ctx, "nautikon", list(missing))
		},
	}
}

// kinds names the kinds of objects for kubectl.
func kinds(objects []any) string {
	var all []string
	for _, o := range objects {
		group, version, found := strings.Cut(kube.Text(o, "apiVersion"), "/")
		if !found {
			group, version = "", group
		}
		if kind := kube.Text(o, "kind") + "." + version + "." + group; !slices.Contains(all, kind) {
			all = append(all, kind)
		}
	}
	return strings.Join(all, ",")
}

// like returns the object with the same kind and name as another one, or nil.
func like(objects []any, o any) any {
	i := slices.IndexFunc(objects, func(there any) bool { return id(there) == id(o) })
	if i < 0 {
		return nil
	}
	return objects[i]
}

func id(o any) [3]string {
	return [3]string{kube.Text(o, "apiVersion"), kube.Text(o, "kind"), kube.Text(o, "metadata", "name")}
}

func what(o any) string { return kube.Text(o, "kind") + " " + kube.Text(o, "metadata", "name") }

// list returns objects as kubectl reads them.
func list(objects []any) *bytes.Reader {
	data, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "List", "items": objects})
	if err != nil {
		panic(err) // they come from JSON or YAML
	}
	return bytes.NewReader(data)
}

// Answers is the step that waits for the first machine of the cluster, whose API then answers.
func (c Cluster) Answers(on, own kube.API) steps.Step {
	return c.follow("the API of "+c.called(), on, nil, time.Hour, func(ctx context.Context, there []any) (string, error) {
		if own.Do(ctx, nil, nil, "get", "--raw=/readyz") == nil {
			return "", nil
		}
		return "it doesn't answer yet: " + c.installs(there, ""), ctx.Err()
	})
}

// Returns is the step that waits for the API of a cluster that looks after itself already. If
// nobody answers there, its machines can be off.
func (c Cluster) Returns(own kube.API, turnOn func(context.Context, []site.Machine) error) steps.Step {
	return steps.Step{
		Name: "the API of " + c.called(),
		Missing: func(ctx context.Context) (string, error) {
			there, silent, err := own.Objects(ctx, c.Namespace(), itself)
			if err != nil || silent != "" {
				return silent, err
			}
			switch cluster := kube.Find(there, "Cluster", c.Name); {
			case cluster == nil:
				return "", fmt.Errorf("it answers, but Cluster API doesn't know %s there. So the hand-over has never come to its end, and the temporary cluster is gone. %s", c.called(), c.StartOver)
			case paused(cluster):
				return "", fmt.Errorf("it answers, but Cluster API is paused there, and looks after nothing. If nobody wants that, it can go on:\n  kubectl patch cluster.cluster.x-k8s.io %s --namespace=%s --type=merge --patch='{\"spec\":{\"paused\":null}}'", c.Name, c.Namespace())
			}
			return "", c.others(there)
		},
		Make:   func(ctx context.Context) error { return turnOn(ctx, c.Machines) },
		Within: 15 * time.Minute,
		Help:   "What its machines say is in " + filepath.Join(c.Consoles, "<name>", "console.log") + ". nautikon doesn't install them again, because there is something on their disks. " + c.StartOver,
	}
}

// others returns an error if the cluster has other machines than the site file.
func (c Cluster) others(there []any) error {
	for _, m := range c.Machines {
		if kube.Find(there, "Hardware", m.Name) == nil {
			return fmt.Errorf("%s is in the site file, but not in %s. nautikon can't add a machine to a cluster yet", m.Name, c.called())
		}
	}
	for _, o := range there {
		name := kube.Text(o, "metadata", "name")
		if kube.Text(o, "kind") == "Hardware" && !slices.ContainsFunc(c.Machines, func(m site.Machine) bool { return m.Name == name }) {
			return fmt.Errorf("%s is in %s, but not in the site file. nautikon can't take a machine out of a cluster yet", name, c.called())
		}
	}
	return nil
}

// itself is what a cluster knows about itself once it looks after itself.
const itself = "clusters.v1beta2.cluster.x-k8s.io,hardware.v1alpha1.tinkerbell.org"

// InCharge says whether the cluster looks after itself. Then the temporary one has nothing more
// to do with it.
func (c Cluster) InCharge(ctx context.Context, own kube.API) (bool, error) {
	there, _, err := own.Objects(ctx, c.Namespace(), itself)
	return c.inCharge(there), err
}

func (c Cluster) inCharge(there []any) bool {
	cluster := kube.Find(there, "Cluster", c.Name)
	return cluster != nil && !paused(cluster)
}

// Complete is the step that waits until all machines of the cluster are there, and nothing
// more happens to them. turnOn starts those that are off. It is nil while only the temporary
// cluster may do that.
func (c Cluster) Complete(on kube.API, turnOn func(context.Context, []site.Machine) error) steps.Step {
	limit := time.Duration(len(c.Machines)) * 30 * time.Minute // control planes come one after the other
	return c.follow("the machines of "+c.called(), on, turnOn, limit, func(_ context.Context, there []any) (string, error) {
		for _, m := range c.Machines {
			if why := c.ready(there, m.Name); why != "" {
				return why, nil
			}
		}
		for _, o := range there {
			switch kube.Text(o, "kind") {
			case "Workflow":
				if kube.Text(o, "status", "state") != "SUCCESS" {
					return c.installs(there, kube.Text(o, "spec", "hardwareRef")), nil
				}
			case "Hardware":
				for _, card := range kube.List(o, "spec", "interfaces") {
					if kube.At(card, "netboot", "allowPXE") != false {
						return kube.Text(o, "metadata", "name") + " may still start from the network", nil
					}
				}
			}
		}
		return "", nil
	})
}

// followed is what tells how far an installation is.
const followed = "machines.v1beta2.cluster.x-k8s.io,workflows.tinkerbell.org,tasks.bmc.tinkerbell.org,hardware.tinkerbell.org"

// follow is a step that waits for something that the controllers on a cluster do. If Tinkerbell
// fails, it gets a second chance. turnOn is the one of Complete.
func (c Cluster) follow(name string, on kube.API, turnOn func(context.Context, []site.Machine) error, limit time.Duration, missing func(context.Context, []any) (string, error)) steps.Step {
	failed := func(there []any) any {
		i := slices.IndexFunc(there, func(o any) bool { return kube.Text(o, "kind") == "Workflow" && gaveUp(o) })
		if i < 0 {
			return nil
		}
		return there[i]
	}
	again := false
	return steps.Step{
		Name: name,
		Missing: func(ctx context.Context) (string, error) {
			there, silent, err := on.Objects(ctx, c.Namespace(), followed)
			if err != nil || silent != "" {
				return silent, err
			}
			why, err := missing(ctx, there)
			if err != nil || why == "" {
				return "", err
			}
			if w := failed(there); w != nil {
				why = c.installs(there, kube.Text(w, "spec", "hardwareRef"))
				if again {
					return "", errors.New(why)
				}
			}
			return why, nil
		},
		// Cluster API makes a new workflow when an old one is gone.
		Make: func(ctx context.Context) error {
			again = true
			there, silent, err := on.Objects(ctx, c.Namespace(), followed)
			if err != nil || silent != "" {
				return err
			}
			if turnOn != nil {
				if err := turnOn(ctx, c.installed(there)); err != nil {
					return err
				}
			}
			w := failed(there)
			if w == nil {
				return nil
			}
			return on.Do(ctx, nil, nil, "delete", "workflows.tinkerbell.org", kube.Text(w, "metadata", "name"), "--namespace="+c.Namespace())
		},
		Within: limit,
		Help:   c.StartOver,
	}
}

// installed returns the machines that Tinkerbell has nothing to do with at the moment.
func (c Cluster) installed(there []any) []site.Machine {
	return slices.DeleteFunc(slices.Clone(c.Machines), func(m site.Machine) bool {
		return slices.ContainsFunc(there, func(o any) bool {
			return kube.Text(o, "kind") == "Workflow" && kube.Text(o, "spec", "hardwareRef") == m.Name && kube.Text(o, "status", "state") != "SUCCESS"
		})
	})
}

// gaveUp says whether Tinkerbell doesn't go on with a workflow.
func gaveUp(workflow any) bool {
	return slices.Contains([]string{"FAILED", "TIMEOUT"}, kube.Text(workflow, "status", "state"))
}

// ready says what a machine lacks as a part of its cluster, or nothing.
func (c Cluster) ready(there []any, machine string) string {
	for _, o := range there {
		if kube.Text(o, "apiVersion") != clusterAPI || kube.Text(o, "status", "nodeRef", "name") != machine {
			continue
		}
		return kube.Lacks(machine, o, "Ready")
	}
	return machine + " is not there: " + c.installs(there, machine)
}

const clusterAPI = "cluster.x-k8s.io/v1beta2"

// installs says how far the installation of a machine is, or of the one that is the farthest.
func (c Cluster) installs(there []any, machine string) string {
	for _, o := range there {
		name := kube.Text(o, "spec", "hardwareRef")
		if kube.Text(o, "kind") != "Workflow" || machine != "" && name != machine {
			continue
		}
		says := ". What it says is in " + filepath.Join(c.Consoles, name, "console.log")
		switch state := kube.Text(o, "status", "state"); state {
		case "RUNNING":
			return name + " gets its system"
		case "POST":
			return name + " has its system, and is being switched off and on"
		case "SUCCESS":
			return name + " has its system, and sets itself up" + says
		case "FAILED", "TIMEOUT":
			reasons := complaints(there, o)
			if state == "TIMEOUT" {
				reasons = []string{"it took too long" + says}
			}
			return "Tinkerbell could not install " + name + ": " + cmp.Or(strings.Join(reasons, ": "), "it doesn't say why"+says)
		case "PENDING":
			return name + " has not asked for its system" + says
		}
		return name + " is being switched on"
	}
	for _, o := range there {
		if kube.Text(o, "apiVersion") != clusterAPI || kube.At(o, "status", "nodeRef") != nil {
			continue
		}
		for _, condition := range kube.List(o, "status", "conditions") {
			if kube.Text(condition, "type") == "Ready" && kube.Text(condition, "message") != "" {
				return kube.Text(condition, "message")
			}
		}
	}
	return "Cluster API has no machine for it"
}

// complaints returns what is known about the failure of a workflow.
func complaints(there []any, workflow any) (all []string) {
	failed := func(conditions []any) {
		for _, condition := range conditions {
			if strings.HasSuffix(kube.Text(condition, "type"), "Failed") && kube.Text(condition, "status") == "True" {
				all = append(all, kube.Text(condition, "message"))
			}
		}
	}
	for _, task := range kube.List(workflow, "status", "tasks") {
		for _, action := range kube.List(task, "actions") {
			if gaveUp(map[string]any{"status": action}) {
				all = append(all, kube.Text(action, "message"))
			}
		}
	}
	failed(kube.List(workflow, "status", "conditions"))
	for _, o := range there { // what the power control has answered
		if kube.Text(o, "kind") == "Task" && strings.Contains(kube.Text(o, "metadata", "name"), kube.Text(workflow, "metadata", "name")+"-task-") {
			failed(kube.List(o, "status", "conditions"))
		}
	}
	return slices.DeleteFunc(all, func(reason string) bool { return reason == "" })
}
