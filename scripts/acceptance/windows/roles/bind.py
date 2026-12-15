"""Render the four native test controllers for a single Windows checkout.

The caller owns staging, command execution and receipt collection. Nothing is
written or started here. Paths in the result are relative to source/.scratch.
"""
from __future__ import annotations

import json
import os
from pathlib import Path
import re
import stat

HERE = Path(__file__).absolute().parent
ROLE_FILES = {
    "job": ("main_windows.go", "owner_windows.go"),
    "contained": ("main_windows.go",),
    "namespace": ("main_windows.go", "prebuilt_windows.go"),
    "cli": ("main_windows.go", "main_windows_test.go"),
}
BINARIES = {
    "validator": "windows-product-validate.exe",
    "test2json": "test2json.exe",
    "job": "test-job-entry.exe",
    "contained": "literal-contained.exe",
    "namespace": "test-recovery-namespace.exe",
    "cli": "literal-foreground-cli.exe",
}
OWNER = Path("tools/test-job-entry/owner_windows.go")


def role_targets() -> dict[str, str]:
    return {
        "validator": "./tools/windows-product-validate",
        "test2json": "cmd/test2json",
        **{role: f"./.scratch/qualified-final-{role}" for role in ROLE_FILES},
    }


def _check_path(path: Path, *, file: bool = False, future: bool = False) -> None:
    # A missing tail is allowed only for future run scopes. Never follow
    # a junction, including in the existing prefix of a planned directory.
    if (not path.is_absolute() or not re.fullmatch("[A-Za-z]:", path.drive)
            or path == Path(path.anchor) or ".." in path.parts or os.path.isreserved(path)):
        raise ValueError(f"expected an absolute ordinary local path below a drive root: {path}")
    for member in (*reversed(path.parents), path):
        try:
            info = member.lstat()
        except FileNotFoundError:
            if future:
                return
            raise
        regular = stat.S_ISREG if file and member == path else stat.S_ISDIR
        if not regular(info.st_mode) or info.st_file_attributes & stat.FILE_ATTRIBUTE_REPARSE_POINT:
            raise ValueError(f"unexpected file type or reparse point: {member}")


def _read(path: Path) -> bytes:
    _check_path(path, file=True)
    return path.read_bytes()


def _bound_roots(source: Path, workspace: Path, runs: Path, gotmpdir: Path) -> bytes:
    _check_path(source)
    for location in (workspace, runs, gotmpdir):
        _check_path(location, future=True)
    if runs == workspace or not runs.is_relative_to(workspace):
        raise ValueError("runs must be a strict descendant of the declared workspace")
    roots = {"SOURCE": source, "RUNS": runs, "GOTMPDIR": gotmpdir}
    for name, path in roots.items():
        if any(path.is_relative_to(other) for key, other in roots.items() if key != name):
            raise ValueError("source, runs and GOTMPDIR must have disjoint scopes")
    template = _read(HERE / "roots.go.in").decode("utf-8")
    pattern = re.compile(r'"@@([A-Z]+)@@"')
    if sorted(pattern.findall(template)) != sorted(roots):
        raise ValueError("wrong Windows helper root placeholders")
    # JSON escapes quotes and backslashes for a quoted Go string. One pass
    # ensures a marker in a supplied path cannot be interpreted as code.
    return pattern.sub(lambda match: json.dumps(str(roots[match[1]]), ensure_ascii=False),
                       template).encode("utf-8")


def render_roles(source: Path, workspace: Path, runs: Path, gotmpdir: Path) -> dict[str, bytes]:
    roots = _bound_roots(source, workspace, runs, gotmpdir)
    incoming = _read(HERE / "incoming.go.in")
    refusal = _read(HERE / "refusal.go.in")
    rendered = {}
    for role, leaves in ROLE_FILES.items():
        for leaf in leaves:
            if role == "job" and leaf == OWNER.name:
                data = _read(source / OWNER)
            else:
                data = _read(HERE / role / (leaf + ".in"))
                if leaf == "main_windows.go":
                    data += b"\n" + roots
                    if role in ("contained", "cli"):
                        data += b"\n" + incoming
                    if role in ("contained", "job"):
                        data += b"\n" + refusal
            rendered[f"qualified-final-{role}/{leaf}"] = data
    return rendered


def build_commands(go: Path, source: Path, output: Path) -> list[dict]:
    """Return the exact six build argument vectors for the reviewed producer."""
    _check_path(go, file=True)
    _check_path(source)
    _check_path(output, future=True)
    commands = []
    for role, target in role_targets().items():
        flags = "-ldflags=-H=windowsgui" if role == "namespace" else "-ldflags="
        argv = [str(go), "build", "-p=1", "-mod=readonly", "-trimpath=false", flags,
                "-o", str(output / BINARIES[role]), target]
        commands.append({"name": f"build-{role}", "argv": argv, "cwd": str(source)})
    return commands
