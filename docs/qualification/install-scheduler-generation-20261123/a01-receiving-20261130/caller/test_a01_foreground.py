"""Portable control-path tests. Job observation/Popen doubles confer no native PASS."""

import hashlib
import json
import math
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import a01_foreground as controller


OUTSIDE_JOB = {"api": "IsProcessInJob", "api_ok": True, "in_job": False}
STDOUT = b"A01\x00begin\n\xffend\r\n"
STDERR = b"diagnostic\x00\n"


class OriginalProcess:
    pid = 12345

    def __init__(self, outcomes, stdout, stderr):
        self.outcomes = list(outcomes)
        self.stdout_file = stdout
        self.stderr_file = stderr
        self.waits = []
        self.context_exits = 0
        stdout.write(STDOUT)
        stderr.write(STDERR)

    def __enter__(self):
        return self

    def wait(self, *, timeout):
        self.waits.append(timeout)
        outcome = self.outcomes.pop(0)
        if isinstance(outcome, BaseException):
            raise outcome
        return outcome

    def __exit__(self, *_):
        self.context_exits += 1


class CaptureFault:
    def __init__(self, stream, *, fail_read=False, fail_close_once=False):
        self.stream = stream
        self.fail_read = fail_read
        self.fail_close_once = fail_close_once

    def __getattr__(self, name):
        return getattr(self.stream, name)

    def read(self, size):
        if self.fail_read:
            raise OSError("original capture read failed")
        return self.stream.read(size)

    def close(self):
        if self.fail_close_once:
            self.fail_close_once = False
            raise OSError("original capture close failed")
        return self.stream.close()


class ExtendingCapture(CaptureFault):
    def __init__(self, stream):
        super().__init__(stream)
        self.read_calls = 0

    def read(self, size):
        self.read_calls += 1
        data = self.stream.read(size)
        position = self.stream.tell()
        self.stream.seek(0, os.SEEK_END)
        self.stream.write(b"still writing")
        self.stream.seek(position)
        return data


class ForegroundTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.native = patch.object(controller, "observe_own_job", return_value=OUTSIDE_JOB.copy())
        self.native.start()
        self.addCleanup(self.native.stop)
        self.created = []
        self.outcomes = [0]

        def make_original(argv, **kwargs):
            self.assertEqual(argv, ["fixture", "arg with spaces"])
            self.assertFalse(kwargs["shell"])
            self.assertTrue(kwargs["close_fds"])
            original = OriginalProcess(self.outcomes, kwargs["stdout"], kwargs["stderr"])
            self.created.append(original)
            return original

        self.spawn = patch.object(controller, "Popen", side_effect=make_original)
        self.popen = self.spawn.start()
        self.addCleanup(self.spawn.stop)

    def operation(self):
        return controller.A01Foreground(
            self.root / "invocation", ["fixture", "arg with spaces"],
            cwd=self.root, env={"TEMP": str(self.root), "TMP": str(self.root)},
            work_seconds=10,
        )

    def assert_received_capture(self, result, name, data):
        record = result["captures"][name]
        self.assertTrue(record["data_received"])
        self.assertTrue(record["closed"])
        self.assertEqual(record["bytes"], len(data))
        self.assertEqual(record["sha256"], hashlib.sha256(data).hexdigest())
        self.assertEqual(Path(record["path"]).read_bytes(), data)

    def test_normal_exit_receives_original_binary_files_and_separate_acceptance(self):
        operation = self.operation()
        launched = operation.start()
        self.assertEqual(launched["state"], "PENDING_FOREGROUND")
        self.assertTrue(operation.retains_original)
        result = operation.wait_work()
        self.assertEqual(result["result"], "FOREGROUND_OK")
        self.assertTrue(result["process"]["original_wait_received"])
        self.assertTrue(result["process"]["popen_context_exited"])
        self.assertFalse(result["process"]["native_process_handle_close_observed"])
        self.assertEqual(result["transaction_peer_recovery_acceptance"], "NOT_EVALUATED")
        self.assert_received_capture(result, "stdout", STDOUT)
        self.assert_received_capture(result, "stderr", STDERR)
        self.assertEqual(self.created[0].context_exits, 1)
        self.assertFalse(operation.retains_original)
        self.assertTrue(operation.is_settled)
        stored = json.loads((operation.run_dir / "controller-receipt.json").read_text())
        self.assertEqual(stored["process"]["exit_code"], 0)
        result["process"]["exit_code"] = 91
        self.assertEqual(operation.observation()["process"]["exit_code"], 0)

    def test_nonzero_exit_is_not_lost_after_successful_finalization(self):
        self.outcomes = [17]
        operation = self.operation()
        operation.start()
        result = operation.wait_work()
        self.assertEqual(result["result"], "FOREGROUND_FAILED")
        self.assertEqual(result["process"]["exit_code"], 17)
        self.assertEqual(result["state"], "FOREGROUND_CLOSED")
        self.assert_received_capture(result, "stderr", STDERR)

    def test_deadline_and_late_receiving_retain_the_same_process_and_capture_objects(self):
        self.outcomes = [controller.TimeoutExpired("fixture", 1), controller.TimeoutExpired("fixture", 1), 0]
        operation = self.operation()
        operation.start()
        original = self.created[0]
        pending = operation.wait_work()
        self.assertEqual(pending["state"], "PENDING_FOREGROUND")
        self.assertTrue(pending["work"]["deadline_exceeded"])
        self.assertFalse(original.stdout_file.closed)
        self.assertFalse(original.stderr_file.closed)
        self.assertIs(operation._process, original)
        pending = operation.receive_for(0.1)
        self.assertEqual(pending["process"]["exit_code"], None)
        self.assertTrue(operation.retains_original)
        result = operation.receive_for(1)
        self.assertEqual(self.popen.call_count, 1)
        self.assertEqual(len(original.waits), 3)
        self.assertEqual(result["process"]["exit_code"], 0)
        self.assertTrue(result["work"]["deadline_exceeded"])
        self.assertEqual(result["result"], "FOREGROUND_FAILED")
        self.assert_received_capture(result, "stdout", STDOUT)

    def test_interrupted_wait_keeps_original_outcome_and_custody(self):
        self.outcomes = [KeyboardInterrupt(), 23]
        operation = self.operation()
        operation.start()
        result = operation.wait_work()
        self.assertTrue(result["work"]["interrupted"])
        self.assertTrue(operation.retains_original)
        self.assertFalse(self.created[0].stdout_file.closed)
        result = operation.receive_for(1)
        self.assertEqual(result["process"]["exit_code"], 23)
        self.assertEqual(result["errors"][0]["type"], "KeyboardInterrupt")
        self.assertEqual(result["result"], "FOREGROUND_FAILED")

    def test_job_membership_or_probe_failure_prevents_spawn(self):
        for name, value in (("membership", {**OUTSIDE_JOB, "in_job": True}),
                            ("probe", OSError("IsProcessInJob failed"))):
            with self.subTest(name=name):
                operation = controller.A01Foreground(
                    self.root / name, ["fixture"], cwd=self.root, env={}, work_seconds=1)
                kwargs = {"side_effect": value} if isinstance(value, Exception) else {"return_value": value}
                with patch.object(controller, "observe_own_job", **kwargs):
                    result = operation.start()
                self.assertEqual(result["result"], "FOREGROUND_FAILED")
                self.assertFalse(result["process"]["popen_returned"])
                self.assertFalse(operation.retains_original)
                self.assertEqual(result["captures"], {})
        self.popen.assert_not_called()

    def test_receipt_failure_after_launch_does_not_prevent_original_closure(self):
        self.outcomes = [17]
        operation = self.operation()
        operation.start()
        receipt = operation.run_dir / "controller-receipt.json"
        receipt.rename(operation.run_dir / "retained-prior-receipt.json")
        receipt.mkdir()  # Actual filesystem replacement failure, confined to this fixture.
        result = operation.wait_work()
        self.assertEqual(result["process"]["exit_code"], 17)
        self.assertEqual(result["state"], "FOREGROUND_CLOSED")
        self.assertFalse(result["latest_receipt_write_succeeded"])
        self.assertEqual(result["errors"][-1]["phase"], "receipt-persistence")
        self.assert_received_capture(result, "stdout", STDOUT)
        self.assert_received_capture(result, "stderr", STDERR)
        self.assertFalse(operation.retains_original)

    def test_original_capture_read_error_does_not_skip_either_close(self):
        operation = self.operation()
        operation.start()
        operation._files["stdout"] = CaptureFault(operation._files["stdout"], fail_read=True)
        result = operation.wait_work()
        self.assertEqual(result["process"]["exit_code"], 0)
        self.assertEqual(result["result"], "FOREGROUND_FAILED")
        self.assertFalse(result["captures"]["stdout"]["data_received"])
        self.assertEqual(result["captures"]["stdout"]["sha256"], None)
        self.assertTrue(result["captures"]["stdout"]["closed"])
        self.assert_received_capture(result, "stderr", STDERR)
        self.assertFalse(operation.retains_original)

    def test_closed_but_unreceived_capture_cannot_make_a_zero_exit_successful(self):
        operation = self.operation()
        operation.start()
        operation._files["stdout"].close()
        result = operation.wait_work()
        self.assertEqual(result["state"], "FOREGROUND_CLOSED")
        self.assertEqual(result["process"]["exit_code"], 0)
        self.assertTrue(result["captures"]["stdout"]["closed"])
        self.assertFalse(result["captures"]["stdout"]["data_received"])
        self.assertEqual(result["result"], "FOREGROUND_FAILED")

    def test_failed_original_capture_close_is_retained_and_received_without_restart(self):
        operation = self.operation()
        operation.start()
        wrapper = CaptureFault(operation._files["stdout"], fail_close_once=True)
        operation._files["stdout"] = wrapper
        result = operation.wait_work()
        self.assertEqual(result["state"], "PENDING_FINALIZATION")
        self.assertFalse(wrapper.closed)
        self.assertTrue(operation.retains_original)
        self.assertTrue(result["captures"]["stderr"]["closed"])
        self.assertEqual(self.created[0].context_exits, 1)
        result = operation.receive_for(1)
        self.assertEqual(result["state"], "FOREGROUND_CLOSED")
        self.assertEqual(result["result"], "FOREGROUND_FAILED")
        self.assertTrue(wrapper.closed)
        self.assertEqual(len(self.created[0].waits), 1)
        self.assertEqual(self.popen.call_count, 1)

    def test_receiving_uses_initial_extent_instead_of_chasing_a_late_writer(self):
        operation = self.operation()
        operation.start()
        extending = ExtendingCapture(operation._files["stdout"])
        operation._files["stdout"] = extending
        result = operation.wait_work()
        self.assertEqual(extending.read_calls, 1)
        self.assertEqual(result["result"], "FOREGROUND_FAILED")
        self.assertFalse(result["captures"]["stdout"]["data_received"])
        self.assertTrue(result["captures"]["stdout"]["closed"])
        self.assertIn("changed", result["errors"][0]["message"])
        self.assert_received_capture(result, "stderr", STDERR)

    def test_process_context_failure_keeps_original_terminal_and_original_object(self):
        operation = self.operation()
        operation.start()
        original = self.created[0]
        with patch.object(original, "__exit__", side_effect=[OSError("context close failed"), None]) as closer:
            pending = operation.wait_work()
            self.assertEqual(pending["state"], "PENDING_FINALIZATION")
            self.assertTrue(operation.retains_original)
            self.assertEqual(pending["process"]["exit_code"], 0)
            result = operation.receive_for(1)
        self.assertEqual(result["state"], "FOREGROUND_CLOSED")
        self.assertEqual(result["result"], "FOREGROUND_FAILED")
        self.assertEqual(len(original.waits), 1)
        self.assertEqual(closer.call_count, 2)
        self.assertEqual(result["errors"][0]["phase"], "popen-context-exit")

    def test_duplicate_or_existing_directory_never_starts_a_second_command(self):
        operation = self.operation()
        operation.run_dir.mkdir()
        sentinel = operation.run_dir / "controller-receipt.json"
        sentinel.write_bytes(b"existing evidence")
        result = operation.start()
        self.assertEqual(result["result"], "FOREGROUND_FAILED")
        self.assertEqual(sentinel.read_bytes(), b"existing evidence")
        with self.assertRaises(RuntimeError):
            operation.start()
        self.popen.assert_not_called()

    def test_finite_windows_and_ordinary_environment_are_required(self):
        for seconds in (0, -1, math.inf, math.nan):
            with self.subTest(seconds=seconds), self.assertRaises(ValueError):
                controller.A01Foreground(self.root / "unused", ["fixture"], cwd=self.root,
                                         env={}, work_seconds=seconds)
        with self.assertRaises(ValueError):
            controller.A01Foreground(self.root / "unused", ["fixture"], cwd=self.root,
                                     env={"MCPHUB_TEST_STATE": "x"}, work_seconds=1)
        self.popen.assert_not_called()


if __name__ == "__main__":
    unittest.main(verbosity=2)
