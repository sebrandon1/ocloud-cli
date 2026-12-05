# Walkthrough: an SNO provisioned through O-Cloud Manager with only `ocloud`

This is the v0.1 acceptance path: everything is done with `ocloud`, and every
step says what a good result looks like. Replace the placeholders with your
own values; nothing here is specific to a lab.

Required: a hub with O-Cloud Manager installed, ACM with at least one
imported cluster, inspected servers, and a kubeconfig for the hub.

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
image sets that no longer exist; pick a different one in step 2.
`WARN` lines are explained in their fix hint.

## 2. Write a ClusterTemplate

```sh
cp examples/template-values.yaml ./values.yaml
$EDITOR ./values.yaml        # name, namespace, release, image set, base domain, ...
ocloud template scaffold -f ./values.yaml --out ./manifests
ocloud template scaffold -f ./values.yaml --apply
ocloud template validate <namespace>/<name>.<version> --wait
```

Expected: `template validate` prints `OK` for the defaults, the
`cluster-version` label, the image set version, the release image, the policy
defaults and the policy namespace, then `OK operator validation`.

## 3. Provision

Write `provision-values.yaml` (see `examples/provision-values.yaml`), with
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

## 4. Prove it is managed, and reachable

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

## 5. Day-2 (optional)

```sh
ocloud provision update <uuid> -f changed-params.yaml --dry-run
ocloud provision upgrade <uuid> --template-version <new-version> --dry-run
ocloud provision hwprofile-change <uuid> --node-group controller --hwprofile <profile> --dry-run
```

Each prints only a diff; drop `--dry-run` to apply, and add `--watch` to wait
for the matching condition.

## 6. Tear down (optional, destructive)

```sh
ocloud ztp teardown <cluster> --dry-run
ocloud provision delete <uuid> --confirm --wait
```

`teardown` is for GitOps spokes; `provision delete` deletes the cluster built
through O-Cloud Manager and waits for its hosts to be available again. Both
need `--confirm`; nothing is forced.
