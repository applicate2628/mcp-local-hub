"""Unregistered, raw-first AEDT getter producer for a contained copy probe.

The caller must supply an independently admitted disposable project copy and an
owned private desktop, prove the exact runtime-version expectation, and settle
the child tree afterwards. This module neither launches AEDT nor validates that
copy/containment contract. It is NOT a public response schema or host parser.

The embedded source uses Python 2.7-compatible syntax for the vendor scripting
runtime; its actual 2021 R2 execution/COM serialization remains a target gate.
Only JSON-safe builtins are admitted. Unknown COM/.NET values fail closed until
a real specimen justifies a lossless adapter. Arrays retain order and scalar
types; no identifier, units, expression, material, or physics normalization.

API authority: installed HFSS Scripting Guide, 2021 R2, PDF pages 299-304,
368, 714, 719, 724-725, 923-926, 1218-1219, 1716-1719. Excitation pair layout
is not specified there: capture it raw, never guess per-name expansion.
"""

import json
import os

GETTER_SCRIPT = r'''# -*- coding: utf-8 -*-
import json
import math
import sys

try:
    _strings = (basestring,)
    _integers = (int, long)
except NameError:
    _strings = (str,)
    _integers = (int,)


class _CaptureFailure(Exception):
    def __init__(self, code, getter):
        self.code = code
        self.getter = getter


def _unavailable(reason):
    return {"state": "unavailable", "reason": reason}


class _Capture:
    def __init__(self, max_bytes, max_items, max_depth):
        self.max_bytes = max_bytes
        self.items_left = max_items
        self.max_depth = max_depth
        self.bytes_left = max_bytes
        digit_limit = getattr(sys, "get_int_max_str_digits", None)
        self.int_digit_limit = digit_limit() if digit_limit is not None else 0

    def primitive(self, value, getter, depth=0):
        self.items_left -= 1
        if self.items_left < 0 or depth > self.max_depth:
            raise _CaptureFailure("response_limit", getter)
        if isinstance(value, _strings):
            try:
                self.bytes_left -= len(value.encode("utf-8"))
            except UnicodeError:
                raise _CaptureFailure("unsupported_value", getter)
            if self.bytes_left < 0:
                raise _CaptureFailure("response_limit", getter)
            return value
        if value is None or type(value) is bool:
            return value
        if type(value) in _integers:
            # Bound before decimal conversion, including runtimes with a digit
            # conversion ceiling. bit_length is cheap even for oversized input.
            digits = self.max_bytes - (1 if value < 0 else 0)
            if self.int_digit_limit:
                digits = min(digits, self.int_digit_limit)
            bits = value.bit_length()
            if bits > 4 * digits or (bits > 3 * digits and abs(value) >= 10 ** digits):
                raise _CaptureFailure("response_limit", getter)
            return value
        if type(value) is float and not (math.isnan(value) or math.isinf(value)):
            return value
        if type(value) in (list, tuple):
            return [self.primitive(item, getter, depth + 1) for item in value]
        if type(value) is dict:
            result = {}
            for key, item in value.items():
                if not isinstance(key, _strings):
                    raise _CaptureFailure("unsupported_value", getter)
                result[self.primitive(key, getter, depth + 1)] = self.primitive(item, getter, depth + 1)
            return result
        raise _CaptureFailure("unsupported_value", getter)

    def method(self, owner, method, getter):
        try:
            function = getattr(owner, method)
        except Exception:
            # Dynamic proxies cannot prove absence from a lookup exception.
            raise _CaptureFailure("getter_resolution_failed", getter)
        if not callable(function):
            raise _CaptureFailure("getter_resolution_failed", getter)
        return function

    def handle(self, owner, method, getter, args=()):
        function = self.method(owner, method, getter)
        try:
            result = function(*args)
        except Exception:
            raise _CaptureFailure("getter_failed", getter)
        if result is None:
            raise _CaptureFailure("getter_failed", getter)
        return result

    def read(self, owner, method, getter, args=()):
        record = {"getter": getter, "arguments": list(args)}
        function = self.method(owner, method, getter)
        try:
            value = function(*args)
        except Exception:
            # An existing getter throwing is NOT evidence of an unsupported API.
            raise _CaptureFailure("getter_failed", getter)
        record.update({"state": "observed", "value": self.primitive(value, getter)})
        return record

    def names(self, record):
        value = record["value"]
        if type(value) is not list or any(not isinstance(name, _strings) or not name for name in value):
            raise _CaptureFailure("unsupported_value", record["getter"])
        return value

    def properties(self, owner, prefix, tab, server):
        names = self.read(owner, "GetProperties", prefix + ".GetProperties", (tab, server))
        result = {"inventory": names, "values": []}
        for name in self.names(names):
            result["values"].append({"name": name, "readback": self.read(
                owner, "GetPropertyValue", prefix + ".GetPropertyValue", (tab, server, name))})
        return result


def capture_saved_source(desktop, project_copy, expected_runtime_version,
                         design_name, setup_name, nominal_variation,
                         max_json_bytes, max_items, max_depth):
    """Return raw capture JSON; never emit partial declarations on failure.

    All limits are caller-owned and explicit. Below 512 bytes there is no
    guaranteed room for a bounded failure envelope, so reject by ValueError
    before any vendor call. The runtime expectation is NOT a release detector:
    only an independently proved 2021 R2 version may be supplied by the owner.
    """
    if type(max_json_bytes) not in _integers or max_json_bytes < 512:
        raise ValueError("max_json_bytes must be an integer of at least 512")
    capture = _Capture(max_json_bytes, max_items, max_depth)
    opened = False
    project_name = None
    result = None
    try:
        if (any(not isinstance(value, _strings) or not value for value in
                (project_copy, expected_runtime_version, design_name, setup_name))
                or not isinstance(nominal_variation, _strings)
                or type(max_items) not in _integers or max_items < 1
                or type(max_depth) not in _integers or max_depth < 1):
            raise _CaptureFailure("invalid_request", "admission")
        version = capture.read(desktop, "GetVersion", "Desktop.GetVersion")
        if version["value"] != expected_runtime_version:
            raise _CaptureFailure("identity_mismatch", "Desktop.GetVersion")
        project = capture.handle(desktop, "OpenProject", "Desktop.OpenProject", (project_copy,))
        opened = True
        project_record = capture.read(project, "GetName", "Project.GetName")
        project_name = project_record["value"]
        if not isinstance(project_name, _strings) or not project_name:
            project_name = None
            raise _CaptureFailure("unsupported_value", "Project.GetName")
        design = capture.handle(project, "SetActiveDesign", "Project.SetActiveDesign", (design_name,))
        design_record = capture.read(design, "GetName", "Design.GetName")
        variation = capture.read(design, "GetNominalVariation", "Design.GetNominalVariation")
        analysis = capture.handle(design, "GetModule", "Design.GetModule", ("AnalysisSetup",))
        setups = capture.read(analysis, "GetSetups", "AnalysisSetup.GetSetups")
        if (design_record["value"] != design_name or variation["value"] != nominal_variation
                or setup_name not in capture.names(setups)):
            raise _CaptureFailure("identity_mismatch", "design_setup_variation")

        definitions = capture.handle(project, "GetDefinitionManager", "Project.GetDefinitionManager")
        variable_names = capture.read(project, "GetVariables", "Project.GetVariables")
        project_variables = {"inventory": variable_names, "values": []}
        for name in capture.names(variable_names):
            project_variables["values"].append({"name": name, "readback": capture.read(
                project, "GetVariableValue", "Project.GetVariableValue", (name,))})
        material_manager = capture.handle(
            definitions, "GetManager", "DefinitionManager.GetManager", ("Material",))
        material_names = capture.read(material_manager, "GetNames", "Material.GetNames")
        materials = []
        for name in capture.names(material_names):
            materials.append({"name": name,
                "data": capture.read(material_manager, "GetData", "Material.GetData", (name,)),
                "properties": capture.read(
                    material_manager, "GetProperties", "Material.GetProperties", (name, True))})

        editor = capture.handle(design, "SetActiveEditor", "Design.SetActiveEditor", ("3D Modeler",))
        groups, objects, seen = [], [], set()
        # Documented geometric groups; retain group inventories, do not infer mesh roles.
        for group in ("Solids", "Sheets", "Lines", "Unclassified", "Non Model"):
            inventory = capture.read(editor, "GetObjectsInGroup", "Editor.GetObjectsInGroup", (group,))
            groups.append(inventory)
            for name in capture.names(inventory):
                if name not in seen:
                    seen.add(name)
                    face_ids = capture.read(editor, "GetFaceIDs", "Editor.GetFaceIDs", (name,))
                    face_owners = []
                    if type(face_ids["value"]) is not list:
                        raise _CaptureFailure("unsupported_value", "Editor.GetFaceIDs")
                    for face_id in face_ids["value"]:
                        owner = _unavailable("assignment_id_noncanonical")
                        if (isinstance(face_id, _strings) and 0 < len(face_id) <= 20
                                and all("0" <= digit <= "9" for digit in face_id)
                                and (face_id == "0" or not face_id.startswith("0"))):
                            owner = capture.read(editor, "GetObjectNameByFaceID",
                                                 "Editor.GetObjectNameByFaceID", (int(face_id),))
                        face_owners.append({"face_id": face_id, "owner": owner})
                    objects.append({"name": name,
                        "properties": capture.properties(editor, "Editor", "Geometry3DAttributeTab", name),
                        "object_id": capture.read(
                            editor, "GetObjectIDByName", "Editor.GetObjectIDByName", (name,)),
                        "face_ids": face_ids, "face_owners": face_owners})

        boundary_module = capture.handle(design, "GetModule", "Design.GetModule", ("BoundarySetup",))
        boundary_names = capture.read(
            boundary_module, "GetBoundaries", "BoundarySetup.GetBoundaries")
        excitations = capture.read(
            boundary_module, "GetExcitations", "BoundarySetup.GetExcitations")
        if type(excitations["value"]) is not list:
            raise _CaptureFailure("unsupported_value", "BoundarySetup.GetExcitations")
        boundaries = []
        for name in capture.names(boundary_names):
            boundaries.append({"name": name,
                "properties": capture.properties(design, "Design", "HfssTab", "BoundarySetup:" + name),
                "assignment": capture.read(
                    boundary_module, "GetBoundaryAssignment", "BoundarySetup.GetBoundaryAssignment", (name,)),
                "assignment_kind": _unavailable("no_independent_namespace_resolution")})
        result = {"status": "captured", "physical_complete": False,
            "identity": {"version": version, "project": project_record, "design": design_record,
                "setups": setups, "requested_setup": setup_name, "nominal_variation": variation,
                "solution_type": capture.read(design, "GetSolutionType", "Design.GetSolutionType")},
            "declarations": {"project_variables": project_variables,
                "material_inventory": material_names, "materials": materials,
                "object_groups": groups, "objects": objects, "boundary_inventory": boundary_names,
                "boundaries": boundaries, "excitation_inventory": excitations,
                "excitation_expansion": _unavailable("pair_shape_requires_target_sample")},
            "unresolved": {name: _unavailable(reason) for name, reason in (
                ("mesh_body_roles", "no_authoritative_body_binding"),
                ("surface_group_effective_laws", "no_surface_effective_oracle"),
                ("evaluated_material_inputs", "no_verified_material_evaluator"),
                ("terminal_actual_references", "no_resolved_reference_getter"),
                ("saved_run_mesh_association", "no_verified_saved_run_binding"))}}
    except _CaptureFailure as failure:
        result = {"status": "error", "failure": {"id": failure.code, "getter": failure.getter}}
        if failure.code == "getter_resolution_failed":
            result["failure"]["cause"] = {"getter": failure.getter, "kind": "resolution_failed"}
    finally:
        if opened:
            try:
                if project_name is None:
                    raise _CaptureFailure("project_close_failed", "Project.GetName")
                desktop.CloseProject(project_name)
            except Exception:
                failure = {"id": "project_close_failed", "getter": "Desktop.CloseProject"}
                if result is not None and result.get("status") == "error":
                    failure["primary_id"] = result["failure"]["id"]
                result = {"status": "error", "failure": failure}
    if result["status"] == "captured":
        try:
            _Capture(max_json_bytes, max_items, max_depth).primitive(result, "serialization")
        except _CaptureFailure as failure:
            result = {"status": "error", "failure": {"id": failure.code, "getter": failure.getter}}
    encoded = json.dumps(result, ensure_ascii=True, allow_nan=False, sort_keys=True, separators=(",", ":"))
    if len(encoded.encode("utf-8")) > max_json_bytes:
        return '{"status":"error","failure":{"id":"response_limit","getter":"serialization"}}'
    return encoded
'''


_WIRE_HELPERS = r'''
import os


class _WireFailure(Exception):
    pass


def _wire_pairs(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise _WireFailure()
        result[key] = value
    return result


def _wire_constant(value):
    raise _WireFailure()


def _wire_json(text):
    return json.loads(text, object_pairs_hook=_wire_pairs, parse_constant=_wire_constant)


def _validate_wire_request(request, expected_copy, limits):
    keys = set(("schema", "project_copy", "expected_runtime_version", "design_name", "setup_name",
                "nominal_variation", "max_json_bytes", "max_items", "max_depth"))
    if type(request) is not dict or set(request) != keys:
        raise _WireFailure()
    if request["schema"] != "mcphub.hfss.getter_request.v1":
        raise _WireFailure()
    for key in ("project_copy", "expected_runtime_version", "design_name", "setup_name"):
        if not isinstance(request[key], _strings) or not request[key]:
            raise _WireFailure()
    if (not isinstance(request["nominal_variation"], _strings)
            or not os.path.isabs(request["project_copy"])
            or request["project_copy"] != expected_copy):
        raise _WireFailure()
    for key, minimum, expected in zip(("max_json_bytes", "max_items", "max_depth"), (512, 1, 1), limits):
        if type(request[key]) not in _integers or request[key] < minimum or request[key] != expected:
            raise _WireFailure()


def _wire_error():
    return {"schema": "mcphub.hfss.getter_result.v1", "status": "error",
            "failure": {"id": "wire_invalid", "getter": "private_wire"}}


def _wire_result(payload):
    if not isinstance(payload, _strings) or len(payload.encode("utf-8")) > _MAX_RESULT_BYTES:
        raise _WireFailure()
    result = _wire_json(payload)
    if type(result) is not dict:
        raise _WireFailure()
    if result.get("status") == "captured":
        if (set(result) != set(("status", "physical_complete", "identity", "declarations", "unresolved"))
                or result["physical_complete"] is not False
                or any(type(result[key]) is not dict for key in ("identity", "declarations", "unresolved"))):
            raise _WireFailure()
    elif result.get("status") == "error":
        if (set(result) != set(("status", "failure")) or type(result["failure"]) is not dict
                or not isinstance(result["failure"].get("id"), _strings)
                or not result["failure"]["id"]):
            raise _WireFailure()
    else:
        raise _WireFailure()
    result["schema"] = "mcphub.hfss.getter_result.v1"
    return result


def _commit_wire_result(encoded):
    # Windows rename refuses an existing destination. The host has already
    # proved this local sibling directory is private and free of aliases.
    if os.name != "nt" or os.path.lexists(_EXPECTED_RESULT):
        raise _WireFailure()
    temporary = _EXPECTED_RESULT + ".tmp"
    descriptor = None
    owned = False
    try:
        descriptor = os.open(temporary, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_BINARY, 384)
        owned = True
        handle = os.fdopen(descriptor, "wb")
        descriptor = None
        with handle:
            handle.write(encoded)
            handle.flush()
        os.rename(temporary, _EXPECTED_RESULT)
        owned = False
    finally:
        if descriptor is not None:
            os.close(descriptor)
        if owned:
            os.remove(temporary)


def _run_getter_wire(desktop, capture):
    # Output admission comes first: never run getters against a stale result.
    if os.path.lexists(_EXPECTED_RESULT) or os.path.lexists(_EXPECTED_RESULT + ".tmp"):
        raise SystemExit(1)
    try:
        if (desktop is None or os.environ.get("MCPHUB_HFSS_CONFIG") != _EXPECTED_REQUEST
                or os.environ.get("MCPHUB_HFSS_RESULT") != _EXPECTED_RESULT):
            raise _WireFailure()
        with open(_EXPECTED_REQUEST, "rb") as handle:
            raw_request = handle.read(_MAX_REQUEST_BYTES + 1)
        if len(raw_request) > _MAX_REQUEST_BYTES:
            raise _WireFailure()
        request = _wire_json(raw_request.decode("utf-8"))
        _validate_wire_request(request, _EXPECTED_COPY, (_MAX_RESULT_BYTES, _MAX_ITEMS, _MAX_DEPTH))
        arguments = dict(request)
        del arguments["schema"]
        arguments["desktop"] = desktop
        result = _wire_result(capture(**arguments))
        encoded = json.dumps(result, ensure_ascii=True, allow_nan=False,
                             sort_keys=True, separators=(",", ":")).encode("utf-8")
        if len(encoded) > _MAX_RESULT_BYTES:
            raise _WireFailure()
    except Exception:
        # The file boundary deliberately publishes no parser/vendor exception.
        # This is a typed refusal, never a fallback declaration or success.
        encoded = json.dumps(_wire_error(), ensure_ascii=True, allow_nan=False,
                             sort_keys=True, separators=(",", ":")).encode("utf-8")
    try:
        _commit_wire_result(encoded)
    except Exception:
        # No rename/copy fallback: an uncommitted result is not consumable.
        raise SystemExit(1)
'''


def materialize_getter_entrypoint(request, *, max_request_bytes):
    """Return (IronPython script text, UTF-8 request bytes), without file writes.

    The host owns no-follow private-workspace admission, copy hashes, exclusive
    creation of query.py/request.json, environment construction and later child
    settlement/readback. Only a proved disposable copy path may be supplied.
    This prepares private wire inputs; it neither parses nor accepts host results.
    """
    if type(max_request_bytes) is not int or max_request_bytes < 512:
        raise ValueError("invalid private getter request")
    namespace = {}
    exec(GETTER_SCRIPT + _WIRE_HELPERS, namespace)
    try:
        if type(request) is not dict:
            raise ValueError()
        project_copy = request.get("project_copy")
        limits = tuple(request.get(key) for key in ("max_json_bytes", "max_items", "max_depth"))
        namespace["_validate_wire_request"](request, project_copy, limits)
        request_bytes = json.dumps(request, ensure_ascii=True, allow_nan=False,
                                   sort_keys=True, separators=(",", ":")).encode("utf-8")
        if len(request_bytes) > max_request_bytes:
            raise ValueError()
    except Exception:
        raise ValueError("invalid private getter request") from None
    workspace = os.path.dirname(project_copy)
    bindings = (
        ("_EXPECTED_COPY", project_copy),
        ("_EXPECTED_REQUEST", os.path.join(workspace, "request.json")),
        ("_EXPECTED_RESULT", os.path.join(workspace, "result.json")),
    )
    constants = "\n".join(name + " = u" + json.dumps(value, ensure_ascii=True) for name, value in bindings)
    constants += "\n_MAX_REQUEST_BYTES = " + str(max_request_bytes)
    constants += "\n_MAX_RESULT_BYTES = " + str(limits[0])
    constants += "\n_MAX_ITEMS = " + str(limits[1])
    constants += "\n_MAX_DEPTH = " + str(limits[2]) + "\n"
    entrypoint = "\n_run_getter_wire(globals().get('oDesktop'), capture_saved_source)\n"
    return GETTER_SCRIPT + constants + _WIRE_HELPERS + entrypoint, request_bytes
