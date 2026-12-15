"""Offline prior-role contracts. No Git, child process, build or persisted receipt."""
from copy import deepcopy
import json
from pathlib import Path
import runpy
import unittest
from unittest.mock import patch

prior = runpy.run_path(str(Path(__file__).with_name("prior.py")))
native = prior["N"]
ROOT = Path(r"X:\prior")
HASH = "a" * 64


class PriorRoles(unittest.TestCase):
    def test_native_profile_and_two_cli_profiles(self):
        freeze = {"source": prior["HEAD"], "source_root": r"Y:\checkout",
                  "publisher_snapshot": {"path": r"X:\source.json"}}
        request = {"tools": {name: {"path": name + ".exe"} for name in ("go", "git", "pwsh", "python")},
                   "source_context": {}, "export": r"X:\export", "release_version": "0.4.66",
                   "release_build_date": "2026-12-01T00:00:00Z", "releases": r"X:\releases"}
        expected = {"native": ["-CurrentStateIsolatedTestProduct"],
                    "default": ["-CanonicalEntryCommandTestProduct"],
                    "tagged": ["-CanonicalEntryCommandTestProduct", "-CurrentStateIsolatedTestProduct"]}
        pins = {str(ROOT / name): HASH for name in prior["P"]["NATIVE"].values()}
        with patch.dict(native["config"].__globals__, read=lambda _: json.dumps(freeze)):
            for role, flags in expected.items():
                steps = prior["steps"](request, role, ROOT / role, freeze["source_root"])
                cfg = native["config"](request, ROOT, "build-" + role, steps, {}, pins)
                self.assertEqual([s["name"] for s in cfg["steps"]], [
                    "source-before", "verify-source", "build-" + role, "build-information", "source-after"])
                self.assertEqual([s["timeout"] for s in steps], [90, 900, 900, 60, 90])
                self.assertEqual(steps[0]["argv"], steps[-1]["argv"])
                self.assertEqual(steps[0]["argv"][-2:], [prior["HEAD"], prior["TREE"]])
                self.assertEqual(steps[1]["argv"][-3], freeze["publisher_snapshot"]["path"])
                argv = steps[2]["argv"]
                self.assertEqual(argv[argv.index("-SourceSnapshotPath") + 1], freeze["publisher_snapshot"]["path"])
                self.assertEqual(argv[argv.index("-CurrentWindowsPackage"):],
                                 ["-CurrentWindowsPackage", "-RuntimeArchiveDirectory", request["releases"], *flags])
                with self.assertRaises(ValueError):
                    native["config"](request, ROOT, cfg["run"], [{**steps[0], "files": {}}], {}, pins)

    def test_native_command_options_are_role_specific(self):
        freeze = {"source": prior["HEAD"], "source_root": r"Y:\checkout"}
        pins = {str(ROOT / name): HASH for name in prior["P"]["NATIVE"].values()}
        request = {"source_context": {}, "tools": {}}
        step = dict(name="information-tagged", argv=["go", "version", "-m", "x"], timeout=60,
                    expected_exit=0, stdout_contains=["mcp-local-hub/internal/cli.test"])
        config = native["config"]
        with patch.dict(config.__globals__, read=lambda _: json.dumps(freeze)):
            config(request, ROOT, "build-command", [step], {}, pins)
            for role, override in (("build-native", {}), ("build-command", {"expected_exit": False}),
                                   ("build-command", {"expected_exit": 1}), ("build-command", {"stdout_contains": []}),
                                   ("build-command", {"name": "validate-default"})):
                with self.subTest(role=role, override=override), self.assertRaises(ValueError):
                    config(request, ROOT, role, [{**step, **override}], {}, pins)

    def test_native_proxy_cannot_redirect_observed_files(self):
        proxy = ROOT / "seed with spaces"
        modules = {"original_file_proxy": proxy.as_uri(),
                   "original_file_sumdb": "sum.golang.org " + (proxy / "sumdb/sum.golang.org").as_uri(),
                   "build_tools": [{"path": name, "version": version} for name, version in native["BUILD_TOOLS"]],
                   "files": {}}
        for name, version in native["BUILD_TOOLS"]:
            for ext in (".info", ".mod", ".zip"):
                relative = f"{name}/@v/{version}{ext}"
                modules["files"][relative] = {"path": str(proxy / relative)}
        files = [proxy / name for name in modules["files"]]
        root = native["proxy_root"]
        with patch.dict(root.__globals__, check=lambda _: None), patch.object(Path, "rglob", return_value=files), \
             patch.object(Path, "is_dir", return_value=False):
            self.assertEqual(root(modules), proxy)
            for field, value in (("original_file_proxy", ROOT.as_uri()), ("original_file_sumdb", "off"),
                                 ("build_tools", [])):
                with self.subTest(field=field), self.assertRaises(ValueError):
                    root({**modules, field: value})
            modules["files"][relative]["path"] = str(ROOT / relative)
            with self.assertRaises(ValueError):
                root(modules)

    def test_package_and_tags_distinguish_all_three_roles(self):
        image = ROOT / "mcphub.exe"
        header = str(image) + ": go1.27.5\n\tpath\tmcp-local-hub/internal/cli.test\n"
        text = header + "".join("\tbuild\t" + value + "\n" for value in (
            "-buildmode=exe", "-compiler=gc", "-trimpath=true", "GOOS=windows",
            "GOARCH=amd64", "GOAMD64=v1", "CGO_ENABLED=0"))
        prior["build_information"](text, image, "default")
        with self.assertRaises(ValueError):
            prior["build_information"](text, image, "tagged")
        text += "\tbuild\t-tags=test_state_path_env\n"
        prior["build_information"](text, image, "tagged")
        with self.assertRaises(ValueError):
            prior["build_information"](text, image, "native")
        prior["build_information"](text.replace("internal/cli.test", "cmd/mcphub"), image, "native")

    def test_actual_closed_bundle_reader_rejects_an_incomplete_descriptor(self):
        check = prior["bundle_reader"]({"root": str(ROOT), "request": {"sha256": HASH}})
        with self.assertRaisesRegex(RuntimeError, "exact command bundle operands"):
            check({}, {})

    def test_failed_outer_cannot_open_command_data(self):
        observed = []

        def read(pair):
            observed.append(Path(pair["path"]).name)
            return b'{"controller_exit_code":1}'

        with patch.dict(native["receive_run"].__globals__, read=read):
            with self.assertRaises(ValueError):
                native["receive_run"](ROOT, {"run": "build-native"}, HASH, HASH, {})
        self.assertEqual(observed, ["root-receiving.json"])


class OriginalClosure(unittest.TestCase):
    def test_original_command_deadline_native_join_and_stream_bindings(self):
        step = {"name": "head", "argv": ["git", "rev-parse", "HEAD"], "timeout": 30}
        cfg = {"tools": {"git": {"path": "git.exe"}}, "source": "source"}
        job = {"path": str(ROOT / "windows_job.py"), "sha256": HASH}
        native_state = dict(direct_exit_code=0, direct_reaped=True, active_zero=True,
                            job_terminated=False, handles_closed=True, issues=[])
        complete = dict(worker_complete=True, eof=True, pipe_close_returned=True, capture_close_returned=True)
        streams = {side: dict(complete, acquired=True, worker_started=True, bytes_seen=1, bytes_stored=1,
                             error=None, limit_bytes=None, limit_exceeded=False) for side in ("stdout", "stderr")}
        proof = dict(schema="ordinary-original-native-io-completion-v1", lifecycle_state="CLOSED",
                     native=native_state, io=streams, stdin_mode="null", original_owner_retained=True,
                     original_readers_joined=True)
        joins = [dict(name="head-" + side, joined=True, alive_after=False, join_error_count=0,
                      stream_after=complete) for side in streams]
        row = dict(argv=["git.exe", "rev-parse", "HEAD"], cwd="source", work_seconds=30, cleanup_seconds=10,
                   native_owner=job, quiescence_state="complete", original_pid=1, exit_code=0,
                   native=native_state, io=streams, completion_receiving=proof, worker_join_observations=joins,
                   captures_measured=True, command_success=True, before_resume_entered=True,
                   before_resume_returned=True, original_owner_retained=True, original_readers_retained=True,
                   original_readers_joined=True, before_resume_deadline_exceeded=False, timed_out=False,
                   work_deadline_exceeded=False, cleanup_deadline_exceeded=False, stdin_mode="null",
                   stdout=str(ROOT / "head.stdout.txt"), stderr=str(ROOT / "head.stderr.txt"))
        check = native["closed_command"]
        check(row, step, ROOT, cfg, job)
        for path, value in [
                (("native", "active_zero"), False), (("native", "job_terminated"), True),
                (("native", "handles_closed"), False), (("original_pid",), 0), (("exit_code",), False),
                (("argv", 0), "other.exe"), (("stdout",), "wrong"), (("cleanup_deadline_exceeded",), True),
                (("worker_join_observations", 0, "joined"), False),
                (("io", "stdout", "pipe_close_returned"), False), (("io", "stderr", "bytes_seen"), 2)]:
            case = deepcopy(row)
            current = case
            for key in path[:-1]:
                current = current[key]
            current[path[-1]] = value
            with self.subTest(path=path), self.assertRaises(ValueError):
                check(case, step, ROOT, cfg, job)


if __name__ == "__main__":
    unittest.main(verbosity=2)
