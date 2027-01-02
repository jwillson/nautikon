// Package image knows an image that ktistes has built: the disk from which the clusters'
// machines start, and the files beside it.
package image

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Image is an image with its files.
type Image struct {
	Disk       string // the .qcow2, for a virtual machine that has it as its base
	Compressed string // the same disk as a .raw.gz, which a machine writes to its own
	SHA256     string // the checksum of that one
	Kubernetes string // such as v1.38.0

	disk string // the checksum of the .qcow2
}

// The disks of an image are in these formats, in ktistes' words.
const Formats = "qcow2,raw.gz"

// Open reads what ktistes says about the image with this .qcow2.
func Open(path string) (Image, error) {
	name := strings.TrimSuffix(path, ".qcow2")
	i := Image{Disk: path, Compressed: name + ".raw.gz"}
	if _, err := os.Stat(i.Disk); err != nil {
		return i, err
	}
	if _, err := os.Stat(i.Compressed); errors.Is(err, fs.ErrNotExist) {
		return i, fmt.Errorf("there is no %s. The image needs its disk in two formats: ktistes build --formats %s", i.Compressed, Formats)
	} else if err != nil {
		return i, err
	}
	sums, err := os.ReadFile(name + ".sha256")
	if err != nil {
		return i, err
	}
	listed := func(path string) (string, error) {
		for line := range strings.Lines(string(sums)) {
			if sum, file, ok := strings.Cut(strings.TrimSpace(line), "  "); ok && file == filepath.Base(path) {
				return sum, nil
			}
		}
		return "", fmt.Errorf("%s.sha256 has no checksum of %s", name, filepath.Base(path))
	}
	if i.disk, err = listed(i.Disk); err != nil {
		return i, err
	}
	if i.SHA256, err = listed(i.Compressed); err != nil {
		return i, err
	}
	manifest, err := os.ReadFile(name + ".manifest")
	if err != nil {
		return i, err
	}
	want, err := listed(name + ".manifest")
	if err != nil {
		return i, err
	}
	if err := compare(name+".manifest", bytes.NewReader(manifest), want); err != nil {
		return i, err
	}
	version := installed.FindSubmatch(manifest)
	if version == nil {
		return i, fmt.Errorf("%s.manifest doesn't say which version of Kubernetes is in the image", name)
	}
	i.Kubernetes = "v" + string(version[1])
	if !bytes.Contains(manifest, []byte("\nARCH=\"amd64\"\n")) {
		return i, fmt.Errorf("the image %s is not for amd64, which this host has", path)
	}
	return i, nil
}

var installed = regexp.MustCompile(`(?m)^KUBERNETES_INSTALLED="([0-9]+\.[0-9]+\.[0-9]+)-[0-9.]+"$`)

// Check is an error if a disk is no longer as ktistes built it. It reads all of both.
func (i Image) Check(ctx context.Context) error {
	for _, disk := range []struct{ path, sum string }{{i.Disk, i.disk}, {i.Compressed, i.SHA256}} {
		file, err := os.Open(disk.path)
		if err != nil {
			return err
		}
		if err := errors.Join(compare(disk.path, reader{ctx, file}, disk.sum), file.Close()); err != nil {
			return err
		}
	}
	return nil
}

func compare(name string, content io.Reader, want string) error {
	sum := sha256.New()
	if _, err := io.Copy(sum, content); err != nil {
		return err
	}
	if fmt.Sprintf("%x", sum.Sum(nil)) != want {
		return fmt.Errorf("%s doesn't match its checksum: it is damaged, or someone has changed it", name)
	}
	return nil
}

// reader ends with its context. An image is large.
type reader struct {
	ctx context.Context
	io.Reader
}

func (r reader) Read(p []byte) (int, error) {
	if r.ctx.Err() != nil {
		return 0, context.Cause(r.ctx)
	}
	return r.Reader.Read(p)
}
