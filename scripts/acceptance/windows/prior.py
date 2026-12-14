"""Prepare three prior A compiler plans or receive their closed results. Never starts a compiler."""
import argparse
import json
import os
from pathlib import Path
import runpy
import struct
import sys

HERE = Path(__file__).absolute().parent
N = runpy.run_path(str(HERE / "native_roles.py"))
P, check, contents, digest, sha, encode, read, need = (N[k] for k in
    ("P", "check", "contents", "digest", "sha", "encode", "read", "need"))
HEAD = "d113f5594d9f58ccd897385cee9beb9354d7a31b"
TREE = "9a30b30d2880675e0f07f2523b611e191bcf19b9"
COUNT = 3647
ROLES = ("native", "default", "tagged")
PROBE = """import json, subprocess, sys
git, source, head, tree = sys.argv[1:]
def query(*args):
    return subprocess.check_output([git, "--no-optional-locks", "-C", source, *args], timeout=60)
if (query("rev-parse", "HEAD").decode().strip() != head
        or query("rev-parse", "HEAD^{tree}").decode().strip() != tree
        or query("status", "--porcelain=v1", "--untracked-files=all")):
    raise RuntimeError("prior source or status changed")
print(json.dumps({"head":head, "tree":tree, "clean":True}))
"""


def steps(request, role, output, checkout):
    tools = request["tools"]
    probe = [tools["python"]["path"], "-I", "-S", "-B", "-c", PROBE,
             tools["git"]["path"], checkout, HEAD, TREE]
    return [{"name": name, "argv": argv, "timeout": seconds} for name, argv, seconds in (
        ("source-before", probe, 90),
        ("verify-source", N["validate_argv"](request), 900),
        ("build-" + role, N["build_argv"](request, role, output), 900),
        ("build-information", ["go", "version", "-m", str(output / "mcphub-product/mcphub.exe")], 60),
        ("source-after", probe, 90),
    )]


def compose(request, request_pin, root):
    freeze = json.loads(read(request["source_context"]))
    need((freeze["source"], freeze["tree"], freeze["tracked_files"]) == (HEAD, TREE, COUNT),
         "use the reviewed prior checkout for the native, default and tagged roles")
    need(Path(request["tools"]["python"]["path"]) == Path(sys.executable), "use the pinned Python")
    env, pins, files = N["native_inputs"](request, root)
    for name in ("prior.py", "native_roles.py", "prepare.py", "roles/bind.py", "runtime/receive_full_final_closed.py.in"):
        pins[str(HERE / name)] = digest(HERE / name)
    pins[request_pin["path"]] = request_pin["sha256"]
    configs = {}
    for role in ROLES:
        name = "build-" + role
        commands = steps(request, role, root / role, freeze["source_root"])
        config = N["config"](request, root, name, commands, env, pins)
        files[Path(name + ".json")] = encode(config)
        configs[role] = sha(files[Path(name + ".json")])
    plan = {"schema": "a-prior-compiler-plan-v1", "request": request_pin, "root": str(root),
            "head": HEAD, "tree": TREE, "source_epoch": request["source_epoch"], "source_files": COUNT,
            "publisher": freeze["publisher_snapshot"], "configs": configs, "observed_files": pins}
    files[Path("prior-plan.json")] = encode(plan)
    return plan, files


def pe_header(path, subsystem):
    with path.open("rb") as stream:
        need(stream.read(2) == b"MZ", "missing DOS signature")
        stream.seek(0x3c)
        offset, = struct.unpack("<I", stream.read(4))
        stream.seek(offset)
        need(stream.read(6) == b"PE\0\0\x64\x86", "expected Windows AMD64")
        stream.seek(offset + 24)
        need(stream.read(2) == b"\x0b\x02", "expected PE32+")
        stream.seek(offset + 24 + 68)
        need(struct.unpack("<H", stream.read(2))[0] == subsystem, "wrong executable subsystem")


def build_information(text, image, role):
    lines = text.splitlines()
    package = "mcp-local-hub/cmd/mcphub" if role == "native" else "mcp-local-hub/internal/cli.test"
    tags = [] if role == "default" else ["test_state_path_env"]
    need(lines[0] == str(image) + ": go1.27.5" and [line.strip() for line in lines
         if line.strip().startswith("path\t")] == ["path\t" + package], "actual prior build package differs")
    settings = {}
    for line in lines:
        if line.strip().startswith("build\t"):
            key, value = line.strip().split("\t", 1)[1].split("=", 1)
            need(key not in settings, "duplicate build setting")
            settings[key] = value
    expected = {"-buildmode": "exe", "-compiler": "gc", "-trimpath": "true", "CGO_ENABLED": "0",
                "GOARCH": "amd64", "GOOS": "windows", "GOAMD64": "v1"}
    need(all(settings.get(key) == value for key, value in expected.items())
         and settings.get("-tags", "") == ",".join(tags), "actual prior build flags differ")
    return package, tags


def bundle_reader(plan):
    # Reuse the exact V2 fixture / identity / file-set rules of the independent A receiver.
    values = {"SOURCE_REPR": plan["root"], "TASK_PATH_REPR": plan["root"], "BOUND_REPR": plan["root"],
              "RUNS_PATH_REPR": plan["root"], "RUN_NAME_REPR": "prior", "SOURCE_COMMIT": HEAD,
              "SOURCE_TREE": TREE, "SOURCE_FILE_COUNT": COUNT, "MANIFEST_SHA": sha(encode(plan)),
              "CONFIG_SHA_REPR": plan["request"]["sha256"]}
    data = P["render"]("receive_full_final_closed.py", values)
    namespace = {"__name__": "prior_bundle_data"}
    exec(compile(data, "receive_full_final_closed.py", "exec"), namespace)
    return namespace["command_bundle_data"]


def receive_role(root, role, request, source, receive_bundle):
    run, output = root / ("build-" + role), root / role

    def stdout(name):
        return contents(run / (name + ".stdout.txt")).decode("utf-8-sig")

    for key in ("source-before", "source-after"):
        need(json.loads(stdout(key)) == {"head": HEAD, "tree": TREE, "clean": True}, "prior checkout changed")
    need(json.loads(stdout("verify-source")) == source, "prior source validation differs")
    log = stdout("build-" + role)
    publisher = [json.loads(line.partition("=")[2]) for line in log.splitlines() if line.startswith("publisherSource=")]
    need(publisher == [{key: v for key, v in source.items() if key != "schema"}]
         and "Complete canonical entry-set build observation passed" in log, "publisher did not issue prior build")
    bundle = N["bundle"](output, role)
    files = {str(output / rel): value for rel, value in bundle["files"].items()}
    files[bundle["fixture"]["path"]] = bundle["fixture"]["sha256"]
    fixture, identity, _ = receive_bundle({"input_files": files}, bundle, fixture_name=Path(bundle["fixture"]["path"]).name)
    need(identity["commit"] == HEAD and identity["version"] == request["release_version"]
         and identity["build_date"] == request["release_build_date"] and identity["source_epoch"] == source["source_epoch"],
         "prior Product identity differs")
    image = output / "mcphub-product/mcphub.exe"
    pe_header(image, 2)
    pe_header(output / "mcphub.exe", 3)
    package, tags = build_information(stdout("build-information"), image, role)
    hashes = {"product": identity["sha256"], "launcher": identity["launcher_sha256"],
              "identity": bundle["identity"]["sha256"], "payload": identity["runtime_payload_sha256"]}
    result = {"fixture": bundle["fixture"]["path"], "fixture_sha256": bundle["fixture"]["sha256"],
              "product_package": package, "go_tags": tags, "build_id": fixture["entry_set"]["build_id"],
              "commit": HEAD, "source_epoch": source["source_epoch"], "build_date": identity["build_date"],
              "hashes": hashes}
    return result, bundle, files


def receive(root, reviewed, request_pin, closed):
    plan = json.loads(read({"path": str(root / "prior-plan.json"), "sha256": reviewed}))
    need(plan["root"] == str(root) and plan["request"] == request_pin and set(plan["configs"]) == set(ROLES),
         "different prior attempt")
    # Never inspect command receipts or the shared export until all three outer owners have returned.
    for role, expected in zip(ROLES, closed, strict=True):
        path = root / ("build-" + role) / "root-receiving.json"
        outer = json.loads(read({"path": str(path), "sha256": expected}))
        need(outer["original_controller_reaped"] is outer["controller_capture_handles_closed"] is True
             and outer["controller_exit_code"] == 0, "prior original controller did not close successfully")
    runs = []
    for role, expected in zip(ROLES, closed, strict=True):
        path = root / ("build-" + role + ".json")
        cfg = json.loads(read({"path": str(path), "sha256": plan["configs"][role]}))
        need(cfg["run"] == path.stem, "compiler config points at another run")
        runs.append(N["receive_run"](root, cfg, plan["configs"][role], expected, plan["observed_files"]))
    request = json.loads(read(request_pin))
    current, files = compose(request, request_pin, root)
    need(plan == current and all(contents(root / name) == raw for name, raw in files.items()), "prior plan drift")
    source = {"schema": "windows-publisher-source-input-v1", "source_snapshot_sha256": plan["publisher"]["sha256"],
              "source_epoch": plan["source_epoch"], "file_count": COUNT}
    receiver = bundle_reader(plan)
    roles, priors, inputs = {}, {}, {}
    for role in ROLES:
        roles[role], product, pins = receive_role(root, role, request, source, receiver)
        if role != "native":
            priors["state" if role == "tagged" else "default"] = product
            inputs.update(pins)
    commands = sum(row["commands"] for row in runs)
    captures = sum(len(row["captures"]) for row in runs)
    need(commands == 18 and captures == 36 and len({r["build_id"] for r in roles.values()}) == 3
         and len({r["hashes"]["payload"] for r in roles.values()}) == 1, "incomplete or inconsistent prior roles")
    result = {"schema": "a-current-native-build-receiving/2", "status": "PASS_SCOPED_THREE_STOCK_ROLES",
              "issues": [], "source_head": HEAD, "source_tree": TREE, "source_validation": source, "source_clean": True,
              "roles": roles, "runs": runs, "original_commands": commands, "captures_complete": captures,
              "plan_sha256": reviewed, "full_acceptance_pass": False, "installed_acceptance": False}
    proof = P["pin"](root / "prior-receiving.json", encode(result))
    inputs[proof["path"]] = proof["sha256"]
    projection = {"prior_receiving": proof, "prior_fixtures": priors, "input_files": inputs}
    for name, data in (("prior-receiving.json", result), ("prior-inputs.json", projection)):
        path = root / name
        raw = encode(data)
        with path.open("xb") as stream:
            stream.write(raw)
            stream.flush()
            os.fsync(stream.fileno())
        need(contents(path) == raw, "prior output readback mismatch")
    return P["pin"](root / "prior-inputs.json", encode(projection))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--request", type=Path, required=True)
    parser.add_argument("--request-sha256", required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--reviewed-plan-sha256")
    parser.add_argument("--closed-sha256", nargs=3, metavar=("NATIVE", "DEFAULT", "TAGGED"))
    args = parser.parse_args()
    need(os.name == "nt" and sys.flags.isolated and sys.flags.no_site and sys.dont_write_bytecode,
         "use isolated Windows Python -I -S -B")
    root, reviewed = args.output, args.reviewed_plan_sha256
    pair = {"path": str(args.request), "sha256": args.request_sha256}
    if args.closed_sha256:
        need(reviewed, "original reviewed plan hash required for receiving")
        print(json.dumps(receive(root, reviewed, pair, args.closed_sha256)))
        return
    need(not os.path.lexists(root), "use a new private prior output")
    request = json.loads(read(pair))
    plan, files = compose(request, pair, root)
    expected = sha(encode(plan))
    if reviewed is not None:
        need(reviewed == expected, "reviewed prior plan changed")
        P["publish"](root, files)
    print(json.dumps({"mode": "prepared" if reviewed else "preview", "plan_sha256": expected,
                      "configs": plan["configs"], "observed_files": len(plan["observed_files"]),
                      "commands": {role: json.loads(files[Path(f"build-{role}.json")])["steps"] for role in ROLES}},
                     indent=2))


if __name__ == "__main__":
    main()
