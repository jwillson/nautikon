package clustertest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
)

const (
	certManager = "https://github.com/cert-manager/cert-manager/releases/download/v1.21.0/cert-manager.yaml"
	provider    = "https://github.com/kubernetes-sigs/cluster-api/releases/download/v1.14.2/"
)

// published are the files that other projects publish, by the folders in which a release has them.
var published = map[string][]host.Download{
	"flux":                       {flux},
	"cert-manager":               {{Name: "cert-manager 1.21.0", URL: certManager, SHA256: "6e499c3f1ab356abe79a7853911f80cb09c213885bfdf81092fdff142ba63c4a", Program: "cert-manager.yaml"}},
	"capi-core":                  {{Name: "Cluster API 1.14.2, core", URL: provider + "core-components.yaml", SHA256: "b2fff42cb5e35440ed963a463c5ab128004481b5a4336ea0005812be2ff7e2a8", Program: "core.yaml"}},
	"capi-bootstrap-kubeadm":     {{Name: "Cluster API 1.14.2, bootstrap", URL: provider + "bootstrap-components.yaml", SHA256: "2a2d24f83244a6dae60e35d9e72e93c6ac3c209eedc467184737bb8eecfd63bb", Program: "bootstrap.yaml"}},
	"capi-control-plane-kubeadm": {{Name: "Cluster API 1.14.2, control plane", URL: provider + "control-plane-components.yaml", SHA256: "7aa827b43eee898d8597bb39b7db5cf755c872c7a4da68b05cc3a9f35c459c93", Program: "control-plane.yaml"}},
	"capt":                       {providers[1]},
	"tinkerbell-crds":            crds,
}

// PublicRelease returns a folder with a release, and with the files in it that other projects
// publish.
func PublicRelease(t *testing.T, from string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "release")
	if err := os.CopyFS(dir, os.DirFS(from)); err != nil {
		t.Fatal(err)
	}
	for folder, files := range published {
		for _, d := range files {
			text, err := os.ReadFile(hosttest.Program(t, d))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "platform", folder, d.Program), text, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}
