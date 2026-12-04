#!/usr/bin/env bash
# Sync the O2 IMS OpenAPI specs from an oran-o2ims checkout, so the client
# types can be checked against the exact release. The specs are committed;
# this script is how they are refreshed.
#
#   hack/o2-sync.sh [--repo DIR] [--ref REF] RELEASE
#
# --repo defaults to $ORAN_O2IMS_DIR or ../../oran-o2ims; --ref defaults to
# release-<RELEASE> for 4.x and main otherwise.
set -euo pipefail

repo=${ORAN_O2IMS_DIR:-../../oran-o2ims}
ref=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --repo) repo=$2; shift 2 ;;
    --ref) ref=$2; shift 2 ;;
    *) break ;;
  esac
done
release=${1:?usage: hack/o2-sync.sh [--repo DIR] [--ref REF] RELEASE}
if [[ -z $ref ]]; then
  if [[ $release == 4.* ]]; then ref="release-$release"; else ref=main; fi
fi

declare -A specs=(
  [resources]=internal/service/resources/api/openapi.yaml
  [cluster]=internal/service/cluster/api/openapi.yaml
  [alarms]=internal/service/alarms/api/openapi.yaml
  [artifacts]=internal/service/artifacts/api/openapi.yaml
  [provisioning]=internal/service/provisioning/api/openapi.yaml
)
mkdir -p "api/o2/spec/$release"
for name in "${!specs[@]}"; do
  git -C "$repo" show "$ref:${specs[$name]}" > "api/o2/spec/$release/$name.yaml"
  echo "wrote api/o2/spec/$release/$name.yaml from $ref"
done
