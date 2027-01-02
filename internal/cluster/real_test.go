package cluster_test

import (
	"bytes"
	"context"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/jwillson/nautikon/internal/cluster"
	"github.com/jwillson/nautikon/internal/cluster/clustertest"
	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/kube"
	"github.com/jwillson/nautikon/internal/machines"
	"github.com/jwillson/nautikon/internal/remote/remotetest"
	"github.com/jwillson/nautikon/internal/repository"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/site"
	"github.com/jwillson/nautikon/internal/steps"
)

// node is the machine of the real cluster. kind has none for Kubernetes 1.38 yet.
const node = "kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5"

// realFiles returns what is different from the repository of the other tests: a network that
// works, where the repository is, and something for each service. The network finds the API
// server at an address of this cluster.
func realFiles(git netip.AddrPort, api, round string) map[string]string {
	files := map[string]string{
		"clusters/management/seed/gitrepository.yaml": `
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: gitops, namespace: flux-system}
spec: {interval: 1h, url: 'ssh://git@` + git.String() + `/srv/git/gitops.git', ref: {branch: main}, secretRef: {name: git-auth}}
`,
		"platform/cilium/source.yaml": `
apiVersion: source.toolkit.fluxcd.io/v1
kind: HelmRepository
metadata: {name: charts, namespace: flux-system}
spec: {type: oci, url: 'oci://quay.io/cilium/charts'}
`,
		"platform/shared/cilium.yaml": `
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: cilium, namespace: kube-system}
spec:
  interval: 1h
  chart: {spec: {chart: cilium, version: 1.20.5, sourceRef: {kind: HelmRepository, name: charts, namespace: flux-system}}}
  values:
    envoy: {enabled: false}
    ipam: {operator: {clusterPoolIPv4PodCIDRList: ['${SITE_MANAGEMENT_PODS}']}}
    k8sServiceHost: ` + api + `
    k8sServicePort: 6443
    kubeProxyReplacement: true
    operator: {replicas: 1}
`,
		"site/site.yaml": "{apiVersion: v1, kind: ConfigMap, metadata: {name: site, namespace: flux-system}, data: {SITE_MANAGEMENT_PODS: 198.51.100.0/24, SITE_MANAGEMENT_ADDRESS_BOOT: 192.0.2.21}}",
	}
	for _, service := range []string{"crds", "installer", "monitoring"} {
		files["platform/"+service+"/kustomization.yaml"] = clustertest.Kustomize + "[config.yaml]}"
		files["platform/"+service+"/config.yaml"] = "{apiVersion: v1, kind: ConfigMap, metadata: {name: " + service + ", namespace: default}, data: {boot: '${SITE_MANAGEMENT_ADDRESS_BOOT}', round: " + round + "}}"
	}
	return files
}

// TestRealCluster gives a real cluster its network and Flux, which reads the repository on the
// site's gateway. First it is the temporary cluster, and then it gets everything.
func TestRealCluster(t *testing.T) {
	if os.Getenv("NAUTIKON_TEST_CLUSTER") == "" {
		t.Skip("only on a computer with Docker and kind")
	}
	ctx, dir, home := t.Context(), t.TempDir(), t.TempDir()
	do := func(args ...string) string {
		t.Helper()
		var out strings.Builder
		if err := run.Run(ctx, run.Cmd{Args: args, Stdout: &out}); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out.String())
	}

	kubeconfig, kubectl := filepath.Join(dir, "kubeconfig"), hosttest.Program(t, host.Kubectl)
	t.Cleanup(func() {
		if err := run.Run(context.Background(), run.Cmd{Args: []string{"kind", "delete", "cluster", "--name=nautikon"}}); err != nil {
			t.Error(err)
		}
	})
	do("kind", "create", "cluster", "--name=nautikon", "--image="+node, "--kubeconfig="+kubeconfig, "--config="+filepath.Join(clustertest.Folder(t, map[string]string{
		"kind.yaml": "{apiVersion: kind.x-k8s.io/v1alpha4, kind: Cluster, networking: {disableDefaultCNI: true, kubeProxyMode: none}}",
	}), "kind.yaml"))
	in := func(args ...string) string {
		t.Helper()
		return do(append([]string{kubectl, "--kubeconfig=" + kubeconfig}, args...)...)
	}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, args := range [][]string{
			{"get", "nodes,pods", "--all-namespaces", "--output=wide"},
			{"get", "events", "--all-namespaces", "--sort-by=.lastTimestamp"},
			{"get", "gitrepositories,kustomizations,helmreleases", "--all-namespaces"},
		} {
			out := t.Output()
			if err := run.Run(context.Background(), run.Cmd{Args: append([]string{kubectl, "--kubeconfig=" + kubeconfig}, args...), Stdout: out, Stderr: out}); err != nil {
				t.Error(err)
			}
		}
	})
	api := in("get", "nodes", `--output=jsonpath={.items[0].status.addresses[?(@.type=="InternalIP")].address}`)

	// The gateway isn't in Docker, and the cluster reaches it through this computer.
	m := remotetest.Gateway(t)
	docker := strings.Fields(do("docker", "network", "inspect", "kind", "--format={{range .IPAM.Config}}{{.Gateway}} {{end}}"))
	i := slices.IndexFunc(docker, func(address string) bool { return !strings.Contains(address, ":") })
	if i < 0 {
		t.Fatalf("this computer has no address in Docker's network: %q", docker)
	}
	door := m.Door(t, netip.MustParseAddr(docker[i]))
	s, err := site.Read(filepath.Join(clustertest.Folder(t, map[string]string{"site.yaml": string(site.Example)}), "site.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	writer, reader := filepath.Join(dir, "writer"), filepath.Join(dir, "reader")
	for _, key := range []string{writer, reader} {
		do("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "", "-f", key)
	}
	g := machines.Gateway{Site: s, Writers: []string{do("cat", writer+".pub")}, Readers: []string{do("cat", reader+".pub")}, Program: remotetest.Program(t)}
	for _, s := range g.Services() {
		if s.Name != "access" && s.Name != "git" {
			continue
		}
		if err := s.Make(ctx, m.Machine); err != nil {
			t.Fatal(s.Name, err)
		}
	}
	remote := repository.Remote{
		URL: "ssh://git@" + m.Address.String() + "/srv/git/gitops.git", Key: writer,
		HostKey: string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(m.HostKey))), Run: run.Run,
	}
	if err := remote.Fill(ctx, siteRepository(t, realFiles(door, "kubernetes", "one")), "one", "nautikon@k8s.example.org"); err != nil {
		t.Fatal(err)
	}

	c := cluster.Cluster{
		Name: "the temporary cluster", Helm: hosttest.Program(t, host.Helm),
		API: kube.API{Kubeconfig: kubeconfig, Kubectl: kubectl, Folder: t.TempDir(), Run: func(ctx context.Context, c run.Cmd) error {
			c.Env = slices.Concat([]string{"HOME=" + home}, c.Env)
			return run.Run(ctx, c)
		}},
		Of: "management", Services: []string{"installer"}, Variables: map[string]string{"SITE_MANAGEMENT_ADDRESS_BOOT": "192.0.2.101"},
		Network: map[string]any{"k8sServiceHost": api},
		Key:     do("cat", reader) + "\n", HostKey: remote.HostKey,
	}
	// goes does everything with a new copy of the repository, and compares which steps there
	// are, and which ones have nothing to do.
	line := regexp.MustCompile(`(?m)^(ok|made) +(.*?)(?:, in .*)?$`)
	goes := func(idle bool, want ...string) {
		t.Helper()
		c.Repository = filepath.Join(t.TempDir(), "copy")
		if c.Commit, err = remote.Copy(ctx, c.Repository); err != nil {
			t.Fatal(err)
		}
		all, err := c.Steps(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		if err := steps.Run(ctx, io.MultiWriter(&out, t.Output()), all); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, l := range line.FindAllStringSubmatch(out.String(), -1) {
			got = append(got, strings.TrimSuffix(l[2], " "+c.Name))
			if idle && l[1] != "ok" {
				t.Errorf("%s was missing", l[2])
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	brought := func(service, want string) {
		t.Helper()
		if got := in("get", "configmap", service, "--output=jsonpath={.data.boot} {.data.round}"); got != want {
			t.Errorf("%s has %q, want %q", service, got, want)
		}
	}

	temporary := []string{"the network of", "Flux on", "the site's repository on", "site on", "crds on", "installer on"}
	goes(false, temporary...)
	brought("installer", "192.0.2.101 one")
	if got := in("get", "configmaps,kustomizations,helmreleases", "--all-namespaces", "--output=name"); strings.Contains(got, "monitoring") || strings.Contains(got, "helmrelease") {
		t.Errorf("there is more than it needs:\n%s", got)
	}
	goes(true, temporary...)

	// Somebody changes the repository. Now everything in it is for this cluster, and Flux takes
	// over the network and itself. None of that may restart.
	pods := func() string {
		t.Helper()
		const each = `--output=jsonpath={range .items[*]}{.metadata.name} {.metadata.uid} {.status.containerStatuses[*].restartCount}{"\n"}{end}`
		return in("get", "pods", "--namespace=kube-system", "--selector=app.kubernetes.io/part-of=cilium", each) + "\n" + in("get", "pods", "--namespace=flux-system", each)
	}
	before := pods()
	if strings.Count(before, "\n") < 5 { // the agent, its operator, and four of Flux
		t.Errorf("it doesn't see all pods:\n%s", before)
	}
	work := filepath.Join(dir, "work")
	if _, err := remote.Copy(ctx, work); err != nil {
		t.Fatal(err)
	}
	for name, text := range realFiles(door, api, "two") {
		if err := os.WriteFile(filepath.Join(work, filepath.FromSlash(name)), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"commit", "--quiet", "--all", "--message=two"}, {"push", "--quiet", "origin", "main"}} {
		if err := run.Run(ctx, run.Cmd{Args: slices.Concat([]string{"git", "-C", work, "-c", "user.name=somebody", "-c", "user.email=somebody@example.org"}, args), Env: []string{
			"GIT_SSH_COMMAND=ssh -i " + writer + " -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null",
		}}); err != nil {
			t.Fatal(err)
		}
	}
	c.Name, c.Services, c.Variables, c.Network = "the management cluster", nil, nil, nil
	everything := []string{"the network of", "Flux on", "the site's repository on", "site on", "cilium on", "crds on", "flux-system on", "installer on", "monitoring on"}
	goes(false, everything...)
	brought("installer", "192.0.2.21 two")
	brought("monitoring", "192.0.2.21 two")
	in("wait", "--for=condition=Ready", "--timeout=5m", "helmrelease/cilium", "--namespace=kube-system")
	if after := pods(); after != before {
		t.Errorf("there were\n%s\nand now there are\n%s", before, after)
	}
	goes(true, everything...)

	if left, err := os.ReadDir(home); err != nil || len(left) != 0 {
		t.Errorf("it leaves something in the user's home: %v, %v", left, err)
	}
}
