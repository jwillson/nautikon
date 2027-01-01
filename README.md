# nautikon
opinionated kubernetes platform stack, tailored for hpc/ml/ai

**Early work.** nautikon can read and check the description of a site, and make its git repository. It can't build one yet. [PLAN.md](PLAN.md) says
what comes next.

## Try it

You need Go 1.27. In a clone of this repository:

```sh
go build ./cmd/nautikon
./nautikon init    # writes site.yaml, an example with comments
./nautikon check   # checks it, and lists the disks that building would erase
```

Neither command changes anything on a machine, and `init` never overwrites a file. `check` reports every mistake with
its line. It reads only the file: whether a disk exists, or has two names, only the host knows.

## A site's git repository

`nautikon render --site site.yaml --release <folder> --to <new folder>` copies `clusters/` and `platform/` from a
release and adds `site/`, which holds all the site's values as variables such as `${SITE_ZONE}`. Flux puts them in.
It also
writes `clusters/<cluster>/seed/gitrepository.yaml`, which tells Flux where the repository is.
`render` refuses a release that needs a value the site file doesn't give, and never writes into a folder that exists.
There is no release yet.

Every disk in the file says what happens to its data, `erase` or `keep`.
