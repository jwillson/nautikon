package clustertest

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jwillson/nautikon/internal/kube"
	"github.com/jwillson/nautikon/internal/run"
)

// controllers are the programs for what the installers describe, in the images of these projects.
var controllers = []struct{ name, image, program, webhooks string }{
	{"core", "registry.k8s.io/cluster-api/cluster-api-controller@sha256:031f0d7cbef66b324ae247852adc9ae6f788cd499bd57fe38c581804147fb035", "/manager", "capi-webhook-service"},
	{"bootstrap", "registry.k8s.io/cluster-api/kubeadm-bootstrap-controller@sha256:31adb8a779173e6d106757b509b142549caddcc248fccc65b774b11d3a6f4c02", "/manager", "capi-kubeadm-bootstrap-webhook-service"},
	{"control-plane", "registry.k8s.io/cluster-api/kubeadm-control-plane-controller@sha256:fb991a63cbe3e534f3bbec993009abf45c6d076e9b36366d073155aec3adade3", "/manager", "capi-kubeadm-control-plane-webhook-service"},
	{"capt", "ghcr.io/tinkerbell/cluster-api-provider-tinkerbell@sha256:bfade6c2b38567f691f14e431eb05b9810b216bb824b72c7f870f272123f9a1e", "/capt", "capt-webhook-service"},
	{"tinkerbell", "ghcr.io/tinkerbell/tinkerbell@sha256:9ca339b42a37f1fdf8c9e26a969f32178b5007371cfa6904e0ab95c25e4a3864", "/tinkerbell", ""},
}

// Control starts the real controllers, as programs on this computer. They need podman for the
// images, and one of them has a port that nobody can change. So only one server can have them at
// a time, until stop.
func (s *Server) Control() (stop func()) {
	s.t.Helper()
	dir := s.t.TempDir()
	certificate, key := identify(s.t, "webhooks", nil)
	// One of them looks for them in this folder, whatever somebody tells it.
	certificates := filepath.Join(dir, "k8s-webhook-server/serving-certs")
	if err := os.MkdirAll(certificates, 0o700); err != nil {
		s.t.Fatal(err)
	}
	for name, text := range map[string]string{"tls.crt": certificate, "tls.key": key} {
		if err := os.WriteFile(filepath.Join(certificates, name), []byte(text), 0o600); err != nil {
			s.t.Fatal(err)
		}
	}
	ctx, end := context.WithCancel(context.Background())
	var ends []func()
	stop = func() {
		if s.t.Failed() {
			s.say(dir)
		}
		end()
		for _, its := range ends {
			its()
		}
		ends = nil
	}
	s.t.Cleanup(stop)
	ports, free := map[string]int{"webhook-service": 9443}, freePorts(s.t, 3)
	for i, c := range controllers {
		args := []string{s.fromImage(c.image, c.program)}
		switch c.name {
		case "capt":
			ports[c.webhooks] = 9443
			args = append(args, "--health-addr=127.0.0.1:0", "--metrics-bind-addr=127.0.0.1:0")
		case "tinkerbell":
			// Only the parts that look after objects. Nobody starts from the network here.
			args = append(args, "--backend-kube-config="+s.Kubeconfig, "--bind-address=127.0.0.1", "--public-ipv4=127.0.0.1", "--enable-crd-migrations=false",
				"--enable-smee=false", "--enable-tootles=false", "--enable-ui=false", "--enable-secondstar=false")
		default:
			ports[c.webhooks] = free[i]
			args = append(args, fmt.Sprintf("--webhook-port=%d", free[i]), "--webhook-cert-dir="+certificates,
				"--health-addr=127.0.0.1:0", "--diagnostics-address=127.0.0.1:0", "--insecure-diagnostics")
		}
		log, err := os.Create(filepath.Join(dir, c.name+".log"))
		if err != nil {
			s.t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			done <- run.Run(ctx, run.Cmd{
				Args: args, Env: []string{"KUBECONFIG=" + s.Kubeconfig, "TMPDIR=" + dir, "POD_NAMESPACE=default", "POD_NAME=" + c.name},
				Stdout: log, Stderr: log, Grace: 5 * time.Second,
			})
		}()
		ends = append(ends, func() {
			if err := <-done; !errors.Is(err, context.Canceled) {
				s.t.Errorf("%s ended before the test: %v", c.name, err)
			}
			if err := log.Close(); err != nil {
				s.t.Error(err)
			}
		})
	}
	s.consult(ports, certificate)
	return stop
}

// say shows the end of each log in a folder.
func (s *Server) say(dir string) {
	s.t.Helper()
	logs, err := filepath.Glob(filepath.Join(dir, "*.log"))
	if err != nil {
		s.t.Error(err)
	}
	for _, log := range logs {
		text, err := os.ReadFile(log)
		if err != nil {
			s.t.Error(err)
		}
		s.t.Logf("%s:\n%s", filepath.Base(log), text[max(0, len(text)-5000):])
	}
}

// consult makes the server ask the controllers about the objects that somebody makes or changes. In
// a real cluster, they are behind services.
func (s *Server) consult(ports map[string]int, certificate string) {
	s.t.Helper()
	for name, port := range ports {
		for end := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
			c, err := (&net.Dialer{}).DialContext(s.t.Context(), "tcp", fmt.Sprintf("127.0.0.1:%d", port))
			if err == nil {
				err = c.Close()
			}
			if err == nil {
				break
			}
			if time.Now().After(end) {
				s.t.Fatal(name, err)
			}
		}
	}
	var here func(any) any
	here = func(o any) any {
		switch o := o.(type) {
		case map[string]any:
			if service := kube.At(o, "service"); kube.Text(service, "path") != "" {
				return map[string]any{
					"url":      fmt.Sprintf("https://127.0.0.1:%d%s", ports[kube.Text(service, "name")], kube.Text(service, "path")),
					"caBundle": base64.StdEncoding.EncodeToString([]byte(certificate)),
				}
			}
			for name, value := range o {
				o[name] = here(value)
			}
		case []any:
			for i, value := range o {
				o[i] = here(value)
			}
		}
		return o
	}
	var changed []any
	for _, text := range s.described() {
		objects, err := kube.Parse(text)
		if err != nil {
			s.t.Fatal(err)
		}
		for _, o := range objects {
			if kind := kube.Text(o, "kind"); kind == "CustomResourceDefinition" || strings.HasSuffix(kind, "WebhookConfiguration") {
				changed = append(changed, here(o))
			}
		}
	}
	s.Apply("kubectl", changed...)
}

// fromImage returns the path of a program from a container image. It is there for the next test
// too.
func (s *Server) fromImage(image, program string) string {
	s.t.Helper()
	cache, err := os.UserCacheDir()
	if err != nil {
		s.t.Fatal(err)
	}
	_, digest, _ := strings.Cut(image, "@sha256:")
	folder := filepath.Join(cache, "nautikon-test", "images", digest)
	path := filepath.Join(folder, filepath.Base(program))
	if _, err := os.Stat(path); err == nil {
		return path
	}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		s.t.Fatal(err)
	}
	podman := func(args ...string) string {
		s.t.Helper()
		var out strings.Builder
		if err := run.Run(s.t.Context(), run.Cmd{Args: append([]string{"podman"}, args...), Stdout: &out, Stderr: s.t.Output()}); err != nil {
			s.t.Fatal(err)
		}
		return strings.TrimSpace(out.String())
	}
	container := podman("create", "--quiet", "--network=none", image)
	podman("cp", container+":"+program, path+".new")
	podman("rm", container)
	if err := os.Rename(path+".new", path); err != nil {
		s.t.Fatal(err)
	}
	return path
}
