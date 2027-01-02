package image_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/image"
	"github.com/jwillson/nautikon/internal/image/imagetest"
)

func TestOpen(t *testing.T) {
	path := imagetest.New(t, t.TempDir(), "node-v1.2.0", "1.38.0")
	i, err := image.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	name := strings.TrimSuffix(path, ".qcow2")
	sums, err := os.ReadFile(name + ".sha256")
	if err != nil {
		t.Fatal(err)
	}
	if i.Disk != path || i.Compressed != name+".raw.gz" || i.Kubernetes != "v1.38.0" || !strings.Contains(string(sums), i.SHA256+"  node-v1.2.0.raw.gz\n") {
		t.Errorf("got %+v, and the checksums are\n%s", i, sums)
	}
}

func TestAnImageThatIsNotComplete(t *testing.T) {
	change := func(ending, old, replacement string) func(t *testing.T, name string) {
		return func(t *testing.T, name string) {
			text, err := os.ReadFile(name + ending)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(text), old) != 1 {
				t.Fatalf("%q is not once in\n%s", old, text)
			}
			if err := os.WriteFile(name+ending, []byte(strings.Replace(string(text), old, replacement, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	remove := func(ending string) func(t *testing.T, name string) {
		return func(t *testing.T, name string) {
			if err := os.Remove(name + ending); err != nil {
				t.Fatal(err)
			}
		}
	}
	const formats = "ktistes build --formats qcow2,raw.gz"
	for name, test := range map[string]struct {
		damage func(t *testing.T, name string)
		want   []string
	}{
		"no disk":                     {remove(".qcow2"), []string{"node-v1.2.0.qcow2"}},
		"no disk for other machines":  {remove(".raw.gz"), []string{"node-v1.2.0.raw.gz", formats}},
		"no checksums":                {remove(".sha256"), []string{"node-v1.2.0.sha256"}},
		"no manifest":                 {remove(".manifest"), []string{"node-v1.2.0.manifest"}},
		"no checksum of the disk":     {change(".sha256", "node-v1.2.0.qcow2", "node-v1.1.0.qcow2"), []string{"node-v1.2.0.sha256 has no checksum of node-v1.2.0.qcow2"}},
		"no checksum of the other":    {change(".sha256", "node-v1.2.0.raw.gz", "node-v1.1.0.raw.gz"), []string{"node-v1.2.0.sha256 has no checksum of node-v1.2.0.raw.gz"}},
		"no checksum of the manifest": {change(".sha256", "node-v1.2.0.manifest", "other.manifest"), []string{"node-v1.2.0.sha256 has no checksum of node-v1.2.0.manifest"}},
		"another manifest":            {change(".manifest", "1.38.0", "1.37.4"), []string{"node-v1.2.0.manifest doesn't match its checksum"}},
	} {
		t.Run(name, func(t *testing.T) {
			path := imagetest.New(t, t.TempDir(), "node-v1.2.0", "1.38.0")
			test.damage(t, strings.TrimSuffix(path, ".qcow2"))
			_, err := image.Open(path)
			if err == nil {
				t.Fatal("no error")
			}
			for _, part := range test.want {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("got %v, want %s", err, part)
				}
			}
		})
	}
}

func TestAnImageOfAnotherKind(t *testing.T) {
	for name, test := range map[string]struct{ old, new, want string }{
		"without Kubernetes":   {"KUBERNETES_INSTALLED", "CONTAINERD_INSTALLED", "node-v1.2.0.manifest doesn't say which version of Kubernetes is in the image"},
		"with half a version":  {"1.38.0-1.1", "1.38", "node-v1.2.0.manifest doesn't say which version of Kubernetes is in the image"},
		"for another computer": {"amd64", "arm64", "node-v1.2.0.qcow2 is not for amd64, which this host has"},
	} {
		t.Run(name, func(t *testing.T) {
			path := imagetest.New(t, t.TempDir(), "node-v1.2.0", "1.38.0")
			imagetest.Edit(t, path, test.old, test.new)
			if _, err := image.Open(path); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("got %v, want %s", err, test.want)
			}
		})
	}
}

// The machines write it to their disks, and nobody can look at them while they do.
func TestCheck(t *testing.T) {
	for _, ending := range []string{".qcow2", ".raw.gz"} {
		i, err := image.Open(imagetest.New(t, t.TempDir(), "node-v1.2.0", "1.38.0"))
		if err != nil {
			t.Fatal(err)
		}
		if err := i.Check(t.Context()); err != nil {
			t.Error(err)
		}
		damaged := strings.TrimSuffix(i.Disk, ".qcow2") + ending
		if err := os.WriteFile(damaged, []byte("half of it"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := i.Check(t.Context()); err == nil || !strings.Contains(err.Error(), filepath.Base(damaged)+" doesn't match its checksum") {
			t.Errorf("got %v", err)
		}
	}
}

func TestCheckEndsWithItsContext(t *testing.T) {
	i, err := image.Open(imagetest.New(t, t.TempDir(), "node-v1.2.0", "1.38.0"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errors.New("enough"))
	if err := i.Check(ctx); err == nil || !strings.Contains(err.Error(), "enough") {
		t.Errorf("got %v", err)
	}
}

// Another folder makes another image. So none ever takes the place of one from which
// machines start.
func TestVersion(t *testing.T) {
	folder := func(change func(dir string) error) string {
		t.Helper()
		dir := t.TempDir()
		file := func(name, text string, mode os.FileMode) error {
			return os.WriteFile(filepath.Join(dir, name), []byte(text), mode)
		}
		err := errors.Join(os.Mkdir(filepath.Join(dir, "files"), 0o755), file("packages", "nfs-common\n", 0o600), file("files/motd", "hello\n", 0o600), os.Symlink("nowhere", filepath.Join(dir, "files/link")))
		if change != nil {
			err = errors.Join(err, change(dir))
		}
		if err != nil {
			t.Fatal(err)
		}
		version, err := image.Version("v1.38.0", dir)
		if err != nil {
			t.Fatal(err)
		}
		return version
	}
	first := folder(nil)
	if !regexp.MustCompile(`^v1\.38\.0-[0-9a-f]{12}$`).MatchString(first) {
		t.Errorf("got %s", first)
	}
	if again := folder(nil); again != first {
		t.Errorf("first it is %s, and then %s", first, again)
	}
	different := map[string]string{first: "as it is"}
	for name, change := range map[string]func(dir string) error{
		"another text": func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "packages"), []byte("nfs-common\nmdadm\n"), 0o600)
		},
		"another name": func(dir string) error {
			return os.Rename(filepath.Join(dir, "files/motd"), filepath.Join(dir, "files/moon"))
		},
		"a program": func(dir string) error { return os.Chmod(filepath.Join(dir, "files/motd"), 0o700) },
		"another link": func(dir string) error {
			return errors.Join(os.Remove(filepath.Join(dir, "files/link")), os.Symlink("somewhere", filepath.Join(dir, "files/link")))
		},
		"one file fewer": func(dir string) error { return os.Remove(filepath.Join(dir, "files/motd")) },
		"one file for two": func(dir string) error {
			return os.Rename(filepath.Join(dir, "files/motd"), filepath.Join(dir, "packages"))
		},
	} {
		version := folder(change)
		if other, ok := different[version]; ok {
			t.Errorf("%s: it has the same version as %s", name, other)
		}
		different[version] = name
	}
	if version, err := image.Version("v1.38.0", filepath.Join(t.TempDir(), "none")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("without a folder: got %s, %v", version, err)
	}
}
