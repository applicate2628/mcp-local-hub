"""Offline stock-contract checks. No materialization, process or receipt is created."""
import copy
import json
from pathlib import Path
import runpy
import unittest

S = runpy.run_path(str(Path(__file__).with_name("stock.py")))
ROOT = Path("fixture")
IMAGES = {"uv": {"path": str(ROOT / "uv/uv.exe")},
          "python": {"path": str(ROOT / "python/python.exe")}}
ABI = {"platform": "win32", "machine": "AMD64", "version": "3.13.18", "version_info": [3, 13, 18],
       "soabi": "cp313-win_amd64", "stdlib": str(ROOT / "python/Lib")}


class StockChecks(unittest.TestCase):
    def test_only_offline_probes(self):
        version, find, abi = S["commands"](IMAGES)
        self.assertEqual(version, ["uv-version", [IMAGES["uv"]["path"], "--version"]])
        self.assertEqual(find, ["python-find", [IMAGES["uv"]["path"], "python", "find", "--no-project",
                                               "--system", "--no-config", "--no-python-downloads",
                                               "--offline", ">=3.11"]])
        self.assertEqual(abi, ["python-abi", [IMAGES["python"]["path"], "-I", "-B", "-c", S["ABI_CODE"]]])
        compile(S["ABI_CODE"], "stock-abi", "exec")

    def test_wrong_tool_or_multiline_output(self):
        for name, value in (("uv-version", "uv 0.13.8 (fixture)"),
                            ("python-find", "other/python.exe"),
                            ("python-find", "one\ntwo")):
            with self.subTest(name=name, value=value), self.assertRaises(ValueError):
                S["observation"](name, value, IMAGES)

    def test_only_stock_interpreter(self):
        self.assertEqual(S["observation"]("python-abi", json.dumps(ABI), IMAGES), ABI)
        for changed in ({"version": "3.15.2"}, {"soabi": "cp313t-win_amd64"},
                        {"machine": "ARM64"}, {"stdlib": "elsewhere"}):
            with self.subTest(changed=changed), self.assertRaises(ValueError):
                S["observation"]("python-abi", json.dumps({**ABI, **changed}), IMAGES)

    def test_original_command_requires_native_and_stream_closure(self):
        name, argv = S["commands"](IMAGES)[0]
        native = dict(direct_exit_code=0, direct_reaped=True, active_zero=True, handles_closed=True,
                      job_terminated=False, issues=[])
        streams = {side: dict(acquired=True, worker_started=True, worker_complete=True, eof=True,
                              pipe_close_returned=True, capture_close_returned=True, error=None,
                              limit_bytes=S["LIMIT"], limit_exceeded=False, bytes_seen=0, bytes_stored=0)
                   for side in ("stdout", "stderr")}
        row = dict(argv=argv, cwd=str(ROOT / "probe"), stdin_mode="null", work_seconds=30, cleanup_seconds=10,
                   native_owner={"path": str(S["JOB"]), "sha256": S["digest"](S["JOB"])},
                   native=native, io=streams, exit_code=0, original_pid=123, quiescence_state="complete",
                   command_success=True, original_owner_retained=True, original_readers_joined=True,
                   original_readers_retained=True, captures_measured=True, timed_out=False,
                   work_deadline_exceeded=False, cleanup_deadline_exceeded=False,
                   completion_receiving=dict(schema="ordinary-original-native-io-completion-v1", native=native,
                                             io=streams, lifecycle_state="CLOSED", stdin_mode="null",
                                             original_owner_retained=True, original_readers_joined=True))
        for side in streams:
            row[side] = str(ROOT / "commands" / f"{name}.{side}.txt")
        S["closed_command"](row, name, argv, ROOT)
        for fields in (("native", "active_zero"), ("io", "stdout", "eof"),
                       ("io", "stderr", "capture_close_returned"), ("original_readers_joined",),
                       ("completion_receiving", "original_owner_retained"), ("timed_out",)):
            bad = copy.deepcopy(row)
            target = bad
            for key in fields[:-1]:
                target = target[key]
            target[fields[-1]] = not target[fields[-1]]
            with self.subTest(fields=fields), self.assertRaises(ValueError):
                S["closed_command"](bad, name, argv, ROOT)


if __name__ == "__main__":
    unittest.main()
