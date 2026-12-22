# Configuration

Connection flags, version profiles, the O2 token, permissions, and the
variables the live tests read. The commands themselves are in
[commands.md](commands.md).

## Connection flags

Every command accepts:

| Flag | Meaning |
|---|---|
| `--kubeconfig` | Path to the kubeconfig. Defaults to `$KUBECONFIG`, then `~/.kube/config`. |
| `--context` | Kubeconfig context to use. |
| `--ca-file` | PEM CA bundle to use instead of the kubeconfig's certificate authority. |
| `-o, --output` | `yaml` or `json`; without the flag, the human-readable report. Commands that only print plain text or write files (`qe token`, `qe env`, `provision logs`, `hub ca fetch`, `spoke kubeconfig`, `o2 login`, `ztp backup`, `template init`, `completion`) reject it. |
| `-v, --verbose` | Trace the API requests ocloud makes, on stderr. |

Commands that wait (`hub inventory wait-ready`, `provision status --watch`,
`provision delete --wait`, `ztp teardown --wait`) poll every `--interval`.

There is no `--insecure` flag: hubs with a custom serving certificate are
reached with `--ca-file`, which [hub ca fetch](commands.md#ocloud-hub-ca-fetch)
writes.

## Tracing

`-v` prints every API request as it happens, named the way `kubectl` would
name it, and every other HTTP request as its method and URL:

```console
$ ocloud provision status <uuid> -v
→ get provisioningrequests <uuid>
→ get provisioningrequests <uuid> (x12)
→ get managedclusters.cluster.open-cluster-management.io <cluster>
→ get agentclusterinstalls.extensions.hive.openshift.io <cluster> -n <ns>
```

Requests to the BMC, the O2 endpoint, a registry and the hub's console are
shown as `→ GET https://host/path`. The trace goes to stderr only, so `-o
json` stays pipeable, and it carries no color. It never prints a request
body, a header, a token, a kubeconfig or TLS material, and it drops query
strings, where a registry scope or a PromQL query would appear.

A repeated request is counted rather than repeated: a wait that polls every
two seconds prints the line once and then `(x31)` when the wait ends. A run
of one or two identical requests is not counted.

Because `-v` is now verbose, cobra gives `--version` no shorthand: `ocloud
--version` and `ocloud version` are unchanged, but `ocloud -v` at the root
enables tracing instead of printing the version.

Many commands also take `--namespace`/`-n` to choose the namespace they read
(the O-Cloud Manager operator namespace for `hub`, the hierarchy namespace for
`infra`, the BareMetalHost's for `server`, and a listing filter for
`hwprofile` and `template`); `--help` names the exact meaning.

## Version profiles

ocloud picks a profile from the O-Cloud Manager CSV version (`hub info` shows
it). A profile records what changes between releases:

| Release | Nodes in ClusterInstance defaults / PR | O2 token audience | Verified on a hub |
|---|---|---|---|
| 4.22 | top-level `nodes` | API server default | yes |
| 5.0 | `nodeGroups[].nodes`, merged by name | one per O2 service | yes |
| 5.1 | `nodeGroups[].nodes`, merged by name | one per O2 service | not yet |

A release without a profile is reported by `hub info` and refused by commands
that render templates or ProvisioningRequests.

## O2 endpoint and token

For testing, upstream provides a `test-client` service account with the O2
admin role. Create it once
([upstream](https://github.com/openshift-kni/oran-o2ims/blob/release-4.22/docs/user-guide/environment-setup.md#acquiring-a-token-using-service-account-development-testing-only));
production setups use OAuth with mTLS instead.

```sh
oc apply -f https://raw.githubusercontent.com/openshift-kni/oran-o2ims/release-4.22/config/testing/client-service-account-rbac.yaml
ocloud o2 login --service-account oran-o2ims/test-client
ocloud o2 login --endpoint https://o2ims.apps.example.com --token "$TOKEN"
```

`o2 login` saves a token at mode 600 (default
`~/.config/ocloud/o2-token.yaml`). With `--service-account namespace/name`,
the token comes from the TokenRequest API on the hub, with the audiences of the
hub's release: the API server's default on 4.22, and one per O2 service
(`alarms-server`, `resource-server`, `cluster-server`, `artifacts-server` and
`provisioning-server`) on 5.x. `--audience`, repeatable, overrides them.
`--token`
also saves a token from an OAuth flow. The saved token is what every
other `o2` command uses unless `--token` or `--token-cache` says otherwise.
`verify cluster --o2-endpoint` uses it too; its own flags for the same
settings are `--o2-token` and `--o2-token-cache`. A saved token is only sent
to the endpoint it was saved for. `o2 conformance` uses the same endpoint and
token; its `full` level only creates and deletes subscriptions when
`--allow-mutate` and `--callback-url` are supplied.

When the endpoint rejects a saved token, the error says whether it expired and
which login re-mints it, for example
`the O2 endpoint rejected the token (401 Unauthorized); the saved token expired at 2026-12-15T11:00:00Z; run: ocloud o2 login --service-account oran-o2ims/test-client`.
`o2 login` records the service account so the hint can name it; a token saved
with `--token` has no expiry to report, so the hint only names `o2 login`.

When a service has no ready pods, the OpenShift router answers 502/503 with its
HTML "Application is not available" page. ocloud replaces that page with the
service and the next step, for example
`alarms server unavailable (503 from the router: no ready pods behind the route); check: ocloud hub info`.
A JSON `ProblemDetails` body is still an API answer and is printed as before.

`--o2-ca` trusts a PEM CA bundle for a lab router whose certificate the
system does not know; there is no skip-verify option. Without `--o2-ca`, when
the endpoint's certificate is not trusted, ocloud reads the router CA from the
hub (`ca-bundle.crt` in ConfigMap
`openshift-config-managed/default-ingress-cert`), adds it to the system roots
and retries once; without access to the hub, the error says where the CA
comes from. `ocloud hub ca fetch --router --out router-ca.pem` saves that CA
for `--o2-ca`. `--o2-server-name`
verifies the certificate under its own name when the endpoint is reached by
IP, such as through `oc port-forward`:

```sh
oc port-forward -n oran-o2ims svc/resource-server 18443:8443 &
ocloud o2 pools --endpoint https://127.0.0.1:18443 \
  --o2-server-name resource-server.oran-o2ims.svc \
  --o2-ca service-ca.pem --token "$(oc create token test-client -n oran-o2ims)"
```

The endpoint is shown by `hub info` (the Inventory's ingress host, prefixed
with `https://`). When neither `--endpoint` nor the `o2 login` cache gives
one, ocloud reads it from the hub `--kubeconfig` points at; `--endpoint`
overrides it.

## Required permissions

`hub info` needs:

```text
get,list  clusterserviceversions.operators.coreos.com
          subscriptions.operators.coreos.com
get,list  inventories.ocloud.openshift.io  (namespace oran-o2ims)
list      managedclusters.cluster.open-cluster-management.io
list      pods                            (namespace oran-o2ims)
```

Cluster-wide read access to CSVs improves detection when a component is
installed outside its default namespace; without it the command degrades to
warnings.

`diagnose` and `provision timeline` also read:

```text
list      events                                  (all namespaces, or the cluster/OCM/metal3 namespaces)
get       baremetalhosts.metal3.io                (the nodes' namespaces)
list      policies.policy.open-cluster-management.io (the cluster namespace)
list      pods, get pods/log                      (the OCM and openshift-machine-api namespaces)
```

Missing optional permissions are reported as collection errors; the evidence
that is readable is still evaluated. O2 alarms are optional and use the token
from `o2 login` or the hub's monitoring endpoint when available.

`teardown plan` needs list/get on ProvisioningRequests,
NodeAllocationRequests, AllocatedNodes, BareMetalHosts, ClusterInstances,
AgentClusterInstalls, Agents, ManagedClusters, ClusterTemplates, Policies,
ConfigMaps and Secrets. `--apply` additionally needs delete on those resources;
without it the command is read-only.

`provision checkpoint` and `provision rollback` need get/list on
ProvisioningRequests, ClusterTemplates and ConfigMaps. A confirmed rollback
also needs update on those resources; `--dry-run` is read-only. Checkpoints
are local files and contain no Secret payloads.

`provision drift` needs get/list on ProvisioningRequests, ClusterTemplates,
HardwareProfiles, AllocatedNodes and NodeAllocationRequests. `--fix` also
needs patch on ProvisioningRequests. `drift hubs` needs the same read access
as `fleet status` on each selected hub.

`rollout` needs get/list on ProvisioningRequests, ClusterTemplates and
HardwareProfiles on every target hub, plus patch on ProvisioningRequests for
`upgrade`, `resume` and `update`. Rollout state is local and contains no
credentials.

`must-gather` needs get/list on ProvisioningRequests,
NodeAllocationRequests, AllocatedNodes, ClusterTemplates, HardwareProfiles,
ClusterInstances, ManagedClusters, BareMetalHosts, ConfigMaps, pods and
pods/log. It never reads Secrets. O2 collection uses the cached O2 token when
one is available and is skipped otherwise.

`server onboard` needs the same BareMetalHost, Secret and namespace
permissions as `server add`, plus get/list on HardwareProfiles when the
firmware stage validates one. Its boot/firmware stages also make outbound
Redfish connections to the BMC addresses in the host file. Run state and
evidence are local files; they do not contain BMC credentials.

The other commands need the permissions their resources require; the O2
commands additionally need a token, and the hub runs a `SubjectAccessReview`
for it (see
[`config/rbac/oran_o2ims_user_roles.yaml`](https://github.com/openshift-kni/oran-o2ims/blob/main/config/rbac/oran_o2ims_user_roles.yaml)
in oran-o2ims).

## Upstream baseline

These docs were last compared with the oran-o2ims
[user guide](https://github.com/openshift-kni/oran-o2ims/tree/main/docs/user-guide)
on 2026-12-17, at `release-4.22` (`92bf753a`) and `main` (`7f7775f4`). The
ProvisioningRequest `spec.templateName` moved to the `namespace~name` form on
both branches; `create` already writes whichever form the hub takes.

## Live tests

[`cmd/live_test.go`](../cmd/live_test.go) runs read-only commands against a
real hub only when `OCLOUD_LIVE=1`:

```sh
OCLOUD_LIVE=1 OCLOUD_LIVE_KUBECONFIG=~/.kube/hub OCLOUD_LIVE_CA=./hub-ca.pem \
  go test ./cmd -run TestLive
```

- `TestLiveVerifyCluster` needs `OCLOUD_LIVE_CLUSTER=<name>` plus, optionally,
  `OCLOUD_LIVE_NODE_IP` and `OCLOUD_LIVE_CONSOLE_CA`
- `TestLiveTemplateValidate` needs `OCLOUD_LIVE_TEMPLATE=namespace/name.version`
- `TestLiveO2` needs `OCLOUD_LIVE_O2_ENDPOINT` and `OCLOUD_LIVE_O2_TOKEN`
  (and `OCLOUD_LIVE_O2_CA` / `OCLOUD_LIVE_O2_SERVER_NAME` for a lab endpoint)
