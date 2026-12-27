"""One synchronous, source-declaration-only HFSS query on a disposable project copy.

The supplied mesh is an independent byte witness, never an AEDT input or a
claimed saved-run association. The contained AEDT child owner decides process
settlement; this module alone owns the copy, private wire, and public result.
"""

from __future__ import annotations

import ctypes
import hashlib
import json
import math
import os
import re
import tempfile
import threading
import time
from pathlib import Path

from .aedt_query_process_windows import (
    QueryProcessFailure,
    WorkspaceBoundaryFailure,
    run_aedt_query_script,
)
from .hfss_saved_source_getters import materialize_getter_entrypoint
from .windows_path_identity import PathIdentityFailure, WindowsPathPlatform, snapshot_source_file
from .windows_private_directory import (
    OwnedPrivateDirectory,
    PrivateDirectoryFailure,
    create_private_directory,
)

_SCHEMA = "mcphub.hfss.saved_source.v1"
_RELEASE = "2021 R2"
_PRODUCT_VERSION = "2021.2.0"
_MAX_SOURCE_BYTES = 256 * 1024 * 1024
_MAX_RESULT_BYTES = 1_048_576
_MAX_REQUEST_BYTES = 16_384
_MAX_GETTER_DEPTH = 24
_SHA256 = re.compile(r"[0-9a-fA-F]{64}\Z")
# Division operators alone are valid AEDT expressions. Refuse file-bearing
# syntax, including embedded filesystem and URI references, without editing
# the vendor expression or showing it to the transport caller.
_FILE_REFERENCE = re.compile(
    r"""\\|\b(?:[a-z]:/|file:|[a-z][a-z0-9+.-]*://)"""
    # A drive-relative Windows path has no separator after the drive.
    r"""|\b(?a:[a-z]):(?=[^\s<>:"/\\|?*'=])"""
    r"""|(?:^|['"=(,;\[])\s*(?:\.\.?/|/)(?=\S)"""
    r"""|\b[\w.+-]+(?:/[\w.+-]+)+\.[a-z][a-z0-9]*\b"""
    r"""|\b(?:file(?:name|path)?|directory|folder)\s*:=""",
    re.IGNORECASE,
)
_FILE_PROPERTY_NAMES = {
    "file", "filename", "filepath", "datafile", "sourcefile", "directory", "folder", "path",
}
_ONE_QUERY = threading.Lock()
_UNRESOLVED = {
    "mesh_body_roles": "no_authoritative_body_binding",
    "surface_group_effective_laws": "no_surface_effective_oracle",
    "evaluated_material_inputs": "no_verified_material_evaluator",
    "terminal_actual_references": "no_resolved_reference_getter",
    "saved_run_mesh_association": "no_verified_saved_run_binding",
}
_GETTER_FAILURES = {
    "identity_mismatch": "hfss_query.identity_mismatch",
    "getter_resolution_failed": "hfss_query.getter_resolution_failed",
    "getter_failed": "hfss_query.getter_failed",
    "response_limit": "hfss_query.response_limit",
}
_SENTINEL = r"""# -*- coding: utf-8 -*-
import json
import os
import sys

result_path = os.environ.get("MCPHUB_HFSS_RESULT")
if not result_path or globals().get("oDesktop") is None:
    raise SystemExit(1)
payload = {"schema": "mcphub.hfss.sentinel.v1",
           "version": str(oDesktop.GetVersion()), "python": str(sys.version)}
encoded = json.dumps(payload, ensure_ascii=True, sort_keys=True).encode("utf-8")
temporary = result_path + ".tmp"
descriptor = None
committed = False
try:
    descriptor = os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_BINARY, 384)
    stream = os.fdopen(descriptor, "wb")
    descriptor = None
    with stream:
        stream.write(encoded)
        stream.flush()
    os.rename(temporary, result_path)
    committed = True
finally:
    if descriptor is not None:
        os.close(descriptor)
    if not committed and os.path.exists(temporary):
        os.remove(temporary)
"""


class _QueryFailure(Exception):
    def __init__(self, failure_id: str, stage: str, cause: dict[str, str] | None = None) -> None:
        self.failure_id = failure_id
        self.stage = stage
        self.cause = cause


def _rejected(failure_id: str, stage: str, cause: dict[str, str] | None = None) -> dict:
    failure: dict[str, object] = {"id": failure_id, "stage": stage}
    if cause is not None:
        failure["cause"] = cause
    return {"schema": _SCHEMA, "outcome": "rejected", "failure": failure}


def _json_record(raw: bytes, maximum: int) -> dict:
    if not 0 < len(raw) <= maximum:
        raise _QueryFailure("hfss_query.wire_invalid", "getters")

    def unique(pairs):
        value = {}
        for key, item in pairs:
            if key in value:
                raise ValueError("duplicate private wire key")
            value[key] = item
        return value

    def reject_constant(_value):
        raise ValueError("nonfinite private wire value")

    try:
        parsed = json.loads(raw.decode("utf-8"), object_pairs_hook=unique, parse_constant=reject_constant)
    except (UnicodeError, ValueError, RecursionError) as exc:
        raise _QueryFailure("hfss_query.wire_invalid", "getters") from exc
    if type(parsed) is not dict:
        raise _QueryFailure("hfss_query.wire_invalid", "getters")
    return parsed


def _validated_source(raw: str, suffix: str, expected: str) -> tuple[bytes, dict]:
    if type(expected) is not str or _SHA256.fullmatch(expected) is None:
        raise _QueryFailure("hfss_query.invalid_request", "admission")
    if type(raw) is not str or not raw.lower().endswith(suffix):
        raise _QueryFailure("hfss_query.source_invalid", "snapshot")
    try:
        content = snapshot_source_file(raw, maximum=_MAX_SOURCE_BYTES).content
    except PathIdentityFailure as exc:
        failure_id = "hfss_query.source_changed" if exc.reason == "changed" else "hfss_query.source_invalid"
        raise _QueryFailure(failure_id, "snapshot") from exc
    digest = hashlib.sha256(content).hexdigest()
    if digest != expected.lower():
        raise _QueryFailure("hfss_query.hash_mismatch", "snapshot")
    return content, {"sha256": digest, "bytes": len(content)}


def _file_product_version(path: Path) -> str:
    """Read Win32 fixed product version; path names never imply release."""
    from ctypes import wintypes

    version = ctypes.WinDLL("version", use_last_error=True)
    version.GetFileVersionInfoSizeW.argtypes = (wintypes.LPCWSTR, ctypes.POINTER(wintypes.DWORD))
    version.GetFileVersionInfoSizeW.restype = wintypes.DWORD
    size = version.GetFileVersionInfoSizeW(str(path), None)
    if not size:
        raise OSError("AEDT product version metadata unavailable")
    buffer = ctypes.create_string_buffer(size)
    version.GetFileVersionInfoW.argtypes = (wintypes.LPCWSTR, wintypes.DWORD, wintypes.DWORD, wintypes.LPVOID)
    version.GetFileVersionInfoW.restype = wintypes.BOOL
    if not version.GetFileVersionInfoW(str(path), 0, size, buffer):
        raise OSError("AEDT product version metadata unreadable")
    pointer = wintypes.LPVOID()
    length = wintypes.UINT()
    version.VerQueryValueW.argtypes = (
        wintypes.LPCVOID,
        wintypes.LPCWSTR,
        ctypes.POINTER(wintypes.LPVOID),
        ctypes.POINTER(wintypes.UINT),
    )
    version.VerQueryValueW.restype = wintypes.BOOL
    if (
        not version.VerQueryValueW(buffer, "\\", ctypes.byref(pointer), ctypes.byref(length))
        or length.value < 52
    ):
        raise OSError("AEDT fixed product version unavailable")
    fixed = (ctypes.c_uint32 * 13).from_address(pointer.value)
    if fixed[0] != 0xFEEF04BD:
        raise OSError("AEDT fixed product version invalid")
    return f"{fixed[4] >> 16}.{fixed[4] & 0xFFFF}.{fixed[5] >> 16}"


def _executable_identity(path: Path) -> tuple:
    stat = path.stat()
    platform = WindowsPathPlatform()
    evidence = platform.prove_file(path)
    if evidence.reparse or not path.is_file():
        raise OSError("AEDT executable is aliased")
    digest = hashlib.sha256(path.read_bytes()).hexdigest()
    return (evidence.volume_serial, evidence.file_id, stat.st_size, stat.st_mtime_ns, digest)


def _select_aedt() -> tuple[Path, str, tuple]:
    override = os.environ.get("MCPHUB_ANSYSEDT_EXE", "").strip()
    if override:
        candidates = [Path(override)]
    else:
        roots = {Path(os.environ[name]) for name in ("ProgramFiles", "ProgramW6432") if os.environ.get(name)}
        candidates = sorted(
            {
                candidate
                for root in roots
                for pattern in ("ANSYS Inc/v*/AnsysEM/ansysedt.exe", "AnsysEM/AnsysEM*/Win64/ansysedt.exe")
                for candidate in root.glob(pattern)
            }
        )
    matches = []
    for candidate in candidates:
        try:
            resolved = candidate.resolve(strict=True)
            if (
                resolved.name.casefold() != "ansysedt.exe"
                or _file_product_version(resolved) != _PRODUCT_VERSION
            ):
                if override:
                    raise _QueryFailure("hfss_query.executable_version_mismatch", "selection")
                continue
            matches.append((resolved, _PRODUCT_VERSION, _executable_identity(resolved)))
        except _QueryFailure:
            raise
        except (OSError, ValueError) as exc:
            if override:
                raise _QueryFailure("hfss_query.executable_unavailable", "selection") from exc
    if not matches:
        raise _QueryFailure("hfss_query.executable_unavailable", "selection")
    if len(matches) != 1:
        raise _QueryFailure("hfss_query.executable_ambiguous", "selection")
    return matches[0]


def _selected_aedt_unchanged(path: Path, version: str, identity: tuple) -> bool:
    try:
        return _file_product_version(path) == version and _executable_identity(path) == identity
    except (OSError, ValueError):
        return False


def _revalidate_workspace(owner: OwnedPrivateDirectory, stage: str) -> None:
    try:
        owner.revalidate()
    except PrivateDirectoryFailure as exc:
        if exc.reason == "cleanup_failed":
            raise _QueryFailure("hfss_query.settlement_failed", "settlement") from exc
        raise _QueryFailure("hfss_query.workspace_unavailable", stage) from exc
    except (OSError, ValueError) as exc:
        raise _QueryFailure("hfss_query.workspace_unavailable", stage) from exc



def _closed_record(value: object, *fields: str) -> dict:
    if type(value) is not dict or value.keys() != set(fields):
        raise _QueryFailure("hfss_query.wire_invalid", "getters")
    return value


def _array(value: object) -> list:
    if type(value) is not list:
        raise _QueryFailure("hfss_query.wire_invalid", "getters")
    return value


def _safe_vendor_value(value: object, depth: int = 0) -> None:
    # The producer uses the same depth budget. Unschematized maps are never
    # accepted as public vendor values because their keys can disclose data.
    if depth > _MAX_GETTER_DEPTH:
        raise _QueryFailure("hfss_query.wire_invalid", "getters")
    if isinstance(value, str):
        if _FILE_REFERENCE.search(value):
            raise _QueryFailure("hfss_query.file_reference_unavailable", "getters")
        return
    if value is None or type(value) in (bool, int) or (type(value) is float and math.isfinite(value)):
        return
    for item in _array(value):
        _safe_vendor_value(item, depth + 1)


def _declaration_name(value: object) -> str:
    if not isinstance(value, str) or not value:
        raise _QueryFailure("hfss_query.wire_invalid", "getters")
    _safe_vendor_value(value)
    return value


def _observation(value: object, getter: str, *arguments: object) -> dict:
    record = _closed_record(value, "getter", "arguments", "state", "value")
    actual_args = _array(record["arguments"])
    if (
        record["state"] != "observed" or record["getter"] != getter or len(actual_args) != len(arguments)
        or any(type(actual) is not type(expected) or actual != expected
               for actual, expected in zip(actual_args, arguments, strict=True))
    ):
        raise _QueryFailure("hfss_query.wire_invalid", "getters")
    _safe_vendor_value(record["value"])
    return record


def _properties(value: object, prefix: str, tab: str, target: str) -> dict:
    result = _closed_record(value, "inventory", "values")
    inventory = _observation(result["inventory"], f"{prefix}.GetProperties", tab, target)
    names = []
    for item in _array(result["values"]):
        record = _closed_record(item, "name", "readback")
        name = _declaration_name(record["name"])
        names.append(name)
        readback = _observation(record["readback"], f"{prefix}.GetPropertyValue", tab, target, name)
        normalized = re.sub(r"[ _-]", "", name.casefold())
        if normalized in _FILE_PROPERTY_NAMES and readback["value"] not in (None, "", []):
            raise _QueryFailure("hfss_query.file_reference_unavailable", "getters")
    if inventory["value"] != names:
        raise _QueryFailure("hfss_query.wire_invalid", "getters")
    return result


def _project_declarations(declarations: dict) -> dict:
    variables = _closed_record(declarations["project_variables"], "inventory", "values")
    variable_names = []
    for item in _array(variables["values"]):
        row = _closed_record(item, "name", "readback")
        name = _declaration_name(row["name"])
        variable_names.append(name)
        _observation(row["readback"], "Project.GetVariableValue", name)
    if _observation(variables["inventory"], "Project.GetVariables")["value"] != variable_names:
        raise _QueryFailure("hfss_query.wire_invalid", "getters")
    for item in _array(declarations["materials"]):
        row = _closed_record(item, "name", "data", "properties")
        name = _declaration_name(row["name"])
        _observation(row["data"], "Material.GetData", name)
        _observation(row["properties"], "Material.GetProperties", name, True)
    for item in _array(declarations["objects"]):
        row = _closed_record(item, "name", "properties", "object_id", "face_ids", "face_owners")
        name = _declaration_name(row["name"])
        _properties(row["properties"], "Editor", "Geometry3DAttributeTab", name)
        _observation(row["object_id"], "Editor.GetObjectIDByName", name)
        faces = _array(_observation(row["face_ids"], "Editor.GetFaceIDs", name)["value"])
        owners = _array(row["face_owners"])
        if len(faces) != len(owners):
            raise _QueryFailure("hfss_query.wire_invalid", "getters")
        for face, owner in zip(faces, owners, strict=True):
            entry = _closed_record(owner, "face_id", "owner")
            if entry["face_id"] != face:
                raise _QueryFailure("hfss_query.wire_invalid", "getters")
            if isinstance(face, str) and re.fullmatch(r"0|[1-9][0-9]{0,19}", face):
                _observation(entry["owner"], "Editor.GetObjectNameByFaceID", int(face))
            elif entry["owner"] != {"state": "unavailable", "reason": "assignment_id_noncanonical"}:
                raise _QueryFailure("hfss_query.wire_invalid", "getters")
    for item in _array(declarations["boundaries"]):
        row = _closed_record(item, "name", "properties", "assignment", "assignment_kind")
        name = _declaration_name(row["name"])
        _properties(row["properties"], "Design", "HfssTab", "BoundarySetup:" + name)
        _observation(row["assignment"], "BoundarySetup.GetBoundaryAssignment", name)
        if row["assignment_kind"] != {
            "state": "unavailable", "reason": "no_independent_namespace_resolution",
        }:
            raise _QueryFailure("hfss_query.wire_invalid", "getters")
    excitations = _observation(declarations["excitation_inventory"], "BoundarySetup.GetExcitations")
    return {
        "materials": {"state": "observed", "items": declarations["materials"]},
        "objects": {"state": "observed", "items": declarations["objects"]},
        "boundaries": {"state": "observed", "items": declarations["boundaries"]},
        "excitations": {"state": "observed", "items": _array(excitations["value"])},
        "project_variables": {"state": "observed", "items": variables["values"]},
    }


def _accepted_getter(raw: bytes, *, version: str, design: str, setup: str, variation: str) -> dict:
    result = _json_record(raw, _MAX_RESULT_BYTES)
    if result.get("schema") != "mcphub.hfss.getter_result.v1":
        raise _QueryFailure("hfss_query.wire_invalid", "getters")
    if result.get("status") == "error":
        failure = result.get("failure")
        if type(failure) is not dict or type(failure.get("id")) is not str:
            raise _QueryFailure("hfss_query.wire_invalid", "getters")
        failure_id = _GETTER_FAILURES.get(failure["id"], "hfss_query.wire_invalid")
        cause = None
        if failure_id == "hfss_query.getter_resolution_failed":
            raw_cause = failure.get("cause")
            if (
                type(raw_cause) is dict
                and raw_cause.get("kind") == "resolution_failed"
                and type(raw_cause.get("getter")) is str
                and len(raw_cause["getter"]) <= 80
                and re.fullmatch(r"[A-Za-z]+\.[A-Za-z]+", raw_cause["getter"])
            ):
                cause = {"getter": raw_cause["getter"], "kind": "resolution_failed"}
            else:
                raise _QueryFailure("hfss_query.wire_invalid", "getters")
        elif failure_id == "hfss_query.getter_failed" and failure.get("getter") == "Desktop.OpenProject":
            cause = {"getter": "Desktop.OpenProject", "kind": "vendor_call_failed"}
        raise _QueryFailure(failure_id, "getters", cause)
    if (
        set(result) != {"schema", "status", "physical_complete", "identity", "declarations", "unresolved"}
        or result["status"] != "captured"
        or result["physical_complete"] is not False
    ):
        raise _QueryFailure("hfss_query.wire_invalid", "getters")
    identity, declarations, unresolved = (
        result.get(key) for key in ("identity", "declarations", "unresolved")
    )
    if (
        type(identity) is not dict
        or type(declarations) is not dict
        or type(unresolved) is not dict
        or set(identity)
        != {"version", "project", "design", "setups", "requested_setup", "nominal_variation", "solution_type"}
        or set(declarations)
        != {
            "project_variables",
            "material_inventory",
            "materials",
            "object_groups",
            "objects",
            "boundary_inventory",
            "boundaries",
            "excitation_inventory",
            "excitation_expansion",
        }
    ):
        raise _QueryFailure("hfss_query.wire_invalid", "getters")
    for key, expected in (("version", version), ("design", design), ("nominal_variation", variation)):
        record = identity[key]
        if type(record) is not dict or record.get("value") != expected:
            raise _QueryFailure("hfss_query.identity_mismatch", "getters")
    if identity["requested_setup"] != setup:
        raise _QueryFailure("hfss_query.identity_mismatch", "getters")
    if (
        type(identity["setups"]) is not dict
        or type(identity["setups"].get("value")) is not list
        or setup not in identity["setups"]["value"]
    ):
        raise _QueryFailure("hfss_query.identity_mismatch", "getters")
    if unresolved.keys() != _UNRESOLVED.keys():
        raise _QueryFailure("hfss_query.wire_invalid", "getters")
    for key, reason in _UNRESOLVED.items():
        if unresolved.get(key) != {"state": "unavailable", "reason": reason}:
            raise _QueryFailure("hfss_query.wire_invalid", "getters")
    for selector in (design, setup, variation):
        _safe_vendor_value(selector)
    return _project_declarations(declarations)



def query_saved_source(
    *,
    purpose: str,
    project_path: str,
    expected_project_sha256: str,
    mesh_artifact_path: str,
    expected_mesh_artifact_sha256: str,
    design: str,
    setup: str,
    expected_nominal_variation: str,
    expected_aedt_release: str,
    timeout_s: int,
) -> dict:
    """Return one bounded success/rejection after both child runs and exact cleanup."""
    if purpose != "source_declarations":
        return _rejected("hfss_query.physical_oracle_unavailable", "admission")
    if (
        expected_aedt_release != _RELEASE
        or any(
            type(value) is not str or not value for value in (project_path, mesh_artifact_path, design, setup)
        )
        or type(expected_nominal_variation) is not str
        or type(timeout_s) is not int
        or not 1 <= timeout_s <= 600
    ):
        return _rejected("hfss_query.invalid_request", "admission")
    if not _ONE_QUERY.acquire(blocking=False):
        return _rejected("hfss_query.busy", "admission")
    workspace_owner: OwnedPrivateDirectory | None = None
    settled = True
    outcome: dict | None = None
    try:
        deadline = time.monotonic() + timeout_s
        project_bytes, project_identity = _validated_source(project_path, ".aedt", expected_project_sha256)
        _mesh_bytes, mesh_identity = _validated_source(
            mesh_artifact_path, ".ngmesh", expected_mesh_artifact_sha256
        )
        executable, metadata_version, executable_identity = _select_aedt()
        try:
            workspace_owner = create_private_directory(
                Path(tempfile.gettempdir()), prefix="hfss-source-query-"
            )
            _revalidate_workspace(workspace_owner, "snapshot")
        except PrivateDirectoryFailure as exc:
            failure_id = (
                "hfss_query.settlement_failed" if exc.reason == "cleanup_failed"
                else "hfss_query.workspace_unavailable"
            )
            stage = "settlement" if exc.reason == "cleanup_failed" else "snapshot"
            raise _QueryFailure(failure_id, stage) from exc
        except (OSError, ValueError) as exc:
            raise _QueryFailure("hfss_query.workspace_unavailable", "snapshot") from exc
        workspace = workspace_owner.path
        project_copy = workspace / Path(project_path).name
        with project_copy.open("xb") as target:
            target.write(project_bytes)
        with workspace_owner.held_read_leaf(project_copy.name, maximum=_MAX_SOURCE_BYTES) as copy:
            copied_identity, copied_bytes = copy
            if hashlib.sha256(copied_bytes).hexdigest() != project_identity["sha256"]:
                raise _QueryFailure("hfss_query.source_changed", "snapshot")
        del project_bytes, _mesh_bytes, copied_bytes, copy
        result_path = workspace / "result.json"
        sentinel_path = workspace / "sentinel.py"
        sentinel_path.write_text(_SENTINEL, encoding="utf-8", newline="\n")
        if not _selected_aedt_unchanged(executable, metadata_version, executable_identity):
            raise _QueryFailure("hfss_query.executable_version_mismatch", "selection")
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise _QueryFailure("hfss_query.timeout", "launch")
        _revalidate_workspace(workspace_owner, "launch")
        settled = False
        sentinel = run_aedt_query_script(
            executable,
            sentinel_path,
            workspace=workspace,
            workspace_owner=workspace_owner,
            result_path=result_path,
            timeout_s=remaining,
            environ={"MCPHUB_HFSS_RESULT": str(result_path)},
        )
        settled = sentinel.active_processes == 0
        if not settled:
            raise _QueryFailure("hfss_query.settlement_failed", "settlement")
        sentinel_record = _json_record(sentinel.result_bytes, 16_384)
        if (
            sentinel_record.get("schema") != "mcphub.hfss.sentinel.v1"
            or type(sentinel_record.get("version")) is not str
            or not sentinel_record["version"]
        ):
            raise _QueryFailure("hfss_query.wire_invalid", "launch")
        runtime_version = sentinel_record["version"]
        if re.fullmatch(r"2021\.2(?:\.\d+){0,2}", runtime_version) is None:
            raise _QueryFailure("hfss_query.identity_mismatch", "launch")
        result_path.unlink(missing_ok=True)
        getter_request = {
            "schema": "mcphub.hfss.getter_request.v1",
            "project_copy": str(project_copy),
            "expected_runtime_version": runtime_version,
            "design_name": design,
            "setup_name": setup,
            "nominal_variation": expected_nominal_variation,
            "max_json_bytes": _MAX_RESULT_BYTES,
            "max_items": 100_000,
            "max_depth": _MAX_GETTER_DEPTH,
        }
        script_text, request_bytes = materialize_getter_entrypoint(
            getter_request, max_request_bytes=_MAX_REQUEST_BYTES
        )
        query_path = workspace / "query.py"
        with query_path.open("x", encoding="utf-8", newline="\n") as stream:
            stream.write(script_text)
        with (workspace / "request.json").open("xb") as stream:
            stream.write(request_bytes)
        if not _selected_aedt_unchanged(executable, metadata_version, executable_identity):
            raise _QueryFailure("hfss_query.executable_version_mismatch", "selection")
        # The sentinel has exited. Rebind the exact project copy through the
        # held workspace and deny writes/replacement through OpenProject.
        with workspace_owner.held_read_leaf(project_copy.name, maximum=_MAX_SOURCE_BYTES) as copy:
            if (
                copy[0] != copied_identity
                or hashlib.sha256(copy[1]).hexdigest() != project_identity["sha256"]
            ):
                raise _QueryFailure("hfss_query.source_changed", "snapshot")
            del copy
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise _QueryFailure("hfss_query.timeout", "launch")
            _revalidate_workspace(workspace_owner, "launch")
            settled = False
            child = run_aedt_query_script(
                executable,
                query_path,
                workspace=workspace,
                workspace_owner=workspace_owner,
                result_path=result_path,
                timeout_s=remaining,
                environ={
                    "MCPHUB_HFSS_CONFIG": str(workspace / "request.json"),
                    "MCPHUB_HFSS_RESULT": str(result_path),
                },
            )
            settled = child.active_processes == 0
        if not settled:
            raise _QueryFailure("hfss_query.settlement_failed", "settlement")
        declarations = _accepted_getter(
            child.result_bytes,
            version=runtime_version,
            design=design,
            setup=setup,
            variation=expected_nominal_variation,
        )
        outcome = {
            "schema": _SCHEMA,
            "outcome": "source_declarations",
            "physical_complete": False,
            "identity": {
                "project": project_identity,
                "mesh_artifact": mesh_identity,
                "aedt": {"release": _RELEASE, "runtime_version": runtime_version},
                "design": design,
                "setup": setup,
                "nominal_variation": expected_nominal_variation,
                "mesh_association": {"state": "unavailable", "reason": "no_verified_saved_run_binding"},
            },
            "declarations": declarations,
            "unresolved": {
                key: {"state": "unavailable", "reason": reason} for key, reason in _UNRESOLVED.items()
            },
        }
    except _QueryFailure as exc:
        outcome = _rejected(exc.failure_id, exc.stage, exc.cause)
    except QueryProcessFailure as exc:
        settled = exc.settled
        if not settled:
            outcome = _rejected("hfss_query.settlement_failed", "settlement")
        elif exc.failure_id == "hfss_query.timeout":
            outcome = _rejected("hfss_query.timeout", "launch")
        elif exc.failure_id == "hfss_query.result_unavailable":
            outcome = _rejected("hfss_query.wire_invalid", "getters")
        else:
            outcome = _rejected("hfss_query.launch_failed", "launch")
    except (WorkspaceBoundaryFailure, PathIdentityFailure, PrivateDirectoryFailure):
        outcome = _rejected("hfss_query.workspace_unavailable", "launch")
        if not settled:
            settled = True  # child boundary refusal occurs before CreateProcessW
    except (OSError, ValueError):
        # No vendor path, raw message or partial declarations crosses the MCP boundary.
        outcome = _rejected("hfss_query.launch_failed", "launch")
        if workspace_owner is not None and not settled:
            outcome = _rejected("hfss_query.settlement_failed", "settlement")
    finally:
        if workspace_owner is not None:
            try:
                if settled:
                    workspace_owner.delete_tree(children_settled=True)
            except (OSError, ValueError):
                outcome = _rejected("hfss_query.settlement_failed", "settlement")
            try:
                workspace_owner.close()
            except (OSError, ValueError):
                outcome = _rejected("hfss_query.settlement_failed", "settlement")
        _ONE_QUERY.release()
    assert outcome is not None
    return outcome
