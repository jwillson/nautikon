package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	program "github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/site"
)

func run(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errs bytes.Buffer
	info := &debug.BuildInfo{
		Main:     debug.Module{Version: "v0.1.0"},
		Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "0123456789abcdef"}},
	}
	code = App{Stdout: &out, Stderr: &errs, BuildInfo: info}.Run(t.Context(), args)
	return out.String(), errs.String(), code
}

func TestInitWritesAFileThatCheckAccepts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "site.yaml")
	if _, stderr, code := run(t, "init", "--site", path); code != 0 {
		t.Fatal(stderr)
	}
	stdout, stderr, code := run(t, "check", "--site", path)
	if code != 0 {
		t.Fatal(stderr)
	}
	const want = `example is in order: 3 clusters with 11 machines, and 2 with services for them. Nothing was changed.

The machines' own disks can grow to 580 GiB together, in /var/lib/nautikon.

A temporary cluster installs the first one. Until it is gone, it has the highest addresses that belong to nobody:
  192.0.2.254, 192.0.2.253, 192.0.2.252, 192.0.2.251

Building it would ERASE these disks of the host:
  /dev/disk/by-id/ata-EXAMPLE_OBJECT     for storage-object-0
  /dev/disk/by-id/ata-EXAMPLE_OBJECT_1   for storage-object-1
  /dev/disk/by-id/ata-EXAMPLE_OBJECT_2   for storage-object-2
  /dev/disk/by-id/nvme-EXAMPLE_PLATFORM  for platform-worker-0

It would use these with the data that is on them:
  /dev/disk/by-id/ata-EXAMPLE_HOME_1  for storage-block-0
  /dev/disk/by-id/ata-EXAMPLE_HOME_2  for storage-block-0
`
	if stdout != want {
		t.Errorf("got\n%s\nwant\n%s", stdout, want)
	}
}

func TestInitNeverChangesAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "site.yaml")
	if err := os.WriteFile(path, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := run(t, "init", "--site", path); code != 1 || !strings.Contains(stderr, "exists already") {
		t.Errorf("code %d, %s", code, stderr)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "mine" {
		t.Errorf("the file is %q now, %v", data, err)
	}
}

func TestCheckSaysWhereAMistakeIs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "site.yaml")
	text := strings.Replace(string(site.Example), "name: example", "name: Example", 1)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := run(t, "check", "--site", path)
	if code != 1 || stdout != "" || !strings.Contains(stderr, path+":6: ") {
		t.Errorf("code %d\n%s%s", code, stdout, stderr)
	}
}

func TestCheckSaysWhenNoDiskIsErased(t *testing.T) {
	path := filepath.Join(t.TempDir(), "site.yaml")
	text := strings.ReplaceAll(string(site.Example), "data: erase", "data: keep")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, _ := run(t, "check", "--site", path)
	if !strings.Contains(stdout, "Building it would erase no disk of the host.\n") {
		t.Errorf("got\n%s%s", stdout, stderr)
	}
}

func TestRenderWritesTheRepository(t *testing.T) {
	dir := t.TempDir()
	path, release, to := filepath.Join(dir, "site.yaml"), filepath.Join(dir, "release"), filepath.Join(dir, "repository")
	if err := os.WriteFile(path, site.Example, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"clusters/management", "clusters/storage", "clusters/platform", "platform", "node-image"} {
		if err := os.MkdirAll(filepath.Join(release, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stdout, stderr, code := run(t, "render", "--site", path, "--release", release, "--to", to)
	if code != 0 || stdout != to+" is written, with the values of example in site/site.yaml.\n" {
		t.Errorf("code %d\n%s%s", code, stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(to, "site", "site.yaml")); err != nil {
		t.Error(err)
	}
}

func TestRenderSaysWhatIsStillMissing(t *testing.T) {
	dir := t.TempDir()
	path, release, to := filepath.Join(dir, "site.yaml"), filepath.Join(dir, "release"), filepath.Join(dir, "repository")
	if err := os.WriteFile(path, site.Example, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"clusters/management", "clusters/storage", "clusters/platform", "platform/a", "node-image"} {
		if err := os.MkdirAll(filepath.Join(release, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const needs = "resources: [../../site/storage/san-ca.sops.yaml]\n"
	if err := os.WriteFile(filepath.Join(release, "platform", "a", "kustomization.yaml"), []byte(needs), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := run(t, "render", "--site", path, "--release", release, "--to", to)
	const want = `
These files are still missing, and what reads them can't start:
  site/storage/san-ca.sops.yaml
`
	if code != 0 || !strings.HasSuffix(stdout, want) {
		t.Errorf("code %d\n%s%s", code, stdout, stderr)
	}
}

func TestRenderWithTheWrongSecrets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "site.yaml")
	if err := os.WriteFile(path, site.Example, 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := run(t, "render", "--site", path, "--release", dir, "--secrets", filepath.Join(dir, "none"), "--to", filepath.Join(dir, "repository"))
	if code != 1 || !strings.Contains(stderr, "has no secrets yet: make them with nautikon secrets") {
		t.Errorf("code %d, %s", code, stderr)
	}
}

func needsSops(t *testing.T) {
	t.Helper()
	if err := program.Run(t.Context(), program.Cmd{Args: []string{"sops", "--version"}}); errors.Is(err, program.ErrNotFound) {
		t.Skip("there is no sops here") // the tests of the package secrets make sure that CI has it
	}
}

func TestSecretsSaysWhatItMade(t *testing.T) {
	needsSops(t)
	dir := t.TempDir()
	path, to := filepath.Join(dir, "site.yaml"), filepath.Join(dir, "secrets")
	if err := os.WriteFile(path, site.Example, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := run(t, "secrets", "--site", path, "--to", to)
	want := "Made in " + to + `:
  keys/alerts.yaml
  keys/gateway.ssh
  keys/images.pem
  keys/keeper-ca.pem
  keys/keeper.ssh
  keys/login.ssh
  keys/management-ca.pem
  keys/management-encryption
  keys/management.ssh
  keys/platform-ca.pem
  keys/platform-encryption
  keys/platform.agekey
  keys/platform.ssh
  keys/power-ca.pem
  keys/power-password
  keys/storage-ca.pem
  keys/storage-encryption
  keys/storage.agekey
  keys/storage.ssh
  keys/unsealer.yaml
  site/management/bmc-ca.crt
  site/platform/site-cosign.pub
  site/platform/unsealer-ca.crt
  site/platform/unsealer-token.sops.yaml
  site/storage/consumers.sops.yaml
  site/storage/rustfs-root.sops.yaml
  site/storage/san-ca.crt
  site/storage/san-ca.sops.yaml

Keep a copy of this folder in a safe place. Without its keys nobody can read the secrets of the site again.
`
	if code != 0 || stdout != want {
		t.Errorf("code %d\n%s%s", code, stdout, stderr)
	}
	if stdout, stderr, code = run(t, "secrets", "--site", path, "--to", to); code != 0 || stdout != to+" has every secret already. Nothing was changed.\n" {
		t.Errorf("code %d\n%s%s", code, stdout, stderr)
	}
}

func TestUpdate(t *testing.T) {
	dir := t.TempDir()
	path, repository := filepath.Join(dir, "site.yaml"), filepath.Join(dir, "repository")
	if err := os.WriteFile(path, site.Example, 0o600); err != nil {
		t.Fatal(err)
	}
	for release, text := range map[string]string{"old": "a: 1\n", "new": "a: 2\nb: ../../site/storage/san-ca.crt\n"} {
		for _, name := range []string{"clusters/management", "clusters/storage", "clusters/platform", "platform", "node-image"} {
			if err := os.MkdirAll(filepath.Join(dir, release, name), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, release, "platform", "a.yaml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, stderr, code := run(t, "render", "--site", path, "--release", filepath.Join(dir, "old"), "--to", repository); code != 0 {
		t.Fatal(stderr)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=test", "-c", "user.email=test@example.org", "-c", "commit.gpgsign=false", "-c", "maintenance.auto=false", "commit", "-qm", "test"}} {
		if err := program.Run(t.Context(), program.Cmd{Args: append([]string{"git", "-C", repository}, args...)}); err != nil {
			t.Fatal(err)
		}
	}
	update := func(old, release string) (string, string, int) {
		return run(t, "update", "--site", path, "--old-release", filepath.Join(dir, old), "--release", filepath.Join(dir, release), "--repository", repository)
	}
	if stdout, stderr, code := update("old", "old"); code != 0 || stdout != repository+" is up to date already. Nothing was changed.\n" {
		t.Errorf("code %d\n%s%s", code, stdout, stderr)
	}
	stdout, stderr, code := update("old", "new")
	want := repository + ` is updated: 1 files written, 0 removed. Nothing is committed yet.
Look at it with git diff. When you commit and push it, Flux changes the clusters.

These files are still missing, and what reads them can't start:
  site/storage/san-ca.crt
`
	if code != 0 || stdout != want {
		t.Errorf("code %d\n%s%s", code, stdout, stderr)
	}
}

func TestKubeconfig(t *testing.T) {
	needsSops(t)
	dir := t.TempDir()
	path, folder := filepath.Join(dir, "site.yaml"), filepath.Join(dir, "secrets")
	for _, args := range [][]string{{"init", "--site", path}, {"secrets", "--site", path, "--to", folder}} {
		if _, stderr, code := run(t, args...); code != 0 {
			t.Fatal(stderr)
		}
	}
	stdout, stderr, code := run(t, "kubeconfig", "storage", "--site", path, "--secrets", folder)
	if code != 0 || !strings.Contains(stdout, "server: https://192.0.2.84:6443\n") || !strings.Contains(stdout, "current-context: example-storage\n") {
		t.Errorf("got %d, %s\n%s", code, stderr, stdout)
	}
	stdout, stderr, code = run(t, "kubeconfig", "mine", "--site", path, "--secrets", folder)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "there is no cluster mine, only management, storage and platform") {
		t.Errorf("got %d, %s\n%s", code, stderr, stdout)
	}
}

func TestRenderNeedsToKnowWhere(t *testing.T) {
	if _, stderr, code := run(t, "render"); code != 1 || !strings.Contains(stderr, `"release", "to" not set`) {
		t.Errorf("code %d, %s", code, stderr)
	}
}

func TestVersion(t *testing.T) {
	if stdout, _, _ := run(t, "version"); stdout != "nautikon v0.1.0 (commit 0123456789ab)\n" {
		t.Errorf("got %q", stdout)
	}
}

func TestUnknownCommand(t *testing.T) {
	if _, stderr, code := run(t, "chek"); code != 1 || !strings.Contains(stderr, `unknown command "chek"`) {
		t.Errorf("code %d, %s", code, stderr)
	}
}
