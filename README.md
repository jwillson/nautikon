# nautikon
opinionated kubernetes platform stack, tailored for hpc/ml/ai

**Early work.** nautikon can read and check the description of a site. It can't build one yet. [PLAN.md](PLAN.md) says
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

Every disk in the file says what happens to its data, `erase` or `keep`.
