"""Receive closed installed-role inventory data; no process, network, or Product execution."""
import argparse
import hashlib
import json
from pathlib import Path
import sys


HEAD = "1285ed13480f38726b0210dc5c53f40bbb461fc0"
TREE = "452502d8e39e0d5388d326d5f8e586bfdb9c39ba"
RECEIPTS = {
    "prepare": "79d5a6b395a93dc4108782371b1dc51757d70ec9d6ebfbe1b0cb0fc396530ccf",
    "run": "475e079c4a0999765df5a71c9cdfe96848e54b198cf81927086e77aec513ef38",
}
SCRIPT_SHA256 = {
    "read_installed_tasks.ps1": "9f52ae73014c4a0c3fa9e3c6b8e6b4e8698e51c57a47f70de04d1d547ceb0c7d",
    "read_saved_policy.py": "4b76aa1665757db9742febbaba267cf8faae1a28bcd816c62d5fad196617372d",
}
POWERSHELL_SHA256 = "75f490d70f821afbbbb28d8ae45fa712c0ef39f73832af5ff0df284beb22a9fc"
EXPECTED_STEPS = {
    "prepare": ["inventory-script-admission", "stage-inventory-scripts", "inventory-script-pins"],
    "run": ["inventory-run-pins", "installed-fixed-task-metadata", "installed-saved-policy-metadata", "inventory-final-source-status"],
}


def require(condition, message):
    if not condition:
        raise ValueError(message)


def identity(raw):
    return {"bytes": len(raw), "sha256": hashlib.sha256(raw).hexdigest()}


def encoded(value):
    return (json.dumps(value, ensure_ascii=False, indent=2) + "\n").encode("utf-8")


def original(row, sha256, size=None):
    text = row["raw"]
    lf = text.replace("\r\n", "\n")
    candidates = {s.encode("utf-8") for s in (text, text + "\n", lf, lf + "\n",
        lf.replace("\n", "\r\n"), (lf + "\n").replace("\n", "\r\n"))}
    found = [b for b in candidates if identity(b)["sha256"] == sha256 and (size is None or len(b) == size)]
    require(len(found) == 1, "original bytes have no unique retained SHA-256/length match")
    if "data" in row:
        require(json.loads(found[0]) == row["data"], "raw/parsed metadata disagreement")
    return found[0]


def closed(command):
    native, completion, io = command["native"], command["completion_receiving"], command["io"]
    require(command["quiescence_state"] == "complete" and completion["lifecycle_state"] == "CLOSED", "command not closed")
    require(completion["native"] == native and completion["io"] == io, "completion observations disagree")
    require(command["exit_code"] == native["direct_exit_code"] == 0, "command did not pass")
    require(all(native[k] is True for k in ("direct_reaped", "active_zero", "handles_closed")), "native closure incomplete")
    require(native["job_terminated"] is False and native["issues"] == [], "native issue or forced job termination")
    require(all(command[k] is False for k in ("timed_out", "work_deadline_exceeded", "cleanup_deadline_exceeded")), "deadline exceeded")
    require(all(command[k] is True for k in ("original_owner_retained", "original_readers_retained", "original_readers_joined")), "original resources not retained/joined")
    require(command["stdin_mode"] == "null", "unexpected input writer")
    joins = command["worker_join_observations"]
    require(len(joins) == 2 and all(j["joined"] is True and j["alive_after"] is False and j["join_error_count"] == 0 for j in joins), "reader join incomplete")
    for stream in ("stdout", "stderr"):
        require(all(io[stream][k] is True for k in ("acquired", "worker_started", "worker_complete", "eof", "pipe_close_returned", "capture_close_returned")), "reader/capture incomplete")
        require(io[stream]["error"] is None and io[stream]["limit_exceeded"] is False
                and io[stream]["bytes_seen"] == io[stream]["bytes_stored"], "IO error, truncation, or unretained bytes")


def receive(readbacks, spec, scripts, source_bindings):
    require(set(readbacks["campaigns"]) == set(RECEIPTS), "expected exactly prepare and run")
    require(spec["source_contract_head"] == source_bindings["source_head"] == HEAD, "source HEAD binding mismatch")
    require(spec["source_contract_tree"] == source_bindings["source_tree"] == TREE, "source tree binding mismatch")
    require({name: identity(raw)["sha256"] for name, raw in scripts.items()} == SCRIPT_SHA256, "reviewed script bytes mismatch")
    campaigns, files = {}, {}
    for label, source in readbacks["campaigns"].items():
        root, launch = source["root"]["data"], source["launch"]["data"]
        require(json.loads(source["root"]["raw"]) == root and json.loads(source["launch"]["raw"]) == launch, "root/launch raw disagreement")
        require(root["receipt_sha256"] == RECEIPTS[label], "unexpected original receipt pin")
        rec_raw = original(source["receipt"], RECEIPTS[label])
        rec = json.loads(rec_raw)
        cfg_raw = original(source["config"], rec["config_sha256"])
        cfg = json.loads(cfg_raw)
        require(root["controller_exit_code"] == 0 and root["original_controller_reaped"] is True and root["controller_capture_handles_closed"] is True, "original controller not closed/pass")
        require(launch["original_controller_retained"] is True and isinstance(launch["pid"], int) and launch["pid"] > 0, "original controller not retained")
        require(rec["status"] == "PASS" and rec["expected_head"] == cfg["head"] == HEAD, "producer/HEAD mismatch")
        require(rec["source"] == cfg["source"] == r"@WORK@\a660pub29-root38-v1", "unexpected source directory")
        require(cfg["run"] == "runs/a660-installed-inventory-" + label + "-20261129-root38-v1", "campaign name mismatch")
        require([s["name"] for s in cfg["steps"]] == EXPECTED_STEPS[label], "step order mismatch")
        require(rec["steps_received"] == EXPECTED_STEPS[label] and len(rec["commands"]) == len(cfg["steps"]) + 1, "campaign incomplete")
        require(len(rec["step_inputs"]) == len(cfg["steps"]) and len(source["captures"]) == 2 * len(rec["commands"]), "capture/input map count mismatch")
        quiet = rec["command_quiescence"]
        require(quiet["complete"] is True and len(quiet["commands"]) == len(rec["commands"])
                and all(q["state"] == "complete" and q["direct_exit_known"] is True for q in quiet["commands"]), "command quiescence incomplete")
        files[f"originals-local/{label}/receipt.json"], files[f"originals-local/{label}/config.json"] = rec_raw, cfg_raw
        pins = rec["step_inputs"][0]["files"]
        require(len(pins) == (6 if label == "prepare" else 8), "observed input count mismatch")
        require(len(cfg["observed_files"]) == len(pins) and set(cfg["observed_files"]) == set(pins), "configured input map differs")
        captures = []
        for i, command in enumerate(rec["commands"]):
            closed(command)
            require(command["cwd"] == rec["source"], "command source cwd differs")
            if i:
                planned, observed = cfg["steps"][i - 1], rec["step_inputs"][i - 1]
                require(command["argv"][1:] == planned["argv"][1:], "planned/actual argv differs")
                require(observed["name"] == planned["name"] and observed["files"] == pins, "observed input order/pins differ")
            else:
                require(command["argv"][1:] == ["rev-parse", "HEAD"], "first command is not HEAD observation")
            for stream in ("stdout", "stderr"):
                row = source["captures"][f"{i}:{stream}"]
                require(row["path"] == command[stream], "capture path mismatch")
                raw = original(row, command[stream + "_sha256"], command["io"][stream]["bytes_stored"])
                files[f"originals-local/{label}/{i:02d}-{stream}.txt"] = raw
                captures.append({"command_index_zero_based": i, "stream": stream, "path": command[stream],
                                 "original": identity(raw), "original_bytes_retained_and_verified": True, "text": raw.decode("utf-8")})
                if stream == "stderr":
                    require(raw == b"", "unexpected stderr")
        require(files[f"originals-local/{label}/00-stdout.txt"] == (HEAD + "\n").encode(), "HEAD output mismatch")
        campaigns[label] = {"run": source["stem"], "original_receipt": identity(rec_raw), "receipt": rec,
            "original_config": identity(cfg_raw), "config": cfg, "root_receiving": root, "controller_launch": launch,
            "captures": captures, "root_and_launch_representation": "Complete parsed original metadata; independent original-byte hashes are not asserted."}
    run, prepare = campaigns["run"], campaigns["prepare"]
    run_pins = run["receipt"]["step_inputs"][0]["files"]
    prepared = json.loads(files["originals-local/prepare/03-stdout.txt"])
    require(prepared["status"] == "INSTALLED_INVENTORY_PREPARED" and prepared["script_sha256"] == spec["observed_script_sha256"], "prepared script pins mismatch")
    require(set(prepared["script_sha256"].values()) == set(SCRIPT_SHA256.values()), "prepared scripts differ from reviewed files")
    require(prepared["powershell_sha256"] == POWERSHELL_SHA256 == run_pins[prepared["powershell_executable"]], "PowerShell pin mismatch")
    require(all(run_pins[p] == digest for p, digest in prepared["script_sha256"].items()), "run script pins differ")
    run_bound = json.loads(files["originals-local/run/01-stdout.txt"])
    require(run_bound["status"] == "INSTALLED_INVENTORY_INPUTS_BOUND" and run_bound["observed_inputs"] == 8
            and run_bound["source_contract_head"] == HEAD and run_bound["current_user_environment_not_overridden"] is True, "run admission mismatch")
    require(not any(k in run["config"]["environment"] for k in ("LOCALAPPDATA", "XDG_DATA_HOME", "USERPROFILE")), "current-user path override configured")
    for index, step in zip((2, 3), spec["steps"]):
        require(run["receipt"]["commands"][index]["argv"] == step["argv"], "getter execution differs from reviewed argv")
    require(all("executionpolicy" not in arg.lower() for arg in run["receipt"]["commands"][2]["argv"]), "unexpected PowerShell policy override")
    require(run["receipt"]["commands"][4]["argv"][1:] == ["status", "--porcelain=v1"]
            and files["originals-local/run/04-stdout.txt"] == b"", "final source status not empty")
    tasks = json.loads(files["originals-local/run/02-stdout.txt"])
    policy = json.loads(files["originals-local/run/03-stdout.txt"])
    require(tasks["schema"] == "a-installed-task-role-observation-v1" and tasks["requested_fixed_names"] == 5 and len(tasks["rows"]) == 5, "incomplete task metadata")
    require({r["role"] for r in tasks["rows"]} == {"autostart", "liveness", "legacy-watchdog", "hub-weekly-refresh", "workspace-weekly-refresh"}, "task role inventory mismatch")
    require(policy["schema"] == "a-installed-saved-policy-observation-v1", "unexpected saved-policy metadata")
    result = {"schema": "a660-installed-inventory-received-v1", "date": "2026-11-29", "data_result": "ACCEPTED",
        "process_result": "PASS", "product_acceptance": "NOT_CLAIMED", "source_contract_head": HEAD, "source_contract_tree": TREE,
        "campaigns": campaigns, "observations": {"tasks": tasks, "saved_policy": policy},
        "totals": {"commands": 9, "streams": 18, "controllers": 2, "all_original_resources_closed": True},
        "observed_input_scope": {"prepare_count": 6, "run_count": 8, "maps_equal_within_each_campaign": True,
            "limit": "Observed pins are not a complete transitive input closure. The installed Product executable was neither read, hashed, nor executed."},
        "source_working_status": "Empty exact git status --porcelain=v1 stdout after the getters.",
        "representation": "Original receipt/config hashes and capture hashes identify unprojected original bytes. Full parsed records and full recovered capture text are retained here. Publication applies explicitly declared named-role substitutions; its file hashes are separate.",
        "limits": ["Task principal and action references are metadata, not ownership, DACL, authorization, generation, exclusivity, or executable-identity proof.",
            "Null XML fields preserve element absence; they do not establish effective default values.",
            "Argument booleans show recognized token presence only, not full argv or effective strict-mode validation.",
            "Saved fields use bounded observation parsers, not complete production schema validation or successful persistence acceptance.",
            "No Product process/task was started, stopped, registered, changed, or removed by this inventory.",
            "Prepared restoration proposals, pair failures, Settings and native OFF results retain their separate scopes."],
        "receiver_execution": "Local data processing only; no native command, Go test, remote mutation, or new installed observation."}
    return result, files


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("readbacks", "execution-spec", "source-bindings", "task-script", "policy-script", "output"):
        parser.add_argument("--" + name, required=True, type=Path)
    args = parser.parse_args()
    require(not args.output.exists(), "output must be new; preserve old evidence")
    inputs = {name: getattr(args, name).read_bytes() for name in ("readbacks", "execution_spec", "source_bindings", "task_script", "policy_script")}
    result, files = receive(json.loads(inputs["readbacks"]), json.loads(inputs["execution_spec"]),
        {"read_installed_tasks.ps1": inputs["task_script"], "read_saved_policy.py": inputs["policy_script"]}, json.loads(inputs["source_bindings"]))
    result["received_inputs"] = {name: identity(raw) for name, raw in inputs.items()}
    files["execution-receipt-original-local.json"] = encoded(result)
    args.output.mkdir()
    for name, raw in files.items():
        path = args.output / name
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open("xb") as stream:
            stream.write(raw)
    report = {"data_result": result["data_result"], "process_result": result["process_result"], "product_acceptance": result["product_acceptance"],
              "totals": result["totals"], "files": {name: identity(raw) for name, raw in sorted(files.items())}}
    with (args.output / "receiving-report.json").open("xb") as stream:
        stream.write(encoded(report))
    print(json.dumps({k: v for k, v in report.items() if k != "files"}))
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (KeyError, TypeError, ValueError, OSError) as error:
        print(json.dumps({"data_result": "REJECTED", "error": str(error)}), file=sys.stderr)
        sys.exit(2)
