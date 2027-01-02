package clustertest

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jwillson/nautikon/internal/kube"
)

type fields = map[string]any

// The groups of the objects that Cluster API and Tinkerbell look after.
const (
	clusters  = "cluster.x-k8s.io/v1beta2"
	bootstrap = "bootstrap.cluster.x-k8s.io/v1beta2"
	planes    = "controlplane.cluster.x-k8s.io/v1beta2"
	infra     = "infrastructure.cluster.x-k8s.io/v1beta1"
	tinker    = "tinkerbell.org/v1alpha1"
	rufio     = "bmc.tinkerbell.org/v1alpha1"
)

// For returns the server for a test within another one.
func (s *Server) For(t *testing.T) *Server {
	another := *s
	another.t = t
	return &another
}

// ask talks to the server without kubectl, which needs much longer.
func (s *Server) ask(method, path, contentType string, body any) (answer any) {
	s.t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		s.t.Fatal(err)
	}
	r, err := http.NewRequestWithContext(s.t.Context(), method, s.URL+path, bytes.NewReader(data))
	if err != nil {
		s.t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer token")
	r.Header.Set("Content-Type", contentType)
	response, err := s.client.Do(r)
	if err != nil {
		s.t.Fatal(err)
	}
	data, err = io.ReadAll(response.Body)
	if err := response.Body.Close(); err != nil {
		s.t.Fatal(err)
	}
	if err != nil {
		s.t.Fatal(err)
	}
	if method == http.MethodGet && response.StatusCode == http.StatusNotFound {
		return nil
	}
	if response.StatusCode == http.StatusTooManyRequests { // it knows this kind of object only since a moment ago
		time.Sleep(100 * time.Millisecond)
		return s.ask(method, path, contentType, body)
	}
	if response.StatusCode >= http.StatusMultipleChoices {
		s.t.Fatalf("%s %s: %s", method, path, data)
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		s.t.Fatal(err)
	}
	return answer
}

// path returns where the server has the objects of a kind, or one of them.
func path(apiVersion, kind, namespace string, name ...string) string {
	root, plural := "/apis/", strings.ToLower(kind)
	if apiVersion == "v1" {
		root = "/api/"
	}
	if kind != "Hardware" {
		plural += "s"
	}
	if kind == "Namespace" {
		return root + strings.Join(append([]string{apiVersion, plural}, name...), "/")
	}
	return root + strings.Join(append([]string{apiVersion, "namespaces", namespace, plural}, name...), "/")
}

// List returns the objects of a kind, each with its kind.
func (s *Server) List(apiVersion, kind, namespace string) (all []fields) {
	s.t.Helper()
	for _, o := range kube.List(s.ask(http.MethodGet, path(apiVersion, kind, namespace), "application/json", nil), "items") {
		all = append(all, kube.Merge(o, fields{"apiVersion": apiVersion, "kind": kind}))
	}
	return all
}

// Set makes or changes an object, like Apply, or its status.
func (s *Server) Set(owner string, o fields, part ...string) fields {
	s.t.Helper()
	where := path(kube.Text(o, "apiVersion"), kube.Text(o, "kind"), kube.Text(o, "metadata", "namespace"), append([]string{kube.Text(o, "metadata", "name")}, part...)...)
	return kube.Merge(s.ask(http.MethodPatch, where+"?force=true&fieldManager="+url.QueryEscape(owner), "application/apply-patch+yaml", o), nil)
}

// change changes some fields of an object, like a controller that has read it before.
func (s *Server) change(o, changes fields, part ...string) fields {
	s.t.Helper()
	where := path(kube.Text(o, "apiVersion"), kube.Text(o, "kind"), kube.Text(o, "metadata", "namespace"), append([]string{kube.Text(o, "metadata", "name")}, part...)...)
	return kube.Merge(s.ask(http.MethodPatch, where+"?fieldManager=manager", "application/merge-patch+json", changes), nil)
}

// Installing plays Cluster API and Tinkerbell for the cluster in a namespace, as they are when
// nothing goes wrong. Each call is one step on the way, and it says whether there was one.
func (s *Server) Installing(namespace string) bool {
	s.t.Helper()
	found := s.List(clusters, "Cluster", namespace)
	if len(found) == 0 {
		return false
	}
	c := installing{Server: s, namespace: namespace, cluster: found[0]}
	if kube.At(c.cluster, "spec", "paused") == true {
		c.pausing(true)
		return c.did
	}
	c.pausing(false)
	for _, o := range slices.Concat(c.list(infra, "TinkerbellCluster"), c.list(planes, "KubeadmControlPlane"), c.list(clusters, "MachineDeployment"),
		c.list(infra, "TinkerbellMachineTemplate"), c.list(bootstrap, "KubeadmConfigTemplate")) {
		c.owned(o, c.cluster)
	}
	c.machines()
	return c.did
}

// installing is what they know while they do something.
type installing struct {
	*Server
	namespace string
	cluster   fields
	did       bool
}

func (c *installing) list(apiVersion, kind string) []fields {
	return c.List(apiVersion, kind, c.namespace)
}

// find returns the object with a name, or nil.
func (c *installing) find(apiVersion, kind, name string) fields {
	for _, o := range c.list(apiVersion, kind) {
		if kube.Text(o, "metadata", "name") == name {
			return o
		}
	}
	return nil
}

// says sets the status of an object, if it has another one.
func (c *installing) says(o fields, who string, status fields) {
	now, _ := kube.At(o, "status").(fields)
	for name, value := range status {
		if name == "conditions" {
			if !slices.ContainsFunc(kube.List(o, "status", "conditions"), func(there any) bool { return reflect.DeepEqual(there, kube.List(status, "conditions")[0]) }) {
				now = nil
			}
		} else if fmt.Sprint(now[name]) != fmt.Sprint(value) {
			now = nil
		}
		if now == nil {
			c.Set(who, fields{"apiVersion": o["apiVersion"], "kind": o["kind"], "metadata": fields{"name": kube.Text(o, "metadata", "name"), "namespace": c.namespace}, "status": status}, "status")
			c.did = true
			return
		}
	}
}

func condition(kind, status, message string) []any {
	return []any{fields{"type": kind, "status": status, "reason": "Test", "message": message, "lastTransitionTime": "2027-01-01T00:00:00Z"}}
}

// resting is what a controller notes when it sees whether the cluster is paused. That is never
// its only note.
func resting(paused, runs string) fields {
	return fields{"conditions": slices.Concat(condition("Paused", paused, ""), condition("Running", runs, ""))}
}

// pausing makes all objects say whether their cluster is paused. Cluster API and CAPT only
// see that when they look at an object.
func (c *installing) pausing(paused bool) {
	for _, kind := range [][2]string{
		{clusters, "Cluster"}, {clusters, "MachineDeployment"}, {clusters, "MachineSet"}, {clusters, "Machine"}, {planes, "KubeadmControlPlane"},
		{bootstrap, "KubeadmConfig"}, {infra, "TinkerbellCluster"}, {infra, "TinkerbellMachine"},
	} {
		for _, o := range c.list(kind[0], kind[1]) {
			version, overlooks := c.Overlooks[kind[1]]
			if paused && (!overlooks || version != "" && version != kube.Text(o, "metadata", "resourceVersion")) {
				c.says(o, "pausing", resting("True", "False"))
				continue
			}
			c.says(o, "pausing", resting("False", "True"))
			if paused {
				c.Overlooks[kind[1]] = kube.Text(c.find(kind[0], kind[1], kube.Text(o, "metadata", "name")), "metadata", "resourceVersion")
			}
		}
	}
}

// owned makes one object belong to another.
func (c *installing) owned(o, owner fields) {
	for _, there := range kube.List(o, "metadata", "ownerReferences") {
		if kube.Text(there, "uid") == kube.Text(owner, "metadata", "uid") {
			return
		}
	}
	c.change(o, fields{"metadata": fields{"ownerReferences": []any{reference(owner)}}})
	c.did = true
}

func reference(owner fields) fields {
	return fields{
		"apiVersion": owner["apiVersion"], "kind": owner["kind"], "name": kube.Text(owner, "metadata", "name"), "uid": kube.Text(owner, "metadata", "uid"),
		"controller": true, "blockOwnerDeletion": true,
	}
}

// new makes an object that belongs to another one.
func (c *installing) new(apiVersion, kind, name string, owner fields, more fields) fields {
	c.did = true
	return c.Set("capi", kube.Merge(fields{"apiVersion": apiVersion, "kind": kind, "metadata": fields{"name": name, "namespace": c.namespace, "ownerReferences": []any{reference(owner)}}}, more))
}

// machines makes the control planes, one after the other, and then the workers.
func (c *installing) machines() {
	all := c.list(clusters, "Machine")
	ready, there := 0, 0
	for _, m := range all {
		if c.install(m) {
			ready++
		}
		if kube.At(m, "metadata", "labels", "cluster.x-k8s.io/control-plane") != nil {
			there++
		}
	}
	plane := c.list(planes, "KubeadmControlPlane")[0]
	wanted := kube.Number(plane, "spec", "replicas")
	deployments := c.list(clusters, "MachineDeployment")
	for _, d := range deployments {
		name := kube.Text(d, "metadata", "name")
		set := c.find(clusters, "MachineSet", name+"-1")
		switch {
		case ready == 0: // they need a control plane
		case set == nil:
			c.new(clusters, "MachineSet", name+"-1", d, fields{"spec": fields{
				"clusterName": kube.At(d, "spec", "clusterName"), "replicas": 1, "selector": kube.At(d, "spec", "selector"), "template": kube.At(d, "spec", "template"),
			}})
		case c.find(clusters, "Machine", name+"-1-1") == nil:
			c.machine(name+"-1-1", set, kube.At(set, "spec", "template"), name, name)
		}
	}
	if there < wanted && ready == len(all) {
		name := kube.Text(plane, "metadata", "name")
		c.machine(fmt.Sprintf("%s-%d", name, there), plane, fields{
			"metadata": fields{"labels": fields{"cluster.x-k8s.io/control-plane": ""}},
			"spec":     fields{"clusterName": kube.Text(c.cluster, "metadata", "name"), "version": kube.At(plane, "spec", "version")},
		}, "", name)
	}
	available := "False"
	if ready == wanted+len(deployments) {
		available = "True"
	}
	c.says(c.cluster, "capi", fields{"conditions": condition("Available", available, fmt.Sprintf("%d machines are ready", ready)), "observedGeneration": kube.Number(c.cluster, "metadata", "generation")})
}

// machine makes a machine from a template, with what it needs to start.
func (c *installing) machine(name string, owner fields, template any, settings, disk string) {
	m := c.new(clusters, "Machine", name, owner, kube.Merge(template, fields{
		"metadata": fields{"finalizers": []any{"machine.cluster.x-k8s.io"}},
		"spec": fields{
			"bootstrap":         fields{"configRef": fields{"apiGroup": "bootstrap.cluster.x-k8s.io", "kind": "KubeadmConfig", "name": name}, "dataSecretName": name},
			"infrastructureRef": fields{"apiGroup": "infrastructure.cluster.x-k8s.io", "kind": "TinkerbellMachine", "name": name},
		},
	}))
	spec := kube.At(c.list(planes, "KubeadmControlPlane")[0], "spec", "kubeadmConfigSpec")
	if settings != "" {
		spec = kube.At(c.find(bootstrap, "KubeadmConfigTemplate", settings), "spec", "template", "spec")
	}
	config := c.new(bootstrap, "KubeadmConfig", name, m, fields{"spec": spec})
	c.new("v1", "Secret", name, config, fields{
		"type": "cluster.x-k8s.io/secret", "data": fields{"value": base64.StdEncoding.EncodeToString([]byte("#cloud-config for " + name))},
	})
	c.new(infra, "TinkerbellMachine", name, m, fields{
		"metadata": fields{"finalizers": []any{"infrastructure.cluster.x-k8s.io/tinkerbellmachine"}},
		"spec":     kube.At(c.find(infra, "TinkerbellMachineTemplate", disk), "spec", "template", "spec"),
	})
}

const (
	ownerLabel  = "v1alpha1.tinkerbell.org/ownerName"
	provisioned = "v1alpha1.tinkerbell.org/provisioned"
)

// install does the next thing for a machine, and says whether it is ready.
func (c *installing) install(m fields) bool {
	name := kube.Text(m, "metadata", "name")
	t := c.find(infra, "TinkerbellMachine", name)
	hardware := c.hardware(name, t)
	its := kube.Text(hardware, "metadata", "name")
	if kube.Text(hardware, "metadata", "annotations", provisioned) != "true" {
		c.workflow(name, t, hardware)
		return false
	}
	if id := "tinkerbell://" + c.namespace + "/" + its; kube.Text(m, "spec", "providerID") != id {
		c.change(t, fields{"spec": fields{"providerID": id, "hardwareName": its}})
		c.change(m, fields{"spec": fields{"providerID": id}})
		c.did = true
		return false
	}
	c.says(m, "capi", fields{"nodeRef": fields{"name": its}, "conditions": condition("Ready", "True", ""), "observedGeneration": kube.Number(m, "metadata", "generation")})
	return true
}

// hardware returns the one that a machine has, or gives it one that fits.
func (c *installing) hardware(machine string, t fields) fields {
	all := c.list(tinker, "Hardware")
	for _, h := range all {
		if kube.Text(h, "metadata", "labels", ownerLabel) == machine {
			return h
		}
	}
	wanted, _ := kube.At(kube.List(t, "spec", "hardwareAffinity", "required")[0], "labelSelector", "matchLabels").(fields)
	for _, h := range all {
		if kube.Text(h, "metadata", "labels", ownerLabel) != "" {
			continue
		}
		fits := true
		for label, value := range wanted {
			fits = fits && kube.At(h, "metadata", "labels", label) == value
		}
		if fits {
			c.did = true
			return c.change(h, fields{
				"metadata": fields{"labels": fields{ownerLabel: machine, "v1alpha1.tinkerbell.org/ownerNamespace": c.namespace}, "finalizers": []any{"infrastructure.cluster.x-k8s.io/tinkerbellmachine"}},
				"spec":     fields{"userData": "#cloud-config for " + machine},
			})
		}
	}
	c.t.Fatalf("there is no hardware for %s", machine)
	return nil
}

// workflow is the installation of a machine. It gets one state further.
func (c *installing) workflow(name string, t, hardware fields) {
	w := c.find(tinker, "Workflow", name)
	if w == nil {
		c.new(tinker, "Workflow", name, t, fields{"spec": fields{"templateRef": name, "hardwareRef": kube.Text(hardware, "metadata", "name")}})
		return
	}
	next := map[string]string{"": "PREPARING", "PREPARING": "PENDING", "PENDING": "RUNNING", "RUNNING": "POST", "POST": "SUCCESS"}[kube.Text(w, "status", "state")]
	netboot := func(allowed bool) fields {
		cards := kube.List(hardware, "spec", "interfaces")
		return fields{"spec": fields{"interfaces": []any{kube.Merge(cards[0], fields{"netboot": fields{"allowPXE": allowed}})}}}
	}
	its := kube.Text(hardware, "metadata", "name")
	if next == "PENDING" && c.Stumbles[its] > 0 {
		c.Stumbles[its]--
		job := c.new(rufio, "Job", "customboot-preparing-"+name, w, fields{"spec": fields{
			"machineRef": fields{"name": its, "namespace": c.namespace}, "tasks": []any{fields{"powerAction": "off"}, fields{"powerAction": "on"}},
		}})
		c.says(job, "rufio", fields{"conditions": []any{fields{"type": "Failed", "status": "True", "message": "the task exists already"}}})
		c.says(w, "tinkerbell", fields{"state": "FAILED", "conditions": []any{fields{"type": "BootJobFailed", "status": "True", "reason": "Error", "message": "job failed"}}})
		return
	}
	switch next {
	case "PREPARING":
		c.change(hardware, netboot(true))
	case "SUCCESS":
		c.change(hardware, kube.Merge(netboot(false), fields{"metadata": fields{"annotations": fields{provisioned: "true"}}}))
	}
	c.says(w, "tinkerbell", fields{"state": next})
}
