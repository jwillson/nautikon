// Package imagetest makes files for tests as ktistes makes them for an image.
package imagetest

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/run"
)

// New writes the files of an image with an empty disk of 1 GiB into a folder, and returns
// the path of the .qcow2. Without qemu-img the test is skipped, but not in CI.
func New(t *testing.T, folder, name, kubernetes string) string {
	t.Helper()
	path := filepath.Join(folder, name)
	if !run.Find("qemu-img") && os.Getenv("CI") == "" {
		t.Skip("only with qemu-img")
	}
	if err := run.Run(t.Context(), run.Cmd{Args: []string{"qemu-img", "create", "-q", "-f", "qcow2", path + ".qcow2", "1G"}}); err != nil {
		t.Fatal(err)
	}
	var disk bytes.Buffer
	zip := gzip.NewWriter(&disk)
	_, err := zip.Write(make([]byte, 1<<20))
	manifest := `NAME="node"
IMAGE_VERSION="v1.2.0"
KUBERNETES_MINOR="1.38"
KUBERNETES_INSTALLED="` + kubernetes + `-1.1"
KUBERNETES_SELECTION="chosen \"by hand\""
ARCH="amd64"
`
	if err := errors.Join(err, zip.Close(), os.WriteFile(path+".raw.gz", disk.Bytes(), 0o600)); err != nil {
		t.Fatal(err)
	}
	write(t, path, manifest)
	return path + ".qcow2"
}

// Edit changes the manifest of an image, as if ktistes had written it so.
func Edit(t *testing.T, path, old, replacement string) {
	t.Helper()
	path = strings.TrimSuffix(path, ".qcow2")
	text, err := os.ReadFile(path + ".manifest")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(text), old) != 1 {
		t.Fatalf("%q is not once in\n%s", old, text)
	}
	write(t, path, strings.Replace(string(text), old, replacement, 1))
}

// write writes the manifest, and the checksums of all files.
func write(t *testing.T, path, manifest string) {
	t.Helper()
	if err := os.WriteFile(path+".manifest", []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	sums := ""
	for _, ending := range []string{".qcow2", ".raw.gz", ".manifest"} {
		data, err := os.ReadFile(path + ending)
		if err != nil {
			t.Fatal(err)
		}
		sums += fmt.Sprintf("%x  %s\n", sha256.Sum256(data), filepath.Base(path)+ending)
	}
	if err := os.WriteFile(path+".sha256", []byte(sums), 0o600); err != nil {
		t.Fatal(err)
	}
}
