set -eux
grep -qxF '127.0.0.1 kubernetes' /etc/hosts || echo '127.0.0.1 kubernetes' >>/etc/hosts
systemctl restart chrony containerd
