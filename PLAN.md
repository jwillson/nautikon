# nautikon: the plan for the tool

Written and approved by the maintainer on 2027-01-01. It covers what the nautikon tool does. What the platform contains,
and why, is in vibe-cluster's distillation plan, approved the same day.

Each point says where it comes from: **maintainer** (decided), **lab** (proven or recorded in vibe-cluster, the
reference), or **Claude** (a proposal to approve).

## The goal

> distill the product and get it made

Maintainer, 2027-01-01. The reference is a set of Kubernetes clusters in virtual machines: one manages, one stores,
one carries the platform. nautikon lets another site build the same from one file.

The test is the one the reference already has to meet: "someone with a hypervisor host, an uplink to the internet
and this repository builds the VM reference without any machine only the maintainer owns" (vibe-cluster, decided by
the maintainer 2026-11-26).

## The tools around it

All are written in Go (maintainer, 2027-01-01). The Go plans of ktistes and koptes are approved; the others wait.

| Tool | Takes | Gives | Used by nautikon |
|---|---|---|---|
| ktistes | A base image and a configuration | A node image with checksum, signature and manifest | Yes, for every node (decided) |
| koptes | That image and a `cluster.yaml` | A kubeadm cluster of virtual machines on one Linux host | Yes, for the temporary cluster |
| skepastes | That image | A hardened image, and the evidence | Later, as another image to choose |
| kellarites | Storage that already stands | Measurements and tuned settings | No; it runs after an installation |

A site doesn't have to run ktistes or koptes by hand. nautikon calls both: ktistes to build the node image, koptes to make
the temporary cluster. A site that already has an image made by ktistes gives that one instead. (Claude)

## What nautikon must do

The reference's platform cluster has been built from git seven times. That took many scripts, runbooks that a person
follows, and files on one workstation. nautikon is that procedure as one program.

| # | nautikon must | From |
|---|---|---|
| N1 | Read one site file. Refuse overlapping networks, an address or disk claimed twice, and a control-plane address inside the DHCP range | maintainer (one declarative file); lab |
| N2 | List every disk it will erase, ask, and erase no other. To erase means that every byte reads as zero afterwards, checked by reading the whole disk: the storage machines refuse a disk with anything left on it, and removing only the signatures, or only discarding, leaves something on some disks. This takes about an hour for 2 TB, and nautikon says so | lab |
| N3 | Build the management cluster from nothing with a temporary one, hand it over to itself, remove the temporary one | lab |
| N4 | Create the other clusters in order: storage, then platform | lab |
| N5 | Bring each cluster up to Flux: swap check, kubelet certificates, host keys, network, default storage, Flux and its two secrets | lab |
| N6 | Fill an empty secret store, and leave no root token behind | lab |
| N7 | Check every step, and prove that each check can fail | lab |
| N8 | Be safe to run again after a stop, and go on from there | maintainer (idempotent `apply`) |
| N9 | Take a cluster down, and report what was left behind | lab |
| N10 | Keep every site secret in one documented place, with a backup | Claude |
| N11 | Install from one signed release that pins every version | Claude |
| N12 | Provide the two service machines the clusters need before they exist: a gateway (addresses, names, time, git, images) and a keeper (unsealing, alerts). Both are optional, service by service: the site file says which ones the site already has, and nautikon makes only the rest | lab; optional: maintainer |
| N13 | Fill the site's git repository from a release, with the site's values in one place | Claude, with vibe-cluster |
| N14 | Back up on a schedule what git doesn't hold (etcd, the secret store, the management cluster), and restore it. The reference has no such schedule yet | Claude, with vibe-cluster |

**N13 is probably the largest piece.** Today the platform's files hold the reference's own values, and there is no
written way to make them for another site. vibe-cluster is taking those values out.

**What stays with a person:** a copy of the folder of secrets, one `nautikon apply` after the keeper has restarted, the
site's signing key, its one DNS rule, and the yes to every erased disk.

**What nautikon leaves alone:** everything after Flux starts. From then on, git owns the platform.

## What changes from the old plan

- **No KubeOne.** The reference's management cluster was built by a temporary cluster and then took over itself. One
  lesson stays: a live swap file goes unnoticed, so N5 checks for it. (vibe-cluster agrees)
- **No `ClusterClass` in the first release.** The reference doesn't use one. It generates each cluster from one file.
  (Claude, with vibe-cluster)

## Decided by the maintainer, 2027-01-01

1. **Virtual machines on one Linux host come first.** Bare metal follows once there is a server to prove it on. So far
   Cluster API has run only against simulated power control, although its installer, Tinkerbell, has installed two
   real machines.
2. **Every node uses a ktistes image.** None of the seven builds did, so milestone 0 proves it first.
3. **The first release carries the distilled services.** The rest is optional.
4. **Kubernetes: the version that all the services work with, starting from the latest stable.** "let's start with the
   latest stable, testing the services on it and make them work, reporting any upstream bugs with associated fixes as
   needed". On 2027-01-01 that is 1.38.0, supported until 2028-02-28. If a service can't be made to work on it, the
   maintainer decides what gives.
5. **Logging may use at most 9.6 GB of memory**, counted as the sum of its limits.
6. **Audit logs are kept for 90 days** by default, and a site can change that.
7. **Log searches aim for** under 2 seconds for everyday ones, and under 30 seconds for one string in 30 days. These are
   targets and not pass marks: "let's keep this a bit flexible".
8. **koptes learns fixed addresses**, so that it can make the temporary cluster on the site's own network.
9. **The log store is OpenSearch.** See below.
10. **Inside the clusters the product is called `nautikon`**, not `vibe-cluster`. Its release branch does so since
    2027-01-02.
11. **The project publishes its own image of Open OnDemand**, the web portal for Slurm, because there is no official one.
    Until then, every site would have had to build it.
12. **In a cluster without workers, the control planes take ordinary workloads.** koptes sets that up.

## The log store

OpenSearch. "i don't see a better option than opensearch, so i want to choose it as the product log solution. if
something better comes along, we can change it later." (maintainer, 2027-01-01)

The planned comparison with VictoriaLogs is therefore off. Loki can't stay, because its licence (AGPL) breaks the
project's own rule.

- **What speaks for it:** it is Apache-2.0, a Linux Foundation project, and has no paid edition. It copies its data
  between nodes by itself. Jaeger can use it too.
- **What it costs:** memory. Loki on the reference uses about 0.6 GB as a single copy. OpenSearch gets at most 9.6 GB for
  everything together.
- **How it can be replaced later:** logs arrive through OpenTelemetry, so only the store behind it changes.

It is proven like every other service, on milestone 0's cluster: no record is lost when the store or a machine stops, a
backup can be restored, and everything that travels is encrypted.

## Questions that are closed

The maintainer asked on 2027-01-01 to close what can be closed. These are Claude's answers. Each can be changed, and
none of them blocks a later change.

| # | Question | Answer for the first release |
|---|---|---|
| 1 | Is koptes part of nautikon? | No, it stays its own tool. nautikon calls it for the temporary cluster, and Cluster API makes the rest |
| 2 | Is skepastes' hardening in it? | No. Later its image is one more to choose |
| 3 | Can it be installed without internet access? | No. It can be added later: the platform already has a registry of its own that mirrors the images it runs |
| 4 | How large a site is it for? | One Linux host with the three clusters, as large as the reference. Nothing larger is promised before it is tested |
| 5 | What about a site that won't delegate a DNS zone? | The installation works, because the machines ask the gateway for names. Only people's own computers need the rule. Without it, the site enters the names by hand, and nautikon lists them |
| 6 | Are machines served that can't be switched on remotely? | No, until there is such a site. This is about bare metal only |
| 7 | What does a site get that has nothing to integrate? | The reference's own part. The site file says which ones the site brings |

## Milestones

Each stops for the maintainer to look.

| # | Milestone | Proven by |
|---|---|---|
| 0 | In vibe-cluster: Cluster API builds a throwaway cluster from a ktistes image with Kubernetes 1.38, then the platform cluster | The reference's own gates pass, for every service, OpenSearch included |
| 1 | Site file and checks (N1, N2). Changes nothing on any machine | The whole reference described in one site file; each planted conflict is refused |
| 2 | The site's repository (N13), and the secrets it can't start without (a part of N10) | Two sites with different values are generated, and neither holds a value of the other or of the reference |
| 3 | Service machines and management cluster (N3, N5, N7, N8, N12) | One command on an empty host. Killed halfway, a second run finishes it |
| 4 | Storage and platform clusters (N4, N6) | The reference's gates pass. Every step a person takes is counted, planned or not |
| 5 | Teardown, backup, the rest of the secrets, release (N9, N10, N11, N14) | Everything is destroyed, then rebuilt from a downloaded release and a backup. |
| 6 | The stranger's test | A host that has never run the lab, with only the release and its documentation |

## Milestone 3: how it works

Started on 2027-01-01. These are Claude's choices, to look at with the result.

1. **nautikon runs on the Linux host itself,** as koptes does. The host is on every network of the clusters, so nautikon
   reaches each machine directly. It runs as an ordinary user who may use libvirt, and never asks for root.
2. **`nautikon apply` is a list of steps.** Each one looks whether its part is there and right, builds it if not, and looks
   again. So a second run goes on where the first one stopped, and nothing has to remember how far it got.
3. **It touches only its own.** A machine is nautikon's if its disks are in `host.images`. Another machine or network with the
   same name stops it before the first change.
4. **The gateway and the keeper are Ubuntu's release image,** pinned by its checksum. Their settings are files that nautikon
   writes over ssh. Only what changed is restarted. What they must not lose lies on a disk of its own.
5. **No machine is trusted at first sight.** nautikon makes its ssh key and the machines' host keys before they exist, in the
   folder of secrets.
6. **Power control is built in.** Cluster API wants to switch each machine on and off as it does with a real server. The
   lab uses a container with full rights over the host for that. nautikon gets a small service of its own instead, which
   knows only the site's machines.

| Part | What | Proven by |
|---|---|---|
| 3a | `nautikon doctor`: what the host lacks, with the command that helps | Each planted lack is found |
| 3b | The gateway: router, DHCP, DNS, time, git, images | A machine behind it uses each one. What it must not reach, it doesn't |
| 3c | The keeper: unsealing and alerts, and the watchdog on the gateway | A sealed store opens by itself. An alert arrives, and so does one about silence |
| 3d | Power control | The client that Tinkerbell uses switches a machine, and can't see another one |
| 3e | The temporary cluster, made by koptes, with the release's management part | Everything that Flux delivers is ready |
| 3f | The management cluster. It takes over itself, and the temporary one goes | No machine restarts while it changes hands |

After each part, the run is killed at a random point and started again. CI does this with real virtual machines: with the
service machines alone (`TestRealMachines`), and with everything, from an empty host to a management cluster that looks after
itself (`TestRealInstallation`). That takes ten minutes. Then all machines lose their power, and everything comes back.

How the keeper (3c) works:

- **OpenBao 2.7.4 and ntfy 2.41.0 run as plain programs,** each pinned by its checksum. nautikon downloads them on the host,
  as it does with Ubuntu's image. OpenBao 2.7 no longer has the storage `file`, so it uses `pebbledb`.
- **Everything that the keeper knows comes from the folder of secrets:** the key that opens the platform's store, the
  platform's token for it, the certificate, and the accounts of the alerts. So a lost keeper is made again without a backup.
  The keeper's own store is thrown away at every start and filled again with the same key, and still opens the platform's.
- **There are no shares to keep.** They would protect nothing, because whoever has the folder can make the keeper again. The key
  is only in the keeper's memory. After the keeper restarts, a person runs `nautikon apply` once, and until then the platform's
  store doesn't open if it restarts too. An alert says so. If only the program crashes, it comes back by itself.
- **People read the alerts** at `https://<site>-keeper.<zone>` with a password from the folder. The gateway lets them through to
  that address and port.
- **The watchdog is a part of nautikon** and runs on the gateway, or on the keeper if the site has no gateway. It reports a
  cluster that is silent for 10 minutes, one that was never heard in its first day, a keeper that doesn't open stores, and a
  certificate that ends soon. It tells people once a day until it is over, and then that it is over. If the site file names an
  address outside, it calls that every minute while people can be told. Only somebody outside can notice that the whole host is off.
- **It also brings the alerts of the storage and the management cluster to people.** Only the platform can do that by itself. In
  the reference, nobody hears of them.

How the power control (3d) works:

- **It is nautikon itself,** as a service of the user's own systemd on the host, so nobody has to be root. It goes on when the
  user logs out. It speaks Redfish, which Tinkerbell knows from real servers, and can only list the clusters' machines, say
  whether one is on, and switch it. The plan asks for a proof with the client that Tinkerbell uses: that is `test/bmclib`.
- **It knows a machine by its UUID.** So nobody can switch somebody else's machine that has got the same name.
- **Only the management cluster gets an answer,** and only with the password from the folder of secrets. Each `nautikon apply`
  asks from the gateway, which has to be refused. If a firewall on the host is in the way, nautikon says how to open it.
- **The clusters' machines start from their disk,** and from the network only once when the management cluster asks the power
  control for it, as with a real server. That is how Tinkerbell installs a machine, and does it again later. So an installed
  machine starts at once, also while the management cluster is down, and nobody else in its network can give it a system.
  The other way round, each start would take three to four minutes longer if nobody answers, because UEFI waits about a
  minute for each of its ways. They have no Secure Boot, because what Tinkerbell sends isn't signed. Once a machine is there,
  its disk stays, whatever happens to the machine.
- **An installation has to end with off and on** (3f: Tinkerbell's boot mode `customboot`). A virtual machine that restarts by
  itself keeps the order that it was turned on with, so it would ask the network once more. The reference starts the new
  kernel out of the old one instead, and for that it has to know the partitions of the image.
- **One gap is Tinkerbell's.** Up to 0.26.0 it doesn't check the certificate of a power control, so a machine in the same network
  that claims the host's address would get the password. The fix is on its main branch since 2026-12-09, and the client in it
  accepts nautikon's certificate and refuses another one (tried with bmclib 2.3.6). nautikon's first release takes a
  Tinkerbell with that fix. Its objects for the machines then also need `providerOptions.providers: [gofish]`, or it tries
  other protocols too, which check nothing. If there is no such release by then, a network filter of libvirt can refuse
  whoever claims the host's address.

How the temporary cluster (3e) works:

- **The site's git repository comes first.** If it is empty, `nautikon apply --release <folder>` fills it with one
  commit. After that it belongs to the people of the site, and nautikon only reads it. It can also be on a git server of the
  site's own, whose host key is then in the site file, because nautikon and Flux trust nobody at first sight.
- **Every node starts from an image that ktistes has built.** `image` in the site file names it, with its other files beside it.
  Without `image`, nautikon has ktistes build one, with the site's version of Kubernetes and what the release adds in
  `node-image/`. Another version or folder makes another image, and the gateway keeps each one under a name of its own,
  because Cluster API may still install a machine from it. Its disk has only 8 GiB, because each machine writes all of it when
  it is installed, and then makes its file system as large as its own disk. On a server of the site's own, nautikon only looks
  whether the image is there.
- **koptes makes the cluster** in the folder `temporary` in `host.images`: one machine, which is there for about an hour. It has
  the management cluster's ranges for pods and services, because these never leave a cluster. `nautikon doctor` counts no
  memory or room for it, because it is gone before the storage and the platform cluster need theirs.
- **Nobody has to choose its addresses.** It needs four, and takes the highest in the machines' network that nothing in the site
  file has. `nautikon check` names them.
- **It runs only what installs machines.** nautikon takes that from the release's own management cluster: Cluster API,
  Tinkerbell, and all that these need. Only three addresses differ. Nothing of it gets into the site's repository.
- **A cluster gets its network before Flux,** because Flux needs one. nautikon installs Cilium with the version and the settings
  from the repository, so that Flux takes it over without a change. It does so in a way that a second run can repeat after the
  first was killed. For that it downloads `kubectl` and `helm`, each pinned by its checksum.
- **Still to prove:** the real koptes and ktistes. As long as they are private, CI can't get them, and its test of a whole
  installation has stand-ins for these two.

How the management cluster (3f) works:

- **nautikon only describes it,** to Cluster API and Tinkerbell on the temporary cluster. They do the rest, as they do later
  for the other two clusters. Tinkerbell has a machine start from the network once, writes the image on its disk, and
  switches it off and on.
- **A machine finds everything for its first start on its own disk.** Tinkerbell puts it there together with the image. The
  other way would be a service that gives it to whoever asks, and the keys of the cluster are a part of it.
- **The network in which machines are installed has to be trusted all the same.** While Tinkerbell installs a machine, it
  tells all of that, unencrypted, to whoever names the address of the machine's network card. So only the site's own machines
  belong in the machines' network, and before milestone 4 the release has to keep the pods of the other clusters away from
  Tinkerbell.
- **nautikon installs a machine only if nobody has ever written anything on its disk.** It sees that by the size of the
  disk's file, also while the machine is on. In every other case it says how a person starts over, and changes nothing.
- **What Kubernetes stores is encrypted, all of it.** The keys of every cluster are in there. The key for that is in the
  folder of secrets, and the host gives it to the control planes. Cluster API never sees it.
- **Every machine has a small proxy** at `kubernetes:7443`, which knows all control planes. So the cluster's shared address,
  which kube-vip moves from one to another, isn't needed for a start from cold.
- **If an installation fails, nautikon has it tried again,** once in each run. If a machine only wasn't switched off or on, that
  takes seconds, so it gets four more tries. It needs them: up to 0.26.0 Tinkerbell sometimes loses track of its own work there.
- **The temporary cluster stops before it hands over,** for good. Then nautikon copies what it knows, with who owns what and
  who has set what. It compares both, and only then may the management cluster begin. So there are never two that look after
  the same machines, and nothing happens to the machines. If that stops anywhere, the next run goes on. Only at the end does
  koptes remove the temporary cluster.
- **Each controller of the management cluster has to say that it waits,** before it may begin. Now and then the one for
  Tinkerbell sees its part before it sees that the cluster is paused, and would look again only after ten minutes. Then nautikon
  takes its wrong note away, and it looks at once.
- **Cluster API installs every machine that isn't noted as installed,** and erases it with that. So nautikon looks at each of
  these notes before the management cluster may begin, and stops if one is missing.
- **nautikon gets into the cluster with a certificate that it makes itself** from the folder of secrets, and that ends after
  a day. `nautikon kubeconfig` prints one for a person. So nobody has to keep a file from the cluster.
- **Later runs look at it as at everything else:** whether it answers, has what the repository says, and has all its
  machines. First they start those that are off, because what the repository has waits for all of them. They don't change
  machines yet: that comes with milestone 4, where all clusters need it. If the site file has more or fewer machines than the
  cluster, nautikon says so and stops.
- **The control planes' certificates are valid for three years,** the longest that Cluster API allows. A control plane that
  is made again gets new ones.
- **An image is whole on a machine, or not there.** containerd notes that it has one before its files are on the disk. If the
  power went in the next half minute, what started from it failed for good, and said nothing. CI's test showed that, so every
  machine now uses containerd's option `image_pull_with_sync_fs`. For the images that a machine brings along, ktistes has to
  do the same, because they are loaded before nautikon's settings are there.
- **CI installs a cluster with one control plane,** because its computer hardly has enough memory for more. With three, the same
  test passed once on 2027-01-02. nautikon was killed six times on the way, and everything came back after the power cut.
- **Still to prove:** workers on real machines, which milestone 4 needs. In `TestRealControllers`, the real Cluster API and
  Tinkerbell install two of them, but the test plays the machines.

What the release asks of nautikon in parts that are still to come (its `clusters/machines.md` has the whole list):

- **The storage cluster's workers** need the labels `nautikon/san-role` (`lun`, `mds` or `object`) and `nautikon/san-tier`,
  and the taint `nautikon/san-storage=true:NoSchedule`.
- **The platform cluster's workers** need a card on the storage network, called `enp6s0`, and the label
  `nautikon/storage-network=true`. Without it, the driver for shared files never starts. They also need a disk of their own
  at `/opt/local-path-provisioner`, or a new installation deletes what is there. Those with data disks for Mayastor need the
  label `openebs.io/engine=mayastor` and 1024 huge pages of 2 MiB.
- **A machine that is switched off at times** needs the taint `nautikon/intermittent` (`NoSchedule`).
- **Keycloak's file with the users** carries the name of its realm. nautikon takes that name from the release's own
  `nautikon-realm.json`. The file comes with the rest of the secrets for OpenBao, in milestone 5.

## Milestone 4: how it would work

Not started. These are Claude's proposals, for the maintainer to approve.

1. **The same `nautikon apply` goes on.** Once the management cluster looks after itself, nautikon describes the storage cluster
   to it, and then the platform cluster. The management cluster installs their machines as it installed its own. It is also the
   one that changes them later.
2. **No disk is erased without a yes of its own.** `data: erase` in the site file is the intention, not the yes. Before nautikon
   writes the first byte, it shows the disk's model, size and serial number, and what is on it, and a person types the disk's
   name. For a run without a person there is `--erase <path>`. A disk with `data: keep`, and one that a machine has had
   before, is never erased.
3. **Erasing needs no root.** An ordinary user may not open a disk, but may give it to a virtual machine. So a small one without
   a network writes the zeros, and reads the whole disk again. For a fast disk of 2 TB that takes about an hour. If it is
   stopped, the next run goes on.
4. **What a machine is for, it knows from its first start:** labels, taints, huge pages, its card in the storage network, and
   its data disk. Nobody has to add anything to it later, and a machine that is installed again is the same as before.
5. **nautikon fills the platform's store of secrets once,** from the folder of secrets, with a pass that ends after ten minutes.
   The store makes itself ready at its first start, and nobody ever gets a root token.
6. **A changed site file changes the machines,** one after the other: more or fewer of them, and other sizes. A single control
   plane can't be replaced without the cluster being away, so nautikon says so and waits for a yes.

| Part | What | Proven by |
|---|---|---|
| 4a | Erasing disks | Without a yes, nothing is written. Afterwards every byte reads zero. Another disk is never touched |
| 4b | Machines with disks, a card in the storage network, huge pages, labels and taints | Each machine has what its role needs, and no disk is in two of them |
| 4c | The storage cluster | Everything that Flux delivers is ready. A machine that is installed again finds its data |
| 4d | The platform cluster, and its store of secrets | The reference's gates pass |
| 4e | Changing machines | A service goes on while its machines change |

CI's computer has room for a small storage cluster next to the management cluster, with one machine of each kind. The whole
release needs a larger computer, and the maintainer decides which one.

Layout, lint rules, CI and releases are the same as in the other four tools.
