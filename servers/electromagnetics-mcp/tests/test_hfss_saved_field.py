from __future__ import annotations

import hashlib
import json
from decimal import Decimal
from pathlib import Path
from types import SimpleNamespace

import pytest
from mcp.server.fastmcp.exceptions import ToolError
from pydantic import ValidationError

from mcphub_em_mcp import hfss
from mcphub_em_mcp import hfss_saved_field as field
from mcphub_em_mcp import hfss_saved_field_getters as getters
from mcphub_em_mcp import hfss_saved_source_query as query
from mcphub_em_mcp.strict_fastmcp import strict_fastmcp
from mcphub_em_mcp.windows_path_identity import PathIdentityFailure


def _new_request(root: Path, *, field_kind: str, changed_result: bool = False) -> field.HfssSavedFieldRequest:
    project = root / "field.aedt"
    project.write_bytes(b"saved opaque project")
    results = root / "field.aedtresults" / "design.results"
    results.mkdir(parents=True)
    (results / "mesh.ngmesh").write_bytes(b"opaque native mesh witness")
    (results / "fields.dat").write_bytes(b"complex retained result")
    def h(data):
        return hashlib.sha256(data).hexdigest()
    return field.HfssSavedFieldRequest(
        allow_solve=False, project_path=str(project), expected_project_sha256=h(project.read_bytes()),
        mesh_member="design.results/mesh.ngmesh", expected_results_members={
            "design.results/mesh.ngmesh": h((results / "mesh.ngmesh").read_bytes()),
            "design.results/fields.dat": h(
                b"wrong" if changed_result else (results / "fields.dat").read_bytes(),
            ),
        },
        design="D", setup="Setup", solution="Setup : LastAdaptive", expected_nominal_variation="",
        expected_source_contexts=["feed1"], expected_model_unit="mm", expected_aedt_release="2021 R2",
        coordinate_unit="mm", field=field_kind, frequency_hz=3e9, timeout_s=30,
        points=[field.HfssSavedFieldPoint(id="s1", body="dielectric", xyz=[4.0, 2.0, 0.25])],
    )


@pytest.mark.parametrize(
    ("raw", "expected"),
    [
        ("9100000000", "9100000000"),
        ("9100000000.125", "9100000000.125"),
        ("9.1 GHz", "9100000000"),
        ("9.1e3MHz", "9100000000"),
        ("9100000000Hz\n", None),
        ("9100000000 MHz+1", None),
        ("0", None),
        ("NaN", None),
        (9100000000, None),
    ],
)
def test_native_aedt_frequency_requires_a_positive_decimal_hz_quantity(raw, expected):
    native = {"unicode": str}
    exec(getters._CAPTURE, native)
    if expected is None:
        with pytest.raises(native["FieldRefusal"], match="frequency_unqualified"):
            native["frequency_hz"](raw)
    else:
        assert native["frequency_hz"](raw) == Decimal(expected)


def test_empty_source_context_is_explicit_and_required(tmp_path):
    request = _new_request(tmp_path, field_kind="E").model_dump()
    request["expected_source_contexts"] = []
    assert field.HfssSavedFieldRequest.model_validate(request).expected_source_contexts == []
    request.pop("expected_source_contexts")
    with pytest.raises(ValidationError, match="expected_source_contexts"):
        field.HfssSavedFieldRequest.model_validate(request)


@pytest.mark.parametrize("field_kind", ("E", "H"))
@pytest.mark.parametrize(
    "fault", (
        "none", "source", "frequency", "geometry", "echo_ulp", "close", "switched",
        "native_metadata", "context_mismatch", "malformed_context",
    ),
)
def test_owned_saved_field_query_no_aedt(tmp_path, monkeypatch, field_kind, fault):
    temp = tmp_path / "stage"
    temp.mkdir()
    request = _new_request(tmp_path, field_kind=field_kind, changed_result=fault == "source")
    measured_metadata = fault in {"native_metadata", "context_mismatch", "malformed_context"}
    if measured_metadata:
        request = field.HfssSavedFieldRequest.model_validate({
            **request.model_dump(),
            "frequency_hz": 9.1e9,
            "expected_source_contexts": ["WP1", "WP2"] if fault == "context_mismatch" else [],
        })
    original_reader = field.snapshot_source_file

    def read_original(path, *, maximum):
        if Path(path).is_relative_to(temp):
            raise PathIdentityFailure("source_volume_unproved")
        return original_reader(path, maximum=maximum)

    monkeypatch.setattr(field, "snapshot_source_file", read_original)
    monkeypatch.setattr(query.tempfile, "gettempdir", lambda: str(temp))
    monkeypatch.setattr(query, "_select_aedt", lambda: (tmp_path / "fake.exe", "2021.2.0", ("image",)))
    monkeypatch.setattr(query, "_selected_aedt_unchanged", lambda *args: True)
    calls = []

    def fake_child(_exe, script, *, workspace, **_kwargs):
        calls.append(script.name)
        if script.name == "sentinel.py":
            row = {"schema": "mcphub.hfss.sentinel.v1", "version": "2021.2.0"}
        else:
            private = json.loads((workspace / "request.json").read_bytes())
            assert private["field"] == field_kind
            assert private["solution"] == "Setup : LastAdaptive"
            copied_fields = workspace / "field.aedtresults/design.results/fields.dat"
            assert copied_fields.read_bytes() == b"complex retained result"
            with pytest.raises(PermissionError):
                copied_fields.write_bytes(b"must remain bound while the simulated child runs")
            command = script.read_text(encoding="utf-8")
            assert "reporter.ExportToFile" in command and "Analyze(" not in command
            def export(output, points, solution, intrinsic, include_points):
                assert solution == "Setup : LastAdaptive"
                hz = "9100000000.0" if measured_metadata else "3000000000.0"
                assert intrinsic == ["Freq:=", hz + "Hz", "Phase:=", "0deg"]
                assert include_points is True
                assert Path(points).read_text().splitlines() == ["Unit=mm", "4.0 2.0 0.25"]
                x = {"geometry": "3.9999999999999998e-06", "echo_ulp": "0.004000000000000001"}
                first = x.get(fault, "4.0000000000000001e-03")
                label = {"E": "H", "H": "E"}[field_kind] if fault == "switched" else field_kind
                Path(output).write_text(
                    f'Complex Vector data "<{label}x,{label}y,{label}z>"\n'
                    f"{first} 2.0000000000000000e-03 2.5000000000000001e-04 1 4 2 5 3 6\n",
                    encoding="ascii",
                )

            fields = SimpleNamespace(
                CalcStack=lambda action: calls.append(action),
                EnterQty=lambda quantity: calls.append(quantity),
                ExportToFile=export,
            )
            def bodies(position):
                assert position == [
                    "NAME:Parameters", "XPosition:=", "4.0mm", "YPosition:=", "2.0mm",
                    "ZPosition:=", "0.25mm",
                ]
                return ["dielectric"]

            geometry = SimpleNamespace(
                GetModelUnits=lambda: "mm",
                GetActiveCoordinateSystem=lambda: "Global",
                GetBodyNamesByPosition=bodies,
            )
            analysis = SimpleNamespace(GetSetups=lambda: ["Setup"])
            source_contexts = [] if measured_metadata else ["feed1"]
            solutions = SimpleNamespace(
                GetAvailableVariations=lambda _: [""],
                HasFields=lambda *_: 1,
                GetSolveRangeInfo=lambda *_: (
                    ["9100000000"] if measured_metadata else ["3.1GHz" if fault == "frequency" else "3GHz"]
                ),
                GetSourceContexts=lambda: "" if fault == "malformed_context" else source_contexts,
                GetAllSources=lambda: ["WP1", "WP2"],
            )
            modules = {"AnalysisSetup": analysis, "Solutions": solutions, "FieldsReporter": fields}
            design = SimpleNamespace(
                GetName=lambda: "D",
                GetNominalVariation=lambda: "",
                GetModule=modules.__getitem__,
                SetActiveEditor=lambda _: geometry,
            )
            project = SimpleNamespace(GetName=lambda: "owned_project", SetActiveDesign=lambda _: design)

            def close(name):
                calls.append("closed:" + name)
                if fault == "close":
                    raise OSError("private-payload-canary")

            desktop = SimpleNamespace(
                GetVersion=lambda: "2021.2.0",
                OpenProject=lambda path: project if Path(path) == workspace / "field.aedt" else None,
                CloseProject=close,
            )
            for key, value in _kwargs["environ"].items():
                monkeypatch.setenv(key, value)
            # Execute the generated file wire against an in-process fake desktop.
            exec(compile(command, str(script), "exec"), {"oDesktop": desktop, "unicode": str})
            row = json.loads((workspace / "result.json").read_bytes())
        return SimpleNamespace(result_bytes=json.dumps(row).encode(), active_processes=0)

    monkeypatch.setattr(query, "run_aedt_query_script", fake_child)
    result = field.query_saved_field(request)
    assert not list(temp.iterdir())
    if fault == "source":
        assert calls == []
        assert result["failure"]["id"] == "hfss_saved_field.results_digest_mismatch"
    elif fault in {"frequency", "geometry", "echo_ulp"}:
        assert calls[:2] == ["sentinel.py", "query.py"]
        assert calls[-1] == "closed:owned_project"
        if fault == "frequency":
            assert field_kind not in calls
        label = "geometry" if fault == "echo_ulp" else fault
        assert result["failure"]["id"] == f"hfss_saved_field.{label}_unqualified"
    elif fault in {"context_mismatch", "malformed_context"}:
        assert result["failure"]["id"] == "hfss_saved_field.source_context_unqualified"
        assert field_kind not in calls
    elif fault == "switched":
        assert result["failure"]["id"] == "hfss_saved_field.field_unqualified"
        assert "samples" not in result
    elif fault == "close":
        assert calls[-1] == "closed:owned_project"
        assert result["failure"]["id"] == "hfss_saved_field.project_close_unproved"
        assert "private-payload-canary" not in json.dumps(result)
    else:
        assert calls == ["sentinel.py", "query.py", "clear", field_kind, "closed:owned_project"]
        assert result["field_unit"] == ("V/m" if field_kind == "E" else "A/m")
        assert result["samples"][0]["vector"] == [1, 2, 3, 4, 5, 6]
        assert result["samples"][0]["xyz"] == ["0.0040", "0.0020", "0.00025"]
        assert result["source_unchanged"] is True
        assert result["physical_complete"] is False
        assert result["source_contexts"] == ([] if measured_metadata else ["feed1"])
        assert result["port_mode"]["state"] == "unqualified"
    original_fields = tmp_path / "field.aedtresults/design.results/fields.dat"
    assert original_fields.read_bytes() == b"complex retained result"


@pytest.mark.asyncio
async def test_registration_requires_readiness_and_redacts_invalid_input(tmp_path, monkeypatch):
    request = _new_request(tmp_path, field_kind="E")
    server = strict_fastmcp("saved-field-fixture")
    assert not field.register_hfss_saved_field(server, verified_ready=lambda: False)
    assert "hfss_sample_saved_field" not in {item.name for item in await hfss.mcp.list_tools()}
    ready = True
    assert field.register_hfss_saved_field(server, verified_ready=lambda: ready)
    monster = str(tmp_path / "private.aedt")
    with pytest.raises(ToolError) as caught:
        await server.call_tool("hfss_sample_saved_field", {
            "request": {"project_path": monster, "allow_solve": True},
        })
    assert monster not in str(caught.value) and "invalid_request" in str(caught.value)
    monkeypatch.setattr(field, "query_saved_field", lambda *_: pytest.fail("readiness guard was bypassed"))
    ready = False
    result = await server.call_tool("hfss_sample_saved_field", {"request": request.model_dump()})
    assert result.isError and "not_ready" in result.content[0].text


@pytest.mark.parametrize("value", (0, True, None))
def test_explicit_no_solve_is_strict(tmp_path, value):
    request = _new_request(tmp_path, field_kind="E").model_dump()
    request["allow_solve"] = value
    with pytest.raises(ValidationError):
        field.HfssSavedFieldRequest.model_validate(request)
