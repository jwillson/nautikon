package remote_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/jwillson/nautikon/internal/remote"
	"github.com/jwillson/nautikon/internal/run"
)

func newKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// server is a machine with ssh. It runs what it is told, with this computer's shell.
type server struct {
	t        *testing.T
	listener net.Listener
	config   *ssh.ServerConfig
	path     string // where the shell finds a sudo that needs no password

	mu       sync.Mutex
	commands []string
}

// start starts a machine that lets one key in, and returns how to reach it.
func start(t *testing.T) (*server, remote.Machine) {
	t.Helper()
	login, host := newKey(t), newKey(t)
	s := &server{t: t, path: t.TempDir(), config: &ssh.ServerConfig{
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if c.User() != "nautikon" || !bytes.Equal(key.Marshal(), login.PublicKey().Marshal()) {
				return nil, errors.New("unknown")
			}
			return nil, nil
		},
	}}
	// It also has a key of a type that an ssh client would rather see.
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	other, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	s.config.AddHostKey(other)
	s.config.AddHostKey(host)
	// Each machine has a lock of its own, and not the one of this computer.
	lock := filepath.Join(s.path, "lock")
	sudo := `#!/bin/sh
[ "$1" = -n ] || exit 1
shift
for a; do
	shift
	[ "$a" = /etc/machine-id ] && a=` + lock + `
	set -- "$@" "$a"
done
exec "$@"
`
	if err := errors.Join(os.WriteFile(lock, nil, 0o600), os.WriteFile(filepath.Join(s.path, "sudo"), []byte(sudo), 0o700)); err != nil {
		t.Fatal(err)
	}
	if s.listener, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := s.listener.Accept()
			if err != nil {
				return
			}
			wg.Go(func() { s.serve(ctx, conn) })
		}
	})
	t.Cleanup(func() {
		cancel()
		if err := s.listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
		wg.Wait()
	})
	return s, remote.Machine{
		Name: "example-gateway", Address: netip.MustParseAddrPort(s.listener.Addr().String()),
		User: "nautikon", Login: login, HostKey: host.PublicKey(),
	}
}

func (s *server) serve(ctx context.Context, conn net.Conn) {
	c, channels, requests, err := ssh.NewServerConn(conn, s.config)
	if err != nil {
		return // the test says what it wants to see of that
	}
	go ssh.DiscardRequests(requests)
	for opened := range channels {
		channel, requests, err := opened.Accept()
		if err != nil {
			return
		}
		for r := range requests {
			if r.Type != "exec" {
				s.t.Errorf("there is a request for %q", r.Type)
				continue
			}
			var command struct{ Text string }
			if err := errors.Join(ssh.Unmarshal(r.Payload, &command), r.Reply(true, nil)); err != nil {
				s.t.Error(err)
			}
			s.mu.Lock()
			s.commands = append(s.commands, command.Text)
			s.mu.Unlock()
			go func() {
				err := run.Run(ctx, run.Cmd{
					Args: []string{"sh", "-c", command.Text}, Env: []string{"PATH=" + s.path + ":" + os.Getenv("PATH")},
					Stdin: channel, Stdout: channel, Stderr: channel.Stderr(),
				})
				code := struct{ Code uint32 }{}
				if exit, ok := errors.AsType[*run.ExitError](err); ok {
					code.Code = uint32(exit.Code)
				}
				_, err = channel.SendRequest("exit-status", false, ssh.Marshal(code))
				if err = errors.Join(err, channel.Close()); err != nil && ctx.Err() == nil {
					_ = c.Close() //nolint:errcheck // the other side is gone already, which some tests want
				}
			}()
		}
	}
}

func TestRunReturnsWhatTheScriptPrints(t *testing.T) {
	_, m := start(t)
	// A shell would change each of these if they weren't protected from it.
	const script = `
# It's a comment with an apostrophe.
name="a  b"
printf '%s\n' "$name" 'one $HOME "two" \ three' "$(echo four)"`
	got, err := m.Run(t.Context(), script, nil)
	if want := "a  b\none $HOME \"two\" \\ three\nfour\n"; err != nil || got != want {
		t.Errorf("got %q, %v, want %q", got, err, want)
	}
}

func TestRunPassesItsInputOn(t *testing.T) {
	_, m := start(t)
	data := make([]byte, 3<<20)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	got, err := m.Run(t.Context(), "cat", bytes.NewReader(data))
	if err != nil || got != string(data) {
		t.Errorf("%d of %d bytes come back, %v", len(got), len(data), err)
	}
	// Nobody waits for an input that there isn't.
	if got, err := m.Run(t.Context(), "cat; echo end", nil); err != nil || got != "end\n" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestAScriptEndsAtItsFirstFailure(t *testing.T) {
	_, m := start(t)
	_, err := m.Run(t.Context(), "echo secret >/dev/null\necho 'the disk is full' >&2\nsh -c 'exit 3'\necho 'went on' >&2", nil)
	if err == nil {
		t.Fatal("no error")
	}
	for _, part := range []string{"example-gateway", "3", "the disk is full"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("the error doesn't say %q: %v", part, err)
		}
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "went on") {
		t.Errorf("got %v", err)
	}
	if exit, ok := errors.AsType[*run.ExitError](err); !ok || exit.Code != 3 {
		t.Errorf("a program that failed gives another error: %#v", err)
	}
	for _, script := range []string{`echo "$never_set"`, "false | true"} {
		if _, err := m.Run(t.Context(), script, nil); err == nil {
			t.Errorf("%s is no error", script)
		}
	}
}

// How long a machine may take to answer says nothing about a script.
func TestALongScript(t *testing.T) {
	_, m := start(t)
	m.Patience = time.Second
	if got, err := m.Run(t.Context(), "sleep 1.5; echo end", nil); err != nil || got != "end\n" {
		t.Errorf("got %q, %v", got, err)
	}
}

// sshd lets a script go on when nautikon is gone.
func TestAScriptWaitsForTheOneBefore(t *testing.T) {
	_, m := start(t)
	file := filepath.Join(t.TempDir(), "file")
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	wg.Go(func() {
		if _, err := m.Run(ctx, "echo begin >"+file+"; sleep 1; echo end >>"+file, nil); err == nil {
			t.Error("the connection was there until the end")
		}
	})
	for range 5000 {
		if data, err := os.ReadFile(file); err == nil && len(data) > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	wg.Wait()
	if got, err := m.Run(t.Context(), "cat "+file, nil); err != nil || got != "begin\nend\n" {
		t.Errorf("got %q, %v", got, err)
	}
}

// What a script leaves running may not stop the next one.
func TestAServiceDoesNotHoldUpTheNextScript(t *testing.T) {
	_, m := start(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for range 2 {
		if _, err := m.Run(ctx, "sleep 20 >/dev/null 2>&1 &", nil); err != nil {
			t.Fatal(err)
		}
	}
}

func TestALongComplaintIsCut(t *testing.T) {
	_, m := start(t)
	_, err := m.Run(t.Context(), "seq 100000 >&2; exit 1", nil)
	if err == nil || len(err.Error()) > 5000 || !strings.HasSuffix(err.Error(), "\n99999\n100000") {
		t.Errorf("got %.300v", err)
	}
}

func TestAnotherMachineAtTheAddressGetsNothing(t *testing.T) {
	s, m := start(t)
	m.HostKey = newKey(t).PublicKey()
	_, err := m.Run(t.Context(), "echo secret", nil)
	if err == nil || !strings.Contains(err.Error(), "another machine than example-gateway answers at "+m.Address.Addr().String()) {
		t.Errorf("got %v", err)
	}
	// Waiting wouldn't help.
	if _, ok := errors.AsType[*remote.OtherMachineError](err); !ok {
		t.Errorf("it looks like any other error: %#v", err)
	}
	if len(s.commands) > 0 {
		t.Errorf("it got %q", s.commands)
	}
}

func TestAMachineThatDoesNotLetNautikonIn(t *testing.T) {
	_, m := start(t)
	m.Login = newKey(t)
	_, err := m.Run(t.Context(), "true", nil)
	if err == nil || !strings.Contains(err.Error(), "example-gateway doesn't let nautikon in") {
		t.Errorf("got %v", err)
	}
	if _, ok := errors.AsType[*remote.OtherMachineError](err); ok {
		t.Errorf("it looks like another machine: %v", err)
	}
}

func TestAnotherWayToAMachine(t *testing.T) {
	_, m := start(t)
	address := m.Address.String()
	m.Address = netip.MustParseAddrPort("192.0.2.1:22")
	m.Dial = func(ctx context.Context, network, to string) (net.Conn, error) {
		if network != "tcp" || to != "192.0.2.1:22" {
			t.Errorf("it calls %s %s", network, to)
		}
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	if got, err := m.Run(t.Context(), "echo here", nil); err != nil || got != "here\n" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestAMachineThatIsNotThere(t *testing.T) {
	s, m := start(t)
	if err := s.listener.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Run(t.Context(), "true", nil); err == nil || !strings.Contains(err.Error(), "example-gateway doesn't answer at "+m.Address.String()) {
		t.Errorf("got %v", err)
	}
}

// systemd opens the port before sshd is there.
func TestAMachineThatSaysNothing(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	}()
	m := remote.Machine{
		Name: "example-gateway", Address: netip.MustParseAddrPort(listener.Addr().String()),
		User: "nautikon", Login: newKey(t), HostKey: newKey(t).PublicKey(), Patience: 200 * time.Millisecond,
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	begin := time.Now()
	if _, err := m.Run(ctx, "true", nil); err == nil || !strings.Contains(err.Error(), "example-gateway doesn't answer at "+m.Address.String()) {
		t.Errorf("got %v", err)
	}
	if took := time.Since(begin); took > 5*time.Second {
		t.Errorf("it took %v", took)
	}
}

func TestWaitTriesUntilTheMachineIsThere(t *testing.T) {
	s, m := start(t)
	if err := s.listener.Close(); err != nil {
		t.Fatal(err)
	}
	// Nobody is there, and the reason for that is more useful than the time that is over.
	ctx, cancel := context.WithTimeoutCause(t.Context(), 300*time.Millisecond, errors.New("it took too long"))
	defer cancel()
	err := m.Wait(ctx)
	if err == nil || !strings.Contains(err.Error(), "it took too long") || !strings.Contains(err.Error(), "connection refused") {
		t.Errorf("got %v", err)
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		time.Sleep(300 * time.Millisecond)
		listener, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(m.Address))
		if err != nil {
			t.Error(err)
			return
		}
		defer func() {
			if err := listener.Close(); err != nil {
				t.Error(err)
			}
		}()
		if err := listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Error(err)
		}
		conn, err := listener.Accept()
		if err != nil {
			t.Error(err)
			return
		}
		s.serve(t.Context(), conn)
	})
	ctx, cancel = context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := m.Wait(ctx); err != nil {
		t.Error(err)
	}
	wg.Wait()
}

func TestRunEndsWithItsContext(t *testing.T) {
	_, m := start(t)
	ctx, cancel := context.WithTimeoutCause(t.Context(), 300*time.Millisecond, errors.New("it took too long"))
	defer cancel()
	begin := time.Now()
	_, err := m.Run(ctx, "sleep 60", nil)
	if err == nil || !strings.Contains(err.Error(), "it took too long") {
		t.Errorf("got %v", err)
	}
	if took := time.Since(begin); took > 5*time.Second {
		t.Errorf("it took %v", took)
	}
}
