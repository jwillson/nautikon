package run_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jwillson/nautikon/internal/run"
)

// The tests need programs that behave in special ways. So they start this test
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
	case "session":
		id, _, failed := syscall.Syscall(syscall.SYS_GETSID, 0, 0, 0)
		fmt.Println("its own session:", failed == 0 && int(id) == os.Getpid())
	case "start another":
		fmt.Println(os.Getpid())
		c := command("wait")
		c.Stdout = os.Stdout
		if err := run.Run(context.Background(), c); err != nil {
			return 1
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

// ssh reads its input to the end. If that were nautikon's own, a list that nautikon
// is working through would be gone after the first machine.
func TestAProgramNeverReadsTheInputOfNautikon(t *testing.T) {
	ours, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString("for nautikon"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	stdin := os.Stdin
	os.Stdin = ours
	t.Cleanup(func() { os.Stdin = stdin })

	var stdout bytes.Buffer
	c := command("echo")
	c.Stdout = &stdout
	if err := run.Run(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if got := stdout.String(); got != "[]\n" {
		t.Errorf("the program wrote %q, want only its empty arguments", got)
	}
	if left, err := io.ReadAll(ours); err != nil || string(left) != "for nautikon" {
		t.Errorf("nautikon can still read %q (%v), want all of its input", left, err)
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

// A secret can be in the arguments, and errors are shown and copied.
func TestAnErrorNamesTheProgramButNotItsArguments(t *testing.T) {
	c := command("fail", "--token", "hush")
	err := run.Run(t.Context(), c)
	if err == nil || strings.Contains(err.Error(), "hush") {
		t.Errorf("error %v, want one without the arguments", err)
	}
	// What nautikon has downloaded has its checksum in its name, which helps nobody.
	c.Args[0] = filepath.Join(t.TempDir(), strings.Repeat("0123456789abcdef", 4)+".tool")
	if err := os.Symlink(os.Args[0], c.Args[0]); err != nil {
		t.Fatal(err)
	}
	if err := run.Run(t.Context(), c); err == nil || !strings.HasPrefix(err.Error(), "tool: exit status 3") {
		t.Errorf("got %v", err)
	}
	err = run.Run(t.Context(), run.Cmd{Args: []string{"nautikon-no-such-program", "hush"}})
	if err == nil || !strings.Contains(err.Error(), "nautikon-no-such-program") || strings.Contains(err.Error(), "hush") {
		t.Errorf("error %v, want one that names the program, without the arguments", err)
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

// The terminal belongs to a session. In one of its own, a program doesn't get Ctrl-C,
// so nautikon can decide what to finish and what to stop. And if it wants to ask for a
// password, it fails. With the terminal of nautikon it would wait for ever, because it
// runs in the background: virsh does that for users who may not use libvirt.
func TestProgramsHaveNoTerminal(t *testing.T) {
	var out strings.Builder
	c := command("session")
	c.Stdout = &out
	if err := run.Run(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	if want := "its own session: true\n"; out.String() != want {
		t.Errorf("the program says %q, want %q", out.String(), want)
	}
}

// killAtReady kills the program whose ID it gets first, once another one is ready.
type killAtReady struct{ output strings.Builder }

func (w *killAtReady) Write(p []byte) (int, error) {
	n, err := w.output.Write(p)
	if id, rest, _ := strings.Cut(w.output.String(), "\n"); rest == "ready\n" {
		pid, err := strconv.Atoi(id)
		if err != nil {
			return n, err
		}
		return n, syscall.Kill(pid, syscall.SIGKILL)
	}
	return n, err
}

func TestNothingGoesOnWithoutNautikon(t *testing.T) {
	out := &killAtReady{}
	c := command("start another")
	c.Stdout = out
	if err := run.Run(t.Context(), c); err == nil {
		t.Error("nobody killed the program")
	}
	// The other one still has the output open, if it goes on.
	if strings.Contains(out.output.String(), "survived") {
		t.Errorf("a program went on: %q", out.output.String())
	}
}

func TestTheEnvironmentIsPassedOnInEnglish(t *testing.T) {
	t.Setenv("NAUTIKON_TEST", "passed on")
	t.Setenv("LC_ALL", "de_DE.UTF-8") // nautikon reads what programs write
	var out strings.Builder
	err := run.Run(t.Context(), run.Cmd{
		Args:   []string{"sh", "-c", `echo "$NAUTIKON_TEST, $LC_ALL, $ADDED"`},
		Env:    []string{"ADDED=added"},
		Stdout: &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := "passed on, C, added\n"; out.String() != want {
		t.Errorf("the program sees %q, want %q", out.String(), want)
	}
}

// The child keeps the output open. That is not a failure of the program.
func TestAProgramMayLeaveAChildBehind(t *testing.T) {
	var out strings.Builder
	err := run.Run(t.Context(), run.Cmd{
		Args:   []string{"sh", "-c", "echo done; sleep 5 & exit 0"},
		Stdout: &out,
		Grace:  50 * time.Millisecond,
	})
	if err != nil || out.String() != "done\n" {
		t.Errorf("error %v, output %q; want none and %q", err, out.String(), "done\n")
	}
}

// Whoever sets a time limit can say what it means.
func TestTheReasonForAnEndIsPassedOn(t *testing.T) {
	ctx, cancel := context.WithTimeoutCause(t.Context(), time.Millisecond, errors.New("nobody answers"))
	defer cancel()
	err := run.Run(ctx, run.Cmd{Args: []string{"sleep", "60"}})
	if err == nil || err.Error() != "sleep: nobody answers" {
		t.Errorf("error %v, want the reason", err)
	}
}

// A user who isn't root often doesn't have the folder of a program like dnsmasq in PATH.
func TestFind(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	for program, want := range map[string]bool{"sh": true, "nologin": true, "nautikon-no-such-program": false} {
		if got := run.Find(program); got != want {
			t.Errorf("%s: found is %v, want %v", program, got, want)
		}
	}
}
