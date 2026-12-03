"""Synthetic controls for the relay evidence runner; no Go tools are started."""
import contextlib
import io
import json
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

RUNNER = Path(__file__).with_name("run.py")
PROBE = Path("internal/daemon/relay_binary_probe_windows_test.go")


class EvidenceRunnerTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)
        self.source = root / "source"
        (self.source / PROBE).parent.mkdir(parents=True)
        (self.source / PROBE).write_bytes(b"synthetic probe identity")
        self.work = root / "work"
        (self.work / "fixture").mkdir(parents=True)
        (self.work / "fixture" / "main.go").write_bytes(b"synthetic fixture identity")
        self.phase = self.work / "baseline"
        self.measure = {"processes": 1, "payload_bytes": 1024, "samples": 16,
                        "ready_working_set_sum_bytes": 4096, "post_load_working_set_sum_bytes": 8192,
                        "startup_median_ms": 2.0, "closed_loop_p50_ms": 0.5,
                        "closed_loop_p95_ms": 0.9, "owned_process_lifetime_cpu_ms": 1,
                        "qualification": "synthetic control"}
        self.timeout_command = None
        self.framed_partial_log = False
        self.malformed_rejection = False

    def fake_call(self, argv, *, env, stdout, stderr, **kwargs):
        command, *args = argv[1:]
        if command == self.timeout_command:
            stdout.write(b"incomplete")
            if self.framed_partial_log:
                stderr.write(b"partial stderr")
            raise subprocess.TimeoutExpired(argv, kwargs.get("timeout", 1))
        if command == "version":
            stdout.write(b"go version go-fixture\n")
        elif command == "build":
            Path(args[1]).write_bytes(b"synthetic relay")
        else:
            target = "TestRXRelayBinaryProbe"
            case_dir = Path(env["MCPHUB_RX_RELAY_EVIDENCE"])
            mode = env["MCPHUB_RX_PROBE_CONTROL"]
            reject = case_dir.parent.name == "fixed" and mode != "clean"
            action = "fail" if reject else "pass"
            events = [{"Action": action, "Test": target + "/processes_1"},
                      {"Action": action, "Test": target}, {"Action": action}]
            if reject:
                diagnostics = {"extra-tail": ("unexpected trailing", " relay response"),
                               "wrong-init-version": ("bad", " init"),
                               "wrong-call-version": ("wrong binary", " relay response")}
                first, second = diagnostics[mode]
                events.extend([
                    {"Action": "output", "Output": "    relay_binary_probe_windows_test.go:123: " + first},
                    {"Action": "output", "Output": second + "\n"},
                ])
                if self.malformed_rejection and mode == "extra-tail":
                    events.append({"Action": "output"})
            else:
                (case_dir / "relay-binary-1.json").write_text(json.dumps(self.measure), encoding="utf-8")
            for event in events:
                stdout.write((json.dumps(event) + "\n").encode())
            return subprocess.CompletedProcess(argv, int(reject))
        return subprocess.CompletedProcess(argv, 0)

    def invoke(self, *, phase="baseline", replay=False, forbid_execution=False):
        argv = [str(RUNNER), phase]
        for key, value in [
            ("source", self.source), ("work", self.work), ("module-cache", self.work),
            ("build-cache", self.work), ("goroot", self.work), ("go", "mock-go"),
            ("cc", self.work / "mock-cc"),
        ]:
            argv.extend(["--" + key, str(value)])
        if replay:
            argv.append("--check-existing")

        def forbidden(*args, **kwargs):
            self.fail("readback started an external command")

        with patch.object(sys, "argv", argv), patch("subprocess.CREATE_NO_WINDOW", 0, create=True), \
                patch("subprocess.run", side_effect=forbidden if forbid_execution else self.fake_call), \
                patch("subprocess.check_output", side_effect=forbidden if forbid_execution
                      else lambda *a, **k: "go version go-fixture"), \
                contextlib.redirect_stdout(io.StringIO()):
            with self.assertRaises(SystemExit) as exit:
                runpy.run_path(str(RUNNER))
            return exit.exception.code

    def read(self, name):
        return json.loads((self.phase / name).read_text(encoding="utf-8"))

    def test_build_timeout_preserves_partial_logs_and_fails(self):
        self.timeout_command = "build"
        self.framed_partial_log = True
        self.assertEqual(self.invoke(), 1)
        record = self.read("commands.json")[0]
        self.assertEqual(record["name"], "build-control")
        self.assertTrue(record["timed_out"])
        self.assertGreaterEqual(record["elapsed_seconds"], 0)
        self.assertEqual((self.phase / "build-control.stdout.jsonl").read_bytes(), b"incomplete")
        self.assertEqual((self.phase / "build-control.stderr.log").read_bytes(), b"partial stderr")

    def test_test_timeout_with_partial_json_records_failure(self):
        self.timeout_command = "test"
        self.assertEqual(self.invoke(), 1)
        records = self.read("commands.json")
        timed = [r for r in records if r["name"] == "clean"][0]
        self.assertTrue(timed["timed_out"])
        self.assertEqual([r["name"] for r in records], ["build-control", "go-version", "clean"])
        summary = self.read("summary.json")
        self.assertFalse(summary["all_expected_controls_matched"])
        self.assertEqual(summary["not_run"], ["extra-tail", "wrong-init-version", "wrong-call-version"])
        self.assertEqual(self.invoke(replay=True, forbid_execution=True), 1)

    def test_timeout_survives_an_unavailable_log_snapshot(self):
        self.timeout_command = "test"
        read_bytes = Path.read_bytes

        def held(path):
            if path.name == "clean.stdout.jsonl":
                raise PermissionError("synthetic sharing violation")
            return read_bytes(path)

        with patch.object(Path, "read_bytes", held):
            self.assertEqual(self.invoke(), 1)
        timed = [r for r in self.read("commands.json") if r["name"] == "clean"][0]
        self.assertTrue(timed["timed_out"])
        self.assertIsNone(timed["stdout_sha256"])
        self.assertEqual(timed["log_capture_errors"]["stdout"], "PermissionError")
        self.assertEqual(self.invoke(replay=True, forbid_execution=True), 1)

    def test_nonconforming_measurement_does_not_pass(self):
        self.measure["samples"] = 15
        self.assertEqual(self.invoke(), 1)
        self.assertFalse(self.read("summary.json")["cases"][0]["matched_expected_control"])

    def test_counts_alone_are_not_a_measurement(self):
        self.measure = {"processes": 1, "payload_bytes": 1024, "samples": 16}
        self.assertEqual(self.invoke(), 1)

    def test_positive_replay_never_executes_and_detects_replacement(self):
        self.assertEqual(self.invoke(), 0)
        self.assertEqual(self.invoke(replay=True, forbid_execution=True), 0)
        original = self.read("summary.json")
        self.assertTrue(original["cases"][0]["measurement_sha256"])
        leaf = self.phase / "clean" / "relay-binary-1.json"
        leaf.write_text(json.dumps(self.measure) + "\n", encoding="utf-8")
        self.assertEqual(self.invoke(replay=True, forbid_execution=True), 1)

    def test_version_timeout_cannot_pass(self):
        self.timeout_command = "version"
        self.assertEqual(self.invoke(), 1)
        record = [r for r in self.read("commands.json") if r["name"] == "go-version"][0]
        self.assertTrue(record["timed_out"])
        self.assertFalse(self.read("summary.json")["all_expected_controls_matched"])

    def test_fragmented_expected_rejection_is_retained(self):
        self.assertEqual(self.invoke(), 0)
        self.assertEqual(self.invoke(phase="fixed"), 0)
        self.assertEqual(self.invoke(phase="fixed", replay=True, forbid_execution=True), 0)
        summary = json.loads((self.work / "fixed" / "summary.json").read_text(encoding="utf-8"))
        for case in summary["cases"][1:]:
            self.assertTrue(case["expected_diagnostic_found"])
            self.assertFalse(case["measurement_receipt_written"])

    def test_malformed_rejection_event_is_not_an_expected_failure(self):
        self.assertEqual(self.invoke(), 0)
        self.malformed_rejection = True
        self.assertEqual(self.invoke(phase="fixed"), 1)
        summary = json.loads((self.work / "fixed" / "summary.json").read_text(encoding="utf-8"))
        self.assertFalse(summary["cases"][1]["matched_expected_control"])
        self.assertTrue(summary["cases"][2]["matched_expected_control"])

    def test_historical_measurements_are_not_retroactively_attested(self):
        self.assertEqual(self.invoke(), 0)
        summary = self.read("summary.json")
        for case in summary["cases"]:
            case.pop("measurement_sha256")
        (self.phase / "summary.json").write_text(json.dumps(summary), encoding="utf-8")
        surviving = [r for r in self.read("commands.json") if r["name"] != "go-version"]
        (self.phase / "commands.json").write_text(json.dumps(surviving), encoding="utf-8")
        self.assertEqual(self.invoke(replay=True, forbid_execution=True), 1)
        for case in self.read("summary-rechecked.json")["cases"]:
            self.assertFalse(case["measurement_receipt_verified"])

    def test_replay_refuses_log_from_different_arguments(self):
        self.assertEqual(self.invoke(), 0)
        commands = self.read("commands.json")
        clean = [r for r in commands if r["name"] == "clean"][0]
        clean["arguments"][-1] = "./internal/api"
        (self.phase / "commands.json").write_text(json.dumps(commands), encoding="utf-8")
        with self.assertRaisesRegex(RuntimeError, "retained command mismatch"):
            self.invoke(replay=True, forbid_execution=True)


if __name__ == "__main__":
    unittest.main()
