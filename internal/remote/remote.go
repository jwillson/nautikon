// Package remote works on other machines over ssh.
package remote

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/jwillson/nautikon/internal/run"
)

// Machine is a machine with an ssh server.
type Machine struct {
	Name     string
	Address  netip.AddrPort
	User     string        // who may become root without a password
	Login    ssh.Signer    // the key with which this user logs in
	HostKey  ssh.PublicKey // by which the machine proves who it is
	Patience time.Duration // how long it may take to answer. 0 means 10 seconds.
	Dial     Dial          // connects to it. nil means over the network.
}

// Dial is the type of net.Dialer's DialContext.
type Dial func(ctx context.Context, network, address string) (net.Conn, error)

// OtherMachineError says that whoever answers can't prove to be the machine.
type OtherMachineError struct {
	Name    string
	Address netip.Addr
}

func (e *OtherMachineError) Error() string {
	return fmt.Sprintf("another machine than %s answers at %s", e.Name, e.Address)
}

// Run runs a script as root and returns what it prints. The script ends at its first
// failure. Everybody on the machine can see its text, so a secret belongs into stdin.
//
// A script goes on when nautikon ends before it. The next one waits for it.
func (m Machine) Run(ctx context.Context, script string, stdin io.Reader) (string, error) {
	dial := m.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: m.patience()}).DialContext
	}
	conn, err := dial(ctx, "tcp", m.Address.String())
	if err != nil {
		return "", m.failed(ctx, "doesn't answer at "+m.Address.String(), err)
	}
	hangUp := func() {
		_ = conn.Close() //nolint:errcheck // whatever was still to come, nobody waits for it
	}
	defer hangUp()
	defer context.AfterFunc(ctx, hangUp)()

	client, err := m.login(ctx, conn)
	if err != nil {
		return "", err
	}
	session, err := client.NewSession()
	if err != nil {
		return "", m.failed(ctx, "broke off the connection", err)
	}
	var out strings.Builder
	var end run.Tail
	session.Stdin, session.Stdout, session.Stderr = stdin, &out, &end
	// Any file that is always there does for the lock. With -o, a service that the script
	// starts doesn't keep it.
	err = session.Run("sudo -n flock -o /etc/machine-id bash -euo pipefail -c " + run.Quote(script))
	if exit, ok := errors.AsType[*ssh.ExitError](err); ok {
		message := fmt.Sprintf("%s: exit status %d\n%s", m.Name, exit.ExitStatus(), end.Lines())
		return "", &run.ExitError{Code: exit.ExitStatus(), Message: strings.TrimSpace(message)}
	}
	if err != nil {
		return "", m.failed(ctx, "broke off the connection", err)
	}
	return out.String(), nil
}

// Wait waits until the machine lets nautikon in.
func (m Machine) Wait(ctx context.Context) error {
	var reason error
	for {
		_, err := m.Run(ctx, "true", nil)
		if err == nil {
			return nil
		}
		if ctx.Err() == nil {
			reason = err
		}
		select {
		case <-ctx.Done():
			return errors.Join(context.Cause(ctx), reason)
		case <-time.After(time.Second):
		}
	}
}

// login makes sure that it is the right machine before it shows the key.
func (m Machine) login(ctx context.Context, conn net.Conn) (*ssh.Client, error) {
	if err := conn.SetDeadline(time.Now().Add(m.patience())); err != nil {
		return nil, m.failed(ctx, "broke off the connection", err)
	}
	what := "doesn't answer at " + m.Address.String()
	c, channels, requests, err := ssh.NewClientConn(conn, m.Address.String(), &ssh.ClientConfig{
		User: m.User,
		Auth: []ssh.AuthMethod{ssh.PublicKeys(m.Login)},
		// Without this it could show a key of another type, which nobody knows.
		HostKeyAlgorithms: []string{m.HostKey.Type()},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if !bytes.Equal(key.Marshal(), m.HostKey.Marshal()) {
				what = ""
				return &OtherMachineError{m.Name, m.Address.Addr()}
			}
			what = "doesn't let nautikon in"
			return nil
		},
	})
	if err != nil {
		return nil, m.failed(ctx, what, err)
	}
	return ssh.NewClient(c, channels, requests), conn.SetDeadline(time.Time{})
}

func (m Machine) patience() time.Duration { return cmp.Or(m.Patience, 10*time.Second) }

func (m Machine) failed(ctx context.Context, what string, err error) error {
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("%s: %w", m.Name, context.Cause(ctx))
	case what == "":
		return err
	default:
		return fmt.Errorf("%s %s: %w", m.Name, what, err)
	}
}
