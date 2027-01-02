package install_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jwillson/nautikon/internal/cluster/clustertest"
	"github.com/jwillson/nautikon/internal/install"
	"github.com/jwillson/nautikon/internal/kube"
	"github.com/jwillson/nautikon/internal/libvirt"
	"github.com/jwillson/nautikon/internal/libvirt/virttest"
	"github.com/jwillson/nautikon/internal/power"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/site"
	"github.com/jwillson/nautikon/internal/steps"
)

// real is a management cluster that the real controllers of Cluster API and Tinkerbell install,
// with nautikon's own power control. Only its machines are not there: play does what they do.
type real struct {
	*testing.T
	c        install.Cluster
	from, to *clustertest.Server // to is there once the first machine is
	switched record
	stumbled bool // whether an installation has failed already
	complete bool // whether nobody may install a machine any more
}

// record keeps what somebody says, while others read it.
type record struct {
	mu   sync.Mutex
	text strings.Builder
}

func (r *record) Write(text []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.text.Write(text)
}

func (r *record) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.text.String()
}

func newReal(t *testing.T) *real {
	t.Helper()
	r := &real{T: t, c: example(t, workers...), from: clustertest.New(t)}
	r.from.Installers()
	// All is on this computer.
	r.c.Site.Host.Address = site.Address{Addr: netip.MustParseAddr("127.0.0.1")}
	r.c.API = r.c.Site.Host.Address
	folder := filepath.Join(t.TempDir(), "secrets")
	if _, err := secrets.Make(t.Context(), folder, r.c.Site); err != nil {
		t.Fatal(err)
	}
	var err error
	if r.c.Keys, err = secrets.ForCluster(folder, r.c.Site, r.c.Name); err != nil {
		t.Fatal(err)
	}
	if r.c.Power, err = secrets.ForPower(folder, r.c.Site); err != nil {
		t.Fatal(err)
	}
	config := power.Config{Certificate: string(r.c.Power.Certificate), Password: power.Hash(r.c.Power.Password), From: []string{"127.0.0.1"}, Machines: map[string]string{}}
	var xml []string
	for i, m := range r.c.Machines {
		id := fmt.Sprintf("00000000-0000-4000-8000-00000000000%d", i)
		config.Machines[m.Name] = id
		xml = append(xml, "<domain type='test'><name>"+m.Name+"</name><uuid>"+id+"</uuid><memory>1</memory><os><type>hvm</type><boot dev='hd'/><boot dev='network'/></os></domain>")
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", fmt.Sprintf("127.0.0.1:%d", power.Port))
	if err != nil {
		t.Fatal(err)
	}
	virsh := virttest.New(t, xml...)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- power.Serve(ctx, listener, config, libvirt.Host{Run: virsh.Run}, &r.switched) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return r
}

// sees is what nautikon uses for one of the two clusters. Cluster API also asks the etcd of the
// new one, through a kubelet. There is none, so whatever only lacks etcd counts as ready here.
func (r *real) sees(kubeconfig string) kube.API {
	return kube.API{Kubeconfig: kubeconfig, Kubectl: r.from.Kubectl, Folder: r.TempDir(), Run: func(ctx context.Context, c run.Cmd) error {
		if c.Stdout == nil || !slices.Contains(c.Args, "--output=json") {
			return run.Run(ctx, c)
		}
		to, text := c.Stdout, &bytes.Buffer{}
		c.Stdout = text
		if err := run.Run(ctx, c); err != nil {
			return err
		}
		var all object
		if err := json.NewDecoder(text).Decode(&all); err != nil {
			return err
		}
		for _, o := range kube.List(all, "items") {
			for _, condition := range kube.List(o, "status", "conditions") {
				lacks := strings.Split(strings.ToLower(kube.Text(condition, "message")), "\n")
				if !slices.ContainsFunc(lacks, func(line string) bool { return !strings.Contains(line, "etcd") }) {
					condition.(object)["status"] = "True" //nolint:forcetypeassert // it has a message
				}
			}
		}
		return json.NewEncoder(to).Encode(all)
	}}
}

// run goes through some steps of nautikon, while the machines do what they have to.
func (r *real) run(list ...steps.Step) string {
	r.Helper()
	var out strings.Builder
	done := make(chan error, 1)
	go func() { done <- steps.Run(r.Context(), io.MultiWriter(&out, r.Output()), list) }()
	for {
		select {
		case err := <-done:
			if err != nil {
				r.Fatal(err)
			}
			return out.String()
		case <-time.After(300 * time.Millisecond):
			r.play()
			if r.complete && r.to.List("tinkerbell.org/v1alpha1", "Workflow", r.c.Namespace()) != nil {
				r.Fatal("the new cluster installs a machine again")
			}
		}
	}
}

// play does what a machine does when it has started from the network: it installs its system, and
// joins the cluster. Once, that fails.
func (r *real) play() {
	r.Helper()
	for _, w := range r.from.List("tinkerbell.org/v1alpha1", "Workflow", r.c.Namespace()) {
		if kube.Text(w, "status", "state") != "PENDING" {
			continue
		}
		machine, state, next := kube.Text(w, "spec", "hardwareRef"), "SUCCESS", "POST"
		if machine == "management-2" && !r.stumbled {
			r.stumbled, state, next = true, "FAILED", "FAILED"
		}
		// Tinkerbell's server notes this when a machine reports to it.
		task := kube.List(w, "status", "tasks")[0]
		action := kube.List(task, "actions")[0]
		patch, err := json.Marshal([]object{
			{"op": "replace", "path": "/status/state", "value": next},
			{"op": "replace", "path": "/status/tasks/0/actions/0/state", "value": state},
			{"op": "add", "path": "/status/tasks/0/actions/0/message", "value": "the message"},
			{"op": "add", "path": "/status/currentState", "value": object{
				"agentID": kube.Text(task, "agentID"), "taskID": kube.Text(task, "id"), "actionID": kube.Text(action, "id"), "state": state,
				"actionName": kube.Text(action, "name"), "taskName": kube.Text(task, "name"),
			}},
		})
		if err != nil {
			r.Fatal(err)
		}
		r.from.Do("patch", "workflows.tinkerbell.org", kube.Text(w, "metadata", "name"), "--namespace="+r.c.Namespace(), "--subresource=status", "--type=json", "--patch="+string(patch))
		if state == "SUCCESS" {
			r.join(machine)
		}
	}
}

// join does what kubeadm and the kubelet do on a machine.
func (r *real) join(machine string) {
	r.Helper()
	its := object{"providerID": "tinkerbell://" + r.c.Namespace() + "/" + machine}
	labels := object{"kubernetes.io/hostname": machine}
	var pods []any
	if r.to == nil {
		r.to = clustertest.NewWith(r.T, r.c.Keys, 6443)
		r.to.Apply("kubeadm", object{"apiVersion": "v1", "kind": "ConfigMap", "metadata": object{"name": "kubeadm-config", "namespace": "kube-system"}, "data": object{
			"ClusterConfiguration": "apiVersion: kubeadm.k8s.io/v1beta4\nkind: ClusterConfiguration\nkubernetesVersion: v1.38.0\n",
		}})
		const role = "node-role.kubernetes.io/control-plane"
		labels[role], its["taints"] = "", []any{object{"key": role, "effect": "NoSchedule"}}
		for _, name := range []string{"kube-apiserver", "kube-controller-manager", "kube-scheduler", "etcd"} {
			pods = append(pods, object{
				"apiVersion": "v1", "kind": "Pod",
				"metadata": object{"name": name + "-" + machine, "namespace": "kube-system", "labels": object{"component": name, "tier": "control-plane"}},
				"spec":     object{"nodeName": machine, "containers": []any{object{"name": name, "image": name}}},
			})
		}
	}
	node := object{"apiVersion": "v1", "kind": "Node", "metadata": object{"name": machine, "labels": labels}, "spec": its}
	r.to.Apply("kubelet", append([]any{node}, pods...)...)
	delete(node, "spec")
	node["status"] = object{"conditions": []any{
		condition("Ready", "True", ""), condition("MemoryPressure", "False", ""), condition("DiskPressure", "False", ""), condition("PIDPressure", "False", ""),
	}}
	for _, pod := range pods {
		delete(pod.(object), "spec")                                                                             //nolint:forcetypeassert // it is one of those above
		pod.(object)["status"] = object{"phase": "Running", "conditions": []any{condition("Ready", "True", "")}} //nolint:forcetypeassert // it is one of those above
	}
	r.to.Reports(append([]any{node}, pods...)...)
}

// knows returns a line for everything that Cluster API and Tinkerbell have made on the new
// cluster. A line changes if somebody makes the object again, or wants something else of it.
func (r *real) knows() (lines []string) {
	r.Helper()
	var all object
	if err := json.Unmarshal([]byte(r.to.Do("get", "--namespace="+r.c.Namespace(), "--output=json", strings.Join([]string{
		"secrets", "machines.v1beta2.cluster.x-k8s.io", "machinesets.v1beta2.cluster.x-k8s.io", "machinedeployments.v1beta2.cluster.x-k8s.io",
		"kubeadmcontrolplanes.v1beta2.controlplane.cluster.x-k8s.io", "kubeadmconfigs.v1beta2.bootstrap.cluster.x-k8s.io",
		"tinkerbellclusters.infrastructure.cluster.x-k8s.io", "tinkerbellmachines.infrastructure.cluster.x-k8s.io",
		"hardware.tinkerbell.org", "templates.tinkerbell.org", "workflows.tinkerbell.org", "jobs.bmc.tinkerbell.org", "tasks.bmc.tinkerbell.org", "machines.bmc.tinkerbell.org",
	}, ","))), &all); err != nil {
		r.Fatal(err)
	}
	for _, o := range kube.List(all, "items") {
		lines = append(lines, fmt.Sprintf("%s %s, %s, %d %s", kube.Text(o, "kind"), kube.Text(o, "metadata", "name"), kube.Text(o, "metadata", "uid"),
			kube.Number(o, "metadata", "generation"), kube.Text(o, "metadata", "deletionTimestamp")))
	}
	return lines
}

func TestRealControllers(t *testing.T) {
	if os.Getenv("NAUTIKON_TEST_CONTROLLERS") == "" {
		t.Skip("it takes some ports for itself, so CI has a job for it")
	}
	r := newReal(t)
	stop := r.from.Control()
	kubeconfig, err := r.c.Keys.Kubeconfig(r.c.Name, r.c.API.String())
	if err != nil {
		t.Fatal(err)
	}
	on, own := r.sees(r.from.Kubeconfig), r.sees(filepath.Join(clustertest.Folder(t, map[string]string{"kubeconfig": string(kubeconfig)}), "kubeconfig"))
	installation := []steps.Step{r.c.Describe(on, func(context.Context, site.Machine) error { return nil }), r.c.Answers(on, own), r.c.Complete(on, nil)}
	if got, want := r.run(installation...), "again    the machines of the management cluster: Tinkerbell could not install management-2: the message\n"; !strings.Contains(got, want) {
		t.Errorf("it doesn't say %q", want)
	}
	if got, want := r.run(installation...), "ok       the description of the management cluster\nok       the API of the management cluster\nok       the machines of the management cluster\n"; got != want {
		t.Errorf("the second time, it says %s", got)
	}
	for _, m := range r.c.Machines {
		its := slices.DeleteFunc(strings.Split(r.switched.String(), "\n"), func(line string) bool { return !strings.Contains(line, m.Name) })
		// Tinkerbell can stop on the way, and begin again.
		on := slices.Index(its, "127.0.0.1 switches "+m.Name+": On")
		if on < 2 || its[0] != "127.0.0.1 switches "+m.Name+": ForceOff" || its[on-1] != "127.0.0.1 lets "+m.Name+" start from the network once" {
			t.Errorf("%s is switched in another way: %q", m.Name, its)
		}
	}

	// From here on, nobody may touch a machine.
	r.to.Installers()
	r.complete = true
	handOver := r.c.HandOver(on, own)
	r.run(handOver[0])
	switched := r.switched.String()
	time.Sleep(5 * time.Second)
	stop()
	r.to.Control()
	stopTouching := make(chan struct{})
	touched := make(chan int)
	go func() {
		n := 0
		for ; ; n++ {
			select {
			case <-stopTouching:
				touched <- n
				return
			case <-time.After(300 * time.Millisecond):
				if os.Getenv("TOUCH") == "" {
					continue
				}
				r.to.Do("annotate", "--overwrite", "crd", "clusters.cluster.x-k8s.io", fmt.Sprintf("touched=%d", n))
			}
		}
	}()
	r.run(handOver[1])
	close(stopTouching)
	t.Logf("touched %d times", <-touched)
	before := r.knows()
	r.run(handOver[2])
	time.Sleep(20 * time.Second)
	if after := r.knows(); !slices.Equal(after, before) {
		t.Errorf("the controllers of the new cluster have changed something. Before:\n%s\nAfter:\n%s", strings.Join(before, "\n"), strings.Join(after, "\n"))
	}
	if got := strings.TrimPrefix(r.switched.String(), switched); got != "" {
		t.Errorf("somebody switches machines: %s", got)
	}
	if got, want := r.run(handOver...), "ok       the pause before the hand-over\nok       the copy of what the temporary cluster knows\nok       the hand-over to the management cluster\n"; got != want {
		t.Errorf("the second time, it says %s", got)
	}
}
