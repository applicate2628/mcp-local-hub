"""Read four already-closed original host captures; never launch or wait on work.

The input manifest is an explicit root handoff, not a replacement native owner.
All run artifacts must be ordinary files below the manifest's local directory.
Published candidate/oracle inputs are separate, exact, immutable references.
"""
import argparse
from collections import Counter, defaultdict
from decimal import Decimal
from fractions import Fraction
import hashlib
import json
import ntpath
from pathlib import Path
import re
import stat
import sys

SOURCE = "3ebe335a2f666a5279d7fafc31a6f4dc3feedff4"
TREE = "67c13b8fc1317b4fd60e3135a3eb8a376fe01817"
CANDIDATE_SHA = "4a3bd69e328a0c534473e2925f67ce5529db137066f1d948aab6cdefdd07a8a9"
ORACLE_SHA = "5fd16df67039af7566ec591875a1a65097619e3b6dfda44db0356baeb6331569"
BASE_SHA = "c7218f274e9ef00906eff79975ca439f48974ef0fd9593f7198fc27a65a7b6c8"
OLD_DLL_SHA = "dfa87a10a39e9110cda735ae6a987bfa64b03446529072710723e9b6ea0dca56"
GUARD_SHA = "56d6ccee190472cbdacd5f0ec5f7636df3487f27ec208e0776c20c12a22b72f2"
TEST = "TestRustAdoptionStdioConsumer"
CASES = [("healthy-after-canceled-observers", 64), ("final-reply", 1), ("lifetime-cancel", 1)]
ORDER = ["go", "rust", "rust", "go"]
ORIGINAL_MARKER = "RUST_ADOPTION_RECEIPT "
CLOCK_MARKER = "RUST_ADOPTION_CLOCK_DIAGNOSTIC "
I64_MIN, I64_MAX, U64_MAX = -(1 << 63), (1 << 63) - 1, (1 << 64) - 1


class Rejected(ValueError):
    pass


def require(condition, message):
    if not condition:
        raise Rejected(message)


def integer(value, where, lo=I64_MIN, hi=I64_MAX):
    require(type(value) is int and lo <= value <= hi, where + ": lossless bounded integer required")
    return value


def boolean(value, where):
    require(type(value) is bool, where + ": boolean required")
    return value


def digest(raw):
    return hashlib.sha256(raw).hexdigest()


def hash_text(value, where):
    require(isinstance(value, str) and re.fullmatch(r"[0-9a-f]{64}", value), where + ": SHA-256 required")
    return value


def json_load(raw, native=False):
    def pairs(items):
        result = {}
        for key, value in items:
            require(key not in result, "duplicate JSON key: " + key)
            result[key] = value
        return result

    def bad_number(value):
        raise Rejected("non-integer JSON number in trace: " + value)

    def bad_constant(value):
        raise Rejected("non-finite JSON constant: " + value)

    return json.loads(raw, object_pairs_hook=pairs, parse_int=int,
                      parse_float=Decimal if native else bad_number, parse_constant=bad_constant)


def ordinary_file(path):
    info = path.lstat()
    require(stat.S_ISREG(info.st_mode) and not getattr(info, "st_file_attributes", 0) & 0x400,
            "ordinary file required: " + str(path))


def artifact(descriptor, base):
    path = Path(descriptor["path"])
    require(not path.is_absolute() and ".." not in path.parts, "run artifact path must stay below handoff directory")
    path = base / path
    for parent in path.parents:
        if parent == base.parent:
            break
        info = parent.lstat()
        require(stat.S_ISDIR(info.st_mode) and not getattr(info, "st_file_attributes", 0) & 0x400,
                "ordinary handoff directory required")
    ordinary_file(path)
    raw = path.read_bytes()
    integer(descriptor["bytes"], "artifact bytes", 0)
    hash_text(descriptor["sha256"], "artifact SHA")
    require(len(raw) == descriptor["bytes"] and digest(raw) == descriptor["sha256"],
            "artifact byte binding differs: " + descriptor["path"])
    return raw


def rational(value):
    value = Fraction(value)
    return {"numerator": value.numerator, "denominator": value.denominator}


def distribution(values, unit):
    values = sorted(Fraction(value) for value in values)
    if not values:
        return {"n": 0, "unit": unit}
    n = len(values)
    median = values[n // 2] if n % 2 else (values[n // 2 - 1] + values[n // 2]) / 2
    return {"n": n, "unit": unit, "zero_count": values.count(0),
            "min": rational(values[0]), "median": rational(median), "max": rational(values[-1]),
            "mean": rational(sum(values) / n), "sum": rational(sum(values))}


def receive_native(row, manifest, base, frozen=None):
    raw = artifact(row["native_receipt"], base)
    receipt = json_load(raw, native=True)
    root = json_load(artifact(row["root_receiving"], base), native=True)
    require(root["receipt_sha256"] == digest(raw), "root receiving binds another native receipt")
    require(root["original_controller_reaped"] is True and root["controller_capture_handles_closed"] is True,
            "original controller closure missing")
    require(receipt["status"] in ("PASS", "FAIL"), "native receipt status unavailable")
    integer(root["controller_exit_code"], "controller exit")
    require(root["controller_exit_code"] == (0 if receipt["status"] == "PASS" else 1),
            "controller status/exit mismatch")
    require(receipt["expected_head"] == manifest["publication_guard_commit"], "publication guard head differs")
    require(receipt["command_quiescence"]["complete"] is True, "wrapper command quiescence incomplete")
    require(receipt["guard_sha256"] == manifest["guard_sha256"], "original guard hash differs")
    for command in receipt["commands"]:
        n = command["native"]
        for field in ("direct_reaped", "active_zero", "handles_closed"):
            require(n[field] is True, "native closure missing: " + field)
        require(n["job_terminated"] is False and n["issues"] == [], "forced/uncertain native settlement")
        require(integer(n["direct_exit_code"], "native exit") == integer(command["exit_code"], "command exit"),
                "native exit differs")
        require(command["quiescence_state"] == "complete" and command["original_readers_joined"] is True,
                "original reader receiving incomplete")
        require(command["original_owner_retained"] is True, "original native owner not retained")
        require(command["captures_measured"] is True and command["stdin_mode"] == "null", "capture/input mode differs")
        for field in ("timed_out", "work_deadline_exceeded", "cleanup_deadline_exceeded"):
            require(command[field] is False, "native deadline event: " + field)
        received = command["completion_receiving"]
        require(received["lifecycle_state"] == "CLOSED" and received["native"] == n
                and received["io"] == command["io"], "completion receipt differs")
        for stream in ("stdout", "stderr"):
            observation = command["io"][stream]
            for field in ("worker_complete", "eof", "pipe_close_returned", "capture_close_returned"):
                require(observation[field] is True, "original stream incomplete: " + field)
            require(observation["error"] is None and observation["limit_exceeded"] is False,
                    "stream error/truncation")
            require(integer(observation["bytes_seen"], "bytes seen", 0)
                    == integer(observation["bytes_stored"], "bytes stored", 0), "capture byte loss")
        joins = command["worker_join_observations"]
        require(len(joins) == 2, "two original readers required")
        for join in joins:
            require(join["joined"] is True and join["alive_after"] is False
                    and integer(join["join_error_count"], "join errors", 0) == 0, "reader join differs")
    index = integer(row["command_index"], "host command index", 1, len(receipt["commands"]) - 1)
    command = receipt["commands"][index]
    require(type(command["work_seconds"]) in (int, Decimal) and command["work_seconds"] == 190
            and type(command["cleanup_seconds"]) in (int, Decimal) and command["cleanup_seconds"] == 10,
            "original host work/cleanup budgets differ from 190/10 seconds")
    step = receipt["step_inputs"][index - 1]
    require(step["name"] == row["step_name"], "host step index/name differs")
    if frozen is not None:
        config = frozen["configs"][row["ordinal"] - 1]
        require(config["arm"] == row["arm"] and receipt["config_sha256"] == config["sha256"],
                "executed config differs from original frozen inputs")
        require(step["files"][frozen["manifest"]] == manifest["frozen_inputs"]["sha256"],
                "frozen manifest was not the observed original input")
        for item in frozen["artifacts"]:
            require(step["files"][item["path"]] == item["sha256"], "frozen runtime artifact differs: " + item["role"])
    require(set(row["input_keys"]) == {"host", "helper", "dll", "overlay"}, "four input roles required")
    expected = {"host": manifest["hosts"][row["arm"]]["sha256"],
                "helper": manifest["helper"]["sha256"], "dll": manifest["dll"]["sha256"],
                "overlay": manifest["executed_overlay"]["sha256"]}
    for role, sha in expected.items():
        require(step["files"][row["input_keys"][role]] == sha, "observed host input differs: " + role)
    require(ntpath.normcase(ntpath.normpath(command["argv"][0]))
            == ntpath.normcase(ntpath.normpath(row["input_keys"]["host"])), "executed host path differs")
    wanted = {"-test.run=^" + TEST + "$", "-test.v=true", "-test.count=1", "-test.timeout=180s"}
    require(len(command["argv"]) == 5 and set(command["argv"][1:]) == wanted, "host test argv differs")
    captures = {}
    for stream in ("stdout", "stderr"):
        captures[stream] = artifact(row[stream], base)
        require(digest(captures[stream]) == command[stream + "_sha256"]
                and len(captures[stream]) == command["io"][stream]["bytes_stored"],
                "original capture binding differs: " + stream)
    return captures["stdout"], {"native_receipt_sha256": digest(raw),
        "root_receiving_sha256": row["root_receiving"]["sha256"], "command_index": index,
        "original_controller_status": receipt["status"], "controller_exit_code": root["controller_exit_code"],
        "host_exit_code": command["exit_code"], "all_wrapper_commands_closed": len(receipt["commands"]),
        "host_input_bindings_verified": True, "stdout": row["stdout"], "stderr": row["stderr"]}


def parse_stdout(raw):
    require(raw.endswith(b"\n"), "full stdout must end in newline")
    text = raw.decode("utf-8")
    lines = text.splitlines()
    parsed, positions, clock_error = {}, {}, None
    for name, marker in (("original", ORIGINAL_MARKER), ("clock", CLOCK_MARKER)):
        rows = [(i, line[len(marker):]) for i, line in enumerate(lines) if line.startswith(marker)]
        if name == "clock" and not (len(rows) == 1 and text.count(marker) == 1):
            clock_error = "exactly one complete clock marker required"
            positions[name], parsed[name] = -1, None
            continue
        require(len(rows) == 1 and text.count(marker) == 1, "exactly one complete " + name + " marker required")
        positions[name], body = rows[0]
        parsed[name] = json_load(body) if name == "original" else body
    if positions["clock"] != -1 and positions["original"] >= positions["clock"]:
        clock_error = "receipt print order differs"
    expected = {TEST} | {TEST + "/" + name for name, _ in CASES}
    terminal = re.compile(r"^\s*--- (PASS|FAIL|SKIP): (\S+) \([^()\r\n]+s\)\s*$")
    events = [(i, match.group(1), match.group(2)) for i, line in enumerate(lines)
              if (match := terminal.fullmatch(line))]
    names = [event[2] for event in events]
    runs = [line.removeprefix("=== RUN   ") for line in lines if line.startswith("=== RUN   ")]
    valid = (len(events) == 4 and set(names) == expected and len(set(names)) == 4
             and all(event[1] == "PASS" for event in events)
             and len(runs) == 4 and set(runs) == expected
             and sum(line == "PASS" for line in lines) == 1 and lines[-1] == "PASS"
             and not any(line == "FAIL" or line.startswith("panic:") for line in lines)
             and any(i > positions["clock"] and name == TEST for i, _, name in events))
    return parsed["original"], parsed["clock"], clock_error, {"pass_no_skip": valid,
        "terminal_events": [{"result": result, "test": name} for _, result, name in events]}


def original_closure(receipt, arm, manifest):
    require(receipt["schema"] == "rust-real-stdio-consumer-v1", "original schema differs")
    require(receipt["arm"] == arm and receipt["source_commit"] == SOURCE
            and receipt["helper_sha256"] == manifest["helper"]["sha256"]
            and receipt["compiled_rust_mark"] == (manifest["dll"]["sha256"] if arm == "rust" else ""),
            "original source/helper/arm/mark differs")
    require(receipt["production_launch_seams_used"] is False
            and receipt["performance_improvement_asserted"] is False
            and receipt["session_setup"] == "existing-createSession-without-initialize-RPC", "original contract differs")
    require(integer(receipt["case_count"], "case count") == 3
            and integer(receipt["rpc_count"], "RPC count") == 66 and len(receipt["cases"]) == 3, "original totals differ")
    identities = []
    for row, (name, count) in zip(receipt["cases"], CASES):
        require(row["name"] == name and integer(row["rpc_count"], "case RPC count") == count, "original case order/count differs")
        for key in ("start_ns", "rpc_ns", "stop_ns", "case_ns"):
            integer(row[key], key)
        identity = row["original_identity"]
        require(set(identity) == {"Known", "PID", "StartedAt", "NativeBirthFILETIME"}, "identity shape differs")
        require(identity["Known"] is True and isinstance(identity["StartedAt"], str), "original identity unknown")
        pid = integer(identity["PID"], "PID", 1)
        birth = integer(identity["NativeBirthFILETIME"], "birth FILETIME", 1, U64_MAX)
        identities.append((pid, birth))
        require(boolean(row["go_job_selected"], "go_job_selected") == (arm == "go"), "selected backend differs")
        job = boolean(row["original_job_exited"], "original_job_exited")
        members = boolean(row["members_exited"], "members_exited")
        known = boolean(row["accounting_known"], "accounting_known")
        require(job or (members and known), "original tree settlement missing")
        require(integer(row["final_active"], "final active") == 0
                and integer(row["files_closed"], "files closed") == 6
                and integer(row["owned_completion_signals_received"], "completion signals") == 8, "original resource totals differ")
        for key in ("handles_closed", "same_original_owner", "same_terminal_receipt", "same_stop_deadline",
                    "received_before_stop_deadline", "complete"):
            require(row[key] is True, "original closure missing: " + key)
        require(isinstance(row["stop_deadline"], str) and row["stop_deadline"], "stop deadline absent")
        require(boolean(row["primary_canceled"], "primary_canceled") == (name == "lifetime-cancel"), "primary cancellation differs")
        integer(row["original_exit_code"], "original exit")
        require(name != "final-reply" or row["original_exit_code"] == 0, "final reply exit differs")
    return identities


def analyze_clock(clock, original):
    errors, reads, origin_values = [], [], []

    def observe(condition, error):
        if not condition:
            errors.append(error)

    def read(value, label):
        ticks = integer(value["ticks"], label + ".ticks")
        ok = boolean(value["ok"], label + ".ok")
        require(isinstance(value.get("error", ""), str), label + ": error must be a string")
        observe(not ok or value.get("error", "") == "", label + ": success carries an error")
        observe(ok or bool(value.get("error", "")), label + ": failure lacks an error")
        reads.append((label, ticks, ok))
        return ticks

    def pair(value, label):
        before = read(value["before"], label + ".before")
        after = read(value["after"], label + ".after")
        return before, after

    def origin(value, label):
        value = integer(value, label)
        origin_values.append((label, value))
        return value

    require(clock["schema"] == "rust-real-stdio-consumer-clock-diagnostic-v1", "clock schema differs")
    for field in ("arm", "source_commit", "helper_sha256", "compiled_rust_mark"):
        require(clock[field] == original[field], "clock/original binding differs: " + field)
    require(clock["base_overlay_sha256"] == BASE_SHA, "base overlay differs")
    require(clock["probe_order"] == "go-origin-before,qpc-before,original-rpc-timer-and-loop,qpc-after,go-origin-after"
            and clock["qpc_interval_scope"] == "enclosing-original-rpc-and-its-Go-timer-reads", "probe placement differs")
    for field in ("overhead_subtracted", "clock_quantum_asserted", "historical_cause_proved"):
        require(clock[field] is False, "forbidden clock assertion: " + field)
    frequency = integer(clock["qpc_frequency_hz"], "frequency", 1)
    origin_pair = pair(clock["go_origin_qpc_bracket"], "origin")
    require(len(clock["cases"]) == 3, "three clock cases required")
    cases = []
    for row, old, (name, count) in zip(clock["cases"], original["cases"], CASES):
        require(row["name"] == name and integer(row["rpc_count"], "clock RPC count") == count
                and integer(row["rpc_ns"], "clock RPC ns") == old["rpc_ns"], "clock case/original fields differ")
        go_before = origin(row["go_origin_before_ns"], name + ".go_before")
        q_before = read(row["qpc_before"], name + ".qpc_before")
        q_after = read(row["qpc_after"], name + ".qpc_after")
        go_after = origin(row["go_origin_after_ns"], name + ".go_after")
        ticks, span, rpc = q_after - q_before, go_after - go_before, row["rpc_ns"]
        observe(rpc >= 0 and rpc <= span, name + ": RPC Go interval is negative or exceeds enclosing Go interval")
        observe(all(old[key] >= 0 for key in ("start_ns", "stop_ns", "case_ns")), name + ": negative original Go duration")
        observe(old["start_ns"] + rpc + old["stop_ns"] <= old["case_ns"], name + ": disjoint original intervals exceed case duration")
        classification = ("NONZERO_RPC_GO" if rpc != 0 else "ZERO_QPC_INTERVAL_TOO_SMALL"
                          if ticks <= 1 else "ZERO_GO_FLAT_QPC_ADVANCED" if span == 0 else "ZERO_GO_ORIGIN_ADVANCED")
        cases.append({"name": name, "rpc_count": count, "rpc_ns": rpc,
            "go_origin_before_ns": go_before, "go_origin_after_ns": go_after, "go_origin_span_ns": span,
            "qpc_before": q_before, "qpc_after": q_after, "qpc_delta_ticks": ticks,
            "qpc_enclosing_ns": rational(Fraction(ticks * 10**9, frequency)),
            "rpc_block_ns_per_rpc": rational(Fraction(rpc, count)), "observation": classification})
    costs = clock["read_costs"]
    require(integer(costs["samples_per_kind"], "cost samples") == 32, "cost sample count differs")
    kinds = ("qpc_pairs", "go_now_since", "go_origin_since")
    require(all(len(costs[kind]) == 32 for kind in kinds), "32 samples per cost kind required")
    cost_deltas, timer_values = defaultdict(list), []
    # The source interleaves all three kinds for each index. Group-wise flattening
    # would invent reversals and miss real cross-kind ordering defects.
    for i in range(32):
        for kind in kinds:
            row = costs[kind][i]
            before, after = pair(row, "cost." + kind + "." + str(i))
            cost_deltas[kind].append(Fraction((after - before) * 10**9, frequency))
            if kind == "go_now_since":
                value = integer(row["go_value_ns"], "empty Go timer")
                observe(value >= 0, "negative empty Go timer")
                timer_values.append(value)
            elif kind == "go_origin_since":
                origin(row["go_value_ns"], "cost.origin." + str(i))
    transitions = clock["transitions"]
    budget = (frequency + 19) // 20
    for field, expected in (("requested_budget_ns", 50_000_000), ("requested_budget_ticks", budget),
                            ("max_samples", 64), ("requested_pause_ns", 1_000_000)):
        require(integer(transitions[field], field) == expected, "transition limit differs: " + field)
    samples = transitions["samples"]
    require(1 <= len(samples) <= 64, "transition sample count outside 1..64")
    tuples, transition_values = [], []
    for i, row in enumerate(samples):
        before, after = pair(row, "transition." + str(i))
        transition_values.append(origin(row["go_value_ns"], "transition.origin." + str(i)))
        tuples.append((before, after, row["before"]["ok"] and row["after"]["ok"]))
    first, derived_reason, observed = tuples[0][0], None, None
    previous = first
    for i, (before, after, ok) in enumerate(tuples):
        observed = None
        if not ok:
            derived_reason = "counter_failure"
        elif before < previous or after < before:
            derived_reason = "counter_order_ambiguous_or_reversed"
        else:
            observed = after - first
            if observed >= budget:
                derived_reason = "qpc_budget"
            elif i == 63:
                derived_reason = "sample_cap"
        if derived_reason is not None:
            require(i == len(tuples) - 1, "transition samples continue after source stop condition")
            break
        previous = after
    require(derived_reason is not None and transitions["stop_reason"] == derived_reason, "transition stop reason contradicts raw samples")
    if observed is None:
        require(transitions["observed_qpc_elapsed_ticks"] is None, "failed transition retained elapsed ticks")
    else:
        require(integer(transitions["observed_qpc_elapsed_ticks"], "observed QPC ticks", 0, U64_MAX) == observed,
                "transition elapsed ticks differ")
    failures = sum(not ok for _, _, ok in reads)
    require(integer(clock["qpc_query_failures"], "query failures", 0) == failures, "query failure count differs")
    observe(failures == 0, "QPC query failed")
    observe(derived_reason not in ("counter_failure", "counter_order_ambiguous_or_reversed"), "transition counter failure/reversal")
    for previous, current in zip(reads, reads[1:]):
        observe(not (previous[2] and current[2]) or current[1] >= previous[1],
                "QPC order reversed: " + previous[0] + " -> " + current[0])
    for label, value in origin_values:
        observe(value >= 0, "negative origin-relative Go reading: " + label)
    for previous, current in zip(origin_values, origin_values[1:]):
        observe(current[1] >= previous[1], "Go origin readings reversed: " + previous[0] + " -> " + current[0])
    require(len(reads) == 200 + 2 * len(samples) and len(reads) <= 328, "QPC read count differs")
    steps = [b - a for a, b in zip(transition_values, transition_values[1:])]
    inconclusive = derived_reason == "sample_cap" and not any(value > 0 for value in steps)
    qualified = not errors
    for row in cases:
        row["clock_evidence_qualified"] = qualified
    return {"qualified": qualified, "errors": errors, "frequency_hz": frequency,
        "raw_qpc_first": reads[0][1], "raw_qpc_last": reads[-1][1], "qpc_read_count": len(reads),
        "cases": cases, "qpc_read_cost_enclosing_ns": {kind: distribution(values, "ns") for kind, values in cost_deltas.items()},
        "empty_go_timer_ns": distribution(timer_values, "ns"),
        "transitions": {"samples": len(samples), "derived_stop_reason": derived_reason,
            "elapsed_ticks": observed, "elapsed_ns": rational(Fraction(observed * 10**9, frequency)) if observed is not None else None,
            "budget_ticks": budget, "overshoot_ticks": max(0, observed - budget) if observed is not None else None,
            "go_steps_ns": steps, "zero_step_count": steps.count(0),
            "positive_steps_ns": distribution([value for value in steps if value > 0], "ns"),
            "sample_cap_without_transition": inconclusive},
        "origin_qpc_bracket": {"before": origin_pair[0], "after": origin_pair[1]}}


def grouped_distributions(arms):
    groups = defaultdict(list)
    for arm in arms:
        if arm.get("clock", {}).get("qualified"):
            for case in arm["clock"]["cases"]:
                groups[(arm["arm"], case["name"], case["rpc_count"])].append(case)
    return [{"arm": arm, "case": name, "rpc_count_per_block": count, "sample_unit": "one case RPC block",
             "rpc_go_ns": distribution([row["rpc_ns"] for row in rows], "ns"),
             "qpc_enclosing_ns": distribution([Fraction(**row["qpc_enclosing_ns"]) for row in rows], "ns"),
             "observations": dict(Counter(row["observation"] for row in rows))}
            for (arm, name, count), rows in sorted(groups.items())]


def receive(manifest, base, candidate, oracle_raw):
    report = {"schema": "c-clock-receiver-report-v1", "evidence_kind": manifest.get("evidence_kind"),
        "status": "INPUT_REJECTED", "errors": [], "arms": [],
        "historical": {"zero_samples": 7, "exact_cause": "UNRESOLVED", "reclassified": False},
        "performance_improvement_asserted": False, "clock_quantum_asserted": False,
        "overhead_subtracted": False, "raw_artifacts_modified": False,
        "native_execution_performed_by_receiver": False}
    try:
        require(manifest["schema"] == "c-clock-receiver-input-v1", "input schema differs")
        require(manifest["evidence_kind"] in ("native-original", "synthetic-fixture"), "evidence kind required")
        require(manifest["root_native_closure_accepted"] is True, "root must accept original native closure before data reading")
        require(manifest["input_admission"]["accepted_by_root"] is True, "root input admission required")
        hash_text(manifest["input_admission"]["evidence_sha256"], "input admission evidence")
        require(manifest["source_commit"] == SOURCE and manifest["source_tree"] == TREE, "exact Source3ebe required")
        require(re.fullmatch(r"[0-9a-f]{40}", manifest["publication_guard_commit"]), "publication guard commit required")
        require(hash_text(manifest["guard_sha256"], "guard hash") == GUARD_SHA, "unchanged original guard required")
        require(len(candidate) == 20103 and digest(candidate) == CANDIDATE_SHA
                and len(oracle_raw) == 5326 and digest(oracle_raw) == ORACLE_SHA, "published candidate/oracle bytes differ")
        oracle = json_load(oracle_raw)
        require(oracle["expected_order"] == ORDER and oracle["total_cases"] == 12 and oracle["total_rpc"] == 264,
                "published oracle contract differs")
        for pin in (manifest["dll"], manifest["helper"], manifest["hosts"]["go"], manifest["hosts"]["rust"]):
            integer(pin["bytes"], "admitted binary bytes", 1)
            hash_text(pin["sha256"], "admitted binary hash")
        require(manifest["hosts"]["go"]["sha256"] != manifest["hosts"]["rust"]["sha256"], "marked/unmarked host hashes must differ")
        overlay = artifact(manifest["executed_overlay"], base)
        before = ('const rustAdoptionDLLSHA = "' + OLD_DLL_SHA + '"').encode()
        after = ('const rustAdoptionDLLSHA = "' + manifest["dll"]["sha256"] + '"').encode()
        require(candidate.count(before) == 1 and overlay == candidate.replace(before, after, 1),
                "executed overlay is not the permitted DLL-pin-only derivative")
        require(len(manifest["arms"]) == 4 and [row["arm"] for row in manifest["arms"]] == ORDER, "Go-Rust-Rust-Go order required")
        frozen = None
        if "frozen_inputs" in manifest:
            frozen = json_load(artifact(manifest["frozen_inputs"], base))
            require(manifest["frozen_inputs"]["sha256"] == manifest["input_admission"]["evidence_sha256"], "frozen input admission differs")
            require(frozen["schema"] == "c-clock-frozen-native-inputs-v1" and frozen["status"] == "INPUTS_FROZEN"
                    and frozen["source_commit"] == SOURCE and frozen["source_tree"] == TREE, "original frozen source binding differs")
            require([row["arm"] for row in frozen["configs"]] == ORDER, "frozen config order differs")
            frozen_roles = {row["role"]: row for row in frozen["artifacts"]}
            for role, pin in (("helper", manifest["helper"]), ("go", manifest["hosts"]["go"]),
                              ("rust", manifest["hosts"]["rust"]), ("go_dll", manifest["dll"]),
                              ("rust_dll", manifest["dll"]), ("overlay", manifest["executed_overlay"])):
                require((frozen_roles[role]["bytes"], frozen_roles[role]["sha256"]) == (pin["bytes"], pin["sha256"]),
                        "frozen artifact pin differs: " + role)
        report["clock_context"] = {"os_observation": frozen.get("os_observation") if frozen else manifest.get("os_observation"),
            "boot_identity": "NOT_ESTABLISHED_FROM_OS_UPTIME_METADATA",
            "additional_boot_probe_required_by_receiver": False}
        report["input_admission"] = {"accepted_by_root": True, "evidence_sha256": manifest["input_admission"]["evidence_sha256"],
            "source_commit": SOURCE, "source_tree": TREE,
            "candidate_sha256": CANDIDATE_SHA, "oracle_sha256": ORACLE_SHA,
            "executed_overlay_sha256": digest(overlay), "dll": manifest["dll"], "helper": manifest["helper"], "hosts": manifest["hosts"]}
        receiving_keys, identities = set(), []
        for index, row in enumerate(manifest["arms"], 1):
            require(integer(row["ordinal"], "arm ordinal") == index, "arm ordinal differs")
            raw, native = receive_native(row, manifest, base, frozen)
            key = (native["native_receipt_sha256"], native["command_index"])
            require(key not in receiving_keys, "same original command counted twice")
            receiving_keys.add(key)
            arm = {"ordinal": index, "arm": row["arm"], "native_receiving": native,
                   "original_consumer_closure": "UNVERIFIED", "clock": {"qualified": False}}
            report["arms"].append(arm)
            try:
                original, clock_raw, clock_error, terminal = parse_stdout(raw)
                arm["terminal"] = terminal
                identities.extend(original_closure(original, row["arm"], manifest))
                arm["original_consumer_closure"] = "PASS"
                arm["original_cases"] = original["cases"]
                require(clock_error is None, clock_error or "clock receipt unavailable")
                arm["clock"] = analyze_clock(json_load(clock_raw), original)
                if not terminal["pass_no_skip"] or native["host_exit_code"] != 0:
                    arm["clock"]["qualified"] = False
                    arm["clock"]["errors"].append("host requires terminal PASS/no SKIP and exit zero")
                    for case in arm["clock"]["cases"]:
                        case["clock_evidence_qualified"] = False
            except (Rejected, KeyError, TypeError, ValueError, IndexError) as error:
                arm["clock"] = {"qualified": False, "errors": [str(error)]}
        require(len(identities) == 12 and len(set(identities)) == 12, "12 distinct original creation identities required")
        valid = all(arm["clock"]["qualified"] for arm in report["arms"])
        if valid:
            clocks = [arm["clock"] for arm in report["arms"]]
            if len({clock["frequency_hz"] for clock in clocks}) != 1:
                report["errors"].append("frequency differs across the four original consumer captures")
                valid = False
            for previous, current in zip(clocks, clocks[1:]):
                if current["raw_qpc_first"] < previous["raw_qpc_last"]:
                    report["errors"].append("four original QPC ranges contradict serialized order")
                    valid = False
        report["original_consumer_cases"] = sum(len(arm.get("original_cases", [])) for arm in report["arms"])
        report["original_rpc_count"] = sum(row["rpc_count"] for arm in report["arms"] for row in arm.get("original_cases", []))
        require(report["original_consumer_cases"] == 12 and report["original_rpc_count"] == 264, "received totals differ")
        report["distributions"] = grouped_distributions(report["arms"]) if valid else []
        received_cases = [row for arm in report["arms"] for row in arm.get("original_cases", [])]
        report["zero_rpc_case_blocks"] = sum(row["rpc_ns"] == 0 for row in received_cases)
        report["zero_not_reproduced"] = report["zero_rpc_case_blocks"] == 0
        report["strong_distinguishing_zero_blocks"] = sum(
            row["observation"] == "ZERO_GO_FLAT_QPC_ADVANCED" for arm in report["arms"]
            for row in arm["clock"].get("cases", []) if valid)
        inconclusive = any(arm["clock"].get("transitions", {}).get("sample_cap_without_transition") for arm in report["arms"])
        report["status"] = "CLOCK_UNQUALIFIED" if not valid else "CLOCK_INCONCLUSIVE" if inconclusive else "CLOCK_QUALIFIED"
    except (Rejected, KeyError, TypeError, ValueError, OSError, IndexError) as error:
        report["errors"].append(str(error))
    return report


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--input", type=Path, required=True)
    parser.add_argument("--candidate", type=Path, required=True)
    parser.add_argument("--oracle", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    for path in (args.input, args.candidate, args.oracle):
        ordinary_file(path)
    input_raw = args.input.read_bytes()
    manifest = json_load(input_raw)
    report = receive(manifest, args.input.absolute().parent, args.candidate.read_bytes(), args.oracle.read_bytes())
    report["input_manifest_sha256"] = digest(input_raw)
    report["receiver_sha256"] = digest(Path(__file__).read_bytes())
    raw = (json.dumps(report, ensure_ascii=False, sort_keys=True, indent=2) + "\n").encode()
    with args.output.open("xb") as stream:
        stream.write(raw)
    require(args.output.read_bytes() == raw, "report readback differs")
    print(json.dumps({"status": report["status"], "evidence_kind": report["evidence_kind"],
                      "report_bytes": len(raw), "report_sha256": digest(raw)}))
    return 0 if report["status"] == "CLOCK_QUALIFIED" else 3 if report["status"] == "CLOCK_INCONCLUSIVE" else 2


if __name__ == "__main__":
    sys.exit(main())
