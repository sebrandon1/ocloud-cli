# Walkthrough: an SNO provisioned through O-Cloud Manager with only `ocloud`

This is the v0.1 acceptance path: everything is done with `ocloud`, and every
step says what a good result looks like. Replace the placeholders with your
own values; nothing here is specific to a lab.

Required: a hub with O-Cloud Manager installed and a kubeconfig for it. The
hub also needs what upstream lists in its
[prerequisites](https://github.com/openshift-kni/oran-o2ims/blob/release-4.22/docs/user-guide/prereqs.md):

- Advanced Cluster Management 2.15 or newer, with the SiteConfig operator
  enabled (and the Observability service)
- OpenShift GitOps and Topology Aware Lifecycle Manager
- a default StorageClass, with 20 Gi free for the operator's database

`ocloud hub doctor` (step 1) checks these, except the free space.

The servers are onboarded in step 2.

## 0. Get a kubeconfig that works

```sh
export KUBECONFIG=~/.kube/hub
ocloud hub ca fetch --out ./hub-ca.pem
```

Compare the printed SHA-256 fingerprints with the hub's own before using the
file. Then pass it to every command that follows:

```sh
ocloud() { command ocloud --ca-file "$PWD/hub-ca.pem" "$@"; }
ocloud hub info
```

A hub whose certificate your machine already trusts needs neither the fetch nor
the function.

Expected: `O-Cloud Manager  <version>  Succeeded  yes  oran-o2ims  4.22` (or
`5.0` or `5.1`), and the Inventory row with `READY yes`.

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

There are two ways to onboard a host. Pick one.

**Free hosts**, from `lab.yaml`, which carries the BMC address and the network:

```sh
ocloud server add -f ./lab.yaml --dry-run
ocloud server add -f ./lab.yaml
```

**Hosts of a GitOps ZTP spoke** have to be released first, because `server add`
and `server import` refuse a BMC that another BareMetalHost still uses.

> **This destroys the old cluster.** `teardown` deletes it and `power-off`
> turns its machines off. Read both dry runs first.

```sh
# 1. save what the rebuild needs; the directory holds credentials, keep it out of git.
#    Stop if it notes a Secret it could not read: steps 3 and 4 need the BMC ones.
ocloud ztp backup <old-cluster> --out ./ztp-backup

# 2. delete the spoke and wait for its hosts to be released
ocloud ztp teardown <old-cluster> --dry-run
ocloud ztp teardown <old-cluster> --confirm --wait

# 3. power the old nodes off, or they keep holding the API and ingress addresses
ocloud ztp power-off <old-cluster> --backup ./ztp-backup --dry-run
ocloud ztp power-off <old-cluster> --backup ./ztp-backup --confirm

# 4. onboard the same hosts from the backup
ocloud server import --from-backup ./ztp-backup --pool <pool> --server-type <type> --dry-run
ocloud server import --from-backup ./ztp-backup --pool <pool> --server-type <type>
```

Keep that order: powering off after the import would interrupt inspection.
`server import --from-clusterinstance` reads a ClusterInstance that is still on
the hub, so it cannot be used here.

Then wait for inspection. This prints the hardware summary (CPU, RAM, disks,
NICs) when the host reaches `available`:

```sh
ocloud server inspect-wait <host> --namespace <pool>
```

Expected: `available` and `inspected`, then the summary. The by-path disk
names are the ones to use for `rootDeviceHints.deviceName` in the template
defaults.

## 3. Write a ClusterTemplate

The scaffolded template binds no ACM policies and carries no upgrade settings,
so the cluster is installed but not configured further. For day-2 configuration
see upstream's
[GitOps layout](https://github.com/openshift-kni/oran-o2ims/blob/release-4.22/docs/user-guide/gitops-layout-and-setup.md).
The rendered files include the pull secret: keep them out of git
([why](https://github.com/openshift-kni/oran-o2ims/blob/main/docs/user-guide/secrets-management.md)).

Build a values file with `template init`, or copy
[`examples/template-values.yaml`](../examples/template-values.yaml):

```sh
ocloud template init -f ./values.yaml
```

If the new cluster reuses DNS records that point at a different node IP — lab
DNS written for a multi-node install — the node has to answer on those
addresses too. OVN-Kubernetes moves only the primary address to `br-ex`, so do
this at day 0, in the template, rather than repairing the cluster afterwards:

```sh
# detect them: api, api-int and the console name minus the node's own address
ocloud template scaffold -f ./values.yaml --from-dns --node-ip <node-ip> --cluster <cluster> \
  --out ./manifests

# or name them, when the addresses are known but not yet in DNS
ocloud template scaffold -f ./values.yaml --extra-ips <api-vip>,<ingress-vip> --out ./manifests
```

`--cluster` defaults to the values name; the DNS records carry the cluster's
name, which is not always the template's.

Both render an extra-manifests ConfigMap and reference it from the template's
`extraManifestsRefs`, which the operator copies into the cluster before
install, so no second reboot is needed. `ocloud lab extra-ips` is the day-2
repair for a cluster that is already installed; the clean fix is correct DNS
records.

Then check the file before anything reaches the hub, and apply it:

```sh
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
clears within `--grace` is normal (the operator retries). A hardware
provisioning timeout or failure is not retried: delete the request and create
it again.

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

After install, O-Cloud Manager accepts changes to
`policyTemplateParameters`, to extra labels and annotations, and to the
hardware profile. Other cluster instance parameters are fixed
([upstream](https://github.com/openshift-kni/oran-o2ims/blob/release-4.22/docs/user-guide/cluster-configuration.md)).

**Parameters.** Put what changes under `templateParameters` in a values file,
or edit `provision-values.yaml`. The file is merged into the request, and the
result is checked against the template's schema.

```sh
ocloud provision update <uuid> -f ./provision-values.yaml --dry-run
ocloud provision update <uuid> -f ./provision-values.yaml
ocloud provision status <uuid>
```

**Hardware profile.** Create the HardwareProfile (`ocloud hwprofile apply`),
then switch the node group to it. The group is `controller` on 4.22 and
`master` on 5.x. The host reboots to apply it.

```sh
ocloud provision hwprofile-change <uuid> --node-group controller --hwprofile <profile> --dry-run
ocloud provision hwprofile-change <uuid> --node-group controller --hwprofile <profile> --watch
```

**Upgrade.** O-Cloud Manager upgrades only when the new template's `release` is
higher than the cluster's version and it carries `upgradeDefaults` (an
image-based upgrade for an SNO on 4.22, which also needs a seed image and the
LCA and OADP operators on the spoke). Put them under `upgradeDefaults` in the
template values file, as in the
[upgrade guide](https://github.com/openshift-kni/oran-o2ims/blob/release-4.22/docs/user-guide/upgrade.md), with a new `version`, `release` and `imageSet`, then
`template scaffold` again:

```yaml
upgradeDefaults:
  imageBasedGroupUpgrade:
    ibuSpec:
      seedImageRef:
        image: registry.example.com/seed:4.22.2
        version: 4.22.2
    plan:
      - actions: [Prep]
        rolloutStrategy: {maxConcurrency: 1, timeout: 15}
```

```sh
ocloud provision upgrade <uuid> --template-version <new-version> --dry-run
```

Drop `--dry-run` to apply, and add `--watch` to wait for the result.

## 7. Tear down (optional, destructive)

```sh
ocloud provision delete <uuid> --confirm --wait
```

`provision delete` deletes the cluster built through O-Cloud Manager and waits
for its hosts to be available again. It needs `--confirm`; nothing is forced.
(`ztp teardown`, used in step 2, is only for GitOps spokes.)
