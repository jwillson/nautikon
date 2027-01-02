#!/bin/bash
# Runs before the web server starts, and puts in place what the site mounted:
#   /ood-config/ood_portal.yml                  the portal, with __OIDC_CLIENT_SECRET__ and __OIDC_CRYPTO_PASSPHRASE__
#                                               where the two secrets belong; they come from variables of that name
#   /ood-config/clusters.d/*.yml                one file for each Slurm cluster
#   /usr/local/share/ca-certificates/*.crt      the site's own certificate authorities
set -euo pipefail

update-ca-certificates
# An empty volume in this place lets everybody delete everybody's files, and Ruby refuses such a folder.
chmod 1777 /tmp

portal=$(</ood-config/ood_portal.yml)
for name in OIDC_CLIENT_SECRET OIDC_CRYPTO_PASSPHRASE; do
  # These characters have no meaning of their own in YAML, or in Apache's configuration.
  if [[ ! ${!name:-} =~ ^[A-Za-z0-9_+/=-]+$ ]]; then
    echo "$name has to be set, to letters, digits, and _ + / = - only" >&2
    exit 1
  fi
  portal=${portal//"__${name}__"/"${!name}"}
done
(umask 077 && printf '%s\n' "$portal" >/etc/ood/config/ood_portal.yml)
cp /ood-config/clusters.d/*.yml /etc/ood/config/clusters.d/

/opt/ood/ood-portal-generator/sbin/update_ood_portal --force
# In files the logs would grow without limit, and nobody would collect them.
sed -i -E 's#^( *(Error|Custom)Log +)"[^"]*"#\1/dev/stdout#' /etc/apache2/sites-available/ood-portal.conf
# The configuration of the portal's own apps. With an empty volume in this place there are none to renew, and
# everybody may change everybody's.
cp -a --update=none /usr/local/share/ondemand-nginx/. /var/lib/ondemand-nginx/
/opt/ood/nginx_stage/sbin/nginx_stage app_reset --sub-uri=/pun
