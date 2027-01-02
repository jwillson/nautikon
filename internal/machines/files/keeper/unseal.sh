#!/bin/bash
# Written by nautikon. OpenBao starts with an empty store, which is only in the memory. This
# fills it with the platform's key and token. Afterwards nobody can change anything in it.
set -euo pipefail
export BAO_ADDR={{.URL "unseal"}} BAO_CACERT=/etc/nautikon/keeper-ca.crt
cd "$CREDENTIALS_DIRECTORY"

for _ in {1..50}; do
	status=0
	bao status >/dev/null 2>&1 || status=$?
	if [ $status = 2 ]; then break; fi # it answers, and has no key yet
	sleep 0.2
done
made=$(bao operator init -key-shares=1 -key-threshold=1)
awk '/^Unseal Key 1:/ {printf "%s", $4}' <<<"$made" | bao write sys/unseal key=- >/dev/null
BAO_TOKEN=$(awk '/^Initial Root Token:/ {print $4}' <<<"$made")
export BAO_TOKEN

bao secrets enable transit >/dev/null
bao transit import transit/keys/{{.Key}} @key type=aes256-gcm96 >/dev/null
bao policy write platform - >/dev/null <<'END'
path "transit/encrypt/{{.Key}}" { capabilities = ["update"] }
path "transit/decrypt/{{.Key}}" { capabilities = ["update"] }
path "auth/token/lookup-self" { capabilities = ["read"] }
path "auth/token/renew-self" { capabilities = ["update"] }
END
# The token lives for ten years, and longer if the platform renews it.
printf '{"id": "%s", "display_name": "platform", "policies": ["platform"], "no_default_policy": true, "no_parent": true, "period": "87600h"}' "$(cat token)" |
	bao write auth/token/create - >/dev/null 2>&1
bao token revoke -self >/dev/null
