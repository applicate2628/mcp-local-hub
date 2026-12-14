"""Bind Windows controller sources and the existing acceptance owners without launching them."""
from __future__ import annotations

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import runpy
import sys

HERE = Path(__file__).absolute().parent
roles = runpy.run_path(str(HERE / "roles/bind.py"))
MARKER = re.compile(r"@@([A-Z0-9_]+)@@")
NATIVE = {"runner": "run_wave_commands_v2.py", "guard": "guard-custody.py", "windows_job": "windows_job.py"}
PRODUCER = {**NATIVE, "runner": "run_owned_commands.py"}


def require(condition, message):
    if not condition:
        raise ValueError(message)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def encode(value):
    return (json.dumps(value, indent=2, sort_keys=True) + "\n").encode()


def pin(path, data):
    return {"path": str(path), "sha256": sha(data)}


def read(pair):
    data = roles["_read"](Path(pair["path"]))
    require(sha(data) == pair["sha256"], f"input bytes changed at {pair['path']}")
    return data


def render(name, values):
    profile = values.get("PROFILE", "a")
    require(profile in ("a", "b"), "expected component profile a or b")
    template_path = HERE / "runtime" / (name + ".in")
    if profile == "b":
        override = HERE / "profiles/b" / (name + ".in")
        if override.exists():
            template_path = override
    template = roles["_read"](template_path).decode()

    def replace(match):
        value = values[match[1]]
        if name.endswith(".ps1"):
            if type(value) is int:
                return str(value)
            return "'" + value.replace("'", "''") + "'"
        return repr(value)

    text = MARKER.sub(replace, template)
    if name.endswith(".py"):
        compile(text, name, "exec")
    elif name.endswith(".ps1"):
        return text.encode("utf-8-sig")
    return text.encode()


def check_layout(source, workspace, runs, short, output):
    check = roles["_check_path"]
    check(source)
    for path in (workspace, runs, short, output):
        check(path, future=True)
    check(short.parent)
    require(len(str(short / ("x" + "0" * 12))) <= 31, "adapter temp directory exceeds 31 characters")
    require(runs.parent == output.parent == workspace, "runs and inputs must be children of workspace")
    require(re.fullmatch(r"[a-zA-Z0-9_-]{1,80}", short.name), "invalid short parent name")
    roots = (source, runs, short, output, workspace / "producer-output")
    for index, path in enumerate(roots):
        for other in roots[index+1:]:
            require(not path.is_relative_to(other) and not other.is_relative_to(path),
                    "source, output, runs, producer and temporary scopes must be disjoint")
    for path in (runs, short):
        require(not os.path.lexists(path), f"refusing to reuse {path}")


def check_config(cfg, values):
    expected = {"task_root": "TASK_PATH_REPR", "runs_root": "RUNS_PATH_REPR", "source_dir": "SOURCE_REPR"}
    for key, token in expected.items():
        require(cfg[key] == values[token], f"{key} differs from the controller binding")
    require(str(Path(cfg["short_temp_parent"]) / "d") == values["GOTMPDIR_REPR"],
            "GOTMPDIR differs from the compiled controller binding")
    require(re.fullmatch(r"[a-zA-Z0-9_-]{1,80}", cfg["run_name"]) and
            not os.path.isreserved(cfg["run_name"]), "invalid run name")


def inputs(source, workspace, runs, short, output, go):
    check_layout(source, workspace, runs, short, output)
    gotmp = short / "d"
    rendered = roles["render_roles"](source, workspace, runs, gotmp)
    targets = roles["role_targets"]()
    product = workspace / "producer-output"
    commands = roles["build_commands"](go, source, product)
    go_pin = pin(go, roles["_read"](go))
    files = {Path("roles") / name: data for name, data in rendered.items()}
    values = {
        "SOURCE_REPR": str(source), "TASK_PATH_REPR": str(workspace), "RUNS_PATH_REPR": str(runs),
        "ARTIFACTS_PATH_REPR": str(source / ".scratch"), "GOTMPDIR_REPR": str(gotmp),
        "PRODUCER_REPR": str(product), "PRODUCER_DATA_REPR": str(output / "producer/bound-v1"),
        "BOUND_REPR": str(output / "full"), "INPUTS_PATH_REPR": str(output / "full/runtime-prepared-v1"),
        "ROLE_TARGETS_REPR": targets,
    }
    for name in NATIVE.values():
        files[Path("native_compiler") / name] = roles["_read"](HERE / "native_compiler" / name)
    for name in ("windows_job.py", "guard-custody.py"):
        files[Path("producer") / name] = roles["_read"](HERE / "runtime" / name)
    files[Path("producer/run_owned_commands.py")] = render("run_owned_commands.py", values)
    files[Path("producer/private_producer_scope.py")] = render(
        "private_run_scope.py", {**values, "RUNS_PATH_REPR": str(product / "runs")})
    auxiliary = {}
    for role, leaves in roles["ROLE_FILES"].items():
        folder = Path("roles") / ("qualified-final-" + role)
        auxiliary[role] = {leaf: pin(output / folder / leaf, files[folder / leaf]) for leaf in leaves}
    def owners(directory, names):
        return {role: pin(output / directory / name, files[Path(directory) / name])
                for role, name in names.items()}

    plan = {"schema": "windows-acceptance-sources-v1", "source_dir": str(source), "task_root": str(workspace),
            "runs_root": str(runs), "short_temp_parent": str(short), "GOTMPDIR": str(gotmp),
            "go": go_pin, "auxiliary_sources": auxiliary, "build_commands": commands,
            "producer": owners("producer", PRODUCER), "native_compiler": owners("native_compiler", NATIVE),
            "scope_helper": pin(output / "producer/private_producer_scope.py",
                                files[Path("producer/private_producer_scope.py")])}
    files[Path("source-plan.json")] = encode(plan)
    return files, plan, values


def publish(root, files):
    # The completion marker is written last. A partial directory is never reused.
    roles["_check_path"](root.parent)
    root.mkdir()
    for relative, data in files.items():
        path = root / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        roles["_check_path"](path.parent)
        with path.open("xb") as stream:
            stream.write(data)
        require(roles["_read"](path) == data, f"read-back differs at {path}")
    with (root / "prepared.json").open("xb") as stream:
        stream.write(encode({str(relative): sha(data) for relative, data in files.items()}))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("source", "workspace", "runs", "short-parent", "go"):
        parser.add_argument("--" + name, required=True, type=Path)
    parser.add_argument("--output", type=Path, help="write into this new directory under workspace")
    parser.add_argument("--producer-request", type=Path)
    parser.add_argument("--request-sha256")
    parser.add_argument("--runtime-request", type=Path)
    parser.add_argument("--preview", action="store_true", help="show the candidate at the proposed output path without writing")
    args = parser.parse_args()
    require(os.name == "nt" and sys.flags.isolated and sys.flags.no_site and sys.dont_write_bytecode,
            "use Windows Python 3.13+ with -I -S -B")
    output = args.output or args.workspace / "inputs"
    files, plan, values = inputs(args.source, args.workspace, args.runs, args.short_parent, output, args.go)
    request = args.producer_request or args.runtime_request
    require(not (args.producer_request and args.runtime_request)
            and bool(request) == bool(args.request_sha256), "one request and its SHA-256 required together")
    target = output
    if request:
        payload = json.loads(read({"path": str(request), "sha256": args.request_sha256}))
        if args.producer_request:
            bind = runpy.run_path(str(HERE / "producer.py"))["bind"]
            files.update(bind(payload, plan, values))
        else:
            for relative, data in files.items():
                require(roles["_read"](output / relative) == data, f"prepared source changed at {relative}")
            target = output / "full"
            bind = runpy.run_path(str(HERE / "runtime.py"))["bind"]
            files = bind(payload, plan, values)
    if args.preview:
        for relative, data in files.items():
            if relative.name.endswith(".candidate.json"):
                print(data.decode("utf-8"))
    if args.output and not args.preview:
        require(not (args.producer_request or args.runtime_request) or
                "reviewed_candidate_sha256" in payload,
                "inspect the dry-run candidate SHA-256 first; writing requires reviewed_candidate_sha256")
        publish(target, files)
    print(json.dumps({"mode": "written" if args.output and not args.preview else "dry-run", "output": str(target),
                      "files": len(files), "go_sources": sum(map(len, plan["auxiliary_sources"].values())),
                      "helpers": len(plan["build_commands"]), "GOTMPDIR": plan["GOTMPDIR"],
                      "hashes": {str(k): sha(v) for k, v in files.items()}}, indent=2))


if __name__ == "__main__":
    main()
