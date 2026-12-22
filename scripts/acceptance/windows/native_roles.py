"""Inputs and closed results of the existing Windows native Product compiler."""
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import runpy
import shutil

HERE = Path(__file__).absolute().parent
P = runpy.run_path(str(HERE / "prepare.py"))
BUILD_TOOLS = runpy.run_path(str(HERE / "module_inputs.py"))["BUILD_TOOLS"]
check, contents = (P["roles"][key] for key in ("_check_path", "_read"))
need, sha, read, encode = (P[key] for key in ("require", "sha", "read", "encode"))
FLAGS = {
    "native": ["-CurrentStateIsolatedTestProduct"],
    "default": ["-CanonicalEntryCommandTestProduct"],
    "tagged": ["-CanonicalEntryCommandTestProduct", "-CurrentStateIsolatedTestProduct"],
}
BUILDER = "a707383c5da327f9079b47485820a1beef3d19062336a32a661b8b0c9a000e65"


def digest(path):
    check(path, file=True)
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def source_inputs(request):
    """Bind the clean checkout and plain export to the same reviewed Git and publisher maps."""
    source, git, freeze = (json.loads(read(request[k])) for k in ("source_map", "source_git_map", "source_context"))
    files = source["files"]
    need(freeze["schema"] == "root-committed-source-freeze-v1" and freeze["status"] == "PASS"
         and source["schema"] == "source-input-sha256-v1" and git["schema"] == "source-git-blob-sha256-map-v1"
         and freeze["source"] == source["commit"] == git["commit"]
         and freeze["tree"] == source["tree"] == git["tree"]
         and freeze["source_root"] == source["source_root"] == git["source_root"]
         and freeze["source_map_sha256"] == request["source_map"]["sha256"]
         and freeze["git_map_sha256"] == request["source_git_map"]["sha256"]
         and freeze["tracked_files"] == git["tracked_files"] == source["tracked_files"] == len(files)
         and set(git["files"]) == set(files) and files["build.ps1"] == BUILDER, "different native source")
    snapshot = freeze["publisher_snapshot"]
    need(json.loads(read(snapshot)) == {"schema": "reused-graphify-source-snapshot-v1",
         "files": {name: {"sha256": value} for name, value in files.items()}}, "publisher snapshot differs")
    checkout, export = Path(source["source_root"]), Path(request["export"])
    pins = {snapshot["path"]: snapshot["sha256"]}
    for name, expected in files.items():
        relative = PurePosixPath(name)
        need(relative.as_posix() == name and not relative.is_absolute() and ".." not in relative.parts
             and not any(c in name for c in "\\:\0"), "noncanonical source name")
        row = git["files"][name]
        original = contents(checkout / name)
        blob = hashlib.sha1(b"blob " + str(len(original)).encode() + b"\0" + original).hexdigest()
        need(row["mode"] in ("100644", "100755") and blob == row["blob_sha1"] and len(original) == row["bytes"]
             and sha(original) == row["sha256"] == expected and contents(export / name) == original,
             f"checkout or export differs at {name}")
        for root in (checkout, export):
            pins[str(root / name)] = expected
    need({path.relative_to(export).as_posix() for path in export.rglob("*") if path.is_file()} == set(files),
         "unexpected files in plain publisher export")
    return source, pins


def proxy_root(modules):
    """Tie both file URLs to exactly the observed proxy files, including the two versioned tools."""
    proxy = Path.from_uri(modules["original_file_proxy"])
    check(proxy)
    need(modules["original_file_proxy"] == proxy.as_uri()
         and modules["original_file_sumdb"] == "sum.golang.org " + (proxy / "sumdb/sum.golang.org").as_uri()
         and {(row["path"], row["version"]) for row in modules["build_tools"]} == BUILD_TOOLS,
         "native file proxy identity")
    files = modules["files"]
    for name, version in BUILD_TOOLS:
        need(all(f"{name}/@v/{version}{ext}" in files for ext in (".info", ".mod", ".zip")),
             "missing tool " + name)
    actual = {}
    for path in proxy.rglob("*"):
        if path.is_dir():
            check(path)
        else:
            actual[path.relative_to(proxy).as_posix()] = str(path)
    need(actual == {name: pair["path"] for name, pair in files.items()}, "unobserved native file proxy path")
    return proxy


def native_inputs(request, destination):
    """Return the compiler environment, absolute input hashes and the three unmodified owner files."""
    source, pins = source_inputs(request)
    export, releases = Path(request["export"]), Path(request["releases"])
    check(destination.parent)
    check(destination, future=True)
    modules = json.loads(read(request["cold_cache_inputs"]))
    roots = [Path(source["source_root"]), export, releases, destination, proxy_root(modules), HERE.parents[2]]
    for index, root in enumerate(roots):
        if root != destination:
            check(root)
        for other in roots[index+1:]:
            need(not root.is_relative_to(other) and not other.is_relative_to(root), "overlapping native roots")
    need(request["release_version"] == "0.4.66" and re.fullmatch("[0-9a-f]{64}", request["source_epoch"])
         and re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ", request["release_build_date"]), "release identity")
    for key in ("python", "uv"):
        descriptor = json.loads(contents(export / "runtimes" / key / "release.yaml"))
        expected = descriptor["archive_sha256"]
        need(descriptor["component"] == key and re.fullmatch("[0-9a-f]{64}", expected), "runtime release identity")
        path = releases / expected
        need(digest(path) == expected and path.stat().st_size == descriptor["archive_size"], "runtime release bytes")
        pins[str(path)] = expected
    need(len(list(releases.iterdir())) == 2, "use a separate directory for the two original runtime releases")

    need(modules["schema"] == "current-source-local-go-module-inputs-v1"
         and all(modules[k] == source["files"][name] for k, name in
                 (("go_mod_sha256", "go.mod"), ("go_sum_sha256", "go.sum"))), "native module source")
    pins[str(HERE / "module_inputs.py")] = digest(HERE / "module_inputs.py")
    for key in ("source_map", "source_git_map", "source_context", "cold_cache_inputs", "runtime_snapshot"):
        if key != "runtime_snapshot" or key in request:
            pair = request[key]
            read(pair)
            pins[pair["path"]] = pair["sha256"]
    tools = request["tools"]
    need({"go", "git", "pwsh", "python"} <= set(tools), "complete native tools required")
    for pair in (*tools.values(), *modules["files"].values()):
        need(digest(Path(pair["path"])) == pair["sha256"], "changed compiler input " + pair["path"])
        pins[pair["path"]] = pair["sha256"]
    env = dict(request["environment"])
    reserved = {"TEMP", "TMP", "TMPDIR", "GOTMPDIR", "GOCACHE", "GOMODCACHE"}
    need(all(isinstance(k, str) and isinstance(v, str) and "\0" not in k + v and "=" not in k
             and k.upper() not in reserved and not k.upper().startswith("MCPHUB_") for k, v in env.items()),
         "native compiler owns temporary directories and caches")
    env.update(GOFLAGS="-mod=readonly", GOTOOLCHAIN="local", GOENV="off", GOWORK="off", CGO_ENABLED="0",
               GOOS="windows", GOARCH="amd64", GOAMD64="v1", GOPROXY=modules["original_file_proxy"],
               GOSUMDB=modules["original_file_sumdb"], GIT_OPTIONAL_LOCKS="0", GIT_TERMINAL_PROMPT="0")
    need(len({k.upper() for k in env}) == len(env), "duplicate Windows environment key")
    for key in ("go", "git"):
        resolved = shutil.which(key + ".exe", path=env["PATH"])
        need(resolved and Path(resolved) == Path(tools[key]["path"]), "native builder PATH differs for " + key)
    owners = {Path(name): contents(HERE / "native_compiler" / name) for name in P["NATIVE"].values()}
    pins.update({str(destination / name): sha(raw) for name, raw in owners.items()})
    return env, pins, owners


def validate_argv(request):
    freeze = json.loads(read(request["source_context"]))
    return ["go", "run", "./tools/windows-product-validate", "--source-snapshot",
            freeze["publisher_snapshot"]["path"], "--source-root", request["export"]]


def build_argv(request, role, output):
    freeze = json.loads(read(request["source_context"]))
    return [request["tools"]["pwsh"]["path"], "-NoLogo", "-NoProfile", "-NonInteractive",
            "-WorkingDirectory", request["export"], "-File", str(Path(request["export"]) / "build.ps1"),
            "-WindowsTargetArch", "amd64", "-ReleaseVersion", request["release_version"],
            "-ReleaseCommit", freeze["source"], "-ReleaseBuildDate", request["release_build_date"],
            "-SourceSnapshotPath", freeze["publisher_snapshot"]["path"], "-OutputDirectory", str(output),
            "-CurrentWindowsPackage", "-RuntimeArchiveDirectory", request["releases"], *FLAGS[role]]


def config(request, root, name, steps, env, pins):
    freeze = json.loads(read(request["source_context"]))
    names = ["head"] + [step["name"] for step in steps]
    need(all(str(root / file) in pins for file in P["NATIVE"].values())
         and len(set(map(str.casefold, names))) == len(names)
         and all(re.fullmatch("[A-Za-z0-9_-]+", key) and not os.path.isreserved(key) for key in [name, *names])
         and all(type(step["timeout"]) is int and 0 < step["timeout"] <= 900 for step in steps),
         "invalid native compiler steps")
    for step in steps:
        keys = {"name", "argv", "timeout"}
        if name == "build-command":
            keys.add("expected_exit")
            need(type(step.get("expected_exit")) is int and step["expected_exit"] == 0, "expected success")
            if step["name"] in ("information-default", "information-tagged"):
                keys.add("stdout_contains")
                need(step.get("stdout_contains") == ["mcp-local-hub/internal/cli.test"], "CLI package required")
        need(set(step) == keys, "unexpected native compiler step option")
    return {"run": name, "source": freeze["source_root"], "head": freeze["source"], "tools": request["tools"],
            "observed_files": sorted(pins), "environment": env, "steps": steps}


def bundle(root, role):
    """Return the descriptor expected by command_bundle_data, including every runtime payload file."""
    check(root)
    fixture = "private-serena-runtime-product.json" if role == "native" else "windows-canonical-command-test-fixture.json"
    identity = root / "mcphub-product/windows-product-identity.json"
    files = {"mcphub.exe": digest(root / "mcphub.exe")}
    check(root / "mcphub-product")
    for path in sorted((root / "mcphub-product").rglob("*")):
        if path.is_dir():
            check(path)
        else:
            files[path.relative_to(root).as_posix()] = digest(path)
    return {"bundle_root": str(root), "fixture": {"path": str(root / fixture), "sha256": digest(root / fixture)},
            "identity": {"path": str(identity), "sha256": digest(identity)}, "files": files}


def closed_command(row, step, run, configuration, job):
    """Check original command metadata only. No capture contents until the whole run closes."""
    name = step["name"]
    argv = list(step["argv"])
    if argv[0] in ("go", "git"):
        argv[0] = configuration["tools"][argv[0]]["path"]
    native, streams, proof = row["native"], row["io"], row["completion_receiving"]
    need(row["argv"] == argv and row["cwd"] == configuration["source"]
         and row["work_seconds"] == step["timeout"] and row["cleanup_seconds"] == 10
         and row["native_owner"] == job and row["quiescence_state"] == "complete"
         and type(row["original_pid"]) is int and row["original_pid"] > 0
         and type(row["exit_code"]) is type(native["direct_exit_code"]) is int
         and row["exit_code"] == native["direct_exit_code"] == 0
         and not any(k in row for k in ("error", "settlement_error", "capture_error", "worker_join_poll_error"))
         and all(row[k] is True for k in ("captures_measured", "command_success", "before_resume_entered",
                 "before_resume_returned", "original_owner_retained", "original_readers_retained", "original_readers_joined"))
         and all(row[k] is False for k in ("before_resume_deadline_exceeded", "timed_out",
                                           "work_deadline_exceeded", "cleanup_deadline_exceeded"))
         and all(native[k] is True for k in ("direct_reaped", "active_zero", "handles_closed"))
         and native["job_terminated"] is False and native["issues"] == []
         and proof["schema"] == "ordinary-original-native-io-completion-v1"
         and proof["lifecycle_state"] == "CLOSED" and proof["native"] == native and proof["io"] == streams
         and proof["stdin_mode"] == row["stdin_mode"] == "null"
         and proof["original_owner_retained"] is proof["original_readers_joined"] is True
         and set(streams) == {"stdout", "stderr"}, "unreceived native command " + name)
    joins = row["worker_join_observations"]
    need(len(joins) == 2 and {j["name"] for j in joins} == {name + "-" + side for side in streams},
         "original readers differ")
    closed = ("worker_complete", "eof", "pipe_close_returned", "capture_close_returned")
    for worker in joins:
        need(worker["joined"] is True and worker["alive_after"] is False and worker["join_error_count"] == 0
             and all(worker["stream_after"][k] is True for k in closed), "reader not joined")
    for side, state in streams.items():
        need(row[side] == str(run / f"{name}.{side}.txt")
             and all(state[k] is True for k in ("acquired", "worker_started", *closed))
             and state["error"] is state["limit_bytes"] is None and state["limit_exceeded"] is False
             and 0 <= state["bytes_seen"] == state["bytes_stored"], "incomplete original stream")


def receive_run(root, config, expected_config_sha256, expected_outer_sha256, pins):
    """Require this parent's closed result before opening the original receipt and then its captures."""
    run = root / config["run"]
    outer = json.loads(read({"path": str(run / "root-receiving.json"), "sha256": expected_outer_sha256}))
    need(type(outer["controller_exit_code"]) is int and outer["controller_exit_code"] == 0
         and outer["original_controller_reaped"] is True and outer["controller_capture_handles_closed"] is True,
         "native compiler has not closed successfully")
    need(sha(encode(config)) == digest(root / (config["run"] + ".json")) == expected_config_sha256,
         "different native configuration")
    receipt = json.loads(read({"path": str(run / "receipt.json"), "sha256": outer["receipt_sha256"]}))
    steps = [{"name": "head", "argv": ["git", "rev-parse", "HEAD"], "timeout": 30}, *config["steps"]]
    states = [{"name": step["name"], "state": "complete", "reason": "", "direct_exit_known": True} for step in steps]
    job = str(root / "windows_job.py")
    need(receipt["status"] == "PASS" and receipt["config_sha256"] == expected_config_sha256
         and receipt["source"] == config["source"] and receipt["expected_head"] == config["head"]
         and receipt["guard_sha256"] == pins[str(root / "guard-custody.py")]
         and receipt["steps_received"] == [s["name"] for s in config["steps"]]
         and receipt["command_quiescence"] == {"complete": True, "commands": states}
         and len(receipt["commands"]) == len(steps) and config["observed_files"] == sorted(pins)
         and receipt["step_inputs"] == [{"name": s["name"], "files": pins} for s in config["steps"]],
         "unexpected compiler command, input or final status")
    for row, step in zip(receipt["commands"], steps, strict=True):
        closed_command(row, step, run, config, {"path": job, "sha256": pins[job]})
    captures = {}
    for row in receipt["commands"]:
        for side, state in row["io"].items():
            path = Path(row[side])
            need(digest(path) == row[side + "_sha256"] and path.stat().st_size == state["bytes_stored"],
                 "closed capture changed: " + str(path))
            captures[str(path)] = row[side + "_sha256"]
    need(contents(run / "head.stdout.txt").decode("utf-8-sig").strip() == config["head"], "wrong checkout")
    return {"run": config["run"], "closed": True, "config_sha256": expected_config_sha256,
            "outer_sha256": expected_outer_sha256, "receipt_sha256": outer["receipt_sha256"],
            "commands": len(steps), "captures": captures}
