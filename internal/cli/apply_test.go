package cli

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/jwillson/nautikon/internal/cluster/clustertest"
	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/image"
	"github.com/jwillson/nautikon/internal/image/imagetest"
	"github.com/jwillson/nautikon/internal/kube"
	"github.com/jwillson/nautikon/internal/power"
	"github.com/jwillson/nautikon/internal/remote/remotetest"
	program "github.com/jwillson/nautikon/internal/run"
	"github.com/jwillson/nautikon/internal/secrets"
	"github.com/jwillson/nautikon/internal/settings"
	"github.com/jwillson/nautikon/internal/watchdog"
)

// applyTo runs nautikon apply for the site of a host.
func applyTo(t *testing.T, w *hosttest.World, app App, secrets string, more ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errs bytes.Buffer
	app.Stdout, app.Stderr = &out, &errs
	code = app.Run(t.Context(), append([]string{"apply", "--site", w.Path, "--secrets", secrets}, more...))
	return out.String(), errs.String(), code
}

// smallRelease returns the folder of a release with the least that it takes.
func smallRelease(t *testing.T) string {
	t.Helper()
	files := clustertest.Release(t)
	files["platform/a/a.yaml"] = "zone: ${SITE_ZONE}\n"
	files["node-image/packages"] = "nfs-common\n"
	for _, name := range []string{"storage", "platform"} {
		files["clusters/"+name+"/kustomization.yaml"] = clustertest.Kustomize + "[]}"
	}
	files["clusters/management/seed/root-kustomization.yaml"] = clustertest.Service("management", "clusters/management", "")
	var all []string
	for name, path := range map[string]string{
		"site": "site", "cilium": "platform/cilium", "flux-system": "platform/flux", "monitoring": "platform/a",
		"capt": "platform/a", "capi-bootstrap-kubeadm": "platform/a", "capi-control-plane-kubeadm": "platform/a", "tinkerbell": "platform/a",
	} {
		more := ", dependsOn: [{name: site}], postBuild: {substituteFrom: [{kind: ConfigMap, name: site}]}"
		if name == "site" {
			more = ""
		}
		files["clusters/management/"+name+".yaml"] = clustertest.Service(name, path, more)
		all = append(all, name+".yaml")
	}
	files["clusters/management/kustomization.yaml"] = clustertest.Kustomize + "[" + strings.Join(all, ", ") + "]}"
	return clustertest.Folder(t, files)
}

func TestApplyOnAHostThatLacksSomething(t *testing.T) {
	w := hosttest.New(t)
	w.Program = "qemu-img"
	stdout, stderr, code := applyTo(t, w, App{Host: w.System()}, t.TempDir())
	if code != 1 || !strings.Contains(stderr, "nautikon doctor") {
		t.Errorf("code %d, %s", code, stderr)
	}
	if !strings.HasPrefix(stdout, "missing  the programs virsh, qemu-img, git and ssh\n           qemu-img: not found.") || strings.Contains(stdout, "ok  ") {
		t.Errorf("got %s", stdout)
	}
	if nets := strings.TrimSpace(w.Virsh.Ask(t, "net-list", "--all", "--name")); nets != "" {
		t.Errorf("there is a network now: %s", nets)
	}
}

func TestApplyWithoutSecrets(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	w := hosttest.New(t)
	folder := filepath.Join(t.TempDir(), "none")
	stdout, stderr, code := applyTo(t, w, App{Host: w.System(), Program: os.DevNull}, folder)
	if code != 1 || !strings.Contains(stderr, folder+" has no secrets yet: make them with nautikon secrets") {
		t.Errorf("code %d, %s", code, stderr)
	}
	if nets := strings.TrimSpace(w.Virsh.Ask(t, "net-list", "--all", "--name")); nets != "" || stdout != "" {
		t.Errorf("it went on: %s\n%s", stdout, nets)
	}
	if left, err := os.ReadDir(temp); err != nil || len(left) > 0 {
		t.Errorf("it leaves %v, %v", left, err)
	}
}

func TestApplyBesideAnotherOne(t *testing.T) {
	w := hosttest.New(t)
	h, _ := host.Examine(t.Context(), w.System(), w.Site)
	unlock, err := h.Lock()
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr, code := applyTo(t, w, App{Host: w.System(), Program: os.DevNull}, t.TempDir())
	if code != 1 || stdout != "" || !strings.Contains(stderr, "another nautikon is building example") {
		t.Errorf("code %d, %s, %s", code, stdout, stderr)
	}
	if err := unlock(); err != nil {
		t.Error(err)
	}
}

func TestApply(t *testing.T) {
	if testing.Short() {
		t.Skip("it starts a container")
	}
	t.Parallel()
	w := hosttest.New(t)
	folder := filepath.Join(t.TempDir(), "secrets")
	if _, stderr, code := run(t, "secrets", "--site", w.Path, "--to", folder); code != 0 {
		t.Fatal(stderr)
	}
	key := func(name string) secrets.SSHKey {
		k, err := secrets.SSH(folder, "example", name)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	// libvirt's test driver only says that it starts the machines. These are there.
	gateway, keeper := remotetest.Gateway(t, key("login"), key("gateway")), remotetest.Keeper(t, key("login"), key("keeper"))
	koptes, temporary := hosttest.NewKoptes(t, w, key("login"), key("platform")), clustertest.NewLive(t)
	wayIn, err := os.ReadFile(temporary.Kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	koptes.Kubeconfig = string(wayIn)
	keys, err := secrets.ForCluster(folder, w.Site, "management")
	if err != nil {
		t.Fatal(err)
	}
	management := clustertest.NewWith(t, keys, 0).Live("management-0")
	for _, c := range []*clustertest.Live{temporary, management} {
		c.Installers()
	}
	w.Systemd = gateway.OnHost
	system := w.System()
	system.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		real, ok := map[string]netip.AddrPort{"192.0.2.1:22": gateway.Address, "192.0.2.12:22": keeper.Address, "192.0.2.2:8623": gateway.Power, "192.0.2.254:22": koptes.Machine.Address}[address]
		if !ok {
			return nil, errors.New("nautikon calls " + address)
		}
		return (&net.Dialer{}).DialContext(ctx, network, real.String())
	}
	h, _ := host.Examine(t.Context(), system, w.Site)
	ubuntu, built := h.File(host.Ubuntu), filepath.Join(w.Site.Host.Images, "image")
	if err := errors.Join(os.MkdirAll(filepath.Dir(ubuntu), 0o755), os.Mkdir(built, 0o755)); err != nil {
		t.Fatal(err)
	}
	if err := program.Run(t.Context(), program.Cmd{Args: []string{"qemu-img", "create", "-q", "-f", "qcow2", ubuntu, "3G"}}); err != nil {
		t.Fatal(err)
	}
	release := smallRelease(t)
	version, err := image.Version("v1.38.0", filepath.Join(release, "node-image"))
	if err != nil {
		t.Fatal(err)
	}
	node, err := image.Open(imagetest.New(t, built, "ktistes-ubuntu2604-k8s1.38-amd64-"+version, "1.38.0"))
	if err != nil {
		t.Fatal(err)
	}
	version += "." + node.SHA256[:12] // on the gateway
	for _, d := range []host.Download{host.OpenBao, host.Ntfy, host.Kubectl, host.Helm} {
		if err := os.Symlink(hosttest.Program(t, d), h.File(d)); err != nil {
			t.Fatal(err)
		}
	}

	read := func(path string) string {
		t.Helper()
		got, err := gateway.In(t.Context(), remotetest.Itself, "cat "+path)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	// A machine is installed once Tinkerbell says so, and then there is something on its disk.
	installed := func() (all int) {
		for _, workflow := range temporary.List("tinkerbell.org/v1alpha1", "Workflow", "cluster-management") {
			if kube.Text(workflow, "status", "state") != "SUCCESS" {
				continue
			}
			all++
			if err := os.Truncate(filepath.Join(w.Site.Host.Images, "machines", kube.Text(workflow, "spec", "hardwareRef"), "system.qcow2"), 1<<20); err != nil {
				t.Error(err)
			}
		}
		return all
	}
	// Each cluster has a way in of its own. Cluster API goes on while nautikon looks.
	in := func(ctx context.Context, c program.Cmd) error {
		to := temporary
		for i, arg := range c.Args {
			file, _ := strings.CutPrefix(arg, "--kubeconfig=")
			if filepath.Base(file) != "management.kubeconfig" {
				continue
			}
			if installed() == 0 {
				return &program.ExitError{Code: 1, Message: "no route to host"}
			}
			to = management
			text, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			c.Args[i] = arg + ".test"
			if err := os.WriteFile(file+".test", bytes.Replace(text, []byte("https://192.0.2.44:6443"), []byte(management.URL), 1), 0o600); err != nil {
				return err
			}
		}
		err := to.Run(ctx, c)
		to.Installing("cluster-management")
		return err
	}
	starts := system.Run
	system.Run = func(ctx context.Context, c program.Cmd) error {
		switch name := filepath.Base(c.Args[0]); {
		case name == "koptes" && c.Args[1] == "destroy":
			return koptes.Destroy()
		case name == "koptes":
			return koptes.Mint()
		case strings.HasSuffix(name, ".kubectl"), strings.HasSuffix(name, ".helm"):
			return in(ctx, c)
		case name == "git":
			// It calls the gateway itself, and not through nautikon.
			for i, arg := range c.Args {
				c.Args[i] = strings.Replace(arg, "ssh://git@192.0.2.1/", "ssh://git@"+gateway.Address.String()+"/", 1)
			}
			if c.Args[1] == "clone" { // Flux finds the same files there
				for _, cluster := range []*clustertest.Live{temporary, management} {
					cluster.Repository, cluster.Commit = c.Args[len(c.Args)-1], strings.TrimSpace(read("/srv/git/gitops.git/refs/heads/main"))
				}
			}
		}
		return starts(ctx, c)
	}

	app := App{Host: system, Program: remotetest.Program(t)}
	stdout, stderr, code := applyTo(t, w, app, folder, "--release", release)
	if code != 0 {
		t.Fatalf("%s\n%s", stdout, stderr)
	}
	stdout = strings.ReplaceAll(regexp.MustCompile(`, in \d+m?\d*s`).ReplaceAllString(stdout, ""), w.Site.Host.Images, "FOLDER")
	stdout = strings.ReplaceAll(stdout, version, "VERSION")
	const want = `missing  the network example: it is not there
made     the network example
ok       kubectl 1.38.0
ok       Helm 4.3.3
ok       Ubuntu 26.04
ok       OpenBao 2.7.4
ok       ntfy 2.41.0
missing  the machine example-gateway: it is not there
made     the machine example-gateway
ok       the start of example-gateway
missing  access on example-gateway: /etc/ssh/sshd_config.d/10-nautikon.conf is not there, or not as it has to be
made     access on example-gateway
missing  firewall on example-gateway: /etc/nautikon/firewall.nft is not there, or not as it has to be
made     firewall on example-gateway
missing  dhcp and dns on example-gateway: the package dnsmasq-base is not installed
made     dhcp and dns on example-gateway
missing  time on example-gateway: /etc/chrony/conf.d/nautikon.conf is not there, or not as it has to be
made     time on example-gateway
missing  git on example-gateway: /etc/nautikon/keys/git is not there, or not as it has to be
made     git on example-gateway
missing  images on example-gateway: /usr/local/bin/nautikon is not there, or not as it has to be
made     images on example-gateway
missing  watchdog on example-gateway: /etc/nautikon/watchdog.yaml is not there, or not as it has to be
made     watchdog on example-gateway
missing  the machine example-keeper: it is not there
made     the machine example-keeper
ok       the start of example-keeper
missing  access on example-keeper: /etc/ssh/sshd_config.d/10-nautikon.conf is not there, or not as it has to be
made     access on example-keeper
missing  firewall on example-keeper: /etc/nautikon/firewall.nft is not there, or not as it has to be
made     firewall on example-keeper
missing  time on example-keeper: /etc/chrony/conf.d/nautikon.conf is not there, or not as it has to be
made     time on example-keeper
missing  unseal on example-keeper: /etc/nautikon/keeper.pem is not there, or not as it has to be
made     unseal on example-keeper
missing  alerts on example-keeper: /usr/local/bin/ntfy is not there, or not as it has to be
made     alerts on example-keeper
missing  the power control: FOLDER/power/nautikon is not there, or not as it has to be
made     the power control
ok       the way to the power control
missing  the site's git repository: it is empty
made     the site's git repository
missing  the machine management-0: it is not there
made     the machine management-0
missing  the machine management-1: it is not there
made     the machine management-1
missing  the machine management-2: it is not there
made     the machine management-2
ok       the image of the clusters' machines
missing  the clusters' image on example-gateway: /srv/images/ktistes-ubuntu2604-k8s1.38-amd64-VERSION.raw.gz is not there, or not as it has to be
made     the clusters' image on example-gateway
missing  the temporary cluster: it is not there
made     the temporary cluster
missing  the network of the temporary cluster: it is not there
made     the network of the temporary cluster
missing  Flux on the temporary cluster: helm-controller is not there
made     Flux on the temporary cluster
missing  the site's repository on the temporary cluster: it is not there
made     the site's repository on the temporary cluster
ok       site on the temporary cluster
ok       capt on the temporary cluster
ok       capi-bootstrap-kubeadm on the temporary cluster
ok       capi-control-plane-kubeadm on the temporary cluster
ok       tinkerbell on the temporary cluster
missing  the description of the management cluster: it is not there
made     the description of the management cluster
missing  the API of the management cluster: it doesn't answer yet: management-0 is being switched on
made     the API of the management cluster
missing  the network of the management cluster: it is not there
made     the network of the management cluster
missing  Flux on the management cluster: helm-controller is not there
made     Flux on the management cluster
missing  the site's repository on the management cluster: it is not there
made     the site's repository on the management cluster
ok       site on the management cluster
ok       capi-bootstrap-kubeadm on the management cluster
ok       capi-control-plane-kubeadm on the management cluster
ok       capt on the management cluster
ok       cilium on the management cluster
ok       flux-system on the management cluster
ok       monitoring on the management cluster
ok       tinkerbell on the management cluster
missing  the machines of the management cluster: management-0 is not there: management-0 has its system, and sets itself up. What it says is in FOLDER/machines/management-0/console.log
made     the machines of the management cluster
missing  the pause before the hand-over: the temporary cluster still looks after the management cluster
made     the pause before the hand-over
missing  the copy of what the temporary cluster knows: Namespace cluster-management is not there
made     the copy of what the temporary cluster knows
missing  the hand-over to the management cluster: it is still paused
made     the hand-over to the management cluster
missing  the end of the temporary cluster: it is still there
made     the end of the temporary cluster
`
	if stdout != want {
		t.Errorf("got\n%s\nwant\n%s", stdout, want)
	}
	// People and nautikon write to the repository, and the clusters only read it.
	git := "restrict " + w.Site.Admin.SSHKeys[0] + "\nrestrict " + key("login").Public + "\n"
	for _, name := range []string{"management", "storage", "platform"} {
		git += `restrict,command="git-upload-pack '/srv/git/gitops.git'" ` + key(name).Public + "\n"
	}
	if got := read("/etc/nautikon/keys/git"); got != git {
		t.Errorf("git knows the keys\n%s\nwant\n%s", got, git)
	}
	if out, err := gateway.In(t.Context(), remotetest.Itself, "git -C /srv/git/gitops.git -c safe.directory='*' show main:platform/a/a.yaml main:site/management/bmc-ca.crt"); err != nil || !strings.HasPrefix(out, "zone: ${SITE_ZONE}\n-----BEGIN CERTIFICATE-----\n") {
		t.Errorf("the repository has %s, %v", out, err)
	}
	// The gateway's watchdog can tell people something on the keeper, and knows it from others.
	accounts, err := secrets.ForAlerts(folder, w.Site)
	if err != nil {
		t.Fatal(err)
	}
	tls, err := secrets.ForKeeper(folder, w.Site)
	if err != nil {
		t.Fatal(err)
	}
	var config watchdog.Config
	if err := yaml.Load([]byte(read("/etc/nautikon/watchdog.yaml")), &config); err != nil || config.Token != accounts.Watchdog.Token || config.CA != string(tls.CA) {
		t.Errorf("the watchdog knows %+v, %v", config, err)
	}

	// The clusters' machines get their image over the network.
	if got, err := gateway.In(t.Context(), remotetest.Behind, "ip address add 192.0.2.41/24 dev card; curl --silent --fail http://192.0.2.1:8088/ktistes-ubuntu2604-k8s1.38-amd64-"+version+".raw.gz | sha256sum"); err != nil || !strings.HasPrefix(got, node.SHA256) {
		t.Errorf("they get %s, %v, and not %s", got, err, node.SHA256)
	}
	// The temporary cluster has addresses of its own. Both may read the repository.
	has := func(cluster *clustertest.Live, object, namespace, output, want string) {
		t.Helper()
		if got := cluster.Do("get", object, "--namespace="+namespace, "--output="+output); !strings.Contains(got, want) {
			t.Errorf("%s has\n%s\nwant\n%s", object, got, want)
		}
	}
	has(temporary, "configmap/cilium-config", "kube-system", "jsonpath={.data.values}", `"k8sServiceHost":"192.0.2.254","k8sServicePort":6443,`)
	has(management, "configmap/cilium-config", "kube-system", "jsonpath={.data.values}", `"boot":"192.0.2.45","card":"enp1s0","pods":`)
	has(temporary, "kustomization/tinkerbell", "flux-system", "jsonpath={.spec.postBuild.substitute}",
		`{"SITE_MANAGEMENT_ADDRESS_BOOT":"192.0.2.253","SITE_MANAGEMENT_ADDRESS_BOOT_SOURCE":"192.0.2.252","SITE_MANAGEMENT_ADDRESS_FILES":"192.0.2.251"}`)
	if got := management.Do("get", "kustomization/tinkerbell", "--namespace=flux-system", "--output=jsonpath={.spec.postBuild.substitute}"); got != "" {
		t.Errorf("Tinkerbell has the addresses %s", got)
	}
	for _, cluster := range []*clustertest.Live{temporary, management} {
		has(cluster, "gitrepository/gitops", "flux-system", "jsonpath={.spec.url}", "ssh://git@192.0.2.1/srv/git/gitops.git")
		has(cluster, "secret/git-auth", "flux-system", "go-template={{range .data}}{{base64decode .}}{{end}}", key("management").Private+"192.0.2.1 "+key("gateway").Public)
	}

	// The management cluster is made of the machines on the host, and now it knows that itself.
	const about = "cluster-management"
	has(temporary, "cluster.cluster.x-k8s.io/management", about, "jsonpath={.spec.paused}", "true")
	if got := management.Do("get", "cluster.cluster.x-k8s.io/management", "--namespace="+about, "--output=jsonpath={.spec.paused}"); got != "" {
		t.Errorf("it is paused: %s", got)
	}
	has(management, "secret/management-ca", about, "go-template={{index .data \"tls.crt\" | base64decode}}", strings.TrimSpace(string(keys.Certificate)))
	for _, part := range []string{"http://192.0.2.1:8088/ktistes-ubuntu2604-k8s1.38-amd64-" + version + ".raw.gz", node.SHA256} {
		has(management, "tinkerbellmachinetemplates", about, "json", part+`\"`) // and nothing behind it
	}
	machine := w.Virsh.Ask(t, "dumpxml", "management-0")
	if card := management.Do("get", "hardware/management-0", "--namespace="+about, "--output=jsonpath={.spec.interfaces[0].dhcp.mac}"); card == "" || !strings.Contains(machine, "<mac address='"+card+"'/>") {
		t.Errorf("Tinkerbell waits for %s, and not for\n%s", card, machine)
	}
	if !strings.Contains(machine, "opt/io.github.jwillson.nautikon/encryption") {
		t.Errorf("it doesn't get its key from the host:\n%s", machine)
	}
	if _, err := os.Stat(filepath.Join(w.Site.Host.Images, "temporary", "cluster.yaml")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the temporary cluster is still there: %v", err)
	}

	// Whoever is allowed to can switch on just the machine that nautikon has made.
	control, err := settings.Read[power.Config](filepath.Join(w.Site.Host.Images, "power", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(w.Virsh.Ask(t, "domuuid", "management-0")); got != control.Machines["management-0"] {
		t.Errorf("management-0 is %s, and the power control knows %v", got, control.Machines)
	}

	stdout, stderr, code = applyTo(t, w, app, folder)
	if code != 0 || strings.Contains(stdout, "missing") || strings.Count(stdout, "ok  ") != 43 {
		t.Errorf("the second time: %s\n%s", stdout, stderr)
	}

	// Some hosts have a firewall. nautikon itself gets past it, but no machine does.
	if out, err := gateway.In(t.Context(), remotetest.Host, `nft add table inet firewall
nft add chain inet firewall input '{ type filter hook input priority 0; }'
nft add rule inet firewall input iifname '"bridge"' tcp dport 8623 reject`); err != nil {
		t.Fatal(out, err)
	}
	stdout, stderr, code = applyTo(t, w, app, folder)
	if code != 1 || !strings.Contains(stderr, "sudo ufw allow from 192.0.2.0/24 to 192.0.2.2 port 8623 proto tcp") {
		t.Errorf("behind a firewall: %s\n%s", stdout, stderr)
	}
}
