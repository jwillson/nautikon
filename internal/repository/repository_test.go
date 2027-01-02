package repository

import (
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/jwillson/nautikon/internal/site"
)

// example reads the example site file, after the replacements.
func example(t *testing.T, oldnew ...string) *site.Site {
	t.Helper()
	path := filepath.Join(t.TempDir(), "site.yaml")
	text := strings.NewReplacer(oldnew...).Replace(string(site.Example))
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := site.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// release writes the files of a release, and returns its folder.
func release(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"clusters/management", "clusters/storage", "clusters/platform", "platform", "node-image"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// write makes the repository without secrets.
func write(s *site.Site, release, to string) error {
	_, err := Write(s, release, nil, to)
	return err
}

// files returns every file in a folder.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	found := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		found[filepath.ToSlash(name)] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestVariables(t *testing.T) {
	got := Variables(example(t, "{s3: 192.0.2.89}", "{s3: 192.0.2.89, slurm-login: 192.0.2.94}"))
	want := map[string]string{
		"SITE_NAME":            "example",
		"SITE_ZONE":            "k8s.example.org",
		"SITE_ADMIN":           "admin",
		"SITE_HOST":            "192.0.2.2",
		"SITE_NETWORK":         "192.0.2.0/24",
		"SITE_STORAGE_NETWORK": "198.51.100.0/24",
		"SITE_GIT_URL":         "ssh://git@192.0.2.1/srv/git/gitops.git",
		"SITE_ALERTS_URL":      "http://192.0.2.1:9095",
		"SITE_NTFY_URL":        "http://192.0.2.12:2586",
		"SITE_NTFY_PREFIX":     "example",
		"SITE_UNSEAL_URL":      "https://192.0.2.12:8200",

		"SITE_STORAGE_NETWORK_PODS_FIRST": "198.51.100.160",
		"SITE_STORAGE_NETWORK_PODS_LAST":  "198.51.100.191",
		"SITE_STORAGE_NETWORK_FIXED":      "198.51.100.192/29",

		"SITE_MANAGEMENT_NAME":                "management",
		"SITE_STORAGE_NAME":                   "storage",
		"SITE_PLATFORM_NAME":                  "platform",
		"SITE_MANAGEMENT_API":                 "192.0.2.44",
		"SITE_MANAGEMENT_PODS":                "198.18.0.0/18",
		"SITE_MANAGEMENT_SERVICES":            "198.18.64.0/20",
		"SITE_MANAGEMENT_NODES":               "192.0.2.41,192.0.2.42,192.0.2.43",
		"SITE_MANAGEMENT_ADDRESS_BOOT":        "192.0.2.45",
		"SITE_MANAGEMENT_ADDRESS_FILES":       "192.0.2.46",
		"SITE_MANAGEMENT_ADDRESS_BOOT_SOURCE": "192.0.2.47",

		"SITE_STORAGE_API":                 "192.0.2.84",
		"SITE_STORAGE_PODS":                "198.18.128.0/18",
		"SITE_STORAGE_SERVICES":            "198.18.192.0/20",
		"SITE_STORAGE_NODES":               "192.0.2.81,192.0.2.85,192.0.2.87,192.0.2.90,192.0.2.91,192.0.2.92",
		"SITE_STORAGE_FILES_HOME":          "198.51.100.87",
		"SITE_STORAGE_FILES_SCRATCH":       "198.51.100.87",
		"SITE_STORAGE_ADDRESS_S3":          "192.0.2.89",
		"SITE_STORAGE_ADDRESS_SLURM_LOGIN": "192.0.2.94",

		"SITE_PLATFORM_API":             "192.0.2.64",
		"SITE_PLATFORM_PODS":            "198.19.0.0/18",
		"SITE_PLATFORM_SERVICES":        "198.19.64.0/20",
		"SITE_PLATFORM_NODES":           "192.0.2.61,192.0.2.65",
		"SITE_PLATFORM_POOL_FIRST":      "192.0.2.70",
		"SITE_PLATFORM_POOL_LAST":       "192.0.2.79",
		"SITE_PLATFORM_ADDRESS_GATEWAY": "192.0.2.70",

		"SITE_PLATFORM_ADDRESS_SLURM_LOGIN": "192.0.2.71",
	}
	if !maps.Equal(got, want) {
		t.Errorf("got\n%v\nwant\n%v", got, want)
	}
}

// It installs the management cluster, which already has its own addresses by then.
func TestTemporaryVariables(t *testing.T) {
	s := example(t)
	got, all := TemporaryVariables(s), Variables(s)
	want := map[string]string{
		"SITE_MANAGEMENT_ADDRESS_BOOT":        "192.0.2.253",
		"SITE_MANAGEMENT_ADDRESS_BOOT_SOURCE": "192.0.2.252",
		"SITE_MANAGEMENT_ADDRESS_FILES":       "192.0.2.251",
	}
	if !maps.Equal(got, want) {
		t.Errorf("got\n%v\nwant\n%v", got, want)
	}
	for name := range got {
		if all[name] == "" {
			t.Errorf("the release knows no %s", name)
		}
	}
}

func TestScratchFilesGoToTheirOwnTierIfThereIsOne(t *testing.T) {
	s := example(t)
	file := s.Clusters.Storage.Machines[2]
	file.Tier = "scratch"
	if err := file.StorageAddress.UnmarshalText([]byte("198.51.100.88")); err != nil {
		t.Fatal(err)
	}
	s.Clusters.Storage.Machines = append(s.Clusters.Storage.Machines, file)
	got := Variables(s)
	if got["SITE_STORAGE_FILES_SCRATCH"] != "198.51.100.88" || got["SITE_STORAGE_FILES_HOME"] != "198.51.100.87" {
		t.Errorf("got %v", got)
	}
}

func TestThePhonesKeepTheirTopics(t *testing.T) {
	s := example(t, "services:\n  gateway", "services:\n  alerts_prefix: ops\n  gateway")
	if got := Variables(s)["SITE_NTFY_PREFIX"]; got != "ops" {
		t.Errorf("got %q", got)
	}
}

func TestServicesThatTheSiteHas(t *testing.T) {
	s := example(t)
	s.Services.Gateway = site.Address{}
	s.Services.Existing = map[site.Service]string{"git": "ssh://git@git.example.org/a", "alerts": "https://alerts.example.org/ntfy/"}
	want := map[string]string{
		"SITE_GIT_URL":    "ssh://git@git.example.org/a",
		"SITE_NTFY_URL":   "https://alerts.example.org/ntfy", // the release adds the slash
		"SITE_ALERTS_URL": "http://192.0.2.12:9095",          // without a gateway, the keeper has the watchdog
		"SITE_UNSEAL_URL": "https://192.0.2.12:8200",
	}
	got := Variables(s)
	for name, value := range want {
		if got[name] != value {
			t.Errorf("%s is %q, want %q", name, got[name], value)
		}
	}
	s.Services.Existing["watchdog"] = "https://watchdog.example.org"
	if got := Variables(s)["SITE_ALERTS_URL"]; got != "https://watchdog.example.org" {
		t.Errorf("got %q", got)
	}
}

// A release that needs the value must be refused, not get an empty one.
func TestWhatASiteDoesNotHaveIsNoVariable(t *testing.T) {
	s := example(t)
	s.Network.Storage.Network = site.Network{}
	got := Variables(s)
	for _, name := range []string{"SITE_STORAGE_NETWORK", "SITE_STORAGE_NETWORK_PODS_FIRST", "SITE_STORAGE_NETWORK_FIXED"} {
		if value, ok := got[name]; ok {
			t.Errorf("%s is %q", name, value)
		}
	}
}

func TestWriteCopiesTheReleaseAndAddsTheSite(t *testing.T) {
	in := map[string]string{
		"clusters/platform/site.yaml": "a: 1\n",
		"platform/dns/zone.yaml":      "zone: ${SITE_ZONE}\n",
		"node-image/packages":         "nfs-common\n", // what ktistes adds to the image of the machines
	}
	from := release(t, in)
	// Not a part of the release: another site's values, and git's own files.
	for _, name := range []string{"site", "own", ".git"} {
		if err := os.Mkdir(filepath.Join(from, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(from, name, "site.yaml"), []byte("SITE_ZONE: other.example.net\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	to := filepath.Join(t.TempDir(), "repository")
	s := example(t)
	if err := write(s, from, to); err != nil {
		t.Fatal(err)
	}
	got := files(t, to)
	for name, text := range in {
		if got[name] != text {
			t.Errorf("%s is %q, want %q", name, got[name], text)
		}
	}
	want := []string{"clusters/management/seed/gitrepository.yaml", "clusters/platform/seed/gitrepository.yaml",
		"clusters/platform/site.yaml", "clusters/storage/seed/gitrepository.yaml", "node-image/packages", "own/platform/kustomization.yaml", "platform/dns/zone.yaml", "site/kustomization.yaml",
		"site/platform/admin.pub", "site/platform/diskpools.yaml", "site/platform/users.json", "site/site.yaml", "site/storage/tiers.yaml", "site/storage/volumes.yaml"}
	if names := slices.Sorted(maps.Keys(got)); !slices.Equal(names, want) {
		t.Errorf("got %v, want %v", names, want)
	}

	var values struct {
		Kind     string
		Metadata struct{ Name, Namespace string }
		Data     map[string]string
	}
	if err := yaml.Load([]byte(got["site/site.yaml"]), &values); err != nil {
		t.Fatal(err)
	}
	if values.Kind != "ConfigMap" || values.Metadata.Name != "site" || values.Metadata.Namespace != "flux-system" {
		t.Errorf("got %s %v", values.Kind, values.Metadata)
	}
	if !maps.Equal(values.Data, Variables(s)) {
		t.Errorf("got %v", values.Data)
	}
}

func TestTwoSitesShareNoValue(t *testing.T) {
	from := release(t, map[string]string{"platform/dns/zone.yaml": "zone: ${SITE_ZONE}\napi: ${SITE_PLATFORM_API}\n"})
	sites := []*site.Site{
		example(t),
		example(t, "name: example\n", "name: second\n", "k8s.example.org", "cloud.example.net", "tier: home", "tier: data", "home: {protect", "data: {protect",
			"name: platform  #", "name: compute  #", "  storage:\n    api", "  storage:\n    name: depot\n    api",
			"  management:\n", "  management:\n    name: control\n",
			"storage-", "depot-", "platform-", "compute-", "management-", "control-", "user: admin", "user: operator", "alice", "carol", "uid: 2001", "uid: 3001",
			"192.0.2.", "203.0.113.", "203.0.113.", "192.0.2.", "198.51.100.", "198.18.7.", "198.18.", "240.0.", "198.19.", "240.1."),
	}
	var written []map[string]string
	for _, s := range sites {
		to := filepath.Join(t.TempDir(), "repository")
		if err := write(s, from, to); err != nil {
			t.Fatal(err)
		}
		written = append(written, files(t, to))
	}
	for i, s := range sites {
		other := written[1-i]
		for _, c := range s.InOrder() {
			for _, m := range c.Machines {
				for file, text := range other {
					if strings.Contains(text, m.Name) {
						t.Errorf("%s of %s is in the other site's %s", m.Name, s.Name, file)
					}
				}
			}
		}
		for _, u := range s.Users {
			if text := other["site/platform/users.json"]; strings.Contains(text, u.Name) {
				t.Errorf("%s of %s is in the other site's users.json", u.Name, s.Name)
			}
		}
		for name, value := range Variables(s) {
			for file, text := range other {
				if strings.Contains(text, ": "+value+"\n") {
					t.Errorf("%s of %s, %s, is in the other site's %s", name, s.Name, value, file)
				}
			}
		}
	}
}

func TestAReleaseThatNeedsMoreThanTheSiteHas(t *testing.T) {
	from := release(t, map[string]string{
		"platform/a.yaml": "# ${SITE_COMMENT}\nzone: ${SITE_ZONE}\nntp: ${SITE_NTP}\n",
		"platform/b.conf": "x\nkeeper ${SITE_KEEPERS}:443\n",
		"platform/c.yaml": "a: ${SITE_COLOR:=red}\nb: $${SITE_ESCAPED}\nc: ${OTHER}\n",
		"platform/d.md":   "Use ${SITE_ANYTHING}.\n",
	})
	to := filepath.Join(t.TempDir(), "repository")
	err := write(example(t), from, to)
	const want = `platform/a.yaml:3: the release needs SITE_NTP, and the site file gives no such value
platform/b.conf:2: the release needs SITE_KEEPERS, and the site file gives no such value`
	if err == nil || err.Error() != want {
		t.Errorf("got\n%v\nwant\n%s", err, want)
	}
	if left, err := os.ReadDir(filepath.Dir(to)); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v, %v", left, err)
	}
}

func TestWriteNeverTouchesAFolderThatIsThere(t *testing.T) {
	to := t.TempDir()
	err := write(example(t), release(t, nil), to)
	if err == nil || !strings.Contains(err.Error(), "exists already") {
		t.Errorf("got %v", err)
	}
	if got := files(t, to); len(got) != 0 {
		t.Errorf("got %v", got)
	}
}

func TestAFolderThatIsNoRelease(t *testing.T) {
	for _, part := range []string{"clusters", "platform", "node-image", "clusters/storage"} {
		from := release(t, nil)
		if err := os.RemoveAll(filepath.Join(from, part)); err != nil {
			t.Fatal(err)
		}
		err := write(example(t), from, filepath.Join(t.TempDir(), "repository"))
		if err == nil || !strings.Contains(err.Error(), "has no folder "+part+", so it is not a release") {
			t.Errorf("got %v", err)
		}
	}
}

func TestALinkIsRefused(t *testing.T) {
	from := release(t, nil)
	if err := os.Symlink("/etc/passwd", filepath.Join(from, "platform", "link")); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	err := write(example(t), from, filepath.Join(parent, "repository"))
	if err == nil || !strings.Contains(err.Error(), "platform/link is not an ordinary file") {
		t.Errorf("got %v", err)
	}
	if left, err := os.ReadDir(parent); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v, %v", left, err)
	}
}

func TestAScriptStaysExecutable(t *testing.T) {
	from := release(t, map[string]string{"node-image/scripts/10.sh": "#!/bin/sh\n", "node-image/packages": "nfs-common\n"})
	if err := os.Chmod(filepath.Join(from, "node-image", "scripts", "10.sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(t.TempDir(), "repository")
	if err := write(example(t), from, to); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"scripts/10.sh": true, "packages": false} {
		info, err := os.Stat(filepath.Join(to, "node-image", name))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode()&0o100 != 0; got != want {
			t.Errorf("%s can be run: %t, want %t", name, got, want)
		}
	}
}

// written renders the example and returns one file, without its first line.
func written(t *testing.T, s *site.Site, name string) string {
	t.Helper()
	to := filepath.Join(t.TempDir(), "repository")
	if err := write(s, release(t, nil), to); err != nil {
		t.Fatal(err)
	}
	text, ok := strings.CutPrefix(files(t, to)[name], header)
	if !ok {
		t.Errorf("%s doesn't say who wrote it", name)
	}
	return text
}

// same compares two YAML texts by what they mean.
func same(t *testing.T, got, want string) {
	t.Helper()
	var texts [2]string
	for i, text := range []string{got, want} {
		var documents []any
		if err := yaml.Load([]byte(text), &documents, yaml.WithAllDocuments()); err != nil {
			t.Fatalf("%v in\n%s", err, text)
		}
		data, err := yaml.Dump(documents)
		if err != nil {
			t.Fatal(err)
		}
		texts[i] = string(data)
	}
	if texts[0] != texts[1] {
		t.Errorf("got\n%s\nwant\n%s", texts[0], texts[1])
	}
}

func TestTiers(t *testing.T) {
	const want = `
iqnPrefix: iqn.2027-01.org.example.k8s.storage
tiers:
  home:
    durability: sync
    lun: {node: storage-block-0, portal: 198.51.100.85, array: {level: 1, members: [virtio-pt0, virtio-pt1]}}
    mds: {node: storage-file-0, address: 198.51.100.87, export: /export/home}
    clients: [198.51.100.65]
objectDrives:
  nodes:
    storage-object-0: [{name: d0, device: virtio-pt0, label: san-obj0-d0}]
    storage-object-1: [{name: d0, device: virtio-pt0, label: san-obj1-d0}]
    storage-object-2: [{name: d0, device: virtio-pt0, label: san-obj2-d0}]
`
	same(t, written(t, example(t), "site/storage/tiers.yaml"), want)

	stripe := strings.NewReplacer("sync", "async", "level: 1", "level: 0").Replace(want)
	same(t, written(t, example(t, "protect: mirror", "protect: stripe"), "site/storage/tiers.yaml"), stripe)
}

func TestVolumes(t *testing.T) {
	var want strings.Builder
	for _, n := range []string{"0", "1", "2"} {
		want.WriteString(strings.ReplaceAll(`---
apiVersion: v1
kind: PersistentVolume
metadata:
  name: san-object-obj-INDEX-d0
  labels: {app.kubernetes.io/part-of: san-object}
spec:
  capacity: {storage: 1Gi}
  accessModes: [ReadWriteOnce]
  persistentVolumeReclaimPolicy: Retain
  storageClassName: san-object-drive
  volumeMode: Filesystem
  local: {path: /var/lib/san-object/d0/data}
  claimRef: {namespace: san-object, name: data-rustfs-INDEX}
  nodeAffinity:
    required:
      nodeSelectorTerms:
        - matchExpressions:
            - {key: kubernetes.io/hostname, operator: In, values: [storage-object-INDEX]}
`, "INDEX", n))
	}
	same(t, written(t, example(t), "site/storage/volumes.yaml"), want.String())
}

func TestDiskPools(t *testing.T) {
	same(t, written(t, example(t), "site/platform/diskpools.yaml"), `
apiVersion: openebs.io/v1beta3
kind: DiskPool
metadata: {name: platform-worker-0-d0, namespace: openebs}
spec:
  node: platform-worker-0
  disks: [/dev/disk/by-id/virtio-pt0]
`)
}

func TestPeople(t *testing.T) {
	s := example(t)
	s.Users = append(s.Users, site.User{Name: "bob", UID: 2002})
	to := filepath.Join(t.TempDir(), "repository")
	if err := write(s, release(t, nil), to); err != nil {
		t.Fatal(err)
	}
	got := files(t, to)
	want := `[
  {"name": "alice", "uid": 2001, "gid": 2001, "shell": "/bin/bash", "ssh_pubkey": "` + s.Users[0].SSHKey + `"},
  {"name": "bob", "uid": 2002, "gid": 2002, "shell": "/bin/bash", "ssh_pubkey": ""}
]
`
	// JSON is YAML too.
	same(t, got["site/platform/users.json"], want)
	if !json.Valid([]byte(got["site/platform/users.json"])) {
		t.Errorf("not JSON: %s", got["site/platform/users.json"])
	}
	if keys := strings.Join(s.Admin.SSHKeys, "\n") + "\n"; got["site/platform/admin.pub"] != keys {
		t.Errorf("got %q, want %q", got["site/platform/admin.pub"], keys)
	}

	// The release goes through the list, so no users is an empty list.
	s.Users = nil
	to = filepath.Join(t.TempDir(), "repository")
	if err := write(s, release(t, nil), to); err != nil {
		t.Fatal(err)
	}
	if text := files(t, to)["site/platform/users.json"]; text != "[]\n" {
		t.Errorf("got %q", text)
	}
}

func TestThePlaceForWhatTheSiteAdds(t *testing.T) {
	to := filepath.Join(t.TempDir(), "repository")
	if err := write(example(t), release(t, nil), to); err != nil {
		t.Fatal(err)
	}
	text := files(t, to)["own/platform/kustomization.yaml"]
	same(t, text, "{apiVersion: kustomize.config.k8s.io/v1beta1, kind: Kustomization, resources: []}")
	if strings.Contains(text, "Change the site file instead") {
		t.Errorf("it is the site's to change, and says: %s", text)
	}
}

func TestWhereFluxFindsTheRepository(t *testing.T) {
	for _, test := range []struct{ name, services, want, key string }{
		{"on the gateway", "", "ssh://git@192.0.2.1/srv/git/gitops.git", "  secretRef: {name: git-auth}\n"},
		{"on the site's own server", "  existing: {git: 'ssh://git@git.example.org/platform.git'}\n  git_host_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICeOTAUHd09ihGvavRve0oOCLmaOjApzeP89v7etgMOJ\n", "ssh://git@git.example.org/platform.git", "  secretRef: {name: git-auth}\n"},
		{"where everybody can read it", "  existing: {git: 'https://git.example.org/platform.git'}\n", "https://git.example.org/platform.git", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := example(t, "services:\n  gateway", "services:\n"+test.services+"  gateway")
			if got := Variables(s)["SITE_GIT_URL"]; got != test.want {
				t.Errorf("SITE_GIT_URL is %s, want %s", got, test.want)
			}
			for _, cluster := range []string{"management", "storage", "platform"} {
				same(t, written(t, s, "clusters/"+cluster+"/seed/gitrepository.yaml"), `
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: gitops, namespace: flux-system}
spec:
  interval: 5m
  timeout: 60s
  url: `+test.want+`
  ref: {branch: main}
`+test.key)
			}
		})
	}
}

// A site's own repository has the layout of a release, with its values.
func TestTheAddressOfAnotherSiteStaysBehind(t *testing.T) {
	const name = "clusters/platform/seed/gitrepository.yaml"
	from := release(t, map[string]string{name: "url: ssh://git@other.example.net/a.git\n", "clusters/platform/seed/root-kustomization.yaml": "a: 1\n"})
	to := filepath.Join(t.TempDir(), "repository")
	if err := write(example(t), from, to); err != nil {
		t.Fatal(err)
	}
	got := files(t, to)
	if strings.Contains(got[name], "other.example.net") || !strings.Contains(got[name], "192.0.2.1") {
		t.Errorf("got %s", got[name])
	}
	if got["clusters/platform/seed/root-kustomization.yaml"] != "a: 1\n" {
		t.Error("the release's own file is not there")
	}
}

func TestTheSecretsAndWhatIsStillMissing(t *testing.T) {
	from := release(t, map[string]string{
		"platform/a/kustomization.yaml": "# - ../../site/platform/comment.yaml\nresources:\n  - ../../site/storage/san-ca.sops.yaml\n  - ../../site/storage/volumes.yaml\n  - ../other/a.yaml\n",
		"platform/b/kustomization.yaml": "files:\n  - ca.crt=../../site/platform/unsealer-ca.crt\n  - x=../../site/platform/unsealer-ca.crt\n  - ../../site/management/bmc-ca.crt\n",
		"platform/c/README.md":          "See ../../site/platform/readme.txt\n",
	})
	to := filepath.Join(t.TempDir(), "repository")
	missing, err := Write(example(t), from, map[string][]byte{"site/storage/san-ca.sops.yaml": []byte("encrypted")}, to)
	if err != nil {
		t.Fatal(err)
	}
	if got := files(t, to)["site/storage/san-ca.sops.yaml"]; got != "encrypted" {
		t.Errorf("got %q", got)
	}
	if want := []string{"site/management/bmc-ca.crt", "site/platform/unsealer-ca.crt"}; !slices.Equal(missing, want) {
		t.Errorf("missing %v, want %v", missing, want)
	}
}

func TestAReleaseWithoutACluster(t *testing.T) {
	from := release(t, nil)
	if err := os.Remove(filepath.Join(from, "clusters", "storage")); err != nil {
		t.Fatal(err)
	}
	err := write(example(t), from, filepath.Join(t.TempDir(), "repository"))
	if err == nil || !strings.Contains(err.Error(), "has no folder clusters/storage, so it is not a release") {
		t.Errorf("got %v", err)
	}
}
