#!/bin/bash
# Makes the image for the test of a whole installation (TestRealInstallation in internal/cli),
# in the place of ktistes, which isn't public yet. It has no more in it than the test needs.
# usage: node-image.sh <Ubuntu's cloud image> <version of Kubernetes> <path of the image, without an ending>
set -euo pipefail
ubuntu=$1 version=$2 image=$3

# Ubuntu's image has little room. Its file system is in the first partition, which comes last.
qemu-img convert -O raw "$ubuntu" "$image.raw"
truncate -s 6G "$image.raw"
growpart "$image.raw" 1
disk=$(sudo losetup --find --show --partscan "$image.raw")
sudo udevadm settle
root=$(mktemp -d)
sudo mount "${disk}p1" "$root"
sudo resize2fs "${disk}p1"

sudo podman run --rm --interactive --network=host --rootfs "$root" bash -euo pipefail -s "$version" <<'EOF'
export DEBIAN_FRONTEND=noninteractive
packages=https://pkgs.k8s.io/core:/stable:/v${1%.*}/deb/
curl -fsSLo /etc/apt/keyrings/kubernetes.asc "${packages}Release.key"
echo "deb [signed-by=/etc/apt/keyrings/kubernetes.asc] $packages /" >/etc/apt/sources.list.d/kubernetes.list
apt-get update -q
apt-get install -y -q --no-install-recommends chrony containerd "kubeadm=$1-*" "kubectl=$1-*" "kubelet=$1-*"
mkdir -p /etc/containerd
containerd config default | sed 's/SystemdCgroup = false/SystemdCgroup = true/' >/etc/containerd/config.toml
grep -q 'SystemdCgroup = true' /etc/containerd/config.toml
cat >/etc/sysctl.d/90-nodes.conf <<'END'
net.ipv4.ip_forward = 1
fs.inotify.max_user_instances = 8192
fs.inotify.max_user_watches = 1048576
END
systemctl enable chrony containerd kubelet
systemctl mask apt-daily.timer apt-daily-upgrade.timer unattended-upgrades.service
# Each machine makes its own.
: >/etc/machine-id
apt-get clean
rm -rf /var/lib/apt/lists/*
EOF
installed=$(dpkg-query --admindir="$root/var/lib/dpkg" --show --showformat='${Version}' kubeadm)

sudo fstrim "$root"
sudo umount "$root"
sudo losetup --detach "$disk"
qemu-img convert -O qcow2 "$image.raw" "$image.qcow2"
pigz --fast --stdout "$image.raw" >"$image.raw.gz"
rm "$image.raw"

name=$(basename "$image")
cat >"$image.manifest" <<EOF
NAME="$name"
KUBERNETES_INSTALLED="$installed"
ARCH="amd64"
EOF
cd "$(dirname "$image")"
sha256sum "$name.qcow2" "$name.raw.gz" "$name.manifest" >"$name.sha256"
ls -l "$name".*
