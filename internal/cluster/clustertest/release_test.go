package clustertest_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/cluster"
	"github.com/jwillson/nautikon/internal/cluster/clustertest"
	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/kube"
	"github.com/jwillson/nautikon/internal/repository"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/site"
)

// TestRealInstallation needs most of an hour. A mistake in its release shows here at once.
func TestTheReleaseForARealInstallation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "site.yaml"), site.Example, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := site.Read(filepath.Join(dir, "site.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(dir, "gitops")
	if missing, err := repository.Write(s, clustertest.PublicRelease(t, "../../../test/release"), nil, dir); err != nil || missing != nil {
		t.Fatal(missing, err)
	}
	server := clustertest.New(t)
	on := kube.API{Kubeconfig: server.Kubeconfig, Kubectl: server.Kubectl, Folder: t.TempDir(), Run: run.Run}
	c := cluster.Cluster{Name: "the cluster", API: on, Helm: hosttest.Program(t, host.Helm), Repository: dir, Commit: strings.Repeat("a", 40), Of: "management"}
	if _, err := c.Steps(t.Context()); err != nil {
		t.Fatal(err)
	}
	services, err := filepath.Glob(filepath.Join(dir, "platform", "*"))
	if err != nil || len(services) < 10 {
		t.Fatal(services, err)
	}
	for _, service := range services {
		server.Do("kustomize", service)
	}
}
