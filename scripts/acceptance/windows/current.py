"""Bind A's current command and native Product data to the approved checkout and prior builds."""
import argparse
import json
import os
from pathlib import Path
import runpy
import sys

HERE = Path(__file__).absolute().parent
P = runpy.run_path(str(HERE / "prepare.py"))
N = runpy.run_path(str(HERE / "native_roles.py"))
read, require, pin, sha, encode = (P[k] for k in ("read", "require", "pin", "sha", "encode"))
read_file = P["roles"]["_read"]


def pair(path):
    return pin(path, read_file(path))


def store(path, data):
    with path.open("xb") as stream:
        stream.write(data)
    require(read_file(path) == data, f"readback differs at {path}")


def steps(request, root):
    """Keep the original two configurations, including the tagged command-image build."""
    def step(name, argv, seconds):
        return {"name": name, "argv": argv, "timeout": seconds}

    def build(role, label):
        return [step("validate-" + label, N["validate_argv"](request), 180),
                step("build-" + label, N["build_argv"](request, role, root / role), 900)]

    status = step("source-status", ["git", "status", "--porcelain=v1", "--untracked-files=all"], 30)
    command = []
    for role in ("default", "tagged"):
        command.extend(build(role, role))
        command.append(step("information-" + role,
                            ["go", "version", "-m", str(root / role / "mcphub-product/mcphub.exe")], 60))
    native = build("native", "current-native")
    for name, image in (("product", "mcphub-product/mcphub.exe"), ("launcher", "mcphub.exe")):
        native.append(step("information-current-native-" + name,
                           ["go", "version", "-m", "-json", str(root / "native" / image)], 60))
    command.append(dict(status))
    for item in command:
        item["expected_exit"] = 0
        if item["name"] in ("information-default", "information-tagged"):
            item["stdout_contains"] = ["mcp-local-hub/internal/cli.test"]
    return {"build-command": command, "build-native": [*native, status]}


def compose(request, inputs, request_digest):
    root = inputs / "native_compiler"
    bound = inputs / "producer/bound-v1"

    def control(key, path):
        require(request[key]["path"] == str(path), f"unexpected {key} path")
        return json.loads(read(request[key]))

    plan = control("source_plan", inputs / "source-plan.json")
    received = control("receiving", bound / "helper-product-root-receiving.json")
    require(received["schema"] == "successor-product-helper-root-receiving-v1"
            and received["status"] == "PASS" and received["physical_complete"] is True
            and received["actual_commands"] == received["planned_commands"] == 12
            and received["input_issues"] == received["output_receiving_errors"] == [],
            "closed original helper producer required")
    bindings = control("bindings", bound / "helper-build-bindings.json")
    require(bindings["profile"] == "a" and plan["source_dir"] == bindings["source_root"]
            and bindings["source_commit"] == received["source_commit"]
            and bindings["source_tree"] == received["source_tree"]
            and received["source_epoch"] == request["source_epoch"], "current A source identity differs")
    product = json.loads(read(bindings["product_config"]))
    require(product["release_version"] == "0.4.66" and product["source_commit"] == bindings["source_commit"]
            and product["source_snapshot"]["sha256"] == received["publisher_snapshot_sha256"]
            and request["tools"]["go"] == plan["go"] == product["tools"]["go"]
            and request["tools"]["git"] == product["tools"]["git"], "publisher tool or release mismatch")
    request = {**request, **{key: bindings[key] for key in
               ("source_map", "source_git_map", "source_context", "runtime_snapshot")},
               "release_version": product["release_version"], "release_build_date": product["release_build_date"]}
    require(set(request["tools"]) == {"go", "git", "gcc", "pwsh", "python"}
            and Path(request["tools"]["python"]["path"]) == Path(sys.executable),
            "use the exact current native compiler tools and Python")
    env, pins, owners = N["native_inputs"](request, root)
    for name in ("current.py", "native_roles.py", "module_inputs.py", "prepare.py", "roles/bind.py",
                 "runtime/receive_full_final_closed.py.in"):
        pins[str(HERE / name)] = N["digest"](HERE / name)
    for path, expected in owners.items():
        require(read_file(root / path) == expected, "native compiler owner changed")
    for row in (*plan["native_compiler"].values(), request["source_plan"], request["receiving"],
                request["bindings"], bindings["product_config"], bindings["runtime_snapshot"]):
        read(row)
        pins[row["path"]] = row["sha256"]
    configs = {name: N["config"](request, root, name, argv, env, pins)
               for name, argv in steps(request, root).items()}
    candidate = {"schema": "current-native-build-plan-v1", "source_commit": bindings["source_commit"],
                 "request_sha256": request_digest, "configs": configs, "input_files": pins}
    return request, candidate


def prepare(root, candidate, reviewed):
    data = encode(candidate)
    if reviewed is None:
        print(data.decode())
        print(json.dumps({"candidate_sha256": sha(data), "commands_started": False}))
        return
    require(sha(data) == reviewed, "current configuration differs from reviewed candidate")
    files = {root / (name + ".json"): encode(cfg) for name, cfg in candidate["configs"].items()}
    files[root / "current-plan.json"] = data
    for path in (*files, root / "default", root / "tagged", root / "native",
                 *(root / cfg["run"] for cfg in candidate["configs"].values())):
        require(not os.path.lexists(path), f"current build scope already exists at {path}")
    for path, raw in files.items():
        store(path, raw)
    print(json.dumps({str(path): sha(raw) for path, raw in files.items()}))


def receive(root, request, candidate, args):
    plan = root / "current-plan.json"
    require(sha(encode(candidate)) == args.plan_sha256 and read_file(plan) == encode(candidate),
            "reviewed current build plan changed")
    files = dict(candidate["input_files"])
    controls = {}
    for name, outer_digest in (("build-command", args.command_parent_sha256),
                               ("build-native", args.native_parent_sha256)):
        cfg = candidate["configs"][name]
        config_path = root / (name + ".json")
        digest = sha(encode(cfg))
        closed = N["receive_run"](root, cfg, digest, outer_digest, candidate["input_files"])
        require(closed["closed"] is True, f"unreceived original owner for {name}")
        run = root / cfg["run"]
        outer = {"path": str(run / "root-receiving.json"), "sha256": outer_digest}
        receipt = {"path": str(run / "receipt.json"), "sha256": closed["receipt_sha256"]}
        require(closed["commands"] == len(cfg["steps"]) + 1, "incomplete command set")
        files.update(closed["captures"])
        require(read_file(run / "source-status.stdout.txt") == b"", "current checkout changed during native build")
        for step in cfg["steps"]:
            for marker in step.get("stdout_contains", []):
                stream = read_file(run / (step["name"] + ".stdout.txt"))
                require(marker.encode() in stream, "current CLI build reported a different package")
        controls[name] = {"producer_config": {"path": str(config_path), "sha256": digest},
                          "producer_closed": outer, "producer_receipt": receipt}
        for control in controls[name].values():
            files[control["path"]] = control["sha256"]

    prior = json.loads(read({"path": str(args.prior_inputs), "sha256": args.prior_inputs_sha256}))
    prior_result = json.loads(read(prior["prior_receiving"]))
    require(prior_result["schema"] == "a-current-native-build-receiving/2"
            and prior_result["status"] == "PASS_SCOPED_THREE_STOCK_ROLES"
            and prior_result["original_commands"] == 18 and prior_result["captures_complete"] == 36
            and prior_result["source_head"] != candidate["source_commit"],
            "a distinct fully received prior build is required")
    command = N["bundle"](root / "default", "default")
    tagged = N["bundle"](root / "tagged", "tagged")
    native = N["bundle"](root / "native", "native")
    native.update(controls["build-native"])
    publisher = Path(request["export"])
    freeze = json.loads(read(request["source_context"]))
    retained = root / "default/trash"
    configs = list(retained.glob("windows-versioninfo-*/product.json"))
    require(len(configs) == 1, "expected exactly one retained current command resource configuration")
    command.update(schema="windows-full-go-command-inputs-v2", source_root=str(publisher),
                   source_snapshot=freeze["publisher_snapshot"], registry=pair(publisher / "windows-product-artifacts.json"),
                   compiler_resource=pair(retained / "zz_product_versioninfo.syso"), resource_config=pair(configs[0]),
                   prior_receiving=prior["prior_receiving"], prior_fixtures=prior["prior_fixtures"], current_native=native)
    for bundle in (command, tagged, native, *command["prior_fixtures"].values()):
        for relative, digest in bundle["files"].items():
            files[str(Path(bundle["bundle_root"]) / relative)] = digest
        for key in ("fixture", "identity"):
            files[bundle[key]["path"]] = bundle[key]["sha256"]
    for key in ("source_snapshot", "registry", "compiler_resource", "resource_config", "prior_receiving"):
        files[command[key]["path"]] = command[key]["sha256"]
    files[str(plan)] = args.plan_sha256
    files[str(args.prior_inputs)] = args.prior_inputs_sha256
    result = root / "current-inputs.json"
    store(result, encode({"command_product": command, "input_files": files}))
    print(json.dumps({"current_inputs": pair(result), "original_commands": 14, "full_acceptance": False}))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("prepare", "receive"))
    parser.add_argument("--inputs", type=Path, required=True)
    parser.add_argument("--request", type=Path, required=True)
    parser.add_argument("--request-sha256", required=True)
    parser.add_argument("--reviewed-candidate-sha256")
    for name in ("plan-sha256", "command-parent-sha256", "native-parent-sha256", "prior-inputs-sha256"):
        parser.add_argument("--" + name)
    parser.add_argument("--prior-inputs", type=Path)
    args = parser.parse_args()
    require(os.name == "nt" and sys.flags.isolated and sys.flags.no_site and sys.dont_write_bytecode,
            "use isolated Windows Python -I -S -B")
    root = args.inputs / "native_compiler"
    if args.action == "receive":
        require(all((args.plan_sha256, args.command_parent_sha256, args.native_parent_sha256,
                     args.prior_inputs, args.prior_inputs_sha256)), "current and prior receiving pins required")
        for name, expected in (("build-command", args.command_parent_sha256),
                               ("build-native", args.native_parent_sha256)):
            control = json.loads(read({"path": str(root / name / "root-receiving.json"), "sha256": expected}))
            require(control["controller_exit_code"] == 0 and control["original_controller_reaped"] is True
                    and control["controller_capture_handles_closed"] is True, f"unclosed or failed {name}")
    raw = read({"path": str(args.request), "sha256": args.request_sha256})
    request, candidate = compose(json.loads(raw), args.inputs, args.request_sha256)
    if args.action == "prepare":
        prepare(root, candidate, args.reviewed_candidate_sha256)
    else:
        receive(root, request, candidate, args)


if __name__ == "__main__":
    main()
