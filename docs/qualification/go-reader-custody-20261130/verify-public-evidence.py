"""Verify the saved public C627 packet; no repository/native commands or writes."""
from pathlib import Path
import hashlib
import json
import re

ROOT = Path(__file__).resolve().parent


def load(path):
    return json.loads((ROOT / path).read_bytes())


def identity(data):
    return {"bytes": len(data), "sha256": hashlib.sha256(data).hexdigest()}


def check(ok, message):
    if not ok:
        raise ValueError(message)


def closed(command):
    check(command["original_owner_retained"], "original owner lost")
    check(command["original_readers_retained"], "original readers lost")
    check(command["original_readers_joined"], "original readers not joined")
    check(not command["timed_out"], "timeout")
    check(not command["work_deadline_exceeded"], "work deadline exceeded")
    check(not command["cleanup_deadline_exceeded"], "cleanup deadline exceeded")
    native = command["native"]
    check(all(native[k] for k in ("direct_reaped", "active_zero", "handles_closed")), "native closure")
    check(not native["job_terminated"] and not native["issues"], "native termination/issues")
    check(command["completion_receiving"]["lifecycle_state"] == "CLOSED", "completion state")
    for stream in ("stdout", "stderr"):
        io = command["io"][stream]
        check(all(io[k] for k in ("acquired", "worker_started", "worker_complete", "eof", "pipe_close_returned", "capture_close_returned")), "stream closure")
        check(io["error"] is None and not io["limit_exceeded"], "stream error/truncation")
        check(io["bytes_seen"] == io["bytes_stored"], "incomplete capture")


index = load("artifact-index.json")
indexed = {row["path"] for row in index["files"]}
actual = {str(p.relative_to(ROOT)) for p in ROOT.rglob("*") if p.is_file() and p.name != "artifact-index.json"}
check(indexed == actual, "artifact set differs")
for row in index["files"]:
    path = ROOT / row["path"]
    check(path.resolve().is_relative_to(ROOT), "path escaped packet")
    data = path.read_bytes()
    check(identity(data) == {k: row[k] for k in ("bytes", "sha256")}, "artifact bytes: " + row["path"])
    check(hashlib.sha1(b"blob " + str(len(data)).encode() + b"\0" + data).hexdigest() == row["git_blob_sha1"], "blob: " + row["path"])

receiving = load("receiving.json")
check((receiving["exact_original_files"], receiving["exact_original_bytes"]) == (60, 394552), "original admission totals")
check(len(receiving["actual_tool_records"]) == 68, "transport record count")
captures = load("captures.json")["captures"]
check(len(captures) == 52, "capture count")
capture_map = {(r["campaign"], r["command_index"], r["stream"]): r for r in captures}
check(len(capture_map) == 52, "duplicate captures")
packets = {}
for label, count, expected in (("source_observation", 5, "FAIL_CLOSED"), ("materialize", 7, "PASS_CLOSED"), ("apply", 9, "PASS_CLOSED"), ("native", 5, "PASS_CLOSED")):
    packet = packets[label] = load("execution/" + label + ".json")
    commands = packet["receipt"]["commands"]
    check(len(commands) == count and packet["process_result"] == expected, "campaign outcome")
    exits = [command["exit_code"] for command in commands]
    check(exits == ([0] * (count - 1) + [128] if label == "source_observation" else [0] * count), "command outcomes")
    root = packet["control"]["root_receiving"]
    check(root["original_controller_reaped"] and root["controller_capture_handles_closed"], "controller closure")
    check(packet["control"]["controller_launch"]["original_controller_retained"], "controller ownership")
    check(root["receipt_sha256"] == packet["original_receipt"]["sha256"], "root/receipt binding")
    for i, command in enumerate(commands):
        closed(command)
        for stream in ("stdout", "stderr"):
            row = capture_map[(label, i, stream)]
            data = (ROOT / row["public_artifact"]["path"]).read_bytes() if "public_artifact" in row else row["text"].encode("utf-8")
            check(row["representation"] in ("EXACT_ORIGINAL_BYTES", "EXACT_ORIGINAL_TEXT", "PUBLIC_LITERAL_ROLE_PROJECTION"), "unexpected capture representation")
            check(identity(data) == row["public_identity"], "public capture bytes")
            if row["representation"] != "PUBLIC_LITERAL_ROLE_PROJECTION":
                check(identity(data) == row["original"], "exact original capture bytes")
            check(row["original"] == {"bytes": command["io"][stream]["bytes_stored"], "sha256": command[stream + "_sha256"]}, "capture/receipt binding")

bindings = load("source-bindings.json")
check(bindings["tested_base_commit"] == "1edc1eed990990f73e6a3bc586f7e9449a4c5a13", "base commit")
for version, filename in (("candidate_patch", "candidate-v2-tested.patch"),):
    check(identity((ROOT / "inputs" / filename).read_bytes()) == bindings["public_candidate_patch"]["public"], "public tested-patch projection")
    check(bindings["public_candidate_patch"]["original"] == bindings[version], "original executed patch binding")
check(identity((ROOT / "inputs/candidate-v1-rejected.patch").read_bytes()) == bindings["public_prior_candidate_patch"]["public"], "public rejected-patch projection")
check(bindings["public_prior_candidate_patch"]["original"] == bindings["prior_candidate"]["patch"], "original rejected patch binding")
for observation in bindings["observed_input_maps"]:
    for row in bindings["changed_files"]:
        check(observation["files"][row["path"]] == row["postimage"]["sha256"], "native postimage observation")
check(bindings["observed_input_maps"] == packets["native"]["receipt"]["step_inputs"], "native input map")

results = []
for summary in load("trace-summary.json")["modes"]:
    mode = summary["mode"]
    raw = (ROOT / "traces" / (mode + ".jsonl")).read_bytes()
    original_trace_capture = capture_map[("native", 2 if mode == "default" else 3, "stdout")]
    check(summary["trace"] == original_trace_capture["original"], "original trace/receipt binding")
    check(identity(raw) == summary["public_trace"], "public trace identity")
    events = [json.loads(line) for line in raw.splitlines()]
    check(len(events) == 287 and not any(x.get("Action") in ("fail", "skip") for x in events), "trace outcome")
    tests = [x for x in events if x.get("Action") == "pass" and x.get("Test")]
    roots = [x for x in tests if "/" not in x["Test"]]
    subs = [x for x in tests if "/" in x["Test"]]
    packages = [x for x in events if x.get("Action") == "pass" and "Test" not in x]
    check((len(tests), len(roots), len(subs), len(packages)) == (52, 14, 38, 2), "trace counts")
    check([{k: x[k] for k in ("Package", "Test")} for x in tests] == [{"Package": x["package"], "Test": x["test"]} for x in summary["all_passed_tests"]], "test names")
    new = [x["Test"] for x in tests if x["Test"].startswith("TestStateReadCustody")]
    leaves = [x for x in new if not any(y.startswith(x + "/") for y in new)]
    check(len(new) == 23 and len(leaves) == 20 and sorted(leaves) == summary["new_leaves"], "custody leaf cases")
    output = [x.get("Output", "") for x in events if x.get("Action") == "output"]
    protected = [x for x in output if "first_attempted=" in x]
    check(len(protected) == 23 and all("first_attempted=true first_closed=false native_error_present=true native_error=6 protected_after_return=true recovery_confirmed=true" in x for x in protected), "protected originals")
    aggregates = [re.search(r"(\d+) retained originals; (\d+) wrapper-mediated first attempts; (\d+) separate fixture recoveries", x) for x in output if "native protected close:" in x]
    check(len(aggregates) == 17 and all(aggregates), "aggregate traces")
    check(tuple(sum(int(x[k]) for x in aggregates) for k in (1, 2, 3)) == (23, 34, 23), "logged attempts/recoveries")
    reads = [x for x in output if "primary_operation=read-final" in x]
    check(len(reads) == 3 and all("diagnostic_native_error=33 read_requests=[4096 2]" in x for x in reads), "real read errors")
    check(summary["first_attempts"]["trace_logged"] == 34 and not summary["first_attempts"]["independent_os_interception"], "counter scope")
    results.append({"mode": mode, "roots": 14, "subtests": 38, "test_pass": 52, "package_pass": 2, "new_leaves": 20, "protected_originals": 23, "logged_attempts": 34})

print(json.dumps({"result": "PUBLIC_SAVED_DATA_VERIFIED", "native_execution": False, "artifact_files_excluding_index": len(indexed), "commands": 26, "captures": 52, "source_observation_failure_preserved": True, "modes": results}, indent=2))
