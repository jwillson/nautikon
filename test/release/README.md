# A small release for a test

`TestRealInstallation` in `internal/cli` builds a management cluster from this release, and has to see that nautikon, Cluster API
and Tinkerbell work together. It has what installs machines, and nothing else. All of it is public: the charts come from their
registries, and the test adds the files that other projects publish (`internal/cluster/clustertest/release.go` has the list).
