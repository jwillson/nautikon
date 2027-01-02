// Package run starts other programs. Nothing else in nautikon does.
package run

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Cmd is a program to start.
type Cmd struct {
	Args   []string  // the program and its arguments
	Env    []string  // NAME=value, added to the environment of nautikon
	Stdin  io.Reader // nil for no input
	Stdout io.Writer // nil to drop it
	Stderr io.Writer // nil to put its end into the error if the program fails

	// Grace is the time that the program has to stop by itself after the
	// context is cancelled. Then it is killed. 0 means 10 seconds.
	Grace time.Duration
}

// Func is the type of Run. Code that starts programs takes a Func, so that a
// test can replace it.
type Func func(context.Context, Cmd) error

// ErrNotFound is the error for a program that is not installed.
var ErrNotFound = exec.ErrNotFound

// ExitError is the error of a program that started and then failed. It names
// the program and not the arguments, which can hold a secret.
type ExitError struct {
	Code    int // -1 if a signal ended the program
	Message string
}

func (e *ExitError) Error() string { return e.Message }

// Run starts a program and waits until it ends.
func Run(ctx context.Context, c Cmd) error {
	cmd := exec.CommandContext(ctx, c.Args[0], c.Args[1:]...)
	// In English, because nautikon reads what some programs write.
	cmd.Env = slices.Concat(os.Environ(), []string{"LC_ALL=C"}, c.Env)
	cmd.Stdin = c.Stdin
	cmd.Stdout = c.Stdout
	cmd.Stderr = c.Stderr
	var end Tail
	if c.Stderr == nil {
		cmd.Stderr = &end
	}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = cmp.Or(c.Grace, 10*time.Second)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:    true,            // no terminal: Ctrl-C only reaches nautikon, and nothing can wait for a password
		Pdeathsig: syscall.SIGKILL, // nothing goes on once nautikon itself is gone
	}
	// That signal comes as soon as the thread ends that has started the program.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	err := cmd.Run()
	name := filepath.Base(c.Args[0])
	if sum, program, ok := strings.Cut(name, "."); ok && len(sum) == 2*sha256.Size {
		name = program // nautikon has downloaded it, and the checksum is in the name of the file
	}
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("%s: %w", name, context.Cause(ctx))
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil // it succeeded, and only a child of it still has the output open
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		message := fmt.Sprintf("%s: %s\n%s", name, exit, end.Lines())
		return &ExitError{exit.ExitCode(), strings.TrimSpace(message)}
	}
	return err
}

// Find says whether a program is installed, also if only root has its folder in PATH.
func Find(program string) bool {
	for _, folder := range []string{"", "/usr/sbin", "/sbin"} {
		if _, err := exec.LookPath(filepath.Join(folder, program)); err == nil {
			return true
		}
	}
	return false
}

// Quote makes one word in a shell of each text.
func Quote(words ...string) string {
	quoted := make([]string, len(words))
	for i, word := range words {
		quoted[i] = "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
	}
	return strings.Join(quoted, " ")
}

// Tail keeps the end of what is written to it.
type Tail struct {
	kept []byte
	cut  bool
}

const tailSize = 4096

func (t *Tail) Write(p []byte) (int, error) {
	t.kept = append(t.kept, p...)
	if extra := len(t.kept) - tailSize; extra > 0 {
		t.kept = append(t.kept[:0], t.kept[extra:]...)
		t.cut = true
	}
	return len(p), nil
}

// Lines returns the end without the line that was cut.
func (t *Tail) Lines() []byte {
	if t.cut {
		if _, rest, ok := bytes.Cut(t.kept, []byte("\n")); ok {
			return rest
		}
	}
	return t.kept
}
