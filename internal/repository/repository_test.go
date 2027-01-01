package repository

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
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
	for _, name := range []string{"clusters", "platform"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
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
		"SITE_ZONE":            "platform.example.org",
		"SITE_ADMIN":           "admin",
		"SITE_HOST":            "192.0.2.2",
		"SITE_GATEWAY":         "192.0.2.1",
		"SITE_KEEPER":          "192.0.2.12",
		"SITE_NETWORK":         "192.0.2.0/24",
		"SITE_STORAGE_NETWORK": "198.51.100.0/24",

		"SITE_STORAGE_NETWORK_PODS_FIRST": "198.51.100.160",
		"SITE_STORAGE_NETWORK_PODS_LAST":  "198.51.100.191",
		"SITE_STORAGE_NETWORK_FIXED":      "198.51.100.192/29",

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
		"SITE_STORAGE_NODES":               "192.0.2.81,192.0.2.85,192.0.2.87,192.0.2.90",
		"SITE_STORAGE_FILES_HOME":          "198.51.100.87",
		"SITE_STORAGE_ADDRESS_S3":          "192.0.2.89",
		"SITE_STORAGE_ADDRESS_SLURM_LOGIN": "192.0.2.94",

		"SITE_PLATFORM_API":             "192.0.2.64",
		"SITE_PLATFORM_PODS":            "198.19.0.0/18",
		"SITE_PLATFORM_SERVICES":        "198.19.64.0/20",
		"SITE_PLATFORM_NODES":           "192.0.2.61,192.0.2.65",
		"SITE_PLATFORM_POOL_FIRST":      "192.0.2.70",
		"SITE_PLATFORM_POOL_LAST":       "192.0.2.79",
		"SITE_PLATFORM_ADDRESS_GATEWAY": "192.0.2.70",
	}
	if !maps.Equal(got, want) {
		t.Errorf("got\n%v\nwant\n%v", got, want)
	}
}

// A release that needs the value must be refused, not get an empty one.
func TestWhatASiteDoesNotHaveIsNoVariable(t *testing.T) {
	s := example(t)
	s.Network.Storage.Network = site.Network{}
	s.Services.Keeper = site.Address{}
	got := Variables(s)
	for _, name := range []string{"SITE_STORAGE_NETWORK", "SITE_STORAGE_NETWORK_PODS_FIRST", "SITE_STORAGE_NETWORK_FIXED", "SITE_KEEPER"} {
		if value, ok := got[name]; ok {
			t.Errorf("%s is %q", name, value)
		}
	}
}

func TestWriteCopiesTheReleaseAndAddsTheSite(t *testing.T) {
	in := map[string]string{
		"clusters/platform/site.yaml": "a: 1\n",
		"platform/dns/zone.yaml":      "zone: ${SITE_ZONE}\n",
	}
	from := release(t, in)
	// Not a part of the release: another site's values, and git's own files.
	for _, name := range []string{"site", ".git"} {
		if err := os.Mkdir(filepath.Join(from, name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(from, name, "site.yaml"), []byte("SITE_ZONE: other.example.net\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	to := filepath.Join(t.TempDir(), "repository")
	s := example(t)
	if err := Write(s, from, to); err != nil {
		t.Fatal(err)
	}
	got := files(t, to)
	for name, text := range in {
		if got[name] != text {
			t.Errorf("%s is %q, want %q", name, got[name], text)
		}
	}
	want := []string{"clusters/platform/site.yaml", "platform/dns/zone.yaml", "site/kustomization.yaml", "site/site.yaml"}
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
		example(t, "name: example\n", "name: second\n", "platform.example.org", "cloud.example.net", "user: admin", "user: operator",
			"192.0.2.", "203.0.113.", "203.0.113.", "192.0.2.", "198.51.100.", "198.18.7.", "198.18.", "240.0.", "198.19.", "240.1."),
	}
	var written []map[string]string
	for _, s := range sites {
		to := filepath.Join(t.TempDir(), "repository")
		if err := Write(s, from, to); err != nil {
			t.Fatal(err)
		}
		written = append(written, files(t, to))
	}
	for i, s := range sites {
		other := written[1-i]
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
	err := Write(example(t), from, to)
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
	err := Write(example(t), release(t, nil), to)
	if err == nil || !strings.Contains(err.Error(), "exists already") {
		t.Errorf("got %v", err)
	}
	if got := files(t, to); len(got) != 0 {
		t.Errorf("got %v", got)
	}
}

func TestAFolderThatIsNoRelease(t *testing.T) {
	err := Write(example(t), t.TempDir(), filepath.Join(t.TempDir(), "repository"))
	if err == nil || !strings.Contains(err.Error(), "has no folder clusters, so it is not a release") {
		t.Errorf("got %v", err)
	}
}

func TestALinkIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows lets only administrators make links")
	}
	from := release(t, nil)
	if err := os.Symlink("/etc/passwd", filepath.Join(from, "platform", "link")); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	err := Write(example(t), from, filepath.Join(parent, "repository"))
	if err == nil || !strings.Contains(err.Error(), "platform/link is not an ordinary file") {
		t.Errorf("got %v", err)
	}
	if left, err := os.ReadDir(parent); err != nil || len(left) != 0 {
		t.Errorf("left behind: %v, %v", left, err)
	}
}

func TestAScriptStaysExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no such mode")
	}
	from := release(t, map[string]string{"platform/gate.sh": "#!/bin/sh\n", "platform/a.yaml": "a: 1\n"})
	if err := os.Chmod(filepath.Join(from, "platform", "gate.sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(t.TempDir(), "repository")
	if err := Write(example(t), from, to); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"gate.sh": true, "a.yaml": false} {
		info, err := os.Stat(filepath.Join(to, "platform", name))
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode()&0o100 != 0; got != want {
			t.Errorf("%s can be run: %t, want %t", name, got, want)
		}
	}
}
