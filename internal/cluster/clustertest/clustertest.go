// Package clustertest starts the API server of a cluster for tests. There are no nodes and no
// controllers, so nothing happens by itself: a test says what they would report.
package clustertest

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
)

// The project controller-runtime publishes these for tests like this one.
const (
	envtest       = "https://github.com/kubernetes-sigs/controller-tools/releases/download/envtest-v1.38.0/envtest-v1.38.0-linux-amd64.tar.gz"
	envtestSHA256 = "57426dac293d676c3c9f27855f7363f3bb6dbde1ba609faba65219d7154756e8"
)

// Server is the API server of a cluster.
type Server struct {
	URL        string
	Kubeconfig string // the path of the file that lets somebody in
	Kubectl    string // the path of the program

	// Stumbles says how often Installing fails to install a machine before it does.
	Stumbles map[string]int

	// Overlooks has the kinds of objects whose controllers don't notice at first that the
	// cluster is paused. They look at an object again when it is another version than this one.
	Overlooks map[string]string

	t      *testing.T
	client *http.Client
}

// New starts an API server, which ends with the test. It can get options beside its own.
func New(t *testing.T, options ...string) *Server {
	t.Helper()
	return serve(t, t.TempDir(), 0, options)
}

// NewWith starts one that belongs to a CA, like that of a real cluster. Whoever has a certificate
// of it gets in. The port 0 stands for any that is free.
func NewWith(t *testing.T, keys secrets.Cluster, port int) *Server {
	t.Helper()
	ca, err := tls.X509KeyPair(keys.Certificate, keys.Key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, key := identify(t, "kube-apiserver", &ca)
	// The API server takes what it finds there.
	dir := Folder(t, map[string]string{
		"certs/ca.crt":        string(keys.Certificate),
		"certs/apiserver.crt": certificate + string(keys.Certificate),
		"certs/apiserver.key": key,
	})
	return serve(t, dir, port, []string{"--client-ca-file=" + filepath.Join(dir, "certs/ca.crt")})
}

// identify returns a certificate for a program on this computer, and its key. Without a CA, the
// certificate stands for itself.
func identify(t *testing.T, name string, ca *tls.Certificate) (certificate, private string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	its := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ca == nil {
		its.IsCA, its.BasicConstraintsValid, its.KeyUsage = true, true, its.KeyUsage|x509.KeyUsageCertSign
		ca = &tls.Certificate{Leaf: its, PrivateKey: key}
	}
	der, err := x509.CreateCertificate(rand.Reader, its, ca.Leaf, key.Public(), ca.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

// serve starts the server, with all that it keeps in a folder.
func serve(t *testing.T, dir string, port int, options []string) *Server {
	t.Helper()
	if testing.Short() {
		t.Skip("it starts an API server")
	}
	program := func(name string) string {
		return hosttest.Program(t, host.Download{Name: name, URL: envtest, SHA256: envtestSHA256, Program: name})
	}
	path := func(name string) string { return filepath.Join(dir, name) }
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	port = cmp.Or(port, reserve(t))
	url := fmt.Sprintf("https://127.0.0.1:%d", port)
	files := map[string]string{
		"accounts.key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
		"tokens.csv":   "token,admin,admin,system:masters\n",
		"kubeconfig": fmt.Sprintf(`apiVersion: v1
kind: Config
clusters: [{name: test, cluster: {server: '%s', certificate-authority: %s}}]
users: [{name: admin, user: {token: token}}]
contexts: [{name: test, context: {cluster: test, user: admin}}]
current-context: test
`, url, path("certs/apiserver.crt")),
	}
	for name, text := range files {
		if err := os.WriteFile(path(name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{URL: url, Kubeconfig: path("kubeconfig"), Kubectl: hosttest.Program(t, host.Kubectl), t: t}
	etcd := fmt.Sprintf("http://127.0.0.1:%d", reserve(t))
	s.start(program("etcd"), "--data-dir="+path("data"), "--unsafe-no-fsync", "--log-level=error", "--socket-reuse-port",
		"--listen-client-urls="+etcd, "--advertise-client-urls="+etcd, fmt.Sprintf("--listen-peer-urls=http://127.0.0.1:%d", reserve(t)))
	s.start(append([]string{
		program("kube-apiserver"), "--etcd-servers=" + etcd, "--bind-address=127.0.0.1", fmt.Sprintf("--secure-port=%d", port), "--permit-port-sharing",
		"--cert-dir=" + path("certs"), "--service-cluster-ip-range=203.0.113.0/24", "--token-auth-file=" + path("tokens.csv"), "--authorization-mode=RBAC",
		"--service-account-issuer=https://kubernetes.default.svc", "--service-account-key-file=" + path("accounts.key"), "--service-account-signing-key-file=" + path("accounts.key"),
		"--disable-admission-plugins=ServiceAccount", "--allow-privileged",
	}, options...)...)
	for end := time.Now().Add(time.Minute); ; time.Sleep(20 * time.Millisecond) {
		connection, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			if err = connection.Close(); err == nil {
				_, err = s.Try("", "get", "--raw=/readyz")
			}
		}
		if err == nil {
			s.trust(path("certs/apiserver.crt"))
			return s
		}
		if time.Now().After(end) {
			t.Fatal(err)
		}
	}
}

// trust lets the test itself ask the server, which has this certificate.
func (s *Server) trust(file string) {
	s.t.Helper()
	certificate, err := os.ReadFile(file)
	if err != nil {
		s.t.Fatal(err)
	}
	known := x509.NewCertPool()
	if !known.AppendCertsFromPEM(certificate) {
		s.t.Fatalf("%s has no certificate", file)
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: known, MinVersion: tls.VersionTLS13}}
	s.client = &http.Client{Transport: transport}
	s.t.Cleanup(transport.CloseIdleConnections)
}

// Keeps says whether a text is somewhere on the disk of the server's store.
func (s *Server) Keeps(text string) (found bool) {
	s.t.Helper()
	err := filepath.WalkDir(filepath.Join(filepath.Dir(s.Kubeconfig), "data"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		found = found || bytes.Contains(data, []byte(text)) || bytes.Contains(data, []byte(base64.StdEncoding.EncodeToString([]byte(text))))
		return err
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return found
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

// reserve returns a port that nobody else gets until the test ends, apart from programs of the
// same user that share it. Nobody listens there yet, so such a program gets every connection.
func reserve(t *testing.T) int {
	t.Helper()
	socket, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Close(socket); err != nil {
			t.Error(err)
		}
	})
	if err := errors.Join(share(socket), unix.Bind(socket, &unix.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})); err != nil {
		t.Fatal(err)
	}
	address, err := unix.Getsockname(socket)
	if err != nil {
		t.Fatal(err)
	}
	return address.(*unix.SockaddrInet4).Port //nolint:forcetypeassert // it is one for IPv4
}

// share lets others have the same port. Each of them has to want that.
func share(socket int) error {
	return unix.SetsockoptInt(socket, unix.SOL_SOCKET, unix.SO_REUSEPORT, 1)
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
