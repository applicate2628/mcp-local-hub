"""Public source-only HFSS query contract; synthetic host tests, not AEDT evidence."""

from __future__ import annotations

import hashlib
import json
import os
import shutil
from contextlib import contextmanager
from pathlib import Path

import pytest
from mcp.server.fastmcp.exceptions import ToolError

from mcphub_em_mcp import hfss
from mcphub_em_mcp.strict_fastmcp import fix_tool_validation_error, strict_fastmcp


@pytest.fixture(autouse=True)
def private_workspace(tmp_path, monkeypatch):
    """Substitute only native directory creation; keep caller copy and cleanup real."""
    from mcphub_em_mcp import hfss_saved_source_query as query

    owners = []

    class Owned:
        def __init__(self, path: Path):
            self.path = path
            self.revalidations = 0
            self.deleted = False
            self.closed = False
            self.fail_delete = False

        def revalidate(self):
            self.revalidations += 1

        @contextmanager
        def held_read_leaf(self, name, *, maximum):
            path = self.path / name
            stat = path.stat()
            content = path.read_bytes()
            assert 0 < len(content) <= maximum
            yield (stat.st_dev, stat.st_ino), content

        def delete_tree(self, *, children_settled):
            assert children_settled is True
            if self.fail_delete:
                raise OSError("synthetic exact-tree delete failure")
            shutil.rmtree(self.path)
            self.deleted = True

        def close(self):
            self.closed = True

    def create(_parent, *, prefix):
        assert prefix == "hfss-source-query-"
        path = tmp_path / "private-workspace"
        path.mkdir()
        owner = Owned(path)
        owners.append(owner)
        return owner

    monkeypatch.setattr(query, "create_private_directory", create, raising=False)
    return owners


@pytest.mark.asyncio
async def test_hfss_preentry_schema_failure_has_its_own_id() -> None:
    """Catches CST's ID leaking into the HFSS request validation boundary."""
    server = strict_fastmcp("hfss-validation-test")

    @server.tool()
    def sample(purpose: str) -> str:
        return purpose

    fix_tool_validation_error(server, "sample", failure_id="hfss_query.invalid_request")
    with pytest.raises(ToolError, match="hfss_query.invalid_request"):
        await server._tool_manager.get_tool("sample").run({"purpose": "x", "mesh_pass": 999})


@pytest.mark.asyncio
@pytest.mark.parametrize("pass_value", [999, "latest"])
async def test_named_mesh_query_is_registered_with_exact_closed_request(pass_value) -> None:
    """Catches an absent tool or a request schema that silently accepts pass fields."""
    tool = hfss.mcp._tool_manager.get_tool("hfss_query_saved_source")
    assert tool is not None
    assert set(tool.parameters["properties"]) == {
        "purpose",
        "project_path",
        "expected_project_sha256",
        "mesh_artifact_path",
        "expected_mesh_artifact_sha256",
        "design",
        "setup",
        "expected_nominal_variation",
        "expected_aedt_release",
        "timeout_s",
    }
    assert set(tool.parameters["required"]) == set(tool.parameters["properties"])
    request = {key: "x" for key in tool.parameters["properties"]}
    request["mesh_pass"] = pass_value
    with pytest.raises(ToolError, match="hfss_query.invalid_request"):
        await tool.run(request)


def _request(tmp_path, *, mesh_name="alias_copy.ngmesh"):
    project = tmp_path / "example.aedt"
    mesh = tmp_path / mesh_name
    project.write_bytes(b"synthetic-project")
    mesh.write_bytes(b"synthetic-mesh")
    return {
        "purpose": "source_declarations",
        "project_path": str(project),
        "expected_project_sha256": hashlib.sha256(project.read_bytes()).hexdigest(),
        "mesh_artifact_path": str(mesh),
        "expected_mesh_artifact_sha256": hashlib.sha256(mesh.read_bytes()).hexdigest(),
        "design": "SyntheticDesign",
        "setup": "SyntheticSetup",
        "expected_nominal_variation": "X='0mm'",
        "expected_aedt_release": "2021 R2",
        "timeout_s": 30,
    }


def _observation(getter, value, *arguments):
    return {"getter": getter, "arguments": list(arguments), "state": "observed", "value": value}


def _captured_getter(observed):
    return {
        "schema": "mcphub.hfss.getter_result.v1",
        "status": "captured",
        "physical_complete": False,
        "identity": {
            "version": {"value": "2021.2.0"},
            "project": {"value": "Synthetic"},
            "design": {"value": "SyntheticDesign"},
            "setups": {"value": ["SyntheticSetup"]},
            "requested_setup": "SyntheticSetup",
            "nominal_variation": {"value": observed},
            "solution_type": {"value": "DrivenTerminal"},
        },
        "declarations": {
            "project_variables": {"inventory": _observation("Project.GetVariables", []), "values": []},
            "material_inventory": {"value": []},
            "materials": [],
            "object_groups": [],
            "objects": [],
            "boundary_inventory": {"value": []},
            "boundaries": [],
            "excitation_inventory": _observation("BoundarySetup.GetExcitations", []),
            "excitation_expansion": {"state": "unavailable", "reason": "pair_shape_requires_target_sample"},
        },
        "unresolved": {
            "mesh_body_roles": {"state": "unavailable", "reason": "no_authoritative_body_binding"},
            "surface_group_effective_laws": {"state": "unavailable", "reason": "no_surface_effective_oracle"},
            "evaluated_material_inputs": {"state": "unavailable", "reason": "no_verified_material_evaluator"},
            "terminal_actual_references": {"state": "unavailable", "reason": "no_resolved_reference_getter"},
            "saved_run_mesh_association": {"state": "unavailable", "reason": "no_verified_saved_run_binding"},
        },
    }


@pytest.mark.parametrize(
    ("vendor_value", "extra_row_field", "failure_id"),
    [
        (["NAME:entry", ["reference", "file:///private/vendor/table"]], False,
         "hfss_query.file_reference_unavailable"),
        (["NAME:entry", ["Q:fixture.tab"]], False, "hfss_query.file_reference_unavailable"),
        (["NAME:entry", ['pwl("q:fixture")']], False, "hfss_query.file_reference_unavailable"),
        (["NAME:entry", {"vendor_extension": "arbitrary raw map"}], False, "hfss_query.wire_invalid"),
        (["$width / $gap + sqrt(2)"], True, "hfss_query.wire_invalid"),
        (["NAME:entry", ["$width / $gap + sqrt(2)", "a /b/c", "X:=2mm", "Port:1", 1.25]], False, None),
    ],
)
def test_response_projects_only_approved_nested_declarations(vendor_value, extra_row_field, failure_id):
    from mcphub_em_mcp import hfss_saved_source_query as query

    variation = "X='0mm'"
    payload = _captured_getter(variation)
    row = {
        "name": "ceramic",
        "data": _observation("Material.GetData", vendor_value, "ceramic"),
        "properties": _observation("Material.GetProperties", ["permittivity"], "ceramic", True),
    }
    if extra_row_field:
        row["private_metadata"] = ["unapproved"]
    payload["declarations"]["materials"] = [row]

    def read():
        return query._accepted_getter(
            json.dumps(payload).encode(), version="2021.2.0",
            design="SyntheticDesign", setup="SyntheticSetup", variation=variation,
        )

    if failure_id is not None:
        with pytest.raises(query._QueryFailure) as caught:
            read()
        assert caught.value.failure_id == failure_id
        assert caught.value.stage == "getters"
        assert caught.value.cause is None
    else:
        assert read()["materials"] == {"state": "observed", "items": [row]}


def test_invalid_purpose_rejects_before_copy_or_launch(tmp_path, monkeypatch) -> None:
    """Catches a physical-completeness request leaking into source-only execution."""
    from mcphub_em_mcp import hfss_saved_source_query as query

    request = _request(tmp_path)
    request["purpose"] = "physical_complete"
    monkeypatch.setattr(query, "_select_aedt", lambda: pytest.fail("AEDT selector ran"))
    result = query.query_saved_source(**request)
    assert result == {
        "schema": "mcphub.hfss.saved_source.v1",
        "outcome": "rejected",
        "failure": {"id": "hfss_query.physical_oracle_unavailable", "stage": "admission"},
    }
    assert {path.name for path in tmp_path.iterdir()} == {"example.aedt", "alias_copy.ngmesh"}


@pytest.mark.parametrize(
    ("field", "value"),
    [
        ("expected_nominal_variation", None),
        ("expected_nominal_variation", 0),
        ("expected_nominal_variation", []),
        ("timeout_s", 1.5),
        ("timeout_s", 30.0),
        ("timeout_s", True),
        ("timeout_s", 0),
        ("timeout_s", 601),
        ("timeout_s", "30"),
    ],
)
def test_invalid_nominal_or_timeout_refuses_before_source_access(tmp_path, monkeypatch, field, value) -> None:
    from mcphub_em_mcp import hfss_saved_source_query as query

    request = _request(tmp_path)
    request[field] = value
    monkeypatch.setattr(query, "_validated_source", lambda *_args: pytest.fail("source accessed"))
    monkeypatch.setattr(query, "_select_aedt", lambda: pytest.fail("AEDT selected"))
    result = query.query_saved_source(**request)
    assert result == {
        "schema": "mcphub.hfss.saved_source.v1",
        "outcome": "rejected",
        "failure": {"id": "hfss_query.invalid_request", "stage": "admission"},
    }
    assert {path.name for path in tmp_path.iterdir()} == {"example.aedt", "alias_copy.ngmesh"}


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("field", "value"),
    [
        ("expected_nominal_variation", None),
        ("expected_nominal_variation", 0),
        ("expected_nominal_variation", []),
        ("timeout_s", 1.5),
        ("timeout_s", 30.0),
    ],
)
async def test_public_invalid_nominal_or_timeout_is_not_mcp_success(
    tmp_path, monkeypatch, field, value
) -> None:
    from mcphub_em_mcp import hfss_saved_source_query as query

    request = _request(tmp_path)
    request[field] = value
    monkeypatch.setattr(query, "_validated_source", lambda *_args: pytest.fail("source accessed"))
    try:
        result = await hfss.mcp.call_tool("hfss_query_saved_source", request)
    except ToolError as exc:
        assert "hfss_query.invalid_request" in str(exc)
    else:
        assert result.isError is True
        assert json.loads(result.content[0].text)["failure"] == {
            "id": "hfss_query.invalid_request",
            "stage": "admission",
        }
    assert {path.name for path in tmp_path.iterdir()} == {"example.aedt", "alias_copy.ngmesh"}


@pytest.mark.asyncio
async def test_public_omitted_nominal_rejects_before_source_access(tmp_path, monkeypatch) -> None:
    """Catches a missing selector being defaulted into a source query."""
    from mcphub_em_mcp import hfss_saved_source_query as query

    request = _request(tmp_path)
    del request["expected_nominal_variation"]
    monkeypatch.setattr(query, "_validated_source", lambda *_args: pytest.fail("source accessed"))
    with pytest.raises(ToolError, match="hfss_query.invalid_request"):
        await hfss.mcp._tool_manager.get_tool("hfss_query_saved_source").run(request)
    assert {path.name for path in tmp_path.iterdir()} == {"example.aedt", "alias_copy.ngmesh"}


@pytest.mark.parametrize("digest_key", ["expected_project_sha256", "expected_mesh_artifact_sha256"])
def test_wrong_source_digest_rejects_before_aedt_selection(tmp_path, monkeypatch, digest_key) -> None:
    """Catches a mismatched project or detached mesh silently reaching AEDT."""
    from mcphub_em_mcp import hfss_saved_source_query as query

    request = _request(tmp_path)
    request[digest_key] = "0" * 64
    monkeypatch.setattr(query, "_select_aedt", lambda: pytest.fail("AEDT selector ran"))
    result = query.query_saved_source(**request)
    assert result == {
        "schema": "mcphub.hfss.saved_source.v1",
        "outcome": "rejected",
        "failure": {"id": "hfss_query.hash_mismatch", "stage": "snapshot"},
    }
    assert (tmp_path / "example.aedt").read_bytes() == b"synthetic-project"
    assert (tmp_path / "alias_copy.ngmesh").read_bytes() == b"synthetic-mesh"


@pytest.mark.parametrize(
    ("reason", "failure_id"),
    [
        ("namespace", "hfss_query.source_invalid"),
        ("identity", "hfss_query.source_invalid"),
        ("open", "hfss_query.source_invalid"),
        ("limit", "hfss_query.source_invalid"),
        ("changed", "hfss_query.source_changed"),
    ],
)
def test_neutral_snapshot_failure_maps_before_copy_or_aedt(tmp_path, monkeypatch, reason, failure_id) -> None:
    """Catches a CST-dependent proof path or unmapped neutral refusal."""
    from mcphub_em_mcp import hfss_saved_source_query as query
    from mcphub_em_mcp.windows_path_identity import PathIdentityFailure

    request = _request(tmp_path)

    def fail_snapshot(_raw, *, maximum):
        assert maximum > 0
        raise PathIdentityFailure(reason)

    monkeypatch.setattr(query, "snapshot_source_file", fail_snapshot, raising=False)
    monkeypatch.setattr(query, "_select_aedt", lambda: pytest.fail("AEDT selector ran"))
    result = query.query_saved_source(**request)
    assert result == {
        "schema": "mcphub.hfss.saved_source.v1",
        "outcome": "rejected",
        "failure": {"id": failure_id, "stage": "snapshot"},
    }
    assert {path.name for path in tmp_path.iterdir()} == {"example.aedt", "alias_copy.ngmesh"}


@pytest.mark.parametrize("fault", ("changed_snapshot", "corrupt_private_copy"))
def test_snapshot_hash_or_private_copy_corruption_never_launches(
    tmp_path, monkeypatch, private_workspace, fault
) -> None:
    from mcphub_em_mcp import hfss_saved_source_query as query

    request = _request(tmp_path)
    original_snapshot = query.snapshot_source_file
    original_read = Path.read_bytes
    if fault == "changed_snapshot":
        def changed_snapshot(raw, *, maximum):
            if raw == request["project_path"]:
                return type("Snapshot", (), {"content": b"synthetic-project-drift"})()
            return original_snapshot(raw, maximum=maximum)

        monkeypatch.setattr(query, "snapshot_source_file", changed_snapshot)
    else:
        def corrupt_copy_read(path):
            if private_workspace and path == private_workspace[0].path / "example.aedt":
                return b"synthetic-corrupt-copy"
            return original_read(path)

        monkeypatch.setattr(Path, "read_bytes", corrupt_copy_read)
    monkeypatch.setattr(
        query, "_select_aedt", lambda: (tmp_path / "ansysedt.exe", "2021.2.0", "synthetic-id")
    )
    monkeypatch.setattr(query, "run_aedt_query_script", lambda *_a, **_k: pytest.fail("AEDT launched"))
    result = query.query_saved_source(**request)
    assert result == {
        "schema": "mcphub.hfss.saved_source.v1",
        "outcome": "rejected",
        "failure": {
            "id": "hfss_query.hash_mismatch" if fault == "changed_snapshot"
            else "hfss_query.source_changed",
            "stage": "snapshot",
        },
    }
    if fault == "changed_snapshot":
        assert private_workspace == []
    else:
        assert len(private_workspace) == 1
        assert private_workspace[0].deleted and private_workspace[0].closed
        assert not private_workspace[0].path.exists()
    assert original_read(tmp_path / "example.aedt") == b"synthetic-project"
    assert original_read(tmp_path / "alias_copy.ngmesh") == b"synthetic-mesh"
    assert {path.name for path in tmp_path.iterdir()} == {"example.aedt", "alias_copy.ngmesh"}


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("fault", "failure_id"),
    (
        ("source_volume_unproved", "hfss_query.source_invalid"),
        ("source_capability_unproved", "hfss_query.source_invalid"),
        ("source_identity_unproved", "hfss_query.source_invalid"),
        ("changed", "hfss_query.source_changed"),
        ("hash_mismatch", "hfss_query.hash_mismatch"),
    ),
)
async def test_public_source_refusal_hides_private_cause_and_never_copies(
    tmp_path, monkeypatch, private_workspace, caplog, fault, failure_id
) -> None:
    from mcphub_em_mcp import hfss_saved_source_query as query
    from mcphub_em_mcp.windows_path_identity import PathIdentityFailure

    request = _request(tmp_path)
    private_marker = "PRIVATE_PATH_GUID_SERIAL_MARKER"

    def fail_snapshot(_raw, *, maximum):
        assert maximum > 0
        if fault == "hash_mismatch":
            return type("Snapshot", (), {"content": private_marker.encode()})()
        raise PathIdentityFailure(fault) from OSError(private_marker)

    monkeypatch.setattr(query, "snapshot_source_file", fail_snapshot)
    monkeypatch.setattr(query, "_select_aedt", lambda: pytest.fail("AEDT selection ran"))
    monkeypatch.setattr(
        query, "create_private_directory", lambda *_a, **_k: pytest.fail("private copy attempted")
    )
    monkeypatch.setattr(query, "run_aedt_query_script", lambda *_a, **_k: pytest.fail("AEDT launched"))
    with caplog.at_level("DEBUG"):
        transport = await hfss.mcp.call_tool("hfss_query_saved_source", request)
    assert transport.isError is True
    response = transport.content[0].text
    assert json.loads(response) == {
        "schema": "mcphub.hfss.saved_source.v1",
        "outcome": "rejected",
        "failure": {"id": failure_id, "stage": "snapshot"},
    }
    assert private_marker not in response and private_marker not in caplog.text
    assert "Traceback" not in response and "Traceback" not in caplog.text
    assert private_workspace == []
    assert {path.name for path in tmp_path.iterdir()} == {"example.aedt", "alias_copy.ngmesh"}


@pytest.mark.asyncio
async def test_public_invalid_purpose_is_transport_error_without_source_access(tmp_path, monkeypatch) -> None:
    """Catches an error envelope returned as an MCP success."""
    from mcphub_em_mcp import hfss_saved_source_query as query

    request = _request(tmp_path)
    request["purpose"] = "physical_complete"
    monkeypatch.setattr(query, "_select_aedt", lambda: pytest.fail("AEDT selector ran"))
    result = await hfss.mcp.call_tool("hfss_query_saved_source", request)
    assert result.isError is True
    assert json.loads(result.content[0].text) == {
        "schema": "mcphub.hfss.saved_source.v1",
        "outcome": "rejected",
        "failure": {"id": "hfss_query.physical_oracle_unavailable", "stage": "admission"},
    }


@pytest.mark.asyncio
@pytest.mark.parametrize("mesh_name", ["alias_copy.ngmesh", "current.ngmesh", "unrelated.ngmesh"])
@pytest.mark.parametrize(
    ("selector", "observed", "public"),
    [
        ("X='0mm'", "X='0mm'", False),
        ("", "", False),
        ("", "", True),
        ("", "X='0mm'", True),
        ("X='0mm'", "", False),
        ("", None, False),
        (" ", " ", False),
        (" ", "", False),
    ],
)
async def test_named_mesh_source_exact_nominal_selector_and_no_pass_claim(
    tmp_path, monkeypatch, private_workspace, mesh_name, selector, observed, public
) -> None:
    """Catches an empty selector rejection, changed private value, or false declaration success."""
    from mcphub_em_mcp import hfss_saved_source_query as query

    request = _request(tmp_path, mesh_name=mesh_name)
    request["expected_nominal_variation"] = selector
    calls = []
    monkeypatch.setattr(
        query,
        "_select_aedt",
        lambda: (tmp_path / "ansysedt.exe", "2021.2.0", "synthetic-identity"),
    )
    monkeypatch.setattr(query, "_selected_aedt_unchanged", lambda *_: True)
    private = _captured_getter(observed)

    def run(_executable, script, *, workspace, workspace_owner, result_path, timeout_s, environ=None):
        assert workspace_owner is private_workspace[0]
        assert script.parent == workspace
        assert (workspace / "example.aedt").read_bytes() == b"synthetic-project"
        assert not any(path.suffix == ".ngmesh" for path in workspace.iterdir())
        assert timeout_s > 0
        calls.append(script.name)
        assert environ is not None
        assert environ["MCPHUB_HFSS_RESULT"] == str(result_path)
        if script.name == "sentinel.py":
            payload = {"schema": "mcphub.hfss.sentinel.v1", "version": "2021.2.0"}
        else:
            assert json.loads((workspace / "request.json").read_text(encoding="utf-8"))[
                "nominal_variation"
            ] == selector
            payload = private
        return type(
            "Settled",
            (),
            {"result_bytes": json.dumps(payload).encode(), "active_processes": 0, "exit_code": 0},
        )()

    monkeypatch.setattr(query, "run_aedt_query_script", run)
    if public:
        tool_result = await hfss.mcp.call_tool("hfss_query_saved_source", request)
        result = json.loads(tool_result.content[0].text)
        assert tool_result.isError is (selector != observed)
    else:
        result = query.query_saved_source(**request)
    if selector != observed:
        assert result == {
            "schema": "mcphub.hfss.saved_source.v1",
            "outcome": "rejected",
            "failure": {"id": "hfss_query.identity_mismatch", "stage": "getters"},
        }
        assert "declarations" not in result
        assert calls == ["sentinel.py", "query.py"]
        assert private_workspace[0].deleted and private_workspace[0].closed
        assert {path.name for path in tmp_path.iterdir()} == {"example.aedt", mesh_name}
        return
    assert result["outcome"] == "source_declarations"
    assert result["identity"]["nominal_variation"] == selector
    assert result["physical_complete"] is False
    assert result["identity"]["mesh_artifact"] == {
        "sha256": request["expected_mesh_artifact_sha256"],
        "bytes": len(b"synthetic-mesh"),
    }
    assert result["identity"]["mesh_association"] == {
        "state": "unavailable",
        "reason": "no_verified_saved_run_binding",
    }
    assert "mesh_pass" not in result["identity"]
    assert calls == ["sentinel.py", "query.py"]
    assert private_workspace[0].revalidations >= 2
    assert private_workspace[0].deleted and private_workspace[0].closed
    assert {path.name for path in tmp_path.iterdir()} == {"example.aedt", mesh_name}


def test_equal_byte_copy_swap_after_sentinel_refuses_before_open_project(
    tmp_path, monkeypatch, private_workspace
) -> None:
    from mcphub_em_mcp import hfss_saved_source_query as query

    request = _request(tmp_path)
    monkeypatch.setattr(
        query, "_select_aedt", lambda: (tmp_path / "ansysedt.exe", "2021.2.0", "synthetic-id")
    )
    monkeypatch.setattr(query, "_selected_aedt_unchanged", lambda *_: True)
    names = []

    def launch(_executable, script, *, workspace, **kwargs):
        names.append(script.name)
        assert script.name == "sentinel.py"
        copy = workspace / "example.aedt"
        replacement = workspace / "replacement.aedt"
        replacement.write_bytes(copy.read_bytes())
        assert replacement.stat().st_ino != copy.stat().st_ino
        replacement.replace(copy)
        payload = {"schema": "mcphub.hfss.sentinel.v1", "version": "2021.2.0"}
        return type("Settled", (), {"result_bytes": json.dumps(payload).encode(), "active_processes": 0})()

    monkeypatch.setattr(query, "run_aedt_query_script", launch)
    result = query.query_saved_source(**request)
    assert result == {
        "schema": "mcphub.hfss.saved_source.v1",
        "outcome": "rejected",
        "failure": {"id": "hfss_query.source_changed", "stage": "snapshot"},
    }
    assert names == ["sentinel.py"]
    assert private_workspace[0].deleted and private_workspace[0].closed


def test_private_workspace_refusal_precedes_copy_and_child(tmp_path, monkeypatch, private_workspace) -> None:
    """Catches a fallback to ordinary mkdir/mkdtemp after neutral custody refusal."""
    from mcphub_em_mcp import hfss_saved_source_query as query

    request = _request(tmp_path)
    monkeypatch.setattr(query, "_select_aedt", lambda: (tmp_path / "ansysedt.exe", "2021.2.0", "id"))
    monkeypatch.setattr(query, "_selected_aedt_unchanged", lambda *_: True)
    def refuse(*_args, **_kwargs):
        raise OSError("private proof refused")

    monkeypatch.setattr(query, "create_private_directory", refuse)
    launches = []

    def run(*_args, **_kwargs):
        launches.append(True)
        return type("Settled", (), {
            "result_bytes": b'{"schema":"mcphub.hfss.sentinel.v1","version":"2025.1.0"}',
            "active_processes": 0,
            "exit_code": 0,
        })()

    monkeypatch.setattr(query, "run_aedt_query_script", run)
    assert query.query_saved_source(**request) == {
        "schema": "mcphub.hfss.saved_source.v1",
        "outcome": "rejected",
        "failure": {"id": "hfss_query.workspace_unavailable", "stage": "snapshot"},
    }
    assert not private_workspace
    assert not launches
    assert {path.name for path in tmp_path.iterdir()} == {"example.aedt", "alias_copy.ngmesh"}


def test_private_workspace_cleanup_failure_overrides_prior_error(
    tmp_path, monkeypatch, private_workspace
) -> None:
    """Catches a retained project copy being reported only as a wrong release."""
    from mcphub_em_mcp import hfss_saved_source_query as query

    request = _request(tmp_path)
    monkeypatch.setattr(query, "_select_aedt", lambda: (tmp_path / "ansysedt.exe", "2021.2.0", "id"))
    monkeypatch.setattr(query, "_selected_aedt_unchanged", lambda *_: True)

    def run(_executable, script, **_kwargs):
        private_workspace[0].fail_delete = True
        return type("Settled", (), {
            "result_bytes": b'{"schema":"mcphub.hfss.sentinel.v1","version":"2025.1.0"}',
            "active_processes": 0,
            "exit_code": 0,
        })()

    monkeypatch.setattr(query, "run_aedt_query_script", run)
    try:
        assert query.query_saved_source(**request) == {
            "schema": "mcphub.hfss.saved_source.v1",
            "outcome": "rejected",
            "failure": {"id": "hfss_query.settlement_failed", "stage": "settlement"},
        }
        assert private_workspace[0].closed
        assert (private_workspace[0].path / "example.aedt").exists()
    finally:
        shutil.rmtree(private_workspace[0].path, ignore_errors=True)


def test_private_workspace_revalidation_refuses_before_launch(
    tmp_path, monkeypatch, private_workspace
) -> None:
    """Catches a changed held directory being mislabeled as an AEDT launch error."""
    from mcphub_em_mcp import hfss_saved_source_query as query

    request = _request(tmp_path)
    monkeypatch.setattr(query, "_select_aedt", lambda: (tmp_path / "ansysedt.exe", "2021.2.0", "id"))
    monkeypatch.setattr(query, "_selected_aedt_unchanged", lambda *_: True)
    create = query.create_private_directory

    def create_with_change(*args, **kwargs):
        owner = create(*args, **kwargs)
        revalidate = owner.revalidate

        def changed_after_copy():
            if owner.revalidations == 1:
                owner.revalidations += 1
                raise OSError("synthetic held identity changed")
            return revalidate()

        owner.revalidate = changed_after_copy
        return owner

    monkeypatch.setattr(query, "create_private_directory", create_with_change)
    monkeypatch.setattr(query, "run_aedt_query_script", lambda *_a, **_k: pytest.fail("AEDT launched"))
    assert query.query_saved_source(**request) == {
        "schema": "mcphub.hfss.saved_source.v1",
        "outcome": "rejected",
        "failure": {"id": "hfss_query.workspace_unavailable", "stage": "launch"},
    }
    assert private_workspace[0].deleted and private_workspace[0].closed


def test_sentinel_wrong_release_never_opens_project_copy(tmp_path, monkeypatch) -> None:
    """Catches a stale executable's runtime version being trusted from metadata alone."""
    from mcphub_em_mcp import hfss_saved_source_query as query

    request = _request(tmp_path)
    calls = []
    monkeypatch.setattr(
        query,
        "_select_aedt",
        lambda: (tmp_path / "ansysedt.exe", "2021.2.0", "synthetic-identity"),
    )
    monkeypatch.setattr(query, "_selected_aedt_unchanged", lambda *_: True)

    def run(_executable, script, **_kwargs):
        calls.append(script.name)
        assert script.name == "sentinel.py", "getter must not open a wrong-release project copy"
        return type(
            "Settled",
            (),
            {
                "result_bytes": b'{"schema":"mcphub.hfss.sentinel.v1","version":"2025.1.0"}',
                "active_processes": 0,
                "exit_code": 0,
            },
        )()

    monkeypatch.setattr(query, "run_aedt_query_script", run)
    assert query.query_saved_source(**request) == {
        "schema": "mcphub.hfss.saved_source.v1",
        "outcome": "rejected",
        "failure": {"id": "hfss_query.identity_mismatch", "stage": "launch"},
    }
    assert calls == ["sentinel.py"]


def test_expired_whole_call_deadline_never_launches_aedt(tmp_path, monkeypatch) -> None:
    """Catches a minimum positive child timeout replacing an already-expired budget."""
    from mcphub_em_mcp import hfss_saved_source_query as query

    request = _request(tmp_path)
    clock = iter((0.0, 100.0))
    monkeypatch.setattr(query.time, "monotonic", lambda: next(clock))
    monkeypatch.setattr(
        query,
        "_select_aedt",
        lambda: (tmp_path / "ansysedt.exe", "2021.2.0", "synthetic-identity"),
    )
    monkeypatch.setattr(query, "_selected_aedt_unchanged", lambda *_: True)
    monkeypatch.setattr(query, "run_aedt_query_script", lambda *_a, **_k: pytest.fail("AEDT launched"))
    assert query.query_saved_source(**request) == {
        "schema": "mcphub.hfss.saved_source.v1",
        "outcome": "rejected",
        "failure": {"id": "hfss_query.timeout", "stage": "launch"},
    }


def test_sentinel_write_failure_never_publishes_partial_result(tmp_path, monkeypatch) -> None:
    """Catches an incomplete no-project sentinel file looking committed."""
    from mcphub_em_mcp.hfss_saved_source_query import _SENTINEL

    result = tmp_path / "result.json"

    class Desktop:
        def GetVersion(self):
            return "2021.2.0"

    class FailedWriter:
        def __init__(self, descriptor):
            self.descriptor = descriptor

        def __enter__(self):
            return self

        def __exit__(self, *_args):
            os.close(self.descriptor)

        def write(self, _data):
            os.write(self.descriptor, b"partial")
            raise OSError("synthetic short write")

    with monkeypatch.context() as patch:
        patch.setenv("MCPHUB_HFSS_RESULT", str(result))
        patch.setattr(os, "fdopen", lambda descriptor, _mode: FailedWriter(descriptor))
        with pytest.raises(OSError, match="synthetic short write"):
            exec(_SENTINEL, {"oDesktop": Desktop()})
    assert not result.exists()
    assert list(tmp_path.iterdir()) == []


def test_sentinel_commits_one_version_record_without_overwrite(tmp_path, monkeypatch) -> None:
    """Catches a missing, stale, or overwritten no-project version receipt."""
    from mcphub_em_mcp.hfss_saved_source_query import _SENTINEL

    result = tmp_path / "result.json"

    class Desktop:
        def GetVersion(self):
            return "2021.2.0"

    monkeypatch.setenv("MCPHUB_HFSS_RESULT", str(result))
    exec(_SENTINEL, {"oDesktop": Desktop()})
    first = result.read_bytes()
    record = json.loads(first)
    assert record["schema"] == "mcphub.hfss.sentinel.v1"
    assert record["version"] == "2021.2.0"
    assert type(record["python"]) is str and record["python"]
    with pytest.raises(FileExistsError):
        exec(_SENTINEL, {"oDesktop": Desktop()})
    assert result.read_bytes() == first
    assert not (tmp_path / "result.json.tmp").exists()
