"""Materialize only an explicit, closed evidence inventory as DATA.
No process, Git, network, Source traversal, cache payload, binary copying or cleanup.
Run only after root review and outside a full-run quiet window.
"""
import argparse, hashlib, json, os, re, stat
from pathlib import Path, PurePosixPath

SCHEMA = "original-v6-source-preservation-bindings-v1"
FIRST = {"closed-control-first-measurement", "preparation-metadata-first-measurement"}
FORBIDDEN_PARTS = {".git", ".scratch", "private", "go-build", "go-mod"}
FORBIDDEN_SUFFIXES = {".exe", ".dll", ".syso", ".zip", ".gz", ".xz", ".tar", ".7z", ".png"}
MAX_BYTES = 128 << 20

def need(ok, message):
    if not ok:
        raise ValueError(message)

def digest(raw):
    return hashlib.sha256(raw).hexdigest()

def relative(value):
    path = PurePosixPath(value)
    need(isinstance(value, str) and value and "\\" not in value and ":" not in value
         and not path.is_absolute() and ".." not in path.parts and "." not in path.parts
         and str(path) == value, "clean relative role path required")
    return path

def ordinary(path):
    path = Path(path)
    need(path.is_absolute(), "absolute local input required")
    for item in (*reversed(path.parents), path):
        facts = item.lstat()
        need(not stat.S_ISLNK(facts.st_mode)
             and not getattr(facts, "st_file_attributes", 0) & 0x400, "ordinary non-reparse input required")
    need(path.is_file(), "ordinary input file required")
    return path

def read_original(path, expected=None, expected_bytes=None):
    path = ordinary(path)
    before = path.stat()
    need(before.st_size <= MAX_BYTES, "input exceeds this reviewed DATA bound")
    with path.open("rb") as stream:
        raw = stream.read(MAX_BYTES + 1)
    after = path.stat()
    need((before.st_dev, before.st_ino, before.st_size, before.st_mtime_ns)
         == (after.st_dev, after.st_ino, after.st_size, after.st_mtime_ns)
         and len(raw) == before.st_size, "closed original changed while read")
    need(expected is None or digest(raw) == expected, "original SHA differs: " + str(path))
    need(expected_bytes is None or len(raw) == expected_bytes, "original size differs")
    raw.decode("utf-8-sig")  # No binary fallback, opaque encoding, or lossy decoding.
    return raw

def encoded_role(value, transform):
    if transform == "double_backslashes":
        value = value.replace("\\", "\\\\")
    elif transform == "quadruple_backslashes":
        value = value.replace("\\", "\\\\\\\\")
    else:
        need(transform == "literal", "unknown existing role transformation")
    return value.encode("utf-8")

def classify_machine_path_match(raw, match):
    """Classify one lexical token; never alter published bytes or native policy."""
    for scheme in (b"http://", b"https://"):
        start = match.start() - (len(scheme) - 4)
        end = start + len(scheme)
        if start < 0 or raw[start:end].lower() != scheme:
            continue
        preceding = raw[start - 1:start] if start else b""
        following = raw[end:end + 1]
        if preceding and (preceding.isalnum() or preceding in b"+._-"):
            continue
        if following and following not in b"/\\ \t\r\n\"'<>":
            return "http-scheme-suffix"
        if not following or following in b" \t\r\n\"'`":
            return "http-scheme-literal"

    # A drive token cannot start inside an ASCII identifier/prose word.
    preceding = raw[match.start() - 1:match.start()] if match.start() else b""
    if preceding and (preceding.isalnum() or preceding == b"_"):
        return "embedded-word-suffix"

    # Keep the two complete quoted UTC validators from the original classifier.
    tokens = (br"'^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$'",
              br'r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ"')
    proxy = b"https://proxy.golang.org,direct"
    repository = b"https://github.com/applicate2628/mcp-local-hub"
    quoted_examples = (br"`d:\\d`",
                       b"`" + proxy[4:] + b"`")
    for index, token in enumerate(tokens + quoted_examples):
        start = raw.find(token)
        while start >= 0:
            if start <= match.start() and match.end() <= start + len(token):
                return ("exact-date-regex-token" if index < len(tokens)
                        else "quoted-diagnostic-fragment")
            start = raw.find(token, start + 1)

    # Only a complete diagnostic field line may describe a truncated match.
    line_start = raw.rfind(b"\n", 0, match.start()) + 1
    line_end = raw.find(b"\n", match.end())
    line = raw[line_start:] if line_end < 0 else raw[line_start:line_end]
    field = re.fullmatch(
        rb'[ \t]*"literal_path_prefix"[ \t]*:[ \t]*("(?:[^"\\]|\\.)*")[ \t]*,?[ \t]*\r?',
        line,
    )
    if field and line_start + field.start(1) < match.start() and (
            match.end() <= line_start + field.end(1) - 1):
        try:
            value = json.loads(field.group(1))
        except (UnicodeDecodeError, json.JSONDecodeError):
            return "absolute-machine-path"
        patterns = (tokens[0][1:-1], tokens[1][2:-1])
        date_suffixes = {
            pattern[item.start():].decode("ascii")
            for pattern in patterns
            for item in re.finditer(rb"[A-Za-z]:[\\/]", pattern)
        }
        if value in date_suffixes:
            return "diagnostic-date-suffix"
        # Accept just the first scheme-suffix match, never a later drive path.
        if match.start() == line_start + field.start(1) + 1:
            proxy_suffix = proxy[4:].decode("ascii")
            repository_suffix = repository[4:].decode("ascii")
            if value == proxy_suffix or (
                    value.startswith(repository_suffix) and
                    value[len(repository_suffix):len(repository_suffix) + 1] in ("", "/", " ")):
                return "diagnostic-public-http-suffix"
    return "absolute-machine-path"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--inventory", type=Path, required=True)
    parser.add_argument("--inventory-sha256", required=True)
    parser.add_argument("--roles-json", type=Path, required=True)
    args = parser.parse_args()
    need(re.fullmatch("[0-9a-f]{64}", args.inventory_sha256), "reviewed inventory SHA required")
    inventory_raw = read_original(args.inventory, args.inventory_sha256)
    plan = json.loads(inventory_raw)
    need(plan["schema"] == "final-source-acceptance-evidence-inventory-v1"
         and plan["status"] == "PREPARED_NOT_MATERIALIZED", "reviewed inventory kind differs")
    output = Path(plan["output"])
    need(output.is_absolute() and output.drive.upper() == "D:" and not os.path.lexists(output)
         and output.parent.is_dir(), "new approved DATA output required")
    for parent in output.parents:
        facts = parent.lstat()
        need(stat.S_ISDIR(facts.st_mode) and not getattr(facts, "st_file_attributes", 0) & 0x400
             and not stat.S_ISLNK(facts.st_mode), "ordinary existing output ancestors required")
    # All immutable closure controls are received before any capture or preparation payload.
    cache, gates = {}, {}
    for gate in plan["gates"]:
        need(gate["id"] not in gates, "duplicate gate")
        raw = read_original(gate["path"], gate["sha256"])
        value = json.loads(raw)
        for key, expected in gate["expected"].items():
            need(key in value and type(value[key]) is type(expected) and value[key] == expected,
                 "closed original gate differs: " + gate["id"] + "/" + key)
        cache[gate["path"]] = raw
        gates[gate["id"]] = value
    rows = plan["files"]
    need(rows and len({row["original_role_path"] for row in rows}) == len(rows), "duplicate/empty role inventory")
    by_role = {row["original_role_path"]: row for row in rows}
    for row in rows:
        relative(row["original_role_path"])
        path = Path(row["path"])
        need(row["gate"] in gates and path.is_absolute() and path.drive.upper() == "D:"
             and not FORBIDDEN_PARTS.intersection(part.lower() for part in path.parts)
             and path.suffix.lower() not in FORBIDDEN_SUFFIXES,
             "file is outside this text-only closed inventory")
        if row["sha256"] is None and not row.get("pin_from_plan_role"):
            need(row["kind"] in FIRST, "unbound executed source/capture refused")
            if row["kind"] == "closed-control-first-measurement":
                need(path.name == row["first_measurement_leaf"]
                     and path.name in {"launch.json", "controller.stdout", "controller.stderr"}
                     and gates[row["gate"]].get("original_controller_reaped") is True
                     and gates[row["gate"]].get("controller_capture_handles_closed") is True,
                     "first capture measurement lacks its exact original close")
        else:
            need(row.get("pin_from_plan_role") or re.fullmatch("[0-9a-f]{64}", row["sha256"]),
                 "exact original SHA required")
    prepared, acquisitions = [], []
    for row in rows:
        expected = row["sha256"]
        if row.get("pin_from_plan_role"):
            source = by_role[row["pin_from_plan_role"]]
            need(source["sha256"] is not None and source["gate"] == row["gate"], "bound same-producer plan required")
            raw_plan = cache.get(source["path"])
            if raw_plan is None:
                raw_plan = read_original(source["path"], source["sha256"], source["bytes"])
                cache[source["path"]] = raw_plan
            inputs = json.loads(raw_plan)["input_files"]
            pins = {item["path"]: item["sha256"] for item in inputs} if isinstance(inputs, list) else inputs
            expected = pins[row["path"]]
            need(re.fullmatch("[0-9a-f]{64}", expected), "original executed-input pin missing")
        raw = cache.get(row["path"])
        if raw is None:
            raw = read_original(row["path"], expected, row["bytes"])
            cache[row["path"]] = raw
        need(expected is None or digest(raw) == expected, "cached original pin differs")
        need(row["bytes"] is None or len(raw) == row["bytes"], "cached original size differs")
        prepared.append((row["original_role_path"], raw))
        acquisitions.append({"original_role_path": row["original_role_path"], "sha256": digest(raw),
            "bytes": len(raw), "gate": row["gate"], "kind": row["kind"],
            "pin_basis": "original-plan-input" if row.get("pin_from_plan_role") else
                         "accepted-original-pin" if expected is not None else "first-closed-DATA-measurement"})
    # Preserve the actually reviewed local inventory itself with transparent roles.
    prepared.append(("materializer/input-inventory.json", inventory_raw))
    roles = json.loads(read_original(args.roles_json))
    need(isinstance(roles, dict) and set(roles) == set(plan["required_roles"]), "supply the exact explicit role keys")
    replacements, spelling_roles = [], {}
    for name, value in roles.items():
        need(re.fullmatch("[a-z][a-z0-9_]*", name) is not None, "simple explicit role name required")
        need(isinstance(value, str) and value and not any(c in value for c in "\0\r\n")
             and "@@RECOVERY_" not in value, "nonempty single-line operator role required")
        for transform, suffix in (("literal", "RAW"), ("double_backslashes", "JSON"),
                                  ("quadruple_backslashes", "NESTED_JSON")):
            spelling = encoded_role(value, transform)
            if spelling in spelling_roles:
                need(spelling_roles[spelling] == name, "different roles have ambiguous identical spellings")
                continue  # Forward-slash spellings have the same bytes in all three transformations.
            spelling_roles[spelling] = name
            marker = "@@RECOVERY_FINAL_" + name.upper() + "_" + suffix + "@@"
            replacements.append((spelling, marker.encode("ascii"), name, transform))
    replacements.sort(key=lambda row: (-len(row[0]), row[1]))
    payloads, entries, used_roles = {}, [], set()
    for role_path, raw in prepared:
        published, substitutions = raw, []
        for old, marker, name, transform in replacements:
            occurrences = published.count(old)
            if occurrences:
                need(marker not in raw, "marker collides with original data")
                published = published.replace(old, marker)
                substitutions.append({"marker": marker.decode("ascii"), "role": name,
                                      "transform": transform, "occurrences": occurrences})
                used_roles.add(name)
        # A new unrecognized machine path blocks publication instead of being encoded or hidden.
        for path_match in re.finditer(rb"[A-Za-z]:[\\/]", published):
            if classify_machine_path_match(published, path_match) == "absolute-machine-path":
                line = published[:path_match.start()].count(b"\n") + 1
                need(False, "unmapped absolute machine path remains: " + role_path + ":" + str(line))

        restored = published
        for sub in substitutions:
            token = sub["marker"].encode("ascii")
            need(restored.count(token) == sub["occurrences"], "role occurrence count changed")
            restored = restored.replace(token, encoded_role(roles[sub["role"]], sub["transform"]))
        need(restored == raw, "transparent roles do not reconstruct the exact original")
        suffix = ".go.txt" if role_path.endswith(".go") else ".txt"
        published_path = "payloads/" + digest(raw) + suffix + (".template" if substitutions else "")
        need(published_path not in payloads or payloads[published_path] == published, "payload collision")
        payloads[published_path] = published
        entries.append({"original_role_path": role_path, "published_path": published_path,
            "kind": "transparent-template" if substitutions else "exact-bytes",
            "original_bytes": len(raw), "original_sha256": digest(raw),
            "published_bytes": len(published), "published_sha256": digest(published), "substitutions": substitutions})
    bindings = {"schema": SCHEMA, "purpose": "Closed final Source/preparation evidence; no inherited full acceptance.",
        "source_file_count": len(entries), "required_roles": {k: plan["required_roles"][k] for k in sorted(used_roles)},
        "source_qualification_inherited": False, "existing_source_files_changed": False,
        "native_ephemeral_numeric_ids_preserved": True, "files": entries}
    dump = lambda value: (json.dumps(value, ensure_ascii=False, indent=2) + "\n").encode("utf-8")
    binding_raw = dump(bindings)
    renderer = read_original(plan["renderer"]["path"], plan["renderer"]["sha256"])
    old = plan["renderer"]["bindings_assignment"].encode("ascii")
    need(renderer.count(old) == 1, "existing renderer binding assignment differs")
    renderer = renderer.replace(old, ('BINDINGS_SHA256 = "' + digest(binding_raw) + '"').encode("ascii"), 1)
    metadata = {"source_commit": plan["source_commit"], "source_tree": plan["source_tree"],
        "source_file_count": plan["source_file_count"], "materialization": "DATA_ONLY",
        "primary_full_results": "NOT_RECEIVED_IN_THIS_PREPARATION_PACKET",
        "future_after_closure": plan["future_after_closure"], "publication_constraint": plan["publication_constraint"],
        "original_files": acquisitions, "binary_and_resource_keep": plan["keep_provenance"],
        "pending_unique_metadata_keep": plan["pending_unique_metadata_keep"],
        "cache_payload_copied": False, "sources_or_native_code_executed": False, "original_status_changed": False}
    payloads.update({"source-bindings.json": binding_raw, "reconstruct_sources.py": renderer,
        "evidence.json": dump(metadata), "materialize_evidence.py": read_original(Path(__file__)),
        "README.md": (plan["public_readme"] + "\n").encode("utf-8")})
    # Every original, role substitution and reconstruction was checked before the first output write.
    output.mkdir(parents=False, exist_ok=False)
    written = []
    for name, raw in sorted(payloads.items()):
        rel = relative(name)
        need(not name.endswith(".go"), "published Go artifact must have a non-source suffix")
        destination = output / Path(*rel.parts)
        destination.parent.mkdir(parents=True, exist_ok=True)
        with destination.open("xb") as stream:
            stream.write(raw)
        need(destination.read_bytes() == raw, "new DATA write readback differs")
        written.append({"path": name, "bytes": len(raw), "sha256": digest(raw)})
    manifest = {"schema": "final-source-acceptance-evidence-artifacts-v1", "status": "DATA_MATERIALIZED",
        "originals": len(entries), "unique_payloads": len(payloads) - 5, "files": written,
        "source_bindings_sha256": digest(binding_raw), "source_qualification_inherited": False}
    with (output / "artifact-manifest.json").open("xb") as stream:
        stream.write(dump(manifest))
    print(json.dumps({"output": str(output), "originals": len(entries),
        "manifest_sha256": digest(dump(manifest)), "native_execution": False, "qualification_inherited": False}))

if __name__ == "__main__":
    main()
