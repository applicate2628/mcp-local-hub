"""Bind one future wrong-SHA packet as DATA after exact positive full receiving."""
import sys
sys.dont_write_bytecode = True
import argparse, hashlib, json, os, re, runpy
from pathlib import Path

ROOT = Path(__file__).absolute().parent
P = runpy.run_path(str(ROOT.parents[2] / "prepare.py"))
check = P["roles"]["_check_path"]
API = "mcp-local-hub/internal/api"
READ_PINS = {}
TEMPLATES = {
    "caller": "run_wrong_sha_original.py",
    "parent": "launch_wrong_sha_original.py",
    "outer": "launch_wrong_sha_outer_original.ps1",
}

def need(ok, message):
    if not ok: raise RuntimeError(message)

def pair(path, digest): return {"path": str(path), "sha256": digest}
def sha(raw): return hashlib.sha256(raw).hexdigest()
def encoded(value): return (json.dumps(value, indent=2, sort_keys=True) + "\n").encode("utf-8")

def raw(pin, limit=32 << 20):
    need(isinstance(pin, dict) and set(pin) == {"path", "sha256"}
         and isinstance(pin["path"], str) and re.fullmatch("[0-9a-f]{64}", pin["sha256"] or ""),
         "actual path/SHA pair required")
    path = Path(pin["path"])
    need((any(path.is_relative_to(root) for root in INPUT_ROOTS) or path in EXTRA_INPUTS)
         and not path.is_relative_to(SOURCE)
         and not {"private", "go-build", "go-mod"}.intersection(part.lower() for part in path.parts)
         and path.suffix.lower() == ".json", "only original control metadata may be read")
    check(path, file=True)
    with path.open("rb") as stream: value = stream.read(limit + 1)
    need(len(value) <= limit and sha(value) == pin["sha256"], "actual metadata/template pin differs")
    need(str(path) not in READ_PINS or READ_PINS[str(path)] == pin["sha256"], "metadata changed")
    READ_PINS[str(path)] = pin["sha256"]
    return value

def control(pin): return json.loads(raw(pin))

def receive_positive(bound):
    full = control(bound["positive_full"]["independent_receiver"])
    need(full.get("schema") == "final-full-root-independent-receiving-v1"
         and full.get("classification") == "PASS/CLOSED"
         and full.get("physical_complete") is True and full.get("qualification_passed") is True
         and full.get("original_failure_reclassified") is False,
         "the actual full PASS/CLOSED prerequisite is absent")
    need(set(full["literal_phases"]) == {"default", "state"}
         and set(full["integration_children"]) == {"default", "state"}
         and full["integration_original_owners_checked"] == 30,
         "both full modes and all30 original integration owners are required")
    count = 0
    for phase in ("default", "state"):
        entry = full["literal_phases"][phase]
        need(entry["passed"] is True and entry["command_exit_code"] == 0
             and full["integration_children"][phase]["passed"] is True
             and len(full["integration_original_owner_sets"][phase]["children"]) == 15,
             "actual full mode or integration child set differs")
        rows = [row for group in entry["mandatory_roots"].values() for row in group]
        need(len(rows) == 22 and all(row["runs"] == 1 and row["outcome"] == "pass" for row in rows),
             "all22 mandatory outer roots per mode must pass once")
        count += len(rows)
    need(count == 44, "the agreed44 outer mandatory results are required")
    source = bound["source"]
    need((full["source_commit"], full["source_tree"]) == (source["commit"], source["tree"]),
         "positive full Source differs")
    result = {}
    for role in ("main_receipt", "default_plan", "default_api_receipt",
                 "default_api_namespace_receipt", "default_api_request"):
        pair = bound["positive_full"][role]
        need(full["metadata_pins"].get(pair["path"]) == pair["sha256"],
             "positive evidence is not from this full original: " + role)
        result[role] = control(pair)
    result["root_acceptance"] = control(bound["positive_full"]["root_acceptance"])
    result["independent_receiver"] = full
    return result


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



def main():
    global INPUT_ROOTS, EXTRA_INPUTS, SOURCE
    parser = argparse.ArgumentParser(description=__doc__)
    for key in ("workspace", "runs", "inputs", "source", "maps", "input"):
        parser.add_argument("--" + key, type=Path, required=True)
    parser.add_argument("--input-sha256", required=True)
    args = parser.parse_args()
    need(os.name == "nt" and sys.flags.isolated and sys.flags.no_site and sys.dont_write_bytecode,
         "isolated Windows Python -I -S -B required")
    TASK, RUNS, SOURCE = args.workspace, args.runs, args.source
    TOP = args.inputs / "full"
    RUNTIME = TOP / "runtime-prepared-v1"
    PACKET = TOP / "negative-packet"
    PRODUCER = args.inputs / "producer" / "bound-v1"
    for path in (TASK, RUNS, SOURCE, TOP, RUNTIME, args.maps, PRODUCER):
        check(path)
    need(RUNS.parent == args.inputs.parent == TASK and RUNS != args.inputs
         and args.input.parent == TOP and not TASK.is_relative_to(SOURCE)
         and not any(SOURCE.is_relative_to(root) for root in (args.inputs, RUNS)), "original workspace, checkout and full inputs required")
    INPUT_ROOTS = (TOP, RUNS, PRODUCER)
    EXTRA_INPUTS = {args.maps / "source-map.json"}
    input_pin = pair(args.input, args.input_sha256)
    incoming = control(input_pin)
    need(incoming.get("schema") == "owner664-wrong-sha-DATA-binding-input-v1"
         and incoming.get("status") == "ROOT_POSITIVE_FULL_INPUTS_RECEIVED"
         and incoming.get("root_binding_reviewed") is True,
         "actual Root-reviewed positive inputs required")
    source = incoming["source"]
    need(source.get("root") == str(SOURCE) and type(source.get("file_count")) is int and source["file_count"] > 0
         and all(isinstance(source.get(key), str) and re.fullmatch(pattern, source[key])
                 for key, pattern in (("commit", "[0-9a-f]{40}"), ("tree", "[0-9a-f]{40}"),
                                      ("epoch", "[0-9a-f]{64}"))),
         "actual Root-supplied current Source tuple required")
    commit, tree, epoch = source["commit"], source["tree"], source["epoch"]
    bound = {"source": source, "positive_full": incoming["positive_full"]}
    positive = receive_positive(bound)  # Exact pure DATA function from caller; no runtime import.
    full = positive["independent_receiver"]
    need(isinstance(positive["root_acceptance"], dict) and positive["root_acceptance"],
         "mandatory actual Root acceptance bytes required")
    # Root acceptance is an opaque pinned actual record, joined by this reviewed input and later grant.
    manifest_pin = incoming["runtime_manifest"]
    need(manifest_pin["path"] == str(RUNTIME / "runtime-manifest.json")
         and full["metadata_pins"].get(manifest_pin["path"]) == manifest_pin["sha256"],
         "actual positive current runtime manifest differs")
    manifest = control(manifest_pin)
    cfg_pin = manifest["configuration"]
    need(manifest["reviewed"] is True and manifest["schema"] == "literal-successor-runtime-v1"
         and (manifest["source_commit"], manifest["source_tree"]) == (commit, tree),
         "reviewed full runtime required")
    need(cfg_pin["path"] == str(RUNTIME / "runtime-inputs.json")
         and full["metadata_pins"].get(cfg_pin["path"]) == cfg_pin["sha256"]
         and full["runtime_file_pins"] == manifest["files"], "actual qualified runtime pins differ")
    cfg = control(cfg_pin)
    need(cfg["task_root"] == str(TASK) and re.fullmatch("[a-zA-Z0-9_-]{1,80}", cfg["run_name"])
         and not os.path.isreserved(cfg["run_name"]), "unexpected positive runtime path")
    RUN = RUNS / cfg["run_name"]
    parent_pin = full["controls"]["parent"]
    parent_path = TASK / (RUN.name + "-parent.json")
    need(parent_pin["path"] == str(parent_path)
         and full["metadata_pins"].get(str(parent_path)) == parent_pin["sha256"]
         and full["controls"]["main"] == bound["positive_full"]["main_receipt"]
         and full["controls"]["main"]["path"] == str(RUN / "receipt.json"),
         "original closed parent or main differs")
    EXTRA_INPUTS.add(parent_path)
    parent = control(parent_pin)
    ctx = parent["ordinary_context"]
    need(parent["state"] == "received" and parent["status"] == "PASS" and parent["exit_code"] == 0
         and parent["runtime_manifest"] == manifest_pin and parent["configuration"] == cfg_pin
         and ctx["elevated"] is False and ctx["administrator"] is False
         and ctx["integrity_sid"] == "S-1-16-8192" and ctx["token_type"] == 1
         and type(ctx["session"]) is int and ctx["session"] == ctx["active_console_session"] > 0
         and re.fullmatch("[A-Za-z0-9-]{1,63}", ctx["host"])
         and re.fullmatch("[0-9a-f]{64}", ctx["user_sid_sha256"]),
         "original ordinary console session differs")
    need((cfg["source_commit"], cfg["source_tree"], cfg["source_file_count"]) == (commit, tree, source["file_count"])
         and cfg["source_dir"] == str(SOURCE) and cfg["runs_root"] == str(RUNS)
         and cfg["run_name"] == RUN.name, "actual positive runtime/source differs")
    need(cfg["helper_applicability"]["path"] == str(PRODUCER / "helper-build-bindings.json"),
         "unexpected producer bindings")
    bindings = control(cfg["helper_applicability"])
    need(bindings["profile"] == "b" and bindings["source_map"] == source["map"]
         and source["map"]["path"] == str(args.maps / "source-map.json")
         and bindings["runtime_snapshot"] == cfg["source_snapshot"]
         and cfg["source_snapshot"]["path"] == str(PRODUCER / "runtime-source-snapshot.json"),
         "B helper source differs")
    source_map = control(source["map"])
    snapshot = control(cfg["source_snapshot"])
    need(source_map.get("schema") == "source-input-sha256-v1"
         and (source_map["commit"], source_map["tree"], source_map["tracked_files"]) == (commit, tree, source["file_count"])
         and source_map["source_root"] == str(SOURCE) and len(source_map["files"]) == source["file_count"]
         and snapshot == {"head": commit, "files": source_map["files"]}, "complete Source metadata differs")
    plan, invocation = positive["default_plan"], positive["default_api_receipt"]
    proof, old = positive["default_api_namespace_receipt"], positive["default_api_request"]
    issuer_input = incoming["issuer_request"]
    need(Path(issuer_input["path"]).parent == TOP, "issuer request must belong to the positive full directory")
    issuer_bytes = raw(issuer_input)
    request = json.loads(issuer_bytes)
    nonce = request.get("nonce", "")
    need(request.get("schema") == "owner664-wrong-sha-issuer-request-v1"
         and re.fullmatch("[0-9a-f]{32}", nonce)
         and request["positive_request"] == bound["positive_full"]["default_api_request"]
         and request["positive_full_receiver"] == bound["positive_full"]["independent_receiver"],
         "Root-supplied actual fresh issuer request required")
    need(plan["phase"] == invocation["phase"] == old["phase"] == "default"
         and invocation["package"] == old["package"] == API and invocation["status"] == "PASS"
         and invocation["commands_quiescent"] is True and invocation["native_custody_settled"] is True
         and invocation["request_sha256"] == bound["positive_full"]["default_api_request"]["sha256"]
         and invocation["request_nonce"] == old["nonce"] != nonce
         and invocation["owner"]["sha256"] == bound["positive_full"]["default_api_namespace_receipt"]["sha256"]
         and invocation["owner"]["proof"] == proof, "selected default API original differs")
    image = incoming["retained_api_image"]
    need(isinstance(image, dict) and set(image) == {"path", "sha256"}
         and re.fullmatch("[0-9a-f]{64}", image["sha256"] or ""), "actual retained image pin required")
    digest = image["sha256"]
    need(re.fullmatch(r"n[0-9a-f]{12}/n/r/bin/api[.]test[.]exe",
                      Path(image["path"]).relative_to(RUNS).as_posix()),
         "only the original retained API image is admissible")
    need(proof["schema"] == "api-namespace-full-suite-v2" and proof["mode"] == "incoming-go-image-copy"
         and image["path"] == proof["execution_binary"]
         and proof["expected_sha256"] == proof["binary_sha256"] == proof["execution_sha256"] == digest
         and proof["binary"] == old["binary"] == invocation["incoming"]
         and invocation["incoming_sha256"] == old["binary_sha256"] == digest,
         "retained execution image does not join actual incoming image metadata")
    helper = cfg["controllers"]["namespace"]
    cwd, test_args = str(SOURCE / "internal" / "api"), list(old["argv"])
    need(flags_are_literal(test_args) and test_args == invocation["original_argv"] == proof["args"]
         and proof["compiled_tags"] == [] and old["cwd"] == invocation["original_cwd"] == proof["source_dir"] == cwd
         and helper["path"] == plan["tools"]["namespace"] and plan["driver_root"] == str(RUN)
         and plan["receiver_publisher_source"]["source_epoch"] == epoch
         and invocation["marked_receiver_source"]["publisher_source"] == plan["receiver_publisher_source"],
         "qualified positive helper/arguments/Source epoch differ")
    caller_root, namespace_root = RUNS / ("x" + nonce[:12]), RUNS / ("n" + nonce[:12])
    bad_sha = ("1" if digest[0] == "0" else "0") + digest[1:]
    need(request["binary"] == image["path"] and request["binary_sha256"] == digest
         and request["expected_sha256"] == bad_sha and request["args"] == test_args and request["cwd"] == cwd
         and request["caller_run"] == str(caller_root) and request["namespace_parent"] == str(namespace_root / "n")
         and (request["source_commit"], request["source_tree"], request["source_epoch"]) == (commit, tree, epoch),
         "only first expected-SHA character may differ")
    need(not any(os.path.lexists(p) for p in (PACKET, caller_root, namespace_root)), "fresh packet/scopes required")
    runtime = {role: pair(RUNTIME / name, manifest["files"][name]) for role, name in
               (("adapter", "adapter_successor.py"), ("primitives", "primitives_successor.py"),
                ("core", "core_successor.py"), ("private_scope_helper", "private_run_scope.py"))}
    runtime.update(configuration=cfg_pin, guard=cfg["guard"], windows_job=cfg["windows_job"])
    python = cfg["tools"]["python"]
    values = dict(PROFILE="b", PACKET_REPR=str(PACKET), PYTHON_PATH_REPR=python["path"],
                  PYTHON_SHA=python["sha256"], HOST_REPR=ctx["host"], SESSION_REPR=ctx["session"],
                  USER_DIGEST_REPR=ctx["user_sid_sha256"])
    payloads = {}
    for name in TEMPLATES.values():
        template = ROOT / (name + ".in")
        template_sha = sha(P["roles"]["_read"](template))
        payloads[name] = P["render"]("wrong-sha/" + name, values)
        need(sha(P["roles"]["_read"](template)) == template_sha, "template changed during rendering")
        READ_PINS[str(template)] = template_sha
    bound.update(schema="owner664-wrong-sha-caller-bindings-v1", status="BOUND_FOR_ROOT_EXECUTION_REVIEW",
                 execution_authorized=False, packet=str(PACKET), runtime=runtime, retained_api_image=image,
                 namespace_helper=helper, issuer_request=pair(PACKET / "issuer-request.json", sha(issuer_bytes)),
                 code={role: pair(PACKET / name, sha(payloads[name])) for role, name in TEMPLATES.items()},
                 prerequisite={"full_commands_PASS_CLOSED": True, "mandatory_outer_results": 44,
                     "mandatory_outer_passes": 44, "integration_owners_per_mode": 15,
                     "integration_modes": ["default", "state"],
                     "actual_root_acceptance": bound["positive_full"]["root_acceptance"]},
                 budgets_seconds={"admission": 5, "suite": 300, "cleanup": 10, "original_wait": 320},
                 root_grant="Separate Root-supplied --grant/--grant-sha256 after concrete bindings review.",
                 runtime_started=False)
    payloads["issuer-request.json"] = issuer_bytes
    payloads["caller-bindings.json"] = encoded(bound)
    result = {"schema": "owner664-wrong-sha-bound-packet-manifest-v1", "status": "BOUND_DATA_NOT_EXECUTED",
              "binding_input": input_pin, "issuer_input": issuer_input,
              "positive_full_receiver": bound["positive_full"]["independent_receiver"],
              "positive_Root_acceptance": bound["positive_full"]["root_acceptance"],
              "actual_runtime_manifest": manifest_pin, "source": source,
              "files": {name: {"bytes": len(value), "sha256": sha(value)} for name, value in payloads.items()},
              "read_metadata_template_pins": READ_PINS, "Source_API_helper_cache_payloads_read": False,
              "runtime_imported_or_executed": False, "Root_execution_grant_created": False,
              "separate_final_Root_execution_review_and_grant_required": True}
    payloads["artifact-manifest.json"] = encoded(result)
    need(not any(os.path.lexists(p) for p in (PACKET, caller_root, namespace_root)), "fresh outputs changed")
    PACKET.mkdir()
    for name, value in payloads.items():
        with (PACKET / name).open("xb") as stream:
            stream.write(value); stream.flush(); os.fsync(stream.fileno())
        need((PACKET / name).read_bytes() == value, "new DATA packet readback differs")
    print(json.dumps({"packet": str(PACKET), "manifest": pair(PACKET / "artifact-manifest.json",
          sha(payloads["artifact-manifest.json"])), "bindings": pair(PACKET / "caller-bindings.json",
          sha(payloads["caller-bindings.json"])), "status": result["status"]}, indent=2))

if __name__ == "__main__": main()
