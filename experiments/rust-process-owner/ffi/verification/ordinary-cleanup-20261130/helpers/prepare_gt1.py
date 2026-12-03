"""Prepare one existing-outcome negative control and a three-line GT1 fix."""
import hashlib, json, os, shutil, stat, sys
from pathlib import Path

source = Path(sys.argv[1])
root = Path(sys.argv[2])
fixture = Path(sys.argv[3])
if os.path.lexists(root):
    raise RuntimeError("GT1 native preparation root already exists")
for parent in root.parents:
    st = parent.lstat()
    if not stat.S_ISDIR(st.st_mode) or getattr(st, "st_file_attributes", 0) & 1024:
        raise RuntimeError("GT1 preparation needs ordinary directory ancestors")
relative = Path("experiments/rust-process-owner/ffi/go/bridge_windows_test.go")
target = source / relative
before = target.read_bytes()
normalized = before.replace(b"\r\n", b"\n")
if hashlib.sha256(normalized).hexdigest() != "6dff0a3d8d8bbdd8e7e61e827347dc9ffbcb256c15aa4c6ddf32761532c59bef":
    raise RuntimeError("GT1 source preimage changed")
anchor = b"\t\tif e := o.Release(); e != nil {\n"
if normalized.count(anchor) != 1:
    raise RuntimeError("GT1 own release anchor not unique")
insert = b'\t\tif out.State == cleanupFailed {\n\t\t\tt.Errorf("own fixture native cleanup failed: %+v", out)\n\t\t}\n'
after = normalized.replace(anchor, insert + anchor)
root.mkdir()
for name in ("artifacts", "cargo-home", "target-normal", "target-control", "go-build", "go-mod"):
    (root / name).mkdir()
native = source / "experiments/rust-process-owner"
selected = [Path("Cargo.toml"), Path("Cargo.lock"), Path("ffi/Cargo.toml"), Path("ffi/Cargo.lock")]
selected += sorted(p.relative_to(native) for p in (native / "src").rglob("*") if p.is_file())
selected += sorted(p.relative_to(native) for p in (native / "ffi/src").rglob("*") if p.is_file())
manifest = {"schema": "gt1-existing-fixture-preparation-v1", "source_head": "6fa3793cb38dcf76c5691fdde7c84bda385809e2", "files": []}
for rel in selected:
    data = (native / rel).read_bytes()
    row = {"path": rel.as_posix(), "bytes": len(data), "sha256": hashlib.sha256(data).hexdigest()}
    manifest["files"].append(row)
    for name in ("normal", "control"):
        dst = root / name / rel
        dst.parent.mkdir(parents=True, exist_ok=True)
        dst.write_bytes(data)
        if dst.read_bytes() != data:
            raise RuntimeError("GT1 copied native source differs")
lib = root / "control/ffi/src/lib.rs"
data = lib.read_bytes().replace(b"\r\n", b"\n")
start = b"    snapshot(owner, out);\n    status\n}"
replacement = b"    snapshot(owner, out);\n    if out.state == COMPLETE || out.state == CLEANUP_FAILED { out.state = CLEANUP_FAILED; out.cleanup_mask = 1; out.cleanup_codes = [5,0,0]; return status; }\n    status\n}"
if data.count(start) != 1:
    raise RuntimeError("Existing outcome-fixture return anchor changed")
modified = data.replace(start, replacement)
lib.write_bytes(modified)
manifest["control_mutation"] = {"path": "ffi/src/lib.rs", "before_sha256": hashlib.sha256(data).hexdigest(), "after_sha256": hashlib.sha256(modified).hexdigest(), "before": start.decode(), "after": replacement.decode(), "native_failure_induced": False}
(root / "artifacts/bridge_windows_test.preimage.go").write_bytes(normalized)
test_bytes = fixture.read_bytes()
(root / "artifacts/ordinary_cleanup_oracle_windows_test.go").write_bytes(test_bytes)
test_target = source / "experiments/rust-process-owner/ffi/go/zz_ordinary_cleanup_oracle_windows_test.go"
bindings = {str(test_target): str(root / "artifacts/ordinary_cleanup_oracle_windows_test.go")}
(root / "artifacts/patched-overlay.json").write_text(json.dumps({"Replace": bindings}, indent=2) + "\n", encoding="utf-8")
(root / "artifacts/baseline-overlay.json").write_text(json.dumps({"Replace": {**bindings, str(target): str(root / "artifacts/bridge_windows_test.preimage.go")}}, indent=2) + "\n", encoding="utf-8")
target.write_bytes(after)
if target.read_bytes() != after:
    raise RuntimeError("GT1 postimage readback failed")
manifest["gt1"] = {"path": relative.as_posix(), "preimage_bytes": len(normalized), "preimage_sha256": hashlib.sha256(normalized).hexdigest(), "postimage_bytes": len(after), "postimage_sha256": hashlib.sha256(after).hexdigest()}
manifest["oracle"] = {"bytes": len(test_bytes), "sha256": hashlib.sha256(test_bytes).hexdigest(), "file": "artifacts/ordinary_cleanup_oracle_windows_test.go"}
for row in manifest["files"]:
    if hashlib.sha256((native / row["path"]).read_bytes()).hexdigest() != row["sha256"]:
        raise RuntimeError("Isolated native source changed during preparation")
(root / "preparation.json").write_text(json.dumps(manifest, indent=2) + "\n", encoding="utf-8")
print(json.dumps({"status": "GT1_SOURCE_AND_EXISTING_CONTROL_PREPARED", "native_files": len(selected), "gt1": manifest["gt1"], "oracle": manifest["oracle"], "build_performed": False}))
