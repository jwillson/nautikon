package cli

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jwillson/nautikon/internal/host"
	program "github.com/jwillson/nautikon/internal/run"
)

// doctor runs nautikon doctor for the example site, on a host with these files and no
// program at all.
func doctor(t *testing.T, files fstest.MapFS) (stdout, stderr string, code int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "site.yaml")
	if _, stderr, code := run(t, "init", "--site", path); code != 0 {
		t.Fatal(stderr)
	}
	var out, errs bytes.Buffer
	code = App{Stdout: &out, Stderr: &errs, Host: host.System{
		Run:   func(context.Context, program.Cmd) error { return errors.New("nothing runs here") },
		Find:  func(string) bool { return false },
		Files: files,
		Free:  func(string) (int64, error) { return 1 << 50, nil },
	}}.Run(t.Context(), []string{"doctor", "--site", path})
	return out.String(), errs.String(), code
}

func TestDoctorListsWhatIsThereAndWhatIsNot(t *testing.T) {
	stdout, stderr, code := doctor(t, fstest.MapFS{
		"dev/kvm":                   {},
		"proc/sys/kernel/osrelease": {Data: []byte("7.0.0\n")},
		"sys/module/kvm/parameters/nx_huge_pages":                {Data: []byte("Y\n")},
		"sys/module/kvm/parameters/nx_huge_pages_recovery_ratio": {Data: []byte("60\n")},
	})
	if code != 1 || !strings.Contains(stderr, "nautikon can't build example on this host yet") {
		t.Errorf("code %d, %s", code, stderr)
	}
	for _, part := range []string{
		"ok       KVM, which runs the machines\n",
		"missing  the programs virsh, qemu-img, git and ssh\n           virsh, qemu-img, git, ssh: not found.",
		"better   KVM without a fault that costs the machines time\n           the kernel of this host, 7.0.0, has a fault",
		"\n             echo 0 | sudo tee /sys/",
	} {
		if !strings.Contains(stdout, part) {
			t.Errorf("it doesn't say %q:\n%s", part, stdout)
		}
	}
}

func TestDoctorNeedsASiteFile(t *testing.T) {
	_, stderr, code := run(t, "doctor", "--site", filepath.Join(t.TempDir(), "site.yaml"))
	if code != 1 || !strings.Contains(stderr, "no such file") {
		t.Errorf("code %d, %s", code, stderr)
	}
}
