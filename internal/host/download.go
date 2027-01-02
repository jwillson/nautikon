package host

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"time"

	"github.com/jwillson/nautikon/internal/steps"
)

// Download is a file that everybody can get. nautikon knows it by its sum.
type Download struct {
	Name, URL, SHA256 string
	Program           string // the file in it that nautikon wants, if it is an archive
}

// Ubuntu is the system of the machines for the services.
var Ubuntu = Download{
	Name:   "Ubuntu 26.04",
	URL:    "https://cloud-images.ubuntu.com/releases/resolute/release-20261212/ubuntu-26.04-server-cloudimg-amd64.img",
	SHA256: "3deac6366b7ab3a2f0c60e96292362ec707ea245c8a5d3cbdff02f5afaa6f1c0",
}

// OpenBao is what opens the platform's store. Its archive has a few other files too.
var OpenBao = Download{
	Name:    "OpenBao 2.7.4",
	URL:     "https://github.com/openbao/openbao/releases/download/v2.7.4/openbao_2.7.4_linux_amd64.tar.gz",
	SHA256:  "07da74902ea02b35acf06dd5e446e02fd8dd982f82ca06a0ae6c4e27a38d0cd4",
	Program: "bao",
}

// Ntfy is what brings alerts to people.
var Ntfy = Download{
	Name:    "ntfy 2.41.0",
	URL:     "https://github.com/binwiederhier/ntfy/releases/download/v2.41.0/ntfy_2.41.0_linux_amd64.tar.gz",
	SHA256:  "6ae74a3d33d939d02c771c13804b4dbced9120803c48663f0c2c3b0f837a53c6",
	Program: "ntfy",
}

// File is where the host keeps a download: a disk, or the program from an archive.
func (h *Host) File(d Download) string {
	return filepath.Join(h.site.Host.Images, "base", d.SHA256+"."+cmp.Or(d.Program, "qcow2"))
}

// Download is the step that gets a file.
func (h *Host) Download(d Download) steps.Step {
	path := h.File(d)
	return steps.Step{
		Name: d.Name,
		Missing: func(context.Context) (string, error) {
			_, err := os.Stat(path)
			if errors.Is(err, fs.ErrNotExist) {
				return "it is not there", nil
			}
			return "", err
		},
		Make: func(ctx context.Context) error {
			if err := folder(filepath.Dir(path)); err != nil {
				return err
			}
			get := func() error { return h.download(ctx, d, path) }
			if d.Program != "" {
				get = func() error {
					archive := path + ".tar.gz"
					if err := h.download(ctx, d, archive); err != nil {
						return err
					}
					return errors.Join(unpack(archive, d.Program, path), os.Remove(archive))
				}
			}
			if err := get(); err != nil {
				return fmt.Errorf("%s: %w", d.URL, err)
			}
			return nil
		},
	}
}

// download writes the file only if it is the right one, and all of it.
func (h *Host) download(ctx context.Context, d Download, path string) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, d.URL, nil)
	if err != nil {
		return err
	}
	request.Header.Set("User-Agent", "nautikon")
	const patience = time.Minute
	silence := time.AfterFunc(patience, func() { cancel(fmt.Errorf("nothing has come for %s", patience)) })
	defer silence.Stop()
	answer, err := h.system.Get(request)
	if err != nil {
		return cmp.Or(errors.Unwrap(err), err) // without the address, which comes before it
	}
	defer func() {
		_ = answer.Body.Close() //nolint:errcheck // the sum says whether everything has come
	}()
	if answer.StatusCode != http.StatusOK {
		return errors.New(answer.Status)
	}
	return write(path, 0o444, func(file io.Writer) error {
		sum := sha256.New()
		block := make([]byte, 1<<20)
		for {
			n, err := answer.Body.Read(block)
			silence.Reset(patience)
			sum.Write(block[:n])
			if _, err := file.Write(block[:n]); err != nil {
				return err
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
		}
		if fmt.Sprintf("%x", sum.Sum(nil)) != d.SHA256 {
			return errors.New("it is another file than the one that nautikon knows")
		}
		return nil
	})
}

// unpack writes one file of an archive.
func unpack(archive, name, to string) error {
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		return errors.Join(err, file.Close())
	}
	for files := tar.NewReader(unzipped); ; {
		f, err := files.Next()
		if errors.Is(err, io.EOF) {
			err = fmt.Errorf("there is no %s in it", name)
		}
		if err == nil && f.Typeflag == tar.TypeReg && path.Base(f.Name) == name {
			err = write(to, 0o444, func(out io.Writer) error {
				_, err := io.Copy(out, files)
				return err
			})
			return errors.Join(err, file.Close())
		}
		if err != nil {
			return errors.Join(err, file.Close())
		}
	}
}
