# An image of Open OnDemand

[Open OnDemand](https://openondemand.org) is a web portal for Slurm: files, a shell, jobs and apps in the browser. Its
developers publish packages, and no image for production. nautikon's platform needs one, so this is it:
`ghcr.io/jwillson/nautikon/open-ondemand`, for Linux on amd64.

## What a site gives it

| | |
|---|---|
| `/ood-config/ood_portal.yml` | [The portal's configuration](https://osc.github.io/ood-documentation/latest/reference/files/ood-portal-yml.html), with `port: 8080`. Where the two secrets belong, it says `__OIDC_CLIENT_SECRET__` and `__OIDC_CRYPTO_PASSPHRASE__` |
| `OIDC_CLIENT_SECRET`, `OIDC_CRYPTO_PASSPHRASE` | Those two secrets, as variables. Only letters, digits and `_ + / = -` |
| `/ood-config/clusters.d/*.yml` | [One file for each Slurm cluster](https://osc.github.io/ood-documentation/latest/installation/add-cluster-config.html) |
| `/etc/slurm/slurm.key`, `SACKD_OPTIONS` | Slurm's key, and where its controller is: `--conf-server <host>:6817`. Slurm's configuration comes from there, and is at `/run/slurm/conf/slurm.conf` |
| `/etc/passwd`, `/etc/group`, `/home` | The people who may log in. Each one's session runs as their own account |
| `/usr/local/share/ca-certificates/*.crt` | The site's own certificate authorities, if it has any |

The container listens on port 8080 without TLS, so a gateway has to stand in front of it. It runs as root, because it
starts each person's session as that person. If its configuration is wrong, it stops and says why.

Volumes for what it writes, at `/tmp`, `/home` and `/var/lib/ondemand-nginx`, may be empty. The last one isn't needed.

## What is inside

Everything is as its makers publish it. Nothing is changed.

| | Licence | Source |
|---|---|---|
| Open OnDemand 4.2.6, with its own NGINX and Passenger | MIT; BSD-2-Clause and MIT | [OSC/ondemand](https://github.com/OSC/ondemand), [OSC/ondemand-packaging](https://github.com/OSC/ondemand-packaging) |
| Slurm 26.05.7 | GPL-2.0-or-later, with an exception for OpenSSL | [SchedMD/slurm](https://github.com/SchedMD/slurm) |
| Slinky's login image, the base | Apache-2.0 | [SlinkyProject/containers](https://github.com/SlinkyProject/containers) |
| Ubuntu 26.04, with Apache, `mod_auth_openidc` and Node.js | Each package's own, in `/usr/share/doc` | `apt-get source <package>`; [nodejs/node](https://github.com/nodejs/node) |

## Who published it

Only the workflow in this repository publishes the image, from the branch `main`, and signs it.
[cosign](https://github.com/sigstore/cosign) checks that:

```sh
cosign verify ghcr.io/jwillson/nautikon/open-ondemand@sha256:... \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity https://github.com/jwillson/nautikon/.github/workflows/images.yml@refs/heads/main
```

## Build and test

```sh
podman build -t ondemand images/open-ondemand
images/open-ondemand/test.sh ondemand
```

The test starts the portal the way the platform does, with a Slurm controller beside it. It logs in, looks at Slurm as
that user, and follows the way to a login provider.
