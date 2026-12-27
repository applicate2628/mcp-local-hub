"""Synthetic API oracles, not an observed AEDT wire specimen."""

import inspect
import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

SOURCE = Path(__file__).parents[1] / "src/mcphub_em_mcp/hfss_saved_source_getters.py"


class API:
    """Closed getter allowlist: any new vendor operation fails the test."""

    def __init__(self, owner, calls, methods):
        self.owner, self.calls, self.methods = owner, calls, methods

    def __getattr__(self, name):
        if name not in self.methods:
            raise AttributeError(name)

        def invoke(*args):
            self.calls.append((self.owner, name, args))
            value = self.methods[name]
            if isinstance(value, Exception):
                raise value
            return value(*args) if callable(value) else value

        return invoke


def fixture():
    calls = []
    material = API("material", calls, {
        "GetNames": ["ceramic"], "GetData": ["NAME:ceramic", "permittivity:=", "eps"],
        "GetProperties": lambda name, defaults: [name, defaults, "1"],
    })
    definitions = API("definitions", calls, {
        "GetManager": lambda name: material if name == "Material" else None,
    })
    editor = API("editor", calls, {
        "GetObjectsInGroup": lambda group: ["体"] if group == "Solids" else [],
        "GetProperties": lambda tab, name: ["Material", "Solve Inside"],
        "GetPropertyValue": lambda tab, name, prop: '"ceramic"' if prop == "Material" else "true",
        "GetObjectIDByName": 7, "GetFaceIDs": ["7", "08"],
        "GetObjectNameByFaceID": lambda face_id: "体" if face_id == 7 else None,
    })
    analysis = API("analysis", calls, {"GetSetups": ["Setup"]})
    boundary = API("boundary", calls, {
        "GetBoundaries": ["wall"], "GetExcitations": ["p", "Terminal"],
        "GetBoundaryAssignment": [7, "7", "007", "face?", 9007199254740993],
    })
    design = API("design", calls, {
        "GetName": "Design", "GetNominalVariation": "", "GetSolutionType": "DrivenTerminal",
        "GetModule": lambda name: {"AnalysisSetup": analysis, "BoundarySetup": boundary}[name],
        "SetActiveEditor": lambda name: editor if name == "3D Modeler" else None,
        "GetProperties": lambda tab, server: ["Type"],
        "GetPropertyValue": lambda tab, server, name: "Perfect E",
    })
    project = API("project", calls, {
        "GetName": "Synthetic", "SetActiveDesign": lambda name: design,
        "GetDefinitionManager": definitions,
        "GetVariables": ["$length"],
        "GetVariableValue": lambda name: "2mm" if name == "$length" else None,
    })
    desktop = API("desktop", calls, {
        "GetVersion": "synthetic-exact-version", "OpenProject": project, "CloseProject": None,
    })
    return desktop, material, boundary, editor, design, calls


class SavedSourceGettersTests(unittest.TestCase):
    def setUp(self):
        self.assertTrue(SOURCE.is_file(), "missing getter-only producer")
        namespace = {}
        exec(compile(SOURCE.read_text(encoding="utf-8"), str(SOURCE), "exec"), namespace)
        script = {}
        exec(namespace["GETTER_SCRIPT"], script)
        self.capture = script["capture_saved_source"]
        self.desktop, self.material, self.boundary, self.editor, self.design, self.calls = fixture()

    def test_project_variables_and_face_owner_are_observed_by_documented_getters(self):
        result = self.run_capture()
        self.assertEqual(result["status"], "captured")
        variables = result["declarations"]["project_variables"]
        self.assertEqual(variables["inventory"]["value"], ["$length"])
        self.assertEqual(variables["values"][0]["readback"]["value"], "2mm")
        owners = result["declarations"]["objects"][0]["face_owners"]
        self.assertEqual(owners[0]["face_id"], "7")
        self.assertEqual(owners[0]["owner"]["value"], "体")
        self.assertEqual(owners[1]["face_id"], "08")
        self.assertEqual(owners[1]["owner"], {"state": "unavailable", "reason": "assignment_id_noncanonical"})
        self.assertIn(("editor", "GetObjectNameByFaceID", (7,)), self.calls)
        self.assertNotIn(("editor", "GetObjectNameByFaceID", (8,)), self.calls)

    def test_non_ascii_face_id_is_not_promoted_to_editor_numeric_id(self):
        self.editor.methods["GetFaceIDs"] = ["７"]
        result = self.run_capture()
        self.assertEqual(result["status"], "captured")
        self.assertEqual(result["declarations"]["objects"][0]["face_owners"][0]["owner"],
                         {"state": "unavailable", "reason": "assignment_id_noncanonical"})
        self.assertFalse(any(name == "GetObjectNameByFaceID" for _, name, _ in self.calls))

    def test_project_variable_getter_resolution_failure_is_not_empty_inventory(self):
        project = self.desktop.methods["OpenProject"]
        del project.methods["GetVariables"]
        result = self.run_capture()
        self.assertEqual(result["status"], "error")
        self.assertEqual(result["failure"], {
            "id": "getter_resolution_failed", "getter": "Project.GetVariables",
            "cause": {"getter": "Project.GetVariables", "kind": "resolution_failed"},
        })
        self.assertNotIn("declarations", result)

    def test_face_owner_getter_resolution_failure_is_not_observed_assignment(self):
        del self.editor.methods["GetObjectNameByFaceID"]
        result = self.run_capture()
        self.assertEqual(result["status"], "error")
        self.assertEqual(result["failure"], {
            "id": "getter_resolution_failed", "getter": "Editor.GetObjectNameByFaceID",
            "cause": {"getter": "Editor.GetObjectNameByFaceID", "kind": "resolution_failed"},
        })
        self.assertNotIn("declarations", result)

    def run_capture(self, **overrides):
        options = dict(
            desktop=self.desktop, project_copy="disposable/source.aedt",
            expected_runtime_version="synthetic-exact-version", design_name="Design",
            setup_name="Setup", nominal_variation="", max_json_bytes=100000,
            max_items=10000, max_depth=30,
        )
        options.update(overrides)
        return json.loads(self.capture(**options))

    def test_version_precedes_open_and_closes_without_any_mutator(self):
        result = self.run_capture()
        self.assertEqual(result["status"], "captured")
        self.assertEqual(self.calls[:2], [
            ("desktop", "GetVersion", ()), ("desktop", "OpenProject", ("disposable/source.aedt",)),
        ])
        self.assertEqual(self.calls[-1], ("desktop", "CloseProject", ("Synthetic",)))
        self.assertFalse(result["physical_complete"])
        self.assertNotIn("disposable/source.aedt", json.dumps(result))

    def test_wrong_version_never_opens_and_has_no_partial_declarations(self):
        result = self.run_capture(expected_runtime_version="other-version")
        self.assertEqual(result["failure"]["id"], "identity_mismatch")
        self.assertEqual(self.calls, [("desktop", "GetVersion", ())])
        self.assertNotIn("declarations", result)

    def test_default_inclusive_material_data_and_unicode_object_provenance(self):
        result = self.run_capture()
        material = result["declarations"]["materials"][0]
        self.assertEqual(material["data"]["value"], ["NAME:ceramic", "permittivity:=", "eps"])
        self.assertEqual(material["properties"]["value"], ["ceramic", True, "1"])
        self.assertEqual(material["properties"]["getter"], "Material.GetProperties")
        self.assertEqual(material["properties"]["arguments"], ["ceramic", True])
        obj = result["declarations"]["objects"][0]
        self.assertEqual(obj["name"], "体")
        self.assertEqual(obj["properties"]["values"][0]["readback"]["value"], '"ceramic"')

    def test_raw_ids_not_coerced_or_promoted_despite_namespace_collision(self):
        result = self.run_capture()
        assignment = result["declarations"]["boundaries"][0]["assignment"]
        self.assertEqual(assignment["value"], [7, "7", "007", "face?", 9007199254740993])
        self.assertEqual(result["declarations"]["boundaries"][0]["assignment_kind"]["state"], "unavailable")
        self.assertTrue(all(value["state"] == "unavailable" for value in result["unresolved"].values()))

    def test_excitation_shapes_remain_opaque_and_never_drive_name_lookup(self):
        for raw in (["p", "Terminal"], [["p", "Terminal"]], []):
            with self.subTest(raw=raw):
                self.boundary.methods["GetExcitations"] = raw
                result = self.run_capture()
                self.assertEqual(result["declarations"]["excitation_inventory"]["value"], raw)
                self.assertEqual(result["declarations"]["excitation_expansion"]["state"], "unavailable")
        assignments = [args for _, name, args in self.calls if name == "GetBoundaryAssignment"]
        self.assertEqual(assignments, [("wall",)] * 3)

    def test_missing_documented_getter_and_throwing_getter_have_distinct_errors(self):
        del self.material.methods["GetProperties"]
        result = self.run_capture()
        self.assertEqual(result["failure"]["id"], "getter_resolution_failed")
        self.material.methods["GetProperties"] = RuntimeError("PRIVATE path and vendor diagnostic")
        result = self.run_capture()
        self.assertEqual(result["failure"], {"id": "getter_failed", "getter": "Material.GetProperties"})
        self.assertNotIn("PRIVATE", json.dumps(result))
        self.assertNotIn("declarations", result)

    def test_missing_required_inventory_cannot_be_reported_as_empty(self):
        del self.boundary.methods["GetBoundaries"]
        result = self.run_capture()
        self.assertEqual(result["failure"]["id"], "getter_resolution_failed")
        self.assertNotIn("declarations", result)

    def test_wrong_selectors_close_and_reject(self):
        for options in ({"design_name": "wrong"}, {"setup_name": "wrong"}, {"nominal_variation": "x=1"}):
            with self.subTest(options=options):
                result = self.run_capture(**options)
                self.assertEqual(result["failure"]["id"], "identity_mismatch")
                self.assertEqual(self.calls[-1][1], "CloseProject")

    def test_limits_reject_whole_result_without_truncation(self):
        for options in ({"max_json_bytes": 512}, {"max_items": 2}, {"max_depth": 1}):
            with self.subTest(options=options):
                result = self.run_capture(**options)
                self.assertEqual(result["failure"]["id"], "response_limit")
                self.assertNotIn("declarations", result)

    def test_opaque_and_nonfinite_getter_values_rejected_without_repr(self):
        for value in (object(), float("nan"), float("inf"), {1: "bad-key"}):
            with self.subTest(value=type(value).__name__):
                self.material.methods["GetData"] = value
                result = self.run_capture()
                self.assertEqual(result["failure"]["id"], "unsupported_value")

    def test_close_failure_overrides_capture_and_retains_primary_failure(self):
        self.desktop.methods["CloseProject"] = RuntimeError("private close failure")
        result = self.run_capture()
        self.assertEqual(result["failure"]["id"], "project_close_failed")
        self.material.methods["GetData"] = RuntimeError("private primary failure")
        result = self.run_capture()
        self.assertEqual(result["failure"]["primary_id"], "getter_failed")

    def test_invalid_missing_equal_default_version_rejected_before_calls(self):
        for value in (None, "", 0):
            with self.subTest(value=value):
                result = self.run_capture(expected_runtime_version=value)
                self.assertEqual(result["failure"]["id"], "invalid_request")
        self.assertEqual(self.calls, [])

    def test_null_or_non_array_inventory_fails_instead_of_empty_success(self):
        for value in (None, "wall", 0):
            with self.subTest(value=value):
                self.boundary.methods["GetExcitations"] = value
                result = self.run_capture()
                self.assertEqual(result["failure"]["id"], "unsupported_value")

    def test_existing_getter_attribute_error_is_a_failure_not_unsupported(self):
        self.material.methods["GetProperties"] = AttributeError("internal vendor failure")
        result = self.run_capture()
        self.assertEqual(result["failure"]["id"], "getter_failed")

    def test_empty_enumerations_are_observed_not_unavailable(self):
        self.material.methods["GetNames"] = []
        self.boundary.methods["GetBoundaries"] = []
        self.boundary.methods["GetExcitations"] = []
        self.editor.methods["GetObjectsInGroup"] = []
        result = self.run_capture()
        self.assertEqual(result["status"], "captured")
        self.assertEqual(result["declarations"]["materials"], [])
        self.assertEqual(result["declarations"]["boundary_inventory"]["state"], "observed")

    def test_open_failure_does_not_close_an_unidentified_project(self):
        self.desktop.methods["OpenProject"] = RuntimeError("private open error")
        result = self.run_capture()
        self.assertEqual(result["failure"]["getter"], "Desktop.OpenProject")
        self.assertEqual([call[1] for call in self.calls], ["GetVersion", "OpenProject"])

    def test_unavailable_project_identity_reports_unsettled_copy(self):
        self.desktop.methods["OpenProject"].methods["GetName"] = RuntimeError("private name error")
        result = self.run_capture()
        self.assertEqual(result["failure"]["id"], "project_close_failed")
        self.assertEqual(result["failure"]["primary_id"], "getter_failed")
        self.assertFalse(any(name == "CloseProject" for _, name, _ in self.calls))

    def test_utf8_byte_limit_and_nested_cycles_do_not_publish_truncated_values(self):
        self.material.methods["GetData"] = ["体" * 400]
        result = self.run_capture(max_json_bytes=1000)
        self.assertEqual(result["failure"]["id"], "response_limit")
        recursive = []
        recursive.append(recursive)
        self.material.methods["GetData"] = recursive
        result = self.run_capture()
        self.assertEqual(result["failure"]["id"], "response_limit")

    def test_invalid_limits_and_selectors_never_open_copy(self):
        for options in ({"max_items": None}, {"max_depth": 0}, {"max_items": True},
                        {"design_name": ""}, {"setup_name": None}, {"nominal_variation": None}):
            with self.subTest(options=options):
                result = self.run_capture(**options)
                self.assertEqual(result["failure"]["id"], "invalid_request")
        for value in (0, True, None, 511):
            with self.assertRaises(ValueError):
                self.run_capture(max_json_bytes=value)
        self.assertEqual(self.calls, [])

    def test_huge_integers_fail_at_each_getter_before_decimal_serialization(self):
        huge = 10 ** 5000
        for owner, method, value, getter in (
            (self.material, "GetData", huge, "Material.GetData"),
            (self.material, "GetProperties", [huge], "Material.GetProperties"),
            (self.editor, "GetObjectIDByName", -huge, "Editor.GetObjectIDByName"),
            (self.editor, "GetFaceIDs", [huge], "Editor.GetFaceIDs"),
            (self.boundary, "GetBoundaryAssignment", [huge], "BoundarySetup.GetBoundaryAssignment"),
            (self.boundary, "GetExcitations", [[huge]], "BoundarySetup.GetExcitations"),
            (self.design, "GetNominalVariation", huge, "Design.GetNominalVariation"),
            (self.desktop, "GetVersion", huge, "Desktop.GetVersion"),
        ):
            with self.subTest(getter=getter):
                original = owner.methods[method]
                owner.methods[method] = value
                try:
                    result = self.run_capture()
                    self.assertEqual(result["failure"], {"id": "response_limit", "getter": getter})
                    self.assertNotIn("declarations", result)
                finally:
                    owner.methods[method] = original

    def test_integer_size_guard_does_not_change_valid_signed_values(self):
        self.material.methods["GetData"] = [0, -1, 9007199254740993, -(10 ** 100)]
        result = self.run_capture()
        self.assertEqual(result["declarations"]["materials"][0]["data"]["value"],
                         [0, -1, 9007199254740993, -(10 ** 100)])

    def test_integer_guard_observes_runtime_digit_limit_without_rounding(self):
        with patch("sys.get_int_max_str_digits", return_value=640):
            self.material.methods["GetData"] = 10 ** 640 - 1
            result = self.run_capture()
            self.assertEqual(result["declarations"]["materials"][0]["data"]["value"], 10 ** 640 - 1)
            self.material.methods["GetData"] = 10 ** 640
            result = self.run_capture()
            self.assertEqual(result["failure"], {"id": "response_limit", "getter": "Material.GetData"})

    def test_integer_byte_budget_applies_when_runtime_digit_ceiling_is_disabled(self):
        with patch("sys.get_int_max_str_digits", return_value=0):
            for value in (10 ** 10000, -(10 ** 9999)):
                self.material.methods["GetData"] = value
                result = self.run_capture(max_json_bytes=10000)
                self.assertEqual(result["failure"], {"id": "response_limit", "getter": "Material.GetData"})

    def test_present_property_accessor_lookup_failure_is_not_missing_capability(self):
        original_material = self.material

        class FailedAccessor:
            @property
            def GetProperties(self):
                raise AttributeError("private descriptor lookup failure")

            def __getattr__(self, name):
                if name == "GetProperties":
                    raise AttributeError("private dynamic lookup failure")
                return getattr(original_material, name)

        definitions = self.desktop.methods["OpenProject"].methods["GetDefinitionManager"]
        definitions.methods["GetManager"] = FailedAccessor()
        result = self.run_capture()
        self.assertEqual(result["status"], "error")
        self.assertEqual(result["failure"], {
            "id": "getter_resolution_failed", "getter": "Material.GetProperties",
            "cause": {"getter": "Material.GetProperties", "kind": "resolution_failed"},
        })


        self.assertNotIn("private", json.dumps(result))

    def test_noncallable_resolution_is_error_not_unavailable(self):
        original_material = self.material

        class NonCallable:
            GetProperties = None

            def __getattr__(self, name):
                return getattr(original_material, name)

        definitions = self.desktop.methods["OpenProject"].methods["GetDefinitionManager"]
        definitions.methods["GetManager"] = NonCallable()
        result = self.run_capture()
        self.assertEqual(result["failure"], {
            "id": "getter_resolution_failed", "getter": "Material.GetProperties",
            "cause": {"getter": "Material.GetProperties", "kind": "resolution_failed"},
        })


class SavedSourceWireTests(unittest.TestCase):
    def setUp(self):
        self.namespace = {}
        exec(compile(SOURCE.read_text(encoding="utf-8"), str(SOURCE), "exec"), self.namespace)
        self.assertTrue("materialize_getter_entrypoint" in self.namespace,
                        "missing private file-wire entrypoint")
        self.materialize = self.namespace["materialize_getter_entrypoint"]
        self.temp = tempfile.TemporaryDirectory(prefix="hfss-wire-")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.request = {
            "schema": "mcphub.hfss.getter_request.v1",
            "project_copy": str(self.root / "copy-体.aedt"),
            "expected_runtime_version": "synthetic-exact-version", "design_name": "Design",
            "setup_name": "Setup", "nominal_variation": "", "max_json_bytes": 100000,
            "max_items": 10000, "max_depth": 30,
        }
        self.script, self.request_bytes = self.materialize(self.request, max_request_bytes=4096)
        self.request_path = self.root / "request.json"
        self.result_path = self.root / "result.json"
        self.request_path.write_bytes(self.request_bytes)
        self.environment = {
            "MCPHUB_HFSS_CONFIG": str(self.request_path),
            "MCPHUB_HFSS_RESULT": str(self.result_path),
        }

    def execute(self, desktop=None):
        if desktop is None:
            desktop, *_ = fixture()
        context = {"oDesktop": desktop}
        with patch.dict(os.environ, self.environment):
            exec(compile(self.script, "query.py", "exec"), context)
        return context, json.loads(self.result_path.read_bytes())

    def test_private_request_and_atomic_utf8_result_with_fake_desktop(self):
        self.assertEqual(json.loads(self.request_bytes), self.request)
        self.assertTrue(self.request_bytes.isascii())
        real_rename = os.rename
        observed = []

        def inspect_commit(source, destination):
            self.assertFalse(Path(destination).exists())
            raw = Path(source).read_bytes()
            self.assertFalse(raw.startswith(b"\xef\xbb\xbf"))
            observed.append(json.loads(raw))
            real_rename(source, destination)

        with patch("os.rename", side_effect=inspect_commit):
            _, result = self.execute()
        self.assertEqual(result["schema"], "mcphub.hfss.getter_result.v1")
        self.assertEqual(result["status"], "captured")
        self.assertEqual(result["declarations"]["objects"][0]["name"], "体")
        self.assertEqual(observed, [result])
        self.assertFalse((self.root / "result.json.tmp").exists())

    def test_bad_request_never_calls_desktop_and_produces_bounded_error(self):
        bad_requests = [b"{", b"x" * 4097, b'{}', b'\xff', self.request_bytes[:-1],
                        b'{"schema":1,"schema":2}']
        for raw in bad_requests:
            with self.subTest(raw_length=len(raw)):
                self.request_path.write_bytes(raw)
                desktop, *_, calls = fixture()
                _, result = self.execute(desktop)
                self.assertEqual(result["status"], "error")
                self.assertEqual(result["failure"]["id"], "wire_invalid")
                self.assertEqual(calls, [])
                self.assertLessEqual(self.result_path.stat().st_size, 100000)
                self.result_path.unlink()
        self.request_path.unlink()
        desktop, *_, calls = fixture()
        _, result = self.execute(desktop)
        self.assertEqual(result["failure"]["id"], "wire_invalid")
        self.assertEqual(calls, [])

    def test_changed_copy_or_limits_or_environment_never_opens(self):
        for key, value in (("project_copy", str(self.root / "other.aedt")),
                           ("max_json_bytes", 100001), ("max_items", 99999),
                           ("max_depth", 50), ("setup_name", None)):
            with self.subTest(key=key):
                changed = dict(self.request, **{key: value})
                self.request_path.write_text(json.dumps(changed), encoding="utf-8")
                desktop, *_, calls = fixture()
                _, result = self.execute(desktop)
                self.assertEqual(result["failure"]["id"], "wire_invalid")
                self.assertEqual(calls, [])
                self.result_path.unlink()
        self.request_path.write_bytes(self.request_bytes)
        self.environment["MCPHUB_HFSS_CONFIG"] = str(self.root / "foreign-request.json")
        desktop, *_, calls = fixture()
        _, result = self.execute(desktop)
        self.assertEqual(result["status"], "error")
        self.assertEqual(calls, [])

    def test_wrong_version_result_is_error_and_never_opens_project(self):
        desktop, *_, calls = fixture()
        desktop.methods["GetVersion"] = "wrong-version"
        _, result = self.execute(desktop)
        self.assertEqual(result["failure"]["id"], "identity_mismatch")
        self.assertEqual(calls, [("desktop", "GetVersion", ())])

    def test_missing_predefined_desktop_commits_error_without_initialization(self):
        with patch.dict(os.environ, self.environment):
            exec(compile(self.script, "query.py", "exec"), {})
        result = json.loads(self.result_path.read_bytes())
        self.assertEqual(result["failure"]["id"], "wire_invalid")
        self.assertNotIn("declarations", result)

    def test_malformed_or_oversized_producer_output_cannot_be_success(self):
        context, _ = self.execute()
        for raw in ("{", "x" * 100001, '{"status":"captured"}', '{"status":"unknown"}',
                    '{"status":"error","declarations":{},"failure":{}}'):
            with self.subTest(raw_length=len(raw)):
                self.result_path.unlink()
                with patch.dict(os.environ, self.environment):
                    context["_run_getter_wire"](object(), lambda raw=raw, **kwargs: raw)
                result = json.loads(self.result_path.read_bytes())
                self.assertEqual(result["status"], "error")
                self.assertNotIn("declarations", result)

    def test_existing_output_or_failed_rename_never_overwrites_or_leaves_partial_result(self):
        self.result_path.write_bytes(b"already-owned")
        with self.assertRaises(SystemExit):
            self.execute()
        self.assertEqual(self.result_path.read_bytes(), b"already-owned")
        self.result_path.unlink()
        with patch("os.rename", side_effect=OSError("private failure")), self.assertRaises(SystemExit):
            self.execute()
        self.assertFalse(self.result_path.exists())
        self.assertFalse((self.root / "result.json.tmp").exists())

    def test_host_refuses_bad_request_before_materialization(self):
        for changed in (dict(self.request, extra=1), dict(self.request, project_copy="relative.aedt"),
                        dict(self.request, max_json_bytes=True), dict(self.request, nominal_variation=None)):
            with self.assertRaises(ValueError):
                self.materialize(changed, max_request_bytes=4096)
        with self.assertRaises(ValueError):
            self.materialize(self.request, max_request_bytes=20)

    def test_wrapper_overhead_cannot_exceed_the_result_budget(self):
        context, _ = self.execute()
        self.result_path.unlink()
        payload = {"status": "captured", "physical_complete": False,
                   "identity": {}, "declarations": {"raw": ""}, "unresolved": {}}
        base_length = len(json.dumps(payload, separators=(",", ":")))
        payload["declarations"]["raw"] = "x" * (100000 - base_length)
        raw = json.dumps(payload, separators=(",", ":"))
        self.assertEqual(len(raw), 100000)
        with patch.dict(os.environ, self.environment):
            context["_run_getter_wire"](object(), lambda **kwargs: raw)
        result = json.loads(self.result_path.read_bytes())
        self.assertEqual(result["failure"]["id"], "wire_invalid")
        self.assertLessEqual(self.result_path.stat().st_size, 100000)

    def test_stale_temp_and_result_race_are_preserved_without_vendor_retry(self):
        temporary = self.root / "result.json.tmp"
        temporary.write_bytes(b"older-owned-temp")
        desktop, *_, calls = fixture()
        with self.assertRaises(SystemExit):
            self.execute(desktop)
        self.assertEqual(calls, [])
        self.assertEqual(temporary.read_bytes(), b"older-owned-temp")
        temporary.unlink()
        real_rename = os.rename

        def conflicting_result(source, destination):
            Path(destination).write_bytes(b"other-writer")
            real_rename(source, destination)

        with patch("os.rename", side_effect=conflicting_result), self.assertRaises(SystemExit):
            self.execute()
        self.assertEqual(self.result_path.read_bytes(), b"other-writer")
        self.assertFalse(temporary.exists())

    def test_installed_ironpython_fake_desktop_full_capture_and_no_project_sentinel(self):
        ipy = os.environ.get("MCPHUB_TEST_IPY64")
        if not ipy:
            self.skipTest("standalone IronPython test requires explicit MCPHUB_TEST_IPY64")
        self.assertTrue(Path(ipy).is_file())
        query = self.root / "query.py"
        query.write_text(self.script, encoding="utf-8")
        runner = self.root / "fake_desktop.py"
        fake_source = "# -*- coding: utf-8 -*-\nfrom __future__ import unicode_literals\n"
        fake_source += inspect.getsource(API) + "\n" + inspect.getsource(fixture)
        fake_source += "\ndesktop, material, boundary, editor, design, calls = fixture()\n"
        fake_source += "import os\n"
        fake_source += "if os.environ.get('FAKE_WRONG_VERSION'):\n"
        fake_source += "    desktop.methods['GetVersion'] = 'wrong-version'\n"
        fake_source += "execfile(" + repr(str(query)) + ", {'oDesktop': desktop})\n"
        fake_source += "if os.environ.get('FAKE_WRONG_VERSION'):\n"
        fake_source += "    assert calls == [('desktop', 'GetVersion', ())]\n"
        fake_source += "print('FAKE_DESKTOP_WIRE_OK')\n"
        runner.write_text(fake_source, encoding="utf-8")
        for wrong in (False, True):
            if self.result_path.exists():
                self.result_path.unlink()
            environment = dict(os.environ, **self.environment)
            if wrong:
                environment["FAKE_WRONG_VERSION"] = "1"
            completed = subprocess.run([ipy, "-B", str(runner)], env=environment, capture_output=True,
                                       timeout=30, check=False)
            self.assertEqual(completed.returncode, 0, completed.stderr.decode("utf-8", errors="replace"))
            self.assertIn(b"FAKE_DESKTOP_WIRE_OK", completed.stdout)
            result_bytes = self.result_path.read_bytes()
            self.assertFalse(result_bytes.startswith(b"\xef\xbb\xbf"))
            self.assertLessEqual(len(result_bytes), self.request["max_json_bytes"])
            self.assertFalse((self.root / "result.json.tmp").exists())
            result = json.loads(result_bytes)
            self.assertEqual(result["status"], "error" if wrong else "captured")
            self.assertEqual(result["schema"], "mcphub.hfss.getter_result.v1")


if __name__ == "__main__":
    unittest.main()
