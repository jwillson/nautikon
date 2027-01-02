# Written by nautikon from the site file. Change the site file instead.
api_addr = "{{.URL "unseal"}}"
max_lease_ttl = "87600h"

listener "tcp" {
  address       = "{{.Site.Services.Keeper}}:8200"
  tls_cert_file = "/run/credentials/nautikon-unseal.service/keeper.pem"
  tls_key_file  = "/run/credentials/nautikon-unseal.service/keeper.pem"
}

storage "pebbledb" {
  path = "/run/nautikon-unseal/store"
}

# systemd's journal tells who used the key.
audit "file" "stdout" {
  options {
    file_path = "stdout"
  }
}
