"""Synthetic parser/oracle tests. No native work, performance result or old evidence.

Fixtures stay under this owned directory for review; no cleanup deletes evidence.
"""
import copy
import json
from pathlib import Path
import tempfile
import unittest

import receive_clock as receiver

HERE = Path(__file__).absolute().parent
REFERENCE = HERE.parent / "c-clock-20261129"
CANDIDATE = (REFERENCE / "zz_rust_adoption_stdio_consumer_windows_test.go").read_bytes()
ORACLE = (REFERENCE / "oracle-plan.json").read_bytes()


def encoded(value):
    return json.dumps(value, ensure_ascii=False, separators=(",", ":")).encode()


def observations(index, arm):
    value = 2**53 + 9000 + index * 10_000_000

    def reading(advance=2):
        nonlocal value
        result = {"ticks": value, "ok": True}
        value += advance
        return result

    origin = {"before": reading(), "after": reading()}
    originals, clocks = [], []
    for j, (name, count) in enumerate(receiver.CASES):
        rpc = 0 if j == 0 else 10
        originals.append({"name": name, "rpc_count": count, "start_ns": 1, "rpc_ns": rpc,
            "stop_ns": 1, "case_ns": 20,
            "original_identity": {"Known": True, "PID": 1000 + index * 10 + j,
                                  "StartedAt": "", "NativeBirthFILETIME": 134000000000000000 + index * 10 + j},
            "original_exit_code": 0, "go_job_selected": arm == "go", "original_job_exited": True,
            "members_exited": False, "accounting_known": False, "final_active": 0,
            "handles_closed": True, "files_closed": 6, "owned_completion_signals_received": 8,
            "same_original_owner": True, "same_terminal_receipt": True, "same_stop_deadline": True,
            "received_before_stop_deadline": True, "stop_deadline": "2026-11-29T20:00:00+03:00",
            "primary_canceled": name == "lifetime-cancel", "complete": True})
        clocks.append({"name": name, "rpc_count": count, "rpc_ns": rpc,
            "go_origin_before_ns": (10, 20, 50)[j], "go_origin_after_ns": (10, 40, 70)[j],
            "qpc_before": reading(10), "qpc_after": reading()})
    costs = {"samples_per_kind": 32, "qpc_pairs": [], "go_now_since": [], "go_origin_since": []}
    for j in range(32):
        costs["qpc_pairs"].append({"before": reading(), "after": reading()})
        costs["go_now_since"].append({"before": reading(), "go_value_ns": j % 2, "after": reading()})
        costs["go_origin_since"].append({"before": reading(), "go_value_ns": 80 + j, "after": reading()})
    transitions = []
    for j in range(3):
        transitions.append({"before": reading(5), "go_value_ns": 120 + 10 * j, "after": reading(250000)})
    elapsed = transitions[-1]["after"]["ticks"] - transitions[0]["before"]["ticks"]
    original = {"schema": "rust-real-stdio-consumer-v1", "arm": arm, "source_commit": receiver.SOURCE,
        "helper_sha256": "c" * 64, "compiled_rust_mark": "d" * 64 if arm == "rust" else "",
        "cases": originals, "case_count": 3, "rpc_count": 66, "production_launch_seams_used": False,
        "session_setup": "existing-createSession-without-initialize-RPC", "performance_improvement_asserted": False}
    clock = {"schema": "rust-real-stdio-consumer-clock-diagnostic-v1", **{key: original[key] for key in (
        "arm", "source_commit", "helper_sha256", "compiled_rust_mark")}, "base_overlay_sha256": receiver.BASE_SHA,
        "qpc_frequency_hz": 10_000_000, "go_origin_qpc_bracket": origin, "cases": clocks,
        "read_costs": costs, "transitions": {"requested_budget_ns": 50_000_000, "requested_budget_ticks": 500000,
            "max_samples": 64, "requested_pause_ns": 1000000, "samples": transitions,
            "observed_qpc_elapsed_ticks": elapsed, "stop_reason": "qpc_budget"}, "qpc_query_failures": 0,
        "probe_order": "go-origin-before,qpc-before,original-rpc-timer-and-loop,qpc-after,go-origin-after",
        "qpc_interval_scope": "enclosing-original-rpc-and-its-Go-timer-reads", "overhead_subtracted": False,
        "clock_quantum_asserted": False, "historical_cause_proved": False}
    return original, clock


def stdout(original, clock):
    lines = ["=== RUN   " + receiver.TEST] + ["=== RUN   " + receiver.TEST + "/" + name for name, _ in receiver.CASES]
    lines.extend([receiver.ORIGINAL_MARKER + encoded(original).decode(), receiver.CLOCK_MARKER + encoded(clock).decode(),
                  "--- PASS: " + receiver.TEST + " (0.01s)"])
    lines.extend("    --- PASS: " + receiver.TEST + "/" + name + " (0.00s)" for name, _ in receiver.CASES)
    return ("\n".join(lines) + "\nPASS\n").encode()


def command(argv, out, err=b""):
    native = {"direct_exit_code": 0, "direct_reaped": True, "active_zero": True,
              "job_terminated": False, "handles_closed": True, "issues": []}
    io = {name: {"worker_complete": True, "eof": True, "pipe_close_returned": True,
                 "capture_close_returned": True, "error": None, "limit_exceeded": False,
                 "bytes_seen": len(raw), "bytes_stored": len(raw)} for name, raw in (("stdout", out), ("stderr", err))}
    return {"argv": argv, "native": native, "exit_code": 0, "quiescence_state": "complete",
            "work_seconds": 190, "cleanup_seconds": 10,
            "original_owner_retained": True, "original_readers_joined": True, "captures_measured": True,
            "stdin_mode": "null", "timed_out": False, "work_deadline_exceeded": False, "cleanup_deadline_exceeded": False,
            "io": io, "completion_receiving": {"lifecycle_state": "CLOSED", "native": native, "io": io},
            "worker_join_observations": [{"joined": True, "alive_after": False, "join_error_count": 0}] * 2,
            "stdout_sha256": receiver.digest(out), "stderr_sha256": receiver.digest(err)}


def fixture(change=None, raw_change=None, native_change=None):
    base = Path(tempfile.mkdtemp(prefix="synthetic-", dir=HERE / "synthetic-fixtures"))

    def save(name, raw):
        path = base / name
        with path.open("xb") as stream:
            stream.write(raw)
        return {"path": name, "bytes": len(raw), "sha256": receiver.digest(raw)}

    overlay = CANDIDATE.replace(receiver.OLD_DLL_SHA.encode(), ("d" * 64).encode(), 1)
    manifest = {"schema": "c-clock-receiver-input-v1", "evidence_kind": "synthetic-fixture",
        "root_native_closure_accepted": True,
        "input_admission": {"accepted_by_root": True, "evidence_sha256": "1" * 64},
        "machine_boot_scope": {"id": "synthetic-only-boot", "accepted_by_root": True, "evidence_sha256": "2" * 64},
        "source_commit": receiver.SOURCE, "source_tree": receiver.TREE, "publication_guard_commit": "3" * 40,
        "guard_sha256": receiver.GUARD_SHA, "executed_overlay": save("executed-overlay.go", overlay),
        "dll": {"bytes": 1, "sha256": "d" * 64}, "helper": {"bytes": 1, "sha256": "c" * 64},
        "hosts": {"go": {"bytes": 1, "sha256": "a" * 64}, "rust": {"bytes": 1, "sha256": "b" * 64}}, "arms": []}
    for index, arm in enumerate(receiver.ORDER):
        original, clock = observations(index, arm)
        if change:
            change(index, original, clock)
        raw = stdout(original, clock)
        if raw_change:
            raw = raw_change(index, raw)
        input_keys = {role: "D:\\synthetic-only\\" + name for role, name in (
            ("host", arm + "\\mcphub.exe"), ("helper", "helper.exe"), ("dll", arm + "\\mcphub-owner.dll"),
            ("overlay", "source\\internal\\daemon\\zz_rust_adoption_stdio_consumer_windows_test.go"))}
        pins = {"host": manifest["hosts"][arm]["sha256"], "helper": manifest["helper"]["sha256"],
                "dll": manifest["dll"]["sha256"], "overlay": manifest["executed_overlay"]["sha256"]}
        step = "synthetic-clock-" + str(index + 1)
        host = command([input_keys["host"], "-test.run=^" + receiver.TEST + "$", "-test.v=true", "-test.count=1", "-test.timeout=180s"], raw)
        receipt = {"status": "PASS", "expected_head": manifest["publication_guard_commit"], "guard_sha256": receiver.GUARD_SHA,
            "command_quiescence": {"complete": True}, "commands": [command(["git", "rev-parse", "HEAD"], b""), host],
            "step_inputs": [{"name": step, "files": {input_keys[key]: value for key, value in pins.items()}}]}
        if native_change:
            native_change(index, receipt)
        receipt_bytes = (json.dumps(receipt, indent=2) + "\n").replace("\n", "\r\n").encode()
        receipt_pin = save(str(index) + "-receipt.json", receipt_bytes)
        root = {"receipt_sha256": receipt_pin["sha256"], "original_controller_reaped": True,
                "controller_capture_handles_closed": True, "controller_exit_code": 0}
        manifest["arms"].append({"ordinal": index + 1, "arm": arm, "machine_boot_scope": "synthetic-only-boot",
            "stdout": save(str(index) + "-stdout.txt", raw), "stderr": save(str(index) + "-stderr.txt", b""),
            "native_receipt": receipt_pin, "root_receiving": save(str(index) + "-root.json", encoded(root)),
            "command_index": 1, "step_name": step, "input_keys": input_keys})
    save("input.json", encoded(manifest))
    return manifest, base


def run_fixture(**kwargs):
    manifest, base = fixture(**kwargs)
    return receiver.receive(manifest, base, CANDIDATE, ORACLE)


class ReceiverTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        (HERE / "synthetic-fixtures").mkdir(exist_ok=True)

    def test_valid_large_integers_interleaved_cost_order_and_totals(self):
        report = run_fixture()
        self.assertEqual(report["status"], "CLOCK_QUALIFIED", report)
        self.assertEqual((report["original_consumer_cases"], report["original_rpc_count"]), (12, 264))
        self.assertEqual(report["arms"][0]["clock"]["cases"][0]["observation"], "ZERO_GO_FLAT_QPC_ADVANCED")
        self.assertGreater(report["arms"][0]["clock"]["raw_qpc_first"], 2**53)
        self.assertEqual(report["arms"][0]["clock"]["cases"][0]["qpc_enclosing_ns"], {"numerator": 1000, "denominator": 1})
        self.assertEqual(len(report["distributions"]), 6)
        self.assertTrue(all(row["rpc_go_ns"]["n"] == 2 for row in report["distributions"]))
        self.assertEqual(report["historical"], {"zero_samples": 7, "exact_cause": "UNRESOLVED", "reclassified": False})

    def test_bool_integer_is_rejected_and_original_closure_preserved(self):
        def change(i, original, clock):
            if i == 0:
                clock["qpc_frequency_hz"] = True
        report = run_fixture(change=change)
        self.assertEqual(report["status"], "CLOCK_UNQUALIFIED")
        self.assertEqual(report["arms"][0]["original_consumer_closure"], "PASS")

    def test_out_of_range_tick_is_rejected(self):
        def change(i, original, clock):
            if i == 0:
                clock["cases"][0]["qpc_before"]["ticks"] = 2**63
        self.assertEqual(run_fixture(change=change)["status"], "CLOCK_UNQUALIFIED")

    def test_duplicate_json_key_rejected_without_losing_original_receipt(self):
        def change(i, raw):
            return raw.replace(b'"qpc_frequency_hz":10000000', b'"qpc_frequency_hz":10000000,"qpc_frequency_hz":10000000') if i == 0 else raw
        report = run_fixture(raw_change=change)
        self.assertEqual(report["status"], "CLOCK_UNQUALIFIED")
        self.assertEqual(report["arms"][0]["original_consumer_closure"], "PASS")

    def test_float_tick_rejected(self):
        def change(i, raw):
            return raw.replace(b'"qpc_frequency_hz":10000000', b'"qpc_frequency_hz":1e7') if i == 0 else raw
        self.assertEqual(run_fixture(raw_change=change)["status"], "CLOCK_UNQUALIFIED")

    def test_missing_clock_preserves_original_closure(self):
        def change(i, raw):
            return b"\n".join(line for line in raw.split(b"\n") if not line.startswith(receiver.CLOCK_MARKER.encode())) if i == 0 else raw
        report = run_fixture(raw_change=change)
        self.assertEqual(report["status"], "CLOCK_UNQUALIFIED")
        self.assertEqual(report["arms"][0]["original_consumer_closure"], "PASS")

    def test_duplicate_clock_rejected(self):
        def change(i, raw):
            if i == 0:
                line = next(line for line in raw.splitlines(True) if line.startswith(receiver.CLOCK_MARKER.encode()))
                return raw.replace(line, line + line)
            return raw
        self.assertEqual(run_fixture(raw_change=change)["status"], "CLOCK_UNQUALIFIED")

    def test_qpc_pair_reversal_is_unqualified(self):
        def change(i, original, clock):
            if i == 0:
                clock["cases"][0]["qpc_after"]["ticks"] = clock["cases"][0]["qpc_before"]["ticks"] - 1
        self.assertEqual(run_fixture(change=change)["status"], "CLOCK_UNQUALIFIED")

    def test_cross_kind_qpc_reversal_is_unqualified(self):
        def change(i, original, clock):
            if i == 0:
                clock["read_costs"]["go_now_since"][0]["before"]["ticks"] = clock["read_costs"]["qpc_pairs"][0]["before"]["ticks"]
        self.assertEqual(run_fixture(change=change)["status"], "CLOCK_UNQUALIFIED")

    def test_go_origin_reversal_is_unqualified(self):
        def change(i, original, clock):
            if i == 0:
                clock["read_costs"]["go_origin_since"][1]["go_value_ns"] = 0
        self.assertEqual(run_fixture(change=change)["status"], "CLOCK_UNQUALIFIED")

    def test_mismatched_rpc_field_is_unqualified(self):
        def change(i, original, clock):
            if i == 0:
                clock["cases"][0]["rpc_ns"] = 1
        self.assertEqual(run_fixture(change=change)["status"], "CLOCK_UNQUALIFIED")

    def test_small_qpc_interval_is_kept_without_strong_conclusion(self):
        def change(i, original, clock):
            clock["cases"][0]["qpc_after"]["ticks"] = clock["cases"][0]["qpc_before"]["ticks"] + (i % 2)
        report = run_fixture(change=change)
        self.assertEqual(report["status"], "CLOCK_QUALIFIED")
        self.assertTrue(all(arm["clock"]["cases"][0]["observation"] == "ZERO_QPC_INTERVAL_TOO_SMALL" for arm in report["arms"]))

    def test_zero_rpc_with_advancing_go_origin_is_kept(self):
        def change(i, original, clock):
            clock["cases"][0]["go_origin_after_ns"] = 11
        report = run_fixture(change=change)
        self.assertEqual(report["status"], "CLOCK_QUALIFIED")
        self.assertEqual(report["arms"][0]["clock"]["cases"][0]["observation"], "ZERO_GO_ORIGIN_ADVANCED")

    def test_forged_transition_stop_reason_is_rejected(self):
        def change(i, original, clock):
            if i == 0:
                clock["transitions"]["stop_reason"] = "sample_cap"
        self.assertEqual(run_fixture(change=change)["status"], "CLOCK_UNQUALIFIED")

    def test_transition_cannot_continue_after_budget(self):
        def change(i, original, clock):
            if i == 0:
                clock["transitions"]["samples"].append(copy.deepcopy(clock["transitions"]["samples"][-1]))
        self.assertEqual(run_fixture(change=change)["status"], "CLOCK_UNQUALIFIED")

    def test_sample_cap_without_go_transition_is_inconclusive(self):
        def change(i, original, clock):
            base = clock["transitions"]["samples"][0]["before"]["ticks"]
            rows = [{"before": {"ticks": base + 2 * j, "ok": True}, "go_value_ns": 120,
                     "after": {"ticks": base + 2 * j + 1, "ok": True}} for j in range(64)]
            clock["transitions"].update(samples=rows, stop_reason="sample_cap", observed_qpc_elapsed_ticks=127)
        report = run_fixture(change=change)
        self.assertEqual(report["status"], "CLOCK_INCONCLUSIVE")
        self.assertEqual(report["arms"][0]["clock"]["qpc_read_count"], 328)

    def test_counter_failure_preserves_original_closure(self):
        def change(i, original, clock):
            if i == 0:
                sample = clock["transitions"]["samples"][0]
                sample["after"].update(ok=False, error="synthetic failure")
                clock["transitions"].update(samples=[sample], stop_reason="counter_failure", observed_qpc_elapsed_ticks=None)
                clock["qpc_query_failures"] = 1
        report = run_fixture(change=change)
        self.assertEqual(report["status"], "CLOCK_UNQUALIFIED")
        self.assertEqual(report["arms"][0]["original_consumer_closure"], "PASS")

    def test_terminal_skip_is_rejected(self):
        def change(i, raw):
            return raw.replace(b"--- PASS:", b"--- SKIP:", 1) if i == 0 else raw
        self.assertEqual(run_fixture(raw_change=change)["status"], "CLOCK_UNQUALIFIED")

    def test_forced_native_settlement_is_not_accepted(self):
        def change(i, receipt):
            if i == 0:
                receipt["commands"][1]["native"]["job_terminated"] = True
        self.assertEqual(run_fixture(native_change=change)["status"], "INPUT_REJECTED")

    def test_hash_failure_and_root_acceptance_are_admission_failures(self):
        manifest, base = fixture()
        manifest["arms"][0]["stdout"]["sha256"] = "0" * 64
        self.assertEqual(receiver.receive(manifest, base, CANDIDATE, ORACLE)["status"], "INPUT_REJECTED")
        manifest["root_native_closure_accepted"] = False
        manifest["executed_overlay"]["path"] = "../../must-never-be-read"
        result = receiver.receive(manifest, base, CANDIDATE, ORACLE)
        self.assertIn("root must accept", result["errors"][0])

    def test_order_and_derivative_are_pinned(self):
        manifest, base = fixture()
        manifest["arms"][1]["arm"] = "go"
        self.assertEqual(receiver.receive(manifest, base, CANDIDATE, ORACLE)["status"], "INPUT_REJECTED")
        manifest["arms"][1]["arm"] = "rust"
        manifest["dll"]["sha256"] = "f" * 64
        self.assertEqual(receiver.receive(manifest, base, CANDIDATE, ORACLE)["status"], "INPUT_REJECTED")

    def test_exact_nonintegral_conversion_and_frequency_mismatch(self):
        def change(i, original, clock):
            clock["qpc_frequency_hz"] = 10_000_001
            clock["transitions"]["requested_budget_ticks"] = 500001
        report = run_fixture(change=change)
        self.assertEqual(report["status"], "CLOCK_QUALIFIED")
        self.assertEqual(report["arms"][0]["clock"]["cases"][0]["qpc_enclosing_ns"],
                         {"numerator": 10_000_000_000, "denominator": 10_000_001})

        def mismatch(i, original, clock):
            if i == 0:
                change(i, original, clock)
        report = run_fixture(change=mismatch)
        self.assertEqual(report["status"], "CLOCK_UNQUALIFIED")
        self.assertIn("frequency differs", report["errors"][0])
        self.assertEqual(report["distributions"], [])

    def test_signed_qpc_cross_zero_retains_exact_delta(self):
        def change(i, original, clock):
            if i != 0:
                return
            shift = clock["cases"][0]["qpc_before"]["ticks"] + 1

            def walk(value):
                if isinstance(value, dict):
                    if set(value) == {"ticks", "ok"}:
                        value["ticks"] -= shift
                    else:
                        for child in value.values():
                            walk(child)
                elif isinstance(value, list):
                    for child in value:
                        walk(child)
            walk(clock)
        report = run_fixture(change=change)
        self.assertEqual(report["status"], "CLOCK_QUALIFIED")
        case = report["arms"][0]["clock"]["cases"][0]
        self.assertEqual((case["qpc_before"], case["qpc_after"], case["qpc_delta_ticks"]), (-1, 9, 10))

    def test_wrong_query_failure_count_is_rejected(self):
        def change(i, original, clock):
            if i == 0:
                clock["qpc_query_failures"] = 1
        self.assertEqual(run_fixture(change=change)["status"], "CLOCK_UNQUALIFIED")

    def test_original_closure_predicate_cannot_be_weakened(self):
        def change(i, original, clock):
            if i == 0:
                original["cases"][0].update(original_job_exited=False, members_exited=True, accounting_known=False)
        self.assertEqual(run_fixture(change=change)["status"], "INPUT_REJECTED")

    def test_original_host_budgets_cannot_be_extended(self):
        def change(i, receipt):
            if i == 0:
                receipt["commands"][1]["cleanup_seconds"] = 20
        self.assertEqual(run_fixture(native_change=change)["status"], "INPUT_REJECTED")

    def test_serialized_ranges_cannot_overlap_backwards(self):
        def change(i, original, clock):
            if i == 1:
                clock["go_origin_qpc_bracket"]["before"]["ticks"] = 2**53 + 9000
        report = run_fixture(change=change)
        self.assertEqual(report["status"], "CLOCK_UNQUALIFIED")
        self.assertIn("serialized order", report["errors"][0])


if __name__ == "__main__":
    unittest.main(verbosity=2)
