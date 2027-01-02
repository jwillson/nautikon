package run_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jwillson/nautikon/internal/run"
)

// The tests need programs that exist on every system. So they start this test
// binary again, and the variable says what it does then.
const programVar = "NAUTIKON_TEST_PROGRAM"

func TestMain(m *testing.M) {
	if name, ok := os.LookupEnv(programVar); ok {
		os.Exit(program(name))
	}
	os.Exit(m.Run())
}

func program(name string) int {
	switch name {
	case "echo":
		fmt.Printf("%q\n", os.Args[1:])
		if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
			return 1
		}
	case "fail":
		fmt.Fprintln(os.Stderr, "the disk is full")
		return 3
	case "fail after a lot of output":
		for i := range 100_000 {
			fmt.Fprintln(os.Stderr, "line", i)
		}
		return 1
	case "leave a child":
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), programVar+"=wait")
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			return 1
		}
		fmt.Println("done")
	case "wait":
		waitAndSurvive()
	case "wait and ignore the signal":
		signal.Ignore(syscall.SIGTERM)
		waitAndSurvive()
	case "wait and clean up":
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGTERM)
		fmt.Println("ready")
		select {
		case <-stop:
			fmt.Println("cleaned up")
		case <-time.After(survival):
			fmt.Println("survived")
		}
	default:
		fmt.Fprintln(os.Stderr, "no such test program:", name)
		return 99
	}
	return 0
}

// survival is how long a program lives that nothing stops. It is shorter than
// the default Grace, so a test that expects an early stop can tell.
const survival = 5 * time.Second

func waitAndSurvive() {
	fmt.Println("ready")
	time.Sleep(survival)
	fmt.Println("survived")
}

func command(name string, args ...string) run.Cmd {
	return run.Cmd{
		Args: append([]string{os.Args[0]}, args...),
		Env:  []string{programVar + "=" + name},
	}
}

func TestArgumentsAndInputArriveUnchanged(t *testing.T) {
	var stdout bytes.Buffer
	c := command("echo", "two words", `"$HOME"`, "")
	c.Stdin = strings.NewReader("the input")
	c.Stdout = &stdout
	if err := run.Run(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	want := `["two words" "\"$HOME\"" ""]` + "\nthe input"
	if got := stdout.String(); got != want {
		t.Errorf("the program got %s\nwant %s", got, want)
	}
}

func TestAFailureHasTheExitCodeAndTheErrorOutput(t *testing.T) {
	err := run.Run(t.Context(), command("fail"))
	exit, ok := errors.AsType[*run.ExitError](err)
	if !ok {
		t.Fatalf("error %v, want an ExitError", err)
	}
	if exit.Code != 3 {
		t.Errorf("exit code %d, want 3", exit.Code)
	}
	if !strings.Contains(err.Error(), "the disk is full") {
		t.Errorf("error %q, want it to say what the program said", err)
	}
}

func TestErrorOutputThatWasShownIsNotRepeated(t *testing.T) {
	var stderr bytes.Buffer
	c := command("fail")
	c.Stderr = &stderr
	err := run.Run(t.Context(), c)
	if got := stderr.String(); got != "the disk is full\n" {
		t.Errorf("stderr %q, want what the program wrote", got)
	}
	if err == nil || strings.Contains(err.Error(), "the disk is full") {
		t.Errorf("error %v, want one that leaves out the program's own output", err)
	}
}

func TestOnlyTheEndOfLongErrorOutputIsKept(t *testing.T) {
	err := run.Run(t.Context(), command("fail after a lot of output"))
	if err == nil {
		t.Fatal("no error")
	}
	text := err.Error()
	if !strings.HasSuffix(text, "\nline 99999") {
		t.Errorf("the error ends with %q, want the last line", text[max(0, len(text)-40):])
	}
	if len(text) > 10_000 {
		t.Errorf("the error is %d bytes long", len(text))
	}
	for line := range strings.Lines(text[strings.Index(text, "\n")+1:]) {
		if !strings.HasPrefix(line, "line ") {
			t.Errorf("the error has a line that was cut: %q", line)
		}
	}
}

// virtual machines and daemons stay when the program that started them is done.
func TestAProgramThatLeavesAChildHasNotFailed(t *testing.T) {
	c := command("leave a child")
	var stdout bytes.Buffer
	c.Stdout = &stdout
	c.Grace = 200 * time.Millisecond
	start := time.Now()
	if err := run.Run(t.Context(), c); err != nil || !strings.Contains(stdout.String(), "done") {
		t.Errorf("error %v, output %q; want no error and \"done\"", err, &stdout)
	}
	if time.Since(start) >= survival {
		t.Error("it waited for the child")
	}
}

func TestAMissingProgramIsNamed(t *testing.T) {
	err := run.Run(t.Context(), run.Cmd{Args: []string{"nautikon-no-such-program"}})
	if err == nil || !strings.Contains(err.Error(), "nautikon-no-such-program") {
		t.Errorf("error %v, want one that names the program", err)
	}
	if !errors.Is(err, run.ErrNotFound) {
		t.Errorf("error %v is not run.ErrNotFound", err)
	}
}

// cancelAtOutput cancels as soon as the program has written something.
type cancelAtOutput struct {
	cancel context.CancelFunc
	output bytes.Buffer // not embedded: its ReadFrom would bypass Write
}

func (w *cancelAtOutput) Write(p []byte) (int, error) {
	w.cancel()
	return w.output.Write(p)
}

func TestCancelling(t *testing.T) {
	tests := []struct {
		program string
		grace   time.Duration
		want    string // everything the program got to write
	}{
		{"wait", 0, "ready\n"},
		{"wait and ignore the signal", 500 * time.Millisecond, "ready\n"},
		{"wait and clean up", 0, "ready\ncleaned up\n"},
	}
	for _, tt := range tests {
		t.Run(tt.program, func(t *testing.T) {
			if runtime.GOOS == "windows" && tt.program != "wait" {
				t.Skip("Windows has no signal that asks a program to stop")
			}
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stdout := &cancelAtOutput{cancel: cancel}
			c := command(tt.program)
			c.Stdout = stdout
			c.Grace = tt.grace
			err := run.Run(ctx, c)
			if !errors.Is(err, context.Canceled) {
				t.Errorf("error %v, want context.Canceled", err)
			}
			if got := stdout.output.String(); got != tt.want {
				t.Errorf("the program wrote %q, want %q", got, tt.want)
			}
		})
	}
}
