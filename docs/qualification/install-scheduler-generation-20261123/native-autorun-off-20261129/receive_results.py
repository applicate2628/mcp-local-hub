"""Receive closed A readbacks as data; never launches tools, tests, or native code."""
import argparse
import collections
import hashlib
import json
from pathlib import Path, PureWindowsPath
import re
import sys


TEST = "TestWindowsBackend_ProjectAutorunDisabledNativeRoundTrip"
PACKAGE = "mcp-local-hub/internal/autostart"
TARGET = "internal/autostart/windows_native_roundtrip_test.go"
MARKERS = [
    "native OFF fixture task:",
    "native OFF seed export bytes=",
    "native OFF round=1 delete=1 status=1; independent export confirmed typed absence",
    "native OFF round=2 delete=2 status=2; independent export confirmed typed absence",
    "native OFF fixture cleanup confirmed typed absence",
]


def require(condition, label):
    if not condition:
        raise ValueError(label)


def identity(raw):
    return {"bytes": len(raw), "sha256": hashlib.sha256(raw).hexdigest()}


def original(row, digest, label):
    """Existing A convention: only a unique retained digest recovers text bytes."""
    text = row["raw"]
    lf = text.replace("\r\n", "\n")
    candidates = {s.encode("utf-8") for s in (
        text, text + "\n", lf, lf + "\n",
        lf.replace("\n", "\r\n"), (lf + "\n").replace("\n", "\r\n"))}
    matches = [raw for raw in candidates if identity(raw)["sha256"] == digest]
    require(len(matches) == 1, f"{label}: original bytes do not match retained SHA-256")
    if "data" in row:
        require(json.loads(matches[0]) == row["data"], f"{label}: raw/data disagreement")
    return matches[0]


def metadata(row, label):
    require(json.loads(row["raw"]) == row["data"], f"{label}: raw/data disagreement")
    return row["data"]


def read_trace(raw, stderr):
    events = [json.loads(line) for line in raw.decode("utf-8-sig").splitlines() if line.strip()]
    require(all(isinstance(event, dict) for event in events), "Go trace contains a non-object")
    terminals = [event for event in events if event.get("Action") in ("pass", "fail", "skip")]
    counts = {}
    for key, chosen in (
        ("roots", [e for e in terminals if e.get("Test") and "/" not in e["Test"]]),
        ("subtests", [e for e in terminals if "/" in e.get("Test", "")]),
        ("packages", [e for e in terminals if not e.get("Test")]),
    ):
        counts[key] = dict(collections.Counter(e["Action"] for e in chosen))
    passed = (len(terminals) == 2
              and {(e.get("Test"), e.get("Action"), e.get("Package")) for e in terminals}
              == {(TEST, "pass", PACKAGE), (None, "pass", PACKAGE)})
    actual = "PASS" if passed else "FAIL" if any(e["Action"] == "fail" for e in terminals) else (
        "SKIP" if any(e["Action"] == "skip" for e in terminals) else "INCOMPLETE_OR_UNEXPECTED")
    outputs = [e.get("Output", "") for e in events if e.get("Test") == TEST]
    errors = []
    positions = [[i for i, text in enumerate(outputs) if marker in text] for marker in MARKERS]
    if any(len(found) != 1 for found in positions):
        errors.append("each QA seed, OFF round, and cleanup marker must occur exactly once")
    elif [found[0] for found in positions] != sorted(found[0] for found in positions):
        errors.append("QA seed, OFF rounds, and cleanup markers are out of order")
    if stderr:
        errors.append("test stderr is nonempty")
    if any("retain QA task" in text for text in outputs):
        errors.append("test retained a QA registration")
    if any(e.get("Test") not in (None, TEST) for e in events):
        errors.append("trace contains an unselected test or subtest")
    names = [re.search(r'native OFF fixture task: (".*")', text) for text in outputs]
    names = [json.loads(match[1]) for match in names if match]
    if len(names) != 1 or not re.fullmatch(r"\\mcp-local-hub-qa-scheduler-off-\d+-[0-9a-f]{16}", names[0]):
        errors.append("expected exactly one fresh OFF QA name")
    seeds = [re.search(r"native OFF seed export bytes=(\d+) sha256=([0-9a-f]{64}); state=Ready", text)
             for text in outputs]
    seeds = [match for match in seeds if match]
    if len(seeds) != 1 or int(seeds[0][1]) <= 0:
        errors.append("missing positive native seed XML/Ready observation")
    return {"go_result": actual, "oracle_result": "PASS" if passed and not errors else "NOT_ACCEPTED",
            "counts": counts, "oracle_errors": errors, "root_and_package_events": terminals,
            "qa_name": names[0] if len(names) == 1 else None,
            "seed_xml": {"bytes": int(seeds[0][1]), "sha256": seeds[0][2]} if len(seeds) == 1 else None,
            "stdout": identity(raw), "stderr": identity(stderr)}


def receive(readbacks, binding):
    for key in ("source_head", "source_tree"):
        require(isinstance(binding.get(key), str) and re.fullmatch("[0-9a-f]{40}", binding[key]),
                f"binding.{key} must be the actual root-bound source identity")
    require(isinstance(binding.get("source_directory"), str) and binding["source_directory"], "missing source directory")
    pins = binding["input_sha256"]
    require(pins and all(re.fullmatch("[0-9a-f]{64}", value) for value in pins.values()), "invalid/empty input pins")
    require(pins.get(TARGET) == binding["candidate_sha256"], "candidate pin not present in exact input map")
    require(set(binding["mode_steps"]) == {"default", "tagged"}, "exactly default/tagged mode bindings required")
    require(len(set(binding["mode_steps"].values())) == 2, "mode step names must differ")
    modes, campaigns, files = {}, {}, {}
    for label, run in readbacks["campaigns"].items():
        require(re.fullmatch("[A-Za-z0-9_-]+", label), "invalid campaign label")
        root = metadata(run["root"], label + " root receiving")
        launch = metadata(run["launch"], label + " launch")
        receipt_raw = original(run["receipt"], root["receipt_sha256"], label + " receipt")
        receipt = json.loads(receipt_raw)
        config_raw = original(run["config"], receipt["config_sha256"], label + " config")
        config = json.loads(config_raw)
        require(receipt["expected_head"] == config["head"] == binding["source_head"], label + " HEAD mismatch")
        require(receipt["source"] == config["source"] == binding["source_directory"], label + " source mismatch")
        commands = receipt["commands"]
        require(commands and len(commands) <= len(config["steps"]) + 1, label + " unexpected command count")
        require(len(receipt["step_inputs"]) == len(commands) - 1, label + " input map count mismatch")
        require(len(run["captures"]) == 2 * len(commands), label + " missing/extra captures")
        files[f"originals-local/{label}/receipt.json"] = receipt_raw
        files[f"originals-local/{label}/config.json"] = config_raw
        rows = []
        for index, command in enumerate(commands):
            captures = {}
            for stream in ("stdout", "stderr"):
                row = run["captures"][f"{index}:{stream}"]
                require(row["path"] == command[stream], f"{label} {index}:{stream} path mismatch")
                raw = original(row, command[stream + "_sha256"], f"{label} {index}:{stream}")
                require(len(raw) == command["io"][stream]["bytes_stored"], f"{label} {index}:{stream} byte count mismatch")
                captures[stream] = raw
                files[f"originals-local/{label}/{index:02d}-{stream}.txt"] = raw
            native, io, completion = command["native"], command["io"], command["completion_receiving"]
            require(completion["native"] == native and completion["io"] == io,
                    f"{label} {index}: completion disagrees with native/IO observations")
            joins = command["worker_join_observations"]
            native_closed = (command.get("original_owner_retained") is True
                             and all(native.get(k) is True for k in ("direct_reaped", "active_zero", "handles_closed"))
                             and completion.get("lifecycle_state") == "CLOSED")
            readers_closed = (command.get("original_readers_retained") is True and command.get("original_readers_joined") is True
                              and len(joins) == 2 and all(j.get("joined") is True and j.get("alive_after") is False
                                                        and j.get("join_error_count") == 0 for j in joins)
                              and all(all(io[s].get(k) is True for k in ("worker_complete", "pipe_close_returned", "capture_close_returned"))
                                      for s in ("stdout", "stderr")))
            io_ok = all(io[s].get("eof") is True and io[s].get("error") is None
                        and io[s].get("limit_exceeded") is False and io[s]["bytes_seen"] == io[s]["bytes_stored"]
                        for s in ("stdout", "stderr"))
            work_ok = (command.get("exit_code") == native.get("direct_exit_code") == 0 and io_ok
                       and native.get("job_terminated") is False and native.get("issues") == []
                       and all(command.get(k) is False for k in ("timed_out", "work_deadline_exceeded", "cleanup_deadline_exceeded")))
            row = {"index": index, "exit_code": command.get("exit_code"), "native_closure": "CLOSED" if native_closed else "NOT_CONFIRMED",
                   "reader_closure": "CLOSED" if readers_closed else "NOT_CONFIRMED", "command_result": "PASS" if work_ok else "NOT_PASS"}
            rows.append(row)
            if index == 0:
                require(command["argv"][1:] == ["rev-parse", "HEAD"], label + " first command is not HEAD observation")
                require(captures["stdout"].decode("utf-8-sig").strip() == binding["source_head"], label + " observed HEAD mismatch")
                continue
            planned = config["steps"][index - 1]
            observed = receipt["step_inputs"][index - 1]
            require(observed["name"] == planned["name"], label + " step/input order mismatch")
            require(set(observed["files"]) == set(config["observed_files"]), label + " input inventory mismatch")
            require(command["argv"][1:] == planned["argv"][1:], label + " planned/actual argv mismatch")
            for mode, step_name in binding["mode_steps"].items():
                if planned["name"] != step_name:
                    continue
                require(mode not in modes, "duplicate mode execution: " + mode)
                require(observed["files"] == pins, mode + " exact input pins mismatch")
                argv = ["test"] + (["-tags=test_state_path_env"] if mode == "tagged" else []) + [
                    "-json", "-count=1", "-p=1", "-parallel=1", "-timeout", "5m", "-run", "^" + TEST + "$", "./internal/autostart"]
                require(command["argv"][1:] == argv, mode + " unexpected selection/flags")
                require(PureWindowsPath(command["argv"][0]).name.lower() in ("go", "go.exe"), mode + " not Go executable")
                require(command["argv"][0] in pins, mode + " actual Go executable lacks an input pin")
                require(config["environment"].get("MCPHUB_TARGET_SCHEDULER_QA") == "1"
                        and config["environment"].get("MCPHUB_E2E_SCHEDULER") != "none", mode + " native opt-in not bound")
                modes[mode] = {"campaign": label, "step": step_name, **row, **read_trace(captures["stdout"], captures["stderr"])}
                files[f"native-{mode}.jsonl"] = captures["stdout"]
        controller_closed = (root.get("original_controller_reaped") is True and root.get("controller_capture_handles_closed") is True
                             and launch.get("original_controller_retained") is True and isinstance(launch.get("pid"), int) and launch["pid"] > 0)
        quiet = receipt.get("command_quiescence", {})
        quiescent = quiet.get("complete") is True and len(quiet.get("commands", [])) == len(commands) and all(
            q.get("state") == "complete" and q.get("direct_exit_known") is True for q in quiet.get("commands", []))
        campaigns[label] = {"run": run["stem"], "receipt": identity(receipt_raw), "config": identity(config_raw),
                            "producer_result": receipt.get("status"), "controller_exit_code": root.get("controller_exit_code"),
                            "controller_closure": "CLOSED" if controller_closed else "NOT_CONFIRMED",
                            "configured_steps_completed": len(commands) == len(config["steps"]) + 1
                            and receipt.get("steps_received") == [step["name"] for step in config["steps"]],
                            "command_quiescence_confirmed": quiescent, "commands": rows,
                            "root_receiving": root, "controller_launch": launch,
                            "metadata_representation": "Parsed original root/launch metadata; independent original-byte hashes are not asserted."}
    for mode in ("default", "tagged"):
        modes.setdefault(mode, {"go_result": "NOT_RUN", "oracle_result": "NOT_ACCEPTED"})
    oracle_ok = all(mode["oracle_result"] == "PASS" for mode in modes.values())
    distinct_names = oracle_ok and modes["default"]["qa_name"] != modes["tagged"]["qa_name"]
    closed = bool(campaigns) and all(c["controller_closure"] == "CLOSED" and c["command_quiescence_confirmed"] and all(
        r["native_closure"] == r["reader_closure"] == "CLOSED" for r in c["commands"]) for c in campaigns.values())
    producer_ok = bool(campaigns) and all(c["producer_result"] == "PASS" and c["controller_exit_code"] == 0 and c["configured_steps_completed"]
                                         and all(r["command_result"] == "PASS" for r in c["commands"]) for c in campaigns.values())
    totals = {group: dict(sum((collections.Counter(mode.get("counts", {}).get(group, {}))
                              for mode in modes.values()), collections.Counter()))
              for group in ("roots", "subtests", "packages")}
    summary = {"schema": "a660-native-autorun-off-received-v1", "data_result": "ACCEPTED",
               "criterion_result": "PASS" if oracle_ok and distinct_names and closed and producer_ok else "NOT_FULLY_QUALIFIED",
               "source": {"head": binding["source_head"], "tree": binding["source_tree"],
                          "directory": binding["source_directory"], "input_sha256": pins,
                          "candidate": {"path": TARGET, "sha256": binding["candidate_sha256"]},
                          "tree_receiving_limit": "Tree identity is root-supplied; this receiver checks HEAD and exact test-input maps, not the complete Git tree."},
               "modes": modes, "totals": totals, "independent_qa_names": bool(distinct_names), "campaigns": campaigns,
               "all_original_resources_closed": closed, "all_producer_results_pass": producer_ok,
               "limits": ["This is scoped native backend OFF coverage, not saved-preference or installed Product acceptance.",
                          "No Product action, generation ownership, concurrent writer, or real native failure injection is qualified.",
                          "Source52, 464 historical results, and Settings results are not reclassified."],
               "receiver_execution": "Local data receiving only; no source, Go test, native command, or remote mutation executed."}
    return summary, files


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--readbacks", required=True, type=Path)
    parser.add_argument("--source-binding", required=True, type=Path)
    parser.add_argument("--output", required=True, type=Path)
    args = parser.parse_args()
    require(not args.output.exists(), "output must be a new directory; existing evidence is never overwritten")
    raw_readbacks, raw_binding = args.readbacks.read_bytes(), args.source_binding.read_bytes()
    summary, files = receive(json.loads(raw_readbacks), json.loads(raw_binding))
    summary["received_inputs"] = {"readbacks": identity(raw_readbacks), "source_binding": identity(raw_binding)}
    files["execution-receipt.json"] = (json.dumps(summary, ensure_ascii=False, indent=2) + "\n").encode()
    files["trace-summary.json"] = (json.dumps({"schema": "a660-native-autorun-off-traces-v1", "modes": summary["modes"], "totals": summary["totals"]},
                                             ensure_ascii=False, indent=2) + "\n").encode()
    for path, raw in files.items():
        target = args.output / path
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(raw)
    artifacts = {path: identity(raw) for path, raw in sorted(files.items())}
    (args.output / "artifact-bindings.json").write_text(json.dumps(artifacts, indent=2) + "\n", encoding="utf-8")
    print(json.dumps({"data_result": summary["data_result"], "criterion_result": summary["criterion_result"],
                      "modes": {k: v["go_result"] for k, v in summary["modes"].items()},
                      "all_original_resources_closed": summary["all_original_resources_closed"]}))
    return 0 if summary["criterion_result"] == "PASS" else 1


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (KeyError, TypeError, ValueError, OSError) as error:
        print(json.dumps({"data_result": "REJECTED", "error": str(error)}), file=sys.stderr)
        sys.exit(2)
