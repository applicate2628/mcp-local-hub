"""Create a new test overlay; change only its DLL constant after a fresh build.

This data-only tool does not build, load, validate or execute the DLL. Its supplied
--dll-sha256 must come from the same scope's successfully received fresh build.
The published original candidate is read only; an existing output is refused.
"""
import argparse
import hashlib
import json
import stat
from pathlib import Path

CANDIDATE_SHA = "4a3bd69e328a0c534473e2925f67ce5529db137066f1d948aab6cdefdd07a8a9"
OLD_DLL_SHA = "dfa87a10a39e9110cda735ae6a987bfa64b03446529072710723e9b6ea0dca56"
OLD_LINE = ('const rustAdoptionDLLSHA = "' + OLD_DLL_SHA + '"').encode("ascii")


def require(condition, message):
    if not condition:
        raise ValueError(message)


def ordinary(path, directory=False):
    info = path.lstat()
    require(not stat.S_ISLNK(info.st_mode) and not getattr(info, "st_file_attributes", 0) & 0x400,
            "symlink/reparse point: " + str(path))
    require(stat.S_ISDIR(info.st_mode) if directory else stat.S_ISREG(info.st_mode),
            "unexpected file kind: " + str(path))


def derive(candidate, dll_sha):
    require(len(candidate) == 20103 and hashlib.sha256(candidate).hexdigest() == CANDIDATE_SHA,
            "published candidate bytes differ")
    require(len(dll_sha) == 64 and set(dll_sha) <= set("0123456789abcdef"), "bad DLL SHA")
    require(candidate.count(OLD_LINE) == 1, "DLL constant is not unique")
    return candidate.replace(OLD_LINE, ('const rustAdoptionDLLSHA = "' + dll_sha + '"').encode("ascii"), 1)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--candidate", type=Path, required=True)
    parser.add_argument("--dll", type=Path, required=True)
    parser.add_argument("--dll-sha256", required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    for path in (args.candidate, args.dll, args.output):
        require(path.is_absolute(), "absolute paths required")
        for parent in reversed(path.parents):
            ordinary(parent, directory=True)
    ordinary(args.candidate)
    ordinary(args.dll)
    require(args.dll.name == "mcphub-owner.dll", "admitted DLL basename required")
    require(args.output.name == "zz_rust_adoption_stdio_consumer_windows_test.go", "overlay basename differs")
    dll_bytes = args.dll.read_bytes()
    require(hashlib.sha256(dll_bytes).hexdigest() == args.dll_sha256, "fresh DLL bytes differ from supplied pin")
    candidate = args.candidate.read_bytes()
    output = derive(candidate, args.dll_sha256)
    with args.output.open("xb") as stream:
        stream.write(output)
    require(args.output.read_bytes() == output, "overlay write/readback differs")
    print(json.dumps({"schema": "c-clock-fresh-dll-overlay-binding-v1", "status": "PASS",
        "published_candidate_sha256": CANDIDATE_SHA,
        "historical_dll_sha256": OLD_DLL_SHA, "fresh_dll_sha256": args.dll_sha256,
        "fresh_dll_bytes": len(dll_bytes), "derivative": args.dll_sha256 != OLD_DLL_SHA,
        "delta": "rustAdoptionDLLSHA constant only", "overlay_bytes": len(output),
        "overlay_sha256": hashlib.sha256(output).hexdigest(),
        "production_source_changed": False, "historical_results_reclassified": False,
        "native_build_or_execution_performed_by_this_tool": False}, sort_keys=True))


if __name__ == "__main__":
    main()
