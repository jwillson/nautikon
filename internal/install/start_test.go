package install_test

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/cluster/clustertest"
	"github.com/jwillson/nautikon/internal/host"
	"github.com/jwillson/nautikon/internal/host/hosttest"
	"github.com/jwillson/nautikon/internal/kube"
	"github.com/jwillson/nautikon/internal/remote/remotetest"
	"github.com/jwillson/nautikon/internal/run"
)

// theProxy uses it as what runs on a machine does, while control planes come and go.
const theProxy = `
cat >/answer <<'END'
while read -r line && [ ${#line} -gt 1 ]; do :; done
printf 'HTTP/1.0 200 OK\r\n\r\n%s\n' "$1"
END
serve() { nc -lk -p 6443 -s "$1" -e sh /answer "$1" & eval "$2=$!"; }
ask() { wget -q -T 5 -O - http://127.0.0.1:7443/; }
for n in 41 42 43; do
	ip address add 192.0.2.$n/32 dev lo
	serve 192.0.2.$n pid$n
done
su -s /bin/sh -c 'exec haproxy "$@"' "$ITS_USER" -- haproxy "$@" >&2 &
tries=0
until wget -q -O - http://127.0.0.1:10249/ 2>/dev/null; do tries=$((tries + 1)); [ $tries -lt 100 ]; sleep 0.1; done
for i in $(seq 30); do ask; done | sort -u
! wget -q -T 5 -O - http://192.0.2.42:7443/ # it is only for this machine
kill $pid41
# The proxy doesn't know that yet. Nobody else notices anything.
for i in $(seq 30); do ask; done >/answers
wc -l </answers
sort -u /answers
sleep 8
# Now it does, and nobody waits for the one that is gone, like a machine that is off.
ip address del 192.0.2.41/32 dev lo
ip link add nowhere type veth
ip link set nowhere arp off
ip link set nowhere up
ip link set veth0 up
ip route add 192.0.2.41/32 dev nowhere
timeout 5 sh -c 'for i in $(seq 30); do wget -q -O - http://127.0.0.1:7443/; done' | wc -l
kill $pid42 $pid43
sleep 8
! ask
ip link del nowhere
ip address add 192.0.2.41/32 dev lo
serve 192.0.2.41 pid41
sleep 8
ask
`

func TestTheProxy(t *testing.T) {
	t.Parallel()
	objects := example(t).Objects()
	all := files(t, objects, controlPlane)
	pods, err := kube.Parse(all["/etc/kubernetes/manifests/apiserver-proxy.yaml"])
	if err != nil {
		t.Fatal(err)
	}
	spec := kube.At(pods[0], "spec")
	container, volume := kube.List(spec, "containers")[0], kube.List(spec, "volumes")[0]
	folder, ok := strings.CutPrefix(kube.Text(volume, "hostPath", "path"), "/")
	if !ok || kube.At(spec, "hostNetwork") != true {
		t.Errorf("got %v", spec)
	}
	config := folder + "/haproxy.cfg"
	dir := clustertest.Folder(t, map[string]string{config: all["/"+config]})
	// The file belongs to root in the container, as it does on a machine, and the proxy isn't root.
	if err := os.Chmod(filepath.Join(dir, config), rights(t, objects, controlPlane, "/"+config)); err != nil {
		t.Fatal(err)
	}
	image := kube.Text(container, "image")
	podman(t, "podman", "pull", "--quiet", image)
	user := strings.TrimSpace(podman(t, "podman", "image", "inspect", "--format={{.Config.User}}", image))
	args := []string{
		"podman", "run", "--rm", "--quiet", "--user=0", "--env=ITS_USER=" + user, "--cap-add=NET_ADMIN", "--network=none", "--entrypoint=sh",
		"--volume=" + filepath.Join(dir, folder) + ":" + kube.Text(kube.List(container, "volumeMounts")[0], "mountPath") + ":ro", image, "-euc", theProxy, "haproxy",
	}
	for _, arg := range kube.List(container, "args") {
		args = append(args, arg.(string)) //nolint:forcetypeassert // the API server has looked at it in another test
	}
	got := podman(t, args...)
	want := "ok192.0.2.41\n192.0.2.42\n192.0.2.43\n30\n192.0.2.42\n192.0.2.43\n30\n192.0.2.41\n"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// podman runs a container. Without podman the test is skipped, but not in CI.
func podman(t *testing.T, args ...string) string {
	t.Helper()
	needsPodman(t)
	var out strings.Builder
	if err := run.Run(t.Context(), run.Cmd{Args: args, Stdout: &out, Stderr: t.Output()}); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func needsPodman(t *testing.T) {
	t.Helper()
	if run.Find("podman") {
		return
	}
	if os.Getenv("CI") != "" {
		t.Fatal("podman is missing")
	}
	t.Skip("only with podman")
}

// cloud-init puts the files on the disk, and then runs the commands in one script.
func TestTheFirstStart(t *testing.T) {
	t.Parallel()
	c := example(t, workers...)
	objects := c.Objects()
	for name, test := range map[string]struct {
		at    []string
		keys  map[string][]byte // that the host gives to the machine
		fails string
	}{
		"a control plane":                 {at: controlPlane, keys: c.Files(c.Machines[0])},
		"a control plane without a key":   {at: controlPlane, fails: "No such file or directory"},
		"a control plane with half of it": {at: controlPlane, keys: map[string][]byte{"opt/io.github.jwillson.nautikon/encryption": []byte("apiVersion: apiserver.config.k8s.io/v1\nkind: Encryp")}},
		"a worker":                        {at: worker, keys: c.Files(c.Machines[1])},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := remotetest.Gateway(t)
			// The image of the clusters' machines has containerd, with its own settings. It can run already.
			script := "set -eu\nmkdir -p /etc/containerd\ncontainerd config default >/etc/containerd/config.toml\nsystemctl start containerd\n"
			put := func(path string, data []byte) {
				script += "mkdir -p " + run.Quote(filepath.Dir(path)) + "\nbase64 -d >" + run.Quote(path) + " <<<" + base64.StdEncoding.EncodeToString(data) + "\n"
			}
			for path, text := range files(t, objects, test.at) {
				put(path, []byte(text))
			}
			// This machine isn't a virtual one, so somebody else has to do what its driver does.
			script += "mkdir -p /driver\nmount -t tmpfs firmware /sys/firmware\n"
			put("/usr/sbin/modprobe", []byte("#!/bin/sh\n[ \"$*\" = qemu_fw_cfg ] && cp -r /driver /sys/firmware/qemu_fw_cfg\n"))
			script += "chmod +x /usr/sbin/modprobe\n"
			for path, data := range test.keys {
				put("/driver/by_name/"+path+"/raw", data)
			}
			if out, err := m.In(t.Context(), remotetest.Itself, script); err != nil {
				t.Fatal(out, err)
			}
			first := "#!/bin/sh\n"
			for _, command := range kube.List(settings(t, objects, test.at), "preKubeadmCommands") {
				first += command.(string) + "\n" //nolint:forcetypeassert // the same
			}
			out, err := m.In(t.Context(), remotetest.Itself, "sh -s <<'END' 2>&1\n"+first+"echo now kubeadm\nEND\n")
			if test.at[0] == "KubeadmControlPlane" && (test.keys == nil || name == "a control plane with half of it") {
				if err == nil || strings.Contains(out, "\nnow kubeadm") || !strings.Contains(out, test.fails) {
					t.Errorf("it goes on without a key: %v, %s", err, out)
				}
				return
			}
			if err != nil || !strings.HasSuffix(out, "now kubeadm\n") || strings.Contains(out, encryptionKey) {
				t.Errorf("got %v, %s", err, out)
			}
			// containerd says that it writes an image to the disk before it notes that it has it.
			out, err = m.In(t.Context(), remotetest.Itself, `getent ahostsv4 kubernetes | head -1
chronyc -n sources | grep -o '192.0.2.[0-9]*'
journalctl --quiet --unit=containerd --output=cat | grep -o 'Found .ImagePullWithSyncFs.' | sort -u
if [ -e /etc/kubernetes/encryption.yaml ]; then stat -c '%a %U' /etc/kubernetes/encryption.yaml; cat /etc/kubernetes/encryption.yaml; fi`)
			want := "127.0.0.1       STREAM kubernetes\n192.0.2.1\nFound 'ImagePullWithSyncFs'\n"
			if test.keys != nil {
				want += "600 root\n" + string(test.keys["opt/io.github.jwillson.nautikon/encryption"])
			}
			if err != nil || out != want {
				t.Errorf("got %v, %s\nwant %s", err, out, want)
			}
		})
	}
}

// ktistes' images have a newer containerd than Ubuntu has. Later versions only pull images in a
// new way, for which the same setting has another name.
func TestANewerContainerd(t *testing.T) {
	t.Parallel()
	containerd := hosttest.Program(t, host.Download{
		Name: "containerd 2.3.9", URL: "https://github.com/containerd/containerd/releases/download/v2.3.9/containerd-static-2.3.9-linux-amd64.tar.gz",
		SHA256: "f4bf30757586f83e8b8e5adb2cf1a2d4b0056108b3fa88308a324a52da1469b6", Program: "containerd",
	})
	const ours = "/etc/containerd/conf.d/nautikon.toml"
	dir := clustertest.Folder(t, map[string]string{"nautikon.toml": files(t, example(t).Objects(), controlPlane)[ours]})
	config := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(config, []byte("version = 4\nimports = ['"+dir+"/*.toml']\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := run.Run(t.Context(), run.Cmd{Args: []string{containerd, "--config", config, "config", "dump"}, Stdout: &out, Stderr: t.Output()}); err != nil {
		t.Fatal(err)
	}
	for part, want := range map[string]string{"io.containerd.cri.v1.images": "image_pull_with_sync_fs = true\n", "io.containerd.transfer.v1.local": " sync_fs = true\n"} {
		_, section, _ := strings.Cut(out.String(), "[plugins.'"+part+"']")
		if section, _, _ = strings.Cut(section, "["); !strings.Contains(section, want) {
			t.Errorf("%s has%s\nand not %s", part, section, want)
		}
	}
}

// Jinja looks at all of it before cloud-init does.
func TestNothingLooksLikeATemplate(t *testing.T) {
	t.Parallel()
	objects := example(t, workers...).Objects()
	for _, at := range [][]string{controlPlane, worker} {
		walk(settings(t, objects, at), "", func(name string, value any) {
			if s, ok := value.(string); ok && (strings.Contains(s, "{{") || strings.Contains(s, "{%") || strings.Contains(s, "{#")) {
				t.Errorf("%s has %s", name, s)
			}
		})
	}
}

func TestWhoMayLogIn(t *testing.T) {
	t.Parallel()
	objects := example(t, append([]string{"- ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICeOTAUHd09ihGvavRve0oOCLmaOjApzeP89v7etgMOJ admin@example.org", "- 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICeOTAUHd09ihGvavRve0oOCLmaOjApzeP89v7etgMOJ my key: # laptop'"}, workers...)...).Objects()
	for _, at := range [][]string{controlPlane, worker} {
		// Ubuntu's image has a group admin already, so the user can't get a new one. cloud-init
		// only makes the first group if there is another one.
		same(t, text(t, kube.At(settings(t, objects, at), "users")), `
- groups: adm
  name: admin
  primaryGroup: admin
  shell: /bin/bash
  sshAuthorizedKeys: [ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAICeOTAUHd09ihGvavRve0oOCLmaOjApzeP89v7etgMOJ]
  sudo: ALL=(ALL) NOPASSWD:ALL
- groups: adm
  name: nautikon
  primaryGroup: nautikon
  shell: /bin/bash
  sshAuthorizedKeys: [ssh-ed25519 AAAALOGIN]
  sudo: ALL=(ALL) NOPASSWD:ALL
`)
	}
}

// Whoever gets hold of a machine's disk finds nothing of what the cluster keeps on it. For the
// management cluster that is also what Tinkerbell knows of a machine: Cluster API puts the keys
// of the clusters there.
func TestTheClusterKeepsNothingInPlainText(t *testing.T) {
	t.Parallel()
	c := example(t)
	key := string(c.Files(c.Machines[0])["opt/io.github.jwillson.nautikon/encryption"])
	if strings.Contains(key, "identity") {
		t.Error("the API server would also take what somebody has put there in plain text")
	}
	// The first start leaves the key in this file, and the API server gets it from there.
	disk := clustertest.Folder(t, map[string]string{"etc/kubernetes/encryption.yaml": key})
	var itsOptions []string
	apiServer := kube.At(settings(t, c.Objects(), controlPlane), "clusterConfiguration", "apiServer")
	for _, arg := range kube.List(apiServer, "extraArgs") {
		itsOptions = append(itsOptions, "--"+kube.Text(arg, "name")+"="+filepath.Join(disk, kube.Text(arg, "value")))
		same(t, text(t, kube.List(apiServer, "extraVolumes")), "[{name: encryption, hostPath: "+kube.Text(arg, "value")+", mountPath: "+kube.Text(arg, "value")+", readOnly: true, pathType: File}]")
	}
	for name, options := range map[string][]string{"with the key": itsOptions, "without it": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := clustertest.New(t, options...)
			server.Installers()
			server.Do("create", "secret", "generic", "mine", "--from-literal=a=in-a-secret")
			server.Do("create", "configmap", "mine", "--from-literal=a=in-a-file")
			server.Apply("cluster-api", kube.Merge(kube.Find(c.Objects(), "Hardware", "management-0"), map[string]any{"metadata": map[string]any{"namespace": "default"}, "spec": map[string]any{"userData": "for-a-machine"}}))
			if got := server.Do("get", "hardware/management-0", "--output=jsonpath={.spec.userData}"); got != "for-a-machine" {
				t.Errorf("it gives %q back", got)
			}
			for _, text := range []string{"in-a-secret", "in-a-file", "for-a-machine"} {
				if found := server.Keeps(text); found != (options == nil) {
					t.Errorf("%s is on the disk: %v", text, found)
				}
			}
		})
	}
}
