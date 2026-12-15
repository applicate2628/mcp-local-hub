"""Bind the existing full-run owner to one freshly received source and helper build."""
import ast
import json
from pathlib import Path
import re
import runpy

P = runpy.run_path(str(Path(__file__).with_name("prepare.py")))
require, render, read, encode, pin, sha = (P[name] for name in ("require", "render", "read", "encode", "pin", "sha"))
RUNTIME = Path("runtime-prepared-v1")
MODULES = (("SCOPE", "private_run_scope.py"), ("CORE", "core_successor.py"),
           ("PART", "primitives_successor.py"), ("ADAPTER", "adapter_successor.py"),
           ("DRIVER", "driver_successor.py"), ("LAUNCH", "launch_successor.py"))


def render_runtime(cfg, values, reviewed=None):
    runtime = Path(values["INPUTS_PATH_REPR"])
    files = {}
    values = dict(values)

    def add(token, name, data):
        files[RUNTIME / name] = data
        values[token + "_PATH_REPR"] = str(runtime / name)
        values[token + "_SHA_REPR"] = sha(data)

    add("CONFIG", "runtime-inputs.json", encode(cfg))
    for token, name in MODULES:
        add(token, name, render(name, values))
    manifest = {
        "schema": "literal-successor-runtime-v1", "reviewed": False,
        "source_commit": cfg["source_commit"], "source_tree": cfg["source_tree"],
        "configuration": {"path": values["CONFIG_PATH_REPR"], "sha256": values["CONFIG_SHA_REPR"]},
        "files": {relative.name: sha(data) for relative, data in files.items()},
    }
    candidate = encode(manifest)
    files[RUNTIME / "runtime-manifest.candidate.json"] = candidate
    if reviewed is None:
        return files
    require(sha(candidate) == reviewed, "reviewed runtime manifest changed")
    manifest["reviewed"] = True
    files[RUNTIME / "runtime-manifest.json"] = encode(manifest)
    values["MANIFEST_SHA"] = sha(files[RUNTIME / "runtime-manifest.json"])
    for name in ("launch_full_final_original.ps1", "receive_full_final_closed.py"):
        files[Path(name)] = render(name, values)
    return files


def project_inputs(cfg, request, received, bindings, values):
    """Project current receipts into the literal configuration. No prior configuration is imported."""
    def compact(row):
        return {key: row[key] for key in ("path", "sha256")}

    def remember(path, digest):
        require(cfg["input_files"].setdefault(path, digest) == digest, f"conflicting input pins at {path}")

    for key in ("stock_inputs", "current_inputs") if values["PROFILE"] == "a" else ("stock_inputs",):
        pair = request[key]
        projection = json.loads(read(pair))
        fields = ("command_product",) if key == "current_inputs" else (
            "serena_preparation_tools", "serena_tool_materialization", "serena_tool_receiving")
        for field in fields:
            require(cfg.setdefault(field, projection[field]) == projection[field], f"different {field} projection")
        remember(pair["path"], pair["sha256"])
        for path, digest in projection["input_files"].items():
            remember(path, digest)
    source = json.loads(read(bindings["runtime_snapshot"]))
    for relative, digest in source["files"].items():
        require(not Path(relative).anchor and ".." not in Path(relative).parts, "unsafe source snapshot path")
        remember(str(Path(cfg["source_dir"]) / relative), digest)
    for name, role in (("product", "marked"), ("native_product", "native")):
        evidence = received["compiled_outputs"]["products"][name]
        row = compact(evidence["inputs"])
        data = json.loads(read(row))
        bundle = data["actual_product"]["path"]
        product = {"inputs": row, "bundle_root": bundle, "build_plan": compact(evidence["build_plan"]),
                   "fixture": compact(evidence["fixture"])}
        if role == "marked":
            product["compiler_resource"] = compact(data["resource"])
        require(cfg.setdefault(name, product) == product, f"different {name} projection")
        for relative, file in evidence["files"].items():
            remember(str(Path(bundle) / relative), file["sha256"])
        for item in product.values():
            if isinstance(item, dict):
                remember(item["path"], item["sha256"])
    names = {"MIGRATION_ROOTS": "migration_roots", "CANONICAL_ROOTS": "canonical_roots",
             "API_STDERR_TESTS": "api_stderr_roots", "CLI_STDERR_EXTRA_TESTS": "cli_stderr_extra"}
    # Only the driver's literal test lists are projected. The driver never runs during preparation.
    driver = render("driver_successor.py", {**values, "PART_PATH_REPR": "", "PART_SHA_REPR": "",
                    "ADAPTER_PATH_REPR": "", "ADAPTER_SHA_REPR": ""})
    roots = {"migration_fixture": None}
    for node in ast.parse(driver).body:
        if isinstance(node, ast.Assign) and len(node.targets) == 1 and isinstance(node.targets[0], ast.Name):
            key = node.targets[0].id
            if key in names:
                roots[names[key]] = ast.literal_eval(node.value)
    require(cfg.setdefault("acceptance", roots) == roots, "literal acceptance roots differ from reviewed driver")


def bind(request, plan, values):
    preflight = runpy.run_path(str(Path(__file__).with_name("preflight.py")))
    cfg = dict(request["configuration"])
    cfg["input_files"] = dict(cfg.get("input_files", {}))
    cfg.setdefault("schema", "literal-successor-inputs-v2")
    cfg.setdefault("cli_owner_protocol", "literal-foreground-cli-run-v1")
    cfg.setdefault("outer_seconds", 7200)
    P["check_config"](cfg, values)
    preflight["check_operands"](cfg, values)
    profile = request.get("profile", "a")
    require(profile in ("a", "b"), "expected component profile a or b")
    values["PROFILE"] = profile
    if profile == "a":
        require(request.get("current_inputs"), "A current Product projection required")
        for component in ("python", "uv"):
            descriptor = Path(cfg["source_dir"]) / "runtimes" / component / "release.yaml"
            P["roles"]["_check_path"](descriptor, file=True)
    else:
        for name in ("adapter_successor.py.in", "driver_successor.py.in", "receive_full_final_closed.py.in",
                     "primitives_successor.py.in", "launch_successor.py.in"):
            P["roles"]["_check_path"](P["HERE"] / "profiles/b" / name, file=True)
    require(cfg["schema"] == "literal-successor-inputs-v2" and cfg["tools"]["go"] == plan["go"],
            "different Go tool or literal configuration")
    product = Path(values["PRODUCER_REPR"])
    bound = Path(values["PRODUCER_DATA_REPR"])
    top = Path(values["BOUND_REPR"])

    def load(key, path):
        pair = request[key]
        require(pair["path"] == str(path), f"unexpected original {key} path")
        return json.loads(read(pair))

    parent = load("parent", product / "parent.json")
    require(parent["schema"] == "fresh-owned-commands-v1-parent" and parent["status"] == parent["child_status"] == "PASS"
            and parent["exit_code"] == 0 and parent["deadline_exceeded"] is False
            and all(parent[k] is True for k in ("terminal_exit_received", "parent_capture_files_closed", "physical_complete")),
            "original producer did not close successfully")
    outer = load("outer", bound / "helper-product-outer-original.json")
    require(outer["wait_returned"] is True and outer["original_process_object_disposed"] is True
            and not outer["wait_errors"] and outer["exit_code"] == 0, "producer outer owner unreceived")
    received = load("receiving", bound / "helper-product-root-receiving.json")
    require(received["schema"] == "successor-product-helper-root-receiving-v1" and received["status"] == "PASS"
            and received["physical_complete"] is True and received["cache_handoff_eligible"] is True
            and received["parent_sha256"] == request["parent"]["sha256"]
            and received["actual_commands"] == received["planned_commands"] == 12
            and received["step_maps_verified"] == received["command_captures_verified"] == 24
            and received["input_files_verified"] == received["planned_input_files"] > 0
            and received["input_issues"] == received["output_receiving_errors"] == []
            and received["full_acceptance_pass"] is False, "incomplete producer receiving")
    require(received["execution_sha256"] == request["execution"]["sha256"]
            and received["outer_sha256"] == request["outer"]["sha256"]
            and received["original_parent_status"] == received["original_execution_status"] == "PASS"
            and received["full_acceptance_executed"] is False and received["original_status_changed"] is False,
            "original producer controls or scope changed")
    cfg.update(producer_receiving=request["receiving"], cache_parent=request["parent"])
    copier = P["HERE"] / "runtime/copy_closed_final_caches.py.in"
    preflight["receive_grants"](cfg, values, request, received, sha(P["roles"]["_read"](copier)))
    producer = load("plan", bound / "helper-product-plan.json")
    require(producer["reviewed"] is True and producer["output"] == str(product)
            and request["plan"]["sha256"] == parent["plan_sha256"] == outer["plan_sha256"] == received["plan_sha256"]
            and producer["payload"] == {k: v["sha256"] for k, v in plan["producer"].items()},
            "producer owner or plan differs")
    execution = load("execution", product / "commands/execution.json")
    require(execution["status"] == "PASS" and execution["plan_sha256"] == request["plan"]["sha256"]
            and parent["execution_sha256"] == request["execution"]["sha256"], "producer execution differs")
    bindings = load("bindings", bound / "helper-build-bindings.json")
    require(bindings["profile"] == profile, "producer and runtime profiles differ")
    require(bindings["auxiliary_sources"] == plan["auxiliary_sources"] and bindings["source_root"] == cfg["source_dir"]
            and bindings["output_root"] == str(product)
            and producer["input_files"][request["bindings"]["path"]] == request["bindings"]["sha256"],
            "staged controllers do not match the current sources and roots")
    source_map = json.loads(read(bindings["source_map"]))
    require((bindings["source_commit"], bindings["source_tree"], source_map["tracked_files"]) ==
            (received["source_commit"], received["source_tree"], received["source_file_count"]) ==
            (cfg["source_commit"], cfg["source_tree"], cfg["source_file_count"]), "source identity differs")
    binaries = received["compiled_outputs"]["binaries"]
    require(set(binaries) == set(values["ROLE_TARGETS_REPR"]), "six newly compiled helpers required")
    cfg["controllers"] = {}
    build_paths = {row["name"].removeprefix("build-"): row["argv"][-2] for row in plan["build_commands"]}
    for role, row in binaries.items():
        expected = {k: row[k] for k in ("path", "sha256")}
        require(bindings["binaries"][role] == build_paths[role] == row["path"], "unexpected compiled helper")
        read(expected)
        cfg["controllers"][role] = expected
    project_inputs(cfg, request, received, bindings, values)
    for key in ("product", "native_product", "environment", "acceptance", "serena_preparation_tools",
                "serena_tool_materialization", "serena_tool_receiving", "canonical_tools", "tools", "input_files"):
        require(isinstance(cfg.get(key), dict) and cfg[key], f"missing fresh {key} inputs")
    require("GOTMPDIR" not in cfg["environment"] or cfg["environment"]["GOTMPDIR"] == values["GOTMPDIR_REPR"],
            "ambient GOTMPDIR would change the controller scope")
    context = request["ordinary_context"]
    require(type(context["session"]) is int and context["session"] > 0
            and re.fullmatch(r"[a-zA-Z0-9-]{1,63}", context["host"])
            and re.fullmatch("[0-9a-f]{64}", context["user_sid_sha256"]), "ordinary launch context required")
    cfg.update(guard=plan["producer"]["guard"], windows_job=plan["producer"]["windows_job"],
               native_compiler=plan["native_compiler"], source_context=bindings["source_context"],
               source_snapshot=bindings["runtime_snapshot"], product_snapshot=pin(
                   bound / "publisher-source-snapshot.json", P["roles"]["_read"](bound / "publisher-source-snapshot.json")),
               closed_producer_receipts=[request["parent"]], cache_parent=request["parent"],
               helper_applicability=request["bindings"], cache_source=request["receiving"],
               producer_receiving=request["receiving"], product_receiving=request["receiving"])
    require(cfg["product_snapshot"]["sha256"] == received["publisher_snapshot_sha256"], "issuer snapshot differs")
    for pair in (*cfg["native_compiler"].values(), *cfg["tools"].values(), cfg["guard"], cfg["windows_job"]):
        read(pair)
        cfg["input_files"][pair["path"]] = pair["sha256"]
    values.update(SOURCE_COMMIT=cfg["source_commit"], SOURCE_TREE=cfg["source_tree"],
                  SOURCE_FILE_COUNT=cfg["source_file_count"], RUN_NAME_REPR=cfg["run_name"],
                  HOST_REPR=context["host"], SESSION_REPR=context["session"], USER_DIGEST_REPR=context["user_sid_sha256"],
                  PLAN_SHA=request["plan"]["sha256"], EXECUTION_SHA=request["execution"]["sha256"],
                  RECEIVED_SHA=request["receiving"]["sha256"], OUTER_SHA=request["outer"]["sha256"],
                  SOURCE_MAP_REPR=bindings["source_map"]["path"], SOURCE_MAP_SHA=bindings["source_map"]["sha256"],
                  RUNNER_SHA=plan["producer"]["runner"]["sha256"], GUARD_PATH_REPR=cfg["guard"]["path"],
                  GUARD_SHA_REPR=cfg["guard"]["sha256"], PYTHON_PATH_REPR=cfg["tools"]["python"]["path"],
                  PYTHON_SHA=cfg["tools"]["python"]["sha256"],
                  PARENT_PATH_REPR=str(Path(cfg["task_root"]) / (cfg["run_name"] + "-parent.json")),
                  OUTER_PATH_REPR=str(top / (cfg["run_name"] + "-outer-original.json")))
    cache = Path("copy_closed_final_caches.py")
    data = render(cache.name, values)
    cfg["cache_copy"] = pin(top / cache, data)
    files = render_runtime(cfg, values, request.get("reviewed_candidate_sha256"))
    command_product_pins = None
    if profile == "a":
        # The closed-data receiver owns current and prior Product identity and
        # checks the original compiler terminal controls before any captures.
        candidate = files[RUNTIME / "runtime-manifest.candidate.json"]
        receiver = render("receive_full_final_closed.py", {**values, "MANIFEST_SHA": sha(candidate),
                          "CONFIG_SHA_REPR": sha(files[RUNTIME / "runtime-inputs.json"])})
        namespace = {"__name__": "preflight_product_data"}
        exec(compile(receiver, "receive_full_final_closed.py", "exec"), namespace)
        command_product_pins = namespace["command_product_pins"]
    preflight["validate"](cfg, values, parent, received, command_product_pins)
    return {cache: data, **files}
