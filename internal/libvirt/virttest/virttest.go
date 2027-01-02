// Package virttest gives tests a libvirt that exists only in memory.
package virttest

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jwillson/nautikon/internal/run"
)

// Libvirt answers virsh with the help of libvirt's own test driver. That
// driver forgets everything when virsh ends, so one virsh stays open and gets
// all commands.
type Libvirt struct {
	// Calls are the commands so far, without the files they read.
	Calls []string

	// Firmware is what libvirt finds on the host: bios, efi.
	Firmware []string

	// QEMU is the user and group that machines run as, such as +64055:+992. Empty if
	// libvirt doesn't say.
	QEMU string

	// Broken is why libvirt refuses to change any machine. Empty if all is well.
	Broken string

	t              *testing.T
	mu             sync.Mutex
	stdin          io.Writer
	stdout, stderr *bufio.Reader
}

// New starts a libvirt with these machines and networks, which are given as
// XML. The machines run.
func New(t *testing.T, xml ...string) *Libvirt {
	t.Helper()
	path := filepath.Join(t.TempDir(), "node.xml")
	if err := os.WriteFile(path, []byte("<node>"+strings.Join(xml, "")+"</node>"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdin, commands := io.Pipe()
	answers, stdout := io.Pipe()
	complaints, stderr := io.Pipe()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		err := run.Run(context.WithoutCancel(t.Context()), run.Cmd{
			Args:   []string{"virsh", "--quiet", "--connect", "test://" + path},
			Env:    []string{"TERM=dumb"},
			Stdin:  stdin,
			Stdout: stdout,
			Stderr: stderr,
		})
		stdin.CloseWithError(io.ErrClosedPipe)
		stdout.CloseWithError(err)
		stderr.CloseWithError(err)
	}()
	t.Cleanup(func() {
		commands.CloseWithError(io.EOF)
		// virsh prints one more prompt, which nobody reads.
		answers.CloseWithError(io.ErrClosedPipe)
		complaints.CloseWithError(io.ErrClosedPipe)
		<-ended
	})
	return &Libvirt{Firmware: []string{"bios", "efi"}, t: t, stdin: commands, stdout: bufio.NewReader(answers), stderr: bufio.NewReader(complaints)}
}

// Ask gives virsh a command that has to succeed, and returns its answer.
func (l *Libvirt) Ask(t *testing.T, args ...string) string {
	t.Helper()
	var answer strings.Builder
	err := l.Run(t.Context(), run.Cmd{Args: append([]string{"virsh", "--connect", "qemu:///system"}, args...), Stdout: &answer})
	if err != nil {
		t.Fatal(err)
	}
	return answer.String()
}

// Run is a run.Func for virsh.
func (l *Libvirt) Run(ctx context.Context, c run.Cmd) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	args := slices.Clone(c.Args)
	if len(args) < 4 || args[0] != "virsh" || args[1] != "--connect" || args[2] != "qemu:///system" {
		return fmt.Errorf("virttest can't run %q", args)
	}
	args = args[3:]
	l.Calls = append(l.Calls, strings.Join(args, " "))
	switch args[0] { // what the test driver doesn't know
	case "domcapabilities":
		_, err := io.WriteString(out(c), `<domainCapabilities><os supported='yes'><enum name='firmware'><value>`+
			strings.Join(l.Firmware, "</value><value>")+`</value></enum><loader supported='yes'><enum name='type'><value>rom</value></enum></loader></os></domainCapabilities>`)
		return err
	case "capabilities":
		label := ""
		if l.QEMU != "" {
			label = `<secmodel><model>dac</model><doi>0</doi><baselabel type='kvm'>` + l.QEMU + `</baselabel><baselabel type='qemu'>+1:+1</baselabel></secmodel>`
		}
		_, err := io.WriteString(out(c), `<capabilities><host><secmodel><model>apparmor</model><doi>0</doi></secmodel>`+label+`</host></capabilities>`)
		return err
	}
	if l.Broken != "" && slices.Contains([]string{"start", "destroy", "shutdown", "define"}, args[0]) {
		return &run.ExitError{Code: 1, Message: "virsh: exit status 1\nerror: " + l.Broken}
	}
	// The test driver keeps no firmware settings and refuses to delete any.
	args = slices.DeleteFunc(args, func(arg string) bool { return arg == "--nvram" })
	if i := slices.Index(args, "/dev/stdin"); i >= 0 {
		args[i] = l.save(c.Stdin)
	}
	return l.ask(args, out(c))
}

func out(c run.Cmd) io.Writer {
	if c.Stdout == nil {
		return io.Discard
	}
	return c.Stdout
}

// save puts the input into a file, because this virsh reads commands from its own.
func (l *Libvirt) save(input io.Reader) string {
	l.t.Helper()
	data, err := io.ReadAll(input)
	if err != nil {
		l.t.Fatal(err)
	}
	path := filepath.Join(l.t.TempDir(), "input")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		l.t.Fatal(err)
	}
	return path
}

const mark = "END-OF-ANSWER"

// ask gives virsh one command and passes its answer on.
func (l *Libvirt) ask(args []string, stdout io.Writer) error {
	var line strings.Builder
	for _, arg := range args {
		fmt.Fprintf(&line, `"%s" `, strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(arg))
	}
	if _, err := fmt.Fprintf(l.stdin, "%s\necho --err %s\necho %[2]s\n", line.String(), mark); err != nil {
		return err
	}
	// virsh repeats each command behind its prompt before it answers.
	answer, err := until(l.stdout, "\n"+mark)
	if err != nil {
		return err
	}
	complaint, err := until(l.stderr, "error: "+mark+"\n")
	if err != nil {
		return err
	}
	_, answer, _ = strings.Cut(answer, "\n")
	answer, _, _ = strings.Cut(answer, "virsh # echo --err")
	if complaint != "" {
		return &run.ExitError{Code: 1, Message: "virsh: exit status 1\n" + strings.TrimSpace(complaint)}
	}
	_, err = io.WriteString(stdout, answer)
	return err
}

// until reads up to the end and returns what comes before it.
func until(r *bufio.Reader, end string) (string, error) {
	var b strings.Builder
	for !strings.HasSuffix(b.String(), end) {
		c, err := r.ReadByte()
		if err != nil {
			return "", fmt.Errorf("virsh ended after %q: %w", b.String(), err)
		}
		b.WriteByte(c)
	}
	return strings.TrimSuffix(b.String(), end), nil
}
