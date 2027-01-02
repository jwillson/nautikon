package cli

import (
	"os"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/cluster/clustertest"
	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	program "github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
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

	release := clustertest.PublicRelease(t, "../../test/release")
	if _, err := h.show(os.Stdout, h.apply("--release", release)...); err != nil {
		t.Fatal(err)
	}
	if machines := h.must("virsh", "--connect", "qemu:///system", "list", "--all", "--name"); strings.Contains(machines, h.site().Temporary().Machines[0].Name) {
		t.Errorf("the temporary cluster is still there: %s", machines)
	}
	t.Log(h.kubectl("get", "nodes,pods", "--all-namespaces", "--output=wide"))
	started := h.kubectl("get", "nodes", "--output=jsonpath={.items[*].status.nodeInfo.bootID}")
	out, err := h.show(os.Stdout, h.apply()...)
	if err != nil || strings.Contains(out, "missing") {
		t.Errorf("the second time, something is missing: %v", err)
	}
	if now := h.kubectl("get", "nodes", "--output=jsonpath={.items[*].status.nodeInfo.bootID}"); now != started {
		t.Errorf("a machine has started again: %s, and before %s", now, started)
	}
}

// kubeconfig returns the file that lets kubectl into the management cluster.
func (h realHost) kubeconfig() (string, error) {
	text, err := h.run(h.nautikon("kubeconfig", "management", "--secrets", h.folder+"/secrets")...)
	if err != nil {
		return "", err
	}
	return h.folder + "/kubeconfig", os.WriteFile(h.folder+"/kubeconfig", []byte(text), 0o600)
}

func (h realHost) kubectl(args ...string) string {
	h.Helper()
	config, err := h.kubeconfig()
	if err != nil {
		h.Fatal(err)
	}
	return h.must(append([]string{"kubectl", "--kubeconfig=" + config}, args...)...)
}

// lookInside shows how the clusters are doing, for somebody who wants to know why the test
// failed.
func (h realHost) lookInside() {
	const script = `k() { echo; kubectl --request-timeout=10s "$@" 2>&1; }
k get nodes,pods --all-namespaces --output=wide
k get kustomizations,helmreleases --all-namespaces
k get events --all-namespaces --field-selector=type!=Normal --sort-by=.lastTimestamp | tail -n 40
for kind in clusters kubeadmcontrolplanes machines.cluster.x-k8s.io kubeadmconfigs tinkerbellclusters tinkerbellmachines hardware workflows machines.bmc.tinkerbell.org jobs.bmc.tinkerbell.org; do
	k get $kind --namespace=cluster-management
done
k get workflows --namespace=cluster-management --output='jsonpath={range .items[*]}{.metadata.name}: {.status.state} {.status.conditions}{"\n"}{end}'
k logs --namespace=tinkerbell deployment/tinkerbell --tail=80 | cut -c1-600
k logs --namespace=tinkerbell deployment/hookos --container=download-hook --tail=15
for of in capt-system/capt capi-system/capi kubeadm-bootstrap kubeadm-control-plane; do
	kubectl get pods --all-namespaces --no-headers 2>/dev/null | grep "${of##*/}-controller" | while read -r namespace pod _; do k logs --namespace="$namespace" "$pod" --tail=25 | cut -c1-500; done
done`
	if login, err := secrets.SSH(h.folder+"/secrets", "small", "login"); err != nil {
		h.Log(err)
	} else {
		out, err := h.run("ssh", "-i", login.File, "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "LogLevel=ERROR", "-o", "ConnectTimeout=10",
			"-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=/dev/null", "ubuntu@"+h.site().Temporary().Machines[0].Address.String(),
			"cloud-init status --long; sudo env KUBECONFIG=/etc/kubernetes/admin.conf bash -c "+program.Quote(script)+"; sudo tail -n 40 /var/log/cloud-init-output.log")
		h.Logf("the temporary cluster: %v\n%s", err, out)
	}
	config, err := h.kubeconfig()
	h.Log("the management cluster's way in:", err)
	out, err := h.run("env", "KUBECONFIG="+config, "bash", "-c", script)
	h.Logf("the management cluster: %v\n%s", err, out)
	out, err = h.run("bash", "-c", `for log in /srv/nautikon/temporary /srv/nautikon/machines/management-0; do echo; echo "$log:"; tail -c 9000 $log/console.log | tr -d '\0\r' | sed 's/\x1b\[[0-9;]*[A-Za-z]//g' | cat -v; done; free -m; df -h /; uptime`)
	h.Logf("the consoles: %v\n%s", err, out)
}
