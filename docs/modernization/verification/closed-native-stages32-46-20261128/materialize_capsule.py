"""Materialize one fixed CLOSED evidence capsule as DATA.
No subprocesses, preserved-source imports, Git, tests, Source/cache reads, or cleanup.
"""
import argparse
import gzip
import hashlib
import json
import re
from pathlib import Path, PurePosixPath

SCHEMA = "closed-native-stages32-46-materialization-v1"
COUNTS = (22, 127, 254, 44, 498, 34836710, 275)


def need(ok, why):
    if not ok:
        raise ValueError(why)


def sha(raw):
    return hashlib.sha256(raw).hexdigest()


def encoded(value, transform):
    if transform == "double_backslashes":
        value = value.replace("\\", "\\\\")
    elif transform == "quadruple_backslashes":
        value = value.replace("\\", "\\\\\\\\")
    elif transform == "forward_slashes":
        value = value.replace("\\", "/")
    else:
        need(transform == "literal", "unknown explicit role transform")
    return value.encode("utf-8")


def rel(value):
    p = PurePosixPath(value)
    need(value and "\\" not in value and ":" not in value and
         not p.is_absolute() and ".." not in p.parts and "." not in p.parts
         and str(p) == value, "unclean relative DATA path")
    return Path(*p.parts)


def json_bytes(value):
    return (json.dumps(value, ensure_ascii=False, indent=2) + "\n").encode("utf-8")


def ordinary(path):
    need(path.is_file() and not path.is_symlink(), "ordinary DATA input required")
    return path.read_bytes()


def closed_command(c):
    n, io, finish = c["native"], c["io"], c["completion_receiving"]
    need(type(c["exit_code"]) is int and n["direct_exit_code"] == c["exit_code"]
         and n["direct_reaped"] and n["active_zero"] and n["handles_closed"]
         and not n["issues"], "native original closure missing")
    need(c["quiescence_state"] == "complete" and c["original_owner_retained"]
         and c["original_readers_retained"] and c["original_readers_joined"],
         "original ownership/readers incomplete")
    need(finish["schema"] == "ordinary-original-native-io-completion-v1"
         and finish["lifecycle_state"] == "CLOSED"
         and finish["native"] == n and finish["io"] == io
         and finish["original_owner_retained"] and finish["original_readers_joined"],
         "original completion receiving differs")
    for stream in ("stdout", "stderr"):
        x = io[stream]
        need(all(x[k] is True for k in ("acquired", "worker_started",
             "worker_complete", "eof", "pipe_close_returned", "capture_close_returned"))
             and x["error"] is None, "original capture lifetime incomplete")


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--plan", type=Path, required=True)
    p.add_argument("--plan-sha256", required=True)
    args = p.parse_args()
    plan_raw = ordinary(args.plan)
    need(sha(plan_raw) == args.plan_sha256, "reviewed DATA plan changed")
    plan = json.loads(plan_raw)
    need(sha(ordinary(Path(__file__))) == plan["materializer_sha256"], "reviewed materializer changed")
    need(plan["schema"] == SCHEMA and len(plan["events"]) == COUNTS[0],
         "fixed event inventory differs")
    roots = {k: Path(v) for k, v in plan["roots"].items()}
    work = Path(plan["role_values"]["approved_work_area"])
    need(all(p.is_absolute() and p.is_relative_to(work) for p in roots.values()),
         "roots must remain inside the explicitly approved work area")
    out, private = Path(plan["output"]), Path(plan["private_output"])
    need(out.parent == roots["recovery"] and private.parent == roots["recovery"]
         and out != private and not out.exists() and not private.exists(),
         "two new absent DATA destinations required")
    originals, primary = {}, {}
    def add(role, path, pin=None, size=None):
        rel(role)
        need(role not in originals, "duplicate original role")
        raw = ordinary(path)
        need((pin is None or sha(raw) == pin) and
             (size is None or len(raw) == size), "original byte pin differs: " + role)
        originals[role] = {"path": str(path), "raw": raw, "sha256": sha(raw)}
        return raw
    def source(spec):
        return roots[spec["root"]] / rel(spec["path"])

    # All 22 original native/IO lifetimes are admitted before any command payload.
    for event in plan["events"]:
        name = event["id"]
        run = roots["route"] / "runs" / ("cache-acceptance-" + name)
        prefix = "events/" + name + "/"
        raw = add(prefix + "receipt.json", run / "receipt.json", event["receipt_sha256"])
        receipt = json.loads(raw)
        root_raw = add(prefix + "root-receiving.json", run / "root-receiving.json")
        root = json.loads(root_raw)
        outer_raw = add(prefix + "outer-original.json",
                        roots["route"] / ("cache-acceptance-" + name + "-outer-original.json"))
        outer = json.loads(outer_raw)
        config_raw = add(prefix + "config.json",
                         roots["route"] / ("cache-acceptance-" + name + ".json"),
                         receipt["config_sha256"])
        config = json.loads(config_raw)
        add(prefix + "launch.json", run / "launch.json")
        audit_raw = add(prefix + "independent-root-data-audit.json", source(event["audit"]),
                        event["audit"].get("sha256"))
        audit = json.loads(audit_raw)
        need(receipt["status"] == event["status"]
             and len(receipt["commands"]) == event["commands"]
             and receipt["command_quiescence"]["complete"] is True,
             "original event result or command inventory differs: " + name)
        need(root["receipt_sha256"] == sha(raw) and root["original_controller_reaped"]
             and root["controller_capture_handles_closed"], "controller not received")
        need(outer["same_process_start_object"] and outer["wait_returned"]
             and outer["original_process_object_disposed"]
             and not outer["new_job_or_tree_wait"] and not outer["wait_errors"]
             and outer["exit_code"] == root["controller_exit_code"]
             and outer["config_sha256"] == sha(config_raw),
             "outer original process closure differs")
        for key, actual in (("receipt_sha256", sha(raw)), ("root_sha256", sha(root_raw)),
                            ("outer_sha256", sha(outer_raw)), ("config_sha256", sha(config_raw))):
            if key in audit:
                need(audit[key] == actual, "independent root pin differs: " + key)
        for c in receipt["commands"]:
            closed_command(c)
        primary[name] = {"run": run, "receipt": receipt, "config": config, "audit": audit}
    capture_count = controller_count = command_count = 0
    for name, data in primary.items():
        run, receipt = data["run"], data["receipt"]
        for c in receipt["commands"]:
            command_count += 1
            for stream in ("stdout", "stderr"):
                path = Path(c[stream])
                need(path.parent == run and re.fullmatch(r"[A-Za-z0-9_.-]+", path.name),
                     "capture outside its exact CLOSED event")
                add("events/" + name + "/captures/" + path.name, path,
                    c[stream + "_sha256"], c["io"][stream]["bytes_stored"])
                capture_count += 1
        for stream in ("stdout", "stderr"):
            add("events/" + name + "/controller." + stream, run / ("controller." + stream),
                sha(b""), 0)
            controller_count += 1
    need((command_count, capture_count, controller_count) == COUNTS[1:4],
         "127 commands/254 command captures/44 controller captures required")

    for spec in plan["originals"]:
        add(spec["role"], source(spec), spec.get("sha256"), spec.get("bytes"))
    for candidate in plan["candidates"]:
        base = roots[candidate["root"]] / rel(candidate["path"])
        prefix = "candidates/" + candidate["role"] + "/"
        for name in candidate["files"]:
            add(prefix + name, base / rel(name), candidate.get("pins", {}).get(name))
        if "artifact-manifest.json" in candidate["files"]:
            manifest = json.loads(originals[prefix + "artifact-manifest.json"]["raw"])
            for row in manifest["files"]:
                actual = originals[prefix + row["path"]]
                need(len(actual["raw"]) == row["bytes"] and actual["sha256"] == row["sha256"],
                     "frozen candidate source manifest differs")
    need(len(originals) == COUNTS[4] and
         sum(len(x["raw"]) for x in originals.values()) == COUNTS[5] and
         len({x["sha256"] for x in originals.values()}) == COUNTS[6],
         "fixed 498 original text files/byte inventory differs")

    roles = plan["role_values"]
    patterns = {}
    for role, value in roles.items():
        need(isinstance(value, str) and value and not any(c in value for c in "\0\r\n"),
             "explicit single-line role value required")
        for transform in ("quadruple_backslashes", "double_backslashes", "forward_slashes", "literal"):
            value_bytes = encoded(value, transform)
            marker = ("@@RECOVERY_CLOSED_TAIL_" + role.upper() + "_" + transform.upper() + "@@")
            patterns.setdefault(value_bytes, (role, transform, marker))
    expression = re.compile(b"|".join(re.escape(x) for x in sorted(patterns, key=lambda x: (-len(x), x))))
    payloads, rows, selected_roles, issues = {}, [], set(), []
    machine = re.compile(rb"(?i)(?:[a-z]:[\\/]+(?:Users|dev|home|msys64|trash)[\\/]+|/(?:Users|home)/|S-1-5-21-(?:\d+-){2}\d+-\d+)")
    credential = re.compile(rb"(?i)\b(?:password|passwd)\s*[:=]\s*['\"][^'\"\r\n]{3,}['\"]")
    for role, item in originals.items():
        raw = item["raw"]
        raw.decode("utf-8")  # Exact UTF-8 source/capture DATA, never imported.
        counts = {}
        def replace(match):
            r, t, marker = patterns[match.group()]
            counts[(r, t, marker)] = counts.get((r, t, marker), 0) + 1
            return marker.encode("ascii")
        template = expression.sub(replace, raw)
        substitutions = [{"role": r, "transform": t, "marker": m, "occurrences": n}
                         for (r, t, m), n in sorted(counts.items())]
        restored = template
        for sub in substitutions:
            restored = restored.replace(sub["marker"].encode("ascii"),
                                        encoded(roles[sub["role"]], sub["transform"]))
            selected_roles.add(sub["role"])
        need(restored == raw, "explicit role round trip differs")
        for kind, rx in (("machine-path-candidate", machine), ("credential-shaped-candidate", credential)):
            for match in rx.finditer(template):
                issues.append({"role": role, "line": template[:match.start()].count(b"\n") + 1,
                               "kind": kind, "matched_value_sha256": sha(match.group())})
        suffix = ".go.txt" if ".go" in role.split("/")[-1] else ".txt"
        published = "payloads/" + item["sha256"] + suffix + (".template" if substitutions else "")
        need(published not in payloads or payloads[published] == template, "payload collision")
        payloads[published] = template
        rows.append({"original_role_path": role, "original_bytes": len(raw),
                     "original_sha256": item["sha256"], "published_path": published,
                     "kind": "transparent_template" if substitutions else "exact",
                     "published_bytes": len(template), "published_sha256": sha(template),
                     "substitutions": substitutions})
    need(not issues, "unmapped disclosure candidates; no output written: " + json.dumps(issues[:30]))

    tb = json.loads(originals["trace/trace-bindings.json"]["raw"])
    packed = ordinary(source(plan["trace"]))
    need(len(packed) == tb["published_gzip"]["bytes"] and sha(packed) == tb["published_gzip"]["sha256"],
         "previously reviewed trace template changed")
    template = gzip.decompress(packed)
    need(len(template) == tb["template"]["bytes"] and sha(template) == tb["template"]["sha256"],
         "decoded trace template differs")
    raw = template
    for sub in tb["substitutions"]:
        token = sub["marker"].encode("ascii")
        need(raw.count(token) == sub["occurrences"], "trace role count differs")
        raw = raw.replace(token, encoded(roles[sub["role"]], sub["transform"]))
        selected_roles.add(sub["role"])
    need(len(raw) == tb["original"]["bytes"] and sha(raw) == tb["original"]["sha256"],
         "lossless original trace reconstruction differs")
    trace_path = "trace/attach.trace.template.gz"
    payloads[trace_path] = packed
    rows.append({"original_role_path": "trace/attach.trace",
                 "original_bytes": len(raw), "original_sha256": sha(raw),
                 "published_path": trace_path, "kind": "transparent_template",
                 "storage_encoding": "gzip", "decoded_template_bytes": len(template),
                 "decoded_template_sha256": sha(template), "published_bytes": len(packed),
                 "published_sha256": sha(packed), "substitutions": tb["substitutions"]})
    bindings = {"schema": "original-v6-source-preservation-bindings-v1",
                "source_file_count": len(rows),
                "required_roles": {r: plan["role_descriptions"][r] for r in sorted(selected_roles)},
                "files": sorted(rows, key=lambda x: x["original_role_path"])}
    binding_raw = json_bytes(bindings)
    renderer = ordinary(source(plan["renderer_template"]))
    need(sha(renderer) == plan["renderer_template"]["sha256"], "reviewed renderer template changed")
    need(renderer.count(b"@@BINDINGS_SHA256@@") == 1, "renderer binding token differs")
    renderer = renderer.replace(b"@@BINDINGS_SHA256@@", sha(binding_raw).encode("ascii"))
    readme_raw = ordinary(source(plan["readme_template"]))
    need(sha(readme_raw) == plan["readme_template"]["sha256"], "reviewed README template changed")
    readme = readme_raw.decode("utf-8")
    source_table = "\n".join("| " + x["original_role_path"] + " | " + str(x["original_bytes"]) +
                             " | " + x["original_sha256"] + " |"
                             for x in rows if x["original_role_path"].startswith(("candidates/", "scripts/", "source5cf/", "trace/preservation-source/")))
    replacements = {"SOURCE_PIN_TABLE": source_table, "ORIGINAL_COUNT": str(len(rows)),
                    "BINDINGS_SHA256": sha(binding_raw), "RENDERER_SHA256": sha(renderer),
                    "PAYLOAD_COUNT": str(len(payloads))}
    for key, value in replacements.items():
        token = "{{" + key + "}}"
        need(readme.count(token) == 1, "README placeholder differs: " + key)
        readme = readme.replace(token, value)
    need("{{" not in readme, "unbound README field")
    files = dict(payloads)
    files.update({"source-bindings.json": binding_raw, "reconstruct_sources.py": renderer,
                  "README.md": readme.encode("utf-8"), ".gitattributes": b"* -text\n",
                  "event-index.json": json_bytes(plan["events"]),
                  "materialize_capsule.py": ordinary(Path(__file__)),
                  "author-data-checks.json": json_bytes({
                      "schema": SCHEMA, "status": "EXACT_CLOSED_DATA_MATERIALIZED",
                      "events": 22, "commands": 127, "command_captures": 254,
                      "empty_controller_captures": 44, "original_text_files": 498,
                      "original_text_bytes": COUNTS[5], "lossless_trace_preserved": True,
                      "trace_role_substitutions": 531, "scanner_qualification": "NOT_REQUESTED_BY_DATA_TOOL",
                      "preserved_sources_imported_or_executed": False,
                      "Source_cache_UNKNOWN_read": False, "historical_results_changed": False})})
    files["resource-disposition.json"] = json_bytes({
        "schema": "closed-native-stages32-46-resource-disposition-v1",
        "raw_trace": {"original_bytes": 2945227,
                      "original_sha256": "949ea4ed9d1463a19bfe194df9f3f8873f703d55cea5d9290b79251846f2e968",
                      "published_lossless_template": trace_path,
                      "disposition": "KEEP_PRIMARY_UNTIL_INDEPENDENT_PUBLIC_READBACK"},
        "compiled_api_test_image": {"bytes": 52978688,
            "sha256": "67de0fee324d0b90307026149aae5120db791713688d7935395b87e2df2c1da4",
            "disposition": "KEEP; exact source map, build argv and native receipt preserved; binary not copied"},
        "profile_binaries": [{"role": "profiles-v1/" + name + ".pprof", "bytes": size,
                             "disposition": "KEEP_UNTIL_PUBLIC_SUFFICIENCY_REVIEW"}
                            for name, size in (("syscall", 108190), ("sync", 6186),
                                               ("net", 1555), ("sched", 19950))],
        "profile_hash_authority": {"original_role": "trace/root-profile-analysis-v1.json",
                                  "sha256": originals["trace/root-profile-analysis-v1.json"]["sha256"]},
        "already_received_duplicate_move": {
            "files": 1, "bytes": 32663,
            "sha256": "5e3a6517a9fed3a329cea60d12915965720b37c2bb6a865880d3c0c05ed48feb",
            "evidence_original_role": "publication/docs124-v3-file-scope.json",
            "disposition": "Root moved a verified superseded publication copy to trash",
            "permanent_deletion": False},
        "preservation_author_moves_or_deletions": False,
        "UNKNOWN_or_active_scopes": "KEEP; not read or touched by this capsule"})
    files["source-provenance.json"] = json_bytes({
        "schema": "closed-native-stages32-46-source-provenance-v1",
        "Source5cf": {"commit": "5cf16febc74e208ce5864efa976741dd6c47306e",
                     "tree": "10bdda2f5f009ce275fd50b79b76111510179ea7",
                     "tracked_files": 3882, "tracked_bytes": 106029340,
                     "binding_originals": [r for r in originals if r.startswith("source5cf/")],
                     "full_commands": "NOT_QUALIFIED_BY_THIS_CAPSULE"},
        "fixture_role_provenance": "../closed-native-stages21-28-20261128/fixture-template-revision.json",
        "fixture_before_blob": "9d4a403e4d45794681a960ba357301506ef652eb",
        "fixture_before_commit": "5ad374eb60cadb8ad56ea167e3fb06edb44bdc18",
        "fixture_before_path": "internal/cli/supervise_prespawn_binary_gate_test.go",
        "external_history": ["../source267f-api-publication-tail-20261128/",
                             "../closed-native-stages21-28-20261128/"],
        "scope": "Exact archived candidates, maps and receipts; no transfer of qualification between Sources",
        "all_source_byte_pins": "source-bindings.json",
        "public_go_payloads": ".go.txt or .go.txt.template only"})
    need(not any(name.endswith(".go") for name in files), "public Go payload suffix forbidden")
    manifest = {"schema": "closed-native-stages32-46-artifact-manifest-v1",
                "files": [{"path": p, "bytes": len(b), "sha256": sha(b)}
                          for p, b in sorted(files.items())]}
    files["artifact-manifest.json"] = json_bytes(manifest)
    # All source bytes, transformations and names pass before the first output write.
    out.mkdir()
    private.mkdir()
    for name, raw in files.items():
        target = out / rel(name)
        target.parent.mkdir(parents=True, exist_ok=True)
        with target.open("xb") as stream:
            stream.write(raw)
        need(ordinary(target) == raw, "public materialization readback differs")
    private_files = {
        "roles.json": {r: roles[r] for r in sorted(selected_roles)},
        "original-byte-inputs.json": {"files": [{"role": r, "path": x["path"], "bytes": len(x["raw"]),
                                                "sha256": x["sha256"]} for r, x in originals.items()] +
                                  [{"role": "trace/attach.trace", "path": plan["original_trace"],
                                    "bytes": tb["original"]["bytes"], "sha256": tb["original"]["sha256"]}]}}
    for name, data in private_files.items():
        with (private / name).open("xb") as stream:
            stream.write(json_bytes(data))
    result = {"status": "EXACT_CLOSED_DATA_MATERIALIZED", "public_files": len(files),
              "originals": len(rows), "manifest_sha256": sha(files["artifact-manifest.json"]),
              "source_bindings_sha256": sha(binding_raw), "renderer_sha256": sha(renderer),
              "events": 22, "commands": 127, "preserved_sources_executed": False}
    with (private / "materialization-receipt.json").open("xb") as stream:
        stream.write(json_bytes(result))
    print(json.dumps(result))


if __name__ == "__main__":
    main()
