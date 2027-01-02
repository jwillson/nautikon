// Package cluster gives a cluster on which nothing runs yet its network and Flux, from the
// files in the site's repository. Flux then brings everything else.
package cluster

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/fluxcd/pkg/envsubst"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/steps"
)

// Cluster is one that runs Kubernetes, and nothing else yet.
type Cluster struct {
	Name          string   // in the names of the steps
	Kubeconfig    string   // the file that lets nautikon in
	Kubectl, Helm string   // the programs
	Folder        string   // in which they may leave something
	Run           run.Func // runs them

	Repository string            // a folder with a copy of the site's repository
	Commit     string            // the one that the copy has
	Of         string            // the cluster whose files there it gets
	Services   []string          // the ones of its Flux Kustomizations that it gets, with what they depend on. nil for all
	Variables  map[string]string // the site's variables that have another value here
	Network    map[string]any    // the network's settings that have another value here

	Key     string // the ssh key that reads the repository
	HostKey string // the public ssh key of the repository's server
}

// Flux's controllers know what they have applied themselves by these names. What nautikon
// applies for them has the same ones. With another name, a field that a later version leaves
// out would stay, because it would also belong to somebody else.
const (
	helmController      = "helm-controller"
	kustomizeController = "kustomize-controller"
)

// Steps returns what the cluster gets, one after the other.
func (c Cluster) Steps(ctx context.Context) ([]steps.Step, error) {
	all, err := c.build(ctx, c.files())
	if err != nil {
		return nil, err
	}
	objects, err := parse(all)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.files(), err)
	}
	services, err := c.services(objects)
	if err != nil {
		return nil, err
	}
	network, err := c.network(ctx, objects)
	if err != nil {
		return nil, err
	}
	flux, err := c.flux(ctx, objects)
	if err != nil {
		return nil, err
	}
	source, err := c.source(objects, services)
	if err != nil {
		return nil, err
	}
	made := []steps.Step{network, flux, source}
	for _, s := range services {
		name := text(s, "metadata", "name")
		limit, err := time.ParseDuration(cmp.Or(text(s, "spec", "timeout"), text(s, "spec", "interval")))
		if err != nil {
			return nil, fmt.Errorf("%s in %s: %w", name, c.files(), err)
		}
		made = append(made, steps.Step{
			Name:    name + " on " + c.Name,
			Missing: c.look("flux-system", fluxKinds, func(o []any) string { return applied(o, name) }),
			Make:    func(context.Context) error { return nil }, // Flux does
			Within:  2 * limit,                                  // it gives up after that time, and then tries again
		})
	}
	return made, nil
}

// files is the folder with what the cluster gets.
func (c Cluster) files() string { return "clusters/" + c.Of }

// services returns the Flux Kustomizations that the cluster gets, each one after those that
// it needs.
func (c Cluster) services(all []any) (sorted []any, err error) {
	names := c.Services
	if names == nil {
		for _, o := range all {
			names = append(names, text(o, "metadata", "name"))
		}
	}
	const begun, done = 1, 2
	state := map[string]int{}
	var add func(name, by string) error
	add = func(name, by string) error {
		o := find(all, "Kustomization", name)
		switch {
		case o == nil && by != "":
			return fmt.Errorf("%s has no %s, which %s needs", c.files(), name, by)
		case o == nil:
			return fmt.Errorf("%s has no %s", c.files(), name)
		case state[name] == begun:
			return fmt.Errorf("in %s %s and %s need each other", c.files(), by, name)
		case state[name] == done:
			return nil
		}
		state[name] = begun
		for _, d := range list(o, "spec", "dependsOn") {
			if err := add(text(d, "name"), name); err != nil {
				return err
			}
		}
		state[name] = done
		sorted = append(sorted, o)
		return nil
	}
	for _, name := range names {
		if err := add(name, ""); err != nil {
			return nil, err
		}
	}
	return sorted, nil
}

// folder returns the path of one of the Flux Kustomizations, and what is in there.
func (c Cluster) folder(ctx context.Context, all []any, name string) (folder, files string, err error) {
	o := find(all, "Kustomization", name)
	if o == nil {
		return "", "", fmt.Errorf("%s has no %s", c.files(), name)
	}
	folder = path.Clean(text(o, "spec", "path"))
	files, err = c.build(ctx, folder)
	return folder, files, err
}

// network is the step without which no other pod can start. Flux finds it there, and takes
// it over.
func (c Cluster) network(ctx context.Context, all []any) (steps.Step, error) {
	variables, err := c.variables(ctx, all)
	if err != nil {
		return steps.Step{}, err
	}
	folder, files, err := c.folder(ctx, all, "cilium")
	if err != nil {
		return steps.Step{}, err
	}
	files, err = envsubst.Eval(files, func(name string) (string, bool) { value, ok := variables[name]; return value, ok })
	if err != nil {
		return steps.Step{}, fmt.Errorf("%s: %w", folder, err)
	}
	objects, err := parse(files)
	if err != nil {
		return steps.Step{}, fmt.Errorf("%s: %w", folder, err)
	}
	release := find(objects, "HelmRelease", "cilium")
	if release == nil {
		return steps.Step{}, fmt.Errorf("%s has no HelmRelease cilium", folder)
	}
	chart := at(release, "spec", "chart", "spec")
	from := text(chart, "sourceRef", "name")
	source := find(objects, "HelmRepository", from)
	if source == nil {
		return steps.Step{}, fmt.Errorf("%s has no HelmRepository %s", folder, from)
	}
	address := text(source, "spec", "url")
	if !strings.HasPrefix(address, "oci://") {
		return steps.Step{}, fmt.Errorf("%s: nautikon only takes charts from an oci:// address, not from %s", folder, address)
	}
	settings, err := json.Marshal(merge(at(release, "spec", "values"), c.Network))
	if err != nil {
		return steps.Step{}, err
	}
	return steps.Step{
		Name: "the network of " + c.Name,
		Missing: c.look("kube-system", "daemonsets,nodes", func(objects []any) string {
			agents := find(objects, "DaemonSet", "cilium")
			if agents == nil {
				return "it is not there"
			}
			if at(agents, "status", "observedGeneration") != at(agents, "metadata", "generation") {
				return "it is not ready yet"
			}
			wanted := number(agents, "status", "desiredNumberScheduled")
			if runs := min(number(agents, "status", "updatedNumberScheduled"), number(agents, "status", "numberAvailable")); wanted == 0 || runs < wanted {
				return fmt.Sprintf("it runs on %d of %d machines", runs, wanted)
			}
			for _, o := range objects {
				if text(o, "kind") != "Node" {
					continue
				}
				if why := lacks("the machine "+text(o, "metadata", "name"), o, "Ready"); why != "" {
					return why
				}
			}
			return ""
		}),
		Make: func(ctx context.Context) error {
			var manifest bytes.Buffer
			err := c.Run(ctx, run.Cmd{
				Args: []string{
					c.Helm, "template", "cilium", strings.TrimSuffix(address, "/") + "/" + text(chart, "chart"), "--version=" + text(chart, "version"),
					"--kubeconfig=" + c.Kubeconfig, "--namespace=" + text(release, "metadata", "namespace"), "--values=-", "--include-crds", "--no-hooks",
					// The chart looks for the keys that it has made before, and a run that was
					// stopped can have left some of its objects.
					"--dry-run=server", "--take-ownership",
				},
				Env: []string{
					"KUBECACHEDIR=" + c.Folder, "HELM_CONFIG_HOME=" + c.Folder, "HELM_CACHE_HOME=" + c.Folder, "HELM_DATA_HOME=" + c.Folder,
					// These would lead to another cluster.
					"HELM_KUBECONTEXT=", "HELM_KUBEAPISERVER=", "HELM_KUBETOKEN=", "HELM_KUBEASUSER=", "HELM_KUBEASGROUPS=",
					"HELM_KUBECAFILE=", "HELM_KUBETLS_SERVER_NAME=", "HELM_KUBEINSECURE_SKIP_TLS_VERIFY=",
				},
				Stdin: bytes.NewReader(settings), Stdout: &manifest,
			})
			if err != nil {
				return err
			}
			return c.apply(ctx, helmController, &manifest)
		},
		Within: 10 * time.Minute,
	}, nil
}

// variables returns what Flux puts into the files, as it does it.
func (c Cluster) variables(ctx context.Context, all []any) (map[string]string, error) {
	folder, files, err := c.folder(ctx, all, "site")
	if err != nil {
		return nil, err
	}
	objects, err := parse(files)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", folder, err)
	}
	site := find(objects, "ConfigMap", "site")
	if site == nil {
		return nil, fmt.Errorf("%s has no ConfigMap site", folder)
	}
	variables := map[string]string{}
	data, _ := at(site, "data").(map[string]any)
	for name := range data {
		variables[name] = strings.ReplaceAll(text(data, name), "\n", "")
	}
	for name, value := range c.Variables {
		variables[name] = value
	}
	return variables, nil
}

// flux is the step that brings Flux's controllers, which then also look after themselves.
func (c Cluster) flux(ctx context.Context, all []any) (steps.Step, error) {
	folder, files, err := c.folder(ctx, all, "flux-system")
	if err != nil {
		return steps.Step{}, err
	}
	objects, err := parse(files)
	if err != nil {
		return steps.Step{}, fmt.Errorf("%s: %w", folder, err)
	}
	return steps.Step{
		Name: "Flux on " + c.Name,
		Missing: c.look("flux-system", "deployments", func(there []any) string {
			for _, o := range objects {
				if text(o, "kind") != "Deployment" {
					continue
				}
				name := text(o, "metadata", "name")
				if why := lacks(name, find(there, "Deployment", name), "Available"); why != "" {
					return why
				}
			}
			return ""
		}),
		Make: func(ctx context.Context) error {
			return c.apply(ctx, kustomizeController, strings.NewReader(files))
		},
		Within: 10 * time.Minute,
	}, nil
}

const fluxKinds = "gitrepositories.source.toolkit.fluxcd.io,kustomizations.kustomize.toolkit.fluxcd.io"

// source is the step that tells Flux where the site's repository is, and what of it is for
// this cluster.
func (c Cluster) source(all, services []any) (steps.Step, error) {
	repository, err := c.file("gitrepository.yaml")
	if err != nil {
		return steps.Step{}, err
	}
	root, err := c.file("root-kustomization.yaml")
	if err != nil {
		return steps.Step{}, err
	}
	patches, err := c.patches(all, services)
	if err != nil {
		return steps.Step{}, err
	}
	if patches != nil {
		root = merge(root, map[string]any{"spec": map[string]any{"patches": patches}})
	}
	objects := []any{root}
	if address, err := url.Parse(text(repository, "spec", "url")); err != nil {
		return steps.Step{}, err
	} else if address.Scheme == "ssh" {
		objects = append(objects, map[string]any{
			"apiVersion": "v1", "kind": "Secret",
			"metadata":   map[string]any{"name": text(repository, "spec", "secretRef", "name"), "namespace": text(repository, "metadata", "namespace")},
			"stringData": map[string]any{"identity": c.Key, "known_hosts": knownhosts.Normalize(address.Host) + " " + c.HostKey},
		})
	}
	return steps.Step{
		Name: "the site's repository on " + c.Name,
		Missing: c.look("flux-system", fluxKinds, func(there []any) string {
			fetched := find(there, "GitRepository", text(repository, "metadata", "name"))
			if why := lacks("it", fetched, "Ready"); why != "" {
				return why
			}
			if !strings.HasSuffix(text(fetched, "status", "artifact", "revision"), ":"+c.Commit) {
				return "Flux has not fetched the last commit yet"
			}
			return applied(there, text(root, "metadata", "name"))
		}),
		Make: func(ctx context.Context) error {
			// Otherwise Flux only looks for a new commit every few minutes.
			now := map[string]any{"metadata": map[string]any{"annotations": map[string]any{"reconcile.fluxcd.io/requestedAt": time.Now().Format(time.RFC3339Nano)}}}
			data, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "List", "items": append(objects, merge(repository, now))})
			if err != nil {
				return err
			}
			return c.apply(ctx, "nautikon", bytes.NewReader(data))
		},
		Within: 5 * time.Minute,
	}, nil
}

// patches returns what this cluster changes in the files that it gets: it leaves out some
// services, and has other values for some variables.
func (c Cluster) patches(all, services []any) ([]any, error) {
	var others, with []string
	for _, o := range all {
		name := text(o, "metadata", "name")
		switch {
		case find(services, "Kustomization", name) == nil:
			others = append(others, name)
		case at(o, "spec", "postBuild") != nil:
			with = append(with, name)
		}
	}
	if len(c.Variables) == 0 {
		with = nil
	}
	var patches []any
	for _, p := range []struct {
		names  []string
		change map[string]any
	}{
		{others, map[string]any{"$patch": "delete"}},
		{with, map[string]any{"spec": map[string]any{"postBuild": map[string]any{"substitute": c.Variables}}}},
	} {
		if len(p.names) == 0 {
			continue
		}
		// The target says for which ones it is, and not the name in the patch.
		patch, err := json.Marshal(merge(map[string]any{"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization", "metadata": map[string]any{"name": "any"}}, p.change))
		if err != nil {
			return nil, err
		}
		target := map[string]any{"group": "kustomize.toolkit.fluxcd.io", "kind": "Kustomization", "name": strings.Join(p.names, "|")}
		patches = append(patches, map[string]any{"target": target, "patch": string(patch)})
	}
	return patches, nil
}

// applied says what a Flux Kustomization lacks until all of it runs, as it is in the last
// commit that Flux has.
func applied(there []any, name string) string {
	o := find(there, "Kustomization", name)
	if why := lacks("it", o, "Ready"); why != "" {
		return why
	}
	from := find(there, "GitRepository", text(o, "spec", "sourceRef", "name"))
	if at(o, "status", "lastAppliedRevision") != at(from, "status", "artifact", "revision") {
		return "Flux has not applied the last commit yet"
	}
	return ""
}

// look returns how a step finds out what is missing. While the cluster doesn't answer, that
// is the answer: it can be starting, or about to change its leader.
func (c Cluster) look(namespace, kinds string, missing func([]any) string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		var out bytes.Buffer
		err := c.kubectl(ctx, nil, &out, "get", kinds, "--namespace="+namespace, "--output=json")
		if exit, ok := errors.AsType[*run.ExitError](err); ok {
			return exit.Message, nil
		}
		if err != nil {
			return "", err
		}
		var found any
		if err := json.Unmarshal(out.Bytes(), &found); err != nil {
			return "", err
		}
		return missing(list(found, "items")), nil
	}
}

// apply brings objects into the cluster, in the name of who looks after them.
func (c Cluster) apply(ctx context.Context, owner string, objects io.Reader) error {
	return c.kubectl(ctx, objects, nil, "apply", "--server-side", "--force-conflicts", "--field-manager="+owner, "--filename=-")
}

// kubectl runs it without the settings of whoever runs nautikon.
func (c Cluster) kubectl(ctx context.Context, in io.Reader, out io.Writer, args ...string) error {
	return c.Run(ctx, run.Cmd{
		Args: append([]string{c.Kubectl, "--kubeconfig=" + c.Kubeconfig}, args...),
		Env:  []string{"KUBECACHEDIR=" + c.Folder, "KUBERC=off"}, Stdin: in, Stdout: out,
	})
}
