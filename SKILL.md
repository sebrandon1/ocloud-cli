# ocloud agent skill

`ocloud` drives Red Hat O-Cloud Manager (O-RAN O2 IMS). This file describes
how an agent should use the CLI and the MCP server safely.

## Discover the contract first

```sh
ocloud schema
ocloud schema provision.create
ocloud schema provision.create --format jsonschema
```

The `ocloud/v1` document is generated from the live command tree. It lists
every command, positional argument, flag, output mode, mutation class, example,
exit code and error code. Global flags are marked `global: true`. Commands
that only print text are `textOnly`; commands that can expose credentials are
`sensitive`.

Branch on the exit status and the `OCM_*` code, never on prose:

| Exit | Meaning |
|------|---------|
| 0 | success |
| 1 | usage, invalid input, unsupported output, internal error |
| 2 | checks ran and at least one failed |
| 3 | not a hub, authentication/authorization failure, policy denial |
| 4 | object not found |
| 5 | conflict or concurrent modification |
| 6 | remote API, registry, or BMC unavailable |

With `-o json`, failures are one JSON object on stderr:

```json
{"schema":"ocloud/v1","kind":"Error","code":"OCM_NOT_FOUND","message":"...","remediation":"...","retryable":false,"exitCode":4}
```

`retryable: true` means a retry may succeed. `OCM_CHECK_FAILED` means the
command completed and printed its report; read the report before deciding what
to do.

## Safe MCP workflow

Start read-only:

```sh
ocloud mcp serve
```

The server lists only `read` tools. Sensitive commands (`qe token`, `qe env`,
`spoke kubeconfig`, `hub ca fetch`, `o2 login`, `ztp backup`,
`provision logs`) are never exposed. Connection flags, credentials, local
file paths, `-o`, `--confirm`, `--allow-reboot`, and `--force` are not
model-controlled.

To allow writes, the operator supplies a default-deny policy:

```json
{
  "version": "v1",
  "allowDestructive": false,
  "allow": [
    {"command": "o2.alarms.ack", "namespaces": ["oran-o2ims"], "targets": ["alarm-*"]},
    {"command": "provision.delete", "targets": ["11111111-2222-3333-4444-555555555555"], "destructive": true}
  ]
}
```

```sh
ocloud mcp serve --allow-write --policy policy.json --audit-file mcp-audit.jsonl
```

Rules the agent should follow:

1. Prefer a read-only diagnostic (`provision status`, `template validate`,
   `hub doctor`, `o2 alarms`) before any write.
2. Treat a write as authorized only if the operator's policy names the exact
   command and, when constrained, the namespace/target. There are no wildcard
   commands.
3. A destructive command needs both `allowDestructive: true` and a grant with
   `destructive: true`. The server supplies `--confirm` after authorization;
   the model never does.
4. Never ask for a kubeconfig, token, password, pull secret, or private key in
   tool arguments. Use the server's connection and the hub's Secrets.
5. Read the audit record for `decision`, `exitCode`, and `errorCode`. A denied
   call is a signal to stop and ask the operator, not to try another spelling.

## Compatibility

- `ocloud/v1` is the schema and error-envelope version. Additive fields and
  new commands may appear in a minor release; removing or changing the meaning
  of a field, error code, or exit code requires a new schema version.
- The generated `schema.json` shipped in release archives is the same
  document as `ocloud schema` for that binary.
- MCP tool names are `ocloud_<command path with underscores>`. They are stable
  for a given command path. Renaming a command is a breaking change.

## Threat model

The MCP server assumes the model is untrusted. It cannot select a kubeconfig
or context, read local files through tool arguments, inject shell syntax, or
bypass confirmation. It can only invoke allowlisted commands with validated
JSON arguments. Writes are off unless the operator starts the server with
`--allow-write` and a policy, and destructive writes have a second gate.
Audit records are redacted before they are written, but operators should still
protect the audit file because command targets and namespaces are operational
data.
