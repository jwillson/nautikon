#!/bin/bash
# Installs the program sops, which encrypts a site's secrets.
set -euo pipefail
file=$(mktemp)
curl -fsSLo "$file" https://github.com/getsops/sops/releases/download/v3.13.3/sops-v3.13.3.linux.amd64
echo "e5bec3346a873ae91d871550f3e698c1aad962aff462a080e40f25fde17fef6b  $file" | sha256sum --quiet -c
sudo install "$file" /usr/local/bin/sops
rm "$file"
