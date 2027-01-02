package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/jwillson/nautikon/internal/image"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/site"
	"github.com/jwillson/nautikon/internal/steps"
)

// Image is the step that gets the image from which the clusters' machines start, and says in
// i which one it is. If the site names none, nautikon has ktistes build it, with what the
// release adds in a folder.
func (h *Host) Image(with string, i *image.Image) steps.Step {
	itsOwn := h.site.Image != ""
	return steps.Step{
		Name: "the image of the clusters' machines",
		Missing: func(ctx context.Context) (string, error) {
			version, err := image.Version(h.site.Kubernetes, with)
			if err != nil {
				return "", err
			}
			found, err := h.image(version)
			if err == nil && found.Disk == "" {
				return "it is not there, and ktistes needs 5 to 10 minutes for it", nil
			}
			if err == nil {
				err = found.Check(ctx)
			}
			if err != nil && !itsOwn && ctx.Err() == nil {
				return err.Error(), nil
			}
			*i = found
			return "", err
		},
		Make: func(ctx context.Context) error {
			version, err := image.Version(h.site.Kubernetes, with)
			if err != nil {
				return err
			}
			// The machines make their file system as large as their disk, and a small image is
			// written sooner. Cilium comes from the site's repository, and its images with it.
			return h.system.Run(ctx, run.Cmd{Args: []string{
				"ktistes", "build", "--k8s", strings.TrimPrefix(h.site.Kubernetes, "v"), "--ubuntu", "26.04", "--image-version", version,
				"--formats", image.Formats, "--disk-size", fmt.Sprintf("%dG", itsDisk), "--customize-dir", with, "--no-cilium-cli", "--force", "--output", h.built(),
			}})
		},
	}
}

// itsDisk is how large the disk of an image is that ktistes builds for nautikon, in GiB.
const itsDisk = 8

// built is the folder for these images.
func (h *Host) built() string { return filepath.Join(h.site.Host.Images, "image") }

// image returns the image of the site's own, or one that ktistes has built for it, whose
// version starts like this. Without a name there is none yet.
func (h *Host) image(version string) (image.Image, error) {
	if path := h.site.Image; path != "" {
		i, err := image.Open(path)
		if err == nil && i.Kubernetes != h.site.Kubernetes {
			err = fmt.Errorf("%s has Kubernetes %s, and the site file says %s", path, i.Kubernetes, h.site.Kubernetes)
		}
		return i, err
	}
	files, err := os.ReadDir(h.built())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return image.Image{}, err
	}
	for _, file := range files {
		if strings.Contains(file.Name(), "-"+version) && strings.HasSuffix(file.Name(), ".qcow2") {
			return image.Open(filepath.Join(h.built(), file.Name()))
		}
	}
	return image.Image{}, nil
}

// canStart says whether the clusters' machines have an image that fits on their disks, or can
// get one.
func (h *Host) canStart(ctx context.Context) error {
	i, err := h.image(h.site.Kubernetes + "-")
	if h.site.Image == "" && (err != nil || i.Disk == "") {
		if !h.system.Find("ktistes") {
			return errors.New("ktistes: not found. Get it from https://github.com/jwillson/ktistes/releases, and ktistes doctor says what it needs here. Or build the image on another computer, and name it in the site file, as image")
		}
		return h.fits(itsDisk)
	}
	if err != nil {
		return err
	}
	var out strings.Builder
	if err := h.system.Run(ctx, run.Cmd{Args: []string{"qemu-img", "info", "--output=json", i.Disk}, Stdout: &out}); err != nil {
		return err
	}
	var info struct {
		Size int64 `json:"virtual-size"`
	}
	if err := json.Unmarshal([]byte(out.String()), &info); err != nil {
		return err
	}
	return h.fits(site.Count((info.Size + gib - 1) / gib))
}

// fits says whether an image has room on the disk of every machine that starts from it.
func (h *Host) fits(need site.Count) error {
	for _, c := range h.site.InOrder() {
		for _, m := range c.Machines {
			if m.SystemDiskGiB < need {
				return fmt.Errorf("the image's disk has %d GiB, and that of %s only %d. Make its system_disk_gib larger", need, m.Name, m.SystemDiskGiB)
			}
		}
	}
	return nil
}
