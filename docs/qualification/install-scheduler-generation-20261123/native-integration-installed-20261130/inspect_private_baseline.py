"""Read an already closed private baseline; print hashes and selected policy only.

No Product, Scheduler, process or registry calls. The original conservative
policy parser is reused unchanged; this does not replace production admission.
"""
import argparse
import hashlib
import importlib.util
import json
from pathlib import Path
import re


CODEC_SHA256 = "4b76aa1665757db9742febbaba267cf8faae1a28bcd816c62d5fad196617372d"
BINARY_ROLES = {"canonical-entry", "product-image"}
COPY_ROLES = {"gui-preferences", "supervisor-intent", "strict-mode-breadcrumb", "product-identity"} | BINARY_ROLES
TASK_ROLES = {"autostart", "liveness", "legacy-watchdog", "hub-weekly-refresh", "workspace-weekly-refresh"}


def sha(raw):
    return hashlib.sha256(raw).hexdigest()


def load_unique(raw):
    def pairs(items):
        result = {}
        for key, value in items:
            if key in result:
                raise ValueError("duplicate JSON key")
            result[key] = value
        return result
    return json.loads(raw.decode("utf-8-sig"), object_pairs_hook=pairs)


def other_flat_settings_hash(raw, codec):
    # Caller already passed the unchanged conservative flat-policy parser.
    # Reuse its scalar rules to hash opaque values without printing them.
    values = {}
    for line in raw.decode("utf-8-sig").splitlines():
        if not line.strip() or line.lstrip().startswith("#") or line == "---":
            continue
        match = re.fullmatch(r'([A-Za-z0-9_.-]+|"[^"\r\n]+"|\x27[^\x27\r\n]+\x27)\s*:\s*(.*)', line)
        if match is None:
            raise ValueError("flat settings shape changed")
        key, value = codec.scalar(match[1]), codec.scalar(match[2])
        if key != "gui.autorun_enabled":
            values[key] = value
    return sha(json.dumps(values, ensure_ascii=False, sort_keys=True, separators=(",", ":")).encode("utf-8"))


def inspect(root):
    codec_path = Path(__file__).with_name("read_saved_policy.py")
    if sha(codec_path.read_bytes()) != CODEC_SHA256:
        raise ValueError("original policy parser pin mismatch")
    spec = importlib.util.spec_from_file_location("accepted_policy_codec", codec_path)
    codec = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(codec)
    manifest_raw = (root / "baseline-manifest.json").read_bytes()
    manifest = load_unique(manifest_raw)
    if manifest.get("schema") != "a-installed-baseline-private-backup-v1":
        raise ValueError("unexpected baseline schema")
    task_rows = manifest["tasks_before"]
    if len(task_rows) != 5 or {row["role"] for row in task_rows} != TASK_ROLES:
        raise ValueError("unexpected task copy rows")
    task_pins = {}
    for row in task_rows:
        role = row["role"]
        xml_path = root / (role + ".task.xml")
        sddl_path = root / (role + ".task.sddl.txt")
        if row["observation"] == "absent":
            if xml_path.exists() or sddl_path.exists():
                raise ValueError("unexpected task copy for observed absence")
            task_pins[role] = {"observation": "absent"}
            continue
        if row["observation"] != "present":
            raise ValueError("task backup observation unresolved")
        raw = xml_path.read_bytes()
        if len(raw) != row["xml_bytes"] or sha(raw) != row["xml_sha256"] or not raw.startswith(b"\xff\xfe"):
            raise ValueError("private task XML does not match observed encoding/identity")
        if sha(sddl_path.read_bytes()) != row["sddl_sha256"]:
            raise ValueError("private task descriptor differs")
        task_pins[role] = {"observation": "present", "xml_bytes": len(raw), "xml_sha256": sha(raw), "sddl_sha256": row["sddl_sha256"]}
    directory_rows = manifest["directory_acls_before"]
    if len(directory_rows) != 2 or {row["role"] for row in directory_rows} != {"state-root", "settings-parent"}:
        raise ValueError("unexpected directory ACL rows")
    for row in directory_rows:
        path = root / (row["role"] + ".directory.sddl.txt")
        if row["observation"] == "absent":
            if path.exists():
                raise ValueError("unexpected absent-directory ACL copy")
        elif row["observation"] != "present" or sha(path.read_bytes()) != row["sha256"]:
            raise ValueError("directory ACL copy differs")
    rows = manifest["files_before"]
    if len(rows) != 8 or len({row["role"] for row in rows}) != 8:
        raise ValueError("unexpected or duplicate exact-file rows")
    selected = {row["role"]: row for row in rows if row["role"] in COPY_ROLES}
    if set(selected) != COPY_ROLES:
        raise ValueError("missing configuration/identity rows")
    originals = {}
    pins = {}
    for role, row in selected.items():
        path = root / (role + ".original.bin")
        sddl_path = root / (role + ".file.sddl.txt")
        if row["observation"] == "absent":
            if path.exists() or sddl_path.exists():
                raise ValueError("unexpected copy for absent file")
            pins[role] = {"observation": "absent"}
            continue
        if row["observation"] != "present" or not row.get("private_copy"):
            raise ValueError("configuration backup unavailable")
        size = path.stat().st_size
        with path.open("rb") as stream:
            digest = hashlib.file_digest(stream, "sha256").hexdigest()
        if size != row["bytes"] or digest != row["sha256"]:
            raise ValueError("private original bytes do not match manifest")
        if sha(sddl_path.read_bytes()) != row["sddl_sha256"]:
            raise ValueError("private file security descriptor differs")
        if role not in BINARY_ROLES:
            originals[role] = path.read_bytes()
            if sha(originals[role]) != digest:
                raise ValueError("private configuration changed during inspection")
        pins[role] = {"observation": "present", "bytes": size, "sha256": digest}
    fields = {}
    for role, parser in (("gui-preferences", codec.flat_policy_metadata), ("supervisor-intent", codec.intent_metadata)):
        if role not in originals:
            fields[role] = {"observation": "absent"}
            continue
        try:
            fields[role] = parser(originals[role])
            if role == "gui-preferences":
                fields[role]["other_flat_map_value_sha256"] = other_flat_settings_hash(originals[role], codec)
                fields[role]["hash_excluded_keys"] = ["gui.autorun_enabled"]
        except (ValueError, UnicodeError, TypeError, RecursionError):
            fields[role] = {"observation": "unknown: unsupported document; no contents printed"}
    if "supervisor-intent" in originals:
        intent = load_unique(originals["supervisor-intent"])
        if isinstance(intent, dict):
            # Compare the rest of the parsed JSON across strict/owner changes.
            # This is a JSON-value oracle, not raw-byte or production-schema proof.
            excluded = {"strict_mode", "owner_mode", "updated_at", "intent_generation"}
            remaining = {k: v for k, v in intent.items() if k not in excluded}
            fields["supervisor-intent"]["other_top_level_json_value_sha256"] = sha(json.dumps(remaining, ensure_ascii=False, sort_keys=True, separators=(",", ":")).encode("utf-8"))
            fields["supervisor-intent"]["hash_excluded_keys"] = sorted(excluded)
    identity = {"observation": "absent"}
    if "product-identity" in originals:
        data = load_unique(originals["product-identity"])
        identity = {"observation": "present-metadata-only", "file_sha256": pins["product-identity"]["sha256"]}
        if isinstance(data, dict):
            for key, length in (("commit", 40), ("sha256", 64), ("launcher_sha256", 64), ("runtime_payload_sha256", 64), ("source_epoch", 64)):
                value = data.get(key)
                identity[key] = value if isinstance(value, str) and re.fullmatch("[0-9a-f]{" + str(length) + "}", value) else None
            value = data.get("schema")
            identity["schema"] = value if value in ("windows-product-identity-v1", "windows-product-identity-v2") else None
        identity["admission"] = "Not PE/build/registry admission; this file is only observed metadata."
        identity["entry_set_coverage"] = "The fixed entry/Product/identity trio is copied; identity-v2 requires the original owner to bind and preserve its additional runtime payload before mutation."
    return {
        "schema": "a-installed-private-baseline-policy-summary-v1",
        "status": "PRIVATE_COPY_BYTES_VERIFIED_SELECTED_FIELDS_ONLY",
        "baseline_status": manifest["status"],
        "baseline_manifest_bytes": len(manifest_raw),
        "baseline_manifest_sha256": sha(manifest_raw),
        "copies": pins,
        "task_copies": task_pins,
        "policy": fields,
        "product_identity": identity,
        "limits": "No secret/raw values printed. YAML parsing remains conservative, no live owner or installed source identity is inferred. Native command/controller/reader closure is established by the external owner."
    }


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--baseline-root", required=True, type=Path)
    args = parser.parse_args()
    print(json.dumps(inspect(args.baseline_root), ensure_ascii=False, separators=(",", ":")))


if __name__ == "__main__":
    main()
