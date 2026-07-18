from __future__ import annotations

import argparse
import importlib.util
import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock


SCRIPT = Path(__file__).parents[1] / "scripts" / "remote_connect.py"
SPEC = importlib.util.spec_from_file_location("remote_connect", SCRIPT)
assert SPEC and SPEC.loader
remote_connect = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(remote_connect)


class RemoteConnectTests(unittest.TestCase):
    def test_skill_declares_asiri_envelope_contract(self) -> None:
        skill = (Path(__file__).parents[1] / "SKILL.md").read_text(encoding="utf-8")
        required_conventions = [
            "<workspace>/remote-connect/MAP",
            "<workspace>/remote-connect/<target>/HOST",
            "<workspace>/remote-connect/<target>/USERNAME",
            "<workspace>/remote-connect/<target>/PORT",
            "<workspace>/remote-connect/<target>/PRIVATE_KEY",
            "<workspace>/remote-connect/<target>/KNOWN_HOSTS",
            "remote-connect/app-prod/PRIVATE_KEY",
        ]
        for convention in required_conventions:
            self.assertIn(convention, skill)

    def test_readme_covers_install_setup_and_envelope(self) -> None:
        readme = (Path(__file__).parents[1] / "README.md").read_text(encoding="utf-8")
        required_sections = [
            "## Install",
            "## First setup",
            "## What gets stored",
            "## How repo matching works",
            "## Safety choices",
            "<workspace>/remote-connect/MAP",
            "<workspace>/remote-connect/<target>/PRIVATE_KEY",
        ]
        for section in required_sections:
            self.assertIn(section, readme)

    def test_normalizes_common_git_remote_forms(self) -> None:
        expected = "git.example.com/platform/inventory-service"
        self.assertEqual(
            remote_connect.normalize_git_remote(
                "git@git.example.com:platform/inventory-service.git"
            ),
            expected,
        )
        self.assertEqual(
            remote_connect.normalize_git_remote(
                "https://git.example.com/platform/inventory-service.git"
            ),
            expected,
        )

    def test_updates_minimal_map(self) -> None:
        updated = remote_connect.update_map_data(
            {},
            project_id="inventory-service",
            remote="git.example.com/platform/inventory-service",
            environment="prod",
            target="app-prod",
            set_default=False,
            replace=False,
        )
        self.assertEqual(updated["inventory-service"]["default"], "prod")
        self.assertEqual(
            updated["inventory-service"]["environments"]["prod"], "app-prod"
        )

    def test_repeated_map_update_is_content_idempotent(self) -> None:
        data = {
            "inventory-service": {
                "remotes": ["git.example.com/platform/inventory-service"],
                "default": "prod",
                "environments": {"prod": "app-prod"},
            }
        }
        before = json.dumps(data, sort_keys=True, separators=(",", ":"))
        updated = remote_connect.update_map_data(
            data,
            project_id="inventory-service",
            remote="git.example.com/platform/inventory-service",
            environment="prod",
            target="app-prod",
            set_default=False,
            replace=False,
        )
        after = json.dumps(updated, sort_keys=True, separators=(",", ":"))
        self.assertEqual(before, after)

    def test_refuses_to_replace_mapping_without_opt_in(self) -> None:
        data = {
            "inventory-service": {
                "remotes": [],
                "default": "prod",
                "environments": {"prod": "old-host"},
            }
        }
        with self.assertRaises(remote_connect.RemoteConnectError):
            remote_connect.update_map_data(
                data,
                project_id="inventory-service",
                remote=None,
                environment="prod",
                target="new-host",
                set_default=False,
                replace=False,
            )

    def test_falls_back_to_marker_without_git_remote(self) -> None:
        data = {
            "local-project": {
                "remotes": [],
                "default": "prod",
                "environments": {"prod": "local-host"},
            }
        }
        with tempfile.TemporaryDirectory() as temp_dir:
            root = Path(temp_dir)
            (root / ".remote-connect").write_text("local-project\n", encoding="utf-8")
            result = remote_connect.resolve_map(
                data, cwd=root, project=None, environment=None
            )
        self.assertEqual(result["target"], "local-host")

    def test_falls_back_to_marker_for_unportable_git_remote(self) -> None:
        data = {
            "local-project": {
                "remotes": [],
                "default": "prod",
                "environments": {"prod": "local-host"},
            }
        }
        with tempfile.TemporaryDirectory() as temp_dir:
            root = Path(temp_dir)
            subprocess.run(["git", "init", "-q", str(root)], check=True)
            subprocess.run(
                ["git", "-C", str(root), "remote", "add", "origin", "/tmp/local-repo"],
                check=True,
            )
            (root / ".remote-connect").write_text("local-project\n", encoding="utf-8")
            result = remote_connect.resolve_map(
                data, cwd=root, project=None, environment=None
            )
        self.assertEqual(result["target"], "local-host")

    def test_requires_address_username_key_and_known_hosts(self) -> None:
        self.assertTrue(
            remote_connect.target_ready(
                {"HOST", "USERNAME", "PRIVATE_KEY", "KNOWN_HOSTS"}
            )
        )
        self.assertTrue(
            remote_connect.target_ready(
                {"IP", "USERNAME", "PRIVATE_KEY", "KNOWN_HOSTS"}
            )
        )
        self.assertFalse(remote_connect.target_ready({"USERNAME", "PRIVATE_KEY"}))
        self.assertFalse(
            remote_connect.target_ready({"HOST", "USERNAME", "PRIVATE_KEY"})
        )

    def test_quotes_ssh_config_values(self) -> None:
        self.assertEqual(
            remote_connect.ssh_config_quote("example.com"), '"example.com"'
        )
        with self.assertRaises(remote_connect.RemoteConnectError):
            remote_connect.ssh_config_quote("example.com\nProxyCommand bad")

    def test_mounted_ssh_command_keeps_credentials_out_of_argv(self) -> None:
        with tempfile.TemporaryDirectory() as temp_dir:
            directory = Path(temp_dir)
            fixtures = {
                "HOST": "private.example.test\n",
                "USERNAME": "deploy\n",
                "PORT": "2222\n",
                "PRIVATE_KEY": "dummy-private-key\n",
                "KNOWN_HOSTS": "private.example.test ssh-ed25519 dummy\n",
            }
            for name, value in fixtures.items():
                (directory / name).write_text(value, encoding="utf-8")
            with mock.patch.object(remote_connect, "require_tool", return_value="ssh"):
                command = remote_connect.mounted_ssh_command(directory, ["true"])
            config = (directory / "ssh_config").read_text(encoding="utf-8")

        self.assertNotIn("private.example.test", command)
        self.assertNotIn("deploy", command)
        self.assertIn("BatchMode yes", config)
        self.assertIn("PasswordAuthentication no", config)
        self.assertIn("KbdInteractiveAuthentication no", config)
        self.assertIn("StrictHostKeyChecking yes", config)

    def test_partial_setup_imports_only_missing_known_hosts(self) -> None:
        paths = {
            "remote-connect/demo/HOST",
            "remote-connect/demo/USERNAME",
            "remote-connect/demo/PRIVATE_KEY",
            "remote-connect/demo/PORT",
        }
        with tempfile.TemporaryDirectory() as temp_dir:
            key_path = Path(temp_dir) / "key"
            key_path.write_text("dummy", encoding="utf-8")
            args = argparse.Namespace(
                workspace=None,
                target="demo",
                from_ssh="demo-alias",
                host=None,
                username=None,
                port=None,
                private_key=None,
                known_hosts=None,
                local_only=True,
                no_associate=True,
                no_verify=True,
                cwd=temp_dir,
                environment="prod",
                project_id=None,
                set_default=False,
                replace=False,
                no_marker=False,
            )
            added: list[tuple[str, str]] = []
            with (
                mock.patch.object(
                    remote_connect, "select_workspace", return_value="demo"
                ),
                mock.patch.object(remote_connect, "ensure_local_records"),
                mock.patch.object(remote_connect, "metadata_paths", return_value=paths),
                mock.patch.object(
                    remote_connect,
                    "parse_ssh_config",
                    return_value={
                        "HOST": "host.example.test",
                        "USERNAME": "deploy",
                        "PORT": "22",
                        "PRIVATE_KEY": key_path,
                    },
                ),
                mock.patch.object(
                    remote_connect,
                    "known_hosts_for",
                    return_value="host.example.test ssh-ed25519 dummy\n",
                ),
                mock.patch.object(
                    remote_connect,
                    "add_secret_stdin",
                    side_effect=lambda _workspace, path, _value: added.append(
                        (path, "stdin")
                    ),
                ),
                mock.patch.object(remote_connect, "add_secret_file") as add_file,
                mock.patch.object(remote_connect, "grant_mount"),
            ):
                result = remote_connect.setup_target(args)

        self.assertEqual(result["target"], "demo")
        self.assertEqual(
            added,
            [("remote-connect/demo/KNOWN_HOSTS", "stdin")],
        )
        add_file.assert_not_called()

    def test_setup_reports_scanned_fingerprint_before_writing(self) -> None:
        with tempfile.TemporaryDirectory() as temp_dir:
            key_path = Path(temp_dir) / "key"
            key_path.write_text("dummy", encoding="utf-8")
            args = argparse.Namespace(
                workspace=None,
                target="demo",
                from_ssh="demo-alias",
                host=None,
                username=None,
                port=None,
                private_key=None,
                known_hosts=None,
                accept_host_key=False,
                local_only=True,
                no_associate=True,
                no_verify=True,
                cwd=temp_dir,
                environment="prod",
                project_id=None,
                set_default=False,
                replace=False,
                no_marker=False,
            )
            with (
                mock.patch.object(
                    remote_connect, "select_workspace", return_value="demo"
                ),
                mock.patch.object(remote_connect, "ensure_local_records"),
                mock.patch.object(remote_connect, "metadata_paths", return_value=set()),
                mock.patch.object(
                    remote_connect,
                    "parse_ssh_config",
                    return_value={
                        "HOST": "host.example.test",
                        "USERNAME": "deploy",
                        "PORT": "22",
                        "PRIVATE_KEY": key_path,
                    },
                ),
                mock.patch.object(remote_connect, "known_hosts_for", return_value=None),
                mock.patch.object(
                    remote_connect,
                    "scan_host_keys",
                    return_value="host.example.test ssh-ed25519 dummy\n",
                ),
                mock.patch.object(
                    remote_connect,
                    "host_key_fingerprints",
                    return_value=["SHA256:example (ED25519)"],
                ),
                mock.patch.object(remote_connect, "add_secret_stdin") as add_stdin,
                mock.patch.object(remote_connect, "add_secret_file") as add_file,
            ):
                with self.assertRaisesRegex(
                    remote_connect.RemoteConnectError,
                    r"SHA256:example.*--accept-host-key",
                ):
                    remote_connect.setup_target(args)

        add_stdin.assert_not_called()
        add_file.assert_not_called()

    def test_setup_saves_scanned_key_after_user_approval(self) -> None:
        paths = {
            "remote-connect/demo/HOST",
            "remote-connect/demo/USERNAME",
            "remote-connect/demo/PRIVATE_KEY",
            "remote-connect/demo/PORT",
        }
        with tempfile.TemporaryDirectory() as temp_dir:
            key_path = Path(temp_dir) / "key"
            key_path.write_text("dummy", encoding="utf-8")
            args = argparse.Namespace(
                workspace=None,
                target="demo",
                from_ssh="demo-alias",
                host=None,
                username=None,
                port=None,
                private_key=None,
                known_hosts=None,
                accept_host_key=True,
                local_only=True,
                no_associate=True,
                no_verify=True,
                cwd=temp_dir,
                environment="prod",
                project_id=None,
                set_default=False,
                replace=False,
                no_marker=False,
            )
            added: list[tuple[str, str]] = []
            with (
                mock.patch.object(
                    remote_connect, "select_workspace", return_value="demo"
                ),
                mock.patch.object(remote_connect, "ensure_local_records"),
                mock.patch.object(remote_connect, "metadata_paths", return_value=paths),
                mock.patch.object(
                    remote_connect,
                    "parse_ssh_config",
                    return_value={
                        "HOST": "host.example.test",
                        "USERNAME": "deploy",
                        "PORT": "22",
                        "PRIVATE_KEY": key_path,
                    },
                ),
                mock.patch.object(remote_connect, "known_hosts_for", return_value=None),
                mock.patch.object(
                    remote_connect,
                    "scan_host_keys",
                    return_value="host.example.test ssh-ed25519 dummy\n",
                ),
                mock.patch.object(
                    remote_connect,
                    "host_key_fingerprints",
                    return_value=["SHA256:example (ED25519)"],
                ),
                mock.patch.object(
                    remote_connect,
                    "add_secret_stdin",
                    side_effect=lambda _workspace, path, _value: added.append(
                        (path, "stdin")
                    ),
                ),
                mock.patch.object(remote_connect, "grant_mount"),
            ):
                result = remote_connect.setup_target(args)

        self.assertEqual(result["target"], "demo")
        self.assertEqual(
            added,
            [("remote-connect/demo/KNOWN_HOSTS", "stdin")],
        )

    def test_fresh_setup_from_ssh_alias_imports_private_key(self) -> None:
        with tempfile.TemporaryDirectory() as temp_dir:
            key_path = Path(temp_dir) / "key"
            key_path.write_text("dummy", encoding="utf-8")
            args = argparse.Namespace(
                workspace=None,
                target="demo",
                from_ssh="demo-alias",
                host=None,
                username=None,
                port=None,
                private_key=None,
                known_hosts=None,
                local_only=True,
                no_associate=True,
                no_verify=True,
                cwd=temp_dir,
                environment="prod",
                project_id=None,
                set_default=False,
                replace=False,
                no_marker=False,
            )
            with (
                mock.patch.object(
                    remote_connect, "select_workspace", return_value="demo"
                ),
                mock.patch.object(remote_connect, "ensure_local_records"),
                mock.patch.object(remote_connect, "metadata_paths", return_value=set()),
                mock.patch.object(
                    remote_connect,
                    "parse_ssh_config",
                    return_value={
                        "HOST": "host.example.test",
                        "USERNAME": "deploy",
                        "PORT": "22",
                        "PRIVATE_KEY": key_path,
                    },
                ),
                mock.patch.object(
                    remote_connect,
                    "known_hosts_for",
                    return_value="host.example.test ssh-ed25519 dummy\n",
                ),
                mock.patch.object(remote_connect, "add_secret_stdin"),
                mock.patch.object(remote_connect, "add_secret_file") as add_file,
                mock.patch.object(remote_connect, "grant_mount"),
            ):
                result = remote_connect.setup_target(args)

        self.assertEqual(result["target"], "demo")
        add_file.assert_called_once_with(
            "demo", "remote-connect/demo/PRIVATE_KEY", key_path
        )

    def test_internal_map_update_skips_unchanged_rotation(self) -> None:
        data = {
            "demo": {
                "remotes": ["github.com/example/demo"],
                "default": "prod",
                "environments": {"prod": "demo-host"},
            }
        }
        with tempfile.TemporaryDirectory() as temp_dir:
            (Path(temp_dir) / "MAP").write_text(json.dumps(data), encoding="utf-8")
            args = argparse.Namespace(
                workspace="demo",
                project_id="demo",
                remote="github.com/example/demo",
                environment="prod",
                target="demo-host",
                set_default=False,
                replace=False,
            )
            with (
                mock.patch.dict(os.environ, {"ASIRI_SECRETS_DIR": temp_dir}),
                mock.patch.object(remote_connect, "run") as command_run,
                mock.patch("builtins.print") as output,
            ):
                result = remote_connect.command_internal_update_map(args)

        self.assertEqual(result, 0)
        command_run.assert_not_called()
        output.assert_called_once_with("unchanged")

    def test_default_workspace_is_first(self) -> None:
        output = (
            """WORKSPACE  ALIAS  TYPE\nprimary  -  personal\nteam  work  domain\n"""
        )
        self.assertEqual(
            remote_connect.workspace_rows(output),
            [("primary", None), ("team", "work")],
        )


if __name__ == "__main__":
    unittest.main()
