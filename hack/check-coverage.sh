#!/usr/bin/env bash
# Check a Go cover profile: the total against --threshold and every package
# against --floor. Packages listed in hack/coverage-floor-exceptions.txt are
# table entries only.
#
#   hack/check-coverage.sh [--threshold N] [--floor N] [--report] [PROFILE]
#
# --report prints the table and always exits 0, for `make coverage`.
set -euo pipefail
LC_ALL=C

cd "$(dirname "$0")/.."

threshold=95
floor=85
report=0
profile=coverage.out

while [ $# -gt 0 ]; do
  case "$1" in
    --threshold) threshold=${2:?--threshold needs a value}; shift 2 ;;
    --floor) floor=${2:?--floor needs a value}; shift 2 ;;
    --report) report=1; shift ;;
    -h|--help) sed -n '2,8p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    -*) echo "unknown flag: $1" >&2; exit 2 ;;
    *) profile=$1; shift ;;
  esac
done

if [ ! -s "$profile" ]; then
  echo "coverage profile $profile is missing or empty; run make test" >&2
  exit 1
fi

# One import path per line; everything after # is a comment.
exceptions=""
if [ -f hack/coverage-floor-exceptions.txt ]; then
  exceptions=$(sed 's/#.*//' hack/coverage-floor-exceptions.txt | tr -d '[:blank:]' | grep -v '^$' || true)
fi

# The exception list travels in the environment: awk -v rejects the newlines
# in a multi-line value.
COVERAGE_EXCEPTIONS="$exceptions" awk -v threshold="$threshold" -v floor="$floor" -v report="$report" '
BEGIN { exc = ENVIRON["COVERAGE_EXCEPTIONS"] }
function exempt(pkg,   i, list, n) {
  if (exc == "") return 0
  n = split(exc, list, "\n")
  for (i = 1; i <= n; i++) {
    if (list[i] == pkg) return 1
  }
  return 0
}
function pct(pkg) { return 100 * covered[pkg] / total[pkg] }

# Each line is "file:start,end numStmt count"; aggregating by the directory of
# the file gives one row per package. A statement counts as covered when it ran
# at least once anywhere.
NR > 1 {
  pkg = $1
  sub(/\/[^\/]+$/, "", pkg)
  total[pkg] += $2
  grandTotal += $2
  if ($3 + 0 > 0) {
    covered[pkg] += $2
    grandCovered += $2
  }
}

END {
  n = 0
  for (p in total) {
    if (total[p] > 0) pkgs[++n] = p
  }
  # Insertion sort by percentage so the weakest package is first.
  for (i = 2; i <= n; i++) {
    key = pkgs[i]
    j = i - 1
    while (j >= 1 && pct(pkgs[j]) > pct(key)) {
      pkgs[j + 1] = pkgs[j]
      j--
    }
    pkgs[j + 1] = key
  }

  printf "  %-66s %7s %12s\n", "PACKAGE", "COVER", "STATEMENTS"
  failed = 0
  for (i = 1; i <= n; i++) {
    p = pkgs[i]
    note = ""
    if (exempt(p)) {
      note = "  (exempt)"
    } else if (pct(p) + 0 < floor + 0) {
      note = "  FAIL"
      failed++
    }
    printf "  %-66s %6.1f%% %7d/%-6d%s\n", p, pct(p), covered[p], total[p], note
  }

  totalPct = grandCovered * 100 / grandTotal
  status = "ok"
  if (report != 1 && totalPct + 0 < threshold + 0) { status = "FAIL"; failed++ }
  printf "\ntotal %.1f%% (%d/%d statements) — threshold %d%%: %s\n", totalPct, grandCovered, grandTotal, threshold, status

  if (failed > 0) {
    if (report == 1) {
      print "report only: the gates were not enforced"
    } else {
      printf "%d coverage gate(s) failed; see FAIL above and hack/coverage-floor-exceptions.txt\n", failed
      exit 1
    }
  }
}
' "$profile"
