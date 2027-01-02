package repository

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/run"
)

func TestARemoteRepository(t *testing.T) {
	// What somebody has set for their own work must not get in the way.
	settings := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(settings, []byte("[commit]\n\tgpgSign = true\n[gpg]\n\tprogram = false\n[user]\n\tname = somebody\n[core]\n\tautocrlf = input\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", settings)

	server := t.TempDir()
	git(t, server, "init", "--quiet", "--bare", "--initial-branch=main")
	r := Remote{URL: server, Run: run.Run}
	empty := func(want bool) {
		t.Helper()
		if got, err := r.Empty(t.Context()); err != nil || got != want {
			t.Errorf("whether it is empty: got %t, %v", got, err)
		}
	}
	empty(true)
	// Somebody tries something before the site is there, and the server shows that first.
	git(t, server, "update-ref", "refs/heads/trial", git(t, server, "commit-tree", "-m", "x", git(t, server, "hash-object", "-t", "tree", "-w", os.DevNull)))
	git(t, server, "symbolic-ref", "HEAD", "refs/heads/trial")
	empty(true)

	site := map[string]string{
		"site/site.yaml": "a: 1\r\n", "platform/x/.gitignore": "*.yaml\n", "platform/x/all.yaml": "b: 2\n", "platform/x/run.sh": "#!/bin/sh\n",
	}
	dir := release(t, site)
	if err := os.Chmod(filepath.Join(dir, "platform/x/run.sh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := r.Fill(t.Context(), dir, "The site example", "nautikon@k8s.example.org"); err != nil {
		t.Fatal(err)
	}
	empty(false)
	if got := git(t, server, "log", "--format=%an <%ae>, %cn: %s", "main"); got != "nautikon <nautikon@k8s.example.org>, nautikon: The site example" {
		t.Errorf("the history is %q", got)
	}

	copied := filepath.Join(t.TempDir(), "copy")
	if commit, err := r.Copy(t.Context(), copied); err != nil || commit != git(t, server, "rev-parse", "main") {
		t.Fatalf("it has the commit %q, %v", commit, err)
	}
	if info, err := os.Stat(filepath.Join(copied, "platform/x/run.sh")); err != nil || info.Mode()&0o100 == 0 {
		t.Errorf("nobody can run it: %v, %v", info, err)
	}
	if err := os.RemoveAll(filepath.Join(copied, ".git")); err != nil {
		t.Fatal(err)
	}
	got := files(t, copied)
	for name, text := range site {
		if got[name] != text {
			t.Errorf("%s: got %q, want %q", name, got[name], text)
		}
	}
	if len(got) != len(site) {
		t.Errorf("got %q", got)
	}

	// Somebody else was faster, and nobody loses what is there.
	before := git(t, server, "rev-parse", "main")
	if err := r.Fill(t.Context(), release(t, map[string]string{"site/site.yaml": "other"}), "x", "x"); err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Errorf("got %v", err)
	}
	if after := git(t, server, "rev-parse", "main"); after != before {
		t.Errorf("main was %s, and now it is %s", before, after)
	}

	// Nobody sits there who could type a password, and a window that asks for one waits for ever.
	t.Setenv("GIT_ASKPASS", "echo")
	t.Setenv("SSH_ASKPASS", "echo")
	secret := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="a"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer secret.Close()
	if _, err := (Remote{URL: secret.URL + "/a", Run: run.Run}).Empty(t.Context()); err == nil || !strings.Contains(err.Error(), "terminal prompts disabled") {
		t.Errorf("with a password: %v", err)
	}

	gone := Remote{URL: server + "x", Run: run.Run}
	if _, err := gone.Empty(t.Context()); err == nil || !strings.Contains(err.Error(), "does not appear to be a git repository") {
		t.Errorf("got %v", err)
	}
	if _, err := gone.Copy(t.Context(), filepath.Join(t.TempDir(), "copy")); err == nil {
		t.Error("it copies what isn't there")
	}
}
