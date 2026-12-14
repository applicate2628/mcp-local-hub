"""Compose the guarded 12-command producer from current source and declared tools."""
import json
import os
from pathlib import Path
import re
import runpy

P = runpy.run_path(str(Path(__file__).with_name("prepare.py")))
require, render, read, encode, pin, sha = (P[name] for name in ("require", "render", "read", "encode", "pin", "sha"))


def commands(tools, plan, bound, product, bindings, config):
    result = []
    go = tools["go"]["path"]
    source = plan["source_dir"]
    workspace = plan["task_root"]

    def add(name, tool, argv, seconds, cwd=workspace):
        result.append({"name": name, "argv": [tools[tool]["path"], *argv], "cwd": cwd,
                       "seconds": seconds, "executable_sha256": tools[tool]["sha256"]})

    def stage(name, action, seconds):
        add(name, "python", ["-I", "-S", "-B", str(bound / "prepare_final_inputs.py"), action,
                             "--bindings", bindings["path"], "--bindings-sha256", bindings["sha256"]], seconds)

    stage("stage-exact-source-and-helpers", "stage", 300)
    add("prepare-private-modules", "go", ["-C", str(product / "source"), "mod", "download", "-json"], 600)
    for build in plan["build_commands"]:
        require(build["argv"][0] == go and build["cwd"] == source, "different helper build tool or directory")
        add(build["name"], "go", build["argv"][1:], 120 if build["name"] == "build-test2json" else 300, source)
    add("check-foreground-framed-parser", "go",
        ["test", "-p=1", "-mod=readonly", "-ldflags=-H=windowsgui", "-count=1", "-timeout", "30s",
         P["roles"]["role_targets"]()["cli"]], 60, source)
    for role in ("marked", "native"):
        add("build-" + role + "-product", "powershell", [
            "-NoLogo", "-NoProfile", "-NonInteractive", "-File", str(bound / "build_final_products.ps1"),
            "-ConfigPath", config["path"], "-ConfigSHA256", config["sha256"], "-Role", role], 600, source)
    stage("receive-compiled-inputs-data", "receive", 120)
    require(len(result) == 12 and sum(row["seconds"] for row in result) == 3900, "unexpected producer budget")
    return result


def schema3_release(builder, registry):
    require(json.loads(registry)["schemaVersion"] == 3, "expected schema 3 Windows Product")
    versions = re.findall(r'^\$version = "([^"\r\n]+)"\r?$', builder.decode("utf-8-sig"), re.MULTILINE)
    require(len(versions) == 1 and versions[0] in ("0.4.65", "0.4.66"), "unexpected schema 3 Product version")
    return versions[0]


def bind(request, plan, values):
    profile = request.get("profile", "a")
    require(profile in ("a", "b"), "expected component profile a or b")
    values["PROFILE"] = profile
    if profile == "b":
        P["roles"]["_check_path"](P["HERE"] / "profiles/b/build_final_products.ps1.in", file=True)
    bound = Path(values["PRODUCER_DATA_REPR"])
    directory = Path("producer/bound-v1")
    source = Path(plan["source_dir"])
    product = Path(values["PRODUCER_REPR"])
    require(not os.path.lexists(product) and not os.path.lexists(source / ".scratch"),
            "producer requires a clean checkout and unoccupied output")
    files = {}

    def store(name, data):
        files[directory / name] = data
        return pin(bound / name, data)

    source_map = json.loads(read(request["source_map"]))
    git = json.loads(read(request["source_git_map"]))
    freeze = json.loads(read(request["source_context"]))
    modules = json.loads(read(request["cold_cache_inputs"]))
    commit, tree, count = source_map["commit"], source_map["tree"], len(source_map["files"])
    require(all(re.fullmatch("[0-9a-f]{40}", value) for value in (commit, tree)) and count > 0
            and source_map["schema"] == "source-input-sha256-v1"
            and freeze["schema"] == "root-committed-source-freeze-v1" and freeze["status"] == "PASS"
            and freeze["source_root"] == source_map["source_root"] == str(source)
            and freeze["source"] == git["commit"] == commit and freeze["tree"] == git["tree"] == tree
            and freeze["tracked_files"] == source_map["tracked_files"] == git["tracked_files"] == count
            and freeze["source_map_sha256"] == request["source_map"]["sha256"]
            and freeze["git_map_sha256"] == request["source_git_map"]["sha256"]
            and git["schema"] == "source-git-blob-sha256-map-v1" and git["files"].keys() == source_map["files"].keys(),
            "committed source identity differs")
    release_version = "0.4.66"
    if profile == "b":
        def component_file(name):
            return read({"path": str(source / name), "sha256": source_map["files"][name]})

        release_version = schema3_release(component_file("build.ps1"), component_file("windows-product-artifacts.json"))
    require(request.get("release_version", release_version) == release_version, "unexpected component release")
    values["RELEASE_VERSION"] = release_version
    issuer = read(freeze["publisher_snapshot"])
    require(json.loads(issuer) == {"schema": "reused-graphify-source-snapshot-v1",
            "files": {name: {"sha256": h} for name, h in source_map["files"].items()}}, "publisher files differ")
    snapshot = store("publisher-source-snapshot.json", issuer)
    runtime = store("runtime-source-snapshot.json", encode({"head": commit, "files": source_map["files"]}))
    tools = {**request["tools"], "go": plan["go"]}
    env = request["environment"]
    require(env["GOPROXY"] == modules["original_file_proxy"] and env["GOSUMDB"] == modules["original_file_sumdb"]
            and modules["go_mod_sha256"] == source_map["files"]["go.mod"]
            and modules["go_sum_sha256"] == source_map["files"]["go.sum"]
            and env["GOWORK"] == "off" and env["GOTOOLCHAIN"] == "local"
            and not any(k.upper().startswith("MCPHUB_") for k in env), "producer Go module inputs differ")
    for key in ("TEMP", "TMP", "TMPDIR", "GOTMPDIR", "XDG_CONFIG_HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA",
                "GOCACHE", "GOMODCACHE"):
        path = Path(env[key])
        require(path.is_relative_to(product / "private") and ".." not in path.parts, "unowned producer path " + key)
    require(Path(env["GOCACHE"]) == product / "private/go-build"
            and Path(env["GOMODCACHE"]) == product / "private/go-mod", "unexpected producer cache paths")
    require(re.fullmatch("[0-9a-f]{64}", request["source_epoch"]), "expected current source epoch")
    values.update(SOURCE_COMMIT=commit, SOURCE_TREE=tree, SOURCE_FILE_COUNT=count, SOURCE_EPOCH=request["source_epoch"])
    for name in ("prepare_final_inputs.py", "build_final_products.ps1"):
        store(name, render(name, values))

    scopes = {role: "qualified-final-" + role for role in plan["auxiliary_sources"]}
    scopes["native_product"] = "qualified-final-native-product"
    identity = {"source_root": str(source), "output_root": str(product), "source_commit": commit, "source_tree": tree}
    config = store("product-build-config.json", encode({
        **identity, "schema": "successor-product-build-config-v1", "source_file_count": count,
        "source_map": request["source_map"], "source_snapshot": snapshot, "windows_target_arch": "amd64",
        "release_version": release_version, "release_build_date": request["release_build_date"],
        "build_script_sha256": source_map["files"]["build.ps1"], "export_root": str(product / "source"),
        "marked_output": str(product / "marked-bundle"), "marked_receipt_root": str(product / "marked-inputs"),
        "native_output": str(source / ".scratch" / scopes["native_product"] / "bundle"),
        "native_receipt_root": str(product / "native-inputs"), "tools": {k: tools[k] for k in ("go", "git")}}))
    bindings = store("helper-build-bindings.json", encode({
        **identity, "schema": "successor-helper-build-bindings-v1", "profile": profile, "source_map": request["source_map"],
        "source_context": request["source_context"], "source_git_map": request["source_git_map"],
        "product_config": config, "runtime_snapshot": runtime, "scope_helper": plan["scope_helper"],
        "scope_names": scopes, "auxiliary_sources": plan["auxiliary_sources"],
        "binaries": {item["name"].removeprefix("build-"): item["argv"][-2] for item in plan["build_commands"]}}))

    inputs = {}
    for relative, h in source_map["files"].items():
        path = source / relative
        require(not Path(relative).anchor and ".." not in Path(relative).parts
                and git["files"][relative]["sha256"] == h, f"unexpected source path or bytes {relative}")
        inputs[str(path)] = h
    for pair in (*tools.values(), *modules["files"].values(), freeze["publisher_snapshot"],
                 *(request[key] for key in ("source_map", "source_git_map", "source_context", "cold_cache_inputs"))):
        read(pair)
        inputs[pair["path"]] = pair["sha256"]
    for group in (*plan["auxiliary_sources"].values(), plan["producer"], {"scope": plan["scope_helper"]}):
        for pair in group.values():
            inputs[pair["path"]] = pair["sha256"]
    inputs.update({str(bound / rel.name): sha(data) for rel, data in files.items()})
    owners = plan["producer"]
    producer = {"schema": "fresh-owned-commands-v1", "reviewed": False,
                "payload": {role: pair["sha256"] for role, pair in owners.items()},
                "python_sha256": tools["python"]["sha256"], "output": str(product), "environment": env,
                "input_files": inputs, "parent_seconds": 4300,
                "cold_cache": {"schema": "original-private-go-module-initialization-v1",
                               "module_inputs": request["cold_cache_inputs"],
                               "external_modules": len(modules["direct_modules"])},
                "commands": commands(tools, plan, bound, product, bindings, config)}
    candidate = store("helper-product-plan.candidate.json", encode(producer))
    if "reviewed_candidate_sha256" not in request:
        return files
    require(request["reviewed_candidate_sha256"] == candidate["sha256"], "reviewed producer bytes changed")
    producer["reviewed"] = True
    plan_pin = store("helper-product-plan.json", encode(producer))
    values.update(PLAN_PATH=plan_pin["path"], APPROVED_PLAN_SHA256=plan_pin["sha256"],
                  PLAN_INPUT_COUNT=len(inputs), OUTER_PATH_REPR=str(bound / "helper-product-outer-original.json"),
                  GUARD_PATH_REPR=owners["guard"]["path"], GUARD_SHA_REPR=owners["guard"]["sha256"],
                  JOB_PATH=owners["windows_job"]["path"], JOB_SHA=owners["windows_job"]["sha256"],
                  RUNNER_PATH=owners["runner"]["path"], RUNNER_SHA=owners["runner"]["sha256"],
                  PYTHON_PATH_REPR=tools["python"]["path"], PYTHON_SHA=tools["python"]["sha256"],
                  HELPER_BINDINGS_SHA256=bindings["sha256"], PRODUCT_CONFIG_SHA256=config["sha256"],
                  PUBLISHER_SNAPSHOT_SHA256=snapshot["sha256"])
    for name in ("launch_final_product_helper.ps1", "receive_final_producer_data.ps1"):
        store(name, render(name, values))
    return files
