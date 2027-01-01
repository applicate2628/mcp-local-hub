import pytest
from mcp.server.fastmcp.exceptions import ToolError

from mcphub_em_mcp import cst, hfss
from mcphub_em_mcp.cst import mcp as cst_mcp
from mcphub_em_mcp.hfss import mcp as hfss_mcp


@pytest.mark.asyncio
@pytest.mark.parametrize(
    ("server", "expected"),
    [
        (
            hfss_mcp,
            {
                "hfss_solve",
                "hfss_export_mesh",
                "hfss_export_sparams",
                "hfss_port_info",
                "hfss_query_saved_source",
            },
        ),
        (cst_mcp, {"cst_solve", "cst_export_mesh", "cst_export_results"}),
    ],
)
async def test_tool_inventory_is_exact_mvp(server, expected: set[str]) -> None:
    tools = await server.list_tools()
    assert {tool.name for tool in tools} == expected


@pytest.mark.asyncio
async def test_solve_start_requires_positive_confirmation_after_validation(tmp_path) -> None:
    hfss_project = tmp_path / "model.aedt"
    hfss_project.write_bytes(b"fixture")
    cst_project = tmp_path / "model.cst"
    cst_project.write_bytes(b"fixture")
    with pytest.raises(ToolError, match="confirm=true"):
        await hfss_mcp.call_tool(
            "hfss_solve",
            {
                "action": "start",
                "project_path": str(hfss_project),
                "output_root": str(tmp_path),
                "confirm": False,
            },
        )
    with pytest.raises(ToolError, match="confirm=true"):
        await cst_mcp.call_tool(
            "cst_solve",
            {
                "action": "start",
                "project_path": str(cst_project),
                "output_root": str(tmp_path),
                "frequency_range_ghz": [1.0, 10.0],
                "frequency_samples_ghz": [1.0, 5.0, 10.0],
                "confirm": False,
            },
        )


@pytest.mark.asyncio
async def test_hfss_rejects_zero_adaptation_frequency(tmp_path) -> None:
    project = tmp_path / "model.aedt"
    project.write_bytes(b"fixture")
    with pytest.raises(ToolError, match="positive number"):
        await hfss_mcp.call_tool(
            "hfss_solve",
            {
                "project_path": str(project),
                "output_root": str(tmp_path),
                "adaptation_frequency": "0GHz",
                "confirm": True,
            },
        )


@pytest.mark.asyncio
@pytest.mark.parametrize(("solver", "suffix"), [(hfss, ".aedt"), (cst, ".cst")])
@pytest.mark.parametrize("action", ["preflight", "start"])
@pytest.mark.parametrize(("seconds", "valid"), [(0.5, False), (1, True), (604800, True), (604801, False)])
async def test_solve_timeout_bounds(tmp_path, monkeypatch, solver, suffix, action, seconds, valid):
    project = tmp_path / ("model" + suffix)
    project.write_bytes(b"fixture")
    submitted = []

    def start(**kwargs):
        submitted.append(kwargs["timeout_s"])
        return {"state": "queued"}

    monkeypatch.setattr(solver._jobs, "start", start)
    arguments = {
        "action": action,
        "project_path": str(project),
        "output_root": str(tmp_path),
        "timeout_s": seconds,
        "confirm": True,
    }
    if solver is cst:
        arguments.update(frequency_range_ghz=[1, 10], frequency_samples_ghz=[1, 5, 10])
    name = solver._jobs.solver + "_solve"
    if valid:
        await solver.mcp.call_tool(name, arguments)
    else:
        with pytest.raises(ToolError, match="timeout_s"):
            await solver.mcp.call_tool(name, arguments)
    assert submitted == ([seconds] if valid and action == "start" else [])
