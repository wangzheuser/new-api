#!/usr/bin/env python3
"""Unit tests for Git-backed Go package discovery."""

import contextlib
import importlib.util
import io
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

SCRIPT = Path(__file__).with_name("go-test-packages.py")
spec = importlib.util.spec_from_file_location("go_test_packages", SCRIPT)
helper = importlib.util.module_from_spec(spec)
spec.loader.exec_module(helper)


class DiscoverTests(unittest.TestCase):
    def test_nul_git_listing_keeps_spaces_and_untracked_files(self):
        with tempfile.TemporaryDirectory() as temporary:
            repo = Path(temporary)
            def git(*arguments):
                import subprocess
                return subprocess.run(["git", *arguments], cwd=repo, check=True,
                                      stdout=subprocess.PIPE, stderr=subprocess.PIPE)

            git("init", "--quiet")
            git("config", "user.email", "test@example.invalid")
            git("config", "user.name", "Package Discovery Test")
            (repo / "go.mod").write_text("module fixture\n\ngo 1.26\n", encoding="utf-8")
            (repo / "pkg with spaces").mkdir()
            (repo / "pkg with spaces" / "test.go").write_text("package fixture\n", encoding="utf-8")
            (repo / ".gitignore").write_text("ignored/\n", encoding="utf-8")
            git("add", "go.mod", ".gitignore", "pkg with spaces/test.go")
            git("commit", "--quiet", "-m", "fixture")
            (repo / "new package").mkdir()
            (repo / "new package" / "new.go").write_text("package fixture\n", encoding="utf-8")
            (repo / "ignored").mkdir()
            (repo / "ignored" / "ignored.go").write_text("package fixture\n", encoding="utf-8")

            files, revision = helper.git_files(repo)
            self.assertIsNone(revision)
            self.assertIn("pkg with spaces/test.go", files)
            self.assertIn("new package/new.go", files)
            self.assertNotIn("ignored/ignored.go", files)

            committed_files, revision = helper.git_files(repo, "HEAD")
            self.assertTrue(revision)
            self.assertIn("pkg with spaces/test.go", committed_files)
            self.assertNotIn("new package/new.go", committed_files)

    def test_module_boundaries_generated_paths_and_main_switch(self):
        files = [
            "main.go",
            "common/feature.go",
            "artifacts/verification/check.go",
            "web/default/node_modules/sample/example.go",
            "web/classic/_node_modules/sample/example.go",
            "web/default/dist/generated.go",
            ".local-tests/build-temp/snapshot.go",
            "relaykit/go.mod",
            "relaykit/dto/types.go",
            "tokenkit/go.mod",
            "tokenkit/token.go",
            "vendor/example/vendor.go",
        ]

        ordinary, skipped = helper.discover(files)
        self.assertEqual(ordinary["root"], ["./artifacts/verification", "./common"])
        self.assertEqual(ordinary["relaykit"], ["./dto"])
        self.assertEqual(ordinary["tokenkit"], ["."])
        self.assertEqual(skipped, [])

        release, _ = helper.discover(files, include_main=True)
        self.assertIn(".", release["root"])
        self.assertEqual(release["root"].count("."), 1)

    def test_unknown_nested_module_is_reported_not_mixed_into_root(self):
        files = ["go.mod", "common/a.go", "tools/go.mod", "tools/cmd/tool/main.go"]
        directories, skipped = helper.discover(files)
        self.assertEqual(directories["root"], ["./common"])
        self.assertIn("tools", skipped)

    def test_daily_deleted_files_and_manifests_do_not_change_commit_selection(self):
        with tempfile.TemporaryDirectory() as temporary:
            repo = Path(temporary)
            for name, contents in {
                "go.mod": "module fixture\n\ngo 1.26\n",
                "removed/old.go": "package removed\n",
                "tools/go.mod": "module fixture/tools\n\ngo 1.26\n",
                "tools/kept.go": "package tools\n",
            }.items():
                path = repo / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(contents, encoding="utf-8")
            for arguments in (
                ["init", "--quiet"], ["add", "."],
                ["-c", "user.email=test@example.invalid", "-c", "user.name=Package Discovery Test",
                 "commit", "--quiet", "-m", "fixture"],
            ):
                subprocess.run(["git", *arguments], cwd=repo, check=True,
                               stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            (repo / "removed/old.go").unlink()
            (repo / "tools/go.mod").unlink()

            daily, _ = helper.git_files(repo)
            self.assertNotIn("removed/old.go", daily)
            self.assertNotIn("tools/go.mod", daily)
            directories, skipped = helper.discover(daily)
            self.assertEqual(directories["root"], ["./tools"])
            self.assertEqual(skipped, [])

            committed, revision = helper.git_files(repo, "HEAD")
            self.assertTrue(revision)
            self.assertIn("removed/old.go", committed)
            self.assertIn("tools/go.mod", committed)
            directories, skipped = helper.discover(committed)
            self.assertEqual(directories["root"], ["./removed"])
            self.assertEqual(skipped, ["tools"])

    def test_go_pattern_excludes_fixture_directories_and_ignored_source_names(self):
        directories, skipped = helper.discover([
            "go.mod", "pkg/source.go", "testdata/broken/main.go",
            "pkg/testdata/broken.go", "pkg/.fixture/broken.go",
            "pkg/_fixture/broken.go", ".hidden/broken.go", "_hidden/broken.go",
            "pkg/vendor/sample/broken.go", "ignored/.sample.go", "ignored/_sample.go",
            "pkg/_fixture/go.mod", "relaykit/testdata/broken.go",
        ])
        self.assertEqual(directories, {"root": ["./pkg"], "relaykit": [], "tokenkit": []})
        self.assertEqual(skipped, [])

    def test_json_resolution_skips_only_inactive_packages_and_keeps_test_only(self):
        records = [
            {"ImportPath": "fixture/pkg", "GoFiles": ["source.go"]},
            {"ImportPath": "fixture/tagonly", "IgnoredGoFiles": ["integration.go"],
             "Error": {"Err": "build constraints exclude all Go files in /fixture/tagonly"}},
            {"ImportPath": "fixture/testonly", "TestGoFiles": ["source_test.go"]},
        ]
        output = "\n".join(json.dumps(record, indent=2) for record in records).encode()
        env = {"GOWORK": "off"}
        with patch.object(helper, "checked_output", return_value=output) as command:
            packages = helper.resolve_packages(
                "go", Path("fixture"), ["./pkg", "./tagonly", "./testonly"],
                ["-tags", "integration"], env,
            )
        self.assertEqual(packages, ["fixture/pkg", "fixture/testonly"])
        self.assertEqual(command.call_args.args, (
            ["go", "list", "-tags", "integration", "-e", "-json", "./pkg", "./tagonly", "./testonly"],
            Path("fixture"), env,
        ))

    def test_json_resolution_preserves_source_and_dependency_errors(self):
        constraint = {"Err": "build constraints exclude all Go files in /fixture/pkg"}
        for record in (
            {"ImportPath": "fixture/pkg", "Error": {"Err": "expected 'package', found invalid"}},
            {"ImportPath": "fixture/pkg", "DepsErrors": [{"Err": "missing dependency"}]},
            {"ImportPath": "fixture/pkg", "Error": constraint, "GoFiles": ["active.go"]},
            {"ImportPath": "fixture/pkg", "Error": constraint,
             "DepsErrors": [{"Err": "missing dependency"}]},
        ):
            with self.subTest(record=record), patch.object(
                helper, "checked_output", return_value=json.dumps(record).encode(),
            ):
                with self.assertRaises(helper.CommandError) as failure:
                    helper.resolve_packages("go", Path("fixture"), ["./pkg"], [], {})
                self.assertNotEqual(failure.exception.code, 0)

    def test_run_uses_filtered_packages_and_returns_test_exit_code(self):
        files = ["go.mod", "pkg/source.go", "tagonly/source.go"]
        record = {"ImportPath": "fixture/pkg", "GoFiles": ["source.go"]}
        with (
            patch.object(helper, "git_files", return_value=(files, None)),
            patch.object(helper, "checked_output", return_value=json.dumps(record).encode()),
            patch.object(helper.subprocess, "run", return_value=subprocess.CompletedProcess([], 9)) as command,
            contextlib.redirect_stderr(io.StringIO()),
        ):
            result = helper.main([
                "run", "--repo", str(SCRIPT.parent.parent), "--parallel", "2",
                "--test-parallel", "2", "--", "-count=1", "-tags=integration",
            ])
        self.assertEqual(result, 9)
        self.assertEqual(command.call_args.args[0], [
            "go", "test", "-p", "2", "-parallel", "2", "-count=1",
            "-tags=integration", "fixture/pkg",
        ])
        self.assertEqual(command.call_args.kwargs["env"]["GOWORK"], "off")

    def test_inactive_or_invalid_packages_never_fall_back_to_plain_go_test(self):
        for record, expected_code in (
            ({"ImportPath": "fixture/pkg", "Error": {
                "Err": "build constraints exclude all Go files in /fixture/pkg"}}, 0),
            ({"ImportPath": "fixture/pkg", "Error": {"Err": "invalid source"}}, 1),
            ({"ImportPath": "fixture/pkg", "DepsErrors": [{"Err": "missing dependency"}]}, 1),
        ):
            with (
                self.subTest(record=record),
                patch.object(helper, "git_files", return_value=(["go.mod", "pkg/source.go"], None)),
                patch.object(helper, "checked_output", return_value=json.dumps(record).encode()),
                patch.object(helper.subprocess, "run") as command,
                contextlib.redirect_stderr(io.StringIO()),
            ):
                self.assertEqual(helper.main(["run"]), expected_code)
                command.assert_not_called()

    def test_go_list_command_exit_code_is_preserved(self):
        with (
            patch.object(helper, "git_files", return_value=(["go.mod", "pkg/source.go"], None)),
            patch.object(helper, "checked_output", side_effect=helper.CommandError(7, "list failed")),
            patch.object(helper.subprocess, "run") as command,
            contextlib.redirect_stderr(io.StringIO()),
        ):
            self.assertEqual(helper.main(["run"]), 7)
            command.assert_not_called()

    def test_all_modules_use_independent_working_directories_and_gowork_off(self):
        files = ["go.mod", "pkg/source.go", "relaykit/go.mod", "relaykit/source.go",
                 "tokenkit/go.mod", "tokenkit/source.go"]
        records = [
            {"ImportPath": "fixture/pkg", "GoFiles": ["source.go"]},
            {"ImportPath": "fixture/relaykit", "GoFiles": ["source.go"]},
            {"ImportPath": "fixture/tokenkit", "GoFiles": ["source.go"]},
        ]
        with (
            patch.object(helper, "git_files", return_value=(files, None)),
            patch.object(helper, "checked_output", side_effect=[json.dumps(record).encode() for record in records]) as listing,
            patch.object(helper.subprocess, "run", return_value=subprocess.CompletedProcess([], 0)) as testing,
            contextlib.redirect_stderr(io.StringIO()),
        ):
            self.assertEqual(helper.main(["run", "--module", "all"]), 0)
        root = SCRIPT.parent.parent.resolve()
        self.assertEqual([call.args[1] for call in listing.call_args_list],
                         [root, root / "relaykit", root / "tokenkit"])
        self.assertEqual([call.kwargs["cwd"] for call in testing.call_args_list],
                         [root, root / "relaykit", root / "tokenkit"])
        for call in listing.call_args_list:
            self.assertEqual(call.args[2]["GOWORK"], "off")
        for call in testing.call_args_list:
            self.assertEqual(call.kwargs["env"]["GOWORK"], "off")

    def test_test_flags_are_separated_from_go_list_flags(self):
        self.assertEqual(
            helper.list_flags(["-count=1", "-timeout", "90s", "-tags=integration", "./common"]),
            ["-tags=integration"],
        )
        with self.assertRaises(ValueError):
            helper.list_flags(["-C", "other"])


if __name__ == "__main__":
    unittest.main()
