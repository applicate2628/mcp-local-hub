"""AEDT 2021 R2 Fields Calculator adapter for a private, already-solved copy."""

from __future__ import annotations

import hashlib
import json

from .hfss_saved_source_getters import _WIRE_HELPERS

# This program is materialized for AEDT's IronPython. Keep it compatible with
# that interpreter, independent of the host server and its installed packages.
_CAPTURE = r"""
from decimal import Decimal, DecimalException
import hashlib
import re


class FieldRefusal(Exception):
    pass


_FREQ = re.compile(r"([0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?)(?:[ \t]*(Hz|kHz|MHz|GHz|THz))?\Z", re.I)
_HZ_EXPONENT = {"hz": 0, "khz": 3, "mhz": 6, "ghz": 9, "thz": 12}


def frequency_hz(text):
    # AEDT can return a bare decimal number of hertz from GetSolveRangeInfo.
    match = _FREQ.match(text) if isinstance(text, (str, unicode)) else None
    if match is None:
        raise FieldRefusal("frequency_unqualified")
    try:
        quantity = Decimal(match.group(1))
        if not quantity.is_finite() or quantity <= 0:
            raise FieldRefusal("frequency_unqualified")
        sign, digits, exponent = quantity.as_tuple()
        shift = _HZ_EXPONENT[(match.group(2) or "Hz").lower()]
        return Decimal((sign, digits, exponent + shift))
    except DecimalException:
        raise FieldRefusal("frequency_unqualified")


def capture_fields(desktop, request):
    if desktop.GetVersion() != request["expected_runtime_version"]:
        raise FieldRefusal("identity_mismatch")
    if request["solution"] != request["setup"] + " : LastAdaptive":
        raise FieldRefusal("solution_unsupported")
    project = desktop.OpenProject(request["project_copy"])
    try:
        project_name = project.GetName()
    except Exception:
        raise FieldRefusal("project_close_unproved")
    if not project_name:
        raise FieldRefusal("project_close_unproved")
    try:
        design = project.SetActiveDesign(request["design"])
        if design.GetName() != request["design"] or design.GetNominalVariation() != request["variation"]:
            raise FieldRefusal("identity_mismatch")
        analysis = design.GetModule("AnalysisSetup")
        if list(analysis.GetSetups()).count(request["setup"]) != 1:
            raise FieldRefusal("solution_unqualified")
        solutions = design.GetModule("Solutions")
        solution = request["solution"]
        variation = request["variation"]
        if list(solutions.GetAvailableVariations(solution)).count(variation) != 1:
            raise FieldRefusal("solution_unqualified")
        if solutions.HasFields(solution, variation) != 1:
            raise FieldRefusal("field_missing")
        frequencies = list(solutions.GetSolveRangeInfo(solution, True))
        if len(frequencies) != 1:
            raise FieldRefusal("frequency_unqualified")
        observed_hz = frequency_hz(frequencies[0])
        if observed_hz != Decimal(request["frequency_hz"]):
            raise FieldRefusal("frequency_unqualified")
        # The reported contexts and the excitation inventory are separate.
        contexts = solutions.GetSourceContexts()
        if (contexts is None or isinstance(contexts, (str, unicode, dict))
                or list(contexts) != request["source_contexts"]):
            raise FieldRefusal("source_context_unqualified")

        editor = design.SetActiveEditor("3D Modeler")
        model_unit = editor.GetModelUnits()
        if model_unit != request["model_unit"] or editor.GetActiveCoordinateSystem() != "Global":
            raise FieldRefusal("geometry_unqualified")
        for point in request["points"]:
            x, y, z = [coordinate + model_unit for coordinate in point["xyz_model"]]
            bodies = list(editor.GetBodyNamesByPosition([
                "NAME:Parameters", "XPosition:=", x, "YPosition:=", y, "ZPosition:=", z,
            ]))
            if bodies != [point["body"]]:
                raise FieldRefusal("geometry_unqualified")

        points_path = os.path.join(os.path.dirname(_EXPECTED_REQUEST), "field.pts")
        output_path = os.path.join(os.path.dirname(_EXPECTED_RESULT), "field.fld")
        if os.path.lexists(points_path) or os.path.lexists(output_path):
            raise FieldRefusal("field_output_unqualified")
        with open(points_path, "wb") as stream:
            stream.write(("Unit=" + model_unit + "\n"
                          + "\n".join(" ".join(p["xyz_model"]) for p in request["points"]) + "\n")
                         .encode("ascii"))
        reporter = design.GetModule("FieldsReporter")
        reporter.CalcStack("clear")
        reporter.EnterQty(request["field"])
        # Export the native complex peak phasor at its unrotated reference.
        # Separate real/imaginary values are read directly from each row.
        reporter.ExportToFile(output_path, points_path, solution, [
            "Freq:=", request["frequency_hz"] + "Hz", "Phase:=", "0deg",
        ], True)
        if not os.path.isfile(output_path):
            raise FieldRefusal("field_missing")
        # The host consumes this output through its held no-follow file owner.
        return {"status": "captured", "native_frequency_hz": str(observed_hz)}
    finally:
        try:
            desktop.CloseProject(project_name)
        except Exception:
            raise FieldRefusal("project_close_unproved")


def run_field_request(desktop):
    result = {"status": "rejected", "failure": "native_read_failed"}
    if os.path.lexists(_EXPECTED_RESULT) or os.path.lexists(_EXPECTED_RESULT + ".tmp"):
        raise SystemExit(1)
    try:
        if (desktop is None or os.environ.get("MCPHUB_HFSS_CONFIG") != _EXPECTED_REQUEST
                or os.environ.get("MCPHUB_HFSS_RESULT") != _EXPECTED_RESULT):
            raise FieldRefusal("native_read_failed")
        with open(_EXPECTED_REQUEST, "rb") as stream:
            raw = stream.read(_MAX_REQUEST_BYTES + 1)
        if len(raw) > _MAX_REQUEST_BYTES or hashlib.sha256(raw).hexdigest() != _REQUEST_SHA256:
            raise FieldRefusal("request_changed")
        result = capture_fields(desktop, _wire_json(raw.decode("utf-8")))
    except FieldRefusal as refusal:
        result["failure"] = str(refusal)
    except Exception:
        result = {"status": "rejected", "failure": "native_read_failed"}
    _commit_wire_result(json.dumps(result, ensure_ascii=True, allow_nan=False).encode("utf-8"))
"""


def materialize_field_entrypoint(
    request: dict, *, max_request_bytes: int, max_result_bytes: int,
) -> tuple[str, bytes]:
    """Bind the existing private request/result files to the exact field job."""
    from pathlib import Path

    payload = json.dumps(request, ensure_ascii=True, allow_nan=False, separators=(",", ":")).encode("ascii")
    if not 0 < len(payload) <= max_request_bytes:
        raise ValueError("saved-field request exceeds the owned wire budget")
    root = Path(request["project_copy"]).parent
    script = (
        "# -*- coding: utf-8 -*-\nimport json\n"
        f"_EXPECTED_REQUEST = u{ascii(str(root / 'request.json'))}\n"
        f"_EXPECTED_RESULT = u{ascii(str(root / 'result.json'))}\n"
        f"_MAX_REQUEST_BYTES = {max_request_bytes}\n_MAX_RESULT_BYTES = {max_result_bytes}\n"
        f"_REQUEST_SHA256 = {hashlib.sha256(payload).hexdigest()!r}\n"
        + _WIRE_HELPERS
        + _CAPTURE
        + "\nrun_field_request(globals().get('oDesktop'))\n"
    )
    return script, payload
