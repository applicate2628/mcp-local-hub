"""Exact two-file metadata only; never print raw audit records or change files."""
import argparse
import datetime
import hashlib
import json
import os
import pathlib
import stat

LIMIT = 64 * 1024 * 1024
ROTATE_AT = 10 * 1024 * 1024
NAMES = ("hub-mcp.log", "hub-mcp.log.1")


def observe(path):
    out = {"path": str(path)}
    try:
        before = path.lstat()
        out.update(bytes=before.st_size, mtime_ns=before.st_mtime_ns)
        if not stat.S_ISREG(before.st_mode) or getattr(before, "st_file_attributes", 0) & stat.FILE_ATTRIBUTE_REPARSE_POINT:
            return dict(out, status="UNKNOWN_NONORDINARY_LEAF")
        if before.st_size > LIMIT:
            return dict(out, status="METADATA_ONLY_OVER_64_MIB")
        h = hashlib.sha256()
        count = 0
        with path.open("rb") as stream:
            held = os.fstat(stream.fileno())
            if not os.path.samestat(before, held):
                return dict(out, status="CHANGED_DURING_OPEN")
            remaining = before.st_size + 1
            while remaining:
                chunk = stream.read(min(1024 * 1024, remaining))
                if not chunk:
                    break
                h.update(chunk)
                count += len(chunk)
                remaining -= len(chunk)
            held_after = os.fstat(stream.fileno())
        after = path.lstat()
        if (count != before.st_size or not os.path.samestat(before, after)
                or held_after.st_size != before.st_size or after.st_size != before.st_size
                or before.st_mtime_ns != after.st_mtime_ns):
            return dict(out, status="CHANGED_DURING_OBSERVATION")
        return dict(out, status="STABLE_METADATA_OBSERVATION", sha256=h.hexdigest())
    except FileNotFoundError:
        # A disappearance after an earlier successful lstat is a change.
        return dict(out, status="CHANGED_DURING_OBSERVATION" if "bytes" in out else "ABSENT_AT_OBSERVATION")
    except OSError as exc:
        return dict(out, status="UNKNOWN", error_type=type(exc).__name__, errno=exc.errno, winerror=getattr(exc, "winerror", None))


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--state-dir", required=True)
    parser.add_argument("--phase", choices=("before", "after"), required=True)
    args = parser.parse_args()
    root = pathlib.Path(args.state_dir)
    if os.name != "nt" or not root.is_absolute() or root.name != "mcp-local-hub":
        parser.error("exact root-bound native Windows state directory is required")
    started = datetime.datetime.now(datetime.timezone.utc).isoformat()
    rows = [observe(root / name) for name in NAMES]
    print(json.dumps({
        "schema": "a-installed-audit-log-metadata-v1", "phase": args.phase,
        "started_utc": started, "finished_utc": datetime.datetime.now(datetime.timezone.utc).isoformat(),
        "files": rows, "current_log_at_rotation_threshold": rows[0].get("bytes", 0) >= ROTATE_AT,
        "mutation": False, "raw_log_content_emitted": False,
        "scope": "Two exact paths only. Metadata changes are not attributed exclusively to the observer."
    }, ensure_ascii=False, separators=(",", ":")))


if __name__ == "__main__":
    main()
