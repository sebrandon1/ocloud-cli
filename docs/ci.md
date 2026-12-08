# Continuous integration

## What runs on a pull request

Two jobs run on every pull request against `main`; the same workflow runs on
`main` itself and can be started by hand with `workflow_dispatch`.

| Step | What it enforces |
|---|---|
| `make tidy-check` | `go.mod` and `go.sum` match the imports |
| `make check-fixtures` | no lab addresses, credentials or zero-byte files in examples, docs, templates, goldens or the O2 specs |
| `make vet` | `go vet` |
| `make check-coverage` | the whole suite, once, under `-race`; then both coverage gates |
| `make smoke` | the built binary prints its version, help and a completion script |
| `make dist VERSION=ci` | all four release platforms cross-compile |
| `golangci-lint` | the linters in [`.golangci.yml`](../.golangci.yml), pinned in the workflow |
| `govulncheck` | no reachable vulnerability in the dependency graph |

The test step is one run of the suite. `make test` writes `coverage.out` with
`-race -count=1`, and `make check-coverage` reads that profile, so the tests
are not executed a second time for coverage.

## Coverage gates

There are two, both enforced by [`hack/check-coverage.sh`](../hack/check-coverage.sh):

- **95% overall** (`COVERAGE_THRESHOLD`), measured over every statement in the
  module;
- **85% per package** (`COVERAGE_FLOOR`), so a new package cannot hide behind
  the rest of the tree. The table is printed to the job summary with the
  weakest package first.

Packages that cannot meaningfully be covered go in
[`hack/coverage-floor-exceptions.txt`](../hack/coverage-floor-exceptions.txt),
one import path per line with a reason. Today that is `package main` (a
two-line wrapper around `cmd.Execute`) and `internal/kube/kubetest` (fakes that
only other packages' tests link). Adding an entry weakens CI for a whole
package: fix the tests instead unless there is nothing to test.

`make coverage-funcs` lists the functions still under 100%, which is the
cheapest way to drive a new function to full coverage before the gate has to
catch it.

## Running the checks locally

```sh
make check-coverage  # test once, then enforce both coverage gates
make coverage        # the same profile, printed as a table, without failing
make lint            # golangci-lint
make check-fixtures  # lab data and empty files
make smoke           # build, then version, help and completion
make dist VERSION=ci # the four release tarballs and SHA256SUMS
make tidy-check      # go.mod is tidy
```

To see the gates fail on a healthy tree:

```sh
make check-coverage COVERAGE_FLOOR=100
make check-coverage COVERAGE_THRESHOLD=100
```

## Live tests

`cmd/live_test.go` exercises read-only commands against a real hub. It skips
unless `OCLOUD_LIVE=1` is set, and it is deliberately not wired into CI: it
needs a runner that can reach the lab and a hub kubeconfig. See
[Configuration](configuration.md#live-tests) for the variables.
