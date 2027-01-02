# The host gives the key to this machine alone.
modprobe qemu_fw_cfg
(umask 077; cat {{ .Encryption }} >/etc/kubernetes/encryption.yaml)
grep -qx 'kind: EncryptionConfiguration' /etc/kubernetes/encryption.yaml
