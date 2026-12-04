# ocloud-cli

`ocloud` is a command line tool for [Red Hat O-Cloud Manager](https://github.com/openshift-kni/oran-o2ims).

It inspects an O-Cloud Manager installation on an OpenShift hub and, in later
releases, will onboard servers, validate ClusterTemplates and provision
clusters through ProvisioningRequests.

## Build

```sh
make build
./ocloud version
```

## Commands

### `ocloud version`

Prints the build version. It works offline.

```sh
ocloud version
ocloud version -o json
```

### `ocloud hub info`

Reports the state of the O-Cloud Manager installation on the hub:

- the O-Cloud Manager ClusterServiceVersion, its phase and the version profile
  ocloud selects for it
- the ACM and MCE ClusterServiceVersions, when installed
- the O-Cloud Manager operand pods in `oran-o2ims`
- the O-Cloud `Inventory` custom resource

```sh
ocloud hub info --kubeconfig ~/.kube/config
ocloud hub info --ca-file /path/to/hub-ca.pem -o json
```

A partially installed hub still produces a report: a missing component is
shown as not found and a warning is written to stderr. The command exits
non-zero only when the API server cannot be reached.

### `ocloud infra`

Manages the O-Cloud hierarchy from one `lab.yaml` (see
[examples/lab.yaml](examples/lab.yaml)):

```yaml
location:
  name: example-location
  description: Example lab location
  address: 1 Example Way, Example City
site:
  name: example-site
pool:
  name: example-pool
```

```sh
ocloud infra apply -f lab.yaml --dry-run
ocloud infra apply -f lab.yaml
ocloud infra list
ocloud infra delete -f lab.yaml --confirm
```

`apply` creates or updates the Location, OCloudSite and ResourcePool in that
order and reports `created`, `updated` or `unchanged` per object. `delete`
removes them in reverse order and refuses without `--confirm`. All three
commands accept `--namespace` (default `oran-o2ims`); a `namespace:` key in
the file overrides it.

## Connection flags

Every command accepts:

| Flag | Meaning |
|---|---|
| `--kubeconfig` | Path to the kubeconfig. Defaults to `$KUBECONFIG`, then `~/.kube/config`. |
| `--context` | Kubeconfig context to use. |
| `--ca-file` | PEM CA bundle to use instead of the kubeconfig's certificate authority. |
| `-o, --output` | `table` (default), `yaml` or `json`. |

There is no `--insecure` flag: hubs with a custom serving certificate are
reached with `--ca-file`.

## Required permissions

`hub info` needs:

```text
get,list  clusterserviceversions.operators.coreos.com
          subscriptions.operators.coreos.com
get,list  inventories.ocloud.openshift.io  (namespace oran-o2ims)
list      pods                            (namespace oran-o2ims)
```

Cluster-wide read access to CSVs improves detection when a component is
installed outside its default namespace; without it the command degrades to
warnings.

## Development

```sh
make test            # unit tests with the race detector
make lint            # golangci-lint
make check-coverage  # fails below 80%
make check-fixtures  # fails if examples carry lab data or credentials
make smoke           # offline build and version check
```

Examples and documentation use RFC 5737 addresses (`192.0.2.0/24`,
`198.51.100.0/24`, `203.0.113.0/24`) and `example.com` only. `make
check-fixtures` enforces this in CI.

## License

Apache License 2.0. See [LICENSE](LICENSE).
