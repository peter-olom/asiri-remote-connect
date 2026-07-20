---
name: asiri-remote-connect
description: Set up and use Asiri-managed SSH connections. Use when someone asks an agent to configure Remote Connect, import an existing SSH host, associate a repository with a production or staging machine, connect to a mapped host, inspect a remote box or server, list remote targets, or diagnose Remote Connect.
---

# Remote Connect

Remote Connect lets an agent work out which machine belongs to a repo, then connect with SSH credentials held in Asiri.

Keep the flow simple. Check what already exists, fill in what is missing, then verify the connection.

## Start here

Choose the operation that matches the request, then run the bundled Remote Connect binary. On macOS and Linux:

```sh
<skill-dir>/bin/remote-connect doctor --operation <operation>
```

On Windows PowerShell:

```powershell
& "<skill-dir>\bin\remote-connect.exe" doctor --operation <operation>
```

`<skill-dir>` is the directory containing this file. Platform release bundles
include the binary. For a source checkout, run `scripts/install.sh` on macOS or
Linux, or `scripts/install.ps1` on Windows, to download the pinned release and
verify its checksum.

On Unix, if an archive installer did not preserve the binary's executable bit,
set it to executable only when the skill directory is user-owned and writable.
Otherwise report that the platform must provision executable skill assets.

Use `targets`, `resolve`, `associate`, `connect`, or `setup`. Omitting
`--operation` checks every dependency.

Choose the workspace like this:

1. Use the workspace the user named.
2. Otherwise use the first workspace from `asiri workspace list`. That is normally the user's default.
3. If there are no workspaces, help the user set up Asiri first.

Say which workspace and target you are about to change before running setup or association commands.

After `doctor`, check the target metadata:

```sh
<skill-dir>/bin/remote-connect targets
```

These checks use metadata only. They do not read secret values.

## Keep this envelope

Use the same layout everywhere:

```text
<workspace>/remote-connect/MAP
<workspace>/remote-connect/<target>/HOST
<workspace>/remote-connect/<target>/USERNAME
<workspace>/remote-connect/<target>/PORT
<workspace>/remote-connect/<target>/PRIVATE_KEY
<workspace>/remote-connect/<target>/KNOWN_HOSTS
```

`<target>` is a stable name like `cloud-workstation`, `build-runner`, or `app-prod`.

- `HOST` holds a DNS name or IP address. Accept `IP` as a legacy fallback.
- `USERNAME` holds the SSH user.
- `PRIVATE_KEY` holds the private key.
- `KNOWN_HOSTS` holds verified OpenSSH host entries.
- `PORT` is optional and defaults to 22.

Pass the workspace with `--workspace`. Asiri commands use the short path without the workspace prefix. For example:

```text
remote-connect/app-prod/PRIVATE_KEY
```

Keep the project map in `remote-connect/MAP` as JSON:

```json
{
  "inventory-service": {
    "remotes": ["git.example.com/platform/inventory-service"],
    "default": "prod",
    "environments": {
      "prod": "app-prod",
      "staging": "app-staging"
    }
  }
}
```

The project name is the top-level key. `remotes` contains normalized Git remotes. `default` is the environment to use when the user does not name one. `environments` points each environment to a target envelope.

Keep credentials out of the map. Preserve other project entries when updating it. Stop if Asiri reports a version conflict.

## Set up a target

If the target envelope is already complete, keep it. Setup adds missing fields and leaves existing fields alone.

To import an existing SSH alias and associate the current repo:

```sh
<skill-dir>/bin/remote-connect setup \
  --from-ssh <ssh-alias> \
  --target <target> \
  --environment <environment>
```

For a new target, provide the connection details directly:

```sh
<skill-dir>/bin/remote-connect setup \
  --target <target> \
  --host <hostname-or-ip> \
  --username <username> \
  --private-key <private-key-file> \
  --known-hosts <verified-known-hosts-file> \
  --environment <environment>
```

The helper stores missing fields in Asiri, grants mount-only access to the `remote-connect` runtime label, pushes the target envelope, updates the map, writes the repo marker, and runs a harmless SSH check.

Recommend a dedicated private key without a passphrase for unattended work. Reuse an existing known-hosts entry when one is available.

If no entry exists, run setup once without `--accept-host-key`. The helper retrieves the public host key, reports its fingerprint, and exits before writing to Asiri. Ask the user to verify the fingerprint through a trusted source or explicitly approve trust on first use. After approval, rerun the same setup command with `--accept-host-key`. Never pass that flag without user approval.

Recommend independent fingerprint verification for sensitive production machines. Trust on first use records the retrieved key and keeps strict host-key checking enabled for later connections.

Use `--local-only` when the user explicitly wants the records kept off the hosted workspace.

Setup verifies the connection by default. Use `--no-verify` only when the machine is offline or temporarily unreachable, and tell the user verification is still pending.

## Associate a repo

Use the normalized Git remote as the main project identity. Store the stable project ID in `.remote-connect` at the repo root as a fallback. The marker contains no credentials.

Associate the current repo with an existing target:

```sh
<skill-dir>/bin/remote-connect associate \
  --target <target> \
  --environment <environment>
```

For a directory without a portable Git remote, add `--project-id <id>`.

Keep existing mappings unless the user clearly asks to change one. Use `--replace` for that change.

## Resolve and connect

Resolve the current repo and its default environment:

```sh
<skill-dir>/bin/remote-connect resolve
```

Resolve an explicit project and environment when the user says something like “check the inventory service in production”:

```sh
<skill-dir>/bin/remote-connect resolve \
  --project <project-id> \
  --environment <environment>
```

Connect from the current repo:

```sh
<skill-dir>/bin/remote-connect connect
```

An explicit target skips the project map:

```sh
<skill-dir>/bin/remote-connect connect --target <target>
```

Pass a remote command after `--` for a small check:

```sh
<skill-dir>/bin/remote-connect connect --target <target> -- hostname
```

The helper mounts the envelope into a private temporary directory and connects with its built-in SSH client. Asiri removes the directory after SSH exits. Connections use only the mounted key, do not offer password or keyboard-interactive authentication, and enforce strict host-key checking.

## Safety

- Never print, paste, log, or summarize SSH values.
- Never use a raw Asiri read for setup or connection checks.
- Keep grants mount-only and scoped to the exact map or target fields.
- Keep SSH passwords out of Remote Connect.
- Keep host-key checking enabled.
- Stop on Asiri trust, recovery, rekey, device, or key-material problems. Ask before changing any of them.
- Stop on MAP conflicts. Reload the latest record and preserve unrelated entries.
