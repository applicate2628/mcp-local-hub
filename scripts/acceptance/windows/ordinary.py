"""Prepare or receive A's ordinary Windows package with the existing native compiler."""
import argparse
import base64
from copy import deepcopy
import json
import os
from pathlib import Path
import runpy
import struct
import sys

HERE = Path(__file__).absolute().parent
C = runpy.run_path(str(HERE / "current.py"))
N = C["N"]
read, need, sha, encode = (C[k] for k in ("read", "require", "sha", "encode"))
LAUNCHER = "mcphub.exe"
PRODUCT = "mcphub-product/mcphub.exe"
IDENTITY = "mcphub-product/windows-product-identity.json"


def ordinary_config(request, root, plan, pins):
    """Use the reviewed native steps, changing the output role and removing only its test switch."""
    original = plan["configs"]["build-native"]
    steps = deepcopy(original["steps"])
    validate, build, product, launcher, _ = steps
    args = build["argv"]
    output = args.index("-OutputDirectory") + 1
    need(args[output] == str(root / "native") and "-CurrentWindowsPackage" in args
         and args[-1] == "-CurrentStateIsolatedTestProduct" and "-CanonicalEntryCommandTestProduct" not in args,
         "expected the current state-isolated native build")
    args.pop()
    args[output] = str(root / "ordinary")
    for info, relative in ((product, PRODUCT), (launcher, LAUNCHER)):
        need(info["argv"][-1] == str(root / "native" / relative), "unexpected native image path")
        info["argv"][-1] = str(root / "ordinary" / relative)
    for step in (validate, build, product, launcher):
        step["name"] = step["name"].replace("current-native", "ordinary")
    return N["config"](request, root, "build-ordinary", steps, original["environment"], pins)


def check_image(image, info, package, subsystem, registry, epoch):
    settings = {item["Key"]: item.get("Value", "") for item in info["Settings"]}
    need(info["Path"] == "mcp-local-hub/cmd/" + package and info["GoVersion"] == "go1.27.5"
         and len(settings) == len(info["Settings"]) and "-tags" not in settings and "-ldflags" not in settings
         and {"-buildmode": "exe", "-compiler": "gc", "-trimpath": "true", "GOOS": "windows",
              "GOARCH": "amd64", "GOAMD64": "v1", "CGO_ENABLED": "0"}.items() <= settings.items(),
         "unexpected ordinary Go image " + package)
    offset = struct.unpack_from("<I", image, 60)[0]
    need(image[:2] == b"MZ" and image[offset:offset+4] == b"PE\0\0"
         and struct.unpack_from("<H", image, offset + 4)[0] == 0x8664
         and struct.unpack_from("<H", image, offset + 24)[0] == 0x20b
         and struct.unpack_from("<H", image, offset + 24 + 68)[0] == subsystem
         and image.count(registry) == 1 and image.count(epoch.encode("ascii")) == (1 if subsystem == 2 else 0),
         "ordinary PE, registry or source epoch differs for " + package)


def package_files(directory, request, current, run, commit):
    """The launcher, Product and identity are new. Every runtime leaf must match the received native package."""
    N["check"](directory)
    issued = current["command_product"]["current_native"]["files"]
    registry_pin = current["command_product"]["registry"]
    need(registry_pin["path"] == str(Path(request["export"]) / "windows-product-artifacts.json"),
         "unexpected current registry path")
    registry = read(registry_pin)
    need(json.loads(registry)["schemaVersion"] == 4, "ordinary package requires the V4 registry")
    roles = {PRODUCT: ("product", "mcphub", 2), LAUNCHER: ("launcher", "mcphub-launcher", 3)}
    files, identity = {}, None
    for path in directory.rglob("*"):
        if path.is_dir():
            N["check"](path)
            continue
        name = path.relative_to(directory).as_posix()
        need(name in issued, "unexpected ordinary package file " + name)
        N["check"](path, file=True)
        with path.open("rb") as stream:
            before = os.fstat(stream.fileno())
            data = stream.read(before.st_size + 1)
            after = os.fstat(stream.fileno())
        need(len(data) == before.st_size and all(os.path.samestat(before, st)
             and before.st_size == st.st_size and before.st_mtime_ns == st.st_mtime_ns
             for st in (after, path.lstat())), "ordinary package changed while reading " + name)
        files[name] = sha(data)
        if name in roles:
            role, package, subsystem = roles[name]
            info = json.loads(C["read_file"](run / f"information-ordinary-{role}.stdout.txt"))
            check_image(data, info, package, subsystem, base64.b64encode(registry), request["source_epoch"])
        elif name == IDENTITY:
            identity = json.loads(data)
        else:
            need(files[name] == issued[name], "ordinary runtime differs at " + name)
    need(files.keys() == issued.keys() and {LAUNCHER, PRODUCT, IDENTITY} <= files.keys(),
         "ordinary file set differs from current native package")
    need(identity == {"schema": "windows-product-identity-v2", "role": "product", "filename": "mcphub.exe",
                      "subsystem": 2, "machine": 0x8664, "version": request["release_version"],
                      "commit": commit,
                      "build_date": request["release_build_date"], "source_epoch": request["source_epoch"],
                      "sha256": files[PRODUCT], "launcher_sha256": files[LAUNCHER],
                      "runtime_payload_path": "runtime-payload.json",
                      "runtime_payload_sha256": files["mcphub-product/runtime-payload.json"]},
         "ordinary identity differs from the built package")
    return files


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("prepare", "receive"))
    parser.add_argument("--inputs", type=Path, required=True)
    parser.add_argument("--request", type=Path, required=True)
    parser.add_argument("--request-sha256", required=True)
    parser.add_argument("--current-inputs-sha256", required=True)
    parser.add_argument("--reviewed-candidate-sha256")
    parser.add_argument("--parent-sha256")
    args = parser.parse_args()
    need(os.name == "nt" and sys.flags.isolated and sys.flags.no_site and sys.dont_write_bytecode,
         "use isolated Windows Python -I -S -B")
    root = args.inputs / "native_compiler"
    request_pin = {"path": str(args.request), "sha256": args.request_sha256}
    request, plan = C["compose"](json.loads(read(request_pin)), args.inputs, args.request_sha256)
    current_pin = {"path": str(root / "current-inputs.json"), "sha256": args.current_inputs_sha256}
    current = json.loads(read(current_pin))
    plan_pin = C["pair"](root / "current-plan.json")
    need(plan_pin["sha256"] == sha(encode(plan)) == current["input_files"][plan_pin["path"]],
         "current compiler plan differs from received inputs")
    pins = dict(plan["input_files"])
    for pair in (current_pin, plan_pin, request_pin, C["pair"](HERE / "ordinary.py")):
        pins[pair["path"]] = pair["sha256"]
    cfg = ordinary_config(request, root, plan, pins)
    candidate = encode({"config": cfg, "input_files": pins})
    if args.action == "prepare" and not args.reviewed_candidate_sha256:
        print(candidate.decode())
        print(json.dumps({"candidate_sha256": sha(candidate), "commands_started": False}))
        return
    need(sha(candidate) == args.reviewed_candidate_sha256, "ordinary candidate changed")
    run, directory = root / cfg["run"], root / "ordinary"
    if args.action == "prepare":
        need(not os.path.lexists(run) and not os.path.lexists(directory), "ordinary output must be fresh")
        C["store"](root / "build-ordinary.json", encode(cfg))
        print(json.dumps({"config_sha256": sha(encode(cfg)), "commands_started": False}))
        return
    closed = N["receive_run"](root, cfg, sha(encode(cfg)), args.parent_sha256, pins)
    need(closed["commands"] == 6 and not C["read_file"](run / "source-status.stdout.txt"), "unclean ordinary build")
    freeze = json.loads(read(request["source_context"]))
    source = {"source_epoch": request["source_epoch"], "source_snapshot_sha256": freeze["publisher_snapshot"]["sha256"],
              "file_count": freeze["tracked_files"]}
    validation = json.loads(C["read_file"](run / "validate-ordinary.stdout.txt"))
    log = C["read_file"](run / "build-ordinary.stdout.txt").decode("utf-8-sig")
    need(validation == {"schema": "windows-publisher-source-input-v1", **source}
         and [json.loads(row.split("=", 1)[1]) for row in log.splitlines() if row.startswith("publisherSource=")] == [source]
         and "Complete canonical entry-set build observation passed" in log, "ordinary publisher evidence differs")
    files = package_files(directory, request, current, run, cfg["head"])
    result = root / "ordinary-build-receiving.json"
    C["store"](result, encode({"schema": "ordinary-windows-package-v1", "source_commit": cfg["head"],
                               "source_tree": freeze["tree"], "publisher": source, "current_inputs": current_pin,
                               "candidate_sha256": sha(candidate), "closed": closed, "package": str(directory),
                               "files": files, "installed_lifecycle": "NOT_RUN"}))
    print(json.dumps({"ordinary": C["pair"](result), "files": len(files), "installed_lifecycle": "NOT_RUN"}))


if __name__ == "__main__":
    main()
