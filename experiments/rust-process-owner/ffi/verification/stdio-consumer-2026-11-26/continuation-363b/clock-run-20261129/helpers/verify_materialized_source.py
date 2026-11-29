"""Verify exact materialized Source3ebe without executing Git or Source code."""
import argparse
import hashlib
import json
import os
import stat
from pathlib import Path

COMMIT = "3ebe335a2f666a5279d7fafc31a6f4dc3feedff4"
TREE = "67c13b8fc1317b4fd60e3135a3eb8a376fe01817"
INVENTORY_BLOB = "91f7b3fa3488fffbac58283bd9b750a3bdf641d0"
INVENTORY_SHA = "706c4f284ff9ec4aefd8c61ee18809a6e5424d350206d1403b96006468b78c00"
OVERLAY_PATH = "internal/daemon/zz_rust_adoption_stdio_consumer_windows_test.go"


def require(condition, message):
    if not condition:
        raise ValueError(message)


def object_hash(kind, raw):
    prefix = kind.encode("ascii") + b" " + str(len(raw)).encode("ascii") + b"\0"
    return hashlib.sha1(prefix + raw).hexdigest()


def ordinary(path, directory=False):
    info = path.lstat()
    require(not stat.S_ISLNK(info.st_mode) and not getattr(info, "st_file_attributes", 0) & 0x400,
            "symlink/reparse point: " + str(path))
    require(stat.S_ISDIR(info.st_mode) if directory else stat.S_ISREG(info.st_mode),
            "unexpected file kind: " + str(path))


def raise_walk_error(error):
    raise error


def verify(inventory, source, overlay_sha=None):
    require(inventory.is_absolute() and source.is_absolute(), "absolute paths required")
    for parent in reversed(source.parents):
        ordinary(parent, directory=True)
    ordinary(source, directory=True)
    require(not os.path.lexists(source / ".git"), "materialized source must not contain Git administration")
    ordinary(inventory)
    raw_inventory = inventory.read_bytes()
    require(len(raw_inventory) == 652739 and hashlib.sha256(raw_inventory).hexdigest() == INVENTORY_SHA
            and object_hash("blob", raw_inventory) == INVENTORY_BLOB, "published inventory differs")
    rows = json.loads(raw_inventory)
    require(len(rows) == 3508 and sum(r["bytes"] for r in rows) == 57144526, "source inventory census differs")
    expected = {}
    for row in rows:
        name = row["path"]
        parts = name.split("/")
        require(name and not name.startswith("/") and "\\" not in name and ":" not in name
                and all(part not in ("", ".", "..") for part in parts), "unsafe source path")
        require(row["mode"] == "100644" and row["type"] == "blob" and name not in expected,
                "unsupported/duplicate inventory entry")
        expected[name] = row
    # The published verify_capsule.py owns capsule metadata and inventory-to-tree
    # reconstruction. Here every actual file is checked against that exact pinned
    # inventory; this is the additional materialization check it does not perform.
    require(OVERLAY_PATH not in expected, "overlay unexpectedly belongs to production Source")
    if overlay_sha is not None:
        require(len(overlay_sha) == 64 and set(overlay_sha) <= set("0123456789abcdef"), "bad overlay SHA")
    expected_names = set(expected)
    if overlay_sha is not None:
        expected_names.add(OVERLAY_PATH)
    actual_names = set()
    for directory, dirs, files in os.walk(source, followlinks=False, onerror=raise_walk_error):
        directory = Path(directory)
        ordinary(directory, directory=True)
        for name in dirs:
            ordinary(directory / name, directory=True)
        for name in files:
            path = directory / name
            ordinary(path)
            relative = path.relative_to(source).as_posix()
            require(relative in expected_names, "unexpected materialized file: " + relative)
            actual_names.add(relative)
    require(actual_names == expected_names, "materialized file census differs")
    digest = hashlib.sha256()
    total = 0
    for name in sorted(expected):
        row = expected[name]
        raw = (source / name).read_bytes()
        require(len(raw) == row["bytes"] and object_hash("blob", raw) == row["blob"],
                "materialized source bytes differ: " + name)
        total += len(raw)
        digest.update(name.encode("utf-8") + b"\0" + hashlib.sha256(raw).digest())
    overlay = None
    if overlay_sha is not None:
        raw = (source / OVERLAY_PATH).read_bytes()
        require(len(raw) == 20103 and hashlib.sha256(raw).hexdigest() == overlay_sha, "overlay bytes differ")
        overlay = {"path": OVERLAY_PATH, "bytes": len(raw), "sha256": overlay_sha,
                   "git_blob_sha1": object_hash("blob", raw)}
    return {"schema": "c-clock-reconstructed-source-verification-v1", "status": "PASS",
            "source_commit": COMMIT, "source_tree": TREE, "production_files": len(rows),
            "production_bytes": total, "source_sha256_census_digest": digest.hexdigest(),
            "source_tree_basis": "every materialized blob matches the exact published target inventory",
            "overlay": overlay, "materialized_files": len(actual_names),
            "source_has_git_admin": False, "source_code_executed": False,
            "build_performed": False, "runtime_qualification_performed": False}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--inventory", type=Path, required=True)
    parser.add_argument("--source", type=Path, required=True)
    parser.add_argument("--overlay-sha256")
    args = parser.parse_args()
    print(json.dumps(verify(args.inventory, args.source, args.overlay_sha256), sort_keys=True))


if __name__ == "__main__":
    main()
