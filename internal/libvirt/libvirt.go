// Package libvirt works with the virtual machines and networks of this host,
// through virsh.
package libvirt

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/jwillson/nautikon/internal/run"
)

// Host is the libvirt of this host.
type Host struct {
	Run run.Func // runs virsh
}

// virsh runs one command and returns what it prints. Without a limit, nautikon
// would wait forever for a libvirt that hangs.
func (h Host) virsh(ctx context.Context, input []byte, args ...string) (string, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, time.Minute, errors.New("libvirt has not answered for a minute"))
	defer cancel()
	var stdin io.Reader
	if input != nil {
		stdin = bytes.NewReader(input)
	}
	var out strings.Builder
	err := h.Run(ctx, run.Cmd{
		Args:   append([]string{"virsh", "--connect", "qemu:///system"}, args...),
		Stdin:  stdin,
		Stdout: &out,
	})
	return out.String(), err
}
