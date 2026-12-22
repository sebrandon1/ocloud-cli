# provision-acceptance

Runs `ocloud test run` as a CI acceptance gate, writes a JUnit report and a
redacted evidence directory, optionally runs `o2 conformance`, and uploads the
results. The action builds the CLI from the checkout unless `cli-path` is
provided.

The kubeconfig is read from `kubeconfig-path` on the runner. It is not copied
into the workspace. The O2 token is passed as a command argument from a masked
environment value and is never written to an artifact. Do not pass tokens in
`values-file`, and keep `evidence-dir` on the runner's temporary or workspace
storage.

## Usage

```yaml
permissions:
  contents: read

steps:
  - uses: actions/checkout@v4
  - uses: ./.github/actions/provision-acceptance
    with:
      values-file: ci/values.yaml
      kubeconfig-path: /home/runner/.kube/config
      o2-endpoint: https://o2.example.com
      o2-token: ${{ secrets.O2_TOKEN }}
      conformance-level: core
```

For full conformance, pass `conformance-level: full`, `allow-mutate: "true"`
and a `callback-url`. Full mode creates and deletes subscriptions, so use it
only against a hub where that is allowed.

## Inputs

| Input | Default | Meaning |
|-------|---------|---------|
| `values-file` | required | Provision values file |
| `kubeconfig-path` | | Hub kubeconfig path on the runner |
| `context` | | Kubeconfig context |
| `ca-file` | | Hub API CA bundle |
| `o2-endpoint` | | O2 endpoint |
| `o2-token` | | O2 token; pass a secret |
| `o2-token-cache` | | Token cache written by `o2 login` |
| `junit-path` | `artifacts/junit.xml` | JUnit output |
| `evidence-dir` | `artifacts/evidence` | Evidence directory, empty or absent |
| `conformance-level` | | `core`, `full`, or empty to skip |
| `allow-mutate` | `false` | Permit subscription mutations |
| `callback-url` | | Callback for full conformance |
| `cli-path` | | Prebuilt binary; empty builds the checkout |
| `upload-artifacts` | `true` | Upload JUnit/evidence/conformance |
| `artifact-name` | `ocloud-acceptance` | Uploaded artifact name |

## Artifacts

- `junit.xml`: one test case per scenario step, with timings and failures.
- `evidence/`: `scenario.json`, `timeline.json`, redacted `values.yaml`,
  `manifest.json` with SHA-256 hashes, and a must-gather bundle when the
  scenario failed.
- `conformance.json`: versioned per-check results when conformance ran.

The evidence directory must be empty or absent; the action does not delete an
existing one. Artifacts are retained for 14 days by default.
