"""Receive closed public-liveness recovery evidence as data; never execute Product or XML."""
import argparse
import base64
import collections
import datetime
import hashlib
import json
from pathlib import Path, PureWindowsPath
import re
import sys


TEST = "TestLivenessTaskPublicRecoveryNativeRoundTrip"
PACKAGE = "mcp-local-hub/internal/api"
TARGET = "internal/api/liveness_task_native_windows_test.go"
LOGICAL_TASK = "\\mcp-local-hub-liveness"
MODES = ("default", "test_state_path_env")
MARKERS = (
    "native public recovery retained state root:",
    "native public recovery fixture task:",
    "native public Ensure export bytes=",
    "native Restore retained observed registration; conflict=true; snapshot=exact; create=1",
    "native public recovery QA cleanup confirmed typed absence",
    "native Restore after cleanup confirmed absence; create=1",
)


def require(condition, message):
    if not condition:
        raise ValueError(message)


def identity(raw):
    return {"bytes": len(raw), "sha256": hashlib.sha256(raw).hexdigest()}


def encoded(value):
    return (json.dumps(value, ensure_ascii=False, indent=2) + "\n").encode("utf-8")


def original(row, digest, size=None):
    """Recover only the unique UTF-8 byte representation bound by original SHA/length."""
    text = row["raw"]
    lf = text.replace("\r\n", "\n")
    candidates = {s.encode("utf-8") for s in (
        text, text + "\n", lf, lf + "\n",
        lf.replace("\n", "\r\n"), (lf + "\n").replace("\n", "\r\n"))}
    matches = [raw for raw in candidates if identity(raw)["sha256"] == digest
               and (size is None or len(raw) == size)]
    require(len(matches) == 1, "No unique original-byte SHA/length match")
    if "data" in row:
        require(json.loads(matches[0]) == row["data"], "Original raw/parsed metadata disagreement")
    return matches[0]


def metadata(row):
    require(json.loads(row["raw"]) == row["data"], "Metadata raw/parsed disagreement")
    return row["data"]


def closed_command(command):
    native, io, completion = command["native"], command["io"], command["completion_receiving"]
    require(command["quiescence_state"] == "complete" and completion["lifecycle_state"] == "CLOSED", "Command not closed")
    require(completion["native"] == native and completion["io"] == io, "Conflicting completion observations")
    require(all(native[k] is True for k in ("direct_reaped", "active_zero", "handles_closed")), "Native owner incomplete")
    require(all(command[k] is True for k in ("original_owner_retained", "original_readers_retained", "original_readers_joined")), "Original owner/readers incomplete")
    joins = command["worker_join_observations"]
    require(len(joins) == 2 and all(j["joined"] is True and j["alive_after"] is False
            and j["join_error_count"] == 0 for j in joins), "Original readers not joined")
    require(command["stdin_mode"] == "null", "Unexpected stdin writer")
    for stream in ("stdout", "stderr"):
        require(all(io[stream][k] is True for k in (
            "acquired", "worker_started", "worker_complete", "eof", "pipe_close_returned", "capture_close_returned")), "IO not closed")
        require(io[stream]["error"] is None and io[stream]["limit_exceeded"] is False
                and io[stream]["bytes_seen"] == io[stream]["bytes_stored"], "IO error/truncation")
    return (command["exit_code"] == native["direct_exit_code"] == 0
            and native["job_terminated"] is False and native["issues"] == []
            and all(command[k] is False for k in ("timed_out", "work_deadline_exceeded", "cleanup_deadline_exceeded")))


def read_trace(raw, stderr):
    events = [json.loads(line) for line in raw.decode("utf-8-sig").splitlines() if line.strip()]
    require(all(isinstance(event, dict) for event in events), "Non-object Go event")
    terminals = [e for e in events if e.get("Action") in ("pass", "fail", "skip")]
    counts = {}
    for group, selected in (
        ("roots", [e for e in terminals if e.get("Test") and "/" not in e["Test"]]),
        ("subtests", [e for e in terminals if "/" in e.get("Test", "")]),
        ("packages", [e for e in terminals if not e.get("Test")]),
    ):
        counts[group] = dict(collections.Counter(e["Action"] for e in selected))
    passed = (len(terminals) == 2 and
              {(e.get("Test"), e["Action"], e.get("Package")) for e in terminals}
              == {(TEST, "pass", PACKAGE), (None, "pass", PACKAGE)})
    errors = []
    outputs = [e.get("Output", "") for e in events if e.get("Test") == TEST]
    positions = [[i for i, text in enumerate(outputs) if marker in text] for marker in MARKERS]
    if any(len(found) != 1 for found in positions):
        errors.append("Each of six ordered markers must occur exactly once")
    elif [p[0] for p in positions] != sorted(p[0] for p in positions):
        errors.append("Native recovery markers are out of order")
    if any(e.get("Test") not in (None, TEST) or e.get("Package") != PACKAGE for e in events):
        errors.append("Unexpected test, subtest, or package")
    if len([e for e in events if e.get("Action") == "run" and e.get("Test") == TEST]) != 1:
        errors.append("Selected root did not run exactly once")
    if stderr:
        errors.append("Nonempty test stderr")
    if any("retain QA task" in text or "outcome unconfirmed" in text for text in outputs):
        errors.append("QA registration cleanup was uncertain")
    quoted = {}
    for key, marker in (("state_root", MARKERS[0]), ("qa_name", MARKERS[1])):
        found = [re.search(re.escape(marker) + r' (".*")', text) for text in outputs]
        found = [json.loads(match[1]) for match in found if match]
        if len(found) != 1:
            errors.append("Missing unique " + key)
            quoted[key] = None
        else:
            quoted[key] = found[0]
    if not isinstance(quoted["qa_name"], str) or not re.fullmatch(
            r"\\mcp-local-hub-qa-scheduler-liveness-recovery-\d+-[0-9a-f]{32}", quoted["qa_name"]):
        errors.append("Unexpected QA name shape")
    seeds = [re.search(r"native public Ensure export bytes=(\d+) sha256=([0-9a-f]{64}); state=Ready; create=1; export=2", text)
             for text in outputs]
    seeds = [m for m in seeds if m]
    if len(seeds) != 1 or int(seeds[0][1]) <= 0:
        errors.append("Missing unique positive native XML seed identity")
    go_result = "PASS" if passed else "FAIL" if any(e["Action"] == "fail" for e in terminals) else (
        "SKIP" if any(e["Action"] == "skip" for e in terminals) else "INCOMPLETE_OR_UNEXPECTED")
    return {"go_result": go_result, "oracle_result": "PASS" if passed and not errors else "NOT_ACCEPTED",
            "oracle_errors": errors, "counts": counts, "event_count": len(events),
            "terminal_events": terminals, "markers": list(MARKERS), "markers_once_in_order": not errors,
            "qa_name": quoted["qa_name"], "state_root": quoted["state_root"],
            "seed_xml": {"bytes": int(seeds[0][1]), "sha256": seeds[0][2]} if len(seeds) == 1 else None,
            "stdout": identity(raw), "stderr": identity(stderr)}


def decode_xml(raw):
    """Decode bytes for presentation only; never parse, evaluate, or execute XML."""
    if raw.startswith(b"\xff\xfe"):
        return raw.decode("utf-16"), "UTF-16LE with BOM"
    if raw.startswith(b"\xfe\xff"):
        return raw.decode("utf-16"), "UTF-16BE with BOM"
    if raw.startswith(b"\xef\xbb\xbf"):
        return raw.decode("utf-8-sig"), "UTF-8 with BOM"
    return raw.decode("utf-8"), "UTF-8 without BOM"


def receive(readbacks, binding, candidate):
    require(set(readbacks["campaigns"]) == {"prepare", "run", "snapshots"}, "Expected three exact campaigns")
    require(identity(candidate) == binding["candidate"]["identity"] and binding["candidate"]["path"] == TARGET, "Candidate mismatch")
    pins = binding["input_sha256"]
    require(len(pins) == 29 and pins[TARGET] == identity(candidate)["sha256"], "Expected 29 observed inputs including candidate")
    require(set(binding["mode_steps"]) == set(MODES), "Mode bindings differ")
    require(len(binding["overlay_files"]) == 4 and len({r["path"] for r in binding["overlay_files"]}) == 4, "Expected four distinct source exceptions")
    for row in binding["overlay_files"]:
        require(pins[row["path"]] == row["sha256"], "Overlay input pin differs")
    campaigns, files, modes = {}, {}, {}
    for label, source in readbacks["campaigns"].items():
        expected = binding["campaigns"][label]
        root, launch = metadata(source["root"]), metadata(source["launch"])
        require(root["receipt_sha256"] == expected["receipt_sha256"], "Unexpected original receipt")
        rec_raw = original(source["receipt"], expected["receipt_sha256"])
        rec = json.loads(rec_raw)
        cfg_raw = original(source["config"], rec["config_sha256"])
        cfg = json.loads(cfg_raw)
        require(root["original_controller_reaped"] is True and root["controller_capture_handles_closed"] is True
                and launch["original_controller_retained"] is True and isinstance(launch["pid"], int) and launch["pid"] > 0, "Controller not closed")
        require(rec["expected_head"] == cfg["head"] == binding["source_head"], "Source HEAD differs")
        require(rec["source"] == cfg["source"] == binding["source_directory"], "Source directory differs")
        require(source["stem"] == expected["stem"] and cfg["run"] == "runs/" + expected["stem"], "Campaign path differs")
        commands = rec["commands"]
        require(len(commands) == expected["command_count"] == len(cfg["steps"]) + 1, "Campaign command count differs")
        require(len(source["captures"]) == 2 * len(commands), "Missing/extra capture")
        require(rec["steps_received"] == [s["name"] for s in cfg["steps"]]
                and len(rec["step_inputs"]) == len(cfg["steps"]), "Campaign steps incomplete")
        quiet = rec["command_quiescence"]
        require(quiet["complete"] is True and len(quiet["commands"]) == len(commands) and all(
            q["state"] == "complete" and q["direct_exit_known"] is True for q in quiet["commands"]), "Quiescence incomplete")
        expected_pins = binding["prepare_input_sha256"] if label == "prepare" else pins
        require(set(cfg["observed_files"]) == set(expected_pins), "Observed input inventory differs")
        require(all(s["files"] == expected_pins for s in rec["step_inputs"]), "Observed inputs changed or differ")
        files[f"originals-local/{label}/receipt.json"] = rec_raw
        files[f"originals-local/{label}/config.json"] = cfg_raw
        captures, results = [], []
        for i, command in enumerate(commands):
            work_ok = closed_command(command)
            require(command["cwd"] == binding["source_directory"], "Command cwd differs")
            result = {"index": i, "command_result": "PASS" if work_ok else "NOT_PASS",
                      "native_closure": "CLOSED", "reader_closure": "CLOSED"}
            results.append(result)
            observed = {}
            for stream in ("stdout", "stderr"):
                row = source["captures"][f"{i}:{stream}"]
                require(row["path"] == command[stream], "Capture path differs")
                raw = original(row, command[stream + "_sha256"], command["io"][stream]["bytes_stored"])
                observed[stream] = raw
                files[f"originals-local/{label}/{i:02d}-{stream}.txt"] = raw
                captures.append({"command_index_zero_based": i, "stream": stream, "path": row["path"],
                    "original": identity(raw), "original_bytes_retained_and_verified": True, "text": raw.decode("utf-8")})
                if stream == "stderr":
                    require(raw == b"", "Unexpected stderr")
            if i == 0:
                require(command["argv"][1:] == ["rev-parse", "HEAD"] and observed["stdout"] == (binding["source_head"] + "\n").encode(), "Initial HEAD observation differs")
                continue
            planned, step_input = cfg["steps"][i - 1], rec["step_inputs"][i - 1]
            require(planned["name"] == step_input["name"] and command["argv"][1:] == planned["argv"][1:], "Planned/actual step differs")
            for mode, step in binding["mode_steps"].items():
                if planned["name"] != step:
                    continue
                require(label == "run" and mode not in modes, "Duplicate/misplaced native mode")
                argv = ["test"] + (["-tags=test_state_path_env"] if mode != "default" else []) + [
                    "-json", "-count=1", "-p=1", "-parallel=1", "-timeout", "5m", "-run", "^" + TEST + "$", "./internal/api"]
                require(command["argv"][1:] == argv and PureWindowsPath(command["argv"][0]).name.lower() == "go.exe"
                        and command["argv"][0] in pins, "Native test selection/executable differs")
                require(cfg["environment"].get("MCPHUB_TARGET_LIVENESS_QA") == "1"
                        and cfg["environment"].get("MCPHUB_E2E_SCHEDULER") != "none", "Native opt-in differs")
                modes[mode] = {"step": step, **result, **read_trace(observed["stdout"], observed["stderr"])}
                files[f"native-{mode}.jsonl"] = observed["stdout"]
        campaigns[label] = {"run": source["stem"], "original_receipt": identity(rec_raw), "receipt": rec,
            "original_config": identity(cfg_raw), "config": cfg, "root_receiving": root, "controller_launch": launch,
            "captures": captures, "command_results": results, "controller_closure": "CLOSED",
            "process_result": "PASS" if rec["status"] == "PASS" and root["controller_exit_code"] == 0
                and all(r["command_result"] == "PASS" for r in results) else "NOT_PASS",
            "metadata_representation": "Full parsed original root/launch records; independent original-byte hashes are not asserted."}
    require(set(modes) == set(MODES), "Both selected native modes must be present")
    ready = json.loads(files["originals-local/prepare/14-stdout.txt"])
    require(ready == binding["prepare_ready_observation"], "Preparation ready observation differs")
    require(ready["base_head"] == binding["source_head"] and ready["base_tree"] == binding["source_tree"]
            and ready["composition_index_tree"] == binding["composition_index_tree"]
            and ready["overlay_files"] == binding["overlay_files"], "Prepared source composition differs")
    for index in (2, 7):
        require(files[f"originals-local/run/{index:02d}-stdout.txt"] == (binding["composition_index_tree"] + "\n").encode(), "Native run index tree differs")
    for index in (5, 6):
        require(files[f"originals-local/run/{index:02d}-stdout.txt"] == b"", "Unexpected unstaged/untracked source")
    admission = json.loads(files["originals-local/run/01-stdout.txt"])
    require(admission["status"] == "RESTORE_RUN_INPUTS_BOUND" and admission["base_head"] == binding["source_head"]
            and admission["composition_index_tree"] == binding["composition_index_tree"] and admission["observed_inputs"] == 29
            and admission["native_scheduler_opt_in"] is True and admission["scope"] == "temporary-own-QA-only", "Run admission differs")
    final = json.loads(files["originals-local/run/09-stdout.txt"])
    require(final["status"] == "RESTORE_RUN_FINAL_INPUTS_UNCHANGED" and final["observed_inputs"] == 29
            and final["overlay_paths"] == [r["path"] for r in binding["overlay_files"]], "Final source observation differs")
    snapshots = json.loads(files["originals-local/snapshots/01-stdout.txt"])
    require(snapshots["status"] == "RETAINED_RESTORE_SNAPSHOTS_RECEIVED" and snapshots["read_only"] is True
            and snapshots["base_head"] == binding["source_head"]
            and snapshots["composition_index_tree"] == binding["composition_index_tree"], "Snapshot receiving source differs")
    require(len(snapshots["snapshots"]) == 2 and {r["mode"] for r in snapshots["snapshots"]} == set(MODES), "Expected two retained snapshots")
    retained = []
    for row in snapshots["snapshots"]:
        mode = row["mode"]
        require(row["read_stable"] is True and row["preserved_original"] is True, "Snapshot stability/preservation unconfirmed")
        require(row["state_root"] == modes[mode]["state_root"], "Snapshot root differs from original Go marker")
        state, parent = PureWindowsPath(row["state_root"]), PureWindowsPath(admission["retained_state_root_parent"])
        require(state.is_absolute() and state.parent == parent and re.fullmatch(r"liveness-public-recovery-\d+", state.name), "Snapshot state root outside observed own area")
        path = PureWindowsPath(row["snapshot_path"])
        require(path.parent == state and re.fullmatch(r"scheduler-recovery-[A-Z2-7]+\.json", path.name), "Unexpected snapshot path")
        snapshot_raw = base64.b64decode(row["snapshot_base64"], validate=True)
        require(identity(snapshot_raw) == {"bytes": row["snapshot_bytes"], "sha256": row["snapshot_sha256"]}
                == binding["snapshots"][mode]["snapshot"], "Original snapshot identity differs")
        snapshot = json.loads(snapshot_raw)
        require(snapshot == row["snapshot"] and snapshot["version"] == 1 and snapshot["task_name"] == LOGICAL_TASK, "Snapshot parsed contents differ")
        stamp = snapshot["captured_at_utc"]
        require(stamp.endswith("Z") and datetime.datetime.fromisoformat(stamp[:-1] + "+00:00").utcoffset() == datetime.timedelta(0), "Snapshot UTC timestamp invalid")
        xml = base64.b64decode(snapshot["xml"], validate=True)
        require(identity(xml) == {"bytes": row["xml_bytes"], "sha256": row["xml_sha256"]}
                == binding["snapshots"][mode]["xml"] == modes[mode]["seed_xml"], "Snapshot XML differs from original Go export")
        require(snapshot["xml_sha256"] == identity(xml)["sha256"], "Embedded XML hash differs")
        text, decoding = decode_xml(xml)
        declaration = re.match(r'<\?xml[^>]*encoding=["\x27]([^"\x27]+)', text)
        files[f"originals-local/retained/{mode}-snapshot.json"] = snapshot_raw
        files[f"originals-local/retained/{mode}-xml.bin"] = xml
        retained.append({"mode": mode, "state_root": row["state_root"], "snapshot_path": row["snapshot_path"],
            "original_snapshot": identity(snapshot_raw), "original_xml": identity(xml),
            "snapshot_base64_original": row["snapshot_base64"], "snapshot_parsed_original": snapshot,
            "xml_bytes_decoding": decoding, "xml_declaration_encoding": declaration[1] if declaration else None,
            "xml_decoded_text_original": text, "xml_decoded_utf8_identity": identity(text.encode("utf-8")),
            "representation": "XML decoded only for full-text presentation; original declaration/line endings preserved. No XML parsing or execution."})
    independent = (modes[MODES[0]]["qa_name"] != modes[MODES[1]]["qa_name"]
                   and modes[MODES[0]]["state_root"] != modes[MODES[1]]["state_root"])
    totals = {group: dict(sum((collections.Counter(modes[m]["counts"][group]) for m in MODES), collections.Counter()))
              for group in ("roots", "subtests", "packages")}
    process_ok = all(c["process_result"] == "PASS" for c in campaigns.values())
    criterion_ok = independent and process_ok and all(m["oracle_result"] == "PASS" for m in modes.values())
    summary = {"schema": "a660-native-public-recovery-received-v1", "date": "2026-11-29", "data_result": "ACCEPTED",
        "criterion_result": "PASS" if criterion_ok else "NOT_FULLY_QUALIFIED", "product_acceptance": "NOT_CLAIMED",
        "source_binding": binding, "campaigns": campaigns, "modes": modes, "go_totals": totals,
        "resource_totals": {"campaigns": 3, "commands": 27, "streams": 54, "controllers": 3},
        "all_original_resources_closed": True, "all_process_results_pass": process_ok,
        "independent_qa_names_and_retained_state_roots": independent, "retained_snapshots": retained,
        "representation": "Original receipt/config/capture/snapshot/XML identities refer to retained unprojected bytes. Any later named-role projection has separate identities and explicitly replaces whole base64 strings.",
        "limits": ["Own-QA public liveness recovery only; no installed Product lifecycle acceptance.",
            "Runtime is the exact 1285 base plus four temporary source exceptions/index tree, not an assumed later publication HEAD.",
            "29 observed run inputs are not a complete inventory of transitive Go build inputs.",
            "Configured environment fields and actual retained root observations are recorded; the full inherited environment is not captured.",
            "No receipt, matching XML, hash, SID or random name supplies Product deletion/generation authority.",
            "Snapshots remain outside trash; receiving does not execute or remove them.",
            "This receiver does not add a new Scheduler observation beyond the original test and snapshot-capture campaigns."],
        "receiver_execution": "Local data receiving only; no Go, native command, Product, network, or XML execution."}
    return summary, files


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("readbacks", "source-binding", "candidate-file", "output"):
        parser.add_argument("--" + name, required=True, type=Path)
    args = parser.parse_args()
    require(not args.output.exists(), "Output must be new; preserve earlier evidence")
    raw_readbacks, raw_binding, candidate = args.readbacks.read_bytes(), args.source_binding.read_bytes(), args.candidate_file.read_bytes()
    summary, files = receive(json.loads(raw_readbacks), json.loads(raw_binding), candidate)
    summary["received_inputs"] = {"readbacks": identity(raw_readbacks), "source_binding": identity(raw_binding), "candidate": identity(candidate)}
    files["execution-receipt-original-local.json"] = encoded(summary)
    files["trace-summary-local.json"] = encoded({"schema": "a660-native-public-recovery-traces-v1", "modes": summary["modes"], "totals": summary["go_totals"]})
    files["retained-snapshots-original-local.json"] = encoded(summary["retained_snapshots"])
    args.output.mkdir(parents=True)
    for name, raw in files.items():
        path = args.output / name
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open("xb") as stream:
            stream.write(raw)
    report = {"data_result": summary["data_result"], "criterion_result": summary["criterion_result"],
        "product_acceptance": summary["product_acceptance"], "resource_totals": summary["resource_totals"],
        "go_totals": summary["go_totals"], "all_original_resources_closed": True,
        "files": {name: identity(raw) for name, raw in sorted(files.items())}}
    with (args.output / "receiving-report.json").open("xb") as stream:
        stream.write(encoded(report))
    print(json.dumps({k: v for k, v in report.items() if k != "files"}))
    return 0 if summary["criterion_result"] == "PASS" else 1


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (KeyError, TypeError, ValueError, OSError) as error:
        print(json.dumps({"data_result": "REJECTED", "error": str(error)}), file=sys.stderr)
        sys.exit(2)
