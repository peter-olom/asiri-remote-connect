#!/usr/bin/env python3
"""Resolve and use Asiri-managed SSH targets without exposing secret values."""

from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path
from typing import Any, Sequence
from urllib.parse import urlparse


MAP_PATH = "remote-connect/MAP"
MARKER_NAME = ".remote-connect"
RUNTIME_LABEL = "remote-connect"
TARGET_PREFIX = "remote-connect/"
REQUIRED_FIELDS = {"USERNAME", "PRIVATE_KEY", "KNOWN_HOSTS"}
ADDRESS_FIELDS = {"HOST", "IP"}
OPTIONAL_FIELDS = {"PORT"}
SLUG_RE = re.compile(r"^[a-z0-9][a-z0-9._-]*$")


class RemoteConnectError(RuntimeError):
    """A safe, user-facing Remote Connect error."""


def run(
    command: Sequence[str],
    *,
    input_text: str | None = None,
    check: bool = True,
) -> subprocess.CompletedProcess[str]:
    try:
        completed = subprocess.run(
            list(command),
            input=input_text,
            text=True,
            capture_output=True,
            check=False,
        )
    except OSError as exc:
        raise RemoteConnectError(f"Could not run {command[0]}: {exc}") from exc
    if check and completed.returncode != 0:
        detail = (
            completed.stderr.strip() or completed.stdout.strip() or "command failed"
        )
        raise RemoteConnectError(f"{command[0]} failed: {detail}")
    return completed


def require_tool(name: str) -> str:
    path = shutil.which(name)
    if not path:
        raise RemoteConnectError(f"Required command is not installed: {name}")
    return path


def validate_slug(value: str, label: str) -> str:
    value = value.strip().lower()
    if not SLUG_RE.fullmatch(value):
        raise RemoteConnectError(
            f"{label} must use lowercase letters, numbers, dots, underscores, or hyphens"
        )
    return value


def workspace_rows(output: str) -> list[tuple[str, str | None]]:
    rows: list[tuple[str, str | None]] = []
    for raw_line in output.splitlines():
        line = raw_line.strip()
        if not line or line.startswith("WORKSPACE"):
            continue
        parts = line.split()
        if not parts:
            continue
        alias = None if len(parts) < 2 or parts[1] == "-" else parts[1]
        rows.append((parts[0], alias))
    return rows


def select_workspace(explicit: str | None) -> str:
    require_tool("asiri")
    rows = workspace_rows(run(["asiri", "workspace", "list"]).stdout)
    if not rows:
        raise RemoteConnectError(
            "No Asiri workspace is available. Set up Asiri or create a workspace first."
        )
    if explicit:
        for canonical, alias in rows:
            if explicit in {canonical, alias}:
                return explicit
        raise RemoteConnectError(f"Asiri workspace is not visible: {explicit}")
    return rows[0][0]


def list_metadata(workspace: str) -> list[dict[str, str]]:
    output = run(["asiri", "list", "--workspace", workspace, "remote-connect"]).stdout
    rows: list[dict[str, str]] = []
    for raw_line in output.splitlines():
        line = raw_line.strip()
        if not line or line.startswith(("WORKSPACE", "No secrets", "Next:")):
            continue
        parts = line.split()
        if len(parts) < 7 or not parts[1].startswith(TARGET_PREFIX):
            continue
        rows.append({"workspace": parts[0], "path": parts[1], "state": parts[4]})
    return rows


def metadata_paths(workspace: str) -> set[str]:
    return {row["path"] for row in list_metadata(workspace)}


def target_fields_from_paths(paths: set[str]) -> dict[str, set[str]]:
    targets: dict[str, set[str]] = {}
    for path in paths:
        parts = path.split("/")
        if len(parts) != 3 or parts[0] != "remote-connect" or parts[1] == "MAP":
            continue
        targets.setdefault(parts[1], set()).add(parts[2])
    return targets


def ensure_local_records(workspace: str, prefix: str) -> None:
    rows = [row for row in list_metadata(workspace) if row["path"].startswith(prefix)]
    if any(row["state"].startswith("remote-only") for row in rows):
        run(["asiri", "pull", "--workspace", workspace])


def target_ready(fields: set[str]) -> bool:
    return REQUIRED_FIELDS.issubset(fields) and bool(ADDRESS_FIELDS & fields)


def normalize_git_remote(remote: str) -> str:
    value = remote.strip()
    if not value:
        raise RemoteConnectError("Git remote is empty")

    host = ""
    path = ""
    if "://" in value:
        parsed = urlparse(value)
        if not parsed.hostname:
            raise RemoteConnectError("Git remote does not contain a host")
        host = parsed.hostname.lower()
        if parsed.port:
            host = f"{host}:{parsed.port}"
        path = parsed.path
    else:
        match = re.fullmatch(r"(?:[^@/]+@)?([^:/]+):(.+)", value)
        if not match:
            raise RemoteConnectError("Git remote is not a portable hosted URL")
        host, path = match.group(1).lower(), match.group(2)

    path = path.strip("/")
    if path.endswith(".git"):
        path = path[:-4]
    if not path or path.startswith("../"):
        raise RemoteConnectError("Git remote does not contain a repository path")
    return f"{host}/{path.lower()}"


def git_root(cwd: Path) -> Path | None:
    completed = run(
        ["git", "-C", str(cwd), "rev-parse", "--show-toplevel"], check=False
    )
    if completed.returncode != 0:
        return None
    return Path(completed.stdout.strip()).resolve()


def git_remote(cwd: Path) -> str | None:
    root = git_root(cwd)
    if not root:
        return None
    remotes = run(["git", "-C", str(root), "remote"], check=False)
    if remotes.returncode != 0:
        return None
    names = [line.strip() for line in remotes.stdout.splitlines() if line.strip()]
    if not names:
        return None
    name = "origin" if "origin" in names else names[0]
    result = run(["git", "-C", str(root), "remote", "get-url", name], check=False)
    if result.returncode != 0 or not result.stdout.strip():
        return None
    try:
        return normalize_git_remote(result.stdout.strip())
    except RemoteConnectError:
        return None


def find_marker(cwd: Path) -> tuple[str | None, Path | None]:
    root = git_root(cwd)
    candidates = [root] if root else [cwd.resolve(), *cwd.resolve().parents]
    for directory in candidates:
        if directory is None:
            continue
        marker = directory / MARKER_NAME
        if marker.is_file():
            project_id = validate_slug(
                marker.read_text(encoding="utf-8").strip(), "Project ID"
            )
            return project_id, directory
    return None, root


def project_root(cwd: Path) -> Path:
    return git_root(cwd) or cwd.resolve()


def project_id_from_remote(remote: str) -> str:
    name = remote.rstrip("/").rsplit("/", 1)[-1]
    candidate = re.sub(r"[^a-z0-9._-]+", "-", name.lower()).strip("-._")
    return validate_slug(candidate, "Project ID")


def validate_map(data: Any) -> dict[str, dict[str, Any]]:
    if not isinstance(data, dict):
        raise RemoteConnectError("Remote Connect MAP must be a JSON object")
    for project_id, entry in data.items():
        validate_slug(project_id, "Project ID")
        if not isinstance(entry, dict):
            raise RemoteConnectError(f"MAP entry {project_id} must be an object")
        remotes = entry.get("remotes", [])
        environments = entry.get("environments", {})
        default = entry.get("default")
        if not isinstance(remotes, list) or not all(
            isinstance(v, str) for v in remotes
        ):
            raise RemoteConnectError(f"MAP entry {project_id} has invalid remotes")
        if not isinstance(environments, dict) or not all(
            isinstance(key, str) and isinstance(value, str)
            for key, value in environments.items()
        ):
            raise RemoteConnectError(f"MAP entry {project_id} has invalid environments")
        for environment, target in environments.items():
            validate_slug(environment, "Environment")
            validate_slug(target, "Target")
        if default is not None:
            validate_slug(str(default), "Default environment")
            if default not in environments:
                raise RemoteConnectError(
                    f"MAP entry {project_id} default is not present in environments"
                )
    return data


def load_map_file(path: Path) -> dict[str, dict[str, Any]]:
    try:
        return validate_map(json.loads(path.read_text(encoding="utf-8")))
    except (OSError, json.JSONDecodeError) as exc:
        raise RemoteConnectError(f"Could not read Remote Connect MAP: {exc}") from exc


def resolve_map(
    data: dict[str, dict[str, Any]],
    *,
    cwd: Path,
    project: str | None,
    environment: str | None,
) -> dict[str, str]:
    marker_id, _ = find_marker(cwd)
    remote = git_remote(cwd)

    if project:
        project_id = validate_slug(project, "Project ID")
        if project_id not in data:
            raise RemoteConnectError(f"Project is not present in MAP: {project_id}")
    elif remote:
        matches = [
            project_id
            for project_id, entry in data.items()
            if remote in entry.get("remotes", [])
        ]
        if len(matches) > 1:
            raise RemoteConnectError("Current Git remote matches multiple MAP projects")
        if matches:
            project_id = matches[0]
        elif marker_id and marker_id in data:
            project_id = marker_id
        else:
            raise RemoteConnectError("Current Git remote is not associated in MAP")
    elif marker_id and marker_id in data:
        project_id = marker_id
    else:
        raise RemoteConnectError(
            "Could not identify this project. Associate it or provide --project."
        )

    entry = data[project_id]
    selected_environment = environment or entry.get("default")
    if not selected_environment:
        raise RemoteConnectError(f"Project {project_id} has no default environment")
    selected_environment = validate_slug(selected_environment, "Environment")
    target = entry.get("environments", {}).get(selected_environment)
    if not target:
        raise RemoteConnectError(
            f"Project {project_id} has no {selected_environment} environment mapping"
        )
    return {
        "project": project_id,
        "environment": selected_environment,
        "target": target,
    }


def update_map_data(
    data: dict[str, dict[str, Any]],
    *,
    project_id: str,
    remote: str | None,
    environment: str,
    target: str,
    set_default: bool,
    replace: bool,
) -> dict[str, dict[str, Any]]:
    validate_map(data)
    project_id = validate_slug(project_id, "Project ID")
    environment = validate_slug(environment, "Environment")
    target = validate_slug(target, "Target")
    entry = data.setdefault(
        project_id, {"remotes": [], "default": environment, "environments": {}}
    )
    remotes = entry.setdefault("remotes", [])
    environments = entry.setdefault("environments", {})
    existing_target = environments.get(environment)
    if existing_target and existing_target != target and not replace:
        raise RemoteConnectError(
            f"{project_id} {environment} already maps to {existing_target}; use --replace to change it"
        )
    environments[environment] = target
    if remote and remote not in remotes:
        remotes.append(remote)
        remotes.sort()
    if not entry.get("default") or set_default:
        entry["default"] = environment
    return validate_map(data)


def ensure_map(workspace: str) -> None:
    rows = list_metadata(workspace)
    map_rows = [row for row in rows if row["path"] == MAP_PATH]
    if map_rows and map_rows[0]["state"].startswith(("remote-only", "synced")):
        run(["asiri", "pull", "--workspace", workspace])
        map_rows = [row for row in list_metadata(workspace) if row["path"] == MAP_PATH]
    if not map_rows:
        with tempfile.NamedTemporaryFile("w", encoding="utf-8", delete=False) as handle:
            handle.write("{}\n")
            temp_path = handle.name
        try:
            os.chmod(temp_path, 0o600)
            run(
                [
                    "asiri",
                    "add",
                    "--workspace",
                    workspace,
                    MAP_PATH,
                    "--value-file",
                    temp_path,
                ]
            )
        finally:
            Path(temp_path).unlink(missing_ok=True)
    grant_mount(workspace, MAP_PATH)


def mounted_internal_command(workspace: str, internal_args: Sequence[str]) -> list[str]:
    return [
        "asiri",
        "mount",
        "--workspace",
        workspace,
        "--agent",
        RUNTIME_LABEL,
        MAP_PATH,
        "--",
        sys.executable,
        str(Path(__file__).resolve()),
        *internal_args,
    ]


def resolve_target(
    workspace: str,
    *,
    cwd: Path,
    project: str | None,
    environment: str | None,
    target: str | None,
) -> dict[str, str | None]:
    if target:
        return {
            "workspace": workspace,
            "project": project,
            "environment": environment,
            "target": validate_slug(target, "Target"),
        }
    if MAP_PATH not in metadata_paths(workspace):
        raise RemoteConnectError(
            "Remote Connect MAP is not configured in this workspace"
        )
    ensure_local_records(workspace, MAP_PATH)
    arguments = ["_resolve", "--cwd", str(cwd)]
    if project:
        arguments.extend(["--project", project])
    if environment:
        arguments.extend(["--environment", environment])
    completed = run(mounted_internal_command(workspace, arguments))
    try:
        result = json.loads(completed.stdout)
    except json.JSONDecodeError as exc:
        raise RemoteConnectError(
            "Remote Connect MAP resolver returned invalid output"
        ) from exc
    result["workspace"] = workspace
    return result


def write_marker(root: Path, project_id: str, *, replace: bool) -> None:
    marker = root / MARKER_NAME
    if marker.exists():
        existing = marker.read_text(encoding="utf-8").strip()
        if existing == project_id:
            return
        if not replace:
            raise RemoteConnectError(
                f"Repository marker already names {existing}; use --replace to change it"
            )
    marker.write_text(project_id + "\n", encoding="utf-8")


def associate_project(
    *,
    workspace: str,
    cwd: Path,
    target: str,
    environment: str,
    project_id: str | None,
    set_default: bool,
    replace: bool,
    write_project_marker: bool,
    local_only: bool,
) -> dict[str, str]:
    target = validate_slug(target, "Target")
    environment = validate_slug(environment, "Environment")
    fields = target_fields_from_paths(metadata_paths(workspace)).get(target, set())
    if not target_ready(fields):
        raise RemoteConnectError(f"Target envelope is incomplete or missing: {target}")

    remote = git_remote(cwd)
    marker_id, _ = find_marker(cwd)
    selected_project = project_id or marker_id
    if not selected_project and remote:
        selected_project = project_id_from_remote(remote)
    if not selected_project:
        raise RemoteConnectError(
            "Provide --project-id when associating a directory without a Git remote"
        )
    selected_project = validate_slug(selected_project, "Project ID")
    root = project_root(cwd)
    marker = root / MARKER_NAME
    if write_project_marker and marker.exists():
        existing = marker.read_text(encoding="utf-8").strip()
        if existing != selected_project and not replace:
            raise RemoteConnectError(
                f"Repository marker already names {existing}; use --replace to change it"
            )

    ensure_map(workspace)
    arguments = [
        "_update-map",
        "--workspace",
        workspace,
        "--project-id",
        selected_project,
        "--environment",
        environment,
        "--target",
        target,
    ]
    if remote:
        arguments.extend(["--remote", remote])
    if set_default:
        arguments.append("--set-default")
    if replace:
        arguments.append("--replace")
    update_result = run(mounted_internal_command(workspace, arguments)).stdout.strip()
    if update_result not in {"changed", "unchanged"}:
        raise RemoteConnectError("MAP updater returned an invalid status")
    if update_result == "changed" and not local_only:
        run(
            [
                "asiri",
                "push",
                "--workspace",
                workspace,
                "--secret",
                MAP_PATH,
                "--yes",
            ]
        )
    if write_project_marker:
        write_marker(root, selected_project, replace=replace)
    return {
        "workspace": workspace,
        "project": selected_project,
        "environment": environment,
        "target": target,
    }


def parse_ssh_config(alias: str) -> dict[str, Any]:
    require_tool("ssh")
    completed = run(["ssh", "-G", alias])
    values: dict[str, list[str]] = {}
    for line in completed.stdout.splitlines():
        key, separator, value = line.partition(" ")
        if separator:
            values.setdefault(key.lower(), []).append(value.strip())
    if values.get("proxycommand", ["none"])[0].lower() != "none":
        raise RemoteConnectError(
            "SSH ProxyCommand profiles are not supported in this release"
        )
    if values.get("proxyjump", ["none"])[0].lower() != "none":
        raise RemoteConnectError(
            "SSH ProxyJump profiles are not supported in this release"
        )
    identity_files = [
        Path(os.path.expanduser(path)).resolve()
        for path in values.get("identityfile", [])
    ]
    identity = next(
        (path for path in identity_files if path.is_file() and path.suffix != ".pub"),
        None,
    )
    if not identity:
        raise RemoteConnectError(
            f"No readable private key was resolved for SSH alias {alias}"
        )
    return {
        "HOST": values.get("hostname", [alias])[0],
        "USERNAME": values.get("user", [None])[0],
        "PORT": values.get("port", ["22"])[0],
        "PRIVATE_KEY": identity,
    }


def validate_scalar(value: str, label: str) -> str:
    stripped = value.strip()
    if not stripped or any(character.isspace() for character in stripped):
        raise RemoteConnectError(
            f"{label} must be a non-empty value without whitespace"
        )
    if stripped.startswith("-"):
        raise RemoteConnectError(f"{label} cannot start with a hyphen")
    return stripped


def validate_port(value: str) -> str:
    if not value.isdigit() or not 1 <= int(value) <= 65535:
        raise RemoteConnectError("SSH port must be between 1 and 65535")
    return value


def known_hosts_for(host: str, port: str) -> str | None:
    require_tool("ssh-keygen")
    candidates = [f"[{host}]:{port}"] if port != "22" else [host]
    if port == "22":
        candidates.append(f"[{host}]:22")
    lines: list[str] = []
    for candidate in candidates:
        completed = run(["ssh-keygen", "-F", candidate], check=False)
        if completed.returncode == 0:
            lines.extend(
                line
                for line in completed.stdout.splitlines()
                if line and not line.startswith("#")
            )
    unique = list(dict.fromkeys(lines))
    return "\n".join(unique) + "\n" if unique else None


def scan_host_keys(host: str, port: str) -> str:
    require_tool("ssh-keyscan")
    arguments = ["ssh-keyscan", "-T", "5"]
    if port != "22":
        arguments.extend(["-p", port])
    arguments.append(host)
    completed = run(arguments, check=False)
    lines = [
        line
        for line in completed.stdout.splitlines()
        if line and not line.startswith("#")
    ]
    if completed.returncode != 0 or not lines:
        raise RemoteConnectError("Could not retrieve the SSH host key")
    return "\n".join(dict.fromkeys(lines)) + "\n"


def host_key_fingerprints(known_hosts_text: str) -> list[str]:
    require_tool("ssh-keygen")
    completed = run(
        ["ssh-keygen", "-lf", "-"],
        input_text=known_hosts_text,
        check=False,
    )
    if completed.returncode != 0:
        raise RemoteConnectError("Could not calculate the SSH host-key fingerprint")
    fingerprints: list[str] = []
    for line in completed.stdout.splitlines():
        parts = line.split()
        if len(parts) >= 2 and parts[1].startswith(("SHA256:", "MD5:")):
            label = parts[1]
            if parts[-1].startswith("(") and parts[-1].endswith(")"):
                label = f"{label} {parts[-1]}"
            fingerprints.append(label)
    unique = list(dict.fromkeys(fingerprints))
    if not unique:
        raise RemoteConnectError("Could not calculate the SSH host-key fingerprint")
    return unique


def add_secret_stdin(workspace: str, path: str, value: str) -> None:
    run(
        ["asiri", "add", "--workspace", workspace, path, "--stdin"],
        input_text=value,
    )


def add_secret_file(workspace: str, path: str, value_file: Path) -> None:
    if not value_file.is_file():
        raise RemoteConnectError(f"Secret input file does not exist: {value_file}")
    run(
        [
            "asiri",
            "add",
            "--workspace",
            workspace,
            path,
            "--value-file",
            str(value_file),
        ]
    )


def grant_mount(workspace: str, path: str) -> None:
    output = run(["asiri", "policy", "list", "--workspace", workspace]).stdout
    suffix = "/" + path
    for line in output.splitlines():
        parts = line.split()
        if (
            len(parts) >= 5
            and parts[1] == RUNTIME_LABEL
            and parts[2].endswith(suffix)
            and "mount" in parts[3].split(",")
        ):
            return
    run(
        [
            "asiri",
            "grant",
            "--workspace",
            workspace,
            RUNTIME_LABEL,
            path,
            "--mount",
        ]
    )


def setup_target(args: argparse.Namespace) -> dict[str, str]:
    workspace = select_workspace(args.workspace)
    target = validate_slug(args.target, "Target")
    ensure_local_records(workspace, f"{TARGET_PREFIX}{target}/")
    paths = metadata_paths(workspace)
    fields = target_fields_from_paths(paths).get(target, set())
    missing_core = bool({"USERNAME", "PRIVATE_KEY"} - fields) or not bool(
        ADDRESS_FIELDS & fields
    )
    missing_known_hosts = "KNOWN_HOSTS" not in fields

    source: dict[str, Any] = {}
    known_hosts_text: str | None = None
    if args.from_ssh and (missing_core or missing_known_hosts):
        source = parse_ssh_config(args.from_ssh)
    elif missing_core:
        if not (args.host and args.username and args.private_key):
            raise RemoteConnectError(
                "Missing target fields. Provide --from-ssh or --host, --username, and --private-key."
            )
        source = {
            "HOST": args.host,
            "USERNAME": args.username,
            "PORT": str(args.port or 22),
            "PRIVATE_KEY": Path(args.private_key).expanduser().resolve(),
        }

    if source:
        source["HOST"] = validate_scalar(str(source["HOST"]), "SSH host")
        source["USERNAME"] = validate_scalar(str(source["USERNAME"]), "SSH username")
        source["PORT"] = validate_port(str(source.get("PORT", "22")))
        private_key = Path(source["PRIVATE_KEY"])
        if not private_key.is_file():
            raise RemoteConnectError("Resolved SSH private key does not exist")

    if missing_known_hosts:
        if args.known_hosts:
            known_hosts_path = Path(args.known_hosts).expanduser().resolve()
            if not known_hosts_path.is_file():
                raise RemoteConnectError("Known-hosts file does not exist")
            known_hosts_text = known_hosts_path.read_text(encoding="utf-8")
        elif source:
            known_hosts_text = known_hosts_for(str(source["HOST"]), str(source["PORT"]))
            if not known_hosts_text:
                scanned_host_keys = scan_host_keys(
                    str(source["HOST"]), str(source["PORT"])
                )
                fingerprints = host_key_fingerprints(scanned_host_keys)
                if not getattr(args, "accept_host_key", False):
                    fingerprint_text = ", ".join(fingerprints)
                    raise RemoteConnectError(
                        "SSH host key is not trusted yet. Retrieved fingerprint(s): "
                        f"{fingerprint_text}. Ask the user to verify them or approve "
                        "trust on first use, then rerun with --accept-host-key."
                    )
                known_hosts_text = scanned_host_keys
        if not known_hosts_text or not known_hosts_text.strip():
            raise RemoteConnectError(
                "An SSH known-hosts entry is required"
            )

    if source:
        if "HOST" not in fields and "IP" not in fields:
            add_secret_stdin(
                workspace, f"{TARGET_PREFIX}{target}/HOST", str(source["HOST"])
            )
            fields.add("HOST")
        if "USERNAME" not in fields:
            add_secret_stdin(
                workspace,
                f"{TARGET_PREFIX}{target}/USERNAME",
                str(source["USERNAME"]),
            )
            fields.add("USERNAME")
        if "PORT" not in fields:
            add_secret_stdin(
                workspace, f"{TARGET_PREFIX}{target}/PORT", str(source["PORT"])
            )
            fields.add("PORT")
        if "PRIVATE_KEY" not in fields:
            add_secret_file(
                workspace, f"{TARGET_PREFIX}{target}/PRIVATE_KEY", private_key
            )
            fields.add("PRIVATE_KEY")
    if missing_known_hosts and known_hosts_text:
        add_secret_stdin(
            workspace,
            f"{TARGET_PREFIX}{target}/KNOWN_HOSTS",
            known_hosts_text,
        )
        fields.add("KNOWN_HOSTS")

    if not target_ready(fields):
        raise RemoteConnectError(f"Target envelope remains incomplete: {target}")

    for field in sorted(fields & (REQUIRED_FIELDS | ADDRESS_FIELDS | OPTIONAL_FIELDS)):
        grant_mount(workspace, f"{TARGET_PREFIX}{target}/{field}")
    if not args.local_only:
        run(
            [
                "asiri",
                "push",
                "--workspace",
                workspace,
                "--scope",
                f"{TARGET_PREFIX}{target}",
                "--yes",
            ]
        )

    if args.no_associate:
        result = {"workspace": workspace, "target": target}
    else:
        result = associate_project(
            workspace=workspace,
            cwd=Path(args.cwd).resolve(),
            target=target,
            environment=args.environment,
            project_id=args.project_id,
            set_default=args.set_default,
            replace=args.replace,
            write_project_marker=not args.no_marker,
            local_only=args.local_only,
        )
    if not args.no_verify:
        verify_target(workspace, target)
    return result


def read_mounted_field(
    directory: Path, names: Sequence[str], required: bool
) -> tuple[str | None, Path | None]:
    for name in names:
        path = directory / name
        if path.is_file():
            return path.read_text(encoding="utf-8").strip(), path
    if required:
        raise RemoteConnectError(f"Mounted target is missing {names[0]}")
    return None, None


def mounted_file(directory: Path, name: str) -> Path:
    path = directory / name
    if not path.is_file():
        raise RemoteConnectError(f"Mounted target is missing {name}")
    return path


def command_doctor(args: argparse.Namespace) -> int:
    status: dict[str, Any] = {
        "asiri": bool(shutil.which("asiri")),
        "ssh": bool(shutil.which("ssh")),
        "git": bool(shutil.which("git")),
    }
    if not all(status.values()):
        missing = ", ".join(key for key, value in status.items() if not value)
        raise RemoteConnectError(f"Missing required commands: {missing}")
    workspace = select_workspace(args.workspace)
    paths = metadata_paths(workspace)
    targets = target_fields_from_paths(paths)
    marker, _ = find_marker(Path(args.cwd).resolve())
    remote = git_remote(Path(args.cwd).resolve())
    status.update(
        {
            "workspace": workspace,
            "map": MAP_PATH in paths,
            "targets": len(targets),
            "projectIdentity": marker or remote,
        }
    )
    if args.json:
        print(json.dumps(status, sort_keys=True))
    else:
        print(f"Workspace: {workspace}")
        print(f"Remote Connect MAP: {'ready' if status['map'] else 'not configured'}")
        print(f"Targets: {status['targets']}")
        print(f"Current project: {status['projectIdentity'] or 'not identified'}")
    return 0


def command_targets(args: argparse.Namespace) -> int:
    workspace = select_workspace(args.workspace)
    targets = target_fields_from_paths(metadata_paths(workspace))
    result = [
        {"target": target, "ready": target_ready(fields), "fields": sorted(fields)}
        for target, fields in sorted(targets.items())
    ]
    if args.json:
        print(json.dumps({"workspace": workspace, "targets": result}, sort_keys=True))
    else:
        print(f"Workspace: {workspace}")
        if not result:
            print("No Remote Connect targets found.")
        for item in result:
            state = "ready" if item["ready"] else "incomplete"
            print(f"{item['target']}\t{state}\t{','.join(item['fields'])}")
    return 0


def command_resolve(args: argparse.Namespace) -> int:
    workspace = select_workspace(args.workspace)
    result = resolve_target(
        workspace,
        cwd=Path(args.cwd).resolve(),
        project=args.project,
        environment=args.environment,
        target=args.target,
    )
    if args.json:
        print(json.dumps(result, sort_keys=True))
    else:
        print(f"Workspace: {result['workspace']}")
        if result.get("project"):
            print(f"Project: {result['project']}")
        if result.get("environment"):
            print(f"Environment: {result['environment']}")
        print(f"Target: {result['target']}")
    return 0


def command_associate(args: argparse.Namespace) -> int:
    workspace = select_workspace(args.workspace)
    result = associate_project(
        workspace=workspace,
        cwd=Path(args.cwd).resolve(),
        target=args.target,
        environment=args.environment,
        project_id=args.project_id,
        set_default=args.set_default,
        replace=args.replace,
        write_project_marker=not args.no_marker,
        local_only=args.local_only,
    )
    print(f"Workspace: {result['workspace']}")
    print(
        f"Associated {result['project']} {result['environment']} with {result['target']}."
    )
    return 0


def command_setup(args: argparse.Namespace) -> int:
    result = setup_target(args)
    print(f"Workspace: {result['workspace']}")
    print(f"Target ready: {result['target']}")
    if result.get("project"):
        print(
            f"Associated {result['project']} {result['environment']} with {result['target']}."
        )
    return 0


def command_connect(args: argparse.Namespace) -> int:
    workspace = select_workspace(args.workspace)
    result = resolve_target(
        workspace,
        cwd=Path(args.cwd).resolve(),
        project=args.project,
        environment=args.environment,
        target=args.target,
    )
    target = str(result["target"])
    ensure_local_records(workspace, f"{TARGET_PREFIX}{target}/")
    fields = target_fields_from_paths(metadata_paths(workspace)).get(target, set())
    if not target_ready(fields):
        raise RemoteConnectError(f"Target envelope is incomplete or missing: {target}")
    command = [
        "asiri",
        "mount",
        "--workspace",
        workspace,
        "--agent",
        RUNTIME_LABEL,
        f"{TARGET_PREFIX}{target}",
        "--",
        sys.executable,
        str(Path(__file__).resolve()),
        "_connect",
    ]
    ssh_args = list(args.ssh_args)
    if ssh_args and ssh_args[0] == "--":
        ssh_args = ssh_args[1:]
    if ssh_args:
        command.extend(["--", *ssh_args])
    os.execvp(command[0], command)
    return 0


def command_internal_resolve(args: argparse.Namespace) -> int:
    secrets_dir = os.environ.get("ASIRI_SECRETS_DIR")
    if not secrets_dir:
        raise RemoteConnectError("MAP resolver must run inside asiri mount")
    data = load_map_file(Path(secrets_dir) / "MAP")
    result = resolve_map(
        data,
        cwd=Path(args.cwd).resolve(),
        project=args.project,
        environment=args.environment,
    )
    print(json.dumps(result, sort_keys=True))
    return 0


def command_internal_update_map(args: argparse.Namespace) -> int:
    secrets_dir = os.environ.get("ASIRI_SECRETS_DIR")
    if not secrets_dir:
        raise RemoteConnectError("MAP updater must run inside asiri mount")
    data = load_map_file(Path(secrets_dir) / "MAP")
    original = json.dumps(data, sort_keys=True, separators=(",", ":"))
    updated = update_map_data(
        data,
        project_id=args.project_id,
        remote=args.remote,
        environment=args.environment,
        target=args.target,
        set_default=args.set_default,
        replace=args.replace,
    )
    if json.dumps(updated, sort_keys=True, separators=(",", ":")) == original:
        print("unchanged")
        return 0
    run(
        [
            "asiri",
            "rotate",
            "--workspace",
            args.workspace,
            MAP_PATH,
            "--stdin",
        ],
        input_text=json.dumps(updated, indent=2, sort_keys=True) + "\n",
    )
    print("changed")
    return 0


def ssh_config_quote(value: str) -> str:
    if "\n" in value or "\r" in value:
        raise RemoteConnectError("SSH configuration value contains a newline")
    return '"' + value.replace("\\", "\\\\").replace('"', '\\"') + '"'


def mounted_ssh_command(directory: Path, ssh_args: Sequence[str]) -> list[str]:
    host, _ = read_mounted_field(directory, ["HOST", "IP"], True)
    username, _ = read_mounted_field(directory, ["USERNAME"], True)
    port, _ = read_mounted_field(directory, ["PORT"], False)
    private_key_path = mounted_file(directory, "PRIVATE_KEY")
    known_hosts_path = mounted_file(directory, "KNOWN_HOSTS")
    if host is None or username is None:
        raise RemoteConnectError("Mounted target is missing SSH connection fields")
    host = validate_scalar(host, "SSH host")
    username = validate_scalar(username, "SSH username")
    port = validate_port(port or "22")
    require_tool("ssh")
    config_path = directory / "ssh_config"
    config = "\n".join(
        [
            "Host asiri-remote",
            f"  HostName {ssh_config_quote(host)}",
            f"  User {ssh_config_quote(username)}",
            f"  Port {port}",
            f"  IdentityFile {ssh_config_quote(str(private_key_path))}",
            f"  UserKnownHostsFile {ssh_config_quote(str(known_hosts_path))}",
            "  IdentitiesOnly yes",
            "  BatchMode yes",
            "  PasswordAuthentication no",
            "  KbdInteractiveAuthentication no",
            "  StrictHostKeyChecking yes",
            "",
        ]
    )
    config_path.write_text(config, encoding="utf-8")
    os.chmod(config_path, 0o600)
    return ["ssh", "-F", str(config_path), "asiri-remote", *ssh_args]


def verify_target(workspace: str, target: str) -> None:
    completed = run(
        [
            "asiri",
            "mount",
            "--workspace",
            workspace,
            "--agent",
            RUNTIME_LABEL,
            f"{TARGET_PREFIX}{target}",
            "--",
            sys.executable,
            str(Path(__file__).resolve()),
            "_verify",
        ],
        check=False,
    )
    if completed.returncode != 0:
        raise RemoteConnectError(
            "Target was saved, but SSH verification failed. Check the key, username, network, and verified host key."
        )


def command_internal_connect(args: argparse.Namespace) -> int:
    secrets_dir = os.environ.get("ASIRI_SECRETS_DIR")
    if not secrets_dir:
        raise RemoteConnectError("SSH launcher must run inside asiri mount")
    directory = Path(secrets_dir)
    ssh_args = list(args.ssh_args)
    if ssh_args and ssh_args[0] == "--":
        ssh_args = ssh_args[1:]
    command = mounted_ssh_command(directory, ssh_args)
    os.execvp(command[0], command)
    return 0


def command_internal_verify(args: argparse.Namespace) -> int:
    del args
    secrets_dir = os.environ.get("ASIRI_SECRETS_DIR")
    if not secrets_dir:
        raise RemoteConnectError("SSH verifier must run inside asiri mount")
    command = mounted_ssh_command(Path(secrets_dir), ["true"])
    completed = subprocess.run(command, text=True, capture_output=True, check=False)
    return 0 if completed.returncode == 0 else 1


def add_common(parser: argparse.ArgumentParser, *, cwd: bool = False) -> None:
    parser.add_argument("--workspace")
    if cwd:
        parser.add_argument("--cwd", default=os.getcwd())


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Connect to Asiri-managed SSH targets without exposing credentials."
    )
    subparsers = parser.add_subparsers(
        dest="command",
        required=True,
        metavar="{doctor,targets,resolve,associate,setup,connect}",
    )

    doctor = subparsers.add_parser(
        "doctor", help="Check local Remote Connect readiness"
    )
    add_common(doctor, cwd=True)
    doctor.add_argument("--json", action="store_true")
    doctor.set_defaults(func=command_doctor)

    targets = subparsers.add_parser("targets", help="List target metadata")
    add_common(targets)
    targets.add_argument("--json", action="store_true")
    targets.set_defaults(func=command_targets)

    resolve = subparsers.add_parser("resolve", help="Resolve a target")
    add_common(resolve, cwd=True)
    resolve.add_argument("--project")
    resolve.add_argument("--environment")
    resolve.add_argument("--target")
    resolve.add_argument("--json", action="store_true")
    resolve.set_defaults(func=command_resolve)

    associate = subparsers.add_parser(
        "associate", help="Associate the current project with a target"
    )
    add_common(associate, cwd=True)
    associate.add_argument("--target", required=True)
    associate.add_argument("--environment", default="prod")
    associate.add_argument("--project-id")
    associate.add_argument("--set-default", action="store_true")
    associate.add_argument("--replace", action="store_true")
    associate.add_argument("--no-marker", action="store_true")
    associate.add_argument("--local-only", action="store_true")
    associate.set_defaults(func=command_associate)

    setup = subparsers.add_parser(
        "setup", help="Import or create a target and associate the current project"
    )
    add_common(setup, cwd=True)
    setup.add_argument("--target", required=True)
    setup.add_argument("--from-ssh")
    setup.add_argument("--host")
    setup.add_argument("--username")
    setup.add_argument("--port", type=int)
    setup.add_argument("--private-key")
    setup.add_argument("--known-hosts")
    setup.add_argument("--accept-host-key", action="store_true")
    setup.add_argument("--environment", default="prod")
    setup.add_argument("--project-id")
    setup.add_argument("--set-default", action="store_true")
    setup.add_argument("--replace", action="store_true")
    setup.add_argument("--no-marker", action="store_true")
    setup.add_argument("--no-associate", action="store_true")
    setup.add_argument("--no-verify", action="store_true")
    setup.add_argument("--local-only", action="store_true")
    setup.set_defaults(func=command_setup)

    connect = subparsers.add_parser("connect", help="Connect to a resolved target")
    add_common(connect, cwd=True)
    connect.add_argument("--project")
    connect.add_argument("--environment")
    connect.add_argument("--target")
    connect.add_argument("ssh_args", nargs=argparse.REMAINDER)
    connect.set_defaults(func=command_connect)

    internal_resolve = subparsers.add_parser("_resolve")
    internal_resolve.add_argument("--cwd", required=True)
    internal_resolve.add_argument("--project")
    internal_resolve.add_argument("--environment")
    internal_resolve.set_defaults(func=command_internal_resolve)

    internal_update = subparsers.add_parser("_update-map")
    internal_update.add_argument("--workspace", required=True)
    internal_update.add_argument("--project-id", required=True)
    internal_update.add_argument("--remote")
    internal_update.add_argument("--environment", required=True)
    internal_update.add_argument("--target", required=True)
    internal_update.add_argument("--set-default", action="store_true")
    internal_update.add_argument("--replace", action="store_true")
    internal_update.set_defaults(func=command_internal_update_map)

    internal_connect = subparsers.add_parser("_connect")
    internal_connect.add_argument("ssh_args", nargs=argparse.REMAINDER)
    internal_connect.set_defaults(func=command_internal_connect)

    internal_verify = subparsers.add_parser("_verify")
    internal_verify.set_defaults(func=command_internal_verify)
    return parser


def main(argv: Sequence[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        return int(args.func(args))
    except RemoteConnectError as exc:
        print(f"remote-connect: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
