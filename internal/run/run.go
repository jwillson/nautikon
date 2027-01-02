// Package run starts other programs. Nothing else in nautikon does.
package run

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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

// ExitError is the error of a program that started and then failed.
type ExitError struct {
	Code    int // -1 if a signal ended the program
	message string
}

func (e *ExitError) Error() string { return e.message }

// Run starts a program and waits until it ends.
func Run(ctx context.Context, c Cmd) error {
	cmd := exec.CommandContext(ctx, c.Args[0], c.Args[1:]...)
	cmd.Env = append(os.Environ(), c.Env...)
	cmd.Stdin = c.Stdin
	cmd.Stdout = c.Stdout
	cmd.Stderr = c.Stderr
	var end tail
	if c.Stderr == nil {
		cmd.Stderr = &end
	}
	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			return cmd.Process.Kill() // Windows can't send a signal
		}
		return nil
	}
	cmd.WaitDelay = cmp.Or(c.Grace, 10*time.Second)

	err := cmd.Run()
	name := filepath.Base(c.Args[0])
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("%s: %w", name, ctx.Err())
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		message := fmt.Sprintf("%s: %s\n%s", name, exit, end.lines())
		return &ExitError{exit.ExitCode(), string(bytes.TrimSpace([]byte(message)))}
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		// The program succeeded, and left a child that keeps its output open.
		return nil
	}
	return err
}

// tail keeps the end of what is written to it.
type tail struct {
	kept []byte
	cut  bool
}

const tailSize = 4096

func (t *tail) Write(p []byte) (int, error) {
	t.kept = append(t.kept, p...)
	if extra := len(t.kept) - tailSize; extra > 0 {
		t.kept = append(t.kept[:0], t.kept[extra:]...)
		t.cut = true
	}
	return len(p), nil
}

// lines returns the end without the line that was cut.
func (t *tail) lines() []byte {
	if t.cut {
		if _, rest, ok := bytes.Cut(t.kept, []byte("\n")); ok {
			return rest
		}
	}
	return t.kept
}
