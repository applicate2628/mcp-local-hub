"""Compare a clean component checkout, Git tree, prepared export and official publisher snapshot."""
import sys
sys.dont_write_bytecode = True
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import stat
import subprocess

import argparse
import re
import runpy

check_path = runpy.run_path(str(Path(__file__).parent / "roles/bind.py"))["_check_path"]


def need(ok, message):
    if not ok:
        raise RuntimeError(message)


def sha(raw):
    return hashlib.sha256(raw).hexdigest()


def read_pin(path, digest):
    raw = path.read_bytes()
    need(sha(raw) == digest, "input changed: " + str(path))
    return raw


def ordinary(path):
    for parent in (*reversed(path.parents), path):
        info = parent.lstat()
        need(not stat.S_ISLNK(info.st_mode) and not info.st_file_attributes & 0x400,
             "linked source input: " + str(parent))
    need(path.is_file(), "source is not an ordinary file")


def save(directory, name, value, existing=False):
    path = directory / name
    raw = (json.dumps(value, sort_keys=True, indent=2) + "\n").encode()
    if existing:
        ordinary(path)
        need(path.read_bytes() == raw, "original map changed: " + str(path))
        return {"path": str(path), "sha256": sha(raw), "bytes": len(raw)}
    with path.open("xb") as stream:
        stream.write(raw)
        stream.flush()
        os.fsync(stream.fileno())
    need(path.read_bytes() == raw, "DATA readback mismatch")
    return {"path": str(path), "sha256": sha(raw), "bytes": len(raw)}


def pair(row):
    return {key: row[key] for key in ("path", "sha256")}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("source", "export", "publisher", "git", "output"):
        parser.add_argument("--" + name, required=True, type=Path)
    for name in ("commit", "tree", "publisher-sha256", "git-sha256"):
        parser.add_argument("--" + name, required=True)
    parser.add_argument("--reviewed-freeze-sha256")
    args = parser.parse_args()
    need(os.name == "nt" and sys.flags.isolated and sys.flags.no_site, "isolated Windows Python required")
    SOURCE, DATA, GIT = args.source, args.output, args.git
    HEAD, TREE = args.commit, args.tree
    need(all(re.fullmatch("[0-9a-f]{40}", value) for value in (HEAD, TREE)), "expected commit and tree IDs")
    check_path(SOURCE)
    check_path(args.export)
    check_path(GIT, file=True)
    check_path(args.publisher, file=True)
    check_path(DATA.parent)
    review = args.reviewed_freeze_sha256 is not None
    check_path(DATA, future=not review)
    for base in (SOURCE, args.export):
        need(not DATA.is_relative_to(base) and not args.publisher.is_relative_to(base),
             "write and publisher scopes must be outside checkout and export")
    need(not SOURCE.is_relative_to(args.export) and not args.export.is_relative_to(SOURCE),
         "use a separate official prepared export")
    read_pin(GIT, args.git_sha256)
    publisher = json.loads(read_pin(args.publisher, args.publisher_sha256))
    need(publisher.get("schema") == "reused-graphify-source-snapshot-v1" and publisher["files"],
         "expected the official publisher snapshot")
    source = {"head": HEAD, "files": {name: row["sha256"] for name, row in publisher["files"].items()}}
    COUNT = len(source["files"])
    need(publisher == {"schema": "reused-graphify-source-snapshot-v1",
         "files": {name: {"sha256": digest} for name, digest in source["files"].items()}},
         "publisher/runtime maps differ")
    if not review:
        DATA.mkdir()
    env = {k: v for k, v in os.environ.items() if not k.upper().startswith("GIT_")}
    env.update(GIT_OPTIONAL_LOCKS="0", GIT_NO_LAZY_FETCH="1", GIT_NO_REPLACE_OBJECTS="1",
               GIT_CONFIG_GLOBAL="NUL", GIT_CONFIG_SYSTEM="NUL", GIT_CONFIG_NOSYSTEM="1",
               GIT_TERMINAL_PROMPT="0", TEMP=str(DATA), TMP=str(DATA))

    def git(*args):
        result = subprocess.run([str(GIT), "-c", "core.longpaths=true", "-C", str(SOURCE), *args],
                                env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                check=False, timeout=60)
        need(result.returncode == 0 and not result.stderr,
             "read-only Git observation failed: " + repr(args))
        return result.stdout

    need(git("rev-parse", "HEAD").decode().strip() == HEAD
         and git("rev-parse", "HEAD^{tree}").decode().strip() == TREE
         and git("status", "--porcelain=v1", "--untracked-files=all") == b"", "current source is not clean and exact")
    tree_rows = {}
    for row in git("ls-tree", "-r", "-z", "--full-tree", "HEAD").split(b"\0"):
        if not row:
            continue
        header, raw_name = row.split(b"\t", 1)
        mode, kind, blob = header.decode("ascii").split()
        name = raw_name.decode("utf-8")
        relative = PurePosixPath(name)
        need(mode in ("100644", "100755") and kind == "blob" and name not in tree_rows
             and relative.as_posix() == name and not relative.is_absolute()
             and not any(p in (".", "..") for p in relative.parts)
             and not any(c in name for c in "\\:\0"), "unexpected Git tree row")
        tree_rows[name] = (mode, blob)
    need(set(tree_rows) == set(source["files"]), "Git/runtime snapshot inventory differs")
    rows = {}
    for name, (mode, blob) in sorted(tree_rows.items()):
        path = SOURCE / name
        ordinary(path)
        raw = path.read_bytes()
        exported = args.export / name
        ordinary(exported)
        need(exported.read_bytes() == raw, "exported bytes differ: " + name)
        digest = sha(raw)
        actual_blob = hashlib.sha1(b"blob " + str(len(raw)).encode("ascii") + b"\0" + raw).hexdigest()
        need(digest == source["files"][name] and actual_blob == blob, "source byte/blob changed: " + name)
        rows[name] = {"mode": mode, "blob_sha1": blob, "bytes": len(raw), "sha256": digest}
    need(git("rev-parse", "HEAD").decode().strip() == HEAD
         and git("rev-parse", "HEAD^{tree}").decode().strip() == TREE
         and git("status", "--porcelain=v1", "--untracked-files=all") == b"", "source drift during DATA observation")
    common = {"source_root": str(SOURCE), "commit": HEAD, "tree": TREE, "tracked_files": COUNT}
    smap = save(DATA, "source-map.json", dict(schema="source-input-sha256-v1", **common, files=source["files"]), review)
    gmap = save(DATA, "source-git-map.json", dict(schema="source-git-blob-sha256-map-v1", **common, files=rows), review)
    freeze = {"schema": "root-committed-source-freeze-v1", "status": "PENDING_ROOT_REVIEW",
              "source": HEAD, "tree": TREE, "source_root": str(SOURCE), "tracked_files": COUNT,
              "source_map_sha256": smap["sha256"], "git_map_sha256": gmap["sha256"],
              "publisher_snapshot": {"path": str(args.publisher), "sha256": args.publisher_sha256},
              "verification": "Exact Git tree, checkout, export and publisher file map. No native acceptance credit."}
    candidate = save(DATA, "root-source-freeze.candidate.json", freeze, review)
    result = {"source_map": pair(smap), "source_git_map": pair(gmap), "candidate": pair(candidate)}
    if review:
        need(args.reviewed_freeze_sha256 == candidate["sha256"], "reviewed source candidate differs")
        freeze.update(status="PASS", reviewed_candidate_sha256=candidate["sha256"])
        result["source_context"] = pair(save(DATA, "root-source-freeze.json", freeze))
    print(json.dumps(result, indent=2))


if __name__ == "__main__":
    main()
