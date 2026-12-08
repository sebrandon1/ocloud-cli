# Walkthrough: an SNO provisioned through O-Cloud Manager with only `ocloud`

This is the v0.1 acceptance path: everything is done with `ocloud`, and every
step says what a good result looks like. Replace the placeholders with your
own values; nothing here is specific to a lab.

Required: a hub with O-Cloud Manager installed, ACM with at least one
imported cluster, and a kubeconfig for the hub. The servers are onboarded in
step 2.

```sh
export OCLOUD_HUB="--kubeconfig ~/.kube/hub --ca-file ./hub-ca.pem"
```

## 0. Get a kubeconfig that works

```sh
ocloud hub ca fetch --out ./hub-ca.pem
```

Compare the printed SHA-256 fingerprints with the hub's own before using the
file. A passing `ocloud hub info` then shows the O-Cloud Manager version and
its profile:

```sh
ocloud $OCLOUD_HUB hub info
```

Expected: `O-Cloud Manager  <version>  Succeeded  yes  oran-o2ims  4.22` (or
`5.1`), and the Inventory row with `READY yes`.

## 1. Pre-flight the hub

```sh
ocloud hub doctor
```

Expected: every line `OK` except possibly `pruned image sets`, which names
image sets that no longer exist; pick a different one in step 3.
`WARN` lines are explained in their fix hint.

## 2. Onboard the hardware

The hierarchy and the hosts come first: O-Cloud Manager only allocates servers
that are in one of its resource pools. `lab.yaml` describes both — start from
[`examples/lab.yaml`](../examples/lab.yaml).

```sh
ocloud infra apply -f ./lab.yaml --dry-run
ocloud infra apply -f ./lab.yaml
```

Expected: one line per object with `created` (or `unchanged` on a re-run).

Hosts that still belong to a GitOps ZTP spoke have to be released first, or
`server add` refuses because the same BMC address is already in use:

```sh
ocloud ztp backup <old-cluster> --out ./ztp-backup
ocloud ztp teardown <old-cluster> --dry-run
```

The two ways to onboard a host:

```sh
# Reuse the hosts of an existing ClusterInstance (the usual reprovision path)
ocloud server import --from-clusterinstance <ns>/<clusterinstance> \
  --pool <pool> --server-type <type> --dry-run
ocloud server import --from-clusterinstance <ns>/<clusterinstance> \
  --pool <pool> --server-type <type>

# Or add them from lab.yaml, which carries the BMC address and the network
ocloud server add -f ./lab.yaml --dry-run
ocloud server add -f ./lab.yaml
```

Then wait for inspection. This prints the hardware summary (CPU, RAM, disks,
NICs) when the host reaches `available`:

```sh
ocloud server inspect-wait <host> --namespace <pool>
```

Expected: `available` and `inspected`, then the summary. The by-path disk
names are the ones to use for `rootDeviceHints.deviceName` in the template
defaults.

If the new cluster reuses DNS records that point at a different node IP — lab
DNS written for a multi-node install — the node has to answer on those
addresses too. OVN-Kubernetes moves only the primary address to `br-ex`, so do
this at day 0, in the template, rather than repairing the cluster afterwards:

```sh
# detect them: api, api-int and the console name minus the node's own address
ocloud template scaffold -f ./values.yaml --from-dns --node-ip <node-ip> --cluster <cluster>

# or name them, when the addresses are known but not yet in DNS
ocloud template scaffold -f ./values.yaml --extra-ips <api-vip>,<ingress-vip>
```

`--cluster` defaults to the values name; the DNS records carry the cluster's
name, which is not always the template's.

Both render an extra-manifests ConfigMap and reference it from the template's
`extraManifestsRefs`, which the operator copies into the cluster before
install, so no second reboot is needed. `ocloud lab extra-ips` is the day-2
repair for a cluster that is already installed; the clean fix is correct DNS
records.

## 3. Write a ClusterTemplate

Build a values file with `template init`, or copy
[`examples/template-values.yaml`](../examples/template-values.yaml), then
check it before anything reaches the hub:

```sh
ocloud template init -f ./values.yaml
ocloud template check -f ./values.yaml --node-ip <node-ip>
ocloud template scaffold -f ./values.yaml --out ./manifests
ocloud template scaffold -f ./values.yaml --apply
ocloud template validate <namespace>/<name>.<version> --wait
```

Expected: `template validate` prints `OK` for the defaults, the
`cluster-version` label, the image set version, the release image, the policy
defaults and the policy namespace, then `OK operator validation`.

## 4. Provision

Write `provision-values.yaml` (see
[`examples/provision-values.yaml`](../examples/provision-values.yaml)), with
`templateName`, `templateVersion` and the `templateParameters` from
`ocloud template schema`:

```sh
ocloud template schema <namespace>/<name>.<version>
ocloud provision create -f ./provision-values.yaml --dry-run
ocloud provision create -f ./provision-values.yaml
ocloud provision status --watch
```

Expected: `provision status` shows the phase moving through `progressing` to
`fulfilled`; on this hub that took about 75 minutes for an SNO. `--watch`
prints a line per change and exits 0 on `fulfilled`. A `failed` phase that
clears within `--grace` is normal (the operator retries).

## 5. Prove it is managed, and reachable

```sh
ocloud nar list
ocloud node list --nar <request-uuid>
ocloud spoke kubeconfig <cluster> --out ./<cluster>.kubeconfig
ocloud verify cluster <cluster> --node-ip <node-ip>
ocloud verify cluster <cluster> --node-ip <node-ip> \
  --o2-endpoint https://o2ims.apps.<domain> --o2-token "$O2_TOKEN"
```

Expected: `nar`/`node` show the allocated host in its pool namespace; `verify`
prints `OK` for the managed cluster (operator-set templateId), the hosts, the
API certificate match and the console, and, with `--o2-endpoint`, that the O2
node cluster is listed.

## 6. Day-2 (optional)

```sh
ocloud provision update <uuid> -f changed-params.yaml --dry-run
ocloud provision upgrade <uuid> --template-version <new-version> --dry-run
ocloud provision hwprofile-change <uuid> --node-group controller --hwprofile <profile> --dry-run
```

Each prints only a diff; drop `--dry-run` to apply, and add `--watch` to wait
for the matching condition.

## 7. Tear down (optional, destructive)

```sh
ocloud ztp teardown <cluster> --dry-run
ocloud provision delete <uuid> --confirm --wait
```

`teardown` is for GitOps spokes; `provision delete` deletes the cluster built
through O-Cloud Manager and waits for its hosts to be available again. Both
need `--confirm`; nothing is forced.
