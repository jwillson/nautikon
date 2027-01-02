package cli

import (
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jwillson/nautikon/internal/cluster/clustertest"
	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/kube"
	program "github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/site"
)

// TestRealInstallation has the real Cluster API and Tinkerbell install the management cluster of
// test/site.yaml on real virtual machines. Only the two programs that aren't public yet have
// stand-ins: test/node-image.sh for ktistes, and koptes_test.go for koptes. This needs a computer
// of its own. The variable says how many control planes the cluster gets, 1 or 3.
func TestRealInstallation(t *testing.T) {
	// GitHub's computers have 4 CPUs and 16 GiB for all machines together.
	planes, size := 1, "cpus: 4, memory_gib: 5"
	switch os.Getenv("NAUTIKON_TEST_INSTALLATION") {
	case "":
		t.Skip("only on a computer that test/host.sh has made ready")
	case "3":
		planes, size = 3, "cpus: 2, memory_gib: 3"
	}
	h := newHost(t)
	const image = "/srv/nautikon/node" // QEMU gets to it there
	h.Log(h.must("../../test/node-image.sh", hosttest.Program(t, host.Ubuntu), "1.38.0", image))
	const machine = "- {name: management-%d, role: control-plane, address: 192.0.2.%d, %s, system_disk_gib: 20}"
	var machines []string
	for i := range planes {
		machines = append(machines, fmt.Sprintf(machine, i, 41+i, size))
	}
	h.describes(image+".qcow2", "NAUTIKON_TEST_KOPTES=yes exec "+program.Quote(os.Args[0])+` "$@"`, fmt.Sprintf(machine, 0, 41, "cpus: 2, memory_gib: 2"), strings.Join(machines, "\n      "))
	defer func() {
		if t.Failed() {
			h.look()
			h.lookInside()
		}
	}()

	// Nobody knows when somebody stops it.
	apply := h.apply("--release", clustertest.PublicRelease(t, "../../test/release"))
	for range 6 {
		if _, killed, err := h.stopped(time.Minute+rand.N(4*time.Minute), apply); err != nil {
			t.Fatal(err)
		} else if !killed {
			break
		}
	}
	if _, err := h.show(os.Stdout, apply...); err != nil {
		t.Fatal(err)
	}
	if left := h.must("virsh", "--connect", "qemu:///system", "list", "--all", "--name"); strings.Contains(left, h.site().Temporary().Machines[0].Name) {
		t.Errorf("the temporary cluster is still there: %s", left)
	}
	t.Log(h.kubectl("get", "nodes,pods", "--all-namespaces", "--output=wide"))
	switched, started := h.switched(), h.started()
	nothing := func() {
		t.Helper()
		out, err := h.show(os.Stdout, h.apply()...)
		if err != nil || strings.Contains(out, "missing") {
			t.Errorf("something is missing: %v", err)
		}
	}
	nothing()
	if now := h.started(); now != started {
		t.Errorf("a machine has started again:\n%s\nand before\n%s", now, started)
	}

	// Then the power goes, at the moment when the cluster has got one more image.
	h.kubectl("run", "just-now", "--image=public.ecr.aws/docker/library/busybox:1.38.0", "--", "sleep", "1000000")
	h.kubectl("wait", "pod/just-now", "--for=condition=Ready", "--timeout=2m")
	cut := time.Now()
	all := append(h.site().ServiceMachines(), h.site().Clusters.Management.Machines...)
	for _, m := range all {
		h.virsh("destroy", m.Name)
	}
	for _, m := range all {
		h.virsh("start", m.Name)
	}
	// The cluster comes back by itself. Only the keeper needs somebody.
	h.comesBack(cut)
	if out, err := h.show(os.Stdout, h.apply()...); err != nil || strings.Count(out, "missing  ") != 1 || !strings.Contains(out, "missing  unseal on small-keeper") {
		t.Errorf("after the power cut: %v", err)
	}
	nothing()

	// One of three may fail. The API goes on, and nautikon starts the machine again.
	if planes == 3 {
		h.virsh("destroy", "management-0")
		// The address of the API may first have to move to another machine.
		for end := time.Now().Add(5 * time.Minute); ; time.Sleep(5 * time.Second) {
			_, err := h.run("kubectl", "--kubeconfig="+h.kubeconfig(), "wait", "node/management-0", "--for=condition=Ready=Unknown", "--timeout=2m")
			if err == nil {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("the API hasn't gone on without one of three: %v", err)
			}
		}
		if out, err := h.show(os.Stdout, h.apply()...); err != nil || !strings.Contains(out, "the management cluster: management-0 is off\n") {
			t.Errorf("without one of three: %v", err)
		}
		nothing()
	}
	if now := h.switched(); now != switched {
		t.Errorf("since the hand-over, somebody has switched a machine:\n%s", strings.TrimPrefix(now, switched))
	}
}

// switched returns what the power control has done so far.
func (h realHost) switched() string {
	h.Helper()
	return h.must("bash", "-c", "sudo journalctl --no-pager --output=cat _SYSTEMD_USER_UNIT=nautikon-small-power.service | grep 'switches\\|from the network' || true")
}

// started returns the IDs that the machines of the management cluster have got when they started.
func (h realHost) started() string {
	h.Helper()
	return h.kubectl("get", "nodes", `--output=jsonpath={range .items[*]}{.metadata.name} {.status.nodeInfo.bootID}{"\n"}{end}`)
}

// comesBack waits until all pods of the management cluster run again that have stopped at some
// moment, and until Flux has found everything right since then.
func (h realHost) comesBack(stopped time.Time) {
	h.Helper()
	since := func(text string) bool {
		at, err := time.Parse(time.RFC3339, text)
		return err == nil && at.After(stopped)
	}
	var late []string
	for end := time.Now().Add(10 * time.Minute); time.Now().Before(end); time.Sleep(5 * time.Second) {
		text, err := h.run("kubectl", "--kubeconfig="+h.kubeconfig(), "--request-timeout=10s", "get", "pods,kustomizations", "--all-namespaces", "--output=yaml")
		if err != nil {
			late = []string{err.Error()}
			continue
		}
		all, err := kube.Parse(text)
		if err != nil {
			h.Fatal(err)
		}
		late = nil
		for _, o := range kube.List(all[0], "items") {
			name := kube.Text(o, "metadata", "name")
			for _, c := range kube.List(o, "status", "containerStatuses") {
				if !since(kube.Text(c, "state", "running", "startedAt")) || kube.At(c, "ready") != true {
					late = append(late, name+"/"+kube.Text(c, "name"))
				}
			}
			for _, c := range kube.List(o, "status", "conditions") {
				if kube.Text(o, "kind") == "Kustomization" && kube.Text(c, "type") == "Ready" && (kube.Text(c, "status") != "True" || !since(kube.Text(c, "lastTransitionTime"))) {
					late = append(late, name+": "+kube.Text(c, "message"))
				}
			}
		}
		if len(late) == 0 {
			h.Logf("everything is back after %s", time.Since(stopped).Round(time.Second))
			return
		}
	}
	h.Errorf("10 minutes after the power cut, these are not back: %q", late)
}

// kubeconfig returns the file that nautikon prints for a person.
func (h realHost) kubeconfig() string {
	h.Helper()
	file := h.folder + "/kubeconfig"
	if err := os.WriteFile(file, []byte(h.must(h.nautikon("kubeconfig", "management", "--secrets", h.folder+"/secrets")...)), 0o600); err != nil {
		h.Fatal(err)
	}
	return file
}

// kubectl asks the management cluster.
func (h realHost) kubectl(args ...string) string {
	h.Helper()
	return h.must(append([]string{"kubectl", "--kubeconfig=" + h.kubeconfig()}, args...)...)
}

// lookInside shows how the clusters are doing, for somebody who wants to know why the test
// failed.
func (h realHost) lookInside() {
	const script = `export KUBECONFIG=/etc/kubernetes/admin.conf
k() { echo; kubectl --request-timeout=10s "$@" 2>&1; }
k get nodes,pods --all-namespaces --output=wide
k get kustomizations,helmreleases --all-namespaces
for kind in clusters kubeadmcontrolplanes machines.cluster.x-k8s.io kubeadmconfigs tinkerbellclusters tinkerbellmachines hardware workflows machines.bmc.tinkerbell.org jobs.bmc.tinkerbell.org; do
	k get $kind --namespace=cluster-management
done
k get workflows --namespace=cluster-management --output='jsonpath={range .items[*]}{.metadata.name}: {.status.state} {.status.conditions}{"\n"}{end}'
k get pods --all-namespaces --output='jsonpath={range .items[*]}{range .status.containerStatuses[?(@.ready==false)]}{.name}: {.lastState}{"\n"}{end}{end}'
echo; echo "Programs without content:"; find /var/lib/containerd/io.containerd.snapshotter.v1.overlayfs -type f -size 0 -perm /111 | head -n 20
k get events --all-namespaces --field-selector=type!=Normal --sort-by=.lastTimestamp | tail -n 40
# Not with kubectl, which needs a certificate of the kubelet for it.
for log in $(ls -tr /var/log/pods/*/*/*.log); do echo; echo "== $log"; tail -n 12 "$log" | cut -c1-500; done
echo; cloud-init status --long; tail -n 40 /var/log/cloud-init-output.log
echo; journalctl --boot --priority=warning --no-pager --lines=30; free -m; df -h /`
	look := func(m site.Machine, key, user string) {
		out, err := h.run("ssh", "-i", h.folder+"/"+key, "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "LogLevel=ERROR", "-o", "ConnectTimeout=10",
			"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", user+"@"+m.Address.String(), "sudo bash -c "+program.Quote(script))
		h.Logf("%s: %v\n%s", m.Name, err, out)
	}
	look(h.site().Temporary().Machines[0], "secrets/keys/login.ssh", "ubuntu")
	for _, m := range h.site().Clusters.Management.Machines {
		look(m, "admin", "admin")
	}
	out, err := h.run("bash", "-c", `for log in /srv/nautikon/temporary /srv/nautikon/machines/management-*; do echo; echo "$log:"; tail -c 9000 $log/console.log | tr -d '\0\r' | sed 's/\x1b\[[0-9;]*[A-Za-z]//g' | cat -v; done; free -m; df -h /; uptime`)
	h.Logf("the consoles: %v\n%s", err, out)
}
