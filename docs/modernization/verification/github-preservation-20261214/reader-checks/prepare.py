"""Prepare guarded Windows measurements. No process is started by this file."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import sys

HERE = Path(__file__).resolve().parent
C = "a38a4f6deecfb91f8837638cec208501bcca7585"
CURRENT_C = "763bb047bd0bfff442351b95b9f13a0a52ce273c"
CURRENT_TEST = "1994ae577d7473ff732b9535aa0957d267a9bd8017e4a85a2e58b8ddadc9e300"
READER = "09dbdc7b63241a77854de9e3889a4421fd81c552"
HOST = "comparison_stdio_windows_test.go"
NEW_TEST = "bed9b2d0019ddef2b4b9c70c8feae6d12ca72bc4ef373befdf3ff76f7c6bd053"
BRIDGE = "35397987f5723a240c9ca094f63731f28a18dee7551e3a8a51e5c583821ac09f"
ROOT_WAIT = Path("experiments/rust-process-owner")


def require(ok, reason):
    if not ok:
        raise ValueError(reason)


def sha(path):
    with Path(path).open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def read(path):
    return json.loads(path.read_bytes())


def put(path, data):
    with path.open("xb") as stream:
        stream.write(data)


def save(path, value):
    put(path, (json.dumps(value, indent=2, sort_keys=True) + "\n").encode())


def step(name, *args, timeout=360, markers=()):
    return dict(name=name, argv=list(map(str, args)), timeout=timeout, stdout_contains=list(markers))


def reader_inputs(src, out, cargo):
    for name in ("main.go", "main.rs"):
        shutil.copyfile(HERE / (name + ".in"), out / name)
    target = src / "cmd/reader-comparison/main.go"
    require(not target.exists(), "overlay would replace a real command")
    save(out / "overlay.json", {"Replace": {str(target): str(out / "main.go")}})
    crate = src / "experiments/rust-anchored-read"
    require("'" not in crate.as_posix(), "use a path without a single quote")
    manifest = f"""[package]
name = 'reader-sample'
version = '0.0.0'
edition = '2021'
publish = false
[[bin]]
name = 'reader-sample'
path = 'main.rs'
[dependencies]
mcphub-anchored-read-spike = {{ path = '{crate.as_posix()}' }}
sha2 = '=0.10.9'
"""
    # The local caller adds one package. All transitive resolutions stay locked.
    caller = """
[[package]]
name = 'reader-sample'
version = '0.0.0'
dependencies = [
 'mcphub-anchored-read-spike',
 'sha2',
]
"""
    put(out / "Cargo.toml", manifest.encode())
    put(out / "Cargo.lock", (crate / "Cargo.lock").read_bytes() + caller.encode())
    state = out / "fixture/state"
    state.mkdir(parents=True)
    for size, name in ((4096, "4096"), (1048576, "1048576"), (1048577, "oversize")):
        put(state / (name + ".bin"), (bytes(range(256)) * ((size + 255) // 256))[:size])
    return [
        step("go-caller", "go", "build", "-mod=readonly", "-buildvcs=false",
             "-overlay=" + str(out / "overlay.json"), "-o", out / "go.exe", "./cmd/reader-comparison"),
        step("rust-caller", cargo, "build", "--manifest-path", out / "Cargo.toml",
             "--locked", "--offline", "--release"),
    ]


def process_inputs(src, out, cargo, c4, manifest, env, head):
    ffi = src / ROOT_WAIT / "ffi/go"
    require(sha(ffi / "bridge_windows.go") == BRIDGE, "use the current bridge")
    pins = {}
    for row in read(manifest)["postimages"]:
        rel = row["repo_path"]
        if rel.endswith("/bridge_windows.go"):
            continue
        path = c4 / rel
        require(path.resolve().is_relative_to(c4), "postimage outside C4")
        expected = NEW_TEST if rel == "internal/daemon/" + HOST else row["sha256"]
        require(sha(path) == expected, "unexpected C4 postimage " + rel)
        pins[rel] = path
    require(len(pins) == 12, "C4 input count")
    if head == CURRENT_C:
        historical = pins["internal/daemon/" + HOST].read_bytes()
        old = ('const comparisonSourceCommit = "' + C + '"').encode()
        new = ('const comparisonSourceCommit = "' + CURRENT_C + '"').encode()
        require(historical.count(old) == 1, "one historical comparison identity is required")
        current = out / HOST
        put(current, historical.replace(old, new))
        require(sha(current) == CURRENT_TEST, "unexpected current comparison measurement")
        pins["internal/daemon/" + HOST] = current
    overlay = {str(src / name): str(path) for name, path in pins.items()
               if name.endswith(".go") and (not name.endswith("_test.go") or path.name == HOST)}
    require(len(overlay) == 8, "Go overlay count")
    save(out / "overlay.json", {"Replace": overlay})
    work = out / "compare.work"
    modules = [Path(os.path.relpath(p, out)).as_posix() for p in (src, ffi)]
    put(work, ("go 1.27.3\n\nuse (\n" + "".join("\t" + json.dumps(m) + "\n" for m in modules) + ")\n").encode())
    env.update(GOWORK=str(work), CGO_ENABLED="1", GODEBUG="asynctimerchan=0")

    # The comparison DLL has exactly two overlay inputs. The current tree owns the rest.
    for name in ("Cargo.toml", "Cargo.lock", "src", "ffi/Cargo.toml", "ffi/Cargo.lock",
                 "ffi/src", "ffi/include"):
        item = src / ROOT_WAIT / name
        for p in ([item] if item.is_file() else item.rglob("*")):
            if p.is_file():
                dst = out / "dll" / p.relative_to(src / ROOT_WAIT)
                dst.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(pins.get(p.relative_to(src).as_posix(), p), dst)

    steps = [step("dll", cargo, "build", "--manifest-path", out / "dll/ffi/Cargo.toml",
                  "--offline", "--locked", "--target", "x86_64-pc-windows-msvc",
                  "--release", "--features", "comparison-root-wait")]
    for arm in ("helper", "go", "rust"):
        args = ["go", "test", "-c", "-buildvcs=false", "-mod=readonly", "-p=2"]
        if arm != "helper":
            args.extend(["-tags=c631_compare" + (",c631_rust_arm" if arm == "rust" else ""),
                         "-ldflags=-X mcp-local-hub/internal/buildinfo.commit=" + head,
                         "-overlay=" + str(out / "overlay.json")])
        image = out / "images" / arm / ("helper.exe" if arm == "helper" else "mcphub.exe")
        image.parent.mkdir(parents=True)
        steps.append(step("build-" + arm, *args, "-o", image, "./internal/daemon"))
    return steps, list(pins.values())


def prepare(args):
    src, out = args.source.resolve(), args.output.resolve()
    require(not out.is_relative_to(src) and not out.is_relative_to(HERE), "use a separate output")
    require(out.drive.upper() != "C:", "keep temporary data off the system drive")
    owner = args.owner.resolve()
    require(all(path.is_dir() for path in (src, owner, args.proxy, args.cargo_home)), "missing input")
    require(all(path.is_file() for path in (args.git, args.go, args.cargo)), "missing compiler")
    out.mkdir()
    controllers = ("guard-custody.py", "windows_job.py", "run_wave_commands_v2.py")
    for name in controllers:
        shutil.copyfile(owner / name, out / name)
    tools = {k: dict(path=str(p.resolve()), sha256=sha(p)) for k, p in (("go", args.go), ("git", args.git))}
    env = dict(CARGO_HOME=str(args.cargo_home.resolve()), CARGO_TARGET_DIR=str(out / "target"),
               GOPROXY=args.proxy.resolve().as_uri(), GOSUMDB="off", GOMAXPROCS="2", GOWORK="off",
               GOTOOLCHAIN="local", GOFLAGS="-mod=readonly", CGO_ENABLED="0", GOOS="windows",
               GOARCH="amd64", RUSTFLAGS="", GIT_TERMINAL_PROMPT="0", GIT_NO_LAZY_FETCH="1")
    observed = [args.cargo.resolve(), src / "go.mod", src / "go.sum"]
    head = READER if args.kind == "reader" else args.process_commit
    if head == READER:
        steps = reader_inputs(src, out, args.cargo.resolve())
        observed.extend((src / "experiments/rust-anchored-read/src").glob("*.rs"))
        observed.extend((src / "internal/api").glob("state_read*.go"))
    else:
        require(args.c4 and args.cc and args.cc.is_file(), "C needs --c4 and --cc")
        env["CC"] = str(args.cc.resolve())
        steps, images = process_inputs(src, out, args.cargo.resolve(), args.c4.resolve(),
                                       args.verification, env, head)
        observed.extend([*images, args.cc.resolve(), src / ROOT_WAIT / "ffi/go/bridge_windows.go"])
    observed.extend(p for p in out.rglob("*") if p.is_file())
    check = ("git", "diff", "--exit-code", head, "--")
    plan = dict(head=head, source=str(src), run="build", environment=env, tools=tools,
                steps=[step("source-before", *check), *steps, step("source-after", *check)],
                observed_files=sorted(set(map(str, observed))))
    save(out / "build.json", plan)


def closed(out, name):
    root = out / name
    terminal = read(root / "root-receiving.json")
    require(terminal["original_controller_reaped"] and terminal["controller_capture_handles_closed"]
            and terminal["controller_exit_code"] == 0 and sha(root / "receipt.json") == terminal["receipt_sha256"],
            "original command owner is unavailable or failed")
    plan = read(out / (name + ".json"))
    result = read(root / "receipt.json")
    require(result["status"] == "PASS" and result["config_sha256"] == sha(out / (name + ".json"))
            and result["expected_head"] == plan["head"]
            and Path(plan["run"]) in (Path(name), root), "changed request")
    require(len(result["commands"]) == len(plan["steps"]) + 1, "missing command")
    for cmd in result["commands"]:
        native = cmd["native"]
        require(cmd["command_success"] and cmd["exit_code"] == 0 and cmd["original_readers_joined"]
                and cmd["quiescence_state"] == "complete" and native["direct_reaped"]
                and native["active_zero"] and native["handles_closed"]
                and not native["issues"] and not native["job_terminated"], "incomplete command")
        for side in ("stdout", "stderr"):
            p, io = Path(cmd[side]), cmd["io"][side]
            require(p.parent == root and io["eof"] and io["worker_complete"] and not io["error"]
                    and io["capture_close_returned"] and io["pipe_close_returned"]
                    and p.stat().st_size == io["bytes_seen"] == io["bytes_stored"]
                    and sha(p) == cmd[side + "_sha256"], "capture mismatch")
    pins = {f: sha(Path(plan["source"]) / f) for f in plan["observed_files"]}
    require(len(result["step_inputs"]) == len(plan["steps"])
            and all(x["files"] == pins for x in result["step_inputs"]), "changed inputs")
    return plan


def samples(out):
    plan = closed(out, "build")
    plan["environment"]["GOPROXY"] = "off"
    plan["observed_files"] = [str(out / name) for name in
                              ("run_wave_commands_v2.py", "guard-custody.py", "windows_job.py", "overlay.json")]
    plan["observed_files"].extend(str(out / path) for path in ("build.json", "build/receipt.json"))
    if plan["head"] == READER:
        executables = {"go": out / "go.exe", "rust": out / "target/release/reader-sample.exe"}
        plan["observed_files"].extend(map(str, executables.values()))
        plan["observed_files"].extend(map(str, sorted((out / "fixture/state").glob("*.bin"))))
        steps = []
        for size, order in ((4096, ("go", "rust", "rust", "go")), (1048576, ("rust", "go", "go", "rust"))):
            for i, arm in enumerate(order, 1):
                steps.append(step(f"case-{size}-{i}-{arm}", executables[arm], out / "fixture", size,
                                  timeout=40, markers=[f"ok {arm} {size} "]))
        plan.update(run="series", steps=[plan["steps"][0], *steps, plan["steps"][-1]])
        save(out / "series.json", plan)
        return

    require(plan["head"] in (C, CURRENT_C), "unknown process revision")
    helper = out / "images/helper/helper.exe"
    dll = out / "target/x86_64-pc-windows-msvc/release/mcphub_owner_ffi_spike.dll"
    images = {arm: out / "images" / arm / "mcphub.exe" for arm in ("go", "rust")}
    plan["observed_files"].extend(map(str, [helper, dll, *images.values()]))
    for index, arm in enumerate(("go", "rust", "rust", "go"), 1):
        name = f"{index:02}-{arm}"
        cases = out / ("cases-" + name)
        cases.mkdir()
        plan["environment"].update(
            MCPHUB_RUST_ADOPTION="1", MCPHUB_RUST_ADOPTION_ARM=arm,
            MCPHUB_RUST_ADOPTION_ROOT=str(cases), MCPHUB_RX02_FFI_DLL=str(dll),
            MCPHUB_RUST_ADOPTION_DLL_SHA256=sha(dll), MCPHUB_RUST_ADOPTION_HELPER=str(helper),
            MCPHUB_RUST_ADOPTION_HELPER_SHA256=sha(helper))
        host = step("original-host", images[arm], "-test.run=^TestRustAdoptionStdioConsumer$",
                    "-test.v=true", "-test.count=1", "-test.timeout=180s", timeout=190,
                    markers=["--- PASS: TestRustAdoptionStdioConsumer",
                             "RUST_ADOPTION_RECEIPT ", "RUST_ADOPTION_CLOCK_DIAGNOSTIC "])
        plan.update(run=name, steps=[plan["steps"][0], host, plan["steps"][-1]])
        save(out / (name + ".json"), plan)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    modes = parser.add_subparsers(required=True, dest="mode")
    build = modes.add_parser("prepare")
    build.add_argument("kind", choices=("reader", "process"))
    for key in ("source", "output", "owner", "proxy", "cargo-home", "cargo", "go", "git"):
        build.add_argument("--" + key, type=Path, required=True)
    build.add_argument("--process-commit", choices=(C, CURRENT_C), default=C,
                       help="explicit process composition; the historical recipe remains the default")
    build.add_argument("--cc", type=Path)
    build.add_argument("--c4", type=Path)
    build.add_argument("--verification", type=Path, default=HERE.parent / "c-source/verification.json")
    mode = modes.add_parser("samples")
    mode.add_argument("--output", type=Path, required=True)
    check = modes.add_parser("check")
    check.add_argument("--output", type=Path, required=True)
    check.add_argument("name", choices=("build", "series", "01-go", "02-rust", "03-rust", "04-go"))
    args = parser.parse_args()
    require(os.name == "nt" and sys.flags.isolated and sys.flags.no_site and sys.dont_write_bytecode,
            "use Windows Python with -I -S -B")
    if args.mode == "prepare":
        prepare(args)
    elif args.mode == "samples":
        samples(args.output.resolve())
    else:
        closed(args.output.resolve(), args.name)
        print("Original commands and captures verified", args.name)


if __name__ == "__main__":
    main()
