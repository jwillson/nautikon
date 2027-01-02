package repository

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/jwillson/nautikon/internal/site"
)

const header = "# Written by nautikon from the site file. Change the site file instead.\n"

// object is a part of a YAML file.
type object = map[string]any

// writeSite writes what belongs to the site. What fits in one value is a
// variable. The rest are whole files, which directories of the release read.
func writeSite(dir string, s *site.Site, values map[string]string, secrets map[string][]byte) error {
	files := map[string][]object{
		"site/kustomization.yaml": {{
			"apiVersion": "kustomize.config.k8s.io/v1beta1",
			"kind":       "Kustomization",
			"resources":  []string{"site.yaml"},
		}},
		"site/site.yaml": {{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata":   object{"name": "site", "namespace": "flux-system"},
			"data":       values,
		}},
		"site/storage/tiers.yaml":      {tiers(s)},
		"site/storage/volumes.yaml":    volumes(s),
		"site/platform/diskpools.yaml": diskPools(s),
	}
	for _, c := range s.InOrder() {
		files["clusters/"+c.Name+"/seed/gitrepository.yaml"] = []object{gitRepository(s)}
	}
	people, err := users(s)
	if err != nil {
		return err
	}
	plain := map[string]string{
		"site/platform/users.json":        people,
		"site/platform/admin.pub":         strings.Join(s.Admin.SSHKeys, "\n") + "\n",
		"own/platform/kustomization.yaml": own,
	}
	for name, documents := range files {
		text := bytes.NewBufferString(header)
		for i, document := range documents {
			if i > 0 {
				text.WriteString("---\n")
			}
			data, err := yaml.Dump(document)
			if err != nil {
				return err
			}
			text.Write(data)
		}
		plain[name] = text.String()
	}
	for name, data := range secrets {
		plain[name] = string(data)
	}
	for name, text := range plain {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// own lists what the site adds to the platform by itself: nothing yet.
const own = `# What this site adds to the platform by itself. This folder is yours: list your own files here.
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources: []
`

// users lists the people for the programs that make their accounts. Linux needs
// a group for everybody, and here each has their own, with the same number.
func users(s *site.Site) (string, error) {
	type user struct {
		Name   string     `json:"name"`
		UID    site.Count `json:"uid"`
		GID    site.Count `json:"gid"`
		Shell  string     `json:"shell"`
		SSHKey string     `json:"ssh_pubkey"`
	}
	all := make([]user, len(s.Users))
	for i, u := range s.Users {
		all[i] = user{u.Name, u.UID, u.UID, "/bin/bash", u.SSHKey}
	}
	data, err := json.MarshalIndent(all, "", "  ")
	return string(data) + "\n", err
}

// gitRepository tells Flux where the site's repository is. It can't be a
// variable, because Flux reads it before it has any.
func gitRepository(s *site.Site) object {
	url := s.URL("git")
	spec := object{"interval": "5m", "timeout": "60s", "url": url, "ref": object{"branch": "main"}}
	if strings.HasPrefix(url, "ssh:") { // everybody can read the others
		spec["secretRef"] = object{"name": "git-auth"}
	}
	return object{
		"apiVersion": "source.toolkit.fluxcd.io/v1",
		"kind":       "GitRepository",
		"metadata":   object{"name": "gitops", "namespace": "flux-system"},
		"spec":       spec,
	}
}

// device is the name in /dev/disk/by-id that a machine has for a disk of the
// host. It follows from the serial number that the machine's definition gives
// the disk.
func device(n int) string { return fmt.Sprintf("virtio-pt%d", n) }

// tiers describes the storage to the program on every storage machine.
func tiers(s *site.Site) object {
	clients := []string{}
	for _, m := range s.Clusters.Platform.Machines {
		if m.Role == site.Worker && m.StorageAddress.IsValid() {
			clients = append(clients, m.StorageAddress.String())
		}
	}
	described, drives := object{}, object{}
	for name, tier := range s.Clusters.Storage.Tiers {
		// A stripe is lost with one disk, so it doesn't pay for safe writes.
		durability, level := "sync", 1
		if tier.Protect == site.Stripe {
			durability, level = "async", 0
		}
		t := object{"durability": durability, "clients": clients}
		for _, m := range s.Clusters.Storage.Machines {
			switch {
			case m.Tier != name:
			case m.Role == site.Block:
				members := make([]string, len(m.Disks))
				for i := range members {
					members[i] = device(i)
				}
				t["lun"] = object{"node": m.Name, "portal": m.StorageAddress.String(), "array": object{"level": level, "members": members}}
			case m.Role == site.File:
				t["mds"] = object{"node": m.Name, "address": m.StorageAddress.String(), "export": "/export/" + name}
			}
		}
		described[name] = t
	}
	for i, m := range objectMachines(s) {
		drives[m.Name] = []object{{"name": "d0", "device": device(0), "label": fmt.Sprintf("san-obj%d-d0", i)}}
	}
	return object{"iqnPrefix": s.IQN(), "tiers": described, "objectDrives": object{"nodes": drives}}
}

func objectMachines(s *site.Site) []site.Machine {
	var machines []site.Machine
	for _, m := range s.Clusters.Storage.Machines {
		if m.Role == site.Object {
			machines = append(machines, m)
		}
	}
	return machines
}

// volumes gives every server of the object store the disk of one machine. The
// store knows its disks by their position, so server 0 always gets the first.
func volumes(s *site.Site) []object {
	var all []object
	for i, m := range objectMachines(s) {
		all = append(all, object{
			"apiVersion": "v1",
			"kind":       "PersistentVolume",
			"metadata": object{
				"name":   fmt.Sprintf("san-object-obj-%d-d0", i),
				"labels": object{"app.kubernetes.io/part-of": "san-object"},
			},
			"spec": object{
				// Nothing reads the size, and a claim could never follow a
				// larger disk. The store uses all of the disk.
				"capacity":                      object{"storage": "1Gi"},
				"accessModes":                   []string{"ReadWriteOnce"},
				"persistentVolumeReclaimPolicy": "Retain",
				"storageClassName":              "san-object-drive",
				"volumeMode":                    "Filesystem",
				"local":                         object{"path": "/var/lib/san-object/d0/data"},
				"claimRef":                      object{"namespace": "san-object", "name": fmt.Sprintf("data-rustfs-%d", i)},
				"nodeAffinity": object{"required": object{"nodeSelectorTerms": []object{{
					"matchExpressions": []object{{"key": "kubernetes.io/hostname", "operator": "In", "values": []string{m.Name}}},
				}}}},
			},
		})
	}
	return all
}

// diskPools gives Mayastor every disk of the platform's machines.
func diskPools(s *site.Site) []object {
	var all []object
	for _, m := range s.Clusters.Platform.Machines {
		for i := range m.Disks {
			all = append(all, object{
				"apiVersion": "openebs.io/v1beta3",
				"kind":       "DiskPool",
				"metadata":   object{"name": fmt.Sprintf("%s-d%d", m.Name, i), "namespace": "openebs"},
				"spec":       object{"node": m.Name, "disks": []string{"/dev/disk/by-id/" + device(i)}},
			})
		}
	}
	return all
}
