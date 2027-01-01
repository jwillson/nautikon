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
| koptes | That image and a `cluster.yaml` | A kubeadm cluster of virtual machines on one Linux host | Yes, for the temporary cluster (question 1) |
| skepastes | That image | A hardened image, and the evidence | Later, as another image to choose (question 2) |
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

**What stays with a person:** the shares that unseal the keeper, the site's signing key, its one DNS rule, and the
yes to every erased disk.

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
3. **The first release carries the distilled services.** The rest is optional. The log store is to be chosen together
   with vibe-cluster, because Loki's licence (AGPL) breaks the project's own rule.
4. **Kubernetes: the version that all the services work with, starting from the latest stable.** "let's start with the
   latest stable, testing the services on it and make them work, reporting any upstream bugs with associated fixes as
   needed". On 2027-01-01 that is 1.38.0, supported until 2028-02-28. If a service can't be made to work on it, the
   maintainer decides what gives.
5. **Logging may use at most 9.6 GB of memory**, counted as the sum of its limits.
6. **Audit logs are kept for 90 days** by default, and a site can change that.
7. **Log searches aim for** under 2 seconds for everyday ones, and under 30 seconds for one string in 30 days. These are
   targets and not pass marks: "let's keep this a bit flexible".
8. **koptes learns fixed addresses**, so that it can make the temporary cluster on the site's own network.

## The log store

Still open. vibe-cluster compared the candidates on paper in September 2026, put OpenSearch ahead, and planned
measurements that have not been made. The test is now agreed: OpenSearch against VictoriaLogs, with OpenSearch as
the default (maintainer, 2027-01-01). Its written plan, for a
throwaway cluster, is approved too, and it runs after 2027-01-08.

The starting point is Loki on the reference, measured by vibe-cluster over the four whole days 28 to 31 December 2026:
0.57 GB of memory on average and 0.62 GB at most, as a single copy, for 7.8 GB and 8.4 million records a day.

| | OpenSearch | VictoriaLogs |
|---|---|---|
| Licence | Apache-2.0 | Apache-2.0, with a paid edition |
| Owner | A Linux Foundation project | One company |
| Only in the paid edition | Nothing | Client certificates (mTLS), automatic certificates. Planned there: limits and statistics per tenant |
| Cost to run | Heavy (Java) | Light, by its reputation; to be measured |
| Perses can show it | Log lines | Log lines, and counts over time |
| Surviving a lost node | To be tested | Two complete copies, fed side by side; a broken node is restored from backup |
| Where logs live | Disk; can also upload every index to object storage, and search old logs there. To be tried with RustFS | Disk only; object storage is an open, unmerged change |

The paid edition's contents were unknown in September, and that was the main argument against VictoriaLogs. They are
now published ([list](https://docs.victoriametrics.com/victoriametrics/enterprise/),
[roadmap](https://docs.victoriametrics.com/victorialogs/roadmap/), read 2027-01-01).

Logs are collected through OpenTelemetry either way, so the store can be replaced later.

## Questions for the maintainer

None of these holds up milestones 0 and 1.

1. **Is koptes part of nautikon?** Proposal: it stays its own tool. nautikon calls it for the temporary cluster, and
   Cluster API makes the rest.
2. **Is skepastes' hardening in the first release?** Proposal: no.
3. **Must it install without internet access?** No proposal. It decides what a release contains (N11).
4. **How large a site is it designed for?** No proposal. The reference is one host.
5. **What about a site that won't delegate a DNS zone?** No proposal.
6. **Is a site served whose machines can't be switched on remotely?** This matters for bare metal, so not for the first
   release. Proposal: not until there is such a site.
7. **What does a site get that has nothing to integrate?** Proposal: our own default for each part, the same one the
   reference runs, and the site file says which parts the site brings itself.

## Milestones

Each stops for the maintainer to look.

| # | Milestone | Proven by |
|---|---|---|
| 0 | In vibe-cluster: Cluster API builds a throwaway cluster from a ktistes image with Kubernetes 1.38, then the platform cluster | The reference's own gates pass, for every service |
| 1 | Site file and checks (N1, N2). Changes nothing on any machine | The whole reference described in one site file; each planted conflict is refused |
| 2 | The site's repository (N13), and the secrets it can't start without (a part of N10) | Two sites with different values are generated, and neither holds a value of the other or of the reference |
| 3 | Service machines and management cluster (N3, N5, N7, N8, N12) | One command on an empty host. Killed halfway, a second run finishes it |
| 4 | Storage and platform clusters (N4, N6) | The reference's gates pass. Every step a person takes is counted, planned or not |
| 5 | Teardown, backup, the rest of the secrets, release (N9, N10, N11, N14) | Everything is destroyed, then rebuilt from a downloaded release and a backup. |
| 6 | The stranger's test | A host that has never run the lab, with only the release and its documentation |

Layout, lint rules, CI and releases follow the proposal shared by the five tools, once approved.
