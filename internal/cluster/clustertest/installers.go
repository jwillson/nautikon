package clustertest

import (
	"os"
	"slices"
	"strings"

	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
)

const (
	clusterAPI = "https://github.com/kubernetes-sigs/cluster-api/releases/download/v1.14.2/cluster-api-components.yaml"
	capt       = "https://github.com/tinkerbell/cluster-api-provider-tinkerbell/releases/download/v0.7.0/infrastructure-components.yaml"
	tinkerbell = "https://raw.githubusercontent.com/tinkerbell/tinkerbell/v0.25.0/crd/bases/v1alpha1/"
)

// What Cluster API and Tinkerbell know is in files that these projects publish.
var (
	providers = []host.Download{
		{Name: "Cluster API 1.14.2", URL: clusterAPI, SHA256: "ca80d30689b0ac158cf8efa24d9b207d754c6687921b4fc22fc376a5349cffd6", Program: "cluster-api.yaml"},
		{Name: "Cluster API for Tinkerbell 0.7.0", URL: capt, SHA256: "474721f745bcc5a5110d73d8c767848f9632f832f6581c2648c257ee4224124e", Program: "capt.yaml"},
	}
	crds = []host.Download{
		crd("bmc.tinkerbell.org_jobs", "aa6eea6b39572adc2e332710e1f3f7591ef746e37ad47d05a1024a88bed9a1c8"),
		crd("bmc.tinkerbell.org_machines", "5a224bb1e66066760f9f5bd599db7222e55b983983ff90ef7f22fde65681cbab"),
		crd("bmc.tinkerbell.org_tasks", "22ab210b1ccc4976c6a38d7cbb0628cf57df6b32173b8087bb60248eaad1ba08"),
		crd("tinkerbell.org_hardware", "641b395698f023efdf9476b4355ea938514012057eb9f611712d514d4f93451f"),
		crd("tinkerbell.org_templates", "9d49547be4b299d9e138237db3156336db04f958830d97c9ce442f8f6d871009"),
		crd("tinkerbell.org_workflows", "1f623b203f12dee65a2b81eee86c6164c00590d469f22d1a36f8bb0cc5f47c49"),
	}
)

func crd(name, sha256 string) host.Download {
	return host.Download{Name: name + " 0.25.0", URL: tinkerbell + name + ".yaml", SHA256: sha256, Program: name + ".yaml"}
}

// Installers makes the server know the objects of Cluster API and Tinkerbell. There is nobody
// who looks after them.
func (s *Server) Installers() {
	s.t.Helper()
	var kinds []string
	for _, text := range s.described() {
		for _, object := range strings.Split(text, "\n---\n") {
			if strings.Contains(object, "\nkind: CustomResourceDefinition\n") {
				kinds = append(kinds, object)
			}
		}
	}
	if _, err := s.Try(strings.Join(kinds, "\n---\n"), "apply", "--server-side", "--filename=-"); err != nil {
		s.t.Fatal(err)
	}
	s.Do("wait", "--for=condition=Established", "crd", "--all")
}

// described returns these files.
func (s *Server) described() (files []string) {
	s.t.Helper()
	for _, d := range slices.Concat(providers, crds) {
		text, err := os.ReadFile(hosttest.Program(s.t, d))
		if err != nil {
			s.t.Fatal(err)
		}
		files = append(files, string(text))
	}
	return files
}
