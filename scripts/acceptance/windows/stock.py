"""Bind the unpacked Hub tools and receive the three offline stock probes on Windows.

Only the explicit run command starts a process. No command installs a package.
The materialization and receiving files are local observations of this run.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import runpy
import subprocess
import sys
import time
from types import SimpleNamespace

HERE = Path(__file__).absolute().parent
P = runpy.run_path(str(HERE / "prepare.py"))
require, encode, pin, read, sha = (P[k] for k in ("require", "encode", "pin", "read", "sha"))
check, contents = (P["roles"][k] for k in ("_check_path", "_read"))
GUARD = HERE / "runtime/guard-custody.py"
JOB = GUARD.with_name("windows_job.py")
LIMIT = 8 << 20
SECONDS = 30
BUDGET = 90
# LF-normalized release.yaml digests from the two Hub descriptor files in #660.
DESCRIPTORS = {
    "python": "f09c95d89b8005172226bd9620cb28241bfccd63cc49516b0ae89f4396067476",
    "uv": "7d5324af94f196df37a3cf6edbf10beb72a36b29e212553cd6279fc533cbc508",
}
# Sorted, location-independent inventory of the complete unpacked upstream releases.
TREE = "4ac8dc92f61b49b0587fcb4b25381e758f135b9fe28894823002268bdc11c88b"
IMAGES = {"uv": "uv/uv.exe", "uvx": "uv/uvx.exe", "python": "python/python.exe"}
ABI_CODE = "import json,platform,sys,sysconfig;print(json.dumps({'version':platform.python_version(),'version_info':list(sys.version_info[:3]),'platform':sys.platform,'machine':platform.machine(),'soabi':sysconfig.get_config_var('SOABI') or '', 'stdlib':sysconfig.get_path('stdlib')},sort_keys=True,separators=(',',':')))"


def digest(path):
    with Path(path).open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def inventory(tools, releases):
    """Use unmodified python/ and uv/ trees, before Hub's packaging substitutions."""
    files, descriptors = {}, {}
    for name, expected in DESCRIPTORS.items():
        path = releases / "runtimes" / name / "release.yaml"
        data = contents(path)
        require(sha(data.replace(b"\r\n", b"\n")) == expected, f"unexpected {name} release")
        descriptors[name] = pin(path, data)
        root = tools / name
        check(root)
        for path in root.rglob("*", recurse_symlinks=False):
            if path.is_symlink() or path.is_junction():
                raise ValueError(f"linked stock path: {path}")
            if path.is_dir():
                continue
            data = contents(path)
            files[path.relative_to(tools).as_posix()] = {**pin(path, data), "bytes": len(data)}
    total = sum(row["bytes"] for row in files.values())
    index = {k: [r["bytes"], r["sha256"]] for k, r in files.items()}
    require(len(files) == 3316 and total == 95889942
            and sha(json.dumps(index, sort_keys=True, separators=(",", ":")).encode()) == TREE,
            "stock Python 3.13.18 and uv 0.13.9 tree differs")
    images = {role: {k: files[name][k] for k in ("path", "sha256")} for role, name in IMAGES.items()}
    return {"schema": "stock-serena-tool-data-materialization-v1", "status": "DATA_MATERIALIZED_NOT_EXECUTED",
            "root": str(tools), "releases": descriptors, "serena_preparation_tools": images,
            "files": files, "file_count": len(files), "bytes": total, "tree_sha256": TREE}


def commands(images):
    uv = images["uv"]["path"]
    return [
        ["uv-version", [uv, "--version"]],
        ["python-find", [uv, "python", "find", "--no-project", "--system", "--no-config",
                         "--no-python-downloads", "--offline", ">=3.11"]],
        ["python-abi", [images["python"]["path"], "-I", "-B", "-c", ABI_CODE]],
    ]


def environment(root, images):
    windows = Path(os.environ["SystemRoot"])
    check(windows)
    system = windows / "System32"
    paths = [Path(images[k]["path"]).parent for k in ("uv", "python")] + [system, windows]
    require(all(";" not in str(p) for p in paths), "ambiguous probe PATH")
    env = {"SYSTEMROOT": str(windows), "WINDIR": str(windows), "COMSPEC": str(system / "cmd.exe"),
           "PATH": os.pathsep.join(map(str, paths)), "PATHEXT": ".EXE", "PYTHONDONTWRITEBYTECODE": "1",
           "UV_PYTHON_DOWNLOADS": "never", "UV_CACHE_DIR": str(root / "probe/cache"),
           "TMP": str(root / "probe"), "TEMP": str(root / "probe")}
    for key in ("USERPROFILE", "APPDATA", "LOCALAPPDATA", "PROGRAMDATA", "XDG_CONFIG_HOME",
                "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR"):
        env[key] = str(root / key.lower())
    return env


def compose(output, tools, releases, context):
    freeze = json.loads(read(context))
    require(freeze["schema"] == "root-committed-source-freeze-v1" and freeze["status"] == "PASS"
            and re.fullmatch("[0-9a-f]{40}", freeze["source"]) and re.fullmatch("[0-9a-f]{40}", freeze["tree"]),
            "current source context required")
    source = Path(freeze["source_root"])
    check(source)
    check(output, future=True)
    require(all(not output.is_relative_to(p) and not p.is_relative_to(output)
                for p in (source, tools, releases, HERE)), "stock output overlaps its inputs")
    stock = inventory(tools, releases)
    images = stock["serena_preparation_tools"]
    require(not Path(sys.executable).samefile(images["python"]["path"]), "separate controller Python required")
    scope = P["render"]("private_run_scope.py", {
        "RUNS_PATH_REPR": str(output), "ARTIFACTS_PATH_REPR": str(source / ".scratch")})
    material = encode(stock)
    inputs = {str(p): sha(contents(p)) for p in (
        HERE / "stock.py", HERE / "prepare.py", HERE / "roles/bind.py", GUARD, JOB, Path(sys.executable))}
    require(inputs[str(GUARD)] == "e7c663f4ba2fd558005bc110173609cb19465ff33d3f4678aeb53b5ba00e0924"
            and inputs[str(JOB)] == "d94583001a33ef34adb67feec34b4f4b0bf3626df9f63da3c7a7c85bf3e0b552",
            "the original three probes require their paired guard and Windows Job")
    plan = {"schema": "stock-serena-probes-v1", "source_context": context, "source_commit": freeze["source"],
            "source_tree": freeze["tree"], "tools": str(tools), "releases": str(releases),
            "scope": pin(output / "private_run_scope.py", scope),
            "stock": pin(output / "materialization.json", material), "inputs": inputs,
            "python": sys.executable, "output": str(output), "commands": commands(images),
            "environment": environment(output / "run", images),
            "capture_limit": LIMIT, "work_seconds": BUDGET, "command_seconds": SECONDS, "cleanup_seconds": 10}
    return plan, {Path("materialization.json"): material, Path("private_run_scope.py"): scope}


def prepare(args):
    require(not os.path.lexists(args.output), "a fresh stock output directory is required")
    context = {"path": str(args.source_context), "sha256": args.source_context_sha256}
    plan, files = compose(args.output, args.tools, args.releases, context)
    candidate = encode({**plan, "reviewed": False})
    if not args.reviewed_candidate_sha256:
        print(candidate.decode(), "candidate_sha256", sha(candidate))
        return
    require(sha(candidate) == args.reviewed_candidate_sha256, "stock candidate changed after review")
    files[Path("plan.json")] = encode({**plan, "reviewed": True})
    P["publish"](args.output, files)
    print("plan_sha256", sha(files[Path("plan.json")]))


def load_plan(output, expected):
    path = output / "plan.json"
    raw = read({"path": str(path), "sha256": expected})
    saved = json.loads(raw)
    plan, files = compose(output, Path(saved["tools"]), Path(saved["releases"]), saved["source_context"])
    require(raw == encode({**plan, "reviewed": True}), "stock plan, tools or source changed")
    for name, data in files.items():
        require(contents(output / name) == data, f"stock input changed: {name}")
    return plan


def observation(name, raw, images):
    value = raw.strip()
    require(value and not any(c in value for c in "\0\r\n"), f"invalid {name} result")
    python = Path(images["python"]["path"])
    if name == "uv-version":
        require(value.startswith("uv 0.13.9 "), "unexpected uv release")
    elif name == "python-find":
        require(Path(value) == python and digest(python) == images["python"]["sha256"],
                "uv did not find the pinned stock interpreter")
    elif name == "python-abi":
        value = json.loads(value)
        require(value["platform"] == "win32" and value["machine"] == "AMD64" and value["version"] == "3.13.18"
                and value["version_info"] == [3, 13, 18] and value["soabi"] == "cp313-win_amd64"
                and Path(value["stdlib"]) == python.parent / "Lib", "unexpected interpreter ABI")
    else:
        raise ValueError(f"unexpected probe: {name}")
    return value


def save(path, record):
    tmp = path.with_suffix(".pending")
    with tmp.open("xb") as stream:
        stream.write(encode(record))
        stream.flush()
        os.fsync(stream.fileno())
    tmp.replace(path)


class CoreRun:
    def __init__(self, root, env):
        self.root, self.env = root, env
        self.receipt = {"commands": [], "status": "RUNNING"}

    def save(self):
        save(self.root / "receipt.json", self.receipt)


def worker(output, plan, expected):
    """Use the original ordinary guard, with one total work budget for all three probes."""
    stock = json.loads(read(plan["stock"]))
    images = stock["serena_preparation_tools"]
    root = output / "run"
    parts = ("probe", "commands", "userprofile", "appdata", "localappdata", "programdata",
             "xdg_config_home", "xdg_data_home", "xdg_state_home", "xdg_cache_home", "xdg_runtime_dir")
    scope = runpy.run_path(plan["scope"]["path"])["_create_private_scope"](root, output, parts)
    guard = runpy.run_path(str(GUARD))
    require(guard["CLEANUP_SECONDS"] == 10, "stock cleanup interval changed")
    core = SimpleNamespace(Run=CoreRun, REPO=root, sha=digest, subprocess=subprocess)
    run = guard["make_guarded_run_class"](core)(root / "commands", plan["environment"])
    run.receipt.update(private_scope=scope, plan_sha256=expected, observations={})
    run.save()
    deadline = time.monotonic() + BUDGET
    try:
        for name, argv in plan["commands"]:
            remaining = deadline - time.monotonic()
            require(remaining > 0 and run.commands_quiescent(), "no remaining deadline or unsettled prior owner")
            result = run.command(argv, name, cwd=str(root / "probe"), timeout=min(SECONDS, remaining),
                                 capture_limit=LIMIT)
            run.receipt["observations"][name] = observation(name, result, images)
        require(time.monotonic() <= deadline, "probe work deadline exceeded")
        run.receipt["status"] = "OBSERVED"
    except BaseException as error:
        run.receipt.update(status="FAIL", error=f"{type(error).__name__}: {error}")
    finally:
        run.receipt.update(commands_quiescent=run.commands_quiescent(), command_quiescence=run.quiescence_snapshot())
        try:
            run.save()
        finally:
            # Retain the same workers on unresolved closure. A late close cannot repair this result.
            while not run.commands_quiescent():
                try:
                    proof = run.receive_failed_worker_closure(time.monotonic() + 30)
                    save(root / "late-physical-closure.json", proof)
                    if proof["status"] == "CLOSED":
                        break
                except BaseException:
                    pass
                time.sleep(1)
    load_plan(output, expected)
    return 0 if run.commands_quiescent() and run.receipt["status"] == "OBSERVED" else 1


def worker_argv(output, expected):
    return [sys.executable, "-I", "-S", "-B", str(HERE / "stock.py"), "_worker",
            "--output", str(output), "--plan-sha256", expected]


def parent(output, plan, expected):
    """Keep the original worker process and both captures through terminal wait."""
    launch = output / "launch"
    require(not os.path.lexists(output / "run"), "stock output occupied")
    scope = runpy.run_path(plan["scope"]["path"])["_create_private_scope"](launch, output, ())
    argv = worker_argv(output, expected)
    record = {"argv": argv, "plan_sha256": expected, "private_scope": scope,
              "terminal_exit_received": False, "parent_capture_files_closed": False}
    path = launch / "parent.json"
    save(path, record)
    startup = subprocess.STARTUPINFO()
    startup.dwFlags = subprocess.STARTF_USESHOWWINDOW
    startup.wShowWindow = subprocess.SW_HIDE
    env = dict(plan["environment"], TEMP=str(launch), TMP=str(launch))
    original = code = None
    with (launch / "controller.stdout.txt").open("xb") as out, (launch / "controller.stderr.txt").open("xb") as err:
        try:
            original = subprocess.Popen(argv, cwd=launch, env=env, stdin=subprocess.DEVNULL,
                                        stdout=out, stderr=err, startupinfo=startup,
                                        creationflags=subprocess.CREATE_NEW_CONSOLE)
            record["original_pid"] = original.pid
            save(path, record)
            code = original.wait()
        except BaseException as error:
            record["launcher_error"] = f"{type(error).__name__}: {error}"
        finally:
            while original is not None and code is None:
                try:
                    code = original.wait()
                except BaseException as error:
                    record["wait_error"] = f"{type(error).__name__}: {error}"
    record.update(terminal_exit_received=code is not None, exit_code=code,
                  parent_capture_files_closed=out.closed and err.closed)
    if code == 0:
        record["receipt_sha256"] = sha(contents(output / "run/commands/receipt.json"))
    save(path, record)
    print("parent_sha256", digest(path))
    return 0 if code == 0 and "launcher_error" not in record and "wait_error" not in record else 1


def closed_command(row, name, argv, root):
    native, streams = row["native"], row["io"]
    proof = row["completion_receiving"]
    require(row["argv"] == argv and row["cwd"] == str(root / "probe") and row["stdin_mode"] == "null"
            and row["native_owner"] == {"path": str(JOB), "sha256": digest(JOB)}
            and 0 < row["work_seconds"] <= SECONDS and row["cleanup_seconds"] == 10
            and type(row["exit_code"]) is type(native["direct_exit_code"]) is int
            and row["exit_code"] == native["direct_exit_code"] == 0 and row["quiescence_state"] == "complete"
            and type(row.get("original_pid")) is int and row["original_pid"] > 0
            and not any(k in row for k in ("error", "settlement_error", "capture_error"))
            and all(row[k] is True for k in ("command_success", "original_owner_retained", "original_readers_joined",
                                             "original_readers_retained", "captures_measured"))
            and all(row[k] is False for k in ("timed_out", "work_deadline_exceeded", "cleanup_deadline_exceeded"))
            and all(native[k] is True for k in ("direct_reaped", "active_zero", "handles_closed"))
            and native["job_terminated"] is False and not native["issues"]
            and proof["schema"] == "ordinary-original-native-io-completion-v1"
            and proof["lifecycle_state"] == "CLOSED" and proof["native"] == native and proof["io"] == streams
            and proof["stdin_mode"] == "null" and proof["original_owner_retained"] is True
            and proof["original_readers_joined"] is True
            and set(streams) == {"stdout", "stderr"}, f"unreceived stock command: {name}")
    for side, state in streams.items():
        require(row[side] == str(root / "commands" / f"{name}.{side}.txt")
                and all(state[k] is True for k in ("acquired", "worker_started", "worker_complete", "eof",
                                                    "pipe_close_returned", "capture_close_returned"))
                and state["error"] is None and state["limit_bytes"] == LIMIT and state["limit_exceeded"] is False
                and 0 <= state["bytes_seen"] == state["bytes_stored"] <= LIMIT,
                f"unreceived stock {name} {side}")


def receive(output, plan, expected, parent_sha):
    """Inspect captures only after the whole original process and stream gate."""
    root = output / "run"
    outer = json.loads(read({"path": str(output / "launch/parent.json"), "sha256": parent_sha}))
    require(outer["plan_sha256"] == expected and outer["argv"] == worker_argv(output, expected)
            and outer["terminal_exit_received"] is True and outer["parent_capture_files_closed"] is True
            and type(outer["original_pid"]) is type(outer["exit_code"]) is int
            and outer["original_pid"] > 0 and outer["exit_code"] == 0
            and "launcher_error" not in outer and "wait_error" not in outer, "stock parent not received")
    record = json.loads(read({"path": str(root / "commands/receipt.json"), "sha256": outer["receipt_sha256"]}))
    states = [{"name": name, "state": "complete", "direct_exit_known": True, "reason": ""}
              for name, _ in plan["commands"]]
    require(record["plan_sha256"] == expected and record["commands_quiescent"] is True
            and record["status"] == "OBSERVED" and record["command_quiescence"]["complete"] is True
            and record["command_quiescence"]["commands"] == states and len(record["commands"]) == 3,
            "stock run incomplete")
    for (name, argv), row in zip(plan["commands"], record["commands"], strict=True):
        closed_command(row, name, argv, root)
    stock = json.loads(read(plan["stock"]))
    images = stock["serena_preparation_tools"]
    observed = {}
    for (name, _), row in zip(plan["commands"], record["commands"], strict=True):
        for side in ("stdout", "stderr"):
            check(Path(row[side]), file=True)
            require(Path(row[side]).stat().st_size == row["io"][side]["bytes_stored"], "capture size changed")
            data = read({"path": row[side], "sha256": row[side + "_sha256"]})
            if side == "stdout":
                observed[name] = observation(name, data.decode("utf-8-sig"), images)
    require(observed == record["observations"], "closed observations changed")
    readiness = {"schema": "root-stock-serena-tool-readiness-receiving-v1",
                 "status": "STOCK313_UV0139_TOOL_READINESS_ACCEPTED", "package_install": False,
                 "source_commit": plan["source_commit"], "source_context": plan["source_context"],
                 "stock_materialization_sha256": plan["stock"]["sha256"], "serena_preparation_tools": images,
                 "uv_version": observed["uv-version"], "interpreter_abi": observed["python-abi"],
                 "discovered_interpreter": observed["python-find"], "host_guest_exit": outer["exit_code"],
                 "plan_sha256": expected, "parent_sha256": parent_sha, "receipt_sha256": outer["receipt_sha256"]}
    ready = output / "stock-tool-readiness.json"
    projection = {"serena_preparation_tools": images, "serena_tool_materialization": plan["stock"],
                  "serena_tool_receiving": pin(ready, encode(readiness)),
                  "input_files": {v["path"]: v["sha256"] for v in stock["files"].values()}}
    for path, value in ((ready, readiness), (output / "stock-inputs.json", projection)):
        with path.open("xb") as stream:
            stream.write(encode(value))
        require(contents(path) == encode(value), f"stock readback changed: {path}")
    print("stock_inputs_sha256", sha(encode(projection)))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    actions = parser.add_subparsers(dest="action", required=True)
    for action in ("prepare", "run", "_worker", "receive"):
        p = actions.add_parser(action)
        p.add_argument("--output", required=True, type=Path)
        if action == "prepare":
            for name in ("tools", "releases", "source-context"):
                p.add_argument("--" + name, required=True, type=Path)
            p.add_argument("--source-context-sha256", required=True)
            p.add_argument("--reviewed-candidate-sha256")
        else:
            p.add_argument("--plan-sha256", required=True)
        if action == "receive":
            p.add_argument("--parent-sha256", required=True)
    args = parser.parse_args()
    require(os.name == "nt" and sys.flags.isolated and sys.flags.no_site and sys.dont_write_bytecode,
            "use isolated controller Python on Windows with -I -S -B")
    if args.action == "prepare":
        return prepare(args)
    plan = load_plan(args.output, args.plan_sha256)
    if args.action == "receive":
        return receive(args.output, plan, args.plan_sha256, args.parent_sha256)
    return (parent if args.action == "run" else worker)(args.output, plan, args.plan_sha256)


if __name__ == "__main__":
    raise SystemExit(main())
