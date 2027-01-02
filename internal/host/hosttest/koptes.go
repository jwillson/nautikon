package hosttest

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jwillson/nautikon/internal/remote/remotetest"
	"github.com/jwillson/nautikon/internal/secrets"
)

// Koptes stands in for the real one, which needs KVM and an image that ktistes has built. The
// machine of its cluster is a container.
type Koptes struct {
	Machine    *remotetest.Machine
	Known      string // the public key by which nautikon knows the machine
	Kubeconfig string // the way into the cluster

	t *testing.T
	w *World
}

// NewKoptes starts the machine, which nobody has set up yet. The keys are the one that it lets
// in, and its own.
func NewKoptes(t *testing.T, w *World, login, itsOwn secrets.SSHKey) *Koptes {
	t.Helper()
	k := &Koptes{Machine: remotetest.Gateway(t, login, itsOwn), Known: itsOwn.Public, Kubeconfig: "the way in\n", t: t, w: w}
	k.In(`id ubuntu >/dev/null 2>&1 || useradd --create-home --shell /bin/bash ubuntu
echo 'ubuntu ALL=(ALL) NOPASSWD:ALL' >/etc/sudoers.d/ubuntu
cp -r /home/nautikon/.ssh /home/ubuntu/
chown -R ubuntu /home/ubuntu/.ssh
printf '#!/bin/sh\necho "status: $(cat /run/status)"\n' >/usr/bin/cloud-init
echo running >/run/status`)
	return k
}

// In runs a script on the machine.
func (k *Koptes) In(script string) {
	k.t.Helper()
	if _, err := k.Machine.In(k.t.Context(), remotetest.Itself, script); err != nil {
		k.t.Fatal(err)
	}
}

// Destroy does what koptes destroy does. The file that describes the cluster stays.
func (k *Koptes) Destroy() error {
	k.t.Helper()
	dir := filepath.Join(k.w.Site.Host.Images, "temporary")
	if name := k.w.Site.Temporary().Machines[0].Name; strings.Contains(k.w.Virsh.Ask(k.t, "list", "--all", "--name"), name) {
		k.w.Virsh.Ask(k.t, "undefine", name)
	}
	k.In("rm -f /home/ubuntu/.kube/config; echo running >/run/status")
	known := filepath.Join(dir, "seeds", "known_hosts")
	if _, err := os.Stat(known); err != nil {
		return nil //nolint:nilerr // then there is nothing to remove
	}
	return errors.Join(os.Remove(known), os.Remove(filepath.Dir(known)))
}

// Mint does what koptes mint does.
func (k *Koptes) Mint() error {
	k.t.Helper()
	m := k.w.Site.Temporary().Machines[0]
	dir := filepath.Join(k.w.Site.Host.Images, "temporary")
	if !strings.Contains(k.w.Virsh.Ask(k.t, "list", "--all", "--name"), m.Name) {
		definition := filepath.Join(k.t.TempDir(), "machine.xml")
		if err := errors.Join(
			os.WriteFile(definition, []byte("<domain type='test'><name>"+m.Name+"</name><memory>1024</memory><os><type>hvm</type></os><devices><disk type='file' device='disk'>"+
				"<source file='"+dir+"/vms/"+m.Name+".qcow2'/><target dev='vda' bus='virtio'/></disk></devices></domain>"), 0o600),
			os.MkdirAll(filepath.Join(dir, "seeds"), 0o700),
			os.WriteFile(filepath.Join(dir, "seeds", "known_hosts"), []byte("192.0.2.9 ssh-ed25519 OTHER\n"+m.Address.String()+" "+k.Known+" "+m.Name+"\n"), 0o600),
		); err != nil {
			return err
		}
		k.w.Virsh.Ask(k.t, "define", definition)
	}
	_, err := k.Machine.Run(k.t.Context(), "mkdir -p /home/ubuntu/.kube\ncat >/home/ubuntu/.kube/config\necho done >/run/status", strings.NewReader(k.Kubeconfig))
	return err
}
