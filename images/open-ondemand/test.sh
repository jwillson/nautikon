#!/usr/bin/env bash
# Tests an image of Open OnDemand with podman, mounted the way the release does it:
#     images/open-ondemand/test.sh <image>
# It logs in, sees Slurm, and sees that wrong passwords, wrong secrets and a missing certificate are refused.
set -euo pipefail
image=${1:?usage: test.sh <image>}
slurmctld=ghcr.io/slinkyproject/slurmctld:26.05.7-ubuntu26.04@sha256:d3ecf1284c2557e326dcebbf5ba5522e475392a60f0b2ebf9892f7840fe68c29

dir=$(mktemp -d)
net=ondemand-test-$$
names=()
cleanup() {
  ((${#names[@]} == 0)) || podman rm -f -t 0 "${names[@]}" >/dev/null 2>&1 || true
  podman network rm -f "$net" >/dev/null 2>&1 || true
  rm -rf "$dir"
}
trap cleanup EXIT

failed=0
# check <what> <pattern> <text>: the text has to match the pattern. check ! ...: it must not.
check() {
  local not=
  [[ $1 != '!' ]] || { not=1; shift; }
  if grep -qE -- "$2" <<<"$3"; then [[ -z $not ]]; else [[ -n $not ]]; fi && { echo "ok    $1"; return; }
  echo "FAIL  $1: wanted ${not:+no }/$2/, got: $(head -c 300 <<<"$3")"
  failed=1
}
# get <name> <url> [option...]: asks that container. The portal answers only to its own name.
get() {
  local address
  address=$(podman port "$net-$1" 8080/tcp)
  curl -sS -m 30 --connect-to "::$address" "${@:3}" "$2"
}
status() { get "$@" -o /dev/null -w '%{http_code} %{redirect_url}' 2>/dev/null || true; }
# until_answer <name>: waits until that container answers.
until_answer() {
  for _ in $(seq 60); do [[ $(status "$1" http://localhost:8080/public/) == 000* ]] || return 0; sleep 0.5; done
  echo "FAIL  $1 doesn't answer" >&2; return 1
}

# ---- what a site mounts -------------------------------------------------------------------------------------------
podman run --rm --entrypoint cat "$image" /etc/passwd >"$dir/passwd"
podman run --rm --entrypoint cat "$image" /etc/group >"$dir/group"
echo 'alice:x:2001:2001::/home/alice:/bin/bash' >>"$dir/passwd"
echo 'alice:x:2001:' >>"$dir/group"
head -c 1024 /dev/urandom >"$dir/slurm.key"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 2 -subj '/CN=test' \
  -addext 'subjectAltName=IP:127.0.0.1' -keyout "$dir/tls.key" -out "$dir/tls.crt" 2>/dev/null
echo "alice:$(openssl passwd -6 right)" >"$dir/htpasswd"
mkdir -p "$dir/provider/.well-known"
cat >"$dir/provider/.well-known/openid-configuration" <<'JSON'
{"issuer": "https://127.0.0.1:9443", "authorization_endpoint": "https://login.example.com/auth",
 "token_endpoint": "https://127.0.0.1:9443/token", "jwks_uri": "https://127.0.0.1:9443/keys",
 "response_types_supported": ["code"], "id_token_signing_alg_values_supported": ["RS256"]}
JSON
cat >"$dir/cluster.yml" <<'YAML'
v2:
  metadata: {title: "Example cluster"}
  login: {host: "login.example.com"}
  job: {adapter: "slurm", bin: "/usr/bin", conf: "/run/slurm/conf/slurm.conf", copy_environment: false}
YAML
cat >"$dir/password.yml" <<'YAML'
servername: localhost
port: 8080
auth:
  - 'AuthType Basic'
  - 'AuthName "test"'
  - 'AuthUserFile "/ood-config/htpasswd"'
  - 'Require valid-user'
YAML
cat >"$dir/single-sign-on.yml" <<'YAML'
servername: ondemand.example.com
port: 8080
protocol: https
auth:
  - "AuthType openid-connect"
  - "Require valid-user"
oidc_uri: "/oidc"
oidc_provider_metadata_url: "https://127.0.0.1:9443/.well-known/openid-configuration"
oidc_client_id: "ondemand"
oidc_client_secret: "__OIDC_CLIENT_SECRET__"
oidc_remote_user_claim: "preferred_username"
oidc_crypto_passphrase: "__OIDC_CRYPTO_PASSPHRASE__"
oidc_settings:
  OIDCRedirectURI: "https://ondemand.example.com/oidc"
  OIDCXForwardedHeaders: "X-Forwarded-Proto X-Forwarded-Host X-Forwarded-Port"
YAML
cat >"$dir/slurm.conf" <<'CONF'
ClusterName=test
SlurmctldHost=controller
AuthType=auth/slurm
CredType=cred/slurm
SlurmctldParameters=enable_configless
SlurmUser=slurm
StateSaveLocation=/var/spool/slurmctld
ProctrackType=proctrack/linuxproc
ReturnToService=2
NodeName=node1 CPUs=1 State=UNKNOWN
PartitionName=main Nodes=ALL Default=YES
CONF
chmod 400 "$dir/slurm.key"
# 401 is the user slurm in Slinky's images.
podman unshare sh -c "cp '$dir/slurm.key' '$dir/controller.key' && chown 401:401 '$dir/controller.key'"

# Kubernetes' volumes start empty. Without this option, podman copies what the image has in that place.
empty=notmpcopyup
# portal <name> <portal file> <secret> [option...]: starts a portal as the release does, with one more volume.
portal() {
  local name=$net-$1 file=$2 secret=$3
  shift 3
  names+=("$name")
  podman run -d --name "$name" --network "$net" -p 127.0.0.1::8080 \
    -e OIDC_CLIENT_SECRET="$secret" -e OIDC_CRYPTO_PASSPHRASE=passphrase-5f1c \
    -e SACKD_OPTIONS='--conf-server controller:6817' \
    -v "$dir/$file:/ood-config/ood_portal.yml:ro" \
    -v "$dir/cluster.yml:/ood-config/clusters.d/example.yml:ro" \
    -v "$dir/htpasswd:/ood-config/htpasswd:ro" \
    -v "$dir/passwd:/etc/passwd:ro" -v "$dir/group:/etc/group:ro" \
    -v "$dir/slurm.key:/etc/slurm/slurm.key:ro" \
    -v "$dir/provider:/provider:ro" -v "$dir/tls.key:/provider.key:ro" -v "$dir/tls.crt:/provider.crt:ro" \
    --tmpfs "/var/lib/ondemand-nginx:mode=0777,$empty" --tmpfs "/tmp:mode=0777,$empty" --tmpfs "/home:mode=0755,$empty" \
    "$@" "$image" >/dev/null
}
# provider <name>: a login provider inside that container, with a certificate from the site's own authority.
provider() {
  podman exec -d "$net-$1" python3 -c '
import functools, http.server, ssl
server = http.server.HTTPServer(("127.0.0.1", 9443),
    functools.partial(http.server.SimpleHTTPRequestHandler, directory="/provider"))
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain("/provider.crt", "/provider.key")
server.socket = context.wrap_socket(server.socket, server_side=True)
server.serve_forever()'
}

podman network create "$net" >/dev/null
portal password password.yml client-secret-2b7e &
portal sso single-sign-on.yml client-secret-2b7e -v "$dir/tls.crt:/usr/local/share/ca-certificates/site.crt:ro" &
portal no-ca single-sign-on.yml client-secret-2b7e &
portal no-secret single-sign-on.yml '' &
portal bad-secret single-sign-on.yml 'a"b' &
wait
names=("$net-password" "$net-sso" "$net-no-ca" "$net-no-secret" "$net-bad-secret" "$net-controller")

# ---- wrong secrets ------------------------------------------------------------------------------------------------
for name in no-secret bad-secret; do
  code=$(timeout 30 podman wait "$net-$name" || echo 'still running')
  check "$name: the container stops with an error" '^[1-9][0-9]*$' "$code"
  check "$name: and says which secret" 'OIDC_CLIENT_SECRET' "$(podman logs "$net-$name" 2>&1)"
done

for name in password sso no-ca; do
  [[ $(podman inspect -f '{{.State.Running}}' "$net-$name") == true ]] && continue
  echo "FAIL  $name: the container stopped:" && podman logs "$net-$name" 2>&1 | tail -20
  exit 1
done

# ---- a login with a password --------------------------------------------------------------------------------------
podman exec "$net-password" install -d -o 2001 -g 2001 -m 700 /home/alice
until_answer password
url=http://localhost:8080/pun/sys/dashboard
check 'without a login: refused' '^401 ' "$(status password "$url")"
check 'with a wrong password: refused' '^401 ' "$(status password "$url" -u alice:wrong)"
page=$(get password "$url" -u alice:right || true)
check 'with the right password: the dashboard' 'Open OnDemand|Dashboard' "$page"
check 'the dashboard knows who it is' 'Logged in as alice' "$page"
check "the site's cluster is on it" 'Example cluster' "$page"
check "it runs as that user" '^alice ' "$(podman exec "$net-password" ps -eo user:20,args | grep -i passenger | grep alice || true)"
check "only the portal gets to its people's settings" '^700 ondemand-nginx$' "$(podman exec "$net-password" stat -c '%a %U' /var/lib/ondemand-nginx)"
check 'requests are in the log of the container' 'GET /pun/sys/dashboard' "$(podman logs "$net-password" 2>&1)"

# ---- Slurm, which starts after the portal here --------------------------------------------------------------------
podman run -d --name "$net-controller" --hostname controller --network "$net" --network-alias controller \
  -v "$dir/slurm.conf:/etc/slurm/slurm.conf:ro" -v "$dir/controller.key:/etc/slurm/slurm.key:ro" \
  --tmpfs /var/spool/slurmctld:mode=0777 --tmpfs /run/slurmctld:mode=0777 "$slurmctld" >/dev/null
partitions=
for _ in $(seq 40); do
  partitions=$(timeout 3 podman exec -u alice -e SLURM_CONF=/run/slurm/conf/slurm.conf "$net-password" sinfo -h -o %P 2>&1 || true)
  [[ $partitions != main* ]] || break
  sleep 1
done
check "a user sees Slurm's partitions" '^main\*?$' "$partitions"

# ---- single sign-on -----------------------------------------------------------------------------------------------
for name in sso no-ca; do until_answer "$name"; provider "$name"; done
sleep 1
# The gateway in front of the portal does TLS, and sends these headers.
request=(http://ondemand.example.com/pun/sys/dashboard
  -H 'X-Forwarded-Proto: https' -H 'X-Forwarded-Host: ondemand.example.com' -H 'X-Forwarded-Port: 443')
login='^302 https://login\.example\.com/auth\?.*client_id=ondemand'
check 'single sign-on: sends people to the login page' "$login" "$(status sso "${request[@]}")"
check "without the site's certificate: an error" '^500 ' "$(status no-ca "${request[@]}")"
check 'both secrets are filled in' '^2$' \
  "$(podman exec "$net-sso" grep -cE 'client-secret-2b7e|passphrase-5f1c' /etc/apache2/sites-available/ood-portal.conf || true)"
for name in sso no-secret bad-secret password; do
  check ! "$name: no secret in the log" 'client-secret-2b7e|passphrase-5f1c|a"b' "$(podman logs "$net-$name" 2>&1)"
done

# ---- a web server that dies ---------------------------------------------------------------------------------------
podman exec "$net-sso" pkill -9 apache2 || true
sleep 1
until_answer sso
check 'a web server that dies is started again' "$login" "$(status sso "${request[@]}")"

if ((failed)); then
  for name in "${names[@]}"; do echo "---- $name"; podman logs "$name" 2>&1 | tail -15 | cut -c1-400; done
  exit 1
fi
echo 'all passed'
