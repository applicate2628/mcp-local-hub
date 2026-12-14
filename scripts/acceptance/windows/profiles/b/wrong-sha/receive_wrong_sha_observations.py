"""Pure DATA oracle for a separately bound API namespace wrong-SHA invocation.

This module has no process, filesystem, network, or publication side effects.
Its PASS describes only supplied observations. It cannot authorize execution,
receive the positive full gate, or establish the original caller's closure.
"""

import hashlib
import json
import re
from pathlib import PureWindowsPath

# Standalone data receiver. Only the typed pre-child branch is admissible.
def flags_are_literal(args):
    if len(args) != 4 or args.count("-test.paniconexit0") != 1:
        return False
    values = {}
    for arg in args:
        key, sep, value = arg.partition("=")
        if key in values:
            return False
        values[key] = value
    return (set(values)=={"-test.paniconexit0","-test.v","-test.count","-test.timeout"}
            and values["-test.v"]=="test2json" and values["-test.count"]=="1"
            and values["-test.timeout"] in ("5m","5m0s"))


def validate_namespace_terminal(proof, binding):
    """Classify original terminal data; this function owns no process or files."""
    keys = {"request_sha256", "request_nonce", "binary", "expected_sha256", "source_dir",
            "parent", "args", "controller_argv", "test_state_path_env"}
    if (not isinstance(proof, dict) or not isinstance(binding, dict) or set(binding) != keys
            or any(not isinstance(binding.get(key), str) or not binding[key]
                   for key in ("request_sha256", "request_nonce", "binary", "expected_sha256", "source_dir", "parent"))
            or not re.fullmatch("[0-9a-f]{64}", binding.get("request_sha256", ""))
            or not re.fullmatch("[0-9a-f]{32}", binding.get("request_nonce", ""))
            or not re.fullmatch("[0-9a-f]{64}", binding.get("expected_sha256", ""))
            or type(binding.get("test_state_path_env")) is not bool
            or not isinstance(binding.get("args"), list)
            or any(not isinstance(value, str) for value in binding["args"])
            or not flags_are_literal(binding["args"])
            or not isinstance(binding.get("controller_argv"), list) or not binding["controller_argv"]
            or any(not isinstance(value, str) or not value for value in binding["controller_argv"])):
        raise RuntimeError("namespace terminal request binding is incomplete")
    if proof.get("schema") == "api-namespace-prechild-refusal-v1":
        if (set(proof) != {"schema", "binding", "contained_stage_entered", "failure"}
                or not isinstance(proof.get("binding"), dict)
                or proof.get("binding") != binding
                or type(proof["binding"].get("test_state_path_env")) is not bool
                or proof.get("contained_stage_entered") is not False
                or not isinstance(proof.get("failure"), str) or not proof["failure"]):
            raise RuntimeError("namespace pre-child refusal differs from the original request")
        return "prechild-refusal"
    raise RuntimeError("original namespace pre-child refusal required")


STAGES = (
    "arguments:parsed",
    "tool-path-pins:begin",
    "tool-path-pins:end",
    "input-path-pins:begin",
    "input-path-pins:end",
    "input-format:begin",
    "input-format:end",
    "input-sha256:begin",
    "pre-child-refusal",
)
FAILURE = "incoming API executable SHA-256 differs from its original request"
FAILURE_PREFIX = "namespace admission marks="


def need(condition, message):
    if not condition:
        raise ValueError(message)


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        need(key not in result, "duplicate JSON key: " + key)
        result[key] = value
    return result


def changed_first_character(actual_sha256):
    """Change one hex character, retaining length, case, and all other bytes."""
    need(isinstance(actual_sha256, str)
         and re.fullmatch(r"[0-9a-f]{64}", actual_sha256),
         "actual image requires its received lowercase SHA-256")
    return ("1" if actual_sha256[0] == "0" else "0") + actual_sha256[1:]


def receive_observations(binding, actual_sha256, proof, command, stdout, stderr):
    """Check one original helper command; positive gate/caller are separate joins.

    ``binding`` is the nine-field namespace binding from the original request.
    ``actual_sha256`` must come from the accepted positive API image and fresh
    before/after native measurements, never from the deliberately wrong input.
    ``proof`` and ``command`` are unmodified original control objects. The two
    capture arguments are complete raw bytes read after typed closure receiving.
    """
    need(type(stdout) is bytes and type(stderr) is bytes,
         "complete raw capture bytes required")
    need(isinstance(binding, dict)
         and binding.get("expected_sha256") == changed_first_character(actual_sha256),
         "only the first expected SHA character may be deliberately wrong")
    need(validate_namespace_terminal(proof, binding) == "prechild-refusal",
         "original typed pre-child refusal required")
    argv = binding["controller_argv"]
    need(binding["test_state_path_env"] is False and len(argv) == 26,
         "the agreed negative uses the original default full-suite protocol")
    expected_argv = [argv[0], "--test-binary", binding["binary"],
                     "--expected-sha256", binding["expected_sha256"],
                     "--source-dir", binding["source_dir"],
                     "--repo", argv[8], "--go", argv[10], "--pwsh", argv[12],
                     "--parent", binding["parent"], "--test-timeout", "5m",
                     "--request-sha256", binding["request_sha256"],
                     "--request-nonce", binding["request_nonce"], "--", *binding["args"]]
    need(argv == expected_argv
         and str(PureWindowsPath(argv[8]) / "internal" / "api") == binding["source_dir"],
         "whole-suite argv no longer binds the exact request fields")
    need(isinstance(command, dict) and command.get("argv") == binding["controller_argv"]
         and command.get("cwd") == binding["source_dir"],
         "original controller argv/cwd differs from the frozen request")
    need(type(command.get("original_pid")) is int and command["original_pid"] > 0
         and command.get("original_pid_is_authority") is False,
         "actual original command identity is missing")
    need(type(command.get("exit_code")) is int and command["exit_code"] == 1,
         "original namespace helper must return exactly exit 1")
    need(command.get("quiescence_state") == "complete"
         and command.get("captures_measured") is True
         and command.get("completion_receiving") == proof,
         "original typed proof and capture closure have not been received")
    phases = command.get("phases_elapsed_seconds")
    need(isinstance(phases, dict)
         and all(type(phases.get(key)) in (int, float) and phases[key] >= 0
                 for key in ("launch_entered", "launch_returned", "wait_entered", "wait_returned")),
         "original launch/wait observations are incomplete")
    ordered = [phases[key] for key in
               ("launch_entered", "launch_returned", "wait_entered", "wait_returned")]
    need(ordered == sorted(ordered)
         and phases["wait_returned"] - phases["wait_entered"] <= 320,
         "original wait exceeded or changed the fixed 320-second limit")
    need(stdout == b"", "wrong-SHA pre-child refusal must have empty stdout")
    for side, raw in (("stdout", stdout), ("stderr", stderr)):
        need(command.get(side + "_sha256") == hashlib.sha256(raw).hexdigest(),
             "raw capture SHA differs: " + side)

    failure = proof["failure"]
    need(failure.startswith(FAILURE_PREFIX), "admission marks prefix differs")
    decoder = json.JSONDecoder(object_pairs_hook=unique_object)
    marks, end = decoder.raw_decode(failure[len(FAILURE_PREFIX):])
    tail = failure[len(FAILURE_PREFIX) + end:]
    need(tail == ": " + FAILURE, "refusal cause includes another error or differs")
    need(isinstance(marks, list) and len(marks) == len(STAGES),
         "exactly nine original admission marks are required")
    previous = -1
    for stage, mark in zip(STAGES, marks):
        need(isinstance(mark, dict) and set(mark) == {"stage", "elapsed_ns"}
             and mark["stage"] == stage
             and type(mark["elapsed_ns"]) is int
             and previous <= mark["elapsed_ns"] <= 5_000_000_000,
             "admission mark order, shape, or unchanged five-second deadline differs")
        previous = mark["elapsed_ns"]
    expected_stderr = ("recovery namespace fixture: " + failure + "\n").encode("utf-8")
    need(stderr == expected_stderr,
         "stderr must be exactly the nine marks, original refusal, and one LF")

    return {
        "schema": "owner664-api-wrong-sha-observation-oracle-v1",
        "data_oracle": "PASS",
        "helper_qualification": "FAIL",
        "helper_exit_code": 1,
        "terminal_kind": "prechild-refusal",
        "contained_stage_entered": False,
        "admission_stages": list(STAGES),
        "admission_elapsed_ns": previous,
        "stdout_bytes": 0,
        "stderr_bytes": len(stderr),
        "expected_sha256": binding["expected_sha256"],
        "actual_sha256": actual_sha256,
        "original_pid": command["original_pid"],
        "caller_closure_received_by_this_function": False,
        "positive_full_gate_received_by_this_function": False,
        "source_or_cache_access_issued": False,
        "execution_authority_issued": False,
    }
