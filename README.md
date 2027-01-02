# nautikon
opinionated kubernetes platform stack, tailored for hpc/ml/ai

**Early work.** nautikon can read and check the description of a site, and make its git repository. It can't build one yet. [PLAN.md](PLAN.md) says
what comes next.

## Try it

nautikon runs on the Linux host that will have all the virtual machines, with an x86-64 processor. You need Go 1.27. In a
clone of this repository:

```sh
go build ./cmd/nautikon
./nautikon init     # writes site.yaml, an example with comments
./nautikon check    # checks it, and lists the disks that building would erase
./nautikon doctor   # says what this host lacks to build it, and the commands that help
```

None of them changes anything on the host, and `init` never overwrites a file. `check` reports every mistake with its line,
and reads only the file. `doctor` looks at the host: programs, memory, room, networks, and whether each disk in the file is
there and not in use.

## A site's git repository

`nautikon render --site site.yaml --release <folder> --to <new folder>` copies `clusters/` and `platform/` from a
release and adds `site/`, which holds all the site's values as variables such as `${SITE_ZONE}`. Flux puts them in.
It also writes `clusters/<cluster>/seed/gitrepository.yaml`, which tells Flux where the repository is, and
`own/platform/`, an empty place for what the site adds by itself. `render` refuses a release that needs a value the site
file doesn't give, and never writes into a folder that exists.
There is no release yet.

`nautikon secrets --site site.yaml --to <folder>` makes the secrets that such a repository needs, and
`render --secrets <folder>` puts them in. It needs the program [sops](https://github.com/getsops/sops), 3.13 or later.
The folder holds:

- `keys/`: a key for each cluster that reads secrets, and ssh keys. **Only these must stay secret.** Keep a copy of the folder in a safe
  place: without the keys, nobody can read the site's secrets again.
- `site/`: the files for the repository. The secret ones are encrypted, each for the one cluster that needs it.

Run it again after an update: it makes only what is missing, and never changes what is there. Some files can't be made
before the site has its service machines. `render` lists the ones that are still missing.

`nautikon update` brings a repository that is in use to a new release or a changed site file. It compares three things:
what the old release gave, what the repository has now, and what the new release gives. If a file that has to change was
changed by hand, it shows the difference and stops. It never touches `own/` or a secret that is there, and it
commits nothing, so `git diff` shows everything that it did.

Every disk in the file says what happens to its data, `erase` or `keep`.
