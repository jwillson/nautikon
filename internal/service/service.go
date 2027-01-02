// Package service sets up what a machine does for the site.
package service

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/jwillson/nautikon/internal/remote"
	"github.com/jwillson/nautikon/internal/run"
)

// Service is one of the things that a machine does.
type Service struct {
	Name     string
	Packages []string // of Ubuntu
	Files    []File
	Start    string // a script that puts the files into effect, and can do so again and again
	Check    string // a script that fails, and says why, if the service doesn't do its work
}

// File is a file of a service. It belongs to root.
type File struct {
	Path string
	Mode fs.FileMode // 0 means that everybody can read it, and nobody run it
	Data []byte
}

func (f File) mode() fs.FileMode { return cmp.Or(f.Mode, 0o644) }

// note is a file on the machine with the sum of the settings that are in effect. A
// run can end after it wrote the files and before the service knows them.
func (s Service) note() string { return run.Quote("/var/lib/nautikon/" + s.Name) }

// Missing says what the machine lacks of the service, or nothing if it has it all.
func (s Service) Missing(ctx context.Context, m remote.Machine) (string, error) {
	_, sum, err := s.settings()
	if err != nil {
		return "", err
	}
	look := "cat " + s.note()
	if len(s.Packages) > 0 {
		look += "\ndpkg-query -W -f '${Package} ${db:Status-Status}\\n' " + run.Quote(s.Packages...)
	}
	for _, f := range s.Files {
		look += "\nstat -c '%a %n' " + run.Quote(f.Path) + "\nsha256sum " + run.Quote(f.Path)
	}
	out, err := m.Run(ctx, "{\n"+look+"\n} 2>/dev/null || true", nil)
	if err != nil {
		return "", err
	}
	found := strings.Split(out, "\n")
	for _, p := range s.Packages {
		if !slices.Contains(found, p+" installed") {
			return "the package " + p + " is not installed", nil
		}
	}
	for _, f := range s.Files {
		if !slices.Contains(found, fmt.Sprintf("%o %s", f.mode(), f.Path)) || !slices.Contains(found, fmt.Sprintf("%x  %s", sha256.Sum256(f.Data), f.Path)) {
			return f.Path + " is not there, or not as it has to be", nil
		}
	}
	if !slices.Contains(found, sum) {
		return "its settings are not in effect yet", nil
	}
	_, err = m.Run(ctx, s.Check, nil)
	if exit, ok := errors.AsType[*run.ExitError](err); ok {
		return exit.Message, nil
	}
	return "", err
}

// Make sets the service up.
func (s Service) Make(ctx context.Context, m remote.Machine) error {
	if len(s.Packages) > 0 {
		names := run.Quote(s.Packages...)
		// A new machine has no list of packages yet.
		install := "apt-get -qq -o DPkg::Lock::Timeout=600 install -y --no-upgrade --no-install-recommends " + names
		if _, err := m.Run(ctx, "export DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1\n"+install+" >/dev/null 2>&1 || { apt-get -qq update; "+install+" >/dev/null; }", nil); err != nil {
			return err
		}
	}
	files, sum, err := s.settings()
	if err != nil {
		return err
	}
	_, err = m.Run(ctx, "rm -f "+s.note()+"\ntar -xmC /\n"+s.Start+"\nmkdir -p /var/lib/nautikon\necho "+sum+" >"+s.note(), bytes.NewReader(files))
	return err
}

// settings returns the files as an archive, and a sum of them and the way to start.
func (s Service) settings() (files []byte, sum string, err error) {
	var archive bytes.Buffer
	w := tar.NewWriter(&archive)
	for _, f := range s.Files {
		err = errors.Join(err, w.WriteHeader(&tar.Header{Name: strings.TrimPrefix(f.Path, "/"), Mode: int64(f.mode()), Size: int64(len(f.Data))}))
		_, writeErr := w.Write(f.Data)
		err = errors.Join(err, writeErr)
	}
	err = errors.Join(err, w.Close())
	return archive.Bytes(), fmt.Sprintf("%x", sha256.Sum256(append(archive.Bytes(), s.Start...))), err
}
