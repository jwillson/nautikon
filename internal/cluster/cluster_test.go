package cluster_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jwillson/nautikon/internal/cluster"
	"github.com/jwillson/nautikon/internal/cluster/clustertest"
	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/steps"
)

// flux is what the project publishes, and what a release has in platform/flux.
var flux = host.Download{
	Name:    "Flux 2.9.3",
	URL:     "https://github.com/fluxcd/flux2/releases/download/v2.9.3/install.yaml",
	SHA256:  "aa0bd71dbc4bed916b9cafa850c4618f341c74c580832c613dca04a067ee7281",
	Program: "flux.yaml",
}

const (
	commit  = "0123456789abcdef0123456789abcdef01234567"
	hostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICeOTAUHd09ihGvavRve0oOCLmaOjApzeP89v7etgMOJ"

	kustomize = "{apiVersion: kustomize.config.k8s.io/v1beta1, kind: Kustomization, resources: "
	service   = `apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: NAME, namespace: flux-system}
spec: {interval: 30m, timeout: 10m, prune: false, sourceRef: {kind: GitRepository, name: gitops}, path: ./PATH`

	// A chart that makes a key keeps the one that is there.
	chart = `
apiVersion: v1
kind: Secret
metadata: {name: cilium-ca, namespace: {{ .Release.Namespace }}}
{{- $old := lookup "v1" "Secret" .Release.Namespace "cilium-ca" }}
data: {key: {{ if $old }}{{ $old.data.key }}{{ else }}{{ randAlphaNum 32 | b64enc }}{{ end }}}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: cilium-config, namespace: {{ .Release.Namespace }}}
data: {values: '{{ .Values | toJson }}'}
---
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: cilium, namespace: {{ .Release.Namespace }}}
spec:
  selector: {matchLabels: {app: cilium}}
  template:
    metadata: {labels: {app: cilium}}
    spec: {containers: [{name: agent, image: 'cilium:{{ .Chart.Version }}'}]}
---
apiVersion: v1
kind: Pod
metadata: {name: not-now, namespace: {{ .Release.Namespace }}, annotations: {helm.sh/hook: post-install}}
spec: {containers: [{name: a, image: a}]}
`
)

// siteRepository returns a folder with what the site's repository has, with some changes.
func siteRepository(t *testing.T, changes map[string]string) string {
	t.Helper()
	one := func(name, path, more string) string {
		return strings.NewReplacer("NAME", name, "PATH", path).Replace(service) + more + "}\n"
	}
	const site = ", postBuild: {substituteFrom: [{kind: ConfigMap, name: site}]}"
	files := map[string]string{
		"clusters/management/kustomization.yaml": kustomize + "[monitoring.yaml, installer.yaml, crds.yaml, cilium.yaml, flux-system.yaml, site.yaml]}",
		"clusters/management/flux-system.yaml":   one("flux-system", "platform/flux", ""),
		"clusters/management/site.yaml":          one("site", "site", ""),
		"clusters/management/cilium.yaml":        one("cilium", "platform/cilium", ", dependsOn: [{name: site}]"+site),
		"clusters/management/installer.yaml":     one("installer", "platform/installer", ", dependsOn: [{name: site}, {name: crds}]"+site),
		"clusters/management/crds.yaml":          strings.Replace(one("crds", "platform/crds", ""), "timeout: 10m, ", "", 1),
		"clusters/management/monitoring.yaml":    one("monitoring", "platform/monitoring", ", dependsOn: [{name: site}]"+site),
		"clusters/management/seed/gitrepository.yaml": `
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: gitops, namespace: flux-system}
spec: {interval: 5m, url: 'ssh://git@192.0.2.1:2222/srv/git/gitops.git', ref: {branch: main}, secretRef: {name: git-auth}}
`,
		"clusters/management/seed/root-kustomization.yaml": one("management", "clusters/management", ""),

		"platform/flux/kustomization.yaml":   kustomize + "[flux.yaml]}",
		"platform/cilium/kustomization.yaml": kustomize + "[source.yaml, ../shared/cilium.yaml]}",
		"platform/cilium/source.yaml": `
apiVersion: source.toolkit.fluxcd.io/v1
kind: HelmRepository
metadata: {name: charts, namespace: flux-system}
spec: {type: oci, url: 'oci://charts.example.org/x'}
`,
		"platform/shared/cilium.yaml": `
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata: {name: cilium, namespace: kube-system}
spec:
  interval: 1h
  chart: {spec: {chart: cilium, version: 1.2.3, sourceRef: {kind: HelmRepository, name: charts, namespace: flux-system}}}
  values: {pods: ['${SITE_MANAGEMENT_PODS}'], card: '${SITE_INTERFACE:=enp1s0}', boot: '${SITE_MANAGEMENT_ADDRESS_BOOT}', text: '$${SITE_ZONE}', api: {host: kubernetes, port: 7443, tries: 3}}
`,
		"site/kustomization.yaml": kustomize + "[site.yaml]}",
		"site/site.yaml":          "{apiVersion: v1, kind: ConfigMap, metadata: {name: site, namespace: flux-system}, data: {SITE_ZONE: k8s.example.org, SITE_MANAGEMENT_PODS: \"198.51.100.0\\n/25\", SITE_MANAGEMENT_ADDRESS_BOOT: 192.0.2.21}}",
	}
	text, err := os.ReadFile(hosttest.Program(t, flux))
	if err != nil {
		t.Fatal(err)
	}
	files["platform/flux/flux.yaml"] = string(text)
	maps.Copy(files, changes)
	return folder(t, files)
}

func folder(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// world is a cluster that has just been made: it has one machine, and no network. Whenever
// nautikon applies something, it does what the machines and controllers of a real one would.
type world struct {
	*clustertest.Server
	t        *testing.T
	c        cluster.Cluster
	commit   string            // the last one in the site's repository
	stuck    map[string]string // what never gets ready, and what it says about that
	kinds    string            // of objects that somebody looks after
	commands []string          // the ones that kubectl and helm got
}

// newWorld returns one that is to install the site's first machines.
func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{Server: clustertest.New(t), t: t, commit: commit, stuck: map[string]string{}, kinds: "nodes,daemonsets,deployments"}
	w.c = cluster.Cluster{
		Name: "the temporary cluster", Kubeconfig: w.Kubeconfig, Kubectl: w.Kubectl, Helm: hosttest.Program(t, host.Helm), Folder: t.TempDir(), Run: w.run,
		Repository: siteRepository(t, nil), Commit: commit, Of: "management", Services: []string{"installer"},
		Variables: map[string]string{"SITE_MANAGEMENT_ADDRESS_BOOT": "192.0.2.101"},
		Network:   map[string]any{"api": map[string]any{"host": "192.0.2.99", "port": 6443}},
		Key:       "the key\n", HostKey: hostKey,
	}
	node := map[string]any{"apiVersion": "v1", "kind": "Node", "metadata": map[string]any{"name": "temporary"}}
	w.Apply("kubelet", node)
	node["status"] = status{"conditions": conditions("False", "there is no network")}
	w.Reports(node)
	return w
}

type status = map[string]any

func conditions(ready, message string) []any {
	var all []any
	for _, kind := range []string{"Ready", "Available"} {
		all = append(all, status{"type": kind, "status": ready, "reason": "Test", "message": message, "lastTransitionTime": "2027-01-01T00:00:00Z"})
	}
	return all
}

// run runs kubectl and helm for somebody who has settings of their own.
func (w *world) run(ctx context.Context, c run.Cmd) error {
	w.commands = append(w.commands, filepath.Base(c.Args[0])+" "+strings.Join(c.Args[1:], " "))
	home := folder(w.t, map[string]string{
		".kube/kuberc":     `{"apiVersion": "kubectl.config.k8s.io/v1beta1", "kind": "Preference", "defaults": [{"command": "get", "options": [{"name": "selector", "default": "mine=yes"}]}]}`,
		"chart/Chart.yaml": "{apiVersion: v2, name: cilium, version: 1.2.3}", "chart/templates/all.yaml": chart,
	})
	if i := slices.Index(c.Args, "oci://charts.example.org/x/cilium"); i >= 0 && slices.Contains(c.Args, "--version=1.2.3") {
		c.Args[i] = filepath.Join(home, "chart")
	}
	c.Env = slices.Concat([]string{"HOME=" + home, "KUBECONFIG=/nowhere", "HELM_KUBECONTEXT=mine", "HELM_KUBEAPISERVER=https://192.0.2.9:6443", "HELM_KUBETOKEN=mine"}, c.Env)
	err := run.Run(ctx, c)
	if files, _ := filepath.Glob(filepath.Join(home, ".[ckl]*", "*")); len(files) != 1 { //nolint:errcheck // the pattern is right
		w.t.Errorf("%s leaves something in the user's home: %q", c.Args[:2], files)
	}
	if owner := slices.IndexFunc(c.Args, func(arg string) bool { return strings.HasPrefix(arg, "--field-manager=") }); err == nil && owner >= 0 {
		w.react(strings.TrimPrefix(c.Args[owner], "--field-manager="))
	}
	return err
}

// object is what the controllers of this world read of one.
type object struct {
	APIVersion, Kind string
	Metadata         struct {
		Name, Namespace string
		Generation      int
	}
	Spec struct {
		Replicas int
		Patches  []any
	}
}

func (w *world) objects(kinds string) (all []object) {
	w.t.Helper()
	var list struct{ Items []object }
	if err := json.Unmarshal([]byte(w.Do("get", kinds, "--all-namespaces", "--output=json")), &list); err != nil {
		w.t.Fatal(err)
	}
	return list.Items
}

// react does what follows after somebody has applied something.
func (w *world) react(owner string) {
	w.t.Helper()
	switch owner {
	case "kustomize-controller": // that was Flux, which needs its own kinds of objects
		w.Do("wait", "--for=condition=Established", "crd", "--all")
		w.kinds += ",gitrepositories,kustomizations"
	case "nautikon": // now Flux finds out what it has to do, and does it
		for _, o := range w.objects("kustomizations") {
			if o.Metadata.Name == "management" {
				w.fluxApplies(o.Spec.Patches)
			}
		}
	}
	var reports []any
	report := func(o object, now status) {
		reports = append(reports, map[string]any{
			"apiVersion": o.APIVersion, "kind": o.Kind, "status": now,
			"metadata": map[string]any{"name": o.Metadata.Name, "namespace": o.Metadata.Namespace},
		})
	}
	for _, o := range w.objects(w.kinds) {
		message, stuck := w.stuck[o.Metadata.Name]
		now := status{"conditions": conditions("True", "it runs")}
		if stuck {
			now["conditions"] = conditions("False", message)
		}
		if o.Kind != "Node" {
			now["observedGeneration"] = o.Metadata.Generation
		}
		switch o.Kind {
		case "DaemonSet":
			for _, count := range []string{"desiredNumberScheduled", "currentNumberScheduled", "updatedNumberScheduled", "numberReady", "numberAvailable"} {
				now[count] = 1
			}
			now["numberMisscheduled"] = 0
		case "Deployment":
			for _, count := range []string{"replicas", "updatedReplicas", "readyReplicas", "availableReplicas"} {
				now[count] = o.Spec.Replicas
			}
		case "GitRepository":
			now["artifact"] = status{"revision": "main@sha1:" + w.commit, "digest": "sha256:0", "path": "a", "url": "http://a", "lastUpdateTime": "2027-01-01T00:00:00Z"}
		case "Kustomization":
			now["lastAppliedRevision"] = "main@sha1:" + w.commit
		}
		report(o, now)
	}
	w.Reports(reports...)
}

// fluxApplies does what Flux does with the folder of the management cluster.
func (w *world) fluxApplies(patches []any) {
	w.t.Helper()
	to, err := filepath.Rel("/", w.c.Repository)
	if err != nil {
		w.t.Fatal(err)
	}
	text, err := json.Marshal(map[string]any{
		"apiVersion": "kustomize.config.k8s.io/v1beta1", "kind": "Kustomization", "patches": patches,
		"resources": []string{strings.Repeat("../", 20) + to + "/clusters/management"},
	})
	if err != nil {
		w.t.Fatal(err)
	}
	files := w.Do("kustomize", "--load-restrictor=LoadRestrictionsNone", folder(w.t, map[string]string{"kustomization.yaml": string(text)}))
	if _, err := w.Try(files, "apply", "--server-side", "--field-manager=kustomize-controller", "--filename=-"); err != nil {
		w.t.Fatal(err)
	}
}

// goes runs all steps, and returns what they print without the times.
func (w *world) goes() (string, error) {
	w.t.Helper()
	w.commands = nil
	all, err := w.c.Steps(w.t.Context())
	if err != nil {
		return "", err
	}
	var out strings.Builder
	err = steps.Run(w.t.Context(), &out, all)
	return regexp.MustCompile(`, in \d+m?\d*s`).ReplaceAllString(out.String(), ""), err
}

// want runs all steps and compares what they print.
func (w *world) want(want string) {
	w.t.Helper()
	if got, err := w.goes(); err != nil || got != want {
		w.t.Errorf("got\n%s\n%v\nwant\n%s", got, err, want)
	}
}

// has compares a part of an object in the cluster.
func (w *world) has(object, template, want string) {
	w.t.Helper()
	namespace := "flux-system"
	if strings.Contains(object, "cilium") {
		namespace = "kube-system"
	}
	if got := w.Do("get", object, "--namespace="+namespace, "--show-managed-fields", "--output="+template); got != want {
		w.t.Errorf("%s has\n%s\nwant\n%s", object, got, want)
	}
}

// appliedBy prints who has applied an object, without those who report its status.
const appliedBy = "go-template={{range .metadata.managedFields}}{{if not .subresource}}{{.manager}}{{end}}{{end}}"

func TestTheTemporaryCluster(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.want(`missing  the network of the temporary cluster: it is not there
made     the network of the temporary cluster
missing  Flux on the temporary cluster: helm-controller is not there
made     Flux on the temporary cluster
missing  the site's repository on the temporary cluster: it is not there
made     the site's repository on the temporary cluster
ok       site on the temporary cluster
ok       crds on the temporary cluster
ok       installer on the temporary cluster
`)

	// The network has the site's settings, apart from what is different on this cluster.
	w.has("configmap/cilium-config", "jsonpath={.data.values}", `{"api":{"host":"192.0.2.99","port":6443,"tries":3},"boot":"192.0.2.101","card":"enp1s0","pods":["198.51.100.0/25"],"text":"${SITE_ZONE}"}`)
	if pods := w.Do("get", "pods", "--all-namespaces", "--output=name"); pods != "" {
		t.Errorf("a hook has run: %s", pods)
	}
	// Flux takes over what it finds under its own names, and a later version can then also
	// remove something.
	w.has("daemonset/cilium", appliedBy, "helm-controller")
	w.has("deployment/source-controller", appliedBy, "kustomize-controller")

	w.has("secret/git-auth", "go-template={{range $name, $text := .data}}{{$name}}: {{base64decode $text}}\n{{end}}", "identity: the key\n\nknown_hosts: [192.0.2.1]:2222 "+hostKey)
	w.has("gitrepository/gitops", "jsonpath={.spec.url} {.spec.secretRef.name}", "ssh://git@192.0.2.1:2222/srv/git/gitops.git git-auth")
	w.has("kustomizations", "jsonpath={.items[*].metadata.name}", "crds installer management site")
	w.has("kustomization/installer", "jsonpath={.spec.postBuild}", `{"substitute":{"SITE_MANAGEMENT_ADDRESS_BOOT":"192.0.2.101"},"substituteFrom":[{"kind":"ConfigMap","name":"site","optional":false}]}`)
	w.has("kustomization/crds", "jsonpath={.spec.postBuild}", "")

	// The second time there is nothing to do.
	w.want(`ok       the network of the temporary cluster
ok       Flux on the temporary cluster
ok       the site's repository on the temporary cluster
ok       site on the temporary cluster
ok       crds on the temporary cluster
ok       installer on the temporary cluster
`)
	if i := slices.IndexFunc(w.commands, func(c string) bool { return !strings.Contains(c, " get ") && !strings.Contains(c, " kustomize ") }); i >= 0 {
		t.Errorf("it also runs %s", w.commands[i])
	}
}

// Each part tells what is the matter with it.
func TestWhatIsMissing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	all, err := w.c.Steps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	missing := func(step int, want string) {
		t.Helper()
		if got, err := all[step].Missing(ctx); err != nil || got != want {
			t.Errorf("%s: got %q, %v, want %q", all[step].Name, got, err, want)
		}
	}
	make := func(step int) {
		t.Helper()
		if err := all[step].Make(ctx); err != nil {
			t.Fatal(err)
		}
	}
	const network, controllers, source, crds, installer = 0, 1, 2, 4, 5

	w.stuck["temporary"] = "there is no network"
	make(network)
	key := w.Do("get", "secret", "cilium-ca", "--namespace=kube-system", "--output=jsonpath={.data.key}")
	missing(network, "the machine temporary is not ready: there is no network")
	w.Change("kube-system", "daemonset/cilium", status{"numberAvailable": 0})
	missing(network, "it runs on 0 of 1 machines")
	w.Change("kube-system", "daemonset/cilium", status{"numberAvailable": 1, "updatedNumberScheduled": 0})
	missing(network, "it runs on 0 of 1 machines")
	w.Change("kube-system", "daemonset/cilium", status{"desiredNumberScheduled": 0, "numberAvailable": 0})
	missing(network, "it runs on 0 of 0 machines")
	w.Change("kube-system", "daemonset/cilium", status{"observedGeneration": 0})
	missing(network, "it is not ready yet")
	// A run that was stopped here begins with it once more, and nothing starts again.
	delete(w.stuck, "temporary")
	make(network)
	missing(network, "")
	w.has("secret/cilium-ca", "jsonpath={.data.key}", key)
	w.has("daemonset/cilium", "jsonpath={.metadata.generation}", "1")
	// What somebody has tried out by hand doesn't stay.
	w.Do("set", "image", "daemonset/cilium", "agent=other", "--namespace=kube-system")
	make(network)
	w.has("daemonset/cilium", "jsonpath={.spec.template.spec.containers[0].image}", "cilium:1.2.3")

	missing(source, `kubectl: exit status 1
error: the server doesn't have a resource type "gitrepositories" in group "source.toolkit.fluxcd.io"`)
	w.stuck["helm-controller"] = "no room"
	make(controllers)
	missing(controllers, "helm-controller is not ready: no room")

	w.stuck["gitops"], w.stuck["installer"] = "the server refuses the key", "the image is broken"
	make(source)
	missing(source, "it is not ready: the server refuses the key")
	delete(w.stuck, "gitops")
	w.stuck["management"] = "there is a mistake in a file"
	make(source)
	missing(source, "it is not ready: there is a mistake in a file")
	delete(w.stuck, "management")
	make(source)
	missing(source, "")
	missing(installer, "it is not ready: the image is broken")
	w.Change("flux-system", "kustomization/installer", status{"observedGeneration": 0})
	missing(installer, "it is not ready yet")
	w.Do("delete", "kustomization", "installer", "--namespace=flux-system")
	missing(installer, "it is not there")
	// Flux gives up after the timeout, and then tries again. Without one it takes the interval.
	if all[installer].Within != 20*time.Minute || all[crds].Within != time.Hour {
		t.Errorf("it waits %s for the one, and %s for the other", all[installer].Within, all[crds].Within)
	}
}

// After a mistake in the repository somebody corrects it, and runs nautikon again.
func TestANewCommit(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	if got, err := w.goes(); err != nil {
		t.Fatal(got, err)
	}
	const asked = "--output=jsonpath={.metadata.annotations.reconcile\\.fluxcd\\.io/requestedAt}"
	before := w.Do("get", "gitrepository", "gitops", "--namespace=flux-system", asked)
	w.commit = "fedcba9876543210fedcba9876543210fedcba98"
	w.c.Commit = w.commit
	w.want(`ok       the network of the temporary cluster
ok       Flux on the temporary cluster
missing  the site's repository on the temporary cluster: Flux has not fetched the last commit yet
made     the site's repository on the temporary cluster
ok       site on the temporary cluster
ok       crds on the temporary cluster
ok       installer on the temporary cluster
`)
	if after := w.Do("get", "gitrepository", "gitops", "--namespace=flux-system", asked); before == "" || after == before {
		t.Errorf("Flux isn't asked to fetch it right away: %q, %q", before, after)
	}

	// Flux takes one after the other.
	all, err := w.c.Steps(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"management", "installer"} {
		w.Change("flux-system", "kustomization/"+name, status{"lastAppliedRevision": "main@sha1:" + commit})
	}
	for _, step := range []int{2, 5} {
		if got, err := all[step].Missing(t.Context()); err != nil || got != "Flux has not applied the last commit yet" {
			t.Errorf("%s: got %q, %v", all[step].Name, got, err)
		}
	}
}

// The management cluster gets everything, as it is in the repository.
func TestTheManagementCluster(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.c.Name, w.c.Services, w.c.Variables, w.c.Network = "the management cluster", nil, nil, nil
	// Everybody may read it.
	w.c.Repository = siteRepository(t, map[string]string{"clusters/management/seed/gitrepository.yaml": `
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: gitops, namespace: flux-system}
spec: {interval: 5m, url: 'https://git.example.org/gitops.git', ref: {branch: main}}
`})
	w.want(`missing  the network of the management cluster: it is not there
made     the network of the management cluster
missing  Flux on the management cluster: helm-controller is not there
made     Flux on the management cluster
missing  the site's repository on the management cluster: it is not there
made     the site's repository on the management cluster
ok       site on the management cluster
ok       cilium on the management cluster
ok       crds on the management cluster
ok       flux-system on the management cluster
ok       installer on the management cluster
ok       monitoring on the management cluster
`)
	w.has("configmap/cilium-config", "jsonpath={.data.values}", `{"api":{"host":"kubernetes","port":7443,"tries":3},"boot":"192.0.2.21","card":"enp1s0","pods":["198.51.100.0/25"],"text":"${SITE_ZONE}"}`)
	w.has("kustomization/management", "jsonpath={.spec.patches}", "")
	if secrets := w.Do("get", "secrets", "--namespace=flux-system", "--output=name"); secrets != "" {
		t.Errorf("it has %s", secrets)
	}
}

// The repository belongs to the people of the site, who can change everything in it.
func TestMistakesInTheRepository(t *testing.T) {
	t.Parallel()
	kubectl := hosttest.Program(t, host.Kubectl)
	for name, test := range map[string]struct{ file, old, new, want string }{
		"no such service":       {"clusters/management/kustomization.yaml", "installer.yaml, ", "", "clusters/management has no installer"},
		"no such dependency":    {"clusters/management/kustomization.yaml", "crds.yaml, ", "", "clusters/management has no crds, which installer needs"},
		"in a circle":           {"clusters/management/crds.yaml", "path: ./platform/crds", "path: ./platform/crds, dependsOn: [{name: installer}]", "in clusters/management crds and installer need each other"},
		"no network":            {"clusters/management/kustomization.yaml", "cilium.yaml, ", "", "clusters/management has no cilium"},
		"no Flux":               {"clusters/management/kustomization.yaml", "flux-system.yaml, ", "", "clusters/management has no flux-system"},
		"no such file":          {"platform/cilium/kustomization.yaml", "shared/cilium.yaml", "shared/other.yaml", "platform/shared/other.yaml"},
		"no such variable":      {"platform/shared/cilium.yaml", "SITE_MANAGEMENT_PODS", "SITE_OTHER", `platform/cilium: variable not set (strict mode): "SITE_OTHER"`},
		"no variables":          {"site/site.yaml", "name: site,", "name: other,", "site has no ConfigMap site"},
		"no release":            {"platform/cilium/kustomization.yaml", ", ../shared/cilium.yaml", "", "platform/cilium has no HelmRelease"},
		"no source":             {"platform/shared/cilium.yaml", "name: charts,", "name: other,", "platform/cilium has no HelmRepository other"},
		"another kind of chart": {"platform/cilium/source.yaml", "type: oci, url: 'oci:", "url: 'https:", "platform/cilium: nautikon only takes charts from an oci:// address, not from https://charts.example.org/x"},
		"no time":               {"clusters/management/installer.yaml", "timeout: 10m", "timeout: soon", `installer in clusters/management: time: invalid duration "soon"`},
		"no YAML":               {"clusters/management/seed/gitrepository.yaml", "metadata: {", "metadata: {{", "clusters/management/seed/gitrepository.yaml: "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := siteRepository(t, nil)
			path := filepath.Join(dir, filepath.FromSlash(test.file))
			text, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(text), test.old) {
				t.Fatal(string(text), err)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(text), test.old, test.new, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			c := cluster.Cluster{Name: "the temporary cluster", Kubectl: kubectl, Folder: t.TempDir(), Run: run.Run, Repository: dir, Of: "management", Services: []string{"installer"}}
			if _, err := c.Steps(t.Context()); err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(err.Error(), dir) {
				t.Errorf("got %v, want %s", err, test.want)
			}
		})
	}
}
