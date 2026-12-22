"""Receive a closed materialized evidence package as DATA; never execute preserved sources."""
import argparse, hashlib, json, os, re, runpy, stat
from pathlib import Path

MATERIALIZER_SHA = "882ff10082583b99c46d276ccec56f329509d288bbd6cefcd48e3db8641578d3"

def need(ok, message):
    if not ok:
        raise ValueError(message)

def pin(raw):
    return {"bytes": len(raw), "sha256": hashlib.sha256(raw).hexdigest()}

def dump(value):
    return (json.dumps(value, ensure_ascii=False, indent=2) + "\n").encode("utf-8")

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("inventory", "package", "materializer", "roles-json", "result", "used-roles-output"):
        parser.add_argument("--" + name, type=Path, required=True)
    for name in ("inventory-sha256", "manifest-sha256", "roles-sha256"):
        parser.add_argument("--" + name, required=True)
    args = parser.parse_args()
    need(pin(args.materializer.read_bytes())["sha256"] == MATERIALIZER_SHA, "materializer source changed")
    module = runpy.run_path(str(args.materializer), run_name="reviewed_materializer_receiving_helpers")
    read, relative, encode = module["read_original"], module["relative"], module["encoded_role"]
    inventory_raw = read(args.inventory, args.inventory_sha256)
    plan = json.loads(inventory_raw)
    need(Path(plan["output"]) == args.package and len(plan["files"]) == 357
         and len(plan["gates"]) == 59, "fixed admitted inventory scope")
    roles = json.loads(read(args.roles_json, args.roles_sha256))
    need(set(roles) == set(plan["required_roles"]), "exact operator role keys")
    for key, value in roles.items():
        expected = plan["required_roles"][key]
        need(pin(value.encode("utf-8")) == {"bytes": expected["utf8_bytes"], "sha256": expected["sha256"]},
             "operator role fingerprint")
    cache = {}
    for gate in plan["gates"]:
        raw = read(gate["path"], gate["sha256"])
        value = json.loads(raw)
        for key, expected in gate["expected"].items():
            need(key in value and type(value[key]) is type(expected) and value[key] == expected,
                 "mandatory typed gate changed")
        cache[gate["path"]] = raw
    manifest_raw = read(args.package / "artifact-manifest.json", args.manifest_sha256)
    manifest = json.loads(manifest_raw)
    need(manifest["status"] == "DATA_MATERIALIZED" and manifest["originals"] == 358
         and manifest["source_qualification_inherited"] is False, "materialized manifest scope")
    published = {"artifact-manifest.json": manifest_raw}
    for row in manifest["files"]:
        name = row["path"]
        relative(name)
        need(name not in published, "duplicate package member")
        published[name] = read(args.package / name, row["sha256"], row["bytes"])
    actual, pending = set(), [args.package]
    while pending:
        directory = pending.pop()
        facts = directory.lstat()
        need(stat.S_ISDIR(facts.st_mode) and not getattr(facts, "st_file_attributes", 0) & 0x400,
             "ordinary package directory")
        for item in directory.iterdir():
            facts = item.lstat()
            need(not stat.S_ISLNK(facts.st_mode) and not getattr(facts, "st_file_attributes", 0) & 0x400,
                 "non-reparse package member")
            if stat.S_ISDIR(facts.st_mode):
                pending.append(item)
            else:
                need(stat.S_ISREG(facts.st_mode), "ordinary package file")
                actual.add(item.relative_to(args.package).as_posix())
    need(actual == set(published), "exact package file set")
    bindings_raw = published["source-bindings.json"]
    need(pin(bindings_raw)["sha256"] == manifest["source_bindings_sha256"], "bindings manifest pin")
    bindings = json.loads(bindings_raw)
    need(bindings["source_file_count"] == len(bindings["files"]) == 358, "binding original count")
    used = set(bindings["required_roles"])
    need(used <= set(roles), "used role subset")
    for key in used:
        need(bindings["required_roles"][key] == plan["required_roles"][key], "published role definition changed")
    original_rows = {row["original_role_path"]: row for row in plan["files"]}
    need(len(original_rows) == 357, "unique original roles")
    original_rows["materializer/input-inventory.json"] = {
        "path": str(args.inventory), **pin(inventory_raw)}
    original_bytes, original_seen = 0, set()
    for item in bindings["files"]:
        role = item["original_role_path"]
        need(role in original_rows and role not in original_seen, "original role mapping")
        original_seen.add(role)
        source = original_rows[role]
        need(source["bytes"] == item["original_bytes"] and source["sha256"] == item["original_sha256"],
             "original pin mapping differs")
        raw = published[item["published_path"]]
        need(pin(raw) == {"bytes": item["published_bytes"], "sha256": item["published_sha256"]},
             "template pin differs")
        for sub in item["substitutions"]:
            marker = sub["marker"].encode("ascii")
            need(sub["role"] in used and re.fullmatch(rb"@@RECOVERY_[A-Z0-9_]+@@", marker)
                 and raw.count(marker) == sub["occurrences"], "exact role substitution")
            raw = raw.replace(marker, encode(roles[sub["role"]], sub["transform"]))
        need(pin(raw) == {"bytes": item["original_bytes"], "sha256": item["original_sha256"]},
             "inverse original fingerprint")
        current = cache.get(source["path"])
        if current is None:
            current = read(source["path"], source["sha256"], source["bytes"])
            cache[source["path"]] = current
        need(raw == current, "inverse bytes differ from actual admitted original")
        original_bytes += len(raw)
    need(original_seen == set(original_rows), "complete inverse source set")
    old_renderer = read(plan["renderer"]["path"], plan["renderer"]["sha256"], plan["renderer"]["bytes"])
    old = plan["renderer"]["bindings_assignment"].encode("ascii")
    need(old_renderer.count(old) == 1, "single renderer binding")
    wanted = old_renderer.replace(old, ('BINDINGS_SHA256 = "' + pin(bindings_raw)["sha256"] + '"').encode("ascii"), 1)
    need(published["reconstruct_sources.py"] == wanted, "renderer changed beyond one assignment")
    need(published["materialize_evidence.py"] == read(args.materializer, MATERIALIZER_SHA), "published materializer changed")
    need(published["README.md"] == (plan["public_readme"] + "\n").encode("utf-8"), "public README changed")
    need(not args.result.exists() and not args.used_roles_output.exists(), "fresh receiving outputs")
    used_raw = dump({key: roles[key] for key in sorted(used)})
    result = {
        "schema": "completion-package-independent-byte-review-v1",
        "status": "EXACT_PACKAGE_AND_ALL_ACTUAL_ORIGINAL_BYTES_VERIFIED",
        "inventory": pin(inventory_raw), "manifest": pin(manifest_raw),
        "bindings": pin(bindings_raw), "renderer": pin(wanted),
        "materializer_sha256": MATERIALIZER_SHA,
        "package_files": len(published), "package_bytes": sum(map(len, published.values())),
        "originals": len(original_seen), "original_bytes": original_bytes,
        "logical_rows": 516, "external_exact_references": 159,
        "external_reference_payloads_reacquired_by_this_script": False,
        "gates_verified_before_originals": 59, "private_used_roles": len(used),
        "private_used_roles_pin": pin(used_raw),
        "all_actual_originals_rehashed": True, "all_inverse_bytes_exact": True,
        "exact_package_file_set": True, "renderer_only_assignment_changed": True,
        "renderer_executed": False, "preserved_sources_executed": False,
        "native_Go_Git_or_tests_started": False,
        "Source_cache_images_or_ungranted_raw_read": False,
        "full_acceptance_granted": False}
    for path, raw in ((args.used_roles_output, used_raw), (args.result, dump(result))):
        with path.open("xb") as stream:
            stream.write(raw)
        need(path.read_bytes() == raw, "receiving write readback")
    print(json.dumps(result))

if __name__ == "__main__":
    main()
