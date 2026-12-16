# Vendored O-Cloud Manager CRDs

`hack/smoke-test.sh` installs these CRDs into a throwaway KinD cluster so the
binary can create and read real objects without the O-Cloud Manager operator.
They are verbatim copies from the upstream repositories at the commits below;
do not edit them. Refresh with the commands shown, then run
`make smoke-test` against KinD.

| Source | Commit | Files |
|---|---|---|
| [openshift-kni/oran-o2ims](https://github.com/openshift-kni/oran-o2ims) `release-4.22` | `cc6e5bf12eae97c1e0e1744679022beed29660ec` | `config/crd/bases/*.yaml` |
| [openshift/hive](https://github.com/openshift/hive) `master` | `5a5afb564da46af5e7ad7fc02cfbae80935a8a09` | `config/crds/hive.openshift.io_clusterimagesets.yaml` |
| [metal3-io/baremetal-operator](https://github.com/metal3-io/baremetal-operator) `main` | `a8bb02638b6da656af17b5d8761230588e7548fe` | `config/base/crds/bases/metal3.io_baremetalhosts.yaml`, `metal3.io_hardwaredata.yaml` |

The oran-o2ims set is the 4.22 default profile's: `allocatednodes`,
`clustertemplates`, `hardwareprofiles`, `nodeallocationrequests`,
`provisioningrequests`, `inventories`, `locations`, `ocloudsites` and
`resourcepools`. `inventories` is namespaced upstream; `provisioningrequests`
and `clusterimagesets` are cluster-scoped.

To refresh, from the repository root:

```sh
O2=<commit>
for f in clcm.openshift.io_allocatednodes clcm.openshift.io_clustertemplates \
  clcm.openshift.io_hardwareprofiles clcm.openshift.io_nodeallocationrequests \
  clcm.openshift.io_provisioningrequests ocloud.openshift.io_inventories \
  ocloud.openshift.io_locations ocloud.openshift.io_ocloudsites \
  ocloud.openshift.io_resourcepools; do
  curl -fsSL "https://raw.githubusercontent.com/openshift-kni/oran-o2ims/$O2/config/crd/bases/$f.yaml" \
    -o "hack/smoke/crds/$f.yaml"
done
```

Use `curl` for the other two sources with the paths and commits in the table.
Keep a new release's CRDs alongside these rather than replacing them if both
profiles are exercised; the smoke test currently drives the 4.22 layout.

The `ClusterImageSet` fixture lives in `hack/smoke/fixtures/`. The BMC
credentials file the test needs is generated in a temporary directory, so no
credential-shaped fixture is committed.
