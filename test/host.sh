#!/bin/bash
# Makes a new Ubuntu computer the host for the test with real virtual machines
# (TestRealMachines in internal/cli). It changes the computer for good, so it is only for
# one that nobody else uses, such as a runner of GitHub's.
set -euo pipefail

# What nautikon doctor says, and the programs of the test itself.
sudo apt-get update -q
sudo apt-get install -y -q libvirt-daemon-system libvirt-clients qemu-system-x86 qemu-utils ovmf acl
sudo apt-get install -y -q bind9-dnsutils chrony dhcpcd-base
"$(dirname "$0")/sops.sh"
sudo usermod -aG libvirt "$USER"
# This user's own services are only in the group when their systemd starts after that.
sudo systemctl restart "user@$UID.service"

# The network outside, as the site file has it, with a way to the internet.
sudo ip link add outside type bridge
sudo ip address add 203.0.113.1/24 dev outside
sudo ip link set outside up
sudo sysctl -q net.ipv4.ip_forward=1
sudo iptables -t nat -A POSTROUTING -s 203.0.113.0/24 ! -d 203.0.113.0/24 -j MASQUERADE
# Where Docker is, the computer passes nothing on by itself.
sudo iptables -I FORWARD -i outside -j ACCEPT
sudo iptables -I FORWARD -o outside -j ACCEPT

# Disks for three machines, and room for all the others. They are files that look larger
# than they are.
sudo mkdir -p /dev/disk/by-id
for i in 0 1 2; do
	truncate -s 10G "$HOME/disk-$i"
	sudo ln -s "$(sudo losetup --find --show "$HOME/disk-$i")" "/dev/disk/by-id/nautikon-test-$i"
done
truncate -s 1T "$HOME/room"
mkfs.ext4 -q "$HOME/room"
sudo mkdir /srv/nautikon
sudo mount -o loop "$HOME/room" /srv/nautikon
sudo chown "$USER" /srv/nautikon
sudo chmod 0711 /srv/nautikon
