"""Offline B negative-control tests. Never launch the helper or write receipts."""
import hashlib
import json
from pathlib import Path
import runpy
import unittest
from unittest.mock import patch

HERE = Path(__file__).absolute().parent
composer = runpy.run_path(str(HERE / "compose_wrong_sha_packet.py"))
closed = runpy.run_path(str(HERE / "receive_closed.py"))
oracle = closed["oracle"]


def rendered():
    values = {"PROFILE": "b", "PACKET_REPR": r"E:\owner's full\negative-packet",
              "HOST_REPR": "TEST-PC", "SESSION_REPR": 9, "USER_DIGEST_REPR": "7" * 64,
              "PYTHON_PATH_REPR": r"C:\host's tools\python.exe", "PYTHON_SHA": "a" * 64}
    return {role: composer["P"]["render"]("wrong-sha/" + name, values)
            for role, name in composer["TEMPLATES"].items()}


def observation():
    source = r"D:\src\internal\api"
    binary = r"E:\runs\n000000000001\n\r\bin\api.test.exe"
    parent = r"E:\runs\n000000000002\n"
    args = ["-test.paniconexit0", "-test.v=test2json", "-test.timeout=5m0s", "-test.count=1"]
    digest = "2" * 64
    wrong = "0" + digest[1:]
    argv = ["namespace", "--test-binary", binary, "--expected-sha256", wrong, "--source-dir", source,
            "--repo", r"D:\src", "--go", "go", "--pwsh", "pwsh", "--parent", parent,
            "--test-timeout", "5m", "--request-sha256", "a" * 64, "--request-nonce", "b" * 32, "--", *args]
    binding = {"request_sha256": argv[18], "request_nonce": argv[20], "binary": binary, "expected_sha256": wrong,
               "source_dir": source, "parent": parent, "args": args, "controller_argv": argv, "test_state_path_env": False}
    marks = [{"stage": stage, "elapsed_ns": i} for i, stage in enumerate(oracle["STAGES"])]
    failure = oracle["FAILURE_PREFIX"] + json.dumps(marks) + ": " + oracle["FAILURE"]
    proof = {"schema": "api-namespace-prechild-refusal-v1", "binding": binding,
             "contained_stage_entered": False, "failure": failure}
    stderr = ("recovery namespace fixture: " + failure + "\n").encode()
    command = {"argv": argv, "cwd": source, "original_pid": 42, "original_pid_is_authority": False,
               "exit_code": 1, "quiescence_state": "complete", "captures_measured": True,
               "completion_receiving": proof, "stdout_sha256": hashlib.sha256(b"").hexdigest(),
               "stderr_sha256": hashlib.sha256(stderr).hexdigest(),
               "phases_elapsed_seconds": {"launch_entered": 0, "launch_returned": 0.1,
                                          "wait_entered": 0.1, "wait_returned": 0.2}}
    return binding, digest, proof, command, b"", stderr


class WrongShaTests(unittest.TestCase):
    def test_bound_launch_sources(self):
        code = rendered()
        self.assertTrue(all(b"@@" not in row for row in code.values()))
        self.assertIn(b'facts["active_console_session"]==9', code["parent"])
        self.assertIn(b"owner''s full", code["outer"])
        self.assertIn(b"host''s tools", code["outer"])

    def test_partial_positive_rejected_before_any_other_read(self):
        caller = runpy.run_path(str(HERE / "run_wrong_sha_original.py.in"))
        for receive in (composer["receive_positive"], caller["receive_positive"]):
            with patch.dict(receive.__globals__, control=lambda pin: {"classification": "FAIL/CLOSED"}):
                with self.assertRaisesRegex(RuntimeError, "PASS/CLOSED"):
                    receive({"positive_full": {"independent_receiver": None}})

    def test_expected_refusal_is_never_helper_success(self):
        result = oracle["receive_observations"](*observation())
        self.assertEqual((result["data_oracle"], result["helper_qualification"], result["helper_exit_code"]),
                         ("PASS", "FAIL", 1))
        self.assertFalse(result["execution_authority_issued"])

    def test_caller_completion_is_separate_from_helper_stdout(self):
        case = Path(r"E:\runs\x000000000002")
        report = {"status": "FAIL", "run": str(case)}
        expected = (json.dumps({**report, "receipt": str(case / "receipt.json")}) + "\r\n").encode()
        self.assertEqual(closed["caller_completion"](case, report), expected)
        with self.assertRaises(ValueError):
            closed["caller_completion"](case, {**report, "error": "deadline after replay"})
        data = observation()
        data[3]["stdout_sha256"] = hashlib.sha256(expected).hexdigest()
        with self.assertRaisesRegex(ValueError, "empty stdout"):
            oracle["receive_observations"](*data[:4], expected, data[5])

    def test_other_refusals_are_rejected(self):
        for key, value in (("contained_stage_entered", True), ("failure", "path outside allowed root")):
            data = observation()
            data[2][key] = value
            with self.assertRaises(RuntimeError if key == "contained_stage_entered" else ValueError):
                oracle["receive_observations"](*data)
        for key, value in (("exit_code", 0), ("captures_measured", False), ("quiescence_state", "unknown")):
            data = observation()
            data[3][key] = value
            with self.assertRaises(ValueError):
                oracle["receive_observations"](*data)
        data = observation()
        with self.assertRaises(ValueError):
            oracle["receive_observations"](*data[:-1], data[-1] + b"extra")


if __name__ == "__main__":
    unittest.main()
