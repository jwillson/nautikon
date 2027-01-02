package seed_test

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/seed"
)

func write(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// output skips the test on a machine without the program, but not in CI.
func output(t *testing.T, args ...string) string {
	t.Helper()
	var out strings.Builder
	if err := run.Run(t.Context(), run.Cmd{Args: args, Stdout: &out}); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal(err)
		}
		t.Skipf("only with %s: %v", args[0], err)
	}
	return strings.TrimSpace(out.String())
}

// The kernel that reads the disk in a machine has the last word.
func TestLinuxReadsTheDisk(t *testing.T) {
	if os.Getenv("CI") == "" {
		t.Skip("only in CI: mounting a disk needs root")
	}
	for _, size := range []int{0, 1, 2047, 2048, 2049, 100_000} { // a sector has 2048 bytes
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			files := []seed.File{{Name: "meta-data", Data: make([]byte, 50)}, {Name: "network-config", Data: make([]byte, size)}, {Name: "user-data", Data: make([]byte, size)}}
			for _, f := range files {
				if _, err := rand.Read(f.Data); err != nil {
					t.Fatal(err)
				}
			}
			disk := write(t, "seed.iso", seed.Disk(files...))

			// cloud-init looks for the label.
			if label := output(t, "blkid", "-p", "-s", "LABEL", "-o", "value", disk); label != "cidata" {
				t.Errorf("the label is %q", label)
			}
			dir := t.TempDir()
			output(t, "sudo", "-n", "mount", "-t", "iso9660", "-o", "loop,ro", disk, dir)
			defer output(t, "sudo", "-n", "umount", dir)
			found, err := os.ReadDir(dir)
			if err != nil || len(found) != len(files) {
				t.Fatalf("the disk has %v, %v, want %d files", found, err, len(files))
			}
			for _, f := range files {
				if got, err := os.ReadFile(filepath.Join(dir, f.Name)); err != nil || !bytes.Equal(got, f.Data) {
					t.Errorf("%s with %d bytes comes back changed, with %d bytes, %v", f.Name, len(f.Data), len(got), err)
				}
			}
		})
	}
}
