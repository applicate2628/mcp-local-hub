"""Harmless native caller fixture; this script cannot select or launch Product."""

import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import sys
import time


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--case", required=True, choices=("normal", "nonzero", "late"))
    parser.add_argument("--run-dir", required=True, type=Path)
    parser.add_argument("--controller-sha256", required=True)
    args = parser.parse_args()
    source = Path(__file__).with_name("a01_foreground.py")
    raw = source.read_bytes()
    if hashlib.sha256(raw).hexdigest() != args.controller_sha256:
        raise RuntimeError("controller source differs from the reviewed fixture input")
    if not (sys.flags.isolated and sys.flags.no_site and sys.flags.dont_write_bytecode):
        raise RuntimeError("use the retained isolated Python route: -I -S -B")
    spec = importlib.util.spec_from_file_location("a01_foreground", source)
    controller = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = controller
    exec(compile(raw, str(source), "exec"), controller.__dict__)

    # All three commands are this exact interpreter running this fixed fixture.
    # Neither the case selector nor the run directory becomes executable code.
    prefix, suffix, stderr = b"A01\x00begin\n", b"\xffend\r\n", b"diagnostic\x00\n"
    expected_exit = 17 if args.case == "nonzero" else 0
    delay = 0.25 if args.case == "late" else 0
    program = (
        "import sys,time;"
        "sys.stdout.buffer.write(bytes.fromhex('" + prefix.hex() + "'));sys.stdout.buffer.flush();"
        "time.sleep(" + repr(delay) + ");"
        "sys.stdout.buffer.write(bytes.fromhex('" + suffix.hex() + "'));sys.stdout.buffer.flush();"
        "sys.stderr.buffer.write(bytes.fromhex('" + stderr.hex() + "'));sys.stderr.buffer.flush();"
        "sys.exit(" + repr(expected_exit) + ")"
    )
    env = {key: value for key, value in os.environ.items() if not key.upper().startswith("MCPHUB_")}
    env.update(TEMP=str(args.run_dir.parent), TMP=str(args.run_dir.parent),
               TMPDIR=str(args.run_dir.parent), PYTHONDONTWRITEBYTECODE="1")
    operation = controller.A01Foreground(
        args.run_dir, [sys.executable, "-I", "-S", "-B", "-c", program],
        cwd=args.run_dir.parent, env=env,
        work_seconds=0.05 if args.case == "late" else 10,
    )
    initial = None
    initial_sha256 = None
    try:
        operation.start()
        first = operation.wait_work()
        initial = {
            "schema": "a01-initial-wait-fixture-observation-v1",
            "invocation_id": first["invocation_id"], "pid": first["process"]["pid"],
            "state": first["state"], "result": first["result"],
            "original_wait_received": first["process"]["original_wait_received"],
            "original_object_retained": first["process"]["original_object_retained"],
            "retains_original": operation.retains_original,
            "deadline_exceeded": first["work"]["deadline_exceeded"],
            "capture_owners": {
                name: {"opened": row["opened"], "closed": row["closed"]}
                for name, row in first["captures"].items()
            },
        }
        if first["run_directory_owned"]:
            initial_raw = (json.dumps(initial, indent=2) + "\n").encode("utf-8")
            with (args.run_dir / "initial-observation.json").open("xb") as stream:
                stream.write(initial_raw)
                stream.flush()
                os.fsync(stream.fileno())
            initial_sha256 = hashlib.sha256(initial_raw).hexdigest()
    except BaseException as exc:
        operation.note_interruption(exc)
    finally:
        # Physical receiving is explicit retention of this same instance. It is
        # not a new execution attempt and does not make a late command successful.
        while operation.retains_original:
            receiving_started = time.monotonic()
            try:
                operation.receive_for(5)
            except BaseException as exc:
                operation.note_interruption(exc)
            # The existing retained-owner route also uses a one-second idle cadence.
            # Immediate wait/close errors must not create an unbounded busy loop.
            if operation.retains_original:
                remaining_idle = 1 - (time.monotonic() - receiving_started)
                if remaining_idle > 0:
                    try:
                        time.sleep(remaining_idle)
                    except BaseException as exc:
                        operation.note_interruption(exc)

    result = operation.observation()
    if not result["run_directory_owned"]:
        print(json.dumps({"oracle_pass": False, "product_invoked": False,
                          "reason": "fresh output directory not acquired",
                          "errors": result["errors"]}), flush=True)
        return 1
    expected_captures = {"stdout": prefix + suffix, "stderr": stderr}
    captures_ok = all(
        result["captures"].get(name, {}).get("closed") is True
        and result["captures"][name].get("data_received") is True
        and result["captures"][name].get("bytes") == len(data)
        and result["captures"][name].get("sha256") == hashlib.sha256(data).hexdigest()
        for name, data in expected_captures.items()
    )
    passed = (
        result["state"] == "FOREGROUND_CLOSED"
        and result["result"] == ("FOREGROUND_OK" if args.case == "normal" else "FOREGROUND_FAILED")
        and result["own_job_observation"] == {
            "api": "IsProcessInJob", "api_ok": True, "in_job": False}
        and result["process"]["original_wait_received"] is True
        and result["process"]["popen_context_exited"] is True
        and result["process"]["exit_code"] == expected_exit
        and result["work"]["deadline_exceeded"] is (args.case == "late")
        and result["errors"] == [] and captures_ok
        and result["latest_receipt_write_succeeded"] is True
        and initial_sha256 is not None
        and hashlib.sha256((args.run_dir / "initial-observation.json").read_bytes()).hexdigest() == initial_sha256
        and initial["invocation_id"] == result["invocation_id"]
        and initial["pid"] == result["process"]["pid"]
    )
    if args.case == "late":
        passed = passed and (
            initial["state"] == "PENDING_FOREGROUND"
            and initial["result"] == "PENDING"
            and initial["original_wait_received"] is False
            and initial["original_object_retained"] is True
            and initial["retains_original"] is True
            and initial["deadline_exceeded"] is True
            and all(row == {"opened": True, "closed": False}
                    for row in initial["capture_owners"].values())
            and set(initial["capture_owners"]) == {"stdout", "stderr"}
        )
    verdict = {
        "schema": "a01-native-caller-fixture-v1", "case": args.case,
        "oracle_pass": passed, "product_invoked": False,
        "controller_sha256": args.controller_sha256,
        "invocation_id": result["invocation_id"],
        "foreground_result": result["result"],
        "exit_code": result["process"]["exit_code"],
        "deadline_exceeded": result["work"]["deadline_exceeded"],
        "initial_observation_sha256": initial_sha256,
        "controller_receipt_sha256": hashlib.sha256(
            (args.run_dir / "controller-receipt.json").read_bytes()).hexdigest(),
    }
    with (args.run_dir / "fixture-verdict.json").open("x", encoding="utf-8", newline="\n") as stream:
        json.dump(verdict, stream, indent=2)
        stream.write("\n")
    print(json.dumps(verdict), flush=True)
    return 0 if passed else 1


if __name__ == "__main__":
    raise SystemExit(main())
