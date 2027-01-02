package repository

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/run"
)

// git runs it in a folder, and returns what it prints.
func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	var out strings.Builder
	all := []string{"git", "-C", dir, "-c", "user.name=test", "-c", "user.email=test@example.org", "-c", "commit.gpgsign=false", "-c", "maintenance.auto=false"}
	if err := run.Run(t.Context(), run.Cmd{Args: append(all, args...), Stdout: &out}); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out.String())
}

func put(t *testing.T, dir, name, text string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func commit(t *testing.T, dir string) {
	t.Helper()
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-qm", "test")
}

// theOld and theNew are two releases.
var (
	theOld = map[string]string{"platform/a.yaml": "a: 1\n", "platform/gone.yaml": "b: 1\n", "platform/same.yaml": "c: 1\n"}
	theNew = map[string]string{"platform/a.yaml": "a: 2\n", "platform/same.yaml": "c: 1\n", "platform/new/d.yaml": "zone: ${SITE_ZONE}\n"}
)

// running returns the repository of the example site, made from the old release
// and committed, and the update to the new one.
func running(t *testing.T) (string, Update) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "repository")
	old := release(t, theOld)
	if err := write(example(t), old, dir); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q")
	commit(t, dir)
	return dir, Update{OldSite: example(t), OldRelease: old, Site: example(t), Release: release(t, theNew)}
}

func TestUpdateBringsTheNewRelease(t *testing.T) {
	dir, u := running(t)
	put(t, dir, "own/platform/kustomization.yaml", "resources: [mine.yaml]\n")
	put(t, dir, "own/platform/mine.yaml", "mine: 1\n")
	put(t, dir, "clusters/platform/seed/gitrepository.yaml", "mine: 2\n")
	put(t, dir, "site/storage/san-ca.sops.yaml", "the running one")
	commit(t, dir)
	u.Secrets = map[string][]byte{"site/storage/san-ca.sops.yaml": []byte("another"), "site/storage/consumers.sops.yaml": []byte("a new one")}
	before := files(t, dir)

	got, err := u.Apply(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	want := before
	want["platform/a.yaml"] = "a: 2\n"
	want["platform/new/d.yaml"] = "zone: ${SITE_ZONE}\n"
	want["site/storage/consumers.sops.yaml"] = "a new one"
	delete(want, "platform/gone.yaml")
	if after := files(t, dir); !maps.Equal(withoutGit(after), withoutGit(want)) {
		t.Errorf("got\n%v\nwant\n%v", withoutGit(after), withoutGit(want))
	}
	if !slices.Equal(got.Written, []string{"platform/a.yaml", "platform/new/d.yaml", "site/storage/consumers.sops.yaml"}) || !slices.Equal(got.Removed, []string{"platform/gone.yaml"}) {
		t.Errorf("got %+v", got)
	}
}

func withoutGit(files map[string]string) map[string]string {
	files = maps.Clone(files)
	maps.DeleteFunc(files, func(name, _ string) bool { return strings.HasPrefix(name, ".git/") })
	return files
}

func TestUpdateWithANewValue(t *testing.T) {
	dir, u := running(t)
	u.Site = example(t, "k8s.example.org", "cloud.example.org")
	if _, err := u.Apply(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	if text := files(t, dir)["site/site.yaml"]; !strings.Contains(text, "SITE_ZONE: cloud.example.org\n") {
		t.Errorf("got %s", text)
	}
}

func TestUpdateNeverDropsAChangeMadeByHand(t *testing.T) {
	for _, test := range []struct {
		name, file, text, want string
	}{
		{"a file that the release changes", "platform/a.yaml", "a: 7\n", "+a: 7"},
		{"a file that the release removes", "platform/gone.yaml", "b: 7\n", "+b: 7"},
		{"a file that the release adds", "platform/new/d.yaml", "mine: 1\n", "+mine: 1"},
		{"a value of the site", "site/site.yaml", "data: {SITE_ZONE: by-hand}\n", "+data: {SITE_ZONE: by-hand}"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir, u := running(t)
			u.Site = example(t, "k8s.example.org", "cloud.example.org") // so that site.yaml changes too
			put(t, dir, test.file, test.text)
			commit(t, dir)
			before := files(t, dir)
			_, err := u.Apply(t.Context(), dir)
			if err == nil || !strings.Contains(err.Error(), test.file) || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got %v, want %s", err, test.want)
			}
			if !maps.Equal(withoutGit(files(t, dir)), withoutGit(before)) {
				t.Error("something changed")
			}

			u.Overwrite = []string{test.file}
			if _, err := u.Apply(t.Context(), dir); err != nil {
				t.Error(err)
			}
			if files(t, dir)[test.file] == test.text {
				t.Error("it is not overwritten")
			}
		})
	}
}

// Nothing has to overwrite it, so nothing stops. But it is said.
func TestAChangeThatIsInNobodysWayStays(t *testing.T) {
	dir, u := running(t)
	put(t, dir, "platform/same.yaml", "c: 7\n")
	commit(t, dir)
	got, err := u.Apply(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Kept, []string{"platform/same.yaml"}) || files(t, dir)["platform/same.yaml"] != "c: 7\n" {
		t.Errorf("got %+v", got)
	}
}

// An older nautikon didn't write every file that this one does.
func TestUpdateAddsAFileOfTheSiteThatIsNotThereYet(t *testing.T) {
	dir, u := running(t)
	if err := os.Remove(filepath.Join(dir, "site", "platform", "users.json")); err != nil {
		t.Fatal(err)
	}
	commit(t, dir)
	if _, err := u.Apply(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	if files(t, dir)["site/platform/users.json"] == "" {
		t.Error("it is not there")
	}
}

func TestUpdateSaysWhatIsStillMissing(t *testing.T) {
	dir, u := running(t)
	u.Release = release(t, map[string]string{"platform/a.yaml": "[../../site/storage/there.crt, ../../site/storage/not-there.crt]\n"})
	put(t, dir, "site/storage/there.crt", "x")
	commit(t, dir)
	got, err := u.Apply(t.Context(), dir)
	if err != nil || !slices.Equal(got.Missing, []string{"site/storage/not-there.crt"}) {
		t.Errorf("got %+v, %v", got, err)
	}
}

// With git, everything that an update does can be undone.
func TestUpdateNeedsACleanRepository(t *testing.T) {
	dir, u := running(t)
	put(t, dir, "own/platform/mine.yaml", "mine: 1\n")
	if _, err := u.Apply(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "has changes that are not committed") {
		t.Errorf("got %v", err)
	}
	plain := filepath.Join(t.TempDir(), "plain")
	if err := write(example(t), release(t, nil), plain); err != nil {
		t.Fatal(err)
	}
	if _, err := u.Apply(t.Context(), plain); err == nil || !strings.Contains(err.Error(), "is not the top folder of a git repository") {
		t.Errorf("got %v", err)
	}
}

func TestUpdateOfAnotherSitesRepository(t *testing.T) {
	dir, u := running(t)
	second := example(t, "name: example\n", "name: second\n")
	u.OldSite, u.Site = second, second
	if _, err := u.Apply(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "belongs to the site example, not to second") {
		t.Errorf("got %v", err)
	}
}

func TestOverwriteNamesAFileThatIsInTheWay(t *testing.T) {
	dir, u := running(t)
	u.Overwrite = []string{"platform/b.yaml"}
	if _, err := u.Apply(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "platform/b.yaml has no change that is in the way") {
		t.Errorf("got %v", err)
	}
}
