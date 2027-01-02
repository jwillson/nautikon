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
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"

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
	From string // a file of the host, if that is where the data is. It can be large
}

func (f File) mode() fs.FileMode { return cmp.Or(f.Mode, 0o644) }

// open returns the data, and how much it is.
func (f File) open() (io.ReadCloser, int64, error) {
	if f.From == "" {
		return io.NopCloser(bytes.NewReader(f.Data)), int64(len(f.Data)), nil
	}
	file, err := os.Open(f.From)
	if err != nil {
		return nil, 0, err
	}
	info, err := file.Stat()
	if err != nil {
		return nil, 0, errors.Join(err, file.Close())
	}
	return file, info.Size(), nil
}

func (f File) sum() (string, error) {
	data, _, err := f.open()
	if err != nil {
		return "", err
	}
	sum := sha256.New()
	_, err = io.Copy(sum, data)
	return fmt.Sprintf("%x", sum.Sum(nil)), errors.Join(err, data.Close())
}

// note is a file on the machine with the sum of the settings that are in effect. A
// run can end after it wrote the files and before the service knows them.
func (s Service) note() string { return run.Quote("/var/lib/nautikon/" + s.Name) }

// Missing says what the machine lacks of the service, or nothing if it has it all.
func (s Service) Missing(ctx context.Context, m remote.Machine) (string, error) {
	sums, sum, err := s.sums()
	if err != nil {
		return "", err
	}
	look := "cat " + s.note()
	if len(s.Packages) > 0 {
		look += "\ndpkg-query -W -f '${Package} ${db:Status-Status}\\n' " + run.Quote(s.Packages...)
	}
	for _, f := range s.Files {
		// Three times as fast as Ubuntu's sha256sum, and some programs are large.
		look += "\nstat -c '%a %n' " + run.Quote(f.Path) + "\nopenssl dgst -sha256 -r " + run.Quote(f.Path)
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
	for i, f := range s.Files {
		if !slices.Contains(found, fmt.Sprintf("%o %s", f.mode(), f.Path)) || !slices.Contains(found, sums[i]+" *"+f.Path) {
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

// Make sets the service up. What it makes stays there, even if the power goes as soon as
// it is done.
func (s Service) Make(ctx context.Context, m remote.Machine) error {
	if len(s.Packages) > 0 {
		names := run.Quote(s.Packages...)
		// The power can go while dpkg is at work, and then it wants to end that first. And a
		// new machine has no list of packages yet.
		install := "apt-get -qq -o DPkg::Lock::Timeout=600 install -y --no-upgrade --no-install-recommends " + names
		if _, err := m.Run(ctx, "export DEBIAN_FRONTEND=noninteractive NEEDRESTART_SUSPEND=1\ndpkg --configure --pending >/dev/null\n"+
			install+" >/dev/null 2>&1 || { apt-get -qq update; "+install+" >/dev/null; }", nil); err != nil {
			return err
		}
	}
	_, sum, err := s.sums()
	if err != nil {
		return err
	}
	files, archive := io.Pipe()
	var sent error
	var sender sync.WaitGroup
	sender.Go(func() {
		sent = s.archive(archive)
		archive.CloseWithError(sent)
	})
	// Linux writes the names of new files to the disk long before what is in them.
	_, err = m.Run(ctx, "rm -f "+s.note()+"\ntar -xmC /\n"+s.Start+"\nmkdir -p /var/lib/nautikon\nsync\necho "+sum+" >"+s.note()+"\nsync "+s.note(), files)
	files.CloseWithError(io.ErrClosedPipe)
	sender.Wait()
	if sent != nil && !errors.Is(sent, io.ErrClosedPipe) {
		return sent // tar on the machine only sees that something is missing
	}
	return err
}

// sums returns the sum of each file, and one of all that has to be in effect.
func (s Service) sums() (files []string, all string, err error) {
	text := ""
	for _, f := range s.Files {
		sum, err := f.sum()
		if err != nil {
			return nil, "", err
		}
		files = append(files, sum)
		text += fmt.Sprintf("%s %o %s\n", sum, f.mode(), f.Path)
	}
	return files, fmt.Sprintf("%x", sha256.Sum256([]byte(text+s.Start))), nil
}

// archive writes the files as tar reads them.
func (s Service) archive(to io.Writer) error {
	w := tar.NewWriter(to)
	for _, f := range s.Files {
		data, size, err := f.open()
		if err != nil {
			return err
		}
		if err = w.WriteHeader(&tar.Header{Name: strings.TrimPrefix(f.Path, "/"), Mode: int64(f.mode()), Size: size}); err == nil {
			_, err = io.Copy(w, data)
		}
		if err = errors.Join(err, data.Close()); err != nil {
			return err
		}
	}
	return w.Close()
}
