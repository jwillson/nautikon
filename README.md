# nautikon
opinionated kubernetes platform stack, tailored for hpc/ml/ai

**Early work.** nautikon can check the description of a site, make its git repository, and build the first of its three
clusters, with all that the clusters need before they exist: a network, two machines with services, and a way to switch the
clusters' machines on and off. So far that has only run in tests. They use real virtual machines, but have stand-ins for two
programs that are not public yet. The other two clusters are still to come. [PLAN.md](PLAN.md) says what is next.

## Try it

nautikon runs on the Linux host that will have all the virtual machines, with an x86-64 processor and systemd. You need Go
1.27. In a clone of this repository:

```sh
go build ./cmd/nautikon
./nautikon init     # writes site.yaml, an example with comments
./nautikon check    # checks it, and lists the disks that building would erase
./nautikon doctor   # says what this host lacks to build it, and the commands that help
```

None of them changes anything on the host, and `init` never overwrites a file. `check` reports every mistake with its line,
and reads only the file. `doctor` looks at the host: programs, memory, room, networks, and whether each disk in the file is
there and not in use. Two of these programs, [koptes](https://github.com/jwillson/koptes) and
[ktistes](https://github.com/jwillson/ktistes), are not public yet.

## Building a site

```sh
./nautikon secrets --to secrets   # makes the site's keys. Keep a copy of this folder
./nautikon apply --secrets secrets --release <folder>   # builds the site, or whatever is missing of it
```

`apply` looks at each part first, and makes only what is missing or not as the site file says. So it can be stopped at any
time and started again, and it also brings a changed site file to a site that runs. It starts nothing while the host lacks
something, and never touches a virtual machine or network that it didn't make.

Only the first `apply` needs `--release`, to fill [the site's git repository](#a-sites-git-repository). There is no release
yet.

First it builds the machines' network, and two machines with Ubuntu. What the site has already, by `services.existing`, it
leaves out. `<site>-gateway` does this:

- **Router and firewall.** The machines reach the internet, but no private network outside, except those in
  `network.uplink.allow`. From outside, people reach what the platform serves, and nothing else.
- **DNS and DHCP.** It knows the names of everything in the site's zone, and gives addresses to machines while they are installed.
- **Time, git and images.** The git repository is the one from which the clusters get everything. Nobody can remove
  something from its history, and the clusters can only read it.
- **Watchdog.** It tells people when a cluster has been silent for 10 minutes, and when the keeper can't open the platform's
  store or its certificate ends soon. It also brings them the alerts of the storage and the management cluster. Its page,
  `http://<gateway>:9095/`, shows the machines' network when each cluster was heard last. Only somebody outside can notice
  that the whole host is off: `services.heartbeat` in the site file is for that.

`<site>-keeper` does two things:

- **Unsealing.** The platform keeps its passwords in an encrypted store, and the keeper has the key that opens it. The key is
  only in the keeper's memory. **After the keeper has restarted, run `nautikon apply` once.** Until then the platform's store
  doesn't open again if it restarts too. An alert says so.
- **Alerts.** People read them at `https://<site>-keeper.<zone>`, in the browser or with [ntfy](https://ntfy.sh)'s app for
  Android. (iPhones get no push messages yet.) The topics are `<site>-critical` and `<site>-warning`. The user is `admin`, and
  the password is in `keys/alerts.yaml` in the folder of secrets. The browser or phone has to trust
  `site/platform/unsealer-ca.crt` from there, which can only vouch for names and addresses of the site.

The git repository and the images are on a disk of their own, which a new gateway takes over. The keeper needs none, because
all that it knows is in the folder of secrets. `apply` doesn't change the size or the addresses of a machine that is there. To
change them for one of these two, or if it doesn't come up any more, remove the machine, and the next `apply` makes it again:

```sh
virsh --connect qemu:///system destroy <site>-gateway
virsh --connect qemu:///system undefine --nvram <site>-gateway
```

Then it builds the management cluster, which installs the clusters' machines, its own among them, and switches them on and off
as if they were real servers. For that, `apply` makes these things on the host:

- **A power control.** It is one of your own services in systemd, `nautikon-<site>-power`. It needs no root, goes on when you log
  out, and starts with the host. It listens only on the host's address in the machines' network, at port 8623, knows only
  the clusters' machines, and answers only the management cluster. Who switched what is in its log:
  `journalctl --user --unit nautikon-<site>-power`. A machine starts from its disk, and from the network only once when the
  management cluster wants to install it.
- **The image from which the clusters' machines start:** Ubuntu with Kubernetes and what the release adds in its folder
  `node-image/`, and nothing of the site. ktistes builds it, which takes 5 to 10 minutes. To use one from another computer,
  build it there with `ktistes build --customize-dir node-image --formats qcow2,raw.gz`, and name it in the site file as
  `image`. The gateway hands it out. If the site has a server of its own for images, `apply` says which file to put there.
- **A temporary cluster,** which installs the management cluster and then goes. koptes makes it from the same image, as one
  virtual machine called `<site>-temporary`. Nobody has to choose its addresses, and `nautikon check` names them. It gets its
  network and Flux, and Flux brings what installs machines, all from the files of the management cluster in the site's
  repository.
- **The machines of the management cluster.** The temporary cluster switches them on, one after the other, and writes the image
  on their disks. What such a machine says while it starts is in `machines/<name>/console.log` in the folder `host.images`.
  They get their network and Flux, and now Flux brings all that the repository has for them. Then the temporary cluster tells
  the management cluster everything that it knows, and goes. From then on the management cluster looks after itself.

Some things to know about that:

- **`apply` never installs a machine that has something on its disk.** If an installation can't go on, or the cluster doesn't
  answer any more, `apply` says how to start over. It doesn't do that by itself.
- **After a power cut, everything comes back by itself,** apart from the keeper's key. One `apply` gives it that, and starts
  every machine that is still off.
- **Only the site's own machines belong in the machines' network.** While a machine is being installed, somebody else there
  could ask for what it gets, and the keys of its cluster are a part of that.
- **`nautikon kubeconfig management --secrets secrets`** prints the file that lets `kubectl` into the cluster, for a day. It takes
  no more than the folder of secrets.
- **The cluster's machines stay as they are** if the site file changes. nautikon can't change them yet. If the file has more or
  fewer of them than the cluster, `apply` says so.

If the site has its own ntfy server, write its tokens into `keys/alerts.yaml`, as `platform: {token: tk_…}` and
`watchdog: {token: tk_…}`. The server also needs [this template](internal/machines/files/alert.yml) under the name
`<site>-am-<platform>.yml`, with the platform's name for `CLUSTER`.

People outside need two things that nautikon can't do for the site, here with the addresses of the example:

- **The zone.** The DNS server for `example.org` hands `k8s.example.org` over to the gateway's address outside:
  `k8s.example.org. NS ns.k8s.example.org.` and `ns.k8s.example.org. A 203.0.113.37`.
- **The way in.** The router outside sends everything for the machines' network, `192.0.2.0/24`, to that same address.

## A site's git repository

`nautikon render --site site.yaml --release <folder> --to <new folder>` copies `clusters/`, `platform/` and
`node-image/` from a release and adds `site/`, which holds all the site's values as variables such as `${SITE_ZONE}`. Flux
puts them in.
It also writes `clusters/<cluster>/seed/gitrepository.yaml`, which tells Flux where the repository is, and
`own/platform/`, an empty place for what the site adds by itself. `render` refuses a release that needs a value the site
file doesn't give, and never writes into a folder that exists.

`nautikon apply` does the same when it finds the site's repository empty, and puts the result into it as the first commit.
From then on the repository belongs to you, and `apply` only reads it. If the gateway serves it, this gets you a copy, with
the key of `admin` in the site file: `git clone ssh://git@<gateway>/srv/git/gitops.git`. A git server of your own has to
know a few keys first, and `apply` shows them. nautikon can't write to one with an `https://` address, so there you push
what `render` has made.

`nautikon secrets --site site.yaml --to <folder>` makes the secrets that such a repository needs, and
`render --secrets <folder>` puts them in. It needs the program [sops](https://github.com/getsops/sops), 3.13 or later.
The folder holds:

- `keys/`: for each cluster its CA, the key with which it encrypts what it stores, and the key that reads its secrets. Also
  ssh keys, the key that signs the site's images, and all that the keeper knows. **Only these must stay secret.**
  Keep a copy of the folder in a safe place: without the keys, nobody can read the site's secrets again.
- `site/`: the files for the repository. The secret ones are encrypted, each for the one cluster that needs it.

Run it again after an update: it makes only what is missing, and never changes what is there. `render` lists the files that
the release reads and nobody has made.

`nautikon update` brings a repository that is in use to a new release or a changed site file. It compares three things:
what the old release gave, what the repository has now, and what the new release gives. If a file that has to change was
changed by hand, it shows the difference and stops. It never touches `own/` or a secret that is there, and it
commits nothing, so `git diff` shows everything that it did.

Every disk in the file says what happens to its data, `erase` or `keep`.
