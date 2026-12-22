# Command reference

Every `ocloud` command, what it prints and what it refuses to do. For the
connection flags, version profiles and O2 token setup, see
[configuration.md](configuration.md); for the order a provisioning run uses
them in, see [walkthrough-sno.md](walkthrough-sno.md).

A group command given here with no subcommand (such as `ocloud o2`) prints its
help. Given an unknown subcommand it is an error naming the command and, when
one is close, suggesting it (`Did you mean this?`), and it exits non-zero — so
a typo in a script does not pass for success.

## Naming objects

Commands that take one object (`server show`, `template show|schema|validate|bump`,
`hwprofile show|delete`, `nar show`, `node show`, `server bmc ping|power`, …)
accept `NAMESPACE/NAME` or a bare `NAME`. A bare name is looked up in every
namespace; when it exists in more than one, the error lists them so you can
pass `NAMESPACE/NAME`. `firmware catalog show` also takes either form, but
looks a bare name up in O-Cloud Manager's namespace (or `--namespace`).

## Tracing API requests

Add `-v`/`--verbose` to any command to print the requests it makes on stderr,
as `kubectl`-style lines for the Kubernetes API (`→ get pods -n example`) and
as `→ GET https://host/path` for the BMC, O2 and registry clients. Repeated
identical requests collapse to `line (xN)`, so a long wait stays readable.
Nothing sensitive is printed: no headers, bodies, tokens or query strings.
See [configuration.md](configuration.md#tracing) for the details.

```sh
ocloud provision status <uuid> --watch -v
```

## version

```sh
ocloud version
ocloud version -o json
```

Prints the build version. It works offline.

## hub

### `ocloud hub install`

Creates the Namespace, OperatorGroup and Subscription that let OLM install the
O-Cloud Manager operator. It writes only these three objects; a rerun reports
them `unchanged`, and `--dry-run` reports `would create`/`would update` without
writing.

```sh
ocloud hub install --dry-run
ocloud hub install --wait
ocloud hub install --channel stable --approval Manual
```

| Flag | Default | Description |
|------|---------|-------------|
| `--namespace` | `oran-o2ims` | namespace to install into |
| `--channel` | `stable` | Subscription channel |
| `--source` | `redhat-operators` | catalog source |
| `--source-namespace` | `openshift-marketplace` | catalog source namespace |
| `--approval` | `Automatic` | install plan approval: `Automatic` or `Manual` |
| `--wait` | `false` | wait for the CSV to `Succeeded` and the Inventory to report ready |
| `--timeout` | `15m` | how long to wait with `--wait` |
| `--interval` | `5s` | how often to poll with `--wait` |

The OperatorGroup has an empty spec, which OLM requires for this operator's
AllNamespaces install mode. An existing OperatorGroup in the namespace that
targets specific namespaces is refused rather than rewritten.

### `ocloud hub dev-deploy`

Runs a custom operator image on an installed hub without deleting the CRDs, so
every ProvisioningRequest, template and inventory object survives. It replaces
the installed ClusterServiceVersion: the installed name and labels are kept,
the bundle's `spec.install`, `webhookdefinitions` and `relatedImages` are used,
and the operator container's image and `IMAGE` env point at `--image` while the
installed `POSTGRES_IMAGE` is kept, so the database pod is not restarted.

```sh
ocloud hub dev-deploy --status
ocloud hub dev-deploy --repo ~/src/oran-o2ims --image quay.io/me/oran-o2ims:dev --build --smoke --rollback-on-fail
ocloud hub dev-deploy --image quay.io/me/oran-o2ims:dev --bundle ./bundle
ocloud hub dev-deploy --rollback --namespace oran-o2ims
```

| Flag | Default | Description |
|------|---------|-------------|
| `--image` | | operator image to run |
| `--bundle` | | directory of the branch build's bundle manifests |
| `--repo` | | an oran-o2ims checkout to build the bundle from with `make bundle`; not with `--bundle` |
| `--build` | `false` | with `--repo`, also run `docker-build` and `docker-push` for `--image` |
| `--commit` | | commit recorded on the CSV as the build's identity (default: from `--repo`) |
| `--branch` | | branch recorded on the CSV as the build's identity (default: from `--repo`) |
| `--status` | `false` | report what the hub runs and exit, changing nothing |
| `--smoke` | `false` | run the `ocloud o2 smoke` checks after the rollout |
| `--rollback-on-fail` | `false` | restore the release when the rollout or `--smoke` fails |
| `--namespace` | detected | namespace of the installed CSV; required by `--rollback` |
| `--backup-dir` | `~/.config/ocloud/dev-deploy-backup` | where the installed CSV and CRDs are saved |
| `--dry-run` | `false` | server-side apply with `--dry-run`, writing nothing |
| `--rollback` | `false` | restore the saved CSV and CRDs and remove the supplemental RBAC |
| `--force` | `false` | proceed even when a Subscription manages the CSV |
| `--no-wait` | `false` | do not wait for the CSV and the deployments |
| `--timeout` | `10m` | how long to wait for the CSV and the deployments |
| `--interval` | `5s` | how often to poll while waiting |

`--repo` turns a branch checkout into a running build in one command: it runs
`make bundle`, deploys `<repo>/bundle`, and records the checkout's commit and
branch on the CSV. `--build` also runs `make IMAGE_TAG_BASE=<repo of --image>
VERSION=<tag> docker-build docker-push` first. The recorded identity, plus the
digest the pods resolved the tag to after rollout, is what `--status` prints:

```text
FIELD          VALUE
csv            oran-o2ims.v5.1.0
namespace      oran-o2ims
build          dev build
image          quay.io/me/oran-o2ims:dev
digest         sha256:9f2c…
running digest sha256:9f2c…
branch         CNF-30141-performance-catalog-scope-thanos
commit         a1b2c3d4
deployed       2026-12-15T18:20:31Z
pods           7/7 ready
backup         ~/.config/ocloud/dev-deploy-backup/oran-o2ims (release backup saved)
```

`--status` warns when a dev build records no commit or digest, and when the
running pods' digest differs from the recorded one — a moved tag or an
incomplete rollout. `--smoke` needs a token from `ocloud o2 login`, since it
probes the O2 endpoints; with `--rollback-on-fail` a failed rollout or smoke
check restores the release and removes the supplemental RBAC.

The installed CSV is found by the bundle's package name or, for a product
build installed under another name (`o-cloud-manager.v5.0.0` for an
`oran-o2ims.v5.1.0` bundle), by owning one of the bundle's CRDs. The copies OLM
makes of the CSV in other namespaces are skipped.

The CRDs, the CSV and the bundle's other manifests are applied server-side,
with `--dry-run` first. dev-deploy takes over fields another manager applied,
such as an earlier `kubectl apply --server-side` of a CRD. Applying a CRD that
would stop serving a version the installed one serves, or move its storage
version, is refused; so is a deployment whose immutable selector changes.
Bundle manifests that name no namespace go in the CSV's namespace, as OLM
would place them.

The installed CSV and CRDs are saved under `--backup-dir` before anything is
written. The CSV dev-deploy writes is annotated `ocloud-dev-deploy/image`; a
second dev-deploy keeps the first one's backup of the release instead of
overwriting it, and refuses when that backup is missing.

Replacing the CSV directly skips the InstallPlan, so OLM never creates the
permission entries the new CSV adds and the CSV stalls in
`RequirementsNotMet`. dev-deploy therefore grants the entries the installed CSV
does not already cover with supplemental Roles and bindings labelled
`ocloud-dev-deploy=<csv>`, waits for the CSV to succeed and the deployments to
roll, and deletes those labelled objects on `--rollback`.

This is not supported for production. A Subscription that manages the CSV is
refused unless `--force`, because its next reconcile would revert the edit. An
existing database also keeps its schema: a branch that edits baseline
migrations needs a fresh database, which dev-deploy cannot do for you.

### `ocloud hub logs`

Reads the O-Cloud Manager pods' logs in one place, without finding the right
pod and container with `oc` first. Each line is prefixed `pod/container`.
`COMPONENT` is a short name — `controller`, `hardware`, `alarms`, `artifacts`,
`cluster`, `provisioning`, `resource` — or any part of a pod name or its `app`
label; without one, every pod in the namespace is read. `--list` shows what
the hub runs.

```sh
ocloud hub logs --list
ocloud hub logs controller --since 15m
ocloud hub logs controller --follow --grep error
```

| Flag | Default | Description |
|------|---------|-------------|
| `--namespace` | context's | namespace of the O-Cloud Manager pods |
| `--since` | `15m` | how far back to read |
| `--tail` | `200` | lines to keep from the end of each container's log |
| `--grep` | | keep only lines that contain this text |
| `--list` | `false` | list the components this hub runs and exit |
| `--previous` | `false` | read the previous container instance, after a restart |
| `--follow` | `false` | stream new lines until Ctrl-C |

`-o json|yaml` prints the records instead of prefixed lines; `--follow` with
`-o` is refused, since a stream is plain lines.

### `ocloud hub info`

Reports the state of the O-Cloud Manager installation on the hub:

- the O-Cloud Manager ClusterServiceVersion, its phase and the version profile
  ocloud selects for it
- the ACM and MCE ClusterServiceVersions, when installed
- the O-Cloud `Inventory` custom resource
- the hub's spokes: every ManagedCluster, with the ClusterTemplate O-Cloud
  Manager provisioned it from
- the O-Cloud Manager operand pods in `oran-o2ims`

```sh
ocloud hub info
ocloud hub info -o json
ocloud hub info --kubeconfig ~/.kube/config
ocloud hub info --ca-file /path/to/hub-ca.pem -o json
```

The report is grouped under `Hub`, `Components`, `Inventory`, `Spokes` and
`Pods`. The `Spokes` line counts the clusters and how many of them O-Cloud
Manager provisioned; a cluster that was only imported, such as a plain ZTP
spoke, sorts last and shows `-` in `TEMPLATE`.
Pods that have already completed, such as the cleanup jobs the operator
schedules, are counted in the `Pods` line and left out of the table; add
`--completed` to list them. The `NODE` column appears only when the pods run
on more than one node, so a single-node hub does not repeat the same host
name on every row. When a pod is not ready, a `WHY` column appears with the
container's last waiting or termination reason and the last error-level log
line, truncated — such as `CrashLoopBackOff: failed to get alerts: ...` —
so the log does not have to be read separately.

A partially installed hub still produces a report: a missing component is
shown as not found and a warning is written to stderr. The command exits
non-zero when the API server cannot be reached, or when the cluster does not
serve `ocloud.openshift.io`; in both cases it has already printed the report.

### `ocloud hub doctor`

```sh
ocloud hub doctor
ocloud hub doctor --skip-image-check
```

Prints OK/WARN/FAIL with a one-line hint and exits non-zero on any FAIL. It
checks:

- the O-Cloud Manager version has a profile
- its operand pods are ready (finished cleanup Jobs are ignored)
- the alarms server has ACM Observability: on 5.x it syncs its initial alerts
  from the `alertmanager` service in `open-cluster-management-observability`
  and crash-loops without it, so a hub with no MultiClusterObservability or no
  such service is reported as a FAIL
- the required CRDs are served
- the upstream hub prerequisites: ACM 2.15 or newer, OpenShift GitOps,
  Topology Aware Lifecycle Manager, the SiteConfig component, the
  ManagedServiceAccount add-on (5.x only) and a default StorageClass (the
  20 Gi the database needs is not measured)
- Ironic's Prometheus exporter and the provisioning network mode
- every ClusterImageSet's release image is still pullable with the hub's
  `openshift-config/pull-secret`, reporting pruned nightlies
- which Argo CD Applications manage ClusterInstances
- BareMetalHosts that share a BMC address
- ACM Observability and the metric allowlist

`--skip-image-check` skips the registry lookups.

### `ocloud hub acm-health`

```sh
ocloud hub acm-health
ocloud hub acm-health -o json
```

Read-only end-to-end check of the ACM stack. Prints OK/WARN/FAIL and exits
non-zero on any FAIL. It checks:

- the MultiClusterHub phase and `Complete` condition
- the ACM and MCE operators and their Subscriptions (`AtLatestKnown`)
- pod readiness across the `open-cluster-management*` and `multicluster-engine`
  namespaces
- each ManagedCluster's `Joined` and `Available` conditions, including
  `local-cluster`
- MultiClusterObservability readiness, collector mode and interval (a missing
  observability operator or CR is a WARN, not a FAIL)
- which clusters are reporting to hub Thanos, through the API-server service
  proxy

`hub doctor` answers whether the hub can provision; `acm-health` answers
whether ACM itself is healthy.

### `ocloud hub images`

Lists the ClusterImageSets a template can name, with the release image and
the version read from the set's name (`img4.22.24-x86-64-appsub`), or from
the image tag when the name carries none.

```sh
ocloud hub images
ocloud hub images --version 4.22
ocloud hub images --version 4.22 --check
```

`--version` keeps the sets whose version starts with the value. `--check`
asks each image's registry whether it still exists, using the hub's
`openshift-config/pull-secret`, and marks the ones that do not `pruned`. CI
nightly tags are pruned on a rolling basis, so that is the check to run
before a template names one. It is the same lookup `hub doctor` does for
every image set; `--check` after `--version` keeps it quick.

### `ocloud hub ca fetch`

```sh
ocloud hub ca fetch --out ./hub-ca.pem   # then use --ca-file ./hub-ca.pem
ocloud hub ca fetch --router --out ./router-ca.pem   # then use --o2-ca ./router-ca.pem
```

Collects the certificate chain the API server presents, writes it at mode 600,
and prints its SHA-256 fingerprints so you can compare them with the cluster's
own values before using the file with `--ca-file`. It is how a hub with a
custom serving certificate is used without an insecure-TLS flag.
`--router` saves the CA that signs the hub's routes instead (ConfigMap
`openshift-config-managed/default-ingress-cert`), which the O2 IMS endpoint
needs for `--o2-ca`.
`--server` (a URL or `host:port`) fetches from another API server than the
kubeconfig's current context.

### `ocloud hub inventory`

```sh
ocloud hub inventory show
ocloud hub inventory show -o yaml
ocloud hub inventory set --dry-run --smo-url https://smo.example.com
ocloud hub inventory set --smo-url https://smo.example.com
ocloud hub inventory set --oauth-client-secret smo-client --ca-bundle-configmap o2ims-custom-ca-certs
ocloud hub inventory wait-ready
```

`show` prints the SMO registration (URL, OAuth URL and client secret name),
ingress host, CA bundle, per-server settings, readiness and the status
conditions. The spec only ever holds Secret *names*, never content.

`set` patches only the fields given (`--cloud-id`, `--smo-url`, `--oauth-client-secret`,
`--ca-bundle-configmap`, `--ingress-host`) and prints each change, then a
row with `updated`, `would update` (`--dry-run`, which writes nothing) or
`unchanged`. With `-o json|yaml` the changes go in the row's `detail`.

`wait-ready` polls until the Inventory reports ready (the `*Available`
conditions), printing reason changes as they happen.

## fleet

`fleet` keeps a registry of hubs and runs read-only checks across them. The
registry is `~/.config/ocloud/fleet.yaml` (or
`$XDG_CONFIG_HOME/ocloud/fleet.yaml`) and is written with mode 0600. It stores
kubeconfig paths, contexts, CA paths and labels; it never copies tokens or
kubeconfig contents.

```sh
ocloud fleet add hub-a --kubeconfig ~/.kube/hub-a --labels region=east,tier=prod
ocloud fleet list
ocloud fleet show hub-a
ocloud fleet remove hub-a
ocloud fleet status --selector tier=prod
ocloud fleet status -o json
ocloud fleet doctor --selector tier=prod
ocloud fleet doctor --all-hubs --max-parallel 8
ocloud fleet acm-health --selector tier=prod
```

`fleet add` uses the global `--kubeconfig`, `--context` and `--ca-file` flags.
`--labels` takes comma-separated `key=value` pairs. `fleet status` gathers the
O-Cloud Manager, ACM and inventory summary; `fleet doctor` runs the `hub
doctor` checks; `fleet acm-health` runs the ACM health checks.

Selectors accept `key=value`, `key!=value`, `key in (a,b)`, `key notin (a,b)`,
`key` (present) and `!key` (absent), comma-separated. `--all-hubs`, `--hub`
(repeatable), `--selector`, `--fleet-file`, `--max-parallel` (default 4) and
`--hub-timeout` (default 2m) control fan-out. The registry path defaults to
`~/.config/ocloud/fleet.yaml`; relative kubeconfig and CA paths in it resolve
against the registry's directory.

The same fan-out flags work on the read-only `hub doctor`, `hub acm-health` and
`provision list` commands:

```sh
ocloud hub doctor --all-hubs --selector region=east --max-parallel 8
ocloud provision list --all-hubs -o json
```

Fan-out output is a per-hub matrix in human form and a `results` map keyed by
hub in JSON/YAML, with a summary. Exit status is 0 when every hub passes, 2
when one or more hubs fail their checks, and 1 when a hub cannot be reached or
the registry is invalid.

## drift

`drift hubs` compares normalized inventory and configuration snapshots from
the selected hubs against a named baseline hub:

```sh
ocloud drift hubs --baseline hub-a --selector tier=prod
ocloud drift hubs --baseline hub-a --ignore inventory.cloudID -o json
```

`--baseline` names a hub in the fleet registry and is required. `--selector`,
`--all-hubs`, `--hub`, `--fleet-file`, `--max-parallel` and `--hub-timeout`
select and bound the targets. `--ignore` adds logical paths to the default
normalization rules. The default ignores `context`, `serverVersion`,
`inventory.ingressHost` and `spokes`, which are expected to differ between
sites. JSON output lists the ignored paths.

Findings include the hub, logical path, baseline value, live value and
severity (`info`, `warn` or `error`). Exit status is 0 when no drift is found,
2 when drift is found, and 1 when a hub cannot be collected.

## rollout

`rollout upgrade` expands selected hubs into deterministic waves, previews a
Day 2 plan per target, and applies the change in controlled waves:

```sh
ocloud rollout upgrade --fleet prod --template-version v5-0-3 --waves 3,20%,100% --max-failures 1 --dry-run
ocloud rollout upgrade --selector tier=prod -f params.yaml --waves 2,100% --confirm
```

`--fleet` adds a `fleet=<value>` label requirement to `--selector`.
`--targets-file` supplies an explicit ordered target list instead of the
name-sorted fleet order. `--waves` takes comma-separated counts or percentages;
percentages round up and a wave never schedules more targets than remain.
`--max-failures` stops scheduling new targets once the failure budget is
exceeded; in-flight targets finish and the rest are marked aborted. A rollout
does not roll back changes it already applied.

`--dry-run` renders every target's wave and Day 2 plan without writing state
or changing a cluster. A real run requires `--confirm` and stores mode-0600
state under `.ocloud/rollouts/<id>/` (override with `--rollout-dir`).
`--id` sets the ID; otherwise one is generated. `--max-parallel` and
`--hub-timeout` bound fan-out.

```
ocloud rollout status <id> -o json
ocloud rollout abort <id>
ocloud rollout resume <id> --confirm
```

`status` reads the durable per-target state. `abort` is durable: a running
controller stops before the next wave, and in-flight targets finish. `resume`
continues only pending or aborted targets, re-plans each one, and refuses when
the live plan hash differs from the reviewed plan. A per-rollout process lock
prevents two controllers from mutating the same state.

## must-gather

`must-gather` writes an allowlisted, redacted support bundle and a `.tar.gz`
archive:

```sh
ocloud must-gather --dest ./support
ocloud must-gather --cluster example-cluster --since 24h
ocloud must-gather --no-logs -o json
```

The bundle contains `summary.md`, `manifest.json`, `doctor.json`,
`acm-health.json`, `diagnose.json`, `objects/`, `logs/` and, when O2
credentials are available, `o2/`. `manifest.json` records the CLI version,
profile, options, per-collector status, per-file SHA-256 hashes and whether
the bundle is complete. A failed collector is recorded in the manifest and
summary; it does not make the bundle look complete.

Collection is allowlisted rather than collect-and-scrub: ProvisioningRequests,
NodeAllocationRequests, AllocatedNodes, ClusterTemplates, HardwareProfiles,
ClusterInstances, ManagedClusters, BareMetalHosts and only the ConfigMaps a
ClusterTemplate references. Secrets and kubeconfigs are never collected.
`--cluster` scopes namespaced artifacts while retaining hub-level templates
and profiles. `--since` bounds logs, Events and alarms; `--no-logs` disables
log collection. Logs are bounded per source and in total, and truncation is
recorded.

Redaction removes URL userinfo, authorization headers, common
secret key/value forms, and sensitive-looking object fields. Review the
bundle before sharing: redaction is not a guarantee. Files are mode 0600 and
directories 0700; archive entries are relative and symlinks are refused.

## infra

Manages the O-Cloud hierarchy from one `lab.yaml` (see
[examples/lab.yaml](../examples/lab.yaml)):

```yaml
location:
  name: example-location
  description: Example lab location
  address: 1 Example Way, Example City
site:
  name: example-site
  description: Example site        # optional; defaults to "<name> site"
pool:
  name: example-pool
  description: Example pool        # optional; defaults to "<name> servers"
```

```sh
ocloud infra apply -f lab.yaml --dry-run
ocloud infra apply -f lab.yaml
ocloud infra list
ocloud infra export [--pool example-pool] > lab.yaml
ocloud infra delete -f lab.yaml --dry-run
ocloud infra delete -f lab.yaml --confirm
ocloud infra export --pool example-pool
```

`infra export` prints one Location, OCloudSite and ResourcePool chain and the
servers in the pool as a `lab.yaml` that `infra apply -f` and `server add -f`
read; applying it to the same hub reports `unchanged`. BMC passwords are
never exported: each server's `bmc.credentialsFile` is a placeholder to point
at the BMC credentials file. Static network data is not exported either, and
notes on stderr say what to fill in. `--pool` picks the chain when the
namespace has more than one ResourcePool.

`apply` creates or updates the Location, OCloudSite and ResourcePool in that
order and reports `created`, `updated` or `unchanged` per object. `delete`
removes them in reverse order and refuses without `--confirm`. All three
commands accept `--namespace` (default `oran-o2ims`); a `namespace:` key in
the file overrides it.

## server

### `ocloud server add`, `list`, `show`, `remove`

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
ocloud server remove -f lab.yaml --dry-run
ocloud server remove -f lab.yaml --confirm
```

`server add` ensures the pool namespace, the BMC credentials Secret, the
preprovisioning network data Secret (when `network` is set) and the
BareMetalHost, reporting `created`/`updated`/`unchanged` for each. Network
data that differs only in formatting (key order, indentation, comments) is left
as it is, because rewriting it can stall later BIOS or firmware changes on a
provisioned host. The BMH is
created with `online: false`; O-Cloud Manager drives power during
provisioning, and running the command again never changes the power setting of
an existing host (use `bmc power` for that). It refuses a server whose BMC (same endpoint and Redfish
system) already belongs to another BareMetalHost, typically a GitOps ZTP
spoke that still owns the host: tear that down first. `server remove` refuses
to delete a host that is provisioning, provisioned, externally provisioned or
deprovisioning —
deprovision the cluster first.

### `ocloud server inspect-wait`

```sh
ocloud server inspect-wait example-server-1
```

Waits for the host to reach `available`, then prints its HardwareData: CPU,
RAM, disks (with their stable `/dev/disk/by-path` name, size and whether they
are rotational) and NICs. Use the by-path name for
`rootDeviceHints.deviceName` on hosts with more than one disk.

### `ocloud server import`

```sh
ocloud server import --from-clusterinstance cluster-a/my-cluster --pool example-pool
ocloud server import --from-backup ./backup --pool example-pool
```

Copies the nodes of a ClusterInstance (BMC address, credentials, boot MAC and
nmstate) into the target pool. Give exactly one source:

| Flag | Reads |
|---|---|
| `--from-clusterinstance` | the ClusterInstance and BMC Secrets on the hub |
| `--from-backup` | a [`ztp backup`](#ztp) directory holding one cluster |

`--server-type` sets the server-type label on the imported hosts.

A host cannot be imported while another BareMetalHost uses its BMC. To reuse the
hosts of a GitOps ZTP spoke, run `ztp backup`, `ztp teardown` and
`ztp power-off`, then import with `--from-backup`.

### `ocloud server onboard`

`onboard` runs a resumable pipeline over one server or a whole pool. It accepts
the same `servers:` list as `lab.yaml`, a `hosts:` alias, and an optional
top-level `pool:` (or `--pool`):

```yaml
pool: example-pool
servers:
  - name: example-server-1
    bootMACAddress: 02:00:00:00:00:01
    bmc:
      address: redfish-virtualmedia+https://192.0.2.10/redfish/v1/Systems/1
      credentialsFile: bmc-credentials.yaml
      insecureTLS: true
    hardwareProfile: example-profile   # optional firmware stage
    bootImage: https://images.example.com/boot.iso       # optional boot stage
    firmwareImage: https://images.example.com/firmware.iso # optional firmware stage
```

Preview the full pipeline without changing the hub or contacting a BMC:

```sh
ocloud server onboard -f servers.yaml --pipeline add,inspect,firmware,boot,onboard --dry-run
```

Run the default `add,inspect,onboard` pipeline. This writes BareMetalHosts and
their Secrets, but does not run the firmware or boot stages:

```sh
ocloud server onboard -f servers.yaml --pool example-pool
```

Run the full pipeline, including a firmware image that **force-restarts each
selected host**. This is the destructive path and requires both safety flags:

```sh
ocloud server onboard --hosts-file servers.yaml --pipeline add,inspect,firmware,boot,onboard --evidence ./evidence --resume --allow-reboot --confirm
```

`-f` and `--hosts-file` are aliases. `--pipeline` selects `add`, `inspect`,
`firmware`, `boot` and `onboard` (default `add,inspect,onboard`). `add` creates
or updates the BareMetalHost and its Secrets; `inspect` waits for `available`;
`firmware` validates the HardwareProfile and optionally boots a firmware image;
`boot` sets a one-time boot source or virtual-media image; `onboard` verifies
the host is registered in the pool.

`--max-parallel` bounds concurrent servers (default 4). Each server gets a
PASS/FAIL/SKIP result per stage; a failed stage skips that server's remaining
stages. `--dry-run` reports what would happen without changing the cluster.
`--evidence DIR` writes per-server/stage JSON evidence at mode 0600.

Run state is saved at mode 0600 under `--state-dir` (default
`.ocloud/onboarding`). `--resume` skips stages that already passed for the same
host file and pipeline; a changed host file or pipeline starts a new run.
`--run-id` selects the run to resume or create. State and evidence contain no
BMC credentials.

A firmware image that boots and reboots a host requires both `--allow-reboot`
and `--confirm`; with either flag missing, the firmware stage fails before it
contacts Redfish. A boot-source override alone does not reboot the host.
`--boot-target` sets the Redfish boot source (for example `Pxe`) for the boot
stage. `--timeout` bounds the inspect wait per server (default 30m).

**Dry-run versus destructive execution.** `--dry-run` is the only mode that
leaves the hub and BMCs untouched. A real run with the `add` stage writes
BareMetalHosts and their Secrets. The `boot` stage changes the one-time boot
source but does not reboot
by itself. When `firmwareImage` is set, the `firmware` stage inserts virtual
media, sets a one-time boot override and force-restarts the host.

Destructive end-to-end testing means running that real path and verifying the
resulting boot state, BareMetalHost/Secret state, evidence and resume state.
Do it only on a disposable host or in a scheduled maintenance window, after a
`--dry-run`, with a cleanup plan. Do not use a shared lab spoke for it.

### `ocloud server bmc`

Talks to a server's BMC over Redfish using the address and credentials stored
on its BareMetalHost:

```sh
ocloud server bmc ping example-server-1
ocloud server bmc ping example-server-1 --bmc-insecure-tls
ocloud server bmc power example-server-1 --state off --dry-run
ocloud server bmc power example-server-1 --state on
ocloud server bmc power example-server-1 --state off --confirm
ocloud server bmc power example-server-1 --state reset --force --confirm
```

`ping` checks that the BMC answers Redfish and reports its version and power
state. A BMC address with no `/redfish/v1/Systems/<id>` part works only when
the endpoint has exactly one system; otherwise the commands list the systems
and do nothing. `power` sends a `ComputerSystem.Reset`: `on` needs no confirmation;
`off` and `reset` require `--confirm` and are graceful unless `--force` is
given (`ForceOff`/`ForceRestart`). `--dry-run` prints the reset type without
sending it. Use `--bmc-insecure-tls` for a self-signed BMC certificate.

## template

### `ocloud template init`

Writes a values file. The O-Cloud Manager release, image sets and server types
are read from the hub, your SSH public key is found in `~/.ssh`, and the rest
is asked for.

```sh
ocloud template init -f values.yaml
```

Questions are asked only on a terminal. With `--non-interactive` the file is
built from flags and a missing value is an error:

| Flag | Values-file key |
|---|---|
| `--name`, `--namespace`, `--template-version` | the ClusterTemplate name, namespace and version |
| `--release`, `--image-set`, `--ocm-version` | OpenShift release, ClusterImageSet, O-Cloud Manager release (default 4.22) |
| `--topology`, `--workers` | `sno`, `compact` or `std`; the worker count (std only) |
| `--base-domain`, `--machine-network` | cluster base domain; node network CIDR |
| `--server-type`, `--boot-interface`, `--root-disk` | BareMetalHost server-type label; boot interface name; root disk `/dev` path (optional) |
| `--pull-secret-file`, `--ssh-public-key-file` | dockerconfigjson file; SSH public key file |
| `--ntp-sources`, `--extra-ips` | NTP servers; extra addresses the node must answer (both optional) |

`-f`/`--file` is the values file to write, here and in every other command
that takes `-f`. `--offline` does not read the hub.
Running it again offers the file's values as defaults. It writes the file and
stops.

### `ocloud template check`

Finds what would otherwise surface after the objects exist, when a template
version is already spent:

```sh
ocloud template check -f values.yaml --node-ip <node-ip> --from-dns
ocloud template check -f values.yaml --offline     # the file alone
```

It checks that the values load and are complete, that the pull secret and SSH
key parse, that `--node-ip` is in `machineNetwork`, with `--from-dns` that the
cluster's names resolve (on a single node, to the node or an extra IP), and on
the hub that the image set exists, matches `release` and is pullable, and that
the O-Cloud Manager release matches `ocmVersion`. Nothing is written. The
command exits non-zero on any FAIL.

### `ocloud template scaffold`

Renders everything a ClusterTemplate needs from one values file (see
[examples/template-values.yaml](../examples/template-values.yaml)):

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

The files and the ConfigMaps cover day 0 only: no ACM policies and no
`upgradeDefaults`.

A key the values file does not have is an error, so a misspelling cannot be
silently dropped. The file carries a `yaml-language-server` schema comment
([template-values.schema.json](../examples/template-values.schema.json)) for
completion in editors.

`upgradeDefaults` in the values file becomes the template's
`templateDefaults.upgradeDefaults`, with the matching `upgradeParameters`
schema: one of `imageBasedGroupUpgrade`, or `clusterVersion` on 5.x.

A `nodeNetworkConfig` in the values file is rendered as `nodeNetwork.config` on
every node default: the addresses, DNS and routes the node keeps from install
on. O-Cloud Manager 5.0 rejects a null config, so a 5.x template needs it; 4.22
does not.

The `topology` key in the values file is `sno`, `compact` (3 control-plane
nodes) or `std` (plus workers). The node layout follows the O-Cloud Manager
release: a top-level `nodes` list on 4.22, `nodeGroups` on 5.0 and 5.1.
On 5.x a request may also set `cpuArchitecture`, a `nodeNetwork.config` shared
by a group, and per-host `nodeNetwork.interfaces[].addresses`.
`--ocm-version` sets the release; otherwise `--apply` and `--dry-run` read it
from the hub, and then the file's `ocmVersion` is used. A release other than
4.22 is saved to the file.

The defaults ConfigMaps are named after the template version. O-Cloud
Manager makes them immutable once the template is validated, so `scaffold`
refuses to change a validated template or its ConfigMaps. Render a new
`version` instead.

`--from-dns` and `--extra-ips` cover lab DNS written for a multi-node install:
an SNO has no VIPs, so `api`, `api-int` and the console name must resolve to
the node itself.

```sh
ocloud template scaffold -f values.yaml --from-dns --node-ip <node-ip>
ocloud template scaffold -f values.yaml --from-dns --node-ip <node-ip> --cluster <cluster>
ocloud template scaffold -f values.yaml --extra-ips <api-vip>,<ingress-vip>
```

Addresses from these flags are saved to the values file as `extraIPs`, so a
later scaffold without the flag renders the same template. Flags that disagree
with a saved `extraIPs` are an error: edit the file. Nothing is saved by
`--dry-run`, or when a name did not resolve.

`--from-dns` resolves the three names and renders every address that is not
the node's. It resolves the `--cluster` name, which defaults to the values
name — the DNS records carry the cluster's name, not the template's, so pass
`--cluster` when the two differ. `--extra-ips` takes the addresses directly,
for when they are known but not yet in DNS. Either way the addresses become an
extra-manifests ConfigMap the template references through
`extraManifestsRefs`; O-Cloud Manager copies it into the cluster before
install, where a oneshot unit re-adds each address on `br-ex` after
`ovs-configuration.service`. A lookup failure is a warning, not an error, so
an offline render still works. For a cluster that is already installed,
`ocloud lab extra-ips` is the day-2 equivalent.

### `ocloud template list`, `show`, `schema`, `validate`, `bump`

Managing templates on the hub:

```sh
ocloud template list
ocloud template show example-sno-v4-22/example-sno.v4-22-1
ocloud template schema example-sno-v4-22/example-sno.v4-22-1
ocloud template validate example-sno-v4-22/example-sno.v4-22-1 --wait
ocloud template bump example-sno-v4-22/example-sno.v4-22-1 --to-version v4-22-2 --dry-run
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

## gitops

`ocloud gitops render` turns the values file from `template scaffold` into a
kustomize package: the ClusterTemplate, its ConfigMaps and pull Secret
reference, an ACM policy set, a ProvisioningRequest and, with `--argocd`, an
Argo CD Application. The release profile is resolved once and an unknown
release is an error; 4.22 renders `nodes`, 5.x renders `nodeGroups`, and
`upgradeDefaults` only appears when the release supports it.

```sh
ocloud gitops render -f values.yaml --out ./apps/cluster-a --policy-version main --argocd
ocloud gitops render -f values.yaml --out ./apps/cluster-a --ocm-version 5.1 --force
ocloud gitops render -f values.yaml --out ./apps/cluster-a --pr-values pr-values.yaml --site example-site
```

| Flag | Default | Description |
|------|---------|-------------|
| `--file`, `-f` | | values file, as for `template scaffold` (required) |
| `--out` | | output directory (required) |
| `--ocm-version` | values file, then `4.22` | release profile: `4.22`, `5.0`, `5.1` |
| `--name` | values name | template name override |
| `--namespace` | values namespace | template namespace override |
| `--cluster-name` | values name | cluster name in the ProvisioningRequest |
| `--site` | empty | `oCloudSiteId` in the ProvisioningRequest |
| `--uuid` | deterministic UUIDv5 | ProvisioningRequest name |
| `--pr-values` | | use an existing `pr-values.yaml` instead of the generated parameters |
| `--policy-version` | `main` | source version recorded on the policies |
| `--policy-repo` | | git repository used to resolve `--policy-version` |
| `--policy-revision` | | immutable revision, instead of resolving one |
| `--argocd` | false | also write `argocd-app.yaml` |
| `--argocd-repo` | `https://example.com/ocloud-gitops.git` | repository the Application follows |
| `--argocd-revision` | `HEAD` | revision the Application follows |
| `--argocd-path` | `.` | kustomization path in the repository |
| `--force` | false | write into a non-empty directory |

The output is deterministic: stable file names, stable formatting and no
timestamps. `gitops.json` records the release, policy source and a SHA-256 for
every file. `--policy-version` is a moving ref such as `main`; with
`--policy-repo`, `git ls-remote` resolves it to a commit, and
`--policy-revision` pins one explicitly. Pinning the revision in the manifest
is what makes a promotion reproducible.

The package never contains Secret payloads. The pull Secret is written with
empty data and the `ocloud.openshift.io/redacted` annotation. Supply the real
Secret outside the package, for example with a SealedSecret, an
ExternalSecret, or a kustomize `secretGenerator` overlay. `argocd-app.yaml`
points at the kustomization and is intentionally not one of its resources; apply
it to the Argo CD namespace after the package is in git.

`ocloud export` and `ocloud gitops export` write a portable, versioned site
bundle: infrastructure, ClusterTemplates and their defaults ConfigMaps,
hardware/firmware profiles, and values files. The manifest carries the source
release, policy source, file hashes and redactions.

```sh
ocloud export --bundle site-a.tar.gz --include infra,templates,hwprofiles,values --redact
ocloud export --bundle site-a.tar.gz --include infra,templates --pool example-pool
ocloud gitops export --bundle site-a.tar.gz --include infra,templates,hwprofiles,values --redact
ocloud gitops export --bundle site-a.tar.gz --include infra,templates --pool example-pool
```

| Flag | Default | Description |
|------|---------|-------------|
| `--bundle` | | tar.gz path to write (required) |
| `--include` | `infra,templates,hwprofiles,values` | sections to include |
| `--namespace` | `oran-o2ims` | namespace of infrastructure and templates |
| `--pool` | the only pool | ResourcePool to export |
| `--redact` | true | redact values file references; `--redact=false` refuses inline secrets |
| `--values` | | values file to include; repeatable |
| `--ocm-version` | `4.22` | source release profile |
| `--policy-version` | `main` | source version recorded in the manifest |
| `--policy-repo` | | git repository used to resolve `--policy-version` |
| `--policy-revision` | | immutable policy revision |

Bundles never contain Secret payloads, kubeconfigs or hub URLs. BMC
credentials stay on the hub; exported servers carry a
`bmc-<name>.yaml` placeholder, and any userinfo in a BMC address is always
stripped. `--values` files are included with `pullSecretFile`,
`sshPublicKeyFile`, passwords, tokens and kubeconfig references redacted.
With `--redact=false` the references are kept, but an export that finds
inline secret material is refused. The referenced files themselves are never
read into the archive.

`ocloud import` and `ocloud gitops import` validate the manifest schema,
release and every hash before writing anything. `--dry-run` previews the
changes; any other run requires `--confirm`. `--namespace`, `--pool` and
`--name` rewrite the objects, including the ClusterTemplate's references to
its defaults ConfigMaps.

```sh
ocloud import site-a.tar.gz --pool pool-b --dry-run
ocloud import site-a.tar.gz --namespace example-ns --pool pool-b --name site-b --confirm
ocloud import site-a.tar.gz --pool pool-b --credentials-dir ./bmc --confirm
ocloud gitops import site-a.tar.gz --pool pool-b --dry-run
ocloud gitops import site-a.tar.gz --namespace example-ns --pool pool-b --name site-b --confirm
ocloud gitops import site-a.tar.gz --pool pool-b --credentials-dir ./bmc --confirm
```

| Flag | Default | Description |
|------|---------|-------------|
| `--namespace` | bundle namespace | move namespaced objects |
| `--pool` | bundle pool | rename the ResourcePool |
| `--name` | bundle name | rename the ClusterTemplate and its ConfigMaps |
| `--dry-run` | false | report changes without writing |
| `--confirm` | false | required for a non-dry-run import |
| `--credentials-dir` | | directory with the BMC files named by the bundle |
| `--target-release` | bundle release | refuse a bundle from a different O-Cloud Manager release |

Servers are imported only when `--credentials-dir` holds the files named by
the bundle's placeholders. The promotion workflow is: export on the source
hub, copy the archive, supply secrets on the target hub, dry-run the import
with the new pool/name, then run it with `--confirm`.

## schema

`ocloud schema` is the machine-readable contract for the live command tree. It
prints an `ocloud/v1` envelope with every command path, positional argument,
flag, output mode, mutation class, example, exit code and error code. A single
command can be selected with spaces or dots.

```sh
ocloud schema
ocloud schema provision.create
ocloud schema provision.create --format jsonschema
ocloud schema --format jsonschema
```

| Flag | Default | Description |
|------|---------|-------------|
| `--format` | `json` | `json` for command metadata, `jsonschema` for JSON Schema |
| `-o` | | `json` or `yaml`; the schema is JSON unless `-o yaml` |

The metadata is generated from the cobra tree, so it cannot drift from the
binary. Global flags (`--kubeconfig`, `--context`, `--ca-file`, `--output`,
`--verbose`) appear on every command with `global: true`. Commands that only
print text are marked `textOnly`; commands that can return credentials or
secret material are marked `sensitive`; `mutation` is `read`, `write`, or
`destructive`.

The exit contract is:

| Exit | Meaning |
|------|---------|
| 0 | success |
| 1 | usage, invalid input, unsupported output, an artifact write failure, or an internal error |
| 2 | the command ran and one or more checks failed |
| 3 | not an O-Cloud Manager hub, authentication/authorization failure, or policy denial |
| 4 | the requested object was not found |
| 5 | the object already exists or changed underneath the operation |
| 6 | a remote API, registry, or BMC could not be reached |

Every failure also has a stable `OCM_*` code. With `-o json`, the error is a
single JSON envelope on stderr:

```json
{"schema":"ocloud/v1","kind":"Error","code":"OCM_NOT_A_HUB","message":"...","remediation":"...","retryable":false,"exitCode":3}
```

Text mode keeps the human remediation. Commands that cannot honor `-o` return
`OCM_UNSUPPORTED_OUTPUT` instead of silently printing text. A command that
writes a structured report and then fails a check still emits the report; the
error envelope follows it on stderr.

## mcp

`ocloud mcp serve` exposes the same metadata as Model Context Protocol tools
over stdio. It is read-only by default: only commands classified `read` are
listed. Writes require `--allow-write` and a policy file with an exact command
grant; destructive commands need `allowDestructive: true` at the top of the
policy and `destructive: true` on their grant.

```sh
ocloud mcp serve
ocloud mcp serve --allow-write --policy policy.json
ocloud mcp serve --allow-write --policy policy.json --audit-file mcp-audit.jsonl
```

| Flag | Default | Description |
|------|---------|-------------|
| `--allow-write` | false | allow write tools when a policy grants them |
| `--policy` | | default-deny policy file; required with `--allow-write` |
| `--audit-file` | stderr | append redacted JSON audit records to this file |

A policy is an exact allowlist. There are no wildcard commands:

```json
{
  "version": "v1",
  "allowDestructive": false,
  "allow": [
    {"command": "provision.status", "namespaces": ["spoke-*"]},
    {"command": "o2.alarms.ack", "namespaces": ["oran-o2ims"], "targets": ["alarm-*"]},
    {"command": "server.remove", "namespaces": ["pool-*"], "targets": ["server-*"], "destructive": true}
  ]
}
```

`namespaces` and `targets` use path-match patterns and are checked against
the `namespace` flag and the first positional target (or `name`, `cluster`,
`pool` flag). A grant with neither list allows any target for that command.
A destructive grant is ignored unless `allowDestructive` is also true.

Security properties:

- The model cannot choose `--kubeconfig`, `--context`, `--ca-file`, `-o`,
  `--confirm`, `--allow-reboot`, credential flags, or local file paths. Those
  are server-side, stripped from tool schemas, and supplied only after policy
  authorization. Tools whose required flags would need local file access are
  not exposed.
- Sensitive commands (`qe token`, `qe env`, `spoke kubeconfig`, `hub ca fetch`,
  `o2 login`, `ztp backup`, `provision logs`) are never exposed as read-only
  tools.
- Audit records contain the tool, redacted arguments, policy decision,
  duration and result code. Values for token, passphrase, secret, kubeconfig,
  credential, auth, and key flags are replaced with `[REDACTED]`.
- Tool annotations mark `readOnlyHint`, `destructiveHint`, `idempotentHint`,
  and `openWorldHint` from the same mutation metadata as `ocloud schema`.

A typical agent loop lists tools, calls a read-only diagnostic, and only then
requests a write that the operator's policy already allows. See
[SKILL.md](../SKILL.md) for safe workflows and a policy template.
## provision

### `ocloud provision create`, `list`, `status`, `logs`

Create and follow ProvisioningRequests, starting from
[`examples/provision-values.yaml`](../examples/provision-values.yaml):

```sh
ocloud provision create -f examples/provision-values.yaml --dry-run
ocloud provision create -f examples/provision-values.yaml
ocloud provision list
ocloud provision status                 # the only request on the hub
ocloud provision status <uuid> --watch  # until fulfilled
ocloud provision logs [uuid] [--since 24h]
ocloud provision logs <uuid> --since 24h
```

`create` requires the ClusterTemplate to be validated and checks
`templateParameters` against its `templateParameterSchema` locally. The
request name is a UUID. It comes from `uuid` in the values file, or the
existing request for the same cluster, or `.ocloud/state.yaml` next to the
values file, or it is newly generated and saved there. Re-running `create`
is safe, and a request whose spec differs from the file is refused.

`templateName` is the ClusterTemplate's `spec.name`, or `namespace~name` to
pick one namespace. O-Cloud Manager builds with the OCPBUGS-156492 fix
require `namespace~name` in the request; `create` reads the
ProvisioningRequest CRD and writes whichever form the hub takes, so the same
values file works on older and newer hubs.

For a single-node template, `create` also resolves `api` and the console name
and warns when they answer on different addresses: that is the multi-node
shape, and an SNO can only serve both if the node carries them, so the hub
would fail to import the cluster. The warning names the addresses and points
at `ocloud template scaffold --from-dns` and `ocloud lab extra-ips`. It never
blocks the create — the names may resolve only later.

`status` shows on one screen:
- the phase and every condition
- each allocated node with its BareMetalHost and hostname
- the NodeAllocationRequest and ClusterInstance conditions
- the AgentClusterInstall state and percentage
- the Agents (found by label in the pool namespace)
- the ManagedCluster's availability and its `templateId` label

When ACM cannot import the cluster, the ManagedCluster's
`ManagedClusterImportSucceeded` condition and its message are printed, with a
next step for the common causes. A dial timeout — the hub cannot reach the
spoke API — names the address and points at `ocloud lab dns-check`;
`--watch` carries the same line, so a stalled install no longer looks like a
slow one.

A long wait (`status --watch`, a day-2 `--watch`, `delete --wait`) reports and
retries an API server or network error, and gives up after 5 minutes of nothing
but errors. Errors a retry cannot fix, such as Forbidden, end it at once.

`--watch` prints a line whenever progress changes. It exits 0 once the
request is fulfilled. O-Cloud Manager retries a failed request by itself once
the cause is fixed, for example a missing `ztp-<namespace>`, so `--watch`
exits 1 only after the request has stayed failed for `--grace` (default 15m).

`ocloud provision logs [uuid] [--since 24h]` prints the log lines that mention
the request (its UUID, cluster name, BareMetalHosts or hostnames) from the
O-Cloud Manager controller, the hardware manager, the BareMetalHost operator
and Ironic, each prefixed with pod/container.

### `ocloud provision delete`

Deleting a request deletes the cluster O-Cloud Manager built for it, so it
needs `--confirm`:

```sh
ocloud provision delete <uuid> --dry-run          # the request and the hosts it would release
ocloud provision delete <uuid> --confirm --wait   # until the hosts are available again
```

Nothing is forced; O-Cloud Manager's finalizer does the cleanup.

### Plan: preview a change

`provision plan` renders the desired request, reads the live one and prints a
create/change/remove plan without writing anything. It covers the same paths as
the day-2 commands:

```sh
ocloud provision plan -f examples/provision-values.yaml
ocloud provision plan --id <uuid> -f params.yaml --exit-code
ocloud provision plan --id <uuid> --template-version v4-22-2
ocloud provision plan --id <uuid> --node-group controller --hwprofile example-sno -o json
```

- With only `-f`, the values file is a create request. The plan uses `uuid`
  from the file, the existing request for the same cluster, `--state`, or a
  generated UUID. `--state` defaults to `.ocloud/state.yaml` next to the values
  file. A generated UUID is only a preview; `create` saves the UUID it uses.
- With `--id` and `-f`, the file supplies `templateParameters` and the plan is
  the merge `provision update` would apply.
- With `--id` and `--template-version`, the plan is an upgrade and names the
  upgrade mechanism (`IBGU` or `ClusterVersion`) when one is configured.
- With `--id`, `--node-group` and `--hwprofile`, the plan is the hardware
  profile change.

Plans show dotted field paths and list indexes, redact sensitive values, and
warn about cluster-instance parameter changes after the request has rendered.
`--exit-code` returns 0 when there is no diff, 2 when the plan contains
changes, and 1 when the plan cannot be produced. `-o json` and `-o yaml` emit
the versioned `ocloud.plan/v1` document.

### Day-2: `update`, `upgrade`, `hwprofile-change`

```sh
ocloud provision update <uuid> -f params.yaml --dry-run
ocloud provision update <uuid> -f params.yaml
ocloud provision upgrade <uuid> --template-version v4-22-2
ocloud provision upgrade <uuid> --template-version v4-22-2 --dry-run
ocloud provision hwprofile-change <uuid> --node-group controller --hwprofile example-sno --dry-run
```

- **`update`** merges the file into `templateParameters`, so it may hold only
  what changes: maps merge, lists and scalars replace, and `null` removes a
  key. It shows the difference this makes (dotted paths, list indexes
  included), warns when a rendered request would have its cluster instance
  parameters rejected, and checks the merged result against the schema of the
  request's ClusterTemplate before patching, also with `--dry-run`.
- **`upgrade`** moves `spec.templateVersion` to another ClusterTemplate
  version, which must exist and be validated. O-Cloud Manager upgrades only
  when that template's `release` is higher than the ManagedCluster's
  `openshiftVersion`, and then needs `upgradeDefaults` on the template or
  `upgradeParameters` on the request. `upgrade`, with `--dry-run` too, refuses
  such a move without one, refuses a `clusterVersion` upgrade on a release that
  does not carry it out (4.22, where it names `imageBasedGroupUpgrade`
  instead), and warns when a move upgrades nothing.
- **`hwprofile-change`** sets the node group's `hwProfile` in the request's
  `templateParameters.hwMgmtParameters.nodeGroupData`, keeping the other
  entries, and checks the result against the schema. O-Cloud Manager then
  applies the profile's BIOS settings and firmware, which reboots the nodes.

Every command takes `--dry-run`, which prints the diff and writes nothing.
With `--watch`, they wait until O-Cloud Manager has seen the change
(`status.observedGeneration`) and reports the request `fulfilled`
(`hwprofile-change` also waits for `HardwareConfigured`), and exit non-zero if
it reports `failed`.

Before its first write, each of these commands captures a checkpoint. A
checkpoint failure aborts the mutation. `--checkpoint-dir` overrides the
`.ocloud/checkpoints` location and `--checkpoint-note` records a note in the
automatic checkpoint.

### Checkpoints and rollback

```
ocloud provision checkpoint <uuid> --note before-upgrade
ocloud provision checkpoint list <uuid>
ocloud provision checkpoint show <uuid> --to last
ocloud provision checkpoint show <uuid> --to 20261221T120000.000000000Z
```

`checkpoint` captures the ProvisioningRequest spec, its ClusterTemplate and
the ConfigMaps that template references. Secret payloads and status are not
stored. Files are written atomically at mode 0600 in
`.ocloud/checkpoints/<uuid>/<timestamp>.yaml`; `--dir` overrides the root.
`list` prints newest first, and `show` prints the checkpoint with sensitive
values redacted. `--to` selects a timestamp and defaults to `last`.

```
ocloud provision rollback <uuid> --dry-run
ocloud provision rollback <uuid> --to last --confirm
ocloud provision rollback <uuid> --to 20261221T120000.000000000Z --dry-run
```

`rollback` renders the captured declarative state through the Day 2 plan
engine and prints the restoration plan. It refuses to run while the request
is pending, progressing, deleting or has an unobserved generation. It also
refuses when live state has diverged from both the checkpoint and the expected
post-mutation state, so a later out-of-band edit is not silently overwritten.
`--dry-run` writes nothing; the write path requires `--confirm`.

Rollback restores only the captured spec/data. It never restores status,
resourceVersion, UID or other server-managed metadata. It restores hub
declarative state; it does not undo actions O-Cloud Manager already performed
on a spoke. Checkpoints are retained until the operator removes them.

### Drift: `provision drift`

`provision drift` compares a request with a desired values file or full
ProvisioningRequest manifest, and checks live template, hardware-profile and
infrastructure references:

```sh
ocloud provision drift <uuid> -f desired.yaml
ocloud provision drift <uuid> -f desired.yaml --fix --confirm
ocloud provision drift --all -o json
```

`-f` accepts a `pr-values.yaml` or a full ProvisioningRequest manifest. With
`--all`, every request is checked without a desired file and only live
consistency checks run; the missing desired source is reported as `unknown`.
`--ignore` excludes logical paths from the report.

Findings carry the object, path, desired value, live value and severity
(`info`, `warn` or `error`). Exit status is 0 when no drift is found, 2 when
drift is found, and 1 for collection or command errors.

`--fix` is restricted to metadata labels/annotations and
`hwMgmtParameters` hardware-profile references. It prints a Day 2 plan and
requires `--confirm`; it never changes `clusterInstanceParameters` or other
provisioning parameters. A fix stops if the request changed after collection.

## diagnose

### `ocloud diagnose`

`diagnose` walks the ProvisioningRequest, NodeAllocationRequest,
ClusterInstance, Agents, BareMetalHosts, ManagedCluster, ACM policies,
Kubernetes Events and O2 alarms, then prints ranked findings with the raw
evidence and a next step:

```sh
ocloud diagnose <uuid>
ocloud diagnose <cluster> --since 24h --timeline
ocloud diagnose <uuid> -o json
```

The target may be a ProvisioningRequest UUID/name or the cluster name. Without
a target, the only request on the hub is used. `--since` bounds Event, log and
alarm collection (default 24h). `--timeline` adds the merged condition, Event
and alarm stream. `--no-logs` skips pod log collection, which is bounded to
256 KiB per run.

Findings come from a curated, versioned signature set, not generated text.
Each finding shows its signature ID, severity, confidence, cause, evidence,
next step and verification command. Missing optional inputs (Events RBAC, O2
credentials, log pods) are reported as collection errors and do not hide the
evidence that was available.

Exit status is 0 when no terminal blocker is found, 2 when a terminal blocker
is found, and 1 for command/setup errors. `-o json` and `-o yaml` emit the
versioned `ocloud.diagnose/v1` document.

### `ocloud provision timeline`

`provision timeline` prints the same condition, Kubernetes Event and O2 alarm
stream in time order with relative offsets:

```sh
ocloud provision timeline <uuid> --since 24h
ocloud provision timeline <cluster> -o json
```

It accepts the same `--since` and `--no-logs` flags. `-o json` and `-o yaml`
emit the versioned `ocloud.timeline/v1` document.

## teardown

### `ocloud teardown plan`

`teardown plan` builds the dependency graph under a ProvisioningRequest and
prints the safe deletion order, shared objects, blockers and orphan candidates.
It is read-only unless `--apply` is given:

```sh
ocloud teardown plan <uuid>
ocloud teardown plan <uuid> --orphans
ocloud teardown plan <uuid> --apply --confirm
```

The graph covers the ProvisioningRequest, NodeAllocationRequest, AllocatedNodes,
BareMetalHosts, ClusterInstance, AgentClusterInstall, Agents, ManagedCluster,
ClusterTemplate, policies, ConfigMaps and referenced Secrets. Shared
ClusterTemplates, pull Secrets and BMC credentials are retained. BareMetalHosts
are released, not deleted, after their AllocatedNodes are removed.

`--orphans` also reports NodeAllocationRequests, AllocatedNodes,
ClusterInstances and ClusterTemplates whose owning request or cluster is gone.
`--apply` executes the reviewed plan and requires `--confirm`; it waits for the
ProvisioningRequest to disappear and for released hosts to become available.
`--interval` (default 5s) and `--timeout` (default 30m) bound those waits.
Applying is refused when the plan has blockers, such as an object that is
already deleting.

`-o json` and `-o yaml` emit the versioned `ocloud.teardown/v1` document. With
`--apply`, structured output contains both the plan and the apply results.

## ztp

Free the hosts a GitOps ZTP spoke holds, so O-Cloud Manager can provision
them, and be able to undo it:

```sh
ocloud ztp backup <cluster> --out ./backup
ocloud ztp teardown <cluster> --dry-run
ocloud ztp teardown <cluster> --confirm --wait
ocloud ztp power-off <cluster> --backup ./backup --dry-run
ocloud ztp power-off <cluster> --backup ./backup --confirm
ocloud ztp restore <cluster> --backup ./backup
ocloud ztp restore <cluster> --backup ./backup --dry-run
```

`ztp backup`, `ztp teardown` and `ztp power-off` refuse a spoke that
O-Cloud Manager provisioned: one whose ClusterInstance is owned by, or
labeled with, a ProvisioningRequest. Remove such a spoke with
`ocloud provision delete <uuid> --confirm`.

`backup` and `teardown` look for the Argo CD Applications in
`--argo-namespace` (default `openshift-gitops`).

| Command | What it does |
|---|---|
| `backup` | Saves the ClusterInstance, its pull and BMC Secrets, the BareMetalHosts, the ManagedCluster and the Argo CD Applications that manage the cluster (auto-detected, or `--argo-app`). Files are mode 600 in a mode 700 directory; they hold credentials, so keep them out of git. `--out` must not already hold `*.yaml` files, so a directory only ever holds one run. Exits non-zero, after writing what it read, when a node's BMC address or credentials are missing: do not tear down then. |
| `teardown` | Turns off Argo CD auto-sync and checks it stayed off, then deletes the ClusterInstance and ManagedCluster. Needs `--confirm`. Stops, even with `--dry-run`, when no Application is found for an existing ClusterInstance; `--no-argo` says none manages it. Nothing is forced. The Application then shows `OutOfSync`: expected, do not sync it. |
| `power-off` | Force-off every node of the backed-up cluster through its BMC (`ComputerSystem.Reset` `ForceOff`). A host is reported powered off only once its BMC says `Off`, waiting up to a minute. Touches only those systems, since a shared endpoint such as sushy-tools may serve other labs. Needs `--confirm`. |
| `restore` | Puts back the sync policy from the backup, so git rebuilds the spoke. `--automated` fills in automated sync with prune and self-heal for a backup taken after sync was already off. |

Deleting the ClusterInstance leaves the old nodes running, and they keep
holding the old API and ingress VIPs. Power them off before reusing their DNS
names, or a new cluster reusing them reaches the old API and its ManagedCluster
import fails on the API certificate.

## spoke

```sh
ocloud spoke list
ocloud spoke kubeconfig example-sno --out ./example-sno.kubeconfig
ocloud spoke kubeconfig example-sno --out ./example-sno.kubeconfig --server-ip 192.0.2.10
```

`spoke list` lists the hub's ManagedClusters: `NAME`, the `TEMPLATE` O-Cloud
Manager provisioned it from as `namespace/name` (the template ID when that
ClusterTemplate is gone, `-` when the cluster was only imported), and the ACM
`AVAILABLE` and `JOINED` conditions. The clusters O-Cloud Manager owns sort
first, so a hub that also runs plain ZTP answers "what does O-Cloud Manager
own" without scanning the column. ACM's `local-cluster`, which is the hub
itself, is left out. `-o json` and `-o yaml` print the same list, with the
ID also in `templateId`.

`spoke kubeconfig` writes the `<cluster>-admin-kubeconfig` Secret from the hub at
mode 600 and never prints it. `--server-ip` points it at a node IP and keeps
`tls-server-name` on the API DNS name, so the certificate is still checked
against that name. This keeps working when DNS or the VIPs are wrong,
without weakening TLS.

## verify

```sh
ocloud verify cluster example-sno --node-ip 192.0.2.10 --console-ca ./router-ca.pem
ocloud verify metrics example-sno --token "$TOKEN" --baremetal
```

`verify cluster` prints OK/WARN/FAIL with evidence and exits non-zero on any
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

`verify cluster --o2-endpoint <url>` also checks that the O2 APIs know the
cluster: its node cluster (FAIL if missing), cluster resources, alarms and
subscriptions (WARN when unreachable). The token comes from `o2 login` or
`--o2-token`; `--o2-ca` trusts a lab CA, and `--o2-server-name` verifies the
certificate under its own name when the endpoint is reached by IP.

`verify metrics` queries ACM Observability's `rbac-query-proxy` with your
token for series with `cluster="<cluster>"`, and with `--baremetal` for
`baremetal_*` hardware sensor series (none is a warning: a host is probably
detached).

## test

```sh
ocloud test run -f examples/provision-values.yaml
ocloud test run -f examples/provision-values.yaml --keep --save run.yaml
ocloud test run -f examples/provision-values.yaml --junit report.xml --evidence ./evidence
ocloud test run -f examples/provision-values.yaml --skip-o2 --timeout 2h
ocloud test cleanup --dry-run
ocloud test cleanup --confirm --wait
ocloud test cleanup --prefix ci- --dry-run
```

`test run` proves the whole provisioning path from one values file, the same
file `provision create -f` reads:

1. **create**: the ProvisioningRequest, labeled `test.ocloud-cli/scenario`. It
   refuses a cluster that already has a request, so every run starts from a
   clean hub
2. **validation**, **hardware**, **install**, **post-provisioning**: one step
   each, done when `ProvisioningRequestValidated`, `HardwareProvisioned`,
   `ClusterProvisioned` and `ConfigurationApplied` turn True (the same on 4.22
   and 5.x). A request failed for longer than `--grace`, or not fulfilled
   within `--timeout` (default 3h), fails the step it stopped in
3. **verify cluster**: the checks of `ocloud verify cluster`, taking the same
   `--node-ip`, `--api-host`, `--console-url` and `--console-ca`
4. **o2 smoke**: the checks of `ocloud o2 smoke`. The endpoint and token come
   from `o2 login`, or `--o2-endpoint`, `--o2-token`, `--o2-ca`,
   `--o2-server-name` and `--o2-token-cache`; `--skip-o2` skips the step.
   The run refuses to start when there is no saved token, or when it expires
   before `--timeout` ends, rather than failing here an hour in. `o2 login`
   mints a 1h token by default, so log in with a `--duration` that covers the
   run (the error suggests one)
5. **teardown**: deletes the request and waits until its hosts are
   `available` again (`--delete-interval`, `--delete-timeout`)

Each step prints PASS, FAIL or SKIP with its time and evidence. The run stops at
the first failure, leaves the request in place for debugging, and exits
non-zero. `--keep` leaves a passing cluster in place too. `--save FILE` writes
the report as YAML, and `-o json|yaml` prints it.

`--junit FILE` writes one JUnit test case per scenario step with stable names,
timings, failure details and skipped steps. `--evidence DIR` writes a
`scenario.json`, a `timeline.json`, the redacted input values, and a
`manifest.json` with per-file hashes. On a failed run it also includes a
must-gather bundle. The evidence directory must be empty or absent.

A scenario failure exits non-zero with the report and `OCM_CHECK_FAILED`
(exit 2). An artifact write failure is `OCM_ARTIFACT` (exit 1) and says
`artifact write failed`, so CI can tell a provisioning failure from a
reporting failure. A failure to collect the support bundle is reported as
`evidence collection failed` with the underlying OCM code and exit status,
not as an artifact failure. Infrastructure errors before the scenario starts
(kubeconfig, hub detection, O2 authentication) keep their own OCM codes.

The composite action in
[`.github/actions/provision-acceptance`](../.github/actions/provision-acceptance/README.md)
builds the CLI, runs `test run`, and uploads the JUnit report and evidence
with `actions/upload-artifact`. It reads the kubeconfig from a runner path and
never writes credentials into the workspace.

`test cleanup` removes what earlier runs left behind:
- ProvisioningRequests labeled by `test run`, and with `--prefix`, those whose
  cluster name starts with it. Each is deleted the way `provision delete` does
  it, so O-Cloud Manager tears the cluster down
- NodeAllocationRequests whose ProvisioningRequest is gone (they share its
  name), and AllocatedNodes whose NodeAllocationRequest is gone
- with `--prefix`, ClusterTemplates whose name starts with it and that no
  remaining request uses

It needs `--confirm`; `--dry-run` lists everything and why. `--wait` waits for
each request to be gone and its hosts free (`--interval`, `--timeout` per
request). Objects already being deleted are reported and left alone, and
nothing is forced.

## qe

```sh
ocloud qe init --wait                      # set the hub up for the suite
ocloud qe init --dry-run                   # the plan, changing nothing
ocloud qe precheck                         # check it
ocloud qe precheck --print-env             # the suite's exports
ocloud qe env --dir ~/.config/ocloud/qe    # write the suite's inputs
source ~/.config/ocloud/qe/oran.env
make run-tests                             # in eco-gotests
ocloud qe teardown --dry-run               # what it would remove
ocloud qe teardown                         # remove the mock SMO again
```

These commands run the O-RAN suite in
[eco-gotests](https://github.com/rh-ecosystem-edge/eco-gotests/tree/main/tests/cnf/ran/oran)
against a lab hub and spoke without the QE CI setup.

### qe init

`qe init` adds what a lab hub is missing for the suite. Each step only creates
what is missing and leaves what someone else configured alone, so running it
again changes nothing:

| Step | What it does | Skipped when | Flag |
|---|---|---|---|
| cloudID | Sets the Inventory `spec.cloudID` to a new UUID (or `--cloud-id`) | It is already set | `--skip-cloud-id` |
| test client | Creates the `--test-client` ServiceAccount in the O-Cloud Manager namespace and binds it to `oran-o2ims-admin-role` (`oran-o2ims-test-client-binding`, as upstream's testing manifest names it) | They already exist | `--skip-test-client`, `--test-client` |
| ClusterTemplate | Copies the first validated template of the family (its lowest version name, chosen for stability) to `<name>.<affix>-v1`, with its defaults ConfigMaps and without `templateId` | `-v1` exists, the source is managed by Argo CD (add it to the Git repo instead), or its `spec.name` is not `--template` | `--skip-template`, `--from-template` |
| mock SMO | Deploys the oran-mock-smo server, its RBAC, a serving-cert Service and the Route `<--smo-subdomain>.<apps domain>` in `--smo-namespace` | `oran-smo-server` already exists | `--skip-smo`, `--smo-image` |
| SMO registration | Writes the router CA to ConfigMap `o2ims-smo-ca-bundle` and points the Inventory `spec.smo` at the mock SMO | The Inventory registers another SMO | `--skip-smo` |

A hub whose templates are not laid out as a family, for example
`<name>.v5-0-1` in a namespace `<name>-tpl`, can start one from any of them:

```sh
ocloud qe init --template <name> --affix v5-0 --from-template <name>-tpl/<name>.v5-0-1
```

With `--from-template namespace/name`, `--template` and `--affix`, `qe init`
creates the namespace `<name>-<affix>` and its policy namespace, copies the
template there as `<name>.<affix>-v1` with its defaults ConfigMaps, and copies
the ConfigMaps its clusterInstance defaults name in `extraManifestsRefs`.

The mock SMO runs without OAuth (`USE_KUBERNETES_AUTH=false`). That matches
an Inventory without `spec.smo.oauth`, which is what token mode needs, so
Keycloak is not required. OAuth mode and spec 89915's OAuth path still need
the QE setup from eco-ci-cd (`playbooks/ran/hub-sno-oran-setup.yml`).

O-Cloud Manager registers with the SMO only while `SmoRegistrationCompleted`
is not True. When the mock SMO was redeployed behind a URL that is already
registered, `qe init` removes and restores `spec.smo` so the new mock hears
the registration. It does the same when the registration is not True yet:
calls to an SMO that was not serving leave O-Cloud Manager retrying with a
backoff that can reach minutes, and changing `spec.smo` makes it retry at
once. Before touching the registration, `qe init` waits for the mock SMO's
pod to be ready, and for an `oran-smo` namespace left terminating by a
recent `qe teardown` to be gone. `--wait` waits until the Inventory reports
the mock SMO registered; `--dry-run` prints the plan without changing the
hub.

### qe precheck

`qe precheck` checks a hub for what the suite needs, and prints OK/WARN/FAIL.
A failing check names the specs it breaks and how to fix it. It exits
non-zero on any FAIL.

| Check | FAIL or WARN when | Specs it breaks |
|---|---|---|
| O-Cloud Manager, operand pods | No CSV, or pods not ready | all |
| test client | `<ocm-namespace>/test-client` is missing (`--test-client`) | all, in token mode |
| Inventory cloudID | `spec.cloudID` is empty, so `globalCloudId` is the nil UUID | 89890 |
| SMO registration | `spec.smo.url` is empty, or `SmoRegistrationCompleted` is not True; O2 IMS then rejects every callback with `400 callback URL validation failed` | 89880-89883, 89886, 89900, 89901, alarms |
| mock SMO | `oran-smo-server` is missing or unavailable in `--smo-namespace`, or its Ingress/Route host differs from the SMO URL | notification and alarms specs |
| Keycloak realm | No finished KeycloakRealmImport (WARN: token mode works without it) | OAuth mode, 89915 |
| ClusterTemplate `<name>.<affix>-v1` | Missing or not validated. The family is inferred when the hub has one; otherwise pass `--template` and `--affix` | 82941, 82942, provisioning |
| provisioning templates | Any of v7-v12, v14-v20 missing (WARN) | `provision`, `post-provision`, `metal3-day2` |
| ORAN-eligible Agents | No installed Agent from a ClusterTemplate | cluster-api |
| O2 IMS API | The API fails as the test client (WARN when skipped) | all |
| ClusterResourceTypes | A type no ClusterResource uses (WARN) | 89876, 89877 on older eco-gotests |
| spoke cluster | `--spoke-kubeconfig` is unreachable, for example a stale CA (WARN when not given) | post-provision |

The command only reads. For the O2 check it mints a 10-minute token for the
test client and verifies the endpoint's certificate against `--o2-ca`, or
else the hub's default router CA from `openshift-config-managed`. The
endpoint is `https://` plus the Inventory ingress host, or `--endpoint`.
`--skip-o2` leaves the API out.

`--print-env` prints the suite's inputs as shell exports instead of the
report: the kubeconfigs, `ECO_CNF_RAN_HUB_APPS_DOMAIN`, the template affix,
the mock SMO namespace and subdomain. The token line is an `ocloud qe token`
command, so no token is printed. `-o json` and `-o yaml` print the checks and
the same values.

### qe env

`qe env --dir DIR` writes everything the suite reads, so a run needs no
manual `oc` steps:

| File | Suite input |
|---|---|
| `<spoke>.kubeconfig` | `KUBECONFIG`: the spoke's admin kubeconfig from the hub, unless `--spoke-kubeconfig` is given |
| `provisioningrequest.yaml` | `ECO_CNF_RAN_PROVISIONING_REQUEST_PATH`: the spoke's ProvisioningRequest, reduced to its name and spec |
| `oran.env` | The exports, with absolute paths so it can be sourced from any directory |

The ProvisioningRequest is the only one for the suite's template family, or
`--provisioning-request`; the spoke is its `clusterName`, or `--spoke`.
`oran.env` exports it as `ECO_CNF_RAN_SPOKE1_NAME`, so the suite does not
have to parse it from the kubeconfig's server. The directory and files are
mode 700/600, since the kubeconfig is cluster-admin.

`--spoke-kubeconfig PATH` exports `KUBECONFIG` as that file, used as it is,
and writes no `<spoke>.kubeconfig`. Use it when the hub's copy does not work
from where the suite runs, for example a lab whose API DNS is stale and whose
own kubeconfig points at the node IP with `tls-server-name` set.

### qe token

`qe token` prints a token for the test client (`--test-client`, 2 hours by
default) with the audiences the hub's release expects. `oran.env` calls it,
so each `source` mints a fresh token and none is stored. `--duration` takes
10m to 24h; a longer token needs `--allow-long-token`.

### qe teardown

`qe teardown` removes the test client ServiceAccount and its binding, and what
`qe init` deployed for the mock SMO: the Inventory `spec.smo`, the
`o2ims-smo-ca-bundle` ConfigMap, the cluster roles and bindings, and the
namespace. It only removes what `qe init` marked as its
own:

- objects labeled `app.kubernetes.io/managed-by=ocloud-qe`, which `qe init`
  sets on everything it creates
- an Inventory registration recorded in the `qe.ocloud-cli/registered-smo`
  annotation

Anything else, such as an SMO from the eco-ci-cd setup, is reported as
skipped. The CA bundle ConfigMap is kept while the Inventory still names it.
Hubs set up before `qe init` added these marks need `--force`. Run
`--dry-run` first: `--force` deletes the whole `--smo-namespace`. It never
deletes an unmarked test client, since `qe init` has always marked its own.

The cloudID and the `-v1` ClusterTemplate, with any namespace created for it,
are kept: changing the cloudID changes the O-Cloud's global ID, and the
template may be in use.

## nar

```sh
ocloud nar list [--cluster NAME]
ocloud nar show <request>
```

`nar` shows each NodeAllocationRequest's cluster, site, Provisioned condition
and the nodes it allocated (from `status.properties.nodeNames`, else its
AllocatedNodes).

## node

```sh
ocloud node list [--nar <request>]
ocloud node show <allocated-node>
```

`node` shows each AllocatedNode's group, the BareMetalHost behind it
(`hwMgrNodeNs`/`hwMgrNodeId`), hostname, hardware profile and conditions. BMC
addresses are printed with any embedded credentials removed.

`provision status` uses the same readers for its Nodes section.

## hwprofile

```sh
ocloud hwprofile list
ocloud hwprofile show example-sno
ocloud hwprofile show example-sno --export > profile.yaml   # a manifest for apply -f
ocloud hwprofile apply -f examples/hardwareprofile-4.22.yaml --dry-run
ocloud hwprofile delete example-sno --dry-run
ocloud hwprofile delete example-sno --confirm
```

`hwprofile` manages BIOS settings and firmware:
- `show` lists which ClusterTemplates' cluster-instance defaults and which
  AllocatedNodes reference the profile
- `apply` validates first (`spec.bios` present, firmware URLs absolute, no
  duplicate firmware components, no catalog images combined with inline
  firmware), then creates or updates
- `delete` refuses while anything still uses it

[`examples/hardwareprofile-4.22.yaml`](../examples/hardwareprofile-4.22.yaml)
(inline firmware) and
[`examples/hardwareprofile-5.1.yaml`](../examples/hardwareprofile-5.1.yaml)
(FirmwareCatalog references) show both shapes; a test validates them.

## firmware

```sh
ocloud firmware catalog list                          # 5.x only, every namespace
ocloud firmware catalog show dell-xr8620t             # in the O-Cloud Manager namespace
ocloud firmware catalog show dell-xr8620t -n oran-o2ims
```

`firmware catalog` reads the `FirmwareCatalog` CRD, which exists only in
O-Cloud Manager 5.x. On 4.22 the command says so and exits non-zero.

The catalog is namespaced: each namespace holds the catalog its
HardwareProfiles reference. `show` looks in `-n`, defaulting to the namespace
O-Cloud Manager is installed in; when the name is not there, the error says
where it was found. `list` stays cluster-wide and its `NAMESPACE` column says
which namespace each catalog belongs to.

## lab (lab-only)

```sh
ocloud lab dns-check --cluster example-sno --domain example.com --node-ip 192.0.2.10
ocloud lab extra-ips --cluster example-sno --ips 192.0.2.10,192.0.2.11            # print
ocloud lab extra-ips --cluster example-sno --ips 192.0.2.10 --day0                # extra-manifest ConfigMap
ocloud lab extra-ips --cluster example-sno --ips 192.0.2.10 --apply --wait        # one reboot
ocloud lab extra-ips --cluster example-sno --ips 192.0.2.11 --apply --server-ip 192.0.2.10
```

`--wait` returns once the master pool runs a rendered config that includes the
change. The node reboots meanwhile, so failed reads are reported and retried
until `--timeout`.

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

`--apply` reads the spoke's kubeconfig from the hub, where the server is the
API DNS name — which is exactly what is broken when this command is needed.
`--server-ip` rewrites the server to the node's address and keeps
`tls-server-name` set to the DNS name, the same rewrite
`ocloud spoke kubeconfig --server-ip` performs, so the certificate is still
verified.

## o2

The O2 IMS REST APIs. `--endpoint`, `--token`, `--o2-ca` and
`--o2-server-name` are described in [configuration.md](configuration.md#o2-endpoint-and-token).
The endpoint and the router CA default to what the hub reports, so with a hub
`--kubeconfig` only a token is needed.

### Login

```sh
ocloud o2 login --service-account oran-o2ims/test-client
ocloud o2 locations --token "$(ocloud qe token)"   # no login needed
ocloud o2 login --endpoint https://o2ims.apps.example.com --service-account oran-o2ims/test-client
ocloud o2 login --endpoint https://o2ims.apps.example.com --token "$TOKEN"
```

With `--service-account`, the token lasts `--duration` (1 hour by default,
10m to 24h; a longer one needs `--allow-long-token`). `--audience`,
repeatable, overrides the audiences the hub's release expects.

### Smoke

```sh
ocloud o2 smoke
ocloud o2 smoke --metrics
ocloud o2 smoke --save before.yaml
ocloud o2 smoke --compare before.yaml
```

Checks that every O2 service answers after a deploy. For each service
(inventory, cluster, artifacts, provisioning and monitoring) it GETs
`/<api>/api_versions` and reports the HTTP status, the `Version` response
header, and the `uriPrefix` and versions in the body; then it runs the
service's list calls — locations, sites, pools, resources, resource types,
subscriptions, clusters, cluster types, templates, provisioning requests and
alarms — and reports the count or the error. The result is a PASS/FAIL table,
and any failure exits non-zero. `--metrics` also GETs `/metrics`, which needs a
token with the Prometheus role.

`--save FILE` writes the report, and `--compare FILE` prints what changed
against an earlier one (`changed`, `added` or `removed` per check), so a deploy
can be checked before and after.

### Conformance

```sh
ocloud o2 conformance
ocloud o2 conformance --level full --allow-mutate --callback-url https://example.com/callback -o json
```

`core` is read-only: API versions, inventory list/get, filtering and field
selection, alarm v1/v2 tolerance, 405 handling and RFC 7807 problem details.
`full` adds subscription create/get/delete and callback validation. Mutating
checks require `--allow-mutate` and `--callback-url`; without them they report
SKIP rather than a false PASS or FAIL. `--level` defaults to `core`.

Each check reports PASS, FAIL or SKIP with a specification reference and
duration. `-o json` emits the versioned `ocloud.conformance/v1` document.
`--profile 4.22|5.0|5.1` records the O-Cloud release profile in that document.
Exit status is 0 when no check fails and 2 (`OCM_CHECK_FAILED`) when a check
fails.

### Inventory

```sh
ocloud o2 pools
ocloud o2 resources [--pool ID]
ocloud o2 resource-types
ocloud o2 locations
ocloud o2 sites
```

### Clusters, provisioning, alarms and subscriptions

```sh
ocloud o2 clusters
ocloud o2 clusters types
ocloud o2 provisioning list
ocloud o2 provisioning get <id>
ocloud o2 alarms
ocloud o2 alarms ack <alarm-id>
ocloud o2 alarm-config show
ocloud o2 alarm-config set -f patch.yaml --dry-run
ocloud o2 subscriptions
ocloud o2 subscriptions create --callback https://smo.example.com/events --event-types CREATE
ocloud o2 subscriptions delete <id> --confirm
```

`subscriptions create` takes the `--callback` URL, an optional `--consumer-id`
and an optional `--event-types` filter.

`o2 clusters`, `provisioning`, `alarms` and `subscriptions` read the cluster
(v1), provisioning (v1) and monitoring APIs. The alarms API version comes
from the O-Cloud Manager profile: `v1` on 4.22 and 5.0, `v2` on 5.1. Alarms can be
acknowledged, and the alarm service configuration is readable and
merge-patchable (with a printed diff; `--dry-run` writes nothing).
`subscriptions delete` refuses without `--confirm`.

### Artifacts

```sh
ocloud o2 artifacts
ocloud o2 artifacts defaults <template-id>
```

The client types follow the OpenAPI specs vendored under
[`api/o2/spec`](../api/o2/spec) (release 4.22 and 5.1), refreshed with
`hack/o2-sync.sh RELEASE` from an oran-o2ims checkout. `clusterResourceGroups`
(5.x) is exposed on the cluster type.
