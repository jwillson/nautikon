package cli

import (
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jwillson/nautikon/internal/cluster/clustertest"
	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/kube"
	program "github.com/jwillson/nautikon/internal/run"
)

// TestRealInstallation has the real Cluster API and Tinkerbell install the management cluster of
// test/site.yaml on a real virtual machine. Only the two programs that aren't public yet have
// stand-ins: test/node-image.sh for ktistes, and koptes_test.go for koptes. This needs a computer
// of its own.
func TestRealInstallation(t *testing.T) {
	if os.Getenv("NAUTIKON_TEST_INSTALLATION") == "" {
		t.Skip("only on a computer that test/host.sh has made ready")
	}
	h := newHost(t)
	const image = "/srv/nautikon/node" // QEMU gets to it there
	h.Log(h.must("../../test/node-image.sh", hosttest.Program(t, host.Ubuntu), "1.38.0", image))
	h.describes(image+".qcow2", "NAUTIKON_TEST_KOPTES=yes exec "+program.Quote(os.Args[0])+` "$@"`,
		"192.0.2.41, cpus: 2, memory_gib: 2", "192.0.2.41, cpus: 4, memory_gib: 5")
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
	if machines := h.must("virsh", "--connect", "qemu:///system", "list", "--all", "--name"); strings.Contains(machines, h.site().Temporary().Machines[0].Name) {
		t.Errorf("the temporary cluster is still there: %s", machines)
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
		t.Errorf("management-0 has started again: %s, and before %s", now, started)
	}

	// Then the power goes, at the moment when the cluster has got one more image.
	h.kubectl("run", "just-now", "--image=public.ecr.aws/docker/library/busybox:1.38.0", "--", "sleep", "1000000")
	h.kubectl("wait", "pod/just-now", "--for=condition=Ready", "--timeout=2m")
	cut := time.Now()
	names := append(slices.Collect(maps.Keys(realMachines)), "management-0")
	for _, name := range names {
		h.virsh("destroy", name)
	}
	for _, name := range names {
		h.virsh("start", name)
	}
	// The cluster comes back by itself. Only the keeper needs somebody.
	h.comesBack(cut)
	if out, err := h.show(os.Stdout, h.apply()...); err != nil || strings.Count(out, "missing  ") != 1 || !strings.Contains(out, "missing  unseal on small-keeper") {
		t.Errorf("after the power cut: %v", err)
	}
	nothing()
	if now := h.switched(); now != switched {
		t.Errorf("since the hand-over, somebody has switched a machine:\n%s", strings.TrimPrefix(now, switched))
	}
}

// switched returns what the power control has done so far.
func (h realHost) switched() string {
	h.Helper()
	return h.must("bash", "-c", "sudo journalctl --no-pager --output=cat _SYSTEMD_USER_UNIT=nautikon-small-power.service | grep 'switches\\|from the network' || true")
}

// started returns the ID that the machine of the management cluster has got when it started.
func (h realHost) started() string {
	h.Helper()
	return h.kubectl("get", "node", "management-0", "--output=jsonpath={.status.nodeInfo.bootID}")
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
	for _, m := range []struct{ name, key, login string }{
		{"the temporary cluster", "secrets/keys/login.ssh", "ubuntu@" + h.site().Temporary().Machines[0].Address.String()},
		{"the management cluster", "admin", "admin@192.0.2.41"},
	} {
		out, err := h.run("ssh", "-i", h.folder+"/"+m.key, "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "LogLevel=ERROR", "-o", "ConnectTimeout=10",
			"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", m.login, "sudo bash -c "+program.Quote(script))
		h.Logf("%s: %v\n%s", m.name, err, out)
	}
	out, err := h.run("bash", "-c", `for log in /srv/nautikon/temporary /srv/nautikon/machines/management-0; do echo; echo "$log:"; tail -c 9000 $log/console.log | tr -d '\0\r' | sed 's/\x1b\[[0-9;]*[A-Za-z]//g' | cat -v; done; free -m; df -h /; uptime`)
	h.Logf("the consoles: %v\n%s", err, out)
}
