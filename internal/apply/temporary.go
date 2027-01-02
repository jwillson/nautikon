package apply

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jwillson/nautikon/internal/cluster"
	"github.com/jwillson/nautikon/internal/image"
	"github.com/jwillson/nautikon/internal/install"
	"github.com/jwillson/nautikon/internal/kube"
	"github.com/jwillson/nautikon/internal/remote"
	"github.com/jwillson/nautikon/internal/repository"
	"github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/service"
	"github.com/jwillson/nautikon/internal/steps"
)

// installers are the services of the management cluster that install machines. The temporary
// cluster needs no others, apart from those that these need.
var installers = []string{"capt", "capi-bootstrap-kubeadm", "capi-control-plane-kubeadm", "tinkerbell"}

// image is the step that gets the image from which the clusters' machines start. Everything
// that comes then starts from it.
func (s Site) image(now copied, management install.Cluster, on []remote.Machine) steps.Step {
	var i image.Image
	step := s.Host.Image(filepath.Join(now.files, repository.Machines), &i)
	step.Then = func(ctx context.Context) ([]steps.Step, error) {
		_, address := s.offered(i)
		management.Image = install.Image{URL: address, SHA256: i.SHA256}
		more, err := s.build(ctx, now, i, management)
		return append([]steps.Step{s.offer(i, on)}, more...), err
	}
	return step
}

// offered returns the name and the address under which the clusters' machines get the image.
func (s Site) offered(i image.Image) (name, address string) {
	name = filepath.Base(i.Compressed)
	if s.Runs("images") {
		// So none takes the place of another one, from which Cluster API may install a machine.
		name = strings.TrimSuffix(name, ".raw.gz") + "." + i.SHA256[:12] + ".raw.gz"
	}
	return name, s.URL("images") + "/" + url.PathEscape(name)
}

// offer is the step that puts the image where the clusters' machines get it: on the gateway,
// which is the first machine if there is one. On a server of the site's own, it only looks.
func (s Site) offer(i image.Image, on []remote.Machine) steps.Step {
	name, address := s.offered(i)
	if s.Runs("images") {
		return step(service.Service{
			Name:  "the clusters' image",
			Files: []service.File{{Path: "/srv/images/" + name, From: i.Compressed}},
			Check: "curl --silent --show-error --fail --max-time 5 --head --output /dev/null " + run.Quote(address),
		}, on[0])
	}
	return steps.Step{
		Name: "the clusters' image on the site's server",
		Missing: func(ctx context.Context) (string, error) {
			hint := "\nThe site's server has to have this file, and nautikon can't put it there:\n  " + i.Compressed
			file, err := os.Stat(i.Compressed)
			if err != nil {
				return "", err
			}
			r, err := http.NewRequestWithContext(ctx, http.MethodHead, address, nil)
			if err != nil {
				return "", err
			}
			client := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DialContext: s.Dial, DisableKeepAlives: true}}
			answer, err := client.Do(r)
			if err != nil {
				return "", err
			}
			if err := answer.Body.Close(); err != nil {
				return "", err
			}
			if answer.StatusCode != http.StatusOK {
				return "", fmt.Errorf("%s: %s%s", address, answer.Status, hint)
			}
			if size := answer.ContentLength; size >= 0 && size != file.Size() {
				return "", fmt.Errorf("%s has %d bytes, and not %d%s", address, size, file.Size(), hint)
			}
			return "", nil
		},
	}
}

// temporary is the step that makes the temporary cluster, and then what it takes to install
// the management cluster. That is the same as what the management cluster has later, at
// other addresses. If it gets no further, a person reads the help.
func (s Site) temporary(now copied, i image.Image, help string) (steps.Step, kube.API, error) {
	on := s.api("temporary")
	login, err := secrets.SSH(s.Secrets, s.Name, "login")
	if err != nil {
		return steps.Step{}, on, err
	}
	step := s.Host.Temporary(i.Disk, login, on.Kubeconfig)
	step.Help = help
	step.Then = func(ctx context.Context) ([]steps.Step, error) {
		return s.provide(ctx, now, help, cluster.Cluster{
			Name: step.Name, API: on, Services: installers, Variables: repository.TemporaryVariables(s.Site),
			Network: map[string]any{"k8sServiceHost": s.Temporary().API.String(), "k8sServicePort": 6443},
		})
	}
	return step, on, nil
}
