"""Receive the separate one-root standalone census attempt as data; never execute native tools."""
import argparse
import collections
import hashlib
import json
from pathlib import Path, PureWindowsPath
import re
import sys


PACKAGE = "mcp-local-hub/internal/api"
BASE_HEAD = "1285ed13480f38726b0210dc5c53f40bbb461fc0"
BASE_TREE = "452502d8e39e0d5388d326d5f8e586bfdb9c39ba"
SPEC_SHA256 = "1345da4805483c811910dbe426c76b17933f517944c5539bcdc059c19f0c8821"
OVERLAY_PATHS = {"internal/api/supervisor_intent_lock_ownership_test.go"}
OBSERVATIONS = {"inputs_before", "tree_before", "unstaged_diff", "untracked", "tree_after", "status", "inputs_after"}


def require(condition, label):
    if not condition:
        raise ValueError(label)


def identity(raw):
    return {"bytes": len(raw), "sha256": hashlib.sha256(raw).hexdigest()}


def original(row, digest, label, size=None):
    """Recover only the unique UTF-8/newline representation matching retained pins."""
    text = row["raw"]
    lf = text.replace("\r\n", "\n")
    candidates = {s.encode("utf-8") for s in (
        text, text + "\n", lf, lf + "\n",
        lf.replace("\n", "\r\n"), (lf + "\n").replace("\n", "\r\n"))}
    matches = [raw for raw in candidates if identity(raw)["sha256"] == digest and (size is None or len(raw) == size)]
    require(len(matches) == 1, f"{label}: no unique original bytes match retained SHA-256/size")
    if "data" in row:
        require(json.loads(matches[0]) == row["data"], f"{label}: raw/data disagreement")
    return matches[0]


def metadata(row, label):
    require(json.loads(row["raw"]) == row["data"], f"{label}: raw/data disagreement")
    return row["data"]


def read_trace(raw, stderr, selection):
    events = [json.loads(line) for line in raw.decode("utf-8-sig").splitlines() if line.strip()]
    require(all(isinstance(event, dict) for event in events), "Go trace contains a non-object")
    roots, subs = selection["expected_top_level_roots"], selection["expected_subtests"]
    terminals = [event for event in events if event.get("Action") in ("pass", "fail", "skip")]
    counts = {}
    for key, chosen in (
        ("roots", [e for e in terminals if e.get("Test") and "/" not in e["Test"]]),
        ("subtests", [e for e in terminals if "/" in e.get("Test", "")]),
        ("packages", [e for e in terminals if not e.get("Test")]),
    ):
        counts[key] = dict(collections.Counter(e["Action"] for e in chosen))
    expected = collections.Counter((test, "pass", PACKAGE) for test in roots + subs + [None])
    observed = collections.Counter((event.get("Test"), event["Action"], event.get("Package")) for event in terminals)
    errors = []
    if observed != expected:
        errors.append("terminal multiset differs from exactly the single inventory root and one package PASS; no subtests are selected")
    if any(e.get("Test") not in roots + subs + [None] or e.get("Package") != PACKAGE for e in events):
        errors.append("trace contains an unselected test, subtest, or package")
    passed = not errors
    actual = "FAIL" if any(e["Action"] == "fail" for e in terminals) else (
        "SKIP" if any(e["Action"] == "skip" for e in terminals) else "PASS" if passed else "INCOMPLETE_OR_UNEXPECTED")
    return {"go_result": actual, "oracle_result": "PASS" if passed else "NOT_ACCEPTED",
            "events": len(events), "counts": counts, "oracle_errors": errors,
            "terminal_events": terminals, "stdout": identity(raw), "stderr": identity(stderr)}


def source_observation(kind, argv, raw, binding):
    text = raw.decode("utf-8-sig")
    matched = False
    if kind in ("tree_before", "tree_after"):
        matched = argv[1:] == ["write-tree"] and text.strip() == binding["composition_index_tree"]
    elif kind == "unstaged_diff":
        matched = argv[1:] == ["diff", "--exit-code"] and not raw
    elif kind == "untracked":
        matched = argv[1:] == ["ls-files", "--others", "--exclude-standard"] and not raw
    elif kind == "status":
        matched = argv[1:] == ["status", "--porcelain=v1"] and sorted(text.splitlines()) == sorted(binding["expected_status"])
    else:
        record = json.loads(text)
        if kind == "inputs_before":
            matched = (record.get("status") == "STANDALONE_CENSUS_INPUTS_BOUND"
                       and record.get("base_head") == binding["source_head"]
                       and record.get("composition_index_tree") == binding["composition_index_tree"]
                       and record.get("observed_inputs") == len(binding["input_sha256"])
                       and record.get("native_scheduler_opt_in") is False)
        elif kind == "inputs_after":
            matched = (record.get("status") == "STANDALONE_CENSUS_FINAL_INPUTS_UNCHANGED"
                       and record.get("observed_inputs") == len(binding["input_sha256"])
                       and len(record.get("overlay_paths", [])) == 1 and set(record["overlay_paths"]) == OVERLAY_PATHS)
    return {"result": "MATCH" if matched else "MISMATCH", "stdout": identity(raw)}


def receive(readbacks, binding, selection, overlay):
    require(binding.get("status") == "ACTUAL_CLOSED_INPUTS_BOUND", "binding must describe an actual closed attempt")
    require(binding["source_head"] == BASE_HEAD and binding["base_tree"] == BASE_TREE, "unexpected base HEAD/tree")
    require(binding["composition_index_tree"] == "507c6d7fd93fca5358d6c22671d59aba592796a8", "standalone composition index tree mismatch")
    require(re.fullmatch("[A-Za-z0-9_-]+", binding["candidate_version"]), "missing/invalid candidate version")
    require(isinstance(binding.get("source_directory"), str) and binding["source_directory"], "missing source directory")
    pins = binding["input_sha256"]
    require(len(pins) == binding["observed_input_count"] == 13 and all(re.fullmatch("[0-9a-f]{64}", v) for v in pins.values()), "invalid input map")
    require(overlay["variant"] == "standalone" and overlay["path"] in OVERLAY_PATHS, "unexpected standalone source manifest")
    overlay_pins = {overlay["path"]: overlay["postimage"]["sha256"]}
    require(overlay["postimage"]["sha256"] == "d5b22597fc78a9304ac9c630adb759932cd430afae7568e241a5812eff853e47", "standalone candidate pin mismatch")
    require(binding["overlay_sha256"] == overlay_pins and all(pins.get(k) == v for k, v in overlay_pins.items()), "overlay pin mismatch")
    require(selection["expected_top_level_roots"] == ["TestSupervisorIntentLockOwnershipProductionInventory"] and selection["expected_subtests"] == [], "standalone one-root selection drift")
    require(set(binding["mode_steps"]) == {"default", "tagged"} and len(set(binding["mode_steps"].values())) == 2, "invalid mode steps")
    require(binding["mode_steps"] == {"default": "standalone-inventory-default", "tagged": "standalone-inventory-tagged"}, "actual standalone step names drift")
    require(binding["mode_profile_steps"] == {"default": "standalone-census-default", "tagged": "standalone-census-tagged"}, "original profile step names drift")
    proposed_steps = {step["name"]: step["argv"] for step in selection["steps"]}
    require(set(binding["mode_profile_steps"].values()) == set(proposed_steps), "profile labels differ")
    selected_steps = {binding["mode_steps"][mode]: proposed_steps[binding["mode_profile_steps"][mode]] for mode in ("default", "tagged")}
    require(set(binding["observation_steps"]) == OBSERVATIONS, "missing source observation roles")
    expected_steps = set(binding["mode_steps"].values()) | set(binding["observation_steps"].values())
    require(len(expected_steps) == 9, "step roles collide")
    require(set(readbacks["campaigns"]) == {"standalone_prepare", "pair_prepare", "standalone_run"} and binding["campaign_label"] == "standalone_run", "unexpected shared readback bundle or selected campaign")
    modes, campaigns, files = {}, {}, {}
    source_checks = {kind: {"result": "NOT_RUN"} for kind in sorted(OBSERVATIONS)}
    selected_campaign = {binding["campaign_label"]: readbacks["campaigns"][binding["campaign_label"]]}
    for label, run in selected_campaign.items():
        require(re.fullmatch("[A-Za-z0-9_-]+", label), "invalid campaign label")
        root = metadata(run["root"], label + " root receiving")
        launch = metadata(run["launch"], label + " launch")
        require(root["receipt_sha256"] == binding["receipt_sha256"], "attempt receipt pin mismatch")
        receipt_raw = original(run["receipt"], root["receipt_sha256"], label + " receipt")
        receipt = json.loads(receipt_raw)
        config_raw = original(run["config"], receipt["config_sha256"], label + " config")
        config = json.loads(config_raw)
        require(config["run"].replace("\\", "/").split("/")[-1] == binding["run_name"], "attempt run name mismatch")
        require(receipt["expected_head"] == config["head"] == binding["source_head"], label + " HEAD mismatch")
        require(receipt["source"] == config["source"] == binding["source_directory"], label + " source mismatch")
        require(len(config["steps"]) == 9 and {s["name"] for s in config["steps"]} == expected_steps, "unexpected configured steps")
        require(len(config["observed_files"]) == len(pins) and set(config["observed_files"]) == set(pins), "configured input map differs")
        environment = config["environment"]
        require(environment.get("MCPHUB_E2E_SCHEDULER") == "none" and environment.get("GOENV") == environment.get("GOWORK") == "off"
                and all(environment.get(k) in (None, "") for k in ("MCPHUB_TARGET_SCHEDULER_QA", "MCPHUB_TARGET_LIVENESS_QA", "MCPHUB_GUI_SPAWN_TESTS")),
                "non-native standalone environment differs")
        commands = receipt["commands"]
        require(commands and len(commands) <= len(config["steps"]) + 1, label + " unexpected command count")
        require(len(receipt["step_inputs"]) == len(commands) - 1, label + " input map count mismatch")
        require(len(run["captures"]) == 2 * len(commands), label + " missing/extra captures")
        files[f"originals-local/{label}/receipt.json"] = receipt_raw
        files[f"originals-local/{label}/config.json"] = config_raw
        rows = []
        for index, command in enumerate(commands):
            require(command["cwd"] == binding["source_directory"], f"{label} {index}: command cwd mismatch")
            captures = {}
            for stream in ("stdout", "stderr"):
                row = run["captures"][f"{index}:{stream}"]
                require(row["path"] == command[stream], f"{label} {index}:{stream} path mismatch")
                raw = original(row, command[stream + "_sha256"], f"{label} {index}:{stream}", command["io"][stream]["bytes_stored"])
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
                   "reader_closure": "CLOSED" if readers_closed else "NOT_CONFIRMED", "io_result": "PASS" if io_ok else "NOT_PASS",
                   "command_result": "PASS" if work_ok else "NOT_PASS"}
            rows.append(row)
            if index == 0:
                require(command["argv"][1:] == ["rev-parse", "HEAD"], label + " first command is not HEAD observation")
                require(captures["stdout"].decode("utf-8-sig").strip() == binding["source_head"], label + " observed HEAD mismatch")
                continue
            planned, observed = config["steps"][index - 1], receipt["step_inputs"][index - 1]
            row["step"] = planned["name"]
            require(observed["name"] == planned["name"], label + " step/input order mismatch")
            require(observed["files"] == pins, label + " exact observed input pins mismatch")
            require(command["argv"][1:] == planned["argv"][1:], label + " planned/actual argv mismatch")
            for kind, step_name in binding["observation_steps"].items():
                if planned["name"] == step_name:
                    source_checks[kind] = {"step": step_name, **source_observation(kind, command["argv"], captures["stdout"], binding)}
            for mode, step_name in binding["mode_steps"].items():
                if planned["name"] != step_name:
                    continue
                require(mode not in modes, "duplicate mode execution: " + mode)
                require(command["argv"][1:] == selected_steps[step_name][1:], mode + " unexpected selection/flags")
                require(PureWindowsPath(command["argv"][0]).name.lower() in ("go", "go.exe"), mode + " not Go executable")
                require(command["argv"][0] in pins, mode + " actual Go executable lacks an input pin")
                modes[mode] = {"campaign": label, "step": step_name, **row,
                               **read_trace(captures["stdout"], captures["stderr"], selection)}
                files[f"standalone-{mode}.jsonl"] = captures["stdout"]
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
    source_ok = all(check["result"] == "MATCH" for check in source_checks.values())
    closed = all(c["controller_closure"] == "CLOSED" and c["command_quiescence_confirmed"] and all(
        r["native_closure"] == r["reader_closure"] == "CLOSED" for r in c["commands"]) for c in campaigns.values())
    producer_ok = all(c["producer_result"] == "PASS" and c["controller_exit_code"] == 0 and c["configured_steps_completed"]
                      and all(r["command_result"] == "PASS" for r in c["commands"]) for c in campaigns.values())
    totals = {group: dict(sum((collections.Counter(mode.get("counts", {}).get(group, {}))
                              for mode in modes.values()), collections.Counter()))
              for group in ("roots", "subtests", "packages")}
    summary = {"schema": "a660-standalone-census-attempt-received-v1", "data_result": "ACCEPTED",
               "criterion_result": "PASS" if oracle_ok and source_ok and closed and producer_ok else "NOT_FULLY_QUALIFIED",
               "candidate_version": binding["candidate_version"], "attempt": binding["run_name"],
               "profile_step_labels": binding["mode_profile_steps"], "actual_step_labels": binding["mode_steps"],
               "label_binding": "Actual inventory step names explicitly map to the retained proposed census labels; selected Go argv/root are identical.",
               "source": {"head": binding["source_head"], "base_tree": binding["base_tree"],
                          "composition_index_tree": binding["composition_index_tree"], "directory": binding["source_directory"],
                          "observed_input_count": len(pins), "input_sha256": pins, "overlay_sha256": overlay_pins,
                          "tree_receiving_limit": "Base tree is supplied by the source binding; composition index tree is checked against original git write-tree observations."},
               "modes": modes, "totals": totals, "campaigns": campaigns, "source_observations": source_checks,
               "all_original_resources_closed": closed, "all_producer_results_pass": producer_ok,
               "all_source_observations_match": source_ok,
               "limits": ["This is standalone A census qualification for exactly one root in two configurations, not pair recovery coverage or full Product acceptance.",
                          "Input maps are observed pins, not the complete transitive input closure.",
                          "A failed or missing mode is retained; a subsequent source version requires its own manifest, binding, run, and output.",
                          "This receiver emits no production source files and does not process the two preparation campaigns in the shared readback bundle."],
               "receiver_execution": "Local data receiving only; no source, Go test, native command, or remote mutation executed."}
    return summary, files


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("readbacks", "source-binding", "execution-spec", "overlay-manifest", "output"):
        parser.add_argument("--" + name, required=True, type=Path)
    args = parser.parse_args()
    require(not args.output.exists(), "output must be a new directory; existing evidence is never overwritten")
    raw_readbacks, raw_binding = args.readbacks.read_bytes(), args.source_binding.read_bytes()
    raw_spec, raw_overlay = args.execution_spec.read_bytes(), args.overlay_manifest.read_bytes()
    binding = json.loads(raw_binding)
    require(identity(raw_readbacks) == binding["readbacks"], "retained shared readback bundle mismatch")
    require(identity(raw_spec)["sha256"] == binding["execution_spec_sha256"] == SPEC_SHA256, "immutable standalone selection spec mismatch")
    require(identity(raw_overlay)["sha256"] == binding["overlay_manifest_sha256"] == "6ea862175061d24098df167578d703e11daf1f43e062623ff79bb506e634952b", "standalone candidate manifest mismatch")
    summary, files = receive(json.loads(raw_readbacks), binding, json.loads(raw_spec), json.loads(raw_overlay))
    summary["received_inputs"] = {"readbacks": identity(raw_readbacks), "source_binding": identity(raw_binding),
                                  "execution_spec": identity(raw_spec), "overlay_manifest": identity(raw_overlay)}
    files["execution-receipt.json"] = (json.dumps(summary, ensure_ascii=False, indent=2) + "\n").encode()
    files["trace-summary.json"] = (json.dumps({"schema": "a660-standalone-census-traces-v1", "candidate_version": binding["candidate_version"],
                                             "composition_index_tree": binding["composition_index_tree"], "modes": summary["modes"],
                                             "totals": summary["totals"]}, ensure_ascii=False, indent=2) + "\n").encode()
    files["artifact-bindings.json"] = (json.dumps({path: identity(raw) for path, raw in sorted(files.items())}, indent=2) + "\n").encode()
    args.output.mkdir()
    for path, raw in files.items():
        target = args.output / path
        target.parent.mkdir(parents=True, exist_ok=True)
        with target.open("xb") as handle:
            handle.write(raw)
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
