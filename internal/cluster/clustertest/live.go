package clustertest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/run"
)

// flux is what the project publishes, and what a release has in platform/flux.
var flux = host.Download{
	Name:    "Flux 2.9.3",
	URL:     "https://github.com/fluxcd/flux2/releases/download/v2.9.3/install.yaml",
	SHA256:  "aa0bd71dbc4bed916b9cafa850c4618f341c74c580832c613dca04a067ee7281",
	Program: "flux.yaml",
}

// Kustomize is the start of a file for kustomize. What follows is a list.
const Kustomize = "{apiVersion: kustomize.config.k8s.io/v1beta1, kind: Kustomization, resources: "

// Service returns a Kustomization of Flux's, which brings a folder into a cluster.
func Service(name, path, more string) string {
	return `apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: ` + name + `, namespace: flux-system}
spec: {interval: 30m, timeout: 10m, prune: false, sourceRef: {kind: GitRepository, name: gitops}, path: ./` + path + more + "}\n"
}

// Release returns the files that a release has for the network and Flux, in platform/cilium
// and platform/flux.
func Release(t *testing.T) map[string]string {
	t.Helper()
	text, err := os.ReadFile(hosttest.Program(t, flux))
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"platform/flux/kustomization.yaml":   Kustomize + "[flux.yaml]}",
		"platform/flux/flux.yaml":            string(text),
		"platform/cilium/kustomization.yaml": Kustomize + "[source.yaml, ../shared/cilium.yaml]}",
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
	}
}

// SmallRelease returns the folder of a release with the least that it takes.
func SmallRelease(t *testing.T) string {
	t.Helper()
	files := Release(t)
	files["platform/a/a.yaml"] = "zone: ${SITE_ZONE}\n"
	files["node-image/packages"] = "nfs-common\n"
	for _, name := range []string{"storage", "platform"} {
		files["clusters/"+name+"/kustomization.yaml"] = Kustomize + "[]}"
	}
	files["clusters/management/seed/root-kustomization.yaml"] = Service("management", "clusters/management", "")
	var all []string
	for name, path := range map[string]string{
		"site": "site", "cilium": "platform/cilium", "flux-system": "platform/flux", "monitoring": "platform/a",
		"capt": "platform/a", "capi-bootstrap-kubeadm": "platform/a", "capi-control-plane-kubeadm": "platform/a", "tinkerbell": "platform/a",
	} {
		more := ", dependsOn: [{name: site}], postBuild: {substituteFrom: [{kind: ConfigMap, name: site}]}"
		if name == "site" {
			more = ""
		}
		files["clusters/management/"+name+".yaml"] = Service(name, path, more)
		all = append(all, name+".yaml")
	}
	files["clusters/management/kustomization.yaml"] = Kustomize + "[" + strings.Join(all, ", ") + "]}"
	return Folder(t, files)
}

// chart is the one that the release names. It makes a key, and keeps the one that is there.
const chart = `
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

// Folder returns a new folder with these files.
func Folder(t *testing.T, files map[string]string) string {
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

// Live is a cluster that has just been made: it has one machine, and no network. Whenever
// somebody applies something with Run, it does what the machines and controllers of a real
// one would.
type Live struct {
	*Server
	Repository string            // a folder with what Flux finds on the site's git server
	Commit     string            // the last one there
	Stuck      map[string]string // what never gets ready, and what it says about that
	Commands   []string          // the ones that kubectl and helm got

	kinds string // of objects that somebody looks after
}

// NewLive starts one.
func NewLive(t *testing.T) *Live {
	t.Helper()
	return New(t).Live("temporary")
}

// Live gives a server a machine with this name.
func (s *Server) Live(machine string) *Live {
	s.t.Helper()
	l := &Live{Server: s, Stuck: map[string]string{}, kinds: "nodes,daemonsets,deployments"}
	node := map[string]any{"apiVersion": "v1", "kind": "Node", "metadata": map[string]any{"name": machine}}
	l.Apply("kubelet", node)
	node["status"] = status{"conditions": conditions("False", "there is no network")}
	l.Reports(node)
	return l
}

type status = map[string]any

func conditions(ready, message string) []any {
	var all []any
	for _, kind := range []string{"Ready", "Available"} {
		all = append(all, status{"type": kind, "status": ready, "reason": "Test", "message": message, "lastTransitionTime": "2027-01-01T00:00:00Z"})
	}
	return all
}

// Run runs kubectl and helm for somebody who has settings of their own.
func (l *Live) Run(ctx context.Context, c run.Cmd) error {
	l.Commands = append(l.Commands, filepath.Base(c.Args[0])+" "+strings.Join(c.Args[1:], " "))
	home := Folder(l.t, map[string]string{
		".kube/kuberc":     `{"apiVersion": "kubectl.config.k8s.io/v1beta1", "kind": "Preference", "defaults": [{"command": "get", "options": [{"name": "selector", "default": "mine=yes"}]}]}`,
		"chart/Chart.yaml": "{apiVersion: v2, name: cilium, version: 1.2.3}", "chart/templates/all.yaml": chart,
	})
	if i := slices.Index(c.Args, "oci://charts.example.org/x/cilium"); i >= 0 && slices.Contains(c.Args, "--version=1.2.3") {
		c.Args[i] = filepath.Join(home, "chart")
	}
	c.Env = slices.Concat([]string{"HOME=" + home, "KUBECONFIG=/nowhere", "HELM_KUBECONTEXT=mine", "HELM_KUBEAPISERVER=https://192.0.2.9:6443", "HELM_KUBETOKEN=mine"}, c.Env)
	err := run.Run(ctx, c)
	if files, _ := filepath.Glob(filepath.Join(home, ".[ckl]*", "*")); len(files) != 1 { //nolint:errcheck // the pattern is right
		l.t.Errorf("%s leaves something in the user's home: %q", c.Args[:2], files)
	}
	if owner := slices.IndexFunc(c.Args, func(arg string) bool { return strings.HasPrefix(arg, "--field-manager=") }); err == nil && owner >= 0 {
		l.react(strings.TrimPrefix(c.Args[owner], "--field-manager="))
	}
	return err
}

// object is what the controllers read of one.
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

func (l *Live) objects(kinds string) (all []object) {
	l.t.Helper()
	var list struct{ Items []object }
	if err := json.Unmarshal([]byte(l.Do("get", kinds, "--all-namespaces", "--output=json")), &list); err != nil {
		l.t.Fatal(err)
	}
	return list.Items
}

// react does what follows after somebody has applied something.
func (l *Live) react(owner string) {
	l.t.Helper()
	switch owner {
	case "kustomize-controller": // that was Flux, which needs its own kinds of objects
		l.Do("wait", "--for=condition=Established", "crd", "--all")
		l.kinds += ",gitrepositories,kustomizations"
	case "nautikon": // now Flux finds out what it has to do, and does it
		for _, o := range l.objects("kustomizations") {
			if o.Metadata.Name == "management" {
				l.fluxApplies(o.Spec.Patches)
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
	for _, o := range l.objects(l.kinds) {
		message, stuck := l.Stuck[o.Metadata.Name]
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
			now["artifact"] = status{"revision": "main@sha1:" + l.Commit, "digest": "sha256:0", "path": "a", "url": "http://a", "lastUpdateTime": "2027-01-01T00:00:00Z"}
		case "Kustomization":
			now["lastAppliedRevision"] = "main@sha1:" + l.Commit
		}
		report(o, now)
	}
	l.Reports(reports...)
}

// fluxApplies does what Flux does with the folder of the management cluster.
func (l *Live) fluxApplies(patches []any) {
	l.t.Helper()
	to, err := filepath.Rel("/", l.Repository)
	if err != nil {
		l.t.Fatal(err)
	}
	text, err := json.Marshal(map[string]any{
		"apiVersion": "kustomize.config.k8s.io/v1beta1", "kind": "Kustomization", "patches": patches,
		"resources": []string{strings.Repeat("../", 20) + to + "/clusters/management"},
	})
	if err != nil {
		l.t.Fatal(err)
	}
	files := l.Do("kustomize", "--load-restrictor=LoadRestrictionsNone", Folder(l.t, map[string]string{"kustomization.yaml": string(text)}))
	if _, err := l.Try(files, "apply", "--server-side", "--field-manager=kustomize-controller", "--filename=-"); err != nil {
		l.t.Fatal(err)
	}
}
