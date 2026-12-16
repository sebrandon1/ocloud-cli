#!/usr/bin/env bash
# Drive the built ocloud binary against a throwaway Kubernetes API server.
#
#   ./hack/smoke-test.sh                  # offline checks, then a cluster if one is reachable
#   ./hack/smoke-test.sh --offline        # no cluster needed
#   ./hack/smoke-test.sh --kubeconfig ~/.kube/config --context kind-kind
#
# The cluster tier installs the O-Cloud Manager CRDs from hack/smoke/crds and
# runs a CRUD loop against them. It refuses a cluster that does not look like
# KinD unless --allow-any-cluster is passed, because those CRDs do not belong
# on a real hub. CRDs are never deleted; only the objects this script creates
# are removed.
set -euo pipefail
LC_ALL=C

ROOT=$(cd "$(dirname "$0")/.." && pwd)
BIN=${OCLOUD:-$ROOT/ocloud}
CRDS=$ROOT/hack/smoke/crds
FIXTURES=$ROOT/hack/smoke/fixtures

kubeconfig=${KUBECONFIG:-$HOME/.kube/config}
context=
offline=0
allow_any=${SMOKE_ALLOW_NONKIND:-0}
require_cluster=${SMOKE_REQUIRE_CLUSTER:-0}
keep=0

usage() {
  cat <<'EOF'
Usage: hack/smoke-test.sh [options]

Run the offline smoke checks, then drive ocloud against a cluster.

  --kubeconfig PATH    kubeconfig to use (default: $KUBECONFIG, then ~/.kube/config)
  --context NAME       kubeconfig context to use
  --offline            run only the checks that need no cluster
  --allow-any-cluster  allow the CRD tier on a cluster that is not KinD
  --require-cluster    fail instead of skipping when no cluster is reachable
  --keep               keep the temporary workspace
  -h, --help           show this help

Environment:
  OCLOUD                    binary to drive (default: ./ocloud)
  SMOKE_ALLOW_NONKIND=1     same as --allow-any-cluster
  SMOKE_REQUIRE_CLUSTER=1   same as --require-cluster
EOF
}

while [ $# -gt 0 ]; do
  case $1 in
    --kubeconfig) kubeconfig=$2; shift 2 ;;
    --context) context=$2; shift 2 ;;
    --offline) offline=1; shift ;;
    --allow-any-cluster) allow_any=1; shift ;;
    --require-cluster) require_cluster=1; shift ;;
    --keep) keep=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

if [ ! -x "$BIN" ]; then
  echo "error: $BIN is not built; run make build" >&2
  exit 2
fi

WORK=$(mktemp -d "${TMPDIR:-/tmp}/ocloud-smoke.XXXXXX")
OUT=$WORK/last.out
ERR=$WORK/last.err
passed=0
failed=0
failed_names=()
created_oran=0
cleanup_enabled=0

pass() { passed=$((passed + 1)); printf 'PASS  %s\n' "$*"; }
fail() {
  failed=$((failed + 1))
  failed_names+=("$1")
  printf 'FAIL  %s\n' "$*"
}
skip() { printf 'SKIP  %s\n' "$*"; }

run() { "$@" >"$OUT" 2>"$ERR"; }

# expect_ok NAME -- COMMAND...
expect_ok() {
  local name=$1
  shift
  [ "${1:-}" = "--" ] && shift
  if run "$@"; then
    pass "$name"
  else
    local rc=$?
    fail "$name (exit $rc)"
    sed 's/^/       /' "$ERR" >&2 || true
  fi
}

# expect_fail NAME -- COMMAND...
expect_fail() {
  local name=$1
  shift
  [ "${1:-}" = "--" ] && shift
  if run "$@"; then
    fail "$name (expected a non-zero exit)"
  else
    pass "$name"
  fi
}

# expect_fail_with NAME PATTERN -- COMMAND...
expect_fail_with() {
  local name=$1 pattern=$2
  shift 2
  [ "${1:-}" = "--" ] && shift
  if run "$@"; then
    fail "$name (expected a non-zero exit)"
    return
  fi
  if grep -Fq -- "$pattern" "$ERR"; then
    pass "$name"
  else
    fail "$name (stderr did not say: $pattern)"
    sed 's/^/       /' "$ERR" >&2 || true
  fi
}

expect_stdout_has() {
  if grep -Fq -- "$2" "$OUT"; then
    pass "$1"
  else
    fail "$1 (stdout did not contain: $2)"
    sed 's/^/       /' "$OUT" >&2 || true
  fi
}

expect_stdout_lacks() {
  if grep -Fq -- "$2" "$OUT"; then
    fail "$1 (stdout leaked: $2)"
  else
    pass "$1"
  fi
}

expect_stderr_has() {
  if grep -Fq -- "$2" "$ERR"; then
    pass "$1"
  else
    fail "$1 (stderr did not contain: $2)"
    sed 's/^/       /' "$ERR" >&2 || true
  fi
}

expect_stdout_count() {
  local name=$1 pattern=$2 want=$3 got
  got=$(grep -Fc -- "$pattern" "$OUT" || true)
  if [ "$got" -eq "$want" ]; then
    pass "$name"
  else
    fail "$name (saw $got lines with \"$pattern\", want $want)"
    sed 's/^/       /' "$OUT" >&2 || true
  fi
}

file_mode() {
  case $(uname -s) in
    Darwin) stat -f '%Lp' "$1" ;;
    *) stat -c '%a' "$1" ;;
  esac
}

assert_file_contains() {
  if grep -Fq -- "$2" "$1" 2>/dev/null; then
    pass "$3"
  else
    fail "$3 (file $1 did not contain: $2)"
  fi
}

# kubectl and the CLI share these flags so every request reaches the same cluster.
KC=(--kubeconfig "$kubeconfig")
OF=(--kubeconfig "$kubeconfig")
if [ -n "$context" ]; then
  KC+=(--context "$context")
  OF+=(--context "$context")
fi
k() { kubectl "${KC[@]}" "$@"; }

cleanup() {
  [ "$cleanup_enabled" = 1 ] || return 0
  # Best effort: the cluster is disposable, so a failed delete must not mask
  # the test result.
  for pr in $(k get provisioningrequests \
      -o jsonpath='{range .items[?(@.spec.name=="example-sno")]}{.metadata.name}{"\n"}{end}' 2>/dev/null || true); do
    k delete provisioningrequest "$pr" --ignore-not-found >/dev/null 2>&1 || true
  done
  k delete clusterimageset img4.22.1-x86-64-appsub --ignore-not-found >/dev/null 2>&1 || true
  k delete location example-location -n oran-o2ims --ignore-not-found >/dev/null 2>&1 || true
  k delete ocloudsite example-site -n oran-o2ims --ignore-not-found >/dev/null 2>&1 || true
  k delete resourcepool example-pool -n oran-o2ims --ignore-not-found >/dev/null 2>&1 || true
  k delete hardwareprofile example-sno -n oran-o2ims --ignore-not-found >/dev/null 2>&1 || true
  k delete namespace example-pool example-sno-v4-22 ztp-example-sno-v4-22 \
    --ignore-not-found --wait=false >/dev/null 2>&1 || true
  if [ "$created_oran" = 1 ]; then
    k delete namespace oran-o2ims --ignore-not-found --wait=false >/dev/null 2>&1 || true
  fi
}
trap 'cleanup; [ "$keep" = 1 ] || rm -rf "$WORK"' EXIT

offline_tier() {
  echo "== offline =="
  local group

  expect_ok "version" -- "$BIN" version
  expect_stdout_has "version prints the version" "ocloud version"
  expect_ok "version -o json" -- "$BIN" version -o json
  expect_stdout_has "version -o json is structured" '"version"'

  for group in hub infra server template provision ztp nar node hwprofile firmware lab o2 spoke verify qe; do
    expect_ok "$group --help" -- "$BIN" "$group" --help
  done

  local shell
  for shell in bash zsh fish; do
    expect_ok "completion $shell" -- "$BIN" completion "$shell"
    if [ -s "$OUT" ]; then
      pass "completion $shell printed a script"
    else
      fail "completion $shell printed a script (empty)"
    fi
  done

  expect_fail "an unknown subcommand exits non-zero" -- "$BIN" hub infoo

  # A dummy pull secret whose token must never appear in the rendered objects,
  # and a throwaway SSH key. Neither is committed.
  local token
  token=$(printf 'smoke:token' | base64)
  printf '{"auths":{"registry.example.com":{"auth":"%s"}}}\n' "$token" >"$WORK/pull-secret.json"
  ssh-keygen -q -t ed25519 -N '' -C ocloud-smoke -f "$WORK/smoke-key"

  expect_ok "template init --offline" -- "$BIN" template init --non-interactive --offline \
    -f "$WORK/values.yaml" \
    --name example-sno \
    --namespace example-sno-v4-22 \
    --template-version v4-22-1 \
    --topology sno \
    --base-domain example.com \
    --machine-network 192.0.2.0/24 \
    --image-set img4.22.1-x86-64-appsub \
    --release 4.22.1 \
    --server-type example-type \
    --boot-interface ens3f0 \
    --pull-secret-file "$WORK/pull-secret.json" \
    --ssh-public-key-file "$WORK/smoke-key.pub" \
    --ocm-version 4.22
  if [ -s "$WORK/values.yaml" ]; then
    pass "template init wrote a values file"
  else
    fail "template init wrote a values file (missing)"
  fi

  expect_ok "template check --offline" -- "$BIN" template check \
    -f "$WORK/values.yaml" --offline --skip-image-check
  expect_stdout_lacks "template check reports no FAIL" "FAIL"

  cp "$WORK/values.yaml" "$WORK/bad-values.yaml"
  sed -i.bak 's|machineNetwork: 192.0.2.0/24|machineNetwork: 192.0.2.0|' "$WORK/bad-values.yaml"
  rm -f "$WORK/bad-values.yaml.bak"
  if grep -Fq 'machineNetwork: 192.0.2.0' "$WORK/bad-values.yaml"; then
    pass "the bad values file carries a bad CIDR"
  else
    fail "the bad values file carries a bad CIDR (sed did not match)"
  fi
  expect_fail "template check catches a bad CIDR" -- "$BIN" template check \
    -f "$WORK/bad-values.yaml" --offline --skip-image-check
  expect_stdout_has "template check names the failed values check" "values"

  expect_ok "template scaffold 4.22" -- "$BIN" template scaffold \
    -f "$WORK/values.yaml" --ocm-version 4.22
  expect_stdout_has "scaffold renders a ClusterTemplate" "kind: ClusterTemplate"
  expect_stdout_lacks "scaffold redacts the pull secret" "$token"

  cp "$WORK/values.yaml" "$WORK/values-51.yaml"
  expect_ok "template scaffold 5.1 --out" -- "$BIN" template scaffold \
    -f "$WORK/values-51.yaml" --ocm-version 5.1 --out "$WORK/out51"
  if grep -Rq -- 'nodeGroups' "$WORK/out51" 2>/dev/null; then
    pass "scaffold 5.1 uses the nodeGroups layout"
  else
    fail "scaffold 5.1 uses the nodeGroups layout"
  fi
}

cluster_reachable() { k get --raw=/version >/dev/null 2>&1; }

# The negative checks need the OCM API groups to be absent. A second run on the
# same KinD cluster still has the CRDs from the first, since this script never
# deletes them.
ocm_groups_present() {
  local groups
  groups=$(k api-resources --api-group=ocloud.openshift.io -o name 2>/dev/null || true)
  [ -n "$groups" ] && return 0
  groups=$(k api-resources --api-group=clcm.openshift.io -o name 2>/dev/null || true)
  [ -n "$groups" ]
}

is_kind() {
  local ctx nodes
  ctx=$(k config current-context 2>/dev/null || true)
  case $ctx in kind-*) return 0 ;; esac
  nodes=$(k get nodes -o jsonpath='{range .items[*]}{.metadata.labels.kind\.x-k8s\.io/cluster-name}{"\n"}{end}' 2>/dev/null || true)
  [ -n "$nodes" ]
}

cluster_tier_a() {
  echo
  echo "== cluster: connection and error paths =="

  expect_ok "hub ca fetch" -- "$BIN" hub ca fetch --out "$WORK/ca.pem" "${OF[@]}"
  assert_file_contains "$WORK/ca.pem" "BEGIN CERTIFICATE" "hub ca fetch wrote a certificate"
  if [ "$(file_mode "$WORK/ca.pem")" = 600 ]; then
    pass "hub ca fetch wrote mode 600"
  else
    fail "hub ca fetch wrote mode 600 (got $(file_mode "$WORK/ca.pem"))"
  fi

  local command
  if ocm_groups_present; then
    skip "the not-a-hub assertions (the OCM API groups are already installed)"
  else
    for command in "hub info" "template list" "infra list" "provision list" \
      "nar list" "node list" "server list" "hwprofile list"; do
      # shellcheck disable=SC2086
      expect_fail_with "$command on a cluster without O-Cloud Manager" \
        "O-Cloud Manager is not installed there" -- "$BIN" $command "${OF[@]}"
    done
  fi

  expect_fail "template check against a cluster without the CRDs" -- "$BIN" template check \
    -f "$WORK/values.yaml" --skip-image-check "${OF[@]}"
  expect_stdout_has "template check still ran the file checks" "OK"
  expect_stdout_has "template check failed on the image set" "image set"

  expect_fail "template show -v" -- "$BIN" template show -v ocloud-smoke-no-such-template "${OF[@]}"
  expect_stderr_has "tracing is on with -v" "→"

  expect_fail_with "a bad --context is reported" "cloud-smoke-no-such-context" -- \
    "$BIN" template list --kubeconfig "$kubeconfig" --context ocloud-smoke-no-such-context

  expect_fail_with "hub ca fetch --router without OpenShift" "default-ingress-cert" -- \
    "$BIN" hub ca fetch --router --out "$WORK/router-ca.pem" "${OF[@]}"
}

ensure_namespace() {
  if k get namespace "$1" >/dev/null 2>&1; then
    return 0
  fi
  k create namespace "$1" >/dev/null
  if [ "$1" = oran-o2ims ]; then
    created_oran=1
  fi
}

cluster_tier_b() {
  echo
  echo "== cluster: O-Cloud Manager CRDs and a CRUD loop =="

  if ! is_kind && [ "$allow_any" != 1 ]; then
    fail "the CRD tier needs KinD (pass --allow-any-cluster to override)"
    return
  fi

  cleanup_enabled=1

  expect_ok "apply the O-Cloud Manager CRDs" -- k apply -f "$CRDS"
  expect_ok "wait for the CRDs to be established" -- k wait \
    --for=condition=Established --timeout=90s crd --all

  ensure_namespace oran-o2ims

  expect_ok "infra apply" -- "$BIN" infra apply -f "$ROOT/examples/lab.yaml" "${OF[@]}"
  expect_stdout_count "infra apply created three objects" "created" 3
  expect_ok "infra list" -- "$BIN" infra list "${OF[@]}"
  expect_stdout_has "infra list finds the location" "example-location"
  expect_stdout_has "infra list finds the site" "example-site"
  expect_stdout_has "infra list finds the pool" "example-pool"
  expect_ok "infra export" -- "$BIN" infra export "${OF[@]}"
  expect_stdout_has "infra export prints the location" "location:"
  expect_ok "infra apply again" -- "$BIN" infra apply -f "$ROOT/examples/lab.yaml" "${OF[@]}"
  expect_stdout_count "infra apply is idempotent" "unchanged" 3
  expect_ok "infra delete" -- "$BIN" infra delete -f "$ROOT/examples/lab.yaml" --confirm "${OF[@]}"
  expect_stdout_count "infra delete removed three objects" "deleted" 3

  # server add loads the BMC credentials even with --dry-run, so give it a copy
  # of the example beside a throwaway credentials file.
  cp "$ROOT/examples/lab.yaml" "$WORK/lab.yaml"
  cat >"$WORK/bmc-credentials.yaml" <<'EOF'
username: smoke
password: smoke
EOF
  expect_ok "server add --dry-run" -- "$BIN" server add -f "$WORK/lab.yaml" --dry-run "${OF[@]}"
  expect_stdout_has "server add planned a host" "would create"
  expect_ok "server add" -- "$BIN" server add -f "$WORK/lab.yaml" "${OF[@]}"
  expect_stdout_has "server add created a host" "created"
  expect_ok "server list" -- "$BIN" server list "${OF[@]}"
  expect_stdout_has "server list finds the host" "example-server-1"
  expect_ok "server show" -- "$BIN" server show example-server-1 "${OF[@]}"
  expect_stdout_has "server show prints the host" "example-server-1"

  expect_ok "hwprofile apply --dry-run" -- "$BIN" hwprofile apply \
    -f "$ROOT/examples/hardwareprofile-4.22.yaml" --dry-run "${OF[@]}"
  expect_stdout_has "hwprofile apply planned a profile" "would create"
  expect_ok "hwprofile apply" -- "$BIN" hwprofile apply \
    -f "$ROOT/examples/hardwareprofile-4.22.yaml" "${OF[@]}"
  expect_ok "hwprofile list" -- "$BIN" hwprofile list "${OF[@]}"
  expect_stdout_has "hwprofile list finds the profile" "example-sno"
  expect_ok "hwprofile show" -- "$BIN" hwprofile show example-sno "${OF[@]}"
  expect_ok "hwprofile delete" -- "$BIN" hwprofile delete example-sno --confirm "${OF[@]}"

  expect_ok "apply the ClusterImageSet" -- k apply -f "$FIXTURES/clusterimageset.yaml"

  expect_ok "template scaffold --apply" -- "$BIN" template scaffold \
    -f "$WORK/values.yaml" --ocm-version 4.22 --apply "${OF[@]}"
  expect_stdout_has "scaffold created objects" "created"
  expect_ok "template list" -- "$BIN" template list "${OF[@]}"
  expect_stdout_has "template list finds the template" "example-sno"
  expect_ok "template show" -- "$BIN" template show example-sno-v4-22/example-sno.v4-22-1 "${OF[@]}"
  expect_ok "template schema" -- "$BIN" template schema example-sno-v4-22/example-sno.v4-22-1 "${OF[@]}"
  expect_ok "template validate" -- "$BIN" template validate \
    example-sno-v4-22/example-sno.v4-22-1 --skip-image-check "${OF[@]}"
  expect_stdout_lacks "template validate found no failure" "FAIL"
  expect_ok "template bump --dry-run" -- "$BIN" template bump \
    example-sno-v4-22/example-sno.v4-22-1 --to-version v4-22-2 --dry-run "${OF[@]}"
  expect_stdout_has "template bump planned a copy" "would create"

  local patch
  patch='{"status":{"conditions":[{"type":"ClusterTemplateValidated","status":"True","reason":"Smoke","message":"patched by the smoke test","lastTransitionTime":"2026-01-01T00:00:00Z"}]}}'
  expect_ok "mark the template validated" -- k patch clustertemplates.clcm.openshift.io \
    example-sno.v4-22-1 -n example-sno-v4-22 --subresource=status --type=merge -p "$patch"

  expect_ok "provision create" -- "$BIN" provision create \
    -f "$ROOT/examples/provision-values.yaml" --state "$WORK/state.yaml" "${OF[@]}"
  expect_stdout_has "provision create created a request" "created"
  expect_ok "provision list" -- "$BIN" provision list "${OF[@]}"
  expect_stdout_has "provision list finds the request" "example-sno"
  expect_ok "provision status" -- "$BIN" provision status "${OF[@]}"
  expect_stdout_has "provision status prints the request" "example-sno"

  local uuid
  uuid=$(k get provisioningrequests -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
  if [ -n "$uuid" ]; then
    expect_ok "provision delete" -- "$BIN" provision delete "$uuid" --confirm "${OF[@]}"
  else
    fail "provision delete (no request name found)"
  fi

  expect_ok "nar list" -- "$BIN" nar list "${OF[@]}"
  expect_stdout_has "nar list is empty" "(none)"
  expect_ok "node list" -- "$BIN" node list "${OF[@]}"
  expect_stdout_has "node list is empty" "(none)"

  expect_fail_with "firmware catalog list is refused on 4.22" "5.x" -- \
    "$BIN" firmware catalog list "${OF[@]}"
}

offline_tier

if [ "$offline" = 1 ]; then
  echo
  skip "cluster tiers (--offline)"
else
  if ! command -v kubectl >/dev/null 2>&1; then
    if [ "$require_cluster" = 1 ]; then
      fail "kubectl is required for the cluster tiers"
    else
      skip "cluster tiers (kubectl not found)"
    fi
  elif ! cluster_reachable; then
    if [ "$require_cluster" = 1 ]; then
      fail "no cluster is reachable with $kubeconfig"
    else
      skip "cluster tiers (no cluster reachable with $kubeconfig)"
    fi
  else
    cluster_tier_a
    cluster_tier_b
  fi
fi

echo
printf '%d passed, %d failed\n' "$passed" "$failed"
if [ "$failed" -ne 0 ]; then
  printf 'failed: %s\n' "${failed_names[*]}" >&2
  exit 1
fi
