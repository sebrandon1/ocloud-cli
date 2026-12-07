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

### `ocloud server`

Onboards bare-metal hosts from `servers:` entries in the same `lab.yaml`:

```yaml
servers:
  - name: example-server-1
    description: Example compute host
    serverType: example-type
    bootMACAddress: 02:00:00:00:00:01
    bootInterface: ens3f0
    bmc:
      address: redfish-virtualmedia+https://192.0.2.10/redfish/v1/Systems/1
      credentialsFile: bmc-credentials.yaml   # YAML username + secret, mode 600
      insecureTLS: true
    network:                                   # optional inspection network
      nodeIP: 192.0.2.10
      prefixLength: 24
      gateway: 192.0.2.1
      dns: [192.0.2.2]
```

```sh
ocloud server add -f lab.yaml --dry-run
ocloud server add -f lab.yaml
ocloud server list --pool example-pool
ocloud server show example-server-1
ocloud server inspect-wait example-server-1
ocloud server remove -f lab.yaml --confirm
ocloud server import --from-clusterinstance cluster-a/my-cluster --pool example-pool
```

`server add` ensures the pool namespace, the BMC credentials Secret, the
preprovisioning network data Secret (when `network` is set) and the
BareMetalHost, reporting `created`/`updated`/`unchanged` for each. The BMH is
created with `online: false`; O-Cloud Manager drives power during
provisioning. It refuses a server whose BMC (same endpoint and Redfish
system) already belongs to another BareMetalHost, typically a GitOps ZTP
spoke that still owns the host: tear that down first. `server remove` refuses to delete a host that is provisioning,
provisioned or deprovisioning — deprovision the cluster first.

`server inspect-wait` waits for the host to reach `available`, then prints its
HardwareData: CPU, RAM, disks (with their stable `/dev/disk/by-path` name, size
and whether they are rotational) and NICs. Use the by-path name for
`rootDeviceHints.deviceName` on hosts with more than one disk.

`server import` copies the nodes of an existing ClusterInstance (BMC address,
credentials, boot MAC and nmstate) into the target pool.

### `ocloud server bmc`

Talks to a server's BMC over Redfish using the address and credentials stored
on its BareMetalHost:

```sh
ocloud server bmc ping example-server-1
ocloud server bmc power example-server-1 --state on
ocloud server bmc power example-server-1 --state off --confirm
ocloud server bmc power example-server-1 --state reset --force --confirm
```

`ping` checks that the BMC answers Redfish and reports its version and power
state. `power` sends a `ComputerSystem.Reset`: `on` needs no confirmation;
`off` and `reset` require `--confirm` and are graceful unless `--force` is
given (`ForceOff`/`ForceRestart`). `--dry-run` prints the reset type without
sending it. Use `--bmc-insecure-tls` for a self-signed BMC certificate.

### `ocloud template`

Renders everything a ClusterTemplate needs from one values file (see
[examples/template-values.yaml](examples/template-values.yaml)):

- the template namespace and the `pull-secret`
- the `ztp-<template-namespace>` namespace. O-Cloud Manager writes each
  cluster's policy ConfigMap there even without policies, and provisioning
  fails if it is missing.
- the ClusterInstance defaults ConfigMap, with the required
  `extraLabels.ManagedCluster.cluster-version` label
- the policy template defaults ConfigMap
- the ClusterTemplate and its parameter schema

```sh
ocloud template scaffold -f values.yaml --ocm-version 4.22   # print (secrets redacted)
ocloud template scaffold -f values.yaml --out rendered/      # files, mode 600
ocloud template scaffold -f values.yaml --dry-run            # compare with the hub
ocloud template scaffold -f values.yaml --apply
```

`topology` is `sno`, `compact` (3 control-plane nodes) or `std` (plus
workers). The node layout follows the O-Cloud Manager release: a top-level
`nodes` list on 4.22, `nodeGroups` on 5.1. With `--apply` or `--dry-run` the
release is read from the hub.

The defaults ConfigMaps are named after the template version. O-Cloud
Manager makes them immutable once the template is validated, so `scaffold`
refuses to change a validated template or its ConfigMaps. Render a new
`version` instead.

Managing templates on the hub:

```sh
ocloud template list
ocloud template show example-sno-v4-22/example-sno.v4-22-1
ocloud template schema example-sno-v4-22/example-sno.v4-22-1
ocloud template validate example-sno-v4-22/example-sno.v4-22-1 --wait
ocloud template bump example-sno-v4-22/example-sno.v4-22-1 --to-version v4-22-2 \
  --release 4.22.2 --image-set img4.22.2-x86-64-appsub --cluster-version v4-22-2
```

`validate` checks what O-Cloud Manager's validation and provisioning depend
on, then (with `--wait`) waits for the `ClusterTemplateValidated` condition:

| Check | Fails when |
|---|---|
| cluster instance defaults | the ConfigMap is missing or its `clusterinstance-defaults` key is not a YAML map |
| cluster-version label | `extraLabels.ManagedCluster.cluster-version` is not set |
| image set version | the ClusterImageSet version (its `releaseTag` label, else the image tag) is not exactly `spec.release` |
| release image | the registry says the release image no longer exists. It is checked with the template's pull secret; an unreachable registry is only a warning |
| policy template defaults | the ConfigMap is missing |
| policy namespace | `ztp-<namespace>` is missing |

`--skip-image-check` skips the registry. `bump` copies the template and its
defaults ConfigMaps to a new version, since validated defaults are immutable.

## provision

Create and follow ProvisioningRequests:

```sh
ocloud provision create -f examples/provision-values.yaml --dry-run
ocloud provision create -f examples/provision-values.yaml
ocloud provision list
ocloud provision status                 # the only request on the hub
ocloud provision status <uuid> --watch  # until fulfilled
```

`create` requires the ClusterTemplate to be validated and checks
`templateParameters` against its `templateParameterSchema` locally. The
request name is a UUID. It comes from `uuid` in the values file, or the
existing request for the same cluster, or `.ocloud/state.yaml` next to the
values file, or it is newly generated and saved there. Re-running `create`
is safe, and a request whose spec differs from the file is refused.

`status` shows on one screen:
- the phase and every condition
- each allocated node with its BareMetalHost and hostname
- the NodeAllocationRequest and ClusterInstance conditions
- the AgentClusterInstall state and percentage
- the Agents (found by label in the pool namespace)
- the ManagedCluster's availability and its `templateId` label

`--watch` prints a line whenever progress changes. It exits 0 once the
request is fulfilled. O-Cloud Manager retries a failed request by itself once
the cause is fixed, for example a missing `ztp-<namespace>`, so `--watch`
exits 1 only after the request has stayed failed for `--grace` (default 15m).

Deleting a request deletes the cluster O-Cloud Manager built for it, so it
needs `--confirm`:

```sh
ocloud provision delete <uuid> --dry-run          # the request and the hosts it would release
ocloud provision delete <uuid> --confirm --wait   # until the hosts are available again
```

Nothing is forced; O-Cloud Manager's finalizer does the cleanup.

`provision logs [uuid] [--since 24h]` prints the log lines that mention the
request (its UUID, cluster name, BareMetalHosts or hostnames) from the
O-Cloud Manager controller, the hardware manager, the BareMetalHost operator
and Ironic, each prefixed with pod/container.

## ztp

Free the hosts a GitOps ZTP spoke holds, so O-Cloud Manager can provision
them, and be able to undo it:

```sh
ocloud ztp backup <cluster> --out ./backup
ocloud ztp teardown <cluster> --dry-run
ocloud ztp teardown <cluster> --confirm --wait
ocloud ztp power-off <cluster> --backup ./backup --confirm
ocloud ztp restore <cluster> --backup ./backup
```

| Command | What it does |
|---|---|
| `backup` | Saves the ClusterInstance, its pull and BMC Secrets, the BareMetalHosts, the ManagedCluster and the Argo CD Applications that manage the cluster (auto-detected, or `--argo-app`). Files are mode 600 in a mode 700 directory; they hold credentials, so keep them out of git. |
| `teardown` | Turns off Argo CD auto-sync and checks it stayed off, then deletes the ClusterInstance and ManagedCluster. Needs `--confirm`. Nothing is forced. The Application then shows `OutOfSync`: expected, do not sync it. |
| `power-off` | Force-off every node of the backed-up cluster through its BMC (`ComputerSystem.Reset` `ForceOff`). Touches only those systems, since a shared endpoint such as sushy-tools may serve other labs. Needs `--confirm`. |
| `restore` | Puts back the sync policy from the backup, so git rebuilds the spoke. `--automated` fills in automated sync with prune and self-heal for a backup taken after sync was already off. |

Deleting the ClusterInstance leaves the old nodes running, and they keep
holding the old API and ingress VIPs. Power them off before reusing their DNS
names, or a new cluster reusing them reaches the old API and its ManagedCluster
import fails on the API certificate.

## spoke and verify

```sh
ocloud spoke kubeconfig example-sno --out ./example-sno.kubeconfig
ocloud spoke kubeconfig example-sno --out ./example-sno.kubeconfig --server-ip 192.0.2.10
ocloud verify cluster example-sno --node-ip 192.0.2.10 --console-ca ./router-ca.pem
ocloud verify metrics example-sno --token "$TOKEN" --baremetal
```

`spoke kubeconfig` writes the `<cluster>-admin-kubeconfig` Secret from the hub at
mode 600 and never prints it. `--server-ip` points it at a node IP and keeps
`tls-server-name` on the API DNS name, so the certificate is still checked
against that name. This keeps working when DNS or the VIPs are wrong,
without weakening TLS.

`verify cluster` prints PASS/WARN/FAIL with evidence and exits non-zero on any
FAIL:
- the ManagedCluster has the operator-set `templateId` label and `Available=True`
- every BareMetalHost of the cluster is `provisioned` and not marked detached.
  The hosts are found through the ProvisioningRequest's AllocatedNodes,
  because O-Cloud Manager keeps its BareMetalHosts in the resource pool's
  namespace
- `api.<cluster>.<baseDomain>` and `--node-ip` serve the same certificate
  (`notBefore` and issuer), which catches a stale VIP still pointing at an
  old cluster. `--api-host` overrides the name
- the console route answers at
  `console-openshift-console.apps.<cluster>.<baseDomain>` (or `--console-url`).
  A certificate this machine does not trust is a WARN with a hint to pass
  `--console-ca` with the router CA

`verify metrics` queries ACM Observability's `rbac-query-proxy` with your
token for series with `cluster="<cluster>"`, and with `--baremetal` for
`baremetal_*` hardware sensor series (none is a warning: a host is probably
detached).

## hub doctor

```sh
ocloud hub doctor
ocloud hub ca fetch --out ./hub-ca.pem   # then use --ca-file ./hub-ca.pem
```

`hub doctor` prints OK/WARN/FAIL with a one-line hint and exits non-zero on
any FAIL. It checks:
- the O-Cloud Manager version has a profile
- its operand pods are ready (finished cleanup Jobs are ignored)
- the required CRDs are served
- Ironic's Prometheus exporter and the provisioning network mode
- every ClusterImageSet's release image is still pullable with the hub's
  `openshift-config/pull-secret`, reporting pruned nightlies
- which Argo CD Applications manage ClusterInstances
- BareMetalHosts that share a BMC address
- ACM Observability and the metric allowlist

`--skip-image-check` skips the registry lookups.

`hub ca fetch` collects the certificate chain the API server presents, writes
it at mode 600, and prints its SHA-256 fingerprints so you can compare them
with the cluster's own values before using the file with `--ca-file`. It is
how a hub with a custom serving certificate is used without an
insecure-TLS flag.

## nar and node

```sh
ocloud nar list [--cluster NAME]
ocloud nar show <request>
ocloud node list [--nar <request>]
ocloud node show <allocated-node>
```

`nar` shows each NodeAllocationRequest's cluster, site, Provisioned condition
and the nodes it allocated (from `status.properties.nodeNames`, else its
AllocatedNodes). `node` shows each AllocatedNode's group, the BareMetalHost
behind it (`hwMgrNodeNs`/`hwMgrNodeId`), hostname, hardware profile and
conditions. BMC addresses are printed with any embedded credentials removed.

`provision status` uses the same readers for its Nodes section.

## hub inventory

```sh
ocloud hub inventory show
ocloud hub inventory set --dry-run --smo-url https://smo.example.com
ocloud hub inventory set --oauth-client-secret smo-client --ca-bundle-configmap o2ims-custom-ca-certs
ocloud hub inventory wait-ready
```

`show` prints the SMO registration (URL, OAuth URL and client secret name),
ingress host, CA bundle, per-server settings, readiness and the status
conditions. The spec only ever holds Secret *names*, never content.

`set` patches only the fields given (`--smo-url`, `--oauth-client-secret`,
`--ca-bundle-configmap`, `--ingress-host`) and prints each change first.
`--dry-run` writes nothing.

`wait-ready` polls until the Inventory reports ready (the `*Available`
conditions), printing reason changes as they happen.

## hwprofile and firmware

```sh
ocloud hwprofile list
ocloud hwprofile show example-sno
ocloud hwprofile apply -f examples/hardwareprofile-4.22.yaml --dry-run
ocloud hwprofile delete example-sno --confirm
ocloud firmware catalog list      # 5.x only
ocloud firmware catalog show dell-xr8620t
```

`hwprofile` manages BIOS settings and firmware:
- `show` lists which ClusterTemplates' cluster-instance defaults and which
  AllocatedNodes reference the profile
- `apply` validates first (`spec.bios` present, firmware URLs absolute, no
  duplicate firmware components, no catalog images combined with inline
  firmware), then creates or updates
- `delete` refuses while anything still uses it

`examples/hardwareprofile-4.22.yaml` (inline firmware) and
`examples/hardwareprofile-5.1.yaml` (FirmwareCatalog references) show both
shapes; a test validates them.

`firmware catalog` reads the `FirmwareCatalog` CRD, which exists only in
O-Cloud Manager 5.x. On 4.22 the command says so and exits non-zero.

## provision day-2

```sh
ocloud provision update <uuid> -f params.yaml --dry-run
ocloud provision update <uuid> -f params.yaml --watch
ocloud provision upgrade <uuid> --template-version v4-22-2 --watch
ocloud provision hwprofile-change <uuid> --node-group controller --hwprofile example-sno --watch
```

- **`update`** diffs `templateParameters` (dotted paths, list indexes
  included), warns when a rendered request would have its cluster instance
  parameters rejected, and patches only what is given.
- **`upgrade`** moves `spec.templateVersion` to another ClusterTemplate
  version, which must exist and be validated, and with `--watch` waits for
  `UpgradeCompleted`.
- **`hwprofile-change`** sets `spec.hwProfile` on each AllocatedNode of the
  node group, which must name an existing HardwareProfile, and with `--watch`
  waits for each node's `Provisioned` condition to be reported again.

Every command takes `--dry-run`, which prints the diff and writes nothing.
`--watch` exits non-zero when the condition reports `Failed`, with the same
grace-free semantics as `provision status --watch` (these conditions only
appear after the patch, so no grace is needed).

## lab (lab-only)

```sh
ocloud lab dns-check --cluster example-sno --domain example.com --node-ip 192.0.2.10
ocloud lab extra-ips --cluster example-sno --ips 192.0.2.10,192.0.2.11            # print
ocloud lab extra-ips --cluster example-sno --ips 192.0.2.10 --day0                # extra-manifest ConfigMap
ocloud lab extra-ips --cluster example-sno --ips 192.0.2.10 --apply --wait        # one reboot
```

These are lab workarounds for DNS records written for a multi-node install.
**The clean fix is proper DNS records for the SNO.**

`dns-check` resolves `api`, `api-int` and the console name and judges them:
- with `--node-ip`, each must point at the node, since an SNO has no VIPs
- the certificate on the name is compared with the node's, which catches an
  old load balancer still holding the VIP

`extra-ips` renders a master MachineConfig whose oneshot unit runs after
`ovs-configuration.service` and re-adds each address as a /32 on `br-ex`
with `arping`, because OVN-Kubernetes drops non-primary addresses after
install. `--day0` prints the ConfigMap for the template's
`extraManifestsRefs`; `--apply` creates the MachineConfig on the spoke and
waits for the `master` pool.

## o2 (parts 1–2: inventory, clusters, provisioning, alarms)

```sh
ocloud o2 login --endpoint https://o2ims.apps.example.com --service-account oran-o2ims/o2-client
ocloud o2 login --endpoint https://o2ims.apps.example.com --token "$TOKEN"
ocloud o2 pools
ocloud o2 resources [--pool ID]
ocloud o2 resource-types
ocloud o2 locations
ocloud o2 sites
ocloud o2 clusters
ocloud o2 clusters types
ocloud o2 provisioning list
ocloud o2 provisioning get <id>
ocloud o2 alarms
ocloud o2 subscriptions
ocloud o2 artifacts
ocloud o2 artifacts defaults <template-id>
ocloud o2 subscriptions create --callback https://smo.example.com/events --event-types CREATE
ocloud o2 subscriptions delete <id> --confirm
ocloud o2 alarms ack <alarm-id>
ocloud o2 alarm-config show
ocloud o2 alarm-config set -f patch.yaml --dry-run
```

`o2 login` saves a token at mode 600 (default
`~/.config/ocloud/o2-token.yaml`). With `--service-account namespace/name`,
the token comes from the TokenRequest API on the hub — the default audience
matches 4.22; pass `--audience` for 5.x per-service audiences. `--token`
saves a token from an OAuth flow instead.

`--o2-ca` trusts a PEM CA bundle for a lab router whose certificate the
system does not know; there is no skip-verify option. `--o2-server-name`
verifies the certificate under its own name when the endpoint is reached by
IP, such as through `oc port-forward`:

```sh
oc port-forward -n oran-o2ims svc/resource-server 18443:8443 &
ocloud o2 pools --endpoint https://127.0.0.1:18443 \
  --o2-server-name resource-server.oran-o2ims.svc \
  --o2-ca service-ca.pem --token "$(oc create token test-client -n oran-o2ims)"
``` The endpoint is shown
by `hub info` (the Inventory's ingress host, prefixed with `https://`).

`o2 clusters`, `provisioning`, `alarms` and `subscriptions` read the cluster
(v1), provisioning (v1) and monitoring APIs. The alarms API version comes
from the O-Cloud Manager profile: `v1` on 4.22, `v2` on 5.x. Alarms can be
acknowledged, and the alarm service configuration is readable and
merge-patchable (with a printed diff; `--dry-run` writes nothing).

`verify cluster --o2-endpoint <url>` also checks that the O2 APIs know the
cluster: its node cluster (FAIL if missing), cluster resources, alarms and
subscriptions (WARN when unreachable). The token comes from `o2 login` or
`--o2-token`; `--o2-ca-file` trusts a lab CA.

The client types follow the OpenAPI specs vendored under `api/o2/spec`
(release 4.22 and 5.1), refreshed with `hack/o2-sync.sh RELEASE` from an
oran-o2ims checkout. `clusterResourceGroups` (5.x) is exposed on the cluster type.

## Version profiles

ocloud picks a profile from the O-Cloud Manager CSV version (`hub info` shows
it). A profile records what changes between releases:

| Release | Nodes in ClusterInstance defaults / PR | O2 token audience | Verified on a hub |
|---|---|---|---|
| 4.22 | top-level `nodes` | API server default | yes |
| 5.1 | `nodeGroups[].nodes`, merged by name | one per O2 service | not yet |

A release without a profile is reported by `hub info` and refused by commands
that render templates or ProvisioningRequests.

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

## Walkthrough

[docs/walkthrough-sno.md](docs/walkthrough-sno.md) is the end-to-end path: ca
fetch, doctor, infra and server onboarding, template scaffold and validate,
provision and watch, nar/node, spoke kubeconfig and verify, day-2 diffs, and
teardown. A gated live test runs the read-only commands:

```sh
OCLOUD_LIVE=1 OCLOUD_LIVE_KUBECONFIG=~/.kube/hub OCLOUD_LIVE_CA=./hub-ca.pem \
  go test ./cmd -run TestLive
```

`TestLiveVerifyCluster` needs `OCLOUD_LIVE_CLUSTER=<name>` plus, optionally,
`OCLOUD_LIVE_NODE_IP` and `OCLOUD_LIVE_CONSOLE_CA`; `TestLiveTemplateValidate`
needs `OCLOUD_LIVE_TEMPLATE=namespace/name.version`; `TestLiveO2` needs
`OCLOUD_LIVE_O2_ENDPOINT` and `OCLOUD_LIVE_O2_TOKEN`.

## Development

The coverage gate is 95%. `make coverage-funcs` lists the functions still
under 100%, so a new function can be driven to full coverage before the gate
has to catch it. `ocloud.Upsert` is the one create/update path for simply
mutable objects; objects that refuse a change (validated templates) or need
a three-way merge keep their own logic.



Never put lab or customer infrastructure details in commits, PR descriptions
or issue comments: no hostnames, IP addresses, cluster names or internal
domains. Describe a test run as "a 4.22.3 lab hub", not by its name. The
same rule applies to files, where `hack/check-fixtures.sh` enforces it.


```sh
make test            # unit tests with the race detector
make lint            # golangci-lint
make check-coverage  # fails below 95%
make check-fixtures  # fails if examples carry lab data or credentials
make smoke           # offline build and version check
```

Examples and documentation use RFC 5737 addresses (`192.0.2.0/24`,
`198.51.100.0/24`, `203.0.113.0/24`) and `example.com` only. `make
check-fixtures` enforces this in CI.

## License

Apache License 2.0. See [LICENSE](LICENSE).
