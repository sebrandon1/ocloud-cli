# ocloud-cli

`ocloud` is a command line tool for [Red Hat O-Cloud Manager](https://github.com/openshift-kni/oran-o2ims).
It inspects the installation on an OpenShift hub, onboards bare-metal servers,
validates ClusterTemplates, provisions clusters through ProvisioningRequests,
and talks to the O2 IMS REST APIs.

## Install

[Releases](https://github.com/sebrandon1/ocloud-cli/releases) carry tarballs
for linux and macOS, amd64 and arm64, with a `SHA256SUMS` beside them:

```sh
VERSION=v0.0.10  # the release you downloaded
tar xzf "ocloud_${VERSION}_linux_amd64.tar.gz"
./ocloud version
```

Or build from source with the Go toolchain:

```sh
go install github.com/sebrandon1/ocloud-cli/cmd/ocloud@latest
```

That path exists from v0.0.3 on. In a checkout, `make install` does the same from your working tree.

## Build

For working on the repository:

```sh
make build
./ocloud version
```

## What it covers

| Group | What it does |
|---|---|
| [`hub`](docs/commands.md#hub) | Install state, pre-flight checks, serving CA, the Inventory CR |
| [`infra`](docs/commands.md#infra) | The O-Cloud hierarchy: Location, OCloudSite, ResourcePool |
| [`server`](docs/commands.md#server) | Bare-metal hosts: add, import, inspect, remove; BMC power over Redfish |
| [`template`](docs/commands.md#template) | Write and check values files; scaffold, validate, bump and inspect ClusterTemplates |
| [`provision`](docs/commands.md#provision) | Create, watch and debug ProvisioningRequests; day-2 changes |
| [`ztp`](docs/commands.md#ztp) | Back up, tear down, power off and restore a GitOps ZTP spoke |
| [`spoke`](docs/commands.md#spoke) | Write a spoke's admin kubeconfig |
| [`verify`](docs/commands.md#verify) | Prove O-Cloud Manager manages the cluster, and check ACM metrics |
| [`nar`](docs/commands.md#nar) / [`node`](docs/commands.md#node) | NodeAllocationRequests and AllocatedNodes |
| [`hwprofile`](docs/commands.md#hwprofile) / [`firmware`](docs/commands.md#firmware) | BIOS and firmware profiles, FirmwareCatalogs (5.x) |
| [`lab`](docs/commands.md#lab-lab-only) | Lab-only DNS and extra-IP workarounds |
| [`test`](docs/commands.md#test) | Provision a cluster from a values file, check every phase, and delete it again; clean up leftovers |
| [`qe`](docs/commands.md#qe) | Set up, check and tear down a hub for the eco-gotests O-RAN suite, and write its env |
| [`o2`](docs/commands.md#o2) | The O2 IMS APIs: inventory, clusters, provisioning, alarms, artifacts |
| [`version`](docs/commands.md#version) | Build version |

## Quick start

```sh
ocloud hub ca fetch --out ./hub-ca.pem      # review the fingerprints first
ocloud() { command ocloud --ca-file "$PWD/hub-ca.pem" "$@"; }
ocloud hub doctor
ocloud template scaffold -f ./values.yaml --apply
ocloud template validate <namespace>/<name>.<version> --wait
ocloud provision create -f ./provision-values.yaml
ocloud provision status --watch
ocloud verify cluster <cluster> --node-ip <node-ip>
```

The `values.yaml` and `provision-values.yaml` the block reads are copies of
[`examples/template-values.yaml`](examples/template-values.yaml) and
[`examples/provision-values.yaml`](examples/provision-values.yaml). Edit the
copies, not the examples.

Add `-v` to any command to trace the requests it makes on stderr, as
`kubectl`-style lines (`→ get provisioningrequests <uuid>`), with repeats
collapsed to `(xN)`.

[The walkthrough](docs/walkthrough-sno.md) is the full path, starting with the
hardware and ending with a teardown.

## Documentation

| Doc | Contents |
|---|---|
| [Walkthrough](docs/walkthrough-sno.md) | An SNO provisioned through O-Cloud Manager, step by step |
| [Command reference](docs/commands.md) | Every command, what it prints, and what it refuses |
| [Configuration](docs/configuration.md) | Connection flags, version profiles, O2 tokens, permissions, live tests |
| [CI](docs/ci.md) | What a pull request runs, the coverage gates, and how to run them locally |

## Development

The coverage gates are 95% overall and 85% per package; a package that cannot
be covered goes in
[`hack/coverage-floor-exceptions.txt`](hack/coverage-floor-exceptions.txt)
with a reason. `make coverage-funcs` lists the functions still under 100%, so a
new function can be driven to full coverage before the gate has to catch it.
`ocloud.Upsert` is the one create/update path for simply mutable objects;
objects that refuse a change (validated templates) or need a three-way merge
keep their own logic.

```sh
make test            # unit tests with the race detector; writes coverage.out
make lint            # golangci-lint
make check-coverage  # test once, then enforce both coverage gates
make check-fixtures  # fails if examples carry lab data or credentials
make smoke           # builds, then version, help and completion checks
make smoke-test      # the offline checks, then a CRUD loop on a KinD cluster
make dist VERSION=ci # cross-compile the release assets
```

What runs on a pull request, and how to reproduce each step, is in
[CI](docs/ci.md).

Examples and documentation use RFC 5737 addresses (`192.0.2.0/24`,
`198.51.100.0/24`, `203.0.113.0/24`) and `example.com` only. `make
check-fixtures` enforces this in CI.

Never put lab or customer infrastructure details in commits, PR descriptions
or issue comments: no hostnames, IP addresses, cluster names or internal
domains. Describe a test run as "a 4.22.3 lab hub", not by its name. The
same rule applies to files, where
[`hack/check-fixtures.sh`](hack/check-fixtures.sh) enforces it.

## License

Apache 2.0; see [LICENSE](LICENSE).
