package host_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/image"
	"github.com/jwillson/nautikon/internal/image/imagetest"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/steps"
)

// built puts an image where ktistes does it for nautikon, and returns its path. The folder
// has what the release adds.
func (w *world) built(kubernetes, with string) string {
	w.t.Helper()
	version, err := image.Version("v"+kubernetes, with)
	if err != nil {
		w.t.Fatal(err)
	}
	folder := filepath.Join(w.Site.Host.Images, "image")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		w.t.Fatal(err)
	}
	return imagetest.New(w.t, folder, "ktistes-ubuntu2604-k8s1.38-amd64-"+version, kubernetes)
}

// itsOwn gives the site an image of its own, and returns the path.
func (w *world) itsOwn(kubernetes string) string {
	w.t.Helper()
	path := imagetest.New(w.t, w.t.TempDir(), "node-v1.2.0", kubernetes)
	w.Edit("kubernetes: v1.38.0\n", "kubernetes: v1.38.0\nimage: "+path+"\n")
	return path
}

func (w *world) remove(path string) {
	w.t.Helper()
	if err := os.Remove(path); err != nil {
		w.t.Fatal(err)
	}
}

// getImage is a run of nautikon, as far as the image goes. ktistes stands in for the real
// one, which needs KVM and the internet. It returns what it was asked for.
func (w *world) getImage(with string, ktistes func() error) (said string, i image.Image, calls []string, err error) {
	w.t.Helper()
	system := w.System()
	others := system.Run
	system.Run = func(ctx context.Context, c run.Cmd) error {
		if c.Args[0] != "ktistes" {
			return others(ctx, c)
		}
		calls = append(calls, strings.Join(c.Args[1:], " "))
		return ktistes()
	}
	h, _ := host.Examine(w.t.Context(), system, w.Site)
	var out strings.Builder
	err = steps.Run(w.t.Context(), &out, []steps.Step{h.Image(with, &i)})
	return out.String(), i, calls, err
}

func TestAnImageThatNautikonHasBuilt(t *testing.T) {
	w := newWorld(t)
	w.qemuImg("--version")
	with := t.TempDir()
	adds := func(text string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(with, "packages"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		version, err := image.Version("v1.38.0", with)
		if err != nil {
			t.Fatal(err)
		}
		return version
	}
	version := adds("nfs-common\n")
	path := ""
	ktistes := func() error { path = w.built("1.38.0", with); return nil }
	got, i, calls, err := w.getImage(with, ktistes)
	w.want(got, err, "missing  the image of the clusters' machines: it is not there, and ktistes needs 5 to 10 minutes for it\n", "made     the image of the clusters' machines, in ")
	want := "build --k8s 1.38.0 --ubuntu 26.04 --image-version " + version + " --formats qcow2,raw.gz --disk-size 8G --customize-dir " + with + " --no-cilium-cli --force --output " + filepath.Dir(path)
	if len(calls) != 1 || calls[0] != want {
		t.Errorf("ktistes got %q\nwant        %q", calls, want)
	}
	if i.Disk != path || i.Kubernetes != "v1.38.0" {
		t.Errorf("got %+v", i)
	}

	got, i, calls, err = w.getImage(with, ktistes)
	w.want(got, err, "ok       the image of the clusters' machines\n")
	if len(calls) > 0 || i.Disk != path {
		t.Errorf("ktistes got %q, and the image is %+v", calls, i)
	}

	// It is nautikon's own, so a damaged one goes.
	if err := os.WriteFile(i.Compressed, []byte("half of it"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, i, calls, err = w.getImage(with, ktistes)
	w.want(got, err, "missing  the image of the clusters' machines: ", ".raw.gz doesn't match its checksum", "made  ")
	if len(calls) != 1 || i.Disk != path {
		t.Errorf("ktistes got %q, and the image is %+v", calls, i)
	}

	// When the release adds something else, that is another image. Machines may start from the
	// first one still.
	first := path
	version = adds("nfs-common\nmdadm\n")
	got, i, calls, err = w.getImage(with, ktistes)
	w.want(got, err, "missing  the image of the clusters' machines: it is not there", "made  ")
	if len(calls) != 1 || !strings.Contains(calls[0], "--image-version "+version+" ") || i.Disk != path || path == first {
		t.Errorf("ktistes got %q, and the image is %+v", calls, i)
	}
	if _, err := os.Stat(first); err != nil {
		t.Error(err)
	}

	// Another version is another image.
	w.Edit("kubernetes: v1.38.0\n", "kubernetes: v1.38.1\n")
	got, i, calls, err = w.getImage(with, func() error { path = w.built("1.38.1", with); return nil })
	w.want(got, err, "missing  the image of the clusters' machines: it is not there", "made  ")
	if len(calls) != 1 || i.Disk != path || i.Kubernetes != "v1.38.1" {
		t.Errorf("ktistes got %q, and the image is %+v", calls, i)
	}

	w.remove(path)
	if _, _, _, err := w.getImage(with, func() error { return errors.New("ktistes: no luck") }); err == nil || err.Error() != "the image of the clusters' machines: ktistes: no luck" {
		t.Errorf("got %v", err)
	}
}

func TestAnImageOfTheSitesOwn(t *testing.T) {
	w := newWorld(t)
	path := w.itsOwn("1.38.0")
	none := func() error { return errors.New("nobody needs ktistes") }
	got, i, _, err := w.getImage(t.TempDir(), none)
	w.want(got, err, "ok       the image of the clusters' machines\n")
	if i.Disk != path || i.Kubernetes != "v1.38.0" {
		t.Errorf("got %+v", i)
	}
	// nautikon leaves somebody else's files alone.
	if err := os.WriteFile(i.Compressed, []byte("half of it"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _, _, err := w.getImage(t.TempDir(), none); err == nil || !strings.Contains(err.Error(), "node-v1.2.0.raw.gz doesn't match its checksum") {
		t.Errorf("got %s, %v", got, err)
	}
}
