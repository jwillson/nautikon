package apply

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/steps"
)

// release returns a folder with these files.
func release(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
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

var knownHosts = regexp.MustCompile(`UserKnownHostsFile="([^"]+)"`)

// told returns everything that git is told, with the server's key from its file.
func told(t *testing.T, c run.Cmd) string {
	t.Helper()
	text := strings.Join(slices.Concat(c.Args, c.Env), "\n")
	file := knownHosts.FindStringSubmatch(text)
	if file == nil {
		t.Fatalf("git doesn't know the server: %s", text)
	}
	key, err := os.ReadFile(file[1])
	if err != nil {
		t.Fatal(err)
	}
	return text + "\n" + string(key)
}

func TestTheSitesRepository(t *testing.T) {
	w := hosttest.New(t)
	folder := filepath.Join(t.TempDir(), "secrets")
	if _, err := secrets.Make(t.Context(), folder, w.Site); err != nil {
		t.Fatal(err)
	}
	server, temp := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", temp)
	git := func(args ...string) string {
		t.Helper()
		var out strings.Builder
		if err := run.Run(t.Context(), run.Cmd{Args: append([]string{"git", "-C", server}, args...), Stdout: &out}); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out.String())
	}
	git("init", "--quiet", "--bare", "--initial-branch=main")

	// The gateway's git server is a folder here.
	const url = "ssh://git@192.0.2.1/srv/git/gitops.git"
	var asked []string
	system := w.System()
	system.Run = func(ctx context.Context, c run.Cmd) error {
		if i := slices.Index(c.Args, url); i >= 0 {
			asked = append(asked, told(t, c))
			c.Args[i] = server
		}
		return run.Run(ctx, c)
	}
	h, _ := host.Examine(t.Context(), system, w.Site)
	build := func(release string) (string, error) {
		t.Helper()
		step, err := Site{Site: w.Site, Host: h, Secrets: folder, Program: os.DevNull, Release: release}.repository()
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		err = steps.Run(t.Context(), &out, []steps.Step{step})
		return out.String(), err
	}

	if got, err := build(""); err == nil || !strings.Contains(err.Error(), "the site's git repository: it is empty, and nautikon fills it from a release: --release <folder>") || got != "" {
		t.Errorf("without a release: %s, %v", got, err)
	}
	if got, err := build(t.TempDir()); err == nil || !strings.Contains(err.Error(), "is not a release") {
		t.Errorf("without clusters: %s, %v", got, err)
	}
	files := map[string]string{"platform/a/a.yaml": "a: ${SITE_ZONE}\n", "clusters/management/a.yaml": "a: 1\n", "clusters/storage/a.yaml": "a: 1\n", "clusters/platform/a.yaml": "a: 1\n", "node-image/packages": "nfs-common\n"}
	// What reads the file could never start.
	files["platform/a/kustomization.yaml"] = "resources: [../../site/platform/other.crt]\n"
	if got, err := build(release(t, files)); err == nil || !strings.Contains(err.Error(), "Put them into "+folder+":\n  site/platform/other.crt") {
		t.Errorf("without a file of the site: %s, %v", got, err)
	}
	if got := git("branch"); got != "" {
		t.Errorf("it has written something after all: %s", got)
	}
	delete(files, "platform/a/kustomization.yaml")
	got, err := build(release(t, files))
	if err != nil || !strings.HasPrefix(got, "missing  the site's git repository: it is empty\nmade     the site's git repository, in ") {
		t.Errorf("at first: %s, %v", got, err)
	}
	if got := git("log", "--format=%an <%ae>: %s", "main"); got != "nautikon <nautikon@k8s.example.org>: The first files of the site example" {
		t.Errorf("the history is %q", got)
	}
	// The release, the site's values, and its secrets, which only a cluster can read.
	all := "\n" + git("ls-tree", "-r", "--name-only", "main") + "\n"
	for _, name := range []string{"platform/a/a.yaml", "site/site.yaml", "site/management/bmc-ca.crt", "site/storage/san-ca.sops.yaml", "clusters/management/seed/gitrepository.yaml"} {
		if !strings.Contains(all, "\n"+name+"\n") {
			t.Errorf("there is no %s in%s", name, all)
		}
	}
	if strings.Contains(all, "\nkeys/") {
		t.Errorf("there are keys in%s", all)
	}

	// From now on it belongs to the people of the site.
	for _, release := range []string{"", release(t, map[string]string{})} {
		if got, err := build(release); err != nil || got != "ok       the site's git repository\n" {
			t.Errorf("when it is filled: %s, %v", got, err)
		}
	}

	if left, err := os.ReadDir(temp); err != nil || len(left) > 0 {
		t.Errorf("it leaves %v, %v", left, err)
	}
	key, err := secrets.SSH(folder, w.Site.Name, "gateway")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range asked {
		if !strings.Contains(text, folder+"/keys/login.ssh") || !strings.HasSuffix(text, "\nsite "+key.Public+"\n") {
			t.Errorf("git runs with %s", text)
		}
	}
	if len(asked) < 5 {
		t.Errorf("git was asked %d times", len(asked))
	}
}

// Nobody has told the site's own git server about nautikon yet.
func TestAGitServerThatDoesNotKnowNautikon(t *testing.T) {
	w := hosttest.New(t)
	w.Edit("  # What the site has already", "  existing: {git: 'ssh://git@git.example.org/a'}\n  git_host_key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICeOTAUHd09ihGvavRve0oOCLmaOjApzeP89v7etgMOJ\n  # What the site has already")
	system := w.System()
	system.Run = func(context.Context, run.Cmd) error {
		return &run.ExitError{Code: 128, Message: "git: exit status 128\ngit@git.example.org: Permission denied (publickey)."}
	}
	h, _ := host.Examine(t.Context(), system, w.Site)
	folder := filepath.Join(t.TempDir(), "secrets")
	if _, err := secrets.Make(t.Context(), folder, w.Site); err != nil {
		t.Fatal(err)
	}
	step, err := Site{Site: w.Site, Host: h, Secrets: folder}.repository()
	if err != nil {
		t.Fatal(err)
	}
	_, err = step.Missing(t.Context())
	if err == nil {
		t.Fatal("no error")
	}
	got := err.Error()
	if !strings.Contains(got, "Permission denied") {
		t.Errorf("got %s", got)
	}
	// Whoever runs the server needs the keys: one that writes, and three that read.
	for _, name := range []string{"login", "management", "storage", "platform"} {
		key, err := secrets.SSH(folder, w.Site.Name, name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(got, "\n  "+key.Public+" "+name) {
			t.Errorf("there is no key for %s in %s", name, got)
		}
	}
}

// Another site has a git server of its own.
func TestTheSitesOwnGitServer(t *testing.T) {
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICeOTAUHd09ihGvavRve0oOCLmaOjApzeP89v7etgMOJ"
	for _, test := range []struct{ existing, wants string }{
		{"git: 'ssh://git@git.example.org/a'}\n  git_host_key: " + key, "site " + key},
		{"git: 'https://git.example.org/a'}", ""},
	} {
		w := hosttest.New(t)
		w.Edit("  # What the site has already", "  existing: {"+test.existing+"\n  # What the site has already")
		system := w.System()
		var asked []string
		system.Run = func(_ context.Context, c run.Cmd) error {
			if c.Args[0] == "git" {
				asked = append(asked, told(t, c))
			}
			return nil // it prints nothing, so there is nothing
		}
		h, _ := host.Examine(t.Context(), system, w.Site)
		folder := filepath.Join(t.TempDir(), "secrets")
		if _, err := secrets.Make(t.Context(), folder, w.Site); err != nil {
			t.Fatal(err)
		}
		step, err := Site{Site: w.Site, Host: h, Secrets: folder}.repository()
		if err != nil {
			t.Fatal(err)
		}
		_, err = step.Missing(t.Context())
		if err == nil || len(asked) != 1 || !strings.Contains(asked[0], "git.example.org/a") || !strings.Contains(asked[0], test.wants) {
			t.Errorf("%s: got %v, and git was asked %q", test.existing, err, asked)
		}
		// nautikon can't write there without a key.
		if https := test.wants == ""; https != strings.Contains(err.Error(), "nautikon render") {
			t.Errorf("%s: got %v", test.existing, err)
		}
	}
}
