"""PROPOSED/NOT_EXECUTED: restore one owned source resource after independent physical receiving."""
import sys
sys.dont_write_bytecode = True
import argparse, importlib.util, json, os, runpy
from pathlib import Path

MANIFEST_SHA = "00ffce2f2293d57693b67164c44ef9579d2482c6375173cf069f39bc8bf8ebd9"
MAIN_SHA = "6cb2bf37057708f5300299aee5ac2cc9ccac52bfe4e32cdab5304d50ef6051ae"
COMMIT = "779a35300425edfe93560da2ca352ac4f2749a3b"
TREE = "eb9ab11709c58c17294565ffbb96f60903c36928"
RESOURCE_SHA = "be1f8b18989f943b811c4f6f95ec1a819931386687c46f416e30fa5f3eba045e"

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--work-root", required=True)
    parser.add_argument("--workflow", required=True)
    parser.add_argument("--receiving", required=True)
    parser.add_argument("--receiving-sha256", required=True)
    args = parser.parse_args()
    work = Path(args.work_root)
    full = work / "inputs/full"
    original_run = work / "runs/a15-full-v1"
    prepare = runpy.run_path(str(Path(args.workflow) / "prepare.py"))
    read, require = prepare["read"], prepare["require"]
    received_pin = {"path": args.receiving, "sha256": args.receiving_sha256}
    received = json.loads(read(received_pin))
    main_pin = {"path": str(original_run / "receipt.json"), "sha256": MAIN_SHA}
    require(received.get("classification") == "FAIL/CLOSED"
        and received.get("physical_complete") is True and received.get("qualification_passed") is False
        and received.get("controls", {}).get("main") == main_pin
        and received.get("source_commit") == COMMIT and received.get("source_tree") == TREE,
        "independently accepted exact original physical closure is required")
    original = json.loads(read(main_pin))
    manifest = json.loads(read({"path": str(full / "runtime-prepared-v1/runtime-manifest.json"),
                                "sha256": MANIFEST_SHA}))
    path = full / "runtime-prepared-v1/primitives_successor.py"
    raw = read({"path": str(path), "sha256": manifest["files"][path.name]})
    spec = importlib.util.spec_from_file_location("original_resource_restoration_primitives", path)
    part = importlib.util.module_from_spec(spec)
    exec(compile(raw, str(path), "exec"), part.__dict__)
    core = part.core
    resource = part.RESOURCES[part.CLI]
    relative = resource.relative_to(core.REPO).as_posix()
    before = original["source_before"]
    expected_pin = original["marked_receiver_source"]["resource"]
    require(resource == core.REPO / "internal/cli/zz_qualified_cli_versioninfo_windows_amd64.syso"
        and original.get("retained_source_resource", {}).get("path") == str(resource)
        and expected_pin == core.CFG["command_product"]["compiler_resource"]
        and expected_pin["sha256"] == RESOURCE_SHA
        and before["head"] == COMMIT and len(before["files"]) == 3658 and relative not in before["files"],
        "original owned resource or source-before map differs")
    require(core.sha(core.ordinary(resource, False)) == RESOURCE_SHA, "owned source resource changed")
    root = core.private_run("a15-resource-restore-v1")
    env = dict(os.environ)
    for key, child in (("TEMP", "tmp"), ("TMP", "tmp"), ("TMPDIR", "tmp"),
                       ("GOTMPDIR", "tmp"), ("USERPROFILE", "profile"),
                       ("APPDATA", "appdata"), ("LOCALAPPDATA", "localappdata")):
        directory = root / child
        directory.mkdir(exist_ok=True)
        env[key] = str(directory)
    run = core.Run(root, env)
    run.receipt.update(schema="owned-source-resource-restoration-v1",
        original_main=main_pin, original_physical_receiving=received_pin,
        original_verdict_unchanged=True, full_acceptance_qualification_transferred=False)
    try:
        observed_before = core.source_snapshot(run, "before-restoration")
        files = dict(observed_before["files"])
        if relative in files:
            require(files.pop(relative) == RESOURCE_SHA, "unexpected indexed resource bytes")
        require(observed_before["head"] == before["head"] and files == before["files"],
                "other source bytes changed before resource restoration")
        part.restore_resource(run, resource, RESOURCE_SHA)
        after = core.source_snapshot(run, "after-restoration")
        require(after == before and not os.path.lexists(resource), "source restoration differs from exact original map")
        require(json.loads(read(main_pin)) == original and json.loads(read(received_pin)) == received,
                "original receiving controls changed during restoration")
        run.receipt.update(source_restored=True, restored_source_file_count=len(after["files"]),
            source_commit=COMMIT, source_tree=TREE,
            commands_quiescent=run.commands_quiescent(), command_quiescence=run.quiescence_snapshot())
        require(run.commands_quiescent(), "restoration native reads remain unclosed")
        run.finish("PASS")
        return 0
    except BaseException as error:
        run.receipt.update(commands_quiescent=run.commands_quiescent(),
                           command_quiescence=run.quiescence_snapshot())
        run.finish("FAIL", error)
        if not run.commands_quiescent():
            run.retain_failed_full_workers(True)
        raise

if __name__ == "__main__":
    raise SystemExit(main())
