"""Read closed original controls and raw captures for B's wrong-digest check."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import runpy

HERE = Path(__file__).absolute().parent
oracle = runpy.run_path(str(HERE / "receive_wrong_sha_observations.py"))
check = runpy.run_path(str(HERE.parents[2] / "roles/bind.py"))["_check_path"]
need = oracle["need"]


def read(path, digest=None, limit=32 << 20):
    check(path, file=True)
    with path.open("rb") as stream:
        data = stream.read(limit + 1)
    need(len(data) <= limit, "oversized original control or capture")
    if digest is not None:
        need(hashlib.sha256(data).hexdigest() == digest, "original bytes changed at " + str(path))
    return data


def control(path, digest):
    need(re.fullmatch("[0-9a-f]{64}", digest), "original digest required")
    return json.loads(read(path, digest), object_pairs_hook=oracle["unique_object"])


def caller_completion(case, report):
    # OriginalRun.finish writes this final JSON line after the raw replay.
    # An exception after replay still leaves the process at exit 1.
    need(report["run"] == str(case) and report["status"] == "FAIL" and "error" not in report
         and not report.get("failure") and not report.get("finalization_errors"),
         "original caller failed apart from the expected namespace refusal")
    terminal = {"status": "FAIL", "run": str(case), "receipt": str(case / "receipt.json")}
    return (json.dumps(terminal) + "\r\n").encode("ascii")


def receive(packet, bindings_sha256, grant_sha256, outer_sha256, parent_sha256):
    check(packet)
    outer = control(packet / "caller-outer-original.json", outer_sha256)
    parent = control(packet / "caller-parent.json", parent_sha256)
    bound = control(packet / "caller-bindings.json", bindings_sha256)
    grant = control(packet / "grant.json", grant_sha256)
    need(outer["schema"] == "owner664-wrong-sha-original-outer-v1"
         and outer["bindings_sha256"] == bindings_sha256 and outer["root_grant_sha256"] == grant_sha256
         and outer["launcher_sha256"] == bound["code"]["parent"]["sha256"]
         and outer["same_process_start_object"] is True and outer["wait_returned"] is True
         and outer["original_process_object_disposed"] is True and outer["wait_errors"] == []
         and outer["exit_code"] == 1, "original outer wait was not received cleanly")
    need(parent["schema"] == "owner664-wrong-sha-original-parent-v1" and parent["state"] == "received"
         and parent["original_failure_reclassified"] is False and parent["qualification_passed"] is False
         and parent["status"] == "FAIL" and parent["exit_code"] == parent["helper_exit_code"] == 1
         and parent["terminal_exit_received"] is True and parent["parent_capture_files_closed"] is True
         and parent["native_custody_settled"] is True and parent["commands_quiescent"] is True
         and parent["physical_complete"] is True and parent["deadline_exceeded"] is False
         and not any(k in parent for k in ("launcher_error", "receiving_error", "own_original_late_physical_receipt")),
         "the original caller is late, incomplete or different")
    need(bound["schema"] == "owner664-wrong-sha-caller-bindings-v1" and bound["packet"] == str(packet)
         and grant["schema"] == "root-owner664-wrong-sha-execution-grant-v1"
         and grant["native_execution_authorized"] is True
         and grant["bindings"] == parent["bindings"] == {"path": str(packet / "caller-bindings.json"),
                                                          "sha256": bindings_sha256}
         and parent["root_execution_grant"] == {"path": str(packet / "grant.json"), "sha256": grant_sha256}
         and grant["positive_root_acceptance"] == bound["positive_full"]["root_acceptance"]
         and grant["positive_full_receiver"] == bound["positive_full"]["independent_receiver"]
         and grant["issuer_request"] == bound["issuer_request"]
         and grant["positive_cache_environment_only_after_closed"] is True
         and grant["cache_payload_access"] is False and grant["cache_copy"] is False,
         "original binding, positive acceptance or execution grant differs")
    issuer = bound["issuer_request"]
    need(issuer["path"] == str(packet / "issuer-request.json"), "unexpected request path")
    req = control(packet / "issuer-request.json", issuer["sha256"])
    cfg = bound["runtime"]["configuration"]
    need(parent["configuration"] == cfg and packet.name == "negative-packet"
         and cfg["path"] == str(packet.parent / "runtime-prepared-v1/runtime-inputs.json"),
         "positive configuration differs")
    config = control(Path(cfg["path"]), cfg["sha256"])
    nonce = req["nonce"]
    need(re.fullmatch("[0-9a-f]{32}", nonce), "invalid issuer nonce")
    runs = Path(config["runs_root"])
    case = runs / ("x" + nonce[:12])
    scope = runs / ("n" + nonce[:12]) / "n"
    original = parent["original_receipt"]
    need(req["caller_run"] == str(case) and req["namespace_parent"] == str(scope)
         and original["path"] == str(case / "receipt.json"), "original scopes differ")
    report = control(case / "receipt.json", original["sha256"])
    completion = caller_completion(case, report)
    need(report["schema"] == "owner664-wrong-sha-original-caller-v1"
         and report["issuer_request"] == issuer and report["positive_full"] == bound["positive_full"]
         and report["source"] == bound["source"] and report["namespace_helper"] == bound["namespace_helper"]
         and report["retained_api_image"] == bound["retained_api_image"]
         and report["caller_exit_code"] == report["helper_exit_code"] == 1
         and report["physical_complete"] is True and report["native_custody_settled"] is True
         and report["commands_quiescent"] is True and report["original_inputs_unchanged"] is True
         and report["raw_replay_completed"] is True and report["qualification_passed"] is False
         and report["expected_prechild_refusal_observed"] is True and len(report["commands"]) == 1,
         "missing or incomplete original helper command")
    binding = report["namespace_request"]
    image = bound["retained_api_image"]
    argv = binding["controller_argv"]
    need(binding["request_sha256"] == issuer["sha256"] and binding["request_nonce"] == nonce
         and binding["binary"] == image["path"] == req["binary"]
         and req["binary_sha256"] == image["sha256"] and binding["parent"] == str(scope)
         and binding["expected_sha256"] == req["expected_sha256"] and binding["args"] == req["args"]
         and binding["source_dir"] == req["cwd"] and argv[0] == bound["namespace_helper"]["path"]
         and argv[8] == config["source_dir"] and argv[10] == config["tools"]["go"]["path"]
         and argv[12] == config["tools"]["pwsh"]["path"], "wrong helper, digest, request or arguments")
    owner = report["owner"]
    proof_path = scope / "namespace-suite-receipt.json"
    need(owner["kind"] == "namespace" and owner["receipt"] == str(proof_path), "different namespace owner")
    proof = control(proof_path, owner["sha256"])
    need(proof == owner["proof"] and oracle["validate_namespace_terminal"](proof, binding) == "prechild-refusal",
         "original typed proof differs")
    command = report["commands"][0]
    captures = {}
    for side in ("stdout", "stderr"):
        path = Path(command[side])
        replay = packet / ("caller-parent." + side + ".txt")
        need(path.parent == case and parent[side] == str(replay), "unexpected capture location")
        captures[side] = read(path, command[side + "_sha256"])
        expected = captures[side] + (completion if side == "stdout" else b"")
        need(expected == read(replay), "original replay differs")
    return oracle["receive_observations"](binding, image["sha256"], proof, command, **captures)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--packet", type=Path, required=True)
    for role in ("bindings", "grant", "outer", "parent"):
        parser.add_argument("--" + role + "-sha256", required=True)
    print(json.dumps(receive(**vars(parser.parse_args())), indent=2))
