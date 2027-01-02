package clustertest

import (
	"fmt"
	"net"
	"syscall"
	"testing"
)

// Between the moment when a test chooses a port and the one when its server listens there, nobody
// else gets it. The server gets every connection.
func TestAPortForAServer(t *testing.T) {
	address := fmt.Sprintf("127.0.0.1:%d", reserve(t))
	if somebody, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", address); err == nil {
		t.Errorf("somebody else gets %s: %v", address, somebody.Close())
	}
	server, err := (&net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) (err error) {
		if outside := c.Control(func(socket uintptr) { err = share(int(socket)) }); outside != nil {
			return outside
		}
		return err
	}}).Listen(t.Context(), "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		client, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		its, err := server.Accept()
		if err != nil {
			t.Fatal(err)
		}
		if its.RemoteAddr().String() != client.LocalAddr().String() {
			t.Error("it is somebody else's connection")
		}
		for _, c := range []net.Conn{client, its} {
			if err := c.Close(); err != nil {
				t.Error(err)
			}
		}
	}
	if err := server.Close(); err != nil {
		t.Error(err)
	}
}
