package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/jwillson/nautikon/internal/kube"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/steps"
)

// taken are all kinds of objects that another cluster needs to look after this one. The
// installations aren't among them, because they are done.
const taken = "namespaces,secrets,machines.v1alpha1.bmc.tinkerbell.org,hardware.v1alpha1.tinkerbell.org," +
	"clusters.v1beta2.cluster.x-k8s.io,machinedeployments.v1beta2.cluster.x-k8s.io,machinesets.v1beta2.cluster.x-k8s.io,machines.v1beta2.cluster.x-k8s.io," +
	"kubeadmcontrolplanes.v1beta2.controlplane.cluster.x-k8s.io,kubeadmconfigtemplates.v1beta2.bootstrap.cluster.x-k8s.io,kubeadmconfigs.v1beta2.bootstrap.cluster.x-k8s.io," +
	"tinkerbellclusters.v1beta1.infrastructure.cluster.x-k8s.io,tinkerbellmachinetemplates.v1beta1.infrastructure.cluster.x-k8s.io,tinkerbellmachines.v1beta1.infrastructure.cluster.x-k8s.io"

// known returns everything of these kinds that a cluster knows about this one.
func (c Cluster) known(ctx context.Context, on kube.API) (all []any, silent string, err error) {
	all, silent, err = on.Objects(ctx, c.Namespace(), taken)
	// A namespace isn't in one, so kubectl returns all of them.
	return slices.DeleteFunc(all, func(o any) bool {
		return kube.Text(o, "kind") == "Namespace" && kube.Text(o, "metadata", "name") != c.Namespace()
	}), silent, err
}

// HandOver returns the steps by which this cluster gets to look after itself, which the
// temporary one has done so far. At no time do both, and nothing happens to a machine. It can
// stop anywhere, and go on later.
func (c Cluster) HandOver(from, to kube.API) []steps.Step {
	return []steps.Step{c.pause(from), c.copy(from, to), c.TakeOver(to)}
}

// pause is the step after which the temporary cluster does nothing more for this one. That is
// for good.
func (c Cluster) pause(from kube.API) steps.Step {
	return steps.Step{
		Name: "the pause before the hand-over",
		Missing: func(ctx context.Context) (string, error) {
			all, silent, err := c.known(ctx, from)
			if err != nil || silent != "" {
				return silent, err
			}
			if !paused(kube.Find(all, "Cluster", c.Name)) {
				return "the temporary cluster still looks after " + c.called(), nil
			}
			return busy(all), nil
		},
		Make:   func(ctx context.Context) error { return c.setPaused(ctx, from, "true") },
		Within: 5 * time.Minute,
	}
}

func paused(cluster any) bool { return kube.At(cluster, "spec", "paused") == true }

func (c Cluster) setPaused(ctx context.Context, on kube.API, value string) error {
	return on.Do(ctx, nil, nil, "patch", "clusters.cluster.x-k8s.io", c.Name, "--namespace="+c.Namespace(), "--type=merge", "--field-manager=nautikon", `--patch={"spec":{"paused":`+value+`}}`)
}

// busy says which object's controller hasn't seen yet that the cluster is paused, or nothing.
func busy(all []any) string {
	for _, o := range all {
		// Nobody works with a template, or asks Cluster API before working with the others.
		if !strings.Contains(kube.Text(o, "apiVersion"), "cluster.x-k8s.io/") || strings.HasSuffix(kube.Text(o, "kind"), "Template") {
			continue
		}
		if !says(o, "True") {
			return "the controller of " + what(o) + " hasn't seen it yet"
		}
	}
	return ""
}

// says says whether this is what an object's controller has noted about the pause.
func says(o any, paused string) bool {
	return slices.ContainsFunc(kube.List(o, "status", "conditions"), func(condition any) bool {
		return kube.Text(condition, "type") == "Paused" && kube.Text(condition, "status") == paused
	})
}

// copy is the step that tells this cluster everything that the temporary one knows about it.
func (c Cluster) copy(from, to kube.API) steps.Step {
	var there []any // when somebody has last looked
	return steps.Step{
		Name: "the copy of what the temporary cluster knows",
		Missing: func(ctx context.Context) (string, error) {
			var silent string
			var err error
			there, silent, err = c.known(ctx, to)
			// Since this cluster looks after itself, it knows more than the temporary one.
			if err != nil || silent != "" || c.inCharge(there) {
				return silent, err
			}
			here, silent, err := c.known(ctx, from)
			if err != nil || silent != "" {
				return silent, err
			}
			missing, err := copies(here, there)
			if err != nil {
				return "", err
			}
			switch {
			case len(missing) == 0:
				return busy(there), nil
			case like(there, missing[0]) == nil:
				return what(missing[0]) + " is not there", nil
			}
			return what(missing[0]) + " is not the same there", nil
		},
		Make: func(ctx context.Context) error {
			here, silent, err := c.known(ctx, from) // where nothing changes any more
			if err != nil || silent != "" {
				return errors.Join(err, text(silent))
			}
			for fewest, tries := len(here)+1, 0; ; tries++ {
				there, silent, err := c.known(ctx, to)
				if err != nil || silent != "" {
					return errors.Join(err, text(silent))
				}
				missing, err := copies(here, there)
				if err != nil || len(missing) == 0 {
					return err
				}
				if len(missing) < fewest {
					fewest, tries = len(missing), 0
				}
				err = bring(ctx, to, missing, there)
				if _, ok := errors.AsType[*run.ExitError](err); err != nil && !ok || kube.Unanswered(err) {
					return err
				}
				// A controller can change an object at the same moment. Then it takes another try.
				if tries == 5 {
					return errors.Join(fmt.Errorf("%s does not get the same on %s", what(missing[0]), c.called()), err)
				}
			}
		},
		// A controller can see an object before the cluster. Then it notes that nothing is paused,
		// and looks again after ten minutes, or when somebody changes the object.
		Again: func(ctx context.Context) (string, error) {
			i := slices.IndexFunc(there, func(o any) bool { return says(o, "False") })
			if i < 0 {
				return "", nil
			}
			group, version, _ := strings.Cut(kube.Text(there[i], "apiVersion"), "/")
			return "the controller of " + what(there[i]) + " didn't know that the cluster is paused",
				to.Do(ctx, nil, nil, "patch", strings.Join([]string{kube.Text(there[i], "kind"), version, group}, "."), kube.Text(there[i], "metadata", "name"),
					"--namespace="+c.Namespace(), "--subresource=status", "--type=merge", "--field-manager=nautikon-handover", `--patch={"status":{"conditions":null}}`)
		},
		Within: 5 * time.Minute,
	}
}

// text makes an error of a text, if there is one.
func text(s string) error {
	if s == "" {
		return nil
	}
	return errors.New(s)
}

// copies returns the objects that are not there, or not the same, as they have to be there. They
// know each other by ids, and each one has another id there.
func copies(here, there []any) (missing []any, err error) {
	var ids []string
	for _, o := range here {
		if its := like(there, o); its != nil {
			ids = append(ids, kube.Text(o, "metadata", "uid"), kube.Text(its, "metadata", "uid"))
		}
	}
	change := strings.NewReplacer(ids...)
	for _, o := range here {
		wanted, err := portable(o, change)
		if err != nil {
			return nil, err
		}
		its, err := portable(like(there, o), strings.NewReplacer())
		if err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(wanted, its) {
			missing = append(missing, wanted)
		}
	}
	return missing, nil
}

// portable returns an object without what only its own cluster can say about it.
func portable(o any, ids *strings.Replacer) (any, error) {
	if o == nil {
		return nil, nil
	}
	metadata := map[string]any{}
	for _, name := range []string{"name", "namespace", "labels", "annotations", "finalizers", "ownerReferences"} {
		if value := kube.At(o, "metadata", name); value != nil {
			metadata[name] = value
		}
	}
	// Who has set which field. Without that, a controller could not take a field away again.
	var managers []any
	for _, m := range kube.List(o, "metadata", "managedFields") {
		if kube.Text(m, "subresource") == "" {
			m := kube.Merge(m, nil)
			delete(m, "time")
			managers = append(managers, m)
		}
	}
	slices.SortFunc(managers, func(a, b any) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	metadata["managedFields"] = managers
	all := kube.Merge(o, nil)
	all["metadata"] = metadata
	delete(all, "status")
	text, err := json.Marshal(all)
	if err != nil {
		return nil, err
	}
	var changed any
	err = json.Unmarshal([]byte(ids.Replace(string(text))), &changed)
	return changed, err
}

// bring makes those objects on a cluster whose owners are there already.
func bring(ctx context.Context, to kube.API, missing, there []any) error {
	ids := map[string]bool{}
	for _, o := range there {
		ids[kube.Text(o, "metadata", "uid")] = true
	}
	var next, first []any
	for _, o := range missing {
		if slices.ContainsFunc(kube.List(o, "metadata", "ownerReferences"), func(owner any) bool { return !ids[kube.Text(owner, "uid")] }) {
			continue
		}
		next = append(next, o)
		without := kube.Merge(o, map[string]any{"metadata": map[string]any{}})
		delete(without["metadata"].(map[string]any), "managedFields") //nolint:forcetypeassert // Merge has made it
		first = append(first, without)
	}
	if next == nil {
		return fmt.Errorf("%s belongs to something that nautikon doesn't know", what(missing[0]))
	}
	if err := to.Apply(ctx, "nautikon-handover", list(first)); err != nil {
		return err
	}
	// Whoever makes an object has set all of its fields. Only afterwards can that be corrected.
	return to.Do(ctx, list(next), nil, "replace", "--filename=-")
}

// TakeOver is the step after which the cluster looks after itself.
func (c Cluster) TakeOver(on kube.API) steps.Step {
	return steps.Step{
		Name: "the hand-over to " + c.called(),
		Missing: on.Look(c.Namespace(), "clusters.v1beta2.cluster.x-k8s.io,machines.v1beta2.cluster.x-k8s.io", func(there []any) string {
			cluster := kube.Find(there, "Cluster", c.Name)
			if paused(cluster) {
				return "it is still paused"
			}
			if why := kube.Lacks(c.called(), cluster, "Available"); why != "" {
				return why
			}
			for _, m := range c.Machines {
				if why := c.ready(there, m.Name); why != "" {
					return why
				}
			}
			return ""
		}),
		Make: func(ctx context.Context) error {
			there, silent, err := on.Objects(ctx, c.Namespace(), "hardware.v1alpha1.tinkerbell.org")
			if err != nil || silent != "" {
				return errors.Join(err, text(silent))
			}
			for _, m := range c.Machines {
				if !provisioned(kube.Find(there, "Hardware", m.Name)) {
					return fmt.Errorf("Cluster API would install %s again, because nobody has noted that it is installed. %s", m.Name, c.StartOver)
				}
			}
			return c.setPaused(ctx, on, "null")
		},
		// Cluster API looks at everything at least every ten minutes, whatever it has missed.
		Within: 15 * time.Minute,
	}
}
