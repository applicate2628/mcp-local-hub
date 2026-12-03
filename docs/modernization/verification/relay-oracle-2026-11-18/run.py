"""Run finite controls against the real relay probe; no downloads or installations."""
import argparse
import hashlib
import json
import math
import os
import re
from pathlib import Path
import subprocess
import sys
import time
from datetime import datetime, timezone

p = argparse.ArgumentParser()
p.add_argument("phase", choices=("baseline", "fixed"))
p.add_argument("--check-existing", action="store_true",
               help="Validate retained JSON logs without running Go again")
for name in ("source", "work", "module-cache", "build-cache", "goroot", "go", "cc"):
    p.add_argument("--" + name, required=True)
a = p.parse_args()
source, work = Path(a.source), Path(a.work)
phase = work / a.phase
previous = json.loads((phase / "summary.json").read_text(encoding="utf-8")) if a.check_existing else None
if a.check_existing:
    if previous["phase"] != a.phase:
        raise RuntimeError("retained phase mismatch")
else:
    phase.mkdir(exist_ok=False)
env = {k: v for k, v in os.environ.items() if not k.upper().startswith("MCPHUB_")}
if not a.check_existing:
    for name in ("tmp", "appdata", "localappdata", "profile", "gopath"):
        (work / name).mkdir(exist_ok=True)
env.update({
    "GOROOT": a.goroot, "GOENV": "off", "GOTOOLCHAIN": "local",
    "GOPROXY": "off", "GOSUMDB": "off", "GOWORK": "off", "GOFLAGS": "",
    "GOCACHE": a.build_cache, "GOMODCACHE": a.module_cache,
    "GOPATH": str(work / "gopath"), "CC": a.cc, "CGO_ENABLED": "1",
    "GOMAXPROCS": "4", "GOTELEMETRY": "off", "MCPHUB_NO_AUTO_GUI": "1",
    "MCPHUB_E2E_SCHEDULER": "none", "USERPROFILE": str(work / "profile"),
    "APPDATA": str(work / "appdata"), "LOCALAPPDATA": str(work / "localappdata"),
    "TEMP": str(work / "tmp"), "TMP": str(work / "tmp"),
    "TMPDIR": str(work / "tmp"), "GOTMPDIR": str(work / "tmp"),
})
env["PATH"] = str(Path(a.cc).parent) + os.pathsep + env.get("PATH", "")
records = json.loads((phase / "commands.json").read_text(encoding="utf-8")) if a.check_existing else []

def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()

def snapshot_log(path):
    try:
        return path.read_bytes(), None
    except OSError as exc:
        return None, type(exc).__name__


def execute(name, arguments, case_env, timeout_seconds):
    stdout, stderr = phase / (name + ".stdout.jsonl"), phase / (name + ".stderr.log")
    if a.check_existing:
        original, = (r for r in records if r["name"] == name)
        if original["arguments"] != arguments or original.get("phase", a.phase) != a.phase:
            raise RuntimeError("retained command mismatch: " + name)
        record = dict(original)
    else:
        started = datetime.now(timezone.utc).isoformat()
        started_monotonic = time.monotonic()
        timed_out = False
        launch_error = None
        with stdout.open("xb") as out, stderr.open("xb") as err:
            try:
                result = subprocess.run([a.go, *arguments], cwd=source, env=case_env,
                                        stdout=out, stderr=err, timeout=timeout_seconds,
                                        creationflags=subprocess.CREATE_NO_WINDOW)
                exit_code = result.returncode
            except subprocess.TimeoutExpired:
                # A direct-command timeout does not attest that descendants
                # have exited or that partial logs are settled.
                timed_out, exit_code = True, 124
            except OSError as exc:
                launch_error, exit_code = type(exc).__name__, 1
        record = {"name": name, "phase": a.phase, "started_utc": started,
                  "finished_utc": datetime.now(timezone.utc).isoformat(),
                  "elapsed_seconds": time.monotonic() - started_monotonic,
                  "timeout_seconds": timeout_seconds, "timed_out": timed_out,
                  "launch_error": launch_error, "arguments": arguments, "exit_code": exit_code}

    logs = {}
    capture_errors = {}
    for stream, path in (("stdout", stdout), ("stderr", stderr)):
        key = stream + "_sha256"
        if a.check_existing and record.get("timed_out") and record[key] is None:
            # A snapshot unavailable at the original timeout stays unattested.
            logs[stream] = None
            capture_errors[stream] = "unattested"
            continue
        raw, failure = snapshot_log(path)
        sha = hashlib.sha256(raw).hexdigest() if raw is not None else None
        if a.check_existing and record[key] != sha:
            raise RuntimeError("retained log hash mismatch: " + name)
        logs[stream], record[key] = raw, sha
        if failure:
            capture_errors[stream] = failure
    try:
        text = logs["stdout"].decode("utf-8") if logs["stdout"] is not None else ""
    except UnicodeDecodeError:
        text = ""
        capture_errors["stdout"] = "UnicodeDecodeError"
    record["log_capture_errors"] = capture_errors
    record["stderr_bytes"] = len(logs["stderr"]) if logs["stderr"] is not None else None
    if not a.check_existing:
        records.append(record)
        (phase / "commands.json").write_text(json.dumps(records, indent=2) + "\n", encoding="utf-8")
    return record, text


def read_measurement(path, prior_digest):
    if path.is_symlink() or not path.is_file():
        return None, False
    raw, _ = snapshot_log(path)
    if raw is None:
        return None, False
    sha = hashlib.sha256(raw).hexdigest()
    try:
        document = json.loads(raw)
    except (UnicodeDecodeError, json.JSONDecodeError):
        return sha, False
    expected = {"processes": 1, "payload_bytes": 1024, "samples": 16}
    if not isinstance(document, dict) or not all(
        type(document.get(k)) is int and document[k] == v for k, v in expected.items()
    ):
        return sha, False
    memory = ("ready_working_set_sum_bytes", "post_load_working_set_sum_bytes")
    timings = ("startup_median_ms", "closed_loop_p50_ms", "closed_loop_p95_ms",
               "owned_process_lifetime_cpu_ms")

    def valid_number(value):
        return (type(value) is int and value >= 0 or
                type(value) is float and math.isfinite(value) and value >= 0)

    valid = (all(type(document.get(k)) is int and document[k] >= 0 for k in memory)
             and all(valid_number(document.get(k)) for k in timings)
             and isinstance(document.get("qualification"), str) and bool(document["qualification"].strip()))
    # A newly computed hash cannot upgrade a legacy or replaced measurement.
    return sha, valid and (not a.check_existing or prior_digest == sha)


fixture = work / "probe-control.exe"
if a.phase == "baseline":
    record, _ = execute("build-control", ["build", "-o", str(fixture), str(work / "fixture")], env, 120)
    if record["exit_code"] != 0 or record.get("timed_out") or record.get("launch_error"):
        print("control build failed; source/logs retained", flush=True)
        sys.exit(1)
if not fixture.is_file():
    raise RuntimeError("previously built owned control is required")
if a.check_existing and not any(r["name"] == "go-version" for r in records):
    go_version = previous["go_version"]  # Historical text, not a fresh observation.
else:
    version, text = execute("go-version", ["version"], env, 15)
    go_version = (text.strip() if version["exit_code"] == 0 and not version.get("timed_out")
                  and not version.get("launch_error") and not version["log_capture_errors"]
                  and version["stderr_bytes"] == 0 and text.startswith("go version ") else None)
cases = []
not_run = []
stop_phase = not go_version
prior_digests = ({case["mode"]: case.get("measurement_sha256") for case in previous["cases"]}
                 if a.check_existing else {})
for mode, reason in (("clean", ""), ("extra-tail", "unexpected trailing relay response"),
                     ("wrong-init-version", "bad init"),
                     ("wrong-call-version", "wrong binary relay response")):
    if stop_phase:
        not_run.append(mode)
        continue
    case_dir = phase / mode
    if not a.check_existing:
        case_dir.mkdir()
    case_env = env | {"MCPHUB_RX_RELAY_BINARY": str(fixture),
                      "MCPHUB_RX_RELAY_EVIDENCE": str(case_dir),
                      "MCPHUB_RX_PROBE_CONTROL": mode}
    arguments = ["test", "-json", "-race", "-count=1", "-p=1", "-timeout=90s",
                 "-run=^TestRXRelayBinaryProbe$/^processes_1$", "./internal/daemon"]
    record, output = execute(mode, arguments, case_env, 150)
    events = []
    complete_events = True
    for line in output.splitlines():
        if not line:
            continue
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            complete_events = False
            continue
        if (not isinstance(event, dict) or not isinstance(event.get("Action"), str)
                or ("Test" in event and not isinstance(event["Test"], str))
                or (event["Action"] == "output" and not isinstance(event.get("Output"), str))):
            complete_events = False
            continue
        events.append(event)
    measurement = case_dir / "relay-binary-1.json"
    has_result = measurement.exists() or measurement.is_symlink()
    timed_out = bool(record.get("timed_out"))
    measurement_sha, verified_measurement = ((None, False) if timed_out else
                                                read_measurement(measurement, prior_digests.get(mode)))
    reject = a.phase == "fixed" and mode != "clean"
    target = "TestRXRelayBinaryProbe/processes_1"
    terminal_events = [(e.get("Test", "package"), e["Action"]) for e in events
                       if e.get("Action") in ("pass", "fail", "skip")]
    outcomes = dict(terminal_events)
    expected_action = "fail" if reject else "pass"
    expected_outcomes = {"TestRXRelayBinaryProbe": expected_action,
                         target: expected_action, "package": expected_action}
    diagnostics = []
    unexpected = []
    if reject:
        # test2json can split one diagnostic across multiple Output events.
        for line in "".join(e["Output"] for e in events if e.get("Action") == "output").splitlines():
                if re.match(r"^\s+relay_binary_probe_windows_test\.go:\d+: ", line):
                    diagnostics.append(line.strip())
                elif not (line.startswith("=== RUN   ") or
                          line.lstrip().startswith("--- FAIL: ") or
                          line == "FAIL" or line.startswith("FAIL\t")):
                    unexpected.append(line)
    clean_rejection = (len(diagnostics) == 1 and reason in diagnostics[0]
                       and not unexpected)
    matched = ((record["exit_code"] == 1 and clean_rejection and not has_result)
               if reject else (record["exit_code"] == 0 and verified_measurement))
    skipped = sum(e.get("Action") == "skip" for e in events)
    matched = (matched and complete_events and not record.get("timed_out")
               and not record.get("launch_error") and not record["log_capture_errors"]
               and len(terminal_events) == len(expected_outcomes)
               and outcomes == expected_outcomes and skipped == 0
               and record["stderr_bytes"] == 0)
    case = {"mode": mode, "exit_code": record["exit_code"],
            "expected_rejection": reject,
            "expected_diagnostic_found": any(reason in line for line in diagnostics) if reject else None,
            "timed_out": timed_out, "elapsed_seconds": record.get("elapsed_seconds"),
            "measurement_receipt_written": has_result, "measurement_sha256": measurement_sha,
            "measurement_receipt_verified": verified_measurement, "skip_events": skipped,
            "test_outcomes": outcomes, "diagnostics": diagnostics,
            "unexpected_output": unexpected,
            "matched_expected_control": matched}
    cases.append(case)
    print(json.dumps(case), flush=True)
    stop_phase = timed_out
summary = {"phase": a.phase, "fixture_sha256": digest(fixture),
           "fixture_source_sha256": digest(work / "fixture" / "main.go"),
           "probe_source_sha256": (previous["probe_source_sha256"] if a.check_existing else
                                   digest(source / "internal/daemon/relay_binary_probe_windows_test.go")),
           "go_version": go_version, "cases": cases, "not_run": not_run,
           "all_expected_controls_matched": bool(go_version) and not not_run and
                                           all(c["matched_expected_control"] for c in cases)}
summary["runner_sha256"] = digest(Path(__file__))
if a.check_existing:
    for key in ("fixture_sha256", "fixture_source_sha256", "go_version"):
        if summary[key] != previous[key]:
            raise RuntimeError("control environment changed: " + key)
    summary["rechecked_retained_logs"] = True
    summary["original_runner_sha256"] = previous["runner_sha256"]
name = "summary-rechecked.json" if a.check_existing else "summary.json"
(phase / name).write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")
sys.exit(0 if summary["all_expected_controls_matched"] else 1)
