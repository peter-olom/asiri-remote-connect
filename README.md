# Remote Connect

I work across a fleet of computers: my personal machine, cloud workstations, CI runners, and production servers. Sometimes I need to debug on one of them from whatever repo I am already in. I want to say “check production” or “connect to the runner” and let the agent resolve the right machine without asking me to paste SSH credentials into the chat.

Remote Connect gives the agent that map.

[Asiri](https://asiri.dev) holds the SSH credentials. Remote Connect handles the project map, picks the right environment, mounts the credentials for one SSH process, and cleans up when that process exits.

Asiri is a hard dependency here. The skill has no other credential backend.

## What you can ask

Once it is set up, requests can stay simple:

> Connect this repo to production.

> Check the staging server and show me the unhealthy containers.

> Associate this repo with my cloud workstation.

> Import my existing `build-runner` SSH alias into Remote Connect.

The agent does the setup and resolution work. You give it the intent.

## Requirements

- Asiri CLI
- Git for portable repo detection

Remote Connect includes its SSH client and does not require OpenSSH or a language runtime. Git is the main project identity. A small repo marker provides the fallback for directories without a portable Git remote.

## Install

Ask your agent to install the matching platform bundle from the latest release:

> Install the latest Remote Connect skill bundle for this operating system and architecture from https://github.com/peter-olom/asiri-remote-connect/releases

Each release contains small, platform-specific skill bundles for Linux, macOS, and Windows on AMD64 and ARM64. The archive root is the skill directory, its install name is `asiri-remote-connect`, and the visible agent name is **Remote Connect**.

For a source checkout, install the pinned binary into `bin/`:

```sh
./scripts/install.sh
```

On Windows PowerShell:

```powershell
& .\scripts\install.ps1
```

Both installers verify the release checksum before placing the binary. The release bundles already contain the matching binary and do not need this step.

Release assets include GitHub build provenance. The first release is not yet Authenticode-signed or Apple-notarized, so Windows SmartScreen or macOS Gatekeeper may show a warning until signing is added.

After installation, start a new agent turn so the skill can be discovered.

## First setup

The easiest setup uses an SSH alias that already works on your machine:

> Use Remote Connect to import my `cloud-workstation` SSH alias and associate this repo with its development environment.

The agent will:

1. Check Asiri and choose the requested workspace, or your default workspace.
2. Check whether Remote Connect credentials already exist.
3. Import only the missing SSH fields.
4. Reuse an existing trusted host key, or show you a retrieved fingerprint and ask for approval.
5. Add mount-only local grants.
6. Save the project and environment mapping.
7. Push the records to Asiri.
8. Run a harmless SSH check.

You can also give the agent a host, username, private-key file, and verified known-hosts file directly.

Key authentication is the supported path. A dedicated key without a passphrase works best for unattended agent work.

## What gets stored

Every target follows the same Asiri envelope:

```text
<workspace>/remote-connect/MAP
<workspace>/remote-connect/<target>/HOST
<workspace>/remote-connect/<target>/USERNAME
<workspace>/remote-connect/<target>/PORT
<workspace>/remote-connect/<target>/PRIVATE_KEY
<workspace>/remote-connect/<target>/KNOWN_HOSTS
```

`<target>` is a stable name such as `cloud-workstation`, `build-runner`, or `app-prod`.

`HOST`, `USERNAME`, `PRIVATE_KEY`, and `KNOWN_HOSTS` are required. `PORT` defaults to 22. Existing envelopes using `IP` still work as a fallback for `HOST`.

The project map lives in `remote-connect/MAP`:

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

`environments` maps each project environment to the target envelope that holds its SSH records. In this example, `prod` resolves to the `app-prod` envelope and `staging` resolves to `app-staging`. That means a production connection uses the records under `<workspace>/remote-connect/app-prod/`.

`default` tells Remote Connect which environment to use when the request does not name one. The map contains target names only. SSH values stay in the target envelopes.

## How repo matching works

Remote Connect normalizes the current Git remote and looks for it in the map. SSH and HTTPS forms of the same hosted remote resolve to one identity.

It also writes a `.remote-connect` marker containing the stable project ID. That marker has no credentials. It keeps the mapping usable when the repo has no portable Git remote.

Explicit requests still work from anywhere. Saying “check the inventory service in production” uses the named project and environment. Naming a target directly skips the project map.

## Safety choices

- Secret values stay out of agent context and command arguments.
- Asiri mounts the envelope into a private temporary directory.
- Local grants are mount-only and scoped to exact records.
- SSH passwords are unsupported.
- Host-key checking stays enabled.
- Setup reports a retrieved host-key fingerprint before trusting a new machine.
- Trust on first use requires explicit approval and keeps strict checking enabled afterward.
- Setup leaves existing fields and mappings alone unless you ask to replace them.
- Trust, recovery, rekey, and device changes need separate approval.

For sensitive production machines, compare the fingerprint through a trusted source. For normal setup, you can explicitly approve trust on first use and Remote Connect will save the retrieved key.

## Working on the skill

The helper is a self-contained Go program. Its SSH and SSH-config libraries are compiled into the release binary. Go is needed to develop the project, but not to run a release bundle.

Run the tests:

```sh
go test ./...
```

Build the local binary:

```sh
go build -trimpath -o bin/remote-connect ./cmd/remote-connect
```

Tagged releases cross-compile the six supported platform binaries, package host-specific skill archives, publish checksums and provenance, and upload them to GitHub Releases. Validate the skill with the standard Codex skill validator before publishing changes.

CI starts the binary on native Linux, macOS, and Windows runners. Before calling a Windows release fully qualified, also run a live Asiri mount and native SSH connection smoke on Windows to verify ACL, terminal, and interactive-session behavior.

## License

MIT
