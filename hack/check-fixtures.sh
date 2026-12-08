#!/usr/bin/env bash
# Fail if fixtures or docs contain lab-only data, credentials, or RFC 1918
# addresses. Examples must use RFC 5737 addresses and example.com.
set -euo pipefail
LC_ALL=C

cd "$(dirname "$0")/.."

# Broad tier: prose, examples and docs must not carry private addresses,
# credentials or lab hostnames.
broad='\b10\.[0-9]+\.[0-9]+\.[0-9]+\b|\b192\.168\.[0-9]+\.[0-9]+\b|\b172\.(1[6-9]|2[0-9]|3[01])\.[0-9]+\.[0-9]+\b|BEGIN CERTIFICATE|BEGIN [A-Z ]*PRIVATE KEY|\bpassword\b|bearer [A-Za-z0-9]|\.lab\.|lab\.eng|\.eng\.tlv2\.redhat\.com|cnfdt[0-9]+|hubcluster[0-9]*|idrac-virtualmedia'

# Narrow tier: shipped templates and API specs legitimately contain OpenShift
# network defaults (10.128.0.0/14, 172.30.0.0/16), so only lab markers and
# secrets are rejected there.
narrow='\.lab\.|lab\.eng|\.eng\.tlv2\.redhat\.com|cnfdt[0-9]+|10\.46\.|10\.11\.|10\.2\.70\.|idrac-virtualmedia|BEGIN CERTIFICATE|BEGIN [A-Z ]*PRIVATE KEY|\bpassword\b|bearer [A-Za-z0-9]'

status=0

scan() {
  local pattern=$1
  shift
  local paths=()
  local p
  for p in "$@"; do
    [ -e "$p" ] && paths+=("$p")
  done
  [ ${#paths[@]} -eq 0 ] && return 1
  grep -rniE "$pattern" "${paths[@]}" || return 1
  return 0
}

if scan "$broad" examples docs README.md; then
  status=1
fi
# The embedded templates and the render goldens are shipped sources, but they
# are not prose: the narrow tier is what applies to them.
if scan "$narrow" api internal/render/templates internal/render/testdata; then
  status=1
fi

# A zero-byte file under api/ is a broken sync artifact, not an empty
# document: hack/o2-sync.sh writes the O2 specs there and refuses silently when
# an argument is wrong.
while IFS= read -r -d '' empty; do
  echo "empty file: $empty" >&2
  status=1
done < <(find api -type f -empty -print0 2>/dev/null)

if [ "$status" -ne 0 ]; then
  echo "fixture check failed: remove the matches above" >&2
  exit 1
fi
echo "fixtures clean"
