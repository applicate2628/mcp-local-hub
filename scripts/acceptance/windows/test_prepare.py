"""Offline checks of the actual template contracts. No process, test binary or receipt is created."""
import ast
import json
from pathlib import Path
import re
import runpy
import tempfile
import unittest
from types import SimpleNamespace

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


class CurrentQualifierTests(unittest.TestCase):
    def test_current_bundle_has_one_authoritative_admission(self):
        _, values = runtime_fixture()
        script = P["render"]("adapter_successor.py",
                            {**values, "PART_PATH_REPR": "p", "PART_SHA_REPR": H})
        tree = ast.parse(script)
        load = next(n for n in tree.body
                    if isinstance(n, ast.FunctionDef) and n.name == "load_owner_runtime")
        owner = next(n for n in load.body
                     if isinstance(n, ast.ClassDef) and n.name == "RootInvocation")
        qualify = next(n for n in tree.body
                       if isinstance(n, ast.FunctionDef) and n.name == "qualify")
        budgets = next(n for n in tree.body if isinstance(n, ast.Assign)
                       and isinstance(n.targets[0], ast.Tuple)
                       and [v.id for v in n.targets[0].elts]
                       == ["PREP_SECONDS", "OWNER_SECONDS", "TOTAL_SECONDS"])

        # Only the native command is replaced. The actual qualifier, validator
        # allowance and total-deadline clamp are the rendered production code.
        for refused in (False, True):
            with self.subTest(validator_refuses=refused), tempfile.TemporaryDirectory() as temporary:
                root = Path(temporary)
                actual, case, source = (root / name for name in ("actual", "case", "source"))
                for directory in (actual, case, source):
                    directory.mkdir()
                digest = lambda path: P["sha"](Path(path).read_bytes())

                def put(path, data):
                    path.parent.mkdir(parents=True, exist_ok=True)
                    path.write_bytes(data)
                    return path

                def new_json(path, value):
                    with path.open("xb") as stream:
                        stream.write((json.dumps(value, sort_keys=True) + "\n").encode("utf-8"))

                def pin(path):
                    return {"path": str(path), "sha256": digest(path)}

                def checked(pair):
                    path = Path(pair["path"])
                    self.assertEqual(digest(path), pair["sha256"])
                    return path

                def copy(source_path, destination):
                    put(destination, Path(source_path).read_bytes())
                    return digest(destination)

                def file_tree(path):
                    return {p.relative_to(path).as_posix(): {"sha256": digest(p)}
                            for p in path.rglob("*") if p.is_file()}

                launcher = put(actual / "mcphub.exe", b"original canonical launcher")
                old_product = put(actual / "mcphub-product/mcphub.exe", b"original Product")
                payload = put(actual / "mcphub-product/runtime-payload.json", b"original runtime index")
                put(actual / "mcphub-product/runtime/python.txt", b"original runtime file")
                incoming = put(root / "incoming.test.exe", b"original incoming Go test image")
                snapshot = root / "source-snapshot.json"
                new_json(snapshot, {"source": "same immutable source"})
                plan = {"version": "0.4.66", "commit": "a" * 40,
                        "buildDate": "2026-12-14T00:00:00Z"}
                epoch = "e" * 64
                identity = {"schema": "windows-product-identity-v2", "role": "product",
                            "filename": "mcphub.exe", "subsystem": 2, "machine": 0x8664,
                            "version": plan["version"], "commit": plan["commit"],
                            "build_date": plan["buildDate"], "sha256": digest(old_product),
                            "source_epoch": epoch, "launcher_sha256": digest(launcher),
                            "runtime_payload_path": "runtime-payload.json",
                            "runtime_payload_sha256": digest(payload)}
                old_identity = actual / "mcphub-product/windows-product-identity.json"
                new_json(old_identity, identity)
                entry = {"product_root": str(actual), "source_epoch": epoch,
                         "product_version": plan["version"], "build_id": "b" * 32,
                         "reverse_projection": "../mcphub.exe",
                         "canonical_entry_sha256": digest(launcher),
                         "product_sha256": digest(old_product),
                         "identity_sha256": digest(old_identity)}
                fixture = root / "command-fixture.json"
                new_json(fixture, {"entry_set": entry,
                                   "runtime_payload_sha256": digest(payload)})
                command = {"bundle_root": str(actual), "fixture": pin(fixture),
                           "identity": pin(old_identity), "source_root": str(source),
                           "source_snapshot": pin(snapshot),
                           "files": {name: row["sha256"]
                                     for name, row in file_tree(actual).items()}}
                core = SimpleNamespace(
                    CFG={"command_product": command}, ordinary=lambda p, _directory: Path(p),
                    read_input=lambda pair: json.loads(checked(pair).read_text(encoding="utf-8")),
                    checked_input=checked, copy_file=copy, new_json=new_json, tree=file_tree)
                expected_identity = {**identity, "sha256": digest(incoming)}
                copied = case / "bundle/mcphub-product/mcphub.exe"
                copied_launcher = case / "bundle/mcphub.exe"
                sidecar = case / "bundle/mcphub-product/windows-product-identity.json"
                common = ["--expected-version", plan["version"], "--expected-commit", plan["commit"],
                          "--expected-build-date", plan["buildDate"], "--expected-source-epoch", epoch,
                          "--source-root", str(source), "--source-snapshot", str(snapshot),
                          "--runtime-payload", "runtime-payload.json"]
                expected_argv = ["validator", "--validate-entry-set-build", str(copied_launcher),
                                 "--expected-entry-set-build-id", entry["build_id"],
                                 "--expected-canonical-entry-sha256", digest(launcher),
                                 "--canonical-entry-reverse-projection", "../mcphub.exe", *common]

                class Clock:
                    seconds = 16.0

                    def monotonic(self):
                        return self.seconds

                    def monotonic_ns(self):
                        return int(self.seconds * 1_000_000_000)

                clock = Clock()

                class OfflineCommandOwner:
                    def __init__(self, run_root, environment):
                        self.root, self.env = run_root, environment
                        self.attempts = []

                    def command(self, argv, name, *, timeout, **_kwargs):
                        self.attempts.append((list(argv), name, timeout))
                        # Each complete runtime scan costs 13s in this controlled
                        # clock. Two scans cannot fit the original 30s preparation.
                        if timeout < 13:
                            clock.seconds += timeout
                            raise RuntimeError(
                                f"preparation deadline: {name}; allowance={timeout}; elapsed={clock.seconds}")
                        clock.seconds += 13
                        if name == "incoming-current-product":
                            self_test.assertEqual(
                                argv, ["validator", "--candidate", str(copied),
                                       "--helper", str(copied_launcher), *common])
                            return json.dumps(expected_identity)
                        self_test.assertEqual(name, "incoming-current-entry-build")
                        self_test.assertEqual(argv, expected_argv)
                        self_test.assertEqual(json.loads(sidecar.read_text(encoding="utf-8")),
                                              expected_identity)
                        self_test.assertEqual(digest(copied), digest(incoming))
                        self_test.assertEqual(digest(copied_launcher), digest(launcher))
                        if refused:
                            raise RuntimeError("authoritative entry validator refused")
                        return json.dumps({"schema": "windows-canonical-entry-build-observation-v1",
                                           "build_id": entry["build_id"],
                                           "canonical_entry_sha256": digest(launcher),
                                           "product_sha256": digest(incoming),
                                           "identity_sha256": digest(sidecar), "source_epoch": epoch})

                self_test = self
                namespace = {"Path": Path, "json": json, "sha": digest, "core": core,
                             "base": OfflineCommandOwner, "time": clock}
                exec(compile(ast.Module(body=[budgets, owner, qualify], type_ignores=[]),
                             "actual-current-qualifier", "exec"), namespace)
                self.assertEqual((namespace["PREP_SECONDS"], namespace["OWNER_SECONDS"],
                                  namespace["TOTAL_SECONDS"]), (30, 320, 355))
                run = namespace["RootInvocation"](case, {}, "validator", 0,
                                                   355 * 1_000_000_000, lambda: False)
                built = {"build_plan": plan, "publisher_source": {"source_epoch": epoch}}
                if refused:
                    with self.assertRaisesRegex(RuntimeError, "authoritative entry validator refused"):
                        namespace["qualify"](run, incoming, built, digest(incoming))
                    self.assertFalse((case / "incoming-fixture.json").exists())
                else:
                    binary, result = namespace["qualify"](run, incoming, built, digest(incoming))
                    self.assertEqual(binary, copied)
                    self.assertEqual(result["candidate_identity"], expected_identity)
                    self.assertEqual(set(result["observations"]), {"validate-entry-set-build"})
                    observation = result["observations"]["validate-entry-set-build"]
                    self.assertEqual(observation["identity_sha256"], digest(sidecar))
                    received_fixture = json.loads(Path(result["fixture"]).read_text(encoding="utf-8"))
                    self.assertEqual(received_fixture["entry_set"]["identity_sha256"], digest(sidecar))
                    self.assertEqual(received_fixture["entry_set"]["product_sha256"], digest(incoming))
                    self.assertEqual(result["files"], file_tree(case / "bundle"))
                self.assertEqual(run.attempts, [(expected_argv, "incoming-current-entry-build", 14.0)])
                self.assertEqual(clock.seconds, 29.0)


class PreOwnerReceivingTests(unittest.TestCase):
    @staticmethod
    def receivers(profile):
        _, values = runtime_fixture()
        values.update(PROFILE=profile, MANIFEST_SHA=H, CONFIG_SHA_REPR=H)
        data = P["render"]("receive_full_final_closed.py", values)
        receiver = {"__name__": "closed_receiver"}
        exec(compile(data, "actual-closed-receiver", "exec"), receiver)
        driver_data = P["render"]("driver_successor.py", {
            **values, "PART_PATH_REPR": "part", "PART_SHA_REPR": H,
            "ADAPTER_PATH_REPR": "adapter", "ADAPTER_SHA_REPR": H})
        tree = ast.parse(driver_data)
        names = {"pre_inventory_cli_refusal", "receive_integration_children"}
        constants = {"MIGRATION_ROOTS", "INTEGRATION_WORKSPACE_ROOT", "INTEGRATION_ROOTS"}
        nodes = [node for node in tree.body
                 if isinstance(node, ast.FunctionDef) and node.name in names
                 or isinstance(node, ast.Assign) and any(
                     isinstance(target, ast.Name) and target.id in constants for target in node.targets)]
        driver = {"Path": Path, "os": receiver["os"], "json": json}
        exec(compile(ast.Module(body=nodes, type_ignores=[]), "actual-driver-receiving", "exec"), driver)
        return driver, receiver, ast.parse(data)

    def test_closed_pre_inventory_failure_never_qualifies_children(self):
        for profile in ("a", "b"):
            driver, receiver, _ = self.receivers(profile)
            with tempfile.TemporaryDirectory() as temporary:
                case = Path(temporary) / "case"
                case.mkdir()
                run_root = Path(temporary) / "full"
                cfg = {"tools": {"go": {"path": "go"}},
                       "controllers": {"validator": {"path": "validator"}},
                       "acceptance": {"migration_roots": receiver["MIGRATION_ROOTS"]}}
                driver["core"] = SimpleNamespace(CFG=cfg)
                receiver["RUN"] = run_root
                fixture = {"path": str(run_root / "integration-fixtures/fixture-default.json"),
                           "bytes": 1, "sha256": H}
                plan = {"phase": "default", "integration_fixture": fixture}
                incoming = str(case / "incoming.test.exe")
                launcher = str(case / "bundle/mcphub.exe")
                product = str(case / "bundle/mcphub-product/mcphub.exe")
                commands = [("incoming-build-info", ["go", "version", "-m", "-json", incoming])]
                if profile == "a":
                    commands += [
                        ("incoming-current-product", ["validator", "--candidate", product, "--helper", launcher]),
                        ("incoming-current-entry-build", ["validator", "--validate-entry-set-build", launcher])]
                else:
                    commands += [
                        ("incoming-product", ["validator", "--candidate", product]),
                        ("incoming-validate-entry-set-build", ["validator", "--validate-entry-set-build", launcher]),
                        ("incoming-validate-entry-set", ["validator", "--validate-entry-set", launcher])]
                # Synthetic control DATA exercises the real predicates, not native execution.
                rows = [{"argv": argv, "stdout": str(case / (name + ".stdout.txt")),
                         "stderr": str(case / (name + ".stderr.txt")),
                         "stdout_sha256": H, "stderr_sha256": H, "captures_measured": True,
                         "quiescence_state": "complete", "exit_code": 1 if index == len(commands)-1 else 0,
                         "timed_out": index == len(commands)-1, "original_readers_joined": True,
                         "completion_receiving": {"lifecycle_state": "CLOSED"},
                         "native": {"direct_reaped": True, "active_zero": True, "handles_closed": True,
                                    "job_terminated": index == len(commands)-1, "issues": []},
                         "io": {side: {"worker_complete": True, "eof": True,
                                       "pipe_close_returned": True, "capture_close_returned": True}
                                for side in ("stdout", "stderr")}}
                        for index, (name, argv) in enumerate(commands)]
                invocation = {"status": "FAIL", "adapter_exit_code": 1,
                              "error": "RuntimeError: original preparation deadline",
                              "native_custody_settled": True, "commands_quiescent": True,
                              "incoming": incoming, "commands": rows}
                for kind, namespace in (("driver", driver), ("receiver", receiver)):
                    with self.subTest(profile=profile, owner=kind):
                        def observe(value):
                            namespace["INTEGRATION_PHYSICAL"] = {}
                            if kind == "driver":
                                return namespace["receive_integration_children"](None, plan, case, value)
                            namespace["receive_integration_physical"](
                                cfg, "default", plan, case, value, False)
                            return namespace["INTEGRATION_PHYSICAL"]["default"]

                        def denied(value):
                            if kind == "driver":
                                self.assertFalse(observe(value)["native_custody_settled"])
                            else:
                                with self.assertRaises(RuntimeError):
                                    observe(value)
                                self.assertEqual(namespace["INTEGRATION_PHYSICAL"], {})

                        result = observe(invocation)
                        if kind == "driver":
                            self.assertTrue(result["native_custody_settled"])
                            self.assertTrue(result["errors"])
                        else:
                            self.assertFalse(result["capture_payload_read"])
                        self.assertFalse(result.get("passed", False))
                        self.assertEqual(result["children"], {})
                        self.assertEqual(result["missing_roots"], sorted(namespace["INTEGRATION_ROOTS"]))
                        self.assertEqual(result["not_run"], {
                            "stage": "before-inventory", "original_error": invocation["error"],
                            "original_commands_closed": len(rows)})
                        if profile == "a":
                            fixed = {**invocation, "commands": [rows[0], rows[-1]]}
                            self.assertEqual(observe(fixed)["not_run"]["original_commands_closed"], 2)

                        absent = object()
                        mutations = [
                            (("commands",), absent), (("commands", -1, "native"), []),
                            (("commands", -1, "native", "handles_closed"), False),
                            (("commands", -1, "completion_receiving"), absent),
                            (("commands", -1, "completion_receiving", "lifecycle_state"), "UNKNOWN"),
                            (("commands", -1, "original_readers_joined"), False),
                            (("commands", -1, "io", "stderr", "eof"), False),
                            (("commands", -1, "argv"), ["validator", "--unrelated-operation"]),
                            (("commands_quiescent",), False), (("native_custody_settled",), absent),
                            (("status",), "PASS"), (("adapter_exit_code",), 0),
                            (("inventory_owner",), {}), (("owner",), {}),
                            (("qualified_bundle",), {}), (("integration_children",), {}),
                            (("coverage",), [{"passed": True}]), (("raw_output_binding",), {}),
                            (("headless_configuration_received",), False), (("post_owner_timing",), {})]
                        for path, value in mutations:
                            bad = json.loads(json.dumps(invocation))
                            target = bad
                            for key in path[:-1]:
                                target = target[key]
                            if value is absent:
                                del target[path[-1]]
                            else:
                                target[path[-1]] = value
                            with self.subTest(mutation=path):
                                denied(bad)
                        denied({**invocation, "commands": rows + [rows[0]]})
                        for name in ("inventory", "suite", "job", "integration-children"):
                            scope = case / name
                            scope.mkdir()
                            with self.subTest(issued_scope=name):
                                denied(invocation)
                            scope.rmdir()

    def test_unissued_phase_requires_empty_original_channels(self):
        for profile in ("a", "b"):
            _, receiver, tree = self.receivers(profile)
            owner = next(node for node in tree.body
                         if isinstance(node, ast.FunctionDef) and node.name == "receive_physical")
            index = next(index for index, node in enumerate(owner.body)
                         if isinstance(node, ast.For) and isinstance(node.target, ast.Name)
                         and node.target.id == "phase")
            # Execute the actual phase loop and its retained-owner postconditions.
            # Outer/native receiving is a separate, unchanged prerequisite.
            phase_code = compile(ast.Module(body=owner.body[index:-1], type_ignores=[]),
                                 "actual-issued-phase-receiving", "exec")
            with tempfile.TemporaryDirectory() as temporary:
                run_root = Path(temporary) / "full"
                run_root.mkdir()
                commit = "a" * 40
                api, cli, process = (receiver[name] for name in ("API", "CLI", "PROCESS"))
                native = {"fixture": {"path": str(run_root / "native-fixture.json"), "sha256": H}}
                cfg = {"tools": {"go": {"path": "go"}}, "command_product": {"current_native": native}}
                controls, plans = {}, {}
                snapshot = str(run_root / "source-before.json")
                for phase, packages in (("default", {api: {}, cli: {}, process: {}}),
                                        ("state", {api: {}, cli: {}})):
                    registry = run_root / ("invocations-" + phase)
                    (registry / "requests").mkdir(parents=True)
                    path = str(run_root / ("plan-" + phase + ".json"))
                    plans[phase] = {"path": path, "sha256": H}
                    controls[path] = {
                        "schema": "literal-go-test-plan-v1", "phase": phase, "commit": commit,
                        "driver_root": str(run_root), "invocations": str(registry),
                        "source_snapshot": snapshot, "source_snapshot_sha256": H,
                        "test_source_commit": commit, "product_source_commit": commit,
                        "packages": packages, "current_native_product": native,
                        "native_actor_fixture": native["fixture"]["path"],
                        "input_files": {native["fixture"]["path"]: H},
                        "original_issuer": {"requests": str(registry / "requests")}}
                main = {"plans": plans, "commands": [], "input_files": {snapshot: H},
                        "original_invocation_issuer": {"actual_invocations_retained": 0}, "coverage": []}
                receiver.update(RUN=run_root, COMMIT=commit, cfg=cfg,
                                control=lambda path, *_args: controls[str(path)])

                def receive(value, integration=None):
                    receiver.update(main=value, PLANS={}, PACKAGES={},
                                    INTEGRATION_PHYSICAL=integration or {})
                    exec(phase_code, receiver)
                    return receiver["PLANS"]

                with self.subTest(profile=profile):
                    result = receive(main)
                    self.assertEqual({phase for phase, row in result.items() if row["not_run"]},
                                     {"default", "state"})
                    self.assertTrue(all(row["command"] is None
                                        and not row["records"]["started"] and not row["records"]["completed"]
                                        and not row.get("passed", False) for row in result.values()))
                    self.assertEqual(receiver["INTEGRATION_PHYSICAL"], {})
                    self.assertEqual(main["coverage"], [])

                    issued = {"argv": receiver["phase_argv"](cfg, "state"), "completion_receiving": {}}
                    with self.assertRaisesRegex(RuntimeError, "original phase completion inventory differs"):
                        receive({**main, "commands": [issued]})
                    with self.assertRaisesRegex(RuntimeError, "original retained Invocation count differs"):
                        receive({**main, "original_invocation_issuer": {"actual_invocations_retained": 1}})
                    with self.assertRaises(RuntimeError):
                        receive(main, {"state": {"children": {}}})

                    registry = run_root / "invocations-state"
                    for relative in ("requests/stray.request.json", "unbound-control.json"):
                        extra = registry / relative
                        extra.write_text("{}", encoding="utf-8")
                        with self.subTest(unissued_evidence=relative), self.assertRaisesRegex(
                                RuntimeError, "unissued literal phase has original request or invocation evidence"):
                            receive(main)
                        extra.unlink()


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
