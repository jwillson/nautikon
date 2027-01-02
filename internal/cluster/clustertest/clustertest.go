// Package clustertest starts the API server of a cluster for tests. There are no nodes and no
// controllers, so nothing happens by itself: a test says what they would report.
package clustertest

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/run"
)

// The project controller-runtime publishes these for tests like this one.
const (
	envtest       = "https://github.com/kubernetes-sigs/controller-tools/releases/download/envtest-v1.38.0/envtest-v1.38.0-linux-amd64.tar.gz"
	envtestSHA256 = "57426dac293d676c3c9f27855f7363f3bb6dbde1ba609faba65219d7154756e8"
)

// Server is the API server of a cluster.
type Server struct {
	Kubeconfig string // the path of the file that lets somebody in
	Kubectl    string // the path of the program

	t *testing.T
}

// New starts an API server, which ends with the test.
func New(t *testing.T) *Server {
	t.Helper()
	if testing.Short() {
		t.Skip("it starts an API server")
	}
	program := func(name string) string {
		return hosttest.Program(t, host.Download{Name: name, URL: envtest, SHA256: envtestSHA256, Program: name})
	}
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ports := freePorts(t, 3)
	files := map[string]string{
		"accounts.key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
		"tokens.csv":   "token,admin,admin,system:masters\n",
		"kubeconfig": fmt.Sprintf(`apiVersion: v1
kind: Config
clusters: [{name: test, cluster: {server: 'https://127.0.0.1:%d', certificate-authority: %s}}]
users: [{name: admin, user: {token: token}}]
contexts: [{name: test, context: {cluster: test, user: admin}}]
current-context: test
`, ports[2], path("certs/apiserver.crt")),
	}
	for name, text := range files {
		if err := os.WriteFile(path(name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{Kubeconfig: path("kubeconfig"), Kubectl: hosttest.Program(t, host.Kubectl), t: t}
	etcd := fmt.Sprintf("http://127.0.0.1:%d", ports[0])
	s.start(program("etcd"), "--data-dir="+path("data"), "--unsafe-no-fsync", "--log-level=error",
		"--listen-client-urls="+etcd, "--advertise-client-urls="+etcd, fmt.Sprintf("--listen-peer-urls=http://127.0.0.1:%d", ports[1]))
	s.start(program("kube-apiserver"), "--etcd-servers="+etcd, "--bind-address=127.0.0.1", fmt.Sprintf("--secure-port=%d", ports[2]),
		"--cert-dir="+path("certs"), "--service-cluster-ip-range=203.0.113.0/24", "--token-auth-file="+path("tokens.csv"), "--authorization-mode=RBAC",
		"--service-account-issuer=https://kubernetes.default.svc", "--service-account-key-file="+path("accounts.key"), "--service-account-signing-key-file="+path("accounts.key"),
		"--disable-admission-plugins=ServiceAccount", "--allow-privileged")
	for end := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		connection, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", fmt.Sprintf("127.0.0.1:%d", ports[2]))
		if err == nil {
			if err = connection.Close(); err == nil {
				_, err = s.Try("", "get", "--raw=/readyz")
			}
		}
		if err == nil {
			return s
		}
		if time.Now().After(end) {
			t.Fatal(err)
		}
	}
}

// start starts a program that goes on until the test ends.
func (s *Server) start(args ...string) {
	s.t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run.Run(ctx, run.Cmd{Args: args, Grace: time.Second}) }()
	s.t.Cleanup(func() {
		stop()
		if err := <-done; !errors.Is(err, context.Canceled) {
			s.t.Errorf("%s ended before the test: %v", filepath.Base(args[0]), err)
		}
	})
}

// freePorts returns ports that nobody has.
func freePorts(t *testing.T, n int) (ports []int) {
	t.Helper()
	for range n {
		l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := l.Close(); err != nil {
				t.Error(err)
			}
		}()
		ports = append(ports, l.Addr().(*net.TCPAddr).Port) //nolint:forcetypeassert // it listens with TCP
	}
	return ports
}

// Try runs kubectl, and returns what it prints.
func (s *Server) Try(stdin string, args ...string) (string, error) {
	var out strings.Builder
	err := run.Run(s.t.Context(), run.Cmd{
		Args:  append([]string{s.Kubectl, "--kubeconfig=" + s.Kubeconfig, "--cache-dir=" + filepath.Join(filepath.Dir(s.Kubeconfig), "cache")}, args...),
		Env:   []string{"KUBERC=off"}, // without the settings of whoever runs the tests
		Stdin: strings.NewReader(stdin), Stdout: &out,
	})
	return strings.TrimSpace(out.String()), err
}

// Do runs kubectl, which has to succeed.
func (s *Server) Do(args ...string) string {
	s.t.Helper()
	out, err := s.Try("", args...)
	if err != nil {
		s.t.Fatal(err)
	}
	return out
}

// Apply makes or changes objects, for somebody who has this name.
func (s *Server) Apply(owner string, objects ...any) {
	s.t.Helper()
	s.apply(objects, "--field-manager="+owner)
}

// Reports sets the status of objects, as a controller would.
func (s *Server) Reports(objects ...any) {
	s.t.Helper()
	s.apply(objects, "--field-manager=controller", "--subresource=status")
}

func (s *Server) apply(objects []any, options ...string) {
	s.t.Helper()
	data, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "List", "items": objects})
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := s.Try(string(data), append([]string{"apply", "--server-side", "--force-conflicts", "--filename=-"}, options...)...); err != nil {
		s.t.Fatal(err)
	}
}

// Change changes some fields in the status of an object.
func (s *Server) Change(namespace, object string, status map[string]any) {
	s.t.Helper()
	patch, err := json.Marshal(map[string]any{"status": status})
	if err != nil {
		s.t.Fatal(err)
	}
	s.Do("patch", object, "--namespace="+namespace, "--subresource=status", "--type=merge", "--patch="+string(patch))
}
