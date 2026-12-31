"""Opt-in native complex point reading of a digest-bound HFSS result aggregate."""

from __future__ import annotations

import hashlib
import json
import math
import os
import stat
import time
from collections.abc import Callable, Iterator
from contextlib import ExitStack, contextmanager
from decimal import Decimal, InvalidOperation
from pathlib import Path
from typing import Annotated, Literal

from mcp.types import CallToolResult, TextContent
from pydantic import BaseModel, ConfigDict, Field, StrictFloat, StrictInt, field_validator

from .hfss_saved_field_getters import materialize_field_entrypoint
from .hfss_saved_source_query import (
    _MAX_REQUEST_BYTES,
    _MAX_RESULT_BYTES,
    _MAX_SOURCE_BYTES,
    _json_record,
    _query_saved_project,
    _QueryFailure,
    _safe_vendor_value,
    _validated_source,
)
from .strict_fastmcp import fix_tool_validation_error
from .windows_path_identity import snapshot_source_file, validate_component
from .windows_private_directory import OwnedPrivateDirectory

_SCHEMA = "mcphub.hfss.saved_field.v1"
_FAILURES = {
    "field_missing", "frequency_unqualified", "geometry_unqualified", "source_context_unqualified",
    "identity_mismatch", "solution_unqualified", "project_close_unproved", "native_read_failed",
    "field_output_unqualified", "request_changed", "solution_unsupported",
}
_UNIT_TO_METRE = {
    "m": Decimal(1), "cm": Decimal("0.01"), "mm": Decimal("0.001"), "um": Decimal("0.000001"),
}
_SHA256 = Annotated[str, Field(pattern=r"^[a-f0-9]{64}$")]


class _Closed(BaseModel):
    model_config = ConfigDict(extra="forbid", strict=True)


class HfssSavedFieldPoint(_Closed):
    id: str
    body: str
    xyz: Annotated[list[StrictFloat], Field(min_length=3, max_length=3)]


class HfssSavedFieldRequest(_Closed):
    project_path: str
    expected_project_sha256: _SHA256
    mesh_member: str
    expected_results_members: dict[str, _SHA256]
    design: str
    setup: str
    solution: str
    expected_nominal_variation: Literal[""]
    expected_source_contexts: list[str]
    expected_model_unit: Literal["m", "cm", "mm", "um"]
    expected_aedt_release: str
    coordinate_unit: Literal["m", "cm", "mm", "um"]
    field: Literal["E", "H"]
    frequency_hz: Annotated[StrictFloat, Field(gt=0, allow_inf_nan=False)]
    points: Annotated[list[HfssSavedFieldPoint], Field(min_length=1)]
    allow_solve: Literal[False]
    timeout_s: StrictInt


    @field_validator("allow_solve", mode="before")
    @classmethod
    def require_explicit_no_solve(cls, value: object) -> object:
        if value is not False:
            raise ValueError("allow_solve must be false")
        return value


def _fail(reason: str, stage: str) -> _QueryFailure:
    return _QueryFailure("hfss_saved_field." + reason, stage)


def _check_deadline(deadline: float) -> None:
    if time.monotonic() >= deadline:
        raise _fail("timeout", "snapshot")


def _partitions(root: Path, deadline: float) -> dict[str, Path]:
    """Census every plain result leaf without following a reparse entry."""
    pending = [root]
    found = {}
    while pending:
        _check_deadline(deadline)
        directory = pending.pop()
        root_info = directory.lstat()
        if not stat.S_ISDIR(root_info.st_mode) or root_info.st_file_attributes & 0x400:
            raise _fail("results_unqualified", "snapshot")
        with os.scandir(directory) as children:
            for item in children:
                validate_component(item.name)
                path = directory / item.name
                info = item.stat(follow_symlinks=False)
                if info.st_file_attributes & 0x400:
                    raise _fail("results_unqualified", "snapshot")
                if stat.S_ISDIR(info.st_mode):
                    pending.append(path)
                elif stat.S_ISREG(info.st_mode):
                    found[path.relative_to(root).as_posix()] = path
                else:
                    raise _fail("results_unqualified", "snapshot")
    return found


def _saved_complex_vectors(raw: bytes, points: list[dict], *, field: Literal["E", "H"]) -> list[list[float]]:
    """Read the named native field's XYZ and adjacent real/imaginary column pairs."""
    rows = []
    try:
        lines = iter(raw.decode("ascii").splitlines())
    except UnicodeDecodeError as exc:
        raise _fail("field_row_invalid", "getters") from exc
    header = next(lines, "")
    if header != f'Complex Vector data "<{field}x,{field}y,{field}z>"':
        raise _fail("field_unqualified", "getters")
    for line in lines:
        columns = line.split()
        if not columns:
            continue
        try:
            x = float(columns[0])
        except (ValueError, OverflowError) as exc:
            raise _fail("field_row_invalid", "getters") from exc
        if len(columns) != 9 or len(rows) >= len(points):
            raise _fail("field_row_invalid", "getters")
        try:
            position = [x, float(columns[1]), float(columns[2])]
            values = [float(value) for value in columns[3:]]
        except (ValueError, OverflowError) as exc:
            raise _fail("field_row_invalid", "getters") from exc
        # Native echoes are binary64 SI values, often printed with more
        # decimal digits than the request. Demand equal binary64 values.
        expected = [float(value) for value in points[len(rows)]["xyz_m"]]
        if not all(map(math.isfinite, position)) or position != expected:
            raise _fail("geometry_unqualified", "getters")
        if not all(map(math.isfinite, values)):
            raise _fail("field_row_invalid", "getters")
        # Coordinate association is exact. No reordering of points, tolerance,
        # normalization, frequency interpolation, or inferred phase is used.
        rows.append([values[0], values[2], values[4], values[1], values[3], values[5]])
    if len(rows) != len(points):
        raise _fail("field_missing", "getters")
    return rows


class HfssSavedFieldAccess:
    """Per-call field operation consumed by the existing owned AEDT query runner."""

    def __init__(self, request: HfssSavedFieldRequest) -> None:
        if request.allow_solve is not False or request.solution != f"{request.setup} : LastAdaptive":
            raise _fail("solution_unsupported", "admission")
        if len(set(request.expected_source_contexts)) != len(request.expected_source_contexts):
            raise _fail("source_context_unqualified", "admission")
        for value in (request.design, request.setup, *request.expected_source_contexts):
            if not value.strip():
                raise _fail("invalid_request", "admission")
            _safe_vendor_value(value)
        seen = set()
        points = []
        for point in request.points:
            if not point.id or not point.body or point.id in seen or not all(map(math.isfinite, point.xyz)):
                raise _fail("geometry_unqualified", "admission")
            _safe_vendor_value(point.id)
            _safe_vendor_value(point.body)
            seen.add(point.id)
            metres = [Decimal(str(value)) * _UNIT_TO_METRE[request.coordinate_unit] for value in point.xyz]
            model_scale = _UNIT_TO_METRE[request.expected_model_unit]
            points.append({
                "id": point.id,
                "body": point.body,
                "xyz_m": [format(value, "f") for value in metres],
                "xyz_model": [format(value / model_scale, "f") for value in metres],
            })
        folded = set()
        for member in request.expected_results_members:
            parts = member.split("/")
            for component in parts:
                validate_component(component)
            key = member.casefold()
            if key in folded:
                raise _fail("results_unqualified", "admission")
            folded.add(key)
        if (
            request.mesh_member not in request.expected_results_members
            or not request.mesh_member.endswith(".ngmesh")
        ):
            raise _fail("mesh_unqualified", "admission")
        self.request = request
        self.points = points
        self.frequency_hz = format(Decimal(str(request.frequency_hz)), "f")
        project = Path(request.project_path)
        self.source_results = project.with_name(project.name + "results")
        self._copy_results: Path | None = None
        self._members: dict[str, int] = {}

    def _verify_results(self, root: Path, deadline: float, copy_to: Path | None = None) -> dict[str, int]:
        census = _partitions(root, deadline)
        if census.keys() != self.request.expected_results_members.keys():
            raise _fail("results_unqualified", "snapshot")
        inventory = {}
        for name, path in sorted(census.items()):
            _check_deadline(deadline)
            snapshot = snapshot_source_file(str(path), maximum=_MAX_SOURCE_BYTES)
            size = len(snapshot.content)
            if hashlib.sha256(snapshot.content).hexdigest() != self.request.expected_results_members[name]:
                raise _fail("results_digest_mismatch", "snapshot")
            if copy_to is not None:
                target = copy_to.joinpath(*name.split("/"))
                target.parent.mkdir(parents=True, exist_ok=True)
                with target.open("xb") as stream:
                    stream.write(snapshot.content)
            inventory[name] = size
        if _partitions(root, deadline) != census:
            raise _fail("results_unqualified", "snapshot")
        return inventory

    def prepare(self, copied_project: Path, deadline: float) -> None:
        self._copy_results = copied_project.with_name(copied_project.name + "results")
        self._copy_results.mkdir()
        self._members = self._verify_results(self.source_results, deadline, copy_to=self._copy_results)

    def materialize(self, copied_project: Path, runtime_version: str) -> tuple[str, bytes]:
        request = self.request
        document = {
            "project_copy": str(copied_project),
            "expected_runtime_version": runtime_version,
            "design": request.design,
            "setup": request.setup,
            "solution": request.solution,
            "variation": request.expected_nominal_variation,
            "source_contexts": request.expected_source_contexts,
            "model_unit": request.expected_model_unit,
            "field": request.field,
            "frequency_hz": self.frequency_hz,
            "points": self.points,
        }
        return materialize_field_entrypoint(
            document, max_request_bytes=_MAX_REQUEST_BYTES, max_result_bytes=_MAX_RESULT_BYTES,
        )

    @contextmanager
    def hold(self, owner: OwnedPrivateDirectory, deadline: float) -> Iterator[None]:
        if self._copy_results is None:
            raise _fail("results_unqualified", "snapshot")
        census = _partitions(self._copy_results, deadline)
        if census.keys() != self._members.keys():
            raise _fail("results_unqualified", "snapshot")
        with ExitStack() as held:
            for name, size in self._members.items():
                _check_deadline(deadline)
                held.enter_context(owner.hold_verified_member(
                    (self._copy_results.name, *name.split("/")),
                    maximum=size, sha256=self.request.expected_results_members[name],
                ))
            yield

    def finish(
        self, owner: OwnedPrivateDirectory, payload: bytes, runtime_version: str, deadline: float,
    ) -> dict:
        record = _json_record(payload, _MAX_RESULT_BYTES)
        if (record.keys() == {"status", "failure"} and record["status"] == "rejected"
                and type(record["failure"]) is str and record["failure"] in _FAILURES):
            raise _fail(record["failure"], "getters")
        if (record.keys() != {"status", "native_frequency_hz"} or record["status"] != "captured"
                or type(record["native_frequency_hz"]) is not str):
            raise _fail("result_unqualified", "getters")
        try:
            observed_hz = Decimal(record["native_frequency_hz"])
        except InvalidOperation as exc:
            raise _fail("frequency_unqualified", "getters") from exc
        if not observed_hz.is_finite() or observed_hz != Decimal(self.frequency_hz):
            raise _fail("frequency_unqualified", "getters")
        raw = owner.read_leaf("field.fld", maximum=_MAX_RESULT_BYTES)
        vectors = _saved_complex_vectors(raw, self.points, field=self.request.field)
        with self.hold(owner, deadline):
            if self._verify_results(self.source_results, deadline) != self._members:
                raise _fail("results_unqualified", "settlement")
        _validated_source(self.request.project_path, ".aedt", self.request.expected_project_sha256)
        return {
            "schema": _SCHEMA,
            "outcome": "samples",
            "field": self.request.field,
            "field_unit": "V/m" if self.request.field == "E" else "A/m",
            "coordinate_unit": "m",
            "component_order": ["ReX", "ReY", "ReZ", "ImX", "ImY", "ImZ"],
            "evaluation": "aedt_native_point_evaluation",
            "phasor": {"amplitude": "peak", "phase": "native_unrotated", "time_sign": "unverified"},
            "frequency_hz": self.frequency_hz,
            "design": self.request.design,
            "solution": self.request.solution,
            "nominal_variation": self.request.expected_nominal_variation,
            "source_contexts": self.request.expected_source_contexts,
            "aedt_version": runtime_version,
            "project_sha256": self.request.expected_project_sha256,
            "retained_mesh_member_sha256": self.request.expected_results_members[self.request.mesh_member],
            "mesh_association": {"state": "unqualified", "reason": "no_saved_field_mesh_binding"},
            "port_mode": {"state": "unqualified", "reason": "no_verified_excitation_normalization"},
            "physical_complete": False,
            "results_members": len(self._members),
            "source_unchanged": True,
            "samples": [
                {"id": point["id"], "xyz": point["xyz_m"], "body": point["body"], "vector": vector}
                for point, vector in zip(self.points, vectors, strict=True)
            ],
        }


def query_saved_field(request: HfssSavedFieldRequest) -> dict:
    try:
        access = HfssSavedFieldAccess(request)
        result = _query_saved_project(
            project_path=request.project_path,
            expected_project_sha256=request.expected_project_sha256,
            mesh_artifact_path=str(access.source_results.joinpath(*request.mesh_member.split("/"))),
            expected_mesh_artifact_sha256=request.expected_results_members[request.mesh_member],
            design=request.design,
            setup=request.setup,
            expected_nominal_variation=request.expected_nominal_variation,
            expected_aedt_release=request.expected_aedt_release,
            timeout_s=request.timeout_s,
            _field_access=access,
        )
    except (_QueryFailure, ValueError, OSError):
        return {"schema": _SCHEMA, "outcome": "rejected",
                "failure": {"id": "hfss_saved_field.invalid_request", "stage": "admission"}}
    if result.get("outcome") == "rejected":
        result["schema"] = _SCHEMA
    return result


def register_hfss_saved_field(server, *, verified_ready: Callable[[], bool]) -> bool:
    """Register only when the existing server composition supplies verified readiness."""
    if verified_ready() is not True:
        return False

    @server.tool(name="hfss_sample_saved_field")
    def sample_saved_field(request: HfssSavedFieldRequest) -> CallToolResult:
        """Read native complex E/H at declared points of an owned saved HFSS result."""
        if verified_ready() is True:
            result = query_saved_field(request)
        else:
            result = {"schema": _SCHEMA, "outcome": "rejected",
                      "failure": {"id": "hfss_saved_field.not_ready", "stage": "admission"}}
        text = json.dumps(result, ensure_ascii=True, allow_nan=False, separators=(",", ":"))
        if len(text.encode("utf-8")) > _MAX_RESULT_BYTES:
            result = {"schema": _SCHEMA, "outcome": "rejected",
                      "failure": {"id": "hfss_saved_field.response_limit", "stage": "getters"}}
            text = json.dumps(result, separators=(",", ":"))
        return CallToolResult(
            content=[TextContent(type="text", text=text)], isError=result["outcome"] == "rejected",
        )

    fix_tool_validation_error(
        server, "hfss_sample_saved_field", failure_id="hfss_saved_field.invalid_request",
    )
    return True
