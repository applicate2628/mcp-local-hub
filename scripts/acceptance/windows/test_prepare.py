"""Offline checks of the actual template contracts. No process, test binary or receipt is created."""
import ast
import json
from pathlib import Path
import re
import runpy
import unittest

HERE = Path(__file__).absolute().parent
P = runpy.run_path(str(HERE / "prepare.py"))
R = runpy.run_path(str(HERE / "runtime.py"))
PRODUCER = runpy.run_path(str(HERE / "producer.py"))
H = "a" * 64


def runtime_fixture():
    cfg = {"run_name": "fresh-case", "task_root": r"X:\accept", "runs_root": r"X:\accept\runs",
           "source_dir": r"Y:\checkout", "short_temp_parent": r"X:\short", "source_commit": "a" * 40,
           "source_tree": "b" * 40}
    values = {"GOTMPDIR_REPR": str(Path(cfg["short_temp_parent"]) / "d"),
              "TASK_PATH_REPR": cfg["task_root"], "RUNS_PATH_REPR": cfg["runs_root"],
              "SOURCE_REPR": cfg["source_dir"], "RUN_NAME_REPR": cfg["run_name"],
              "ROLE_TARGETS_REPR": P["roles"]["role_targets"](), "SESSION_REPR": 1,
              "SOURCE_COMMIT": cfg["source_commit"], "SOURCE_TREE": cfg["source_tree"],
              "SOURCE_FILE_COUNT": 3, "HOST_REPR": "TEST", "USER_DIGEST_REPR": H,
              "ARTIFACTS_PATH_REPR": r"Y:\checkout\.scratch", "BOUND_REPR": r"X:\accept\inputs\full",
              "INPUTS_PATH_REPR": r"X:\accept\inputs\full\runtime-prepared-v1",
              "GUARD_PATH_REPR": r"X:\accept\inputs\producer\guard-custody.py", "GUARD_SHA_REPR": H,
              "PYTHON_PATH_REPR": r"Y:\python\python.exe", "PYTHON_SHA": H,
              "PARENT_PATH_REPR": r"X:\accept\fresh-case-parent.json", "OUTER_PATH_REPR": r"X:\accept\outer.json"}
    return cfg, values


def terminal_functions(script):
    tree = ast.parse(script)
    names = {"flags_are_literal", "contained_job_binding", "validate_contained_job_terminal",
             "validate_contained_job_outcome"}
    nodes = [node for node in tree.body
             if (isinstance(node, ast.FunctionDef) and node.name in names) or
             (isinstance(node, ast.Assign) and any(isinstance(x, ast.Name) and x.id == "CONTAINED_JOB_REFUSAL_EXIT"
                                                    for x in node.targets))]
    namespace = {"Path": Path, "re": re}
    exec(compile(ast.Module(body=nodes, type_ignores=[]), "terminal-contract", "exec"), namespace)
    return namespace


class BindingTests(unittest.TestCase):
    fixture = staticmethod(runtime_fixture)

    def test_all_runtime_files_and_review_binding(self):
        cfg, values = self.fixture()
        files = R["render_runtime"](cfg, values)
        self.assertNotIn(Path("launch_full_final_original.ps1"), files)
        candidate = files[R["RUNTIME"] / "runtime-manifest.candidate.json"]
        self.assertFalse(json.loads(candidate)["reviewed"])
        with self.assertRaises(ValueError):
            R["render_runtime"](cfg, values, H)
        rendered = R["render_runtime"](cfg, values, P["sha"](candidate))
        manifest = json.loads(rendered[R["RUNTIME"] / "runtime-manifest.json"])
        self.assertEqual(len(manifest["files"]), 7)
        for name, expected in manifest["files"].items():
            self.assertEqual(P["sha"](rendered[R["RUNTIME"] / name]), expected)
        for name, data in rendered.items():
            self.assertNotIn(b"@@", data, name)
        for name in ("core_successor.py", "adapter_successor.py", "driver_successor.py", "launch_successor.py"):
            self.assertIn(repr(values["GOTMPDIR_REPR"]).encode(), rendered[R["RUNTIME"] / name])

    def test_different_runtime_roots_rejected(self):
        cfg, values = self.fixture()
        P["check_config"](cfg, values)
        for key in ("source_dir", "task_root", "runs_root", "short_temp_parent"):
            with self.subTest(key=key), self.assertRaises(ValueError):
                P["check_config"]({**cfg, key: cfg[key] + "-stale"}, values)

    def test_controller_receivers_bound_before_inventory_and_suite(self):
        _, values = self.fixture()
        script = P["render"]("adapter_successor.py", {**values, "PART_PATH_REPR": "p", "PART_SHA_REPR": H})
        tree = ast.parse(script)
        calls = [n for n in ast.walk(tree) if isinstance(n, ast.Call)
                 and isinstance(n.func, ast.Name) and n.func.id == "raw_command"]
        self.assertEqual(len(calls), 2)
        self.assertEqual({next(k.value.id for k in c.keywords if k.arg == "physical_receiver") for c in calls},
                         {"inv_receiver", "failed_receiver"})

    def test_only_exact_prechild_refusal_is_physically_classified_as_failure(self):
        cfg, values = self.fixture()
        initial = R["render_runtime"](cfg, values)
        candidate = initial[R["RUNTIME"] / "runtime-manifest.candidate.json"]
        files = R["render_runtime"](cfg, values, P["sha"](candidate))
        for path in (Path("receive_full_final_closed.py"), R["RUNTIME"] / "adapter_successor.py"):
            module = terminal_functions(files[path])
            check = module["validate_contained_job_terminal"]
            outcome = module["validate_contained_job_outcome"]
            for kind, inventory in (("contained", True), ("contained", False), ("job", False)):
                args = ["-test.list=."] if inventory else ["-test.paniconexit0", "-test.v=test2json",
                                                            "-test.count=1", "-test.timeout=5m0s"]
                binding = module["contained_job_binding"](kind, "test.exe", H, "source", "run", args,
                                                          "controller.exe", "b" * 64, "c" * 32, inventory)
                refusal = {"schema": kind + "-prechild-refusal-v1", "binding": binding,
                           "failure": "image rejected", "child_stage_entered": False}
                with self.subTest(path=path, kind=kind, inventory=inventory):
                    terminal = check(kind, refusal, binding, 73)
                    self.assertEqual(terminal, "prechild-refusal")
                    for bad, code in ((refusal, 0), (refusal, 1), ({}, 73),
                                      ({**refusal, "child_stage_entered": True}, 73),
                                      ({**refusal, "failure": ""}, 73),
                                      ({**refusal, "binding": {**binding, "request_nonce": "d" * 32}}, 73)):
                        with self.assertRaises(RuntimeError):
                            check(kind, bad, binding, code)
                    row, record = {}, {"prechild_refusal": True}
                    receipt = {"status": "FAIL", "adapter_exit_code": 1, "commands": [row]}
                    outcome(terminal, record, receipt, row, inventory)
                    for change in ({"status": "PASS"}, {"coverage": ["test"]}, {"raw_replay": {}}):
                        with self.assertRaises(RuntimeError):
                            outcome(terminal, record, {**receipt, **change}, row, inventory)


class SharedTests(unittest.TestCase):
    def test_go_exec_quoting_and_source_recovery(self):
        check = runpy.run_path(str(HERE / "preflight.py"))["check_operands"]
        cfg, values = runtime_fixture()
        cfg.update(trash_root=r"Y:\trash", tools={"python": {"path": r"X:\python\python.exe"}})
        check(cfg, values)
        for change in ({"trash_root": r"X:\trash"}, {"trash_root": r"Y:\checkout\trash"},
                       {"trash_root": "relative"}, {"runs_root": r"X:\run with spaces"},
                       {"tools": {"python": {"path": r"X:\Program Files\python.exe"}}}):
            with self.assertRaises(RuntimeError):
                check({**cfg, **change}, values)
        with self.assertRaises(RuntimeError):
            check(cfg, {**values, "INPUTS_PATH_REPR": "X:/operator's/inputs"})

    def test_incomplete_grant_is_not_an_authorization(self):
        check = runpy.run_path(str(HERE / "preflight.py"))["receive_grants"]
        cfg, values = runtime_fixture()
        values["PRODUCER_REPR"] = "X:/accept/producer-output"
        # An empty request cannot reach either copy or launch.
        with self.assertRaises(KeyError):
            check(cfg, values, {}, {}, H)

    def test_twelve_command_producer_uses_the_selected_tools_and_disjoint_build_scope(self):
        bound, out = Path("inputs/producer/bound-v1"), Path("workspace/producer-output")
        tools = {k: {"path": k + ".exe", "sha256": H} for k in ("python", "go", "powershell")}
        builds = [{"name": "build-" + k, "cwd": "checkout", "argv": ["go.exe", "build", target]}
                  for k, target in P["roles"]["role_targets"]().items()]
        plan = {"source_dir": "checkout", "task_root": "workspace", "build_commands": builds}
        pair = {"path": "binding.json", "sha256": H}
        steps = PRODUCER["commands"](tools, plan, bound, out, pair, pair)
        self.assertEqual(len(steps), 12)
        self.assertEqual(steps[1]["argv"][2], str(out / "source"))
        self.assertEqual(steps[8]["name"], "check-foreground-framed-parser")
        self.assertEqual(steps[9]["argv"][-1], "marked")
        self.assertEqual(steps[10]["argv"][-1], "native")
        self.assertEqual(steps[11]["name"], "receive-compiled-inputs-data")
        with self.assertRaises(ValueError):
            PRODUCER["commands"]({**tools, "go": {"path": "other.exe", "sha256": H}}, plan, bound, out, pair, pair)

    def test_profile_is_selected_explicitly(self):
        _, values = runtime_fixture()
        with self.assertRaises(ValueError):
            P["render"]("private_run_scope.py", {**values, "PROFILE": "other"})
        name = "build_final_products.ps1"
        script = P["render"](name, values)
        self.assertIn(b"0.4.66", script)
        registry = b'{"schemaVersion":3}'
        version = PRODUCER["schema3_release"]
        for release in ("0.4.65", "0.4.66"):
            builder = f'$version = "{release}"\r\n    $version = $ReleaseVersion'.encode()
            selected = version(builder, registry)
            script = P["render"](name, {**values, "PROFILE": "b", "RELEASE_VERSION": selected})
            self.assertIn(f"release_version -cne '{release}'".encode(), script)
        for bad in (b"", builder + b'\n$version = "0.4.65"', b'$version = "0.4.67"'):
            with self.assertRaises(ValueError):
                version(bad, registry)
        with self.assertRaises(ValueError):
            version(builder, b'{"schemaVersion":4}')


class ProfileBTests(BindingTests):
    @staticmethod
    def fixture():
        cfg, values = runtime_fixture()
        values["PROFILE"] = "b"
        return cfg, values

class NativeFiveTests(unittest.TestCase):
    def test_both_cli_streams_require_exactly_five_roots_and_twenty_two_children(self):
        _, values = runtime_fixture()
        data = P["render"]("receive_full_final_closed.py", {**values, "MANIFEST_SHA": H, "CONFIG_SHA_REPR": H})
        receiver = {"__name__": "closed_receiver"}
        exec(compile(data, "receive_full_final_closed.py", "exec"), receiver)
        cli, cases = receiver["CLI"], receiver["NATIVE_FIVE"]
        names = [name for root, children in cases.items() for name in (root, *(root + "/" + c for c in children))]
        self.assertEqual((len(cases), len(set(names))), (5, 27))
        target = "TestCurrentQualifiedEntryRejectsMixedInput/absent-native-entry"
        check = receiver["native_five"]

        def ledger(selected, outcome="pass"):
            rows = []
            for name in selected:
                for action in ("run", outcome if name == target else "pass"):
                    rows.append({"Package": cli, "Test": name, "Action": action})
            rows.append({"Package": cli, "Action": "pass"})
            return receiver["event_ledger"]("literal-default", {cli: list(cases)}, rows, 0)

        good = ledger(names)
        self.assertTrue(check(good, good)["passed"])
        skipped = ledger(names, "skip")
        self.assertTrue(skipped["passed"])
        for bad in (skipped, ledger([n for n in names if n != target]), ledger(names + [target]),
                    ledger(names + [target + "/extra"])):
            self.assertFalse(check(bad, good)["passed"])
            self.assertFalse(check(good, bad)["passed"])
            self.assertFalse(check(bad, bad)["passed"])
        self.assertFalse(check(None, good)["passed"])


class CurrentCompilerTests(unittest.TestCase):
    def test_current_compiler_plans(self):
        from unittest.mock import patch
        current = runpy.run_path(str(HERE / "current.py"))
        native = current["N"]
        request = {"tools": {"pwsh": {"path": "pwsh.exe"}}, "release_version": "0.4.66",
                   "release_build_date": "2026-01-01T00:00:00Z", "export": "source-export",
                   "releases": "release-inputs", "source_context": {}}
        context = {"source_root": "test-checkout", "source": "a" * 40, "publisher_snapshot": {"path": "publisher.json"}}
        with patch.dict(native["validate_argv"].__globals__, read=lambda unused: json.dumps(context)):
            steps = current["steps"](request, Path("native"))
            self.assertEqual([len(rows) + 1 for rows in steps.values()], [8, 6])
            command, state = steps["build-command"], steps["build-native"]
            self.assertEqual(command[1]["argv"][-1], "-CanonicalEntryCommandTestProduct")
            self.assertEqual(command[4]["argv"][-2:],
                             ["-CanonicalEntryCommandTestProduct", "-CurrentStateIsolatedTestProduct"])
            self.assertEqual(state[1]["argv"][-1], "-CurrentStateIsolatedTestProduct")
            self.assertNotIn("-CanonicalEntryCommandTestProduct", state[1]["argv"])
            self.assertTrue(all(row["expected_exit"] == 0 for row in command))
            for item in (command[2], command[5]):
                self.assertEqual(item["stdout_contains"], ["mcp-local-hub/internal/cli.test"])
            for name, rows in steps.items():
                pins = {str(Path("native") / f): H for f in P["NATIVE"].values()}
                cfg = native["config"](request, Path("native"), name, rows, {}, pins)
                self.assertEqual(cfg["steps"], rows)

    def test_missing_builder_dependencies_rejected(self):
        module = runpy.run_path(str(HERE / "module_inputs.py"))
        with self.assertRaises(ValueError):
            module["modules"]("", None, Path("proxy"))
        self.assertEqual(module["BUILD_TOOLS"], {("github.com/josephspurrier/goversioninfo", "v1.5.0"),
                                                ("github.com/akavel/rsrc", "v0.10.2")})


if __name__ == "__main__":
    unittest.main()
