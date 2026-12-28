"""Exercise the provider over MCP stdio against the actual ngspice solver."""

import argparse
import json
import math
import os
import runpy
import sys
from pathlib import Path
from tempfile import TemporaryDirectory

import anyio
from mcp import ClientSession, StdioServerParameters, stdio_client


DIRECTORY = Path(__file__).resolve().parent
EXAMPLES = DIRECTORY / "examples"


def assert_series(actual, expected):
    assert len(actual) == len(expected), (actual, expected)
    assert all(math.isclose(a, b, rel_tol=1e-7, abs_tol=1e-10) for a, b in zip(actual, expected)), actual


async def check_solver(workspace: Path, solver: Path) -> None:
    with TemporaryDirectory(prefix="provider-", dir=workspace) as directory:
        root = Path(directory)
        project = root / "project café λ"
        output = root / "output café λ"
        user = root / "user configuration"
        for path in (project, output, user):
            path.mkdir()
        config = root / "approved jobs.json"
        original = (EXAMPLES / "divider.cir").read_bytes()
        (project / "divider.cir").write_bytes(original)
        (project / "broken.cir").write_bytes(original.replace(b"R2 out 0 1k", b"R2 out 0 missing_resistor_value"))
        catalog = json.loads((EXAMPLES / "divider-jobs.json").read_text(encoding="utf-8"))
        catalog["jobs"]["broken"] = {**catalog["jobs"]["divider-op"], "netlist": "broken.cir"}
        catalog["jobs"]["outside"] = {**catalog["jobs"]["divider-op"], "netlist": "../outside.cir"}
        config.write_text(json.dumps(catalog), encoding="utf-8")
        params = StdioServerParameters(
            command=sys.executable,
            args=["-I", "-B", str(DIRECTORY / "server.py"), "--jobs", str(config)],
            cwd=workspace,
            encoding_error_handler="strict",
            env={
                "KICAD_MCP_PROJECT_DIR": str(project),
                "KICAD_MCP_READ_OUTPUT_DIR": str(output),
                "KICAD_MCP_NGSPICE_CLI": str(solver),
                "OTEL_SDK_DISABLED": "true",
                "SPICE_LIB_DIR": str(solver.parent.parent / "share" / "ngspice"),
                "PATH": str(solver.parent) + os.pathsep + os.environ.get("PATH", ""),
                "HOMEDRIVE": user.drive,
                "HOMEPATH": str(user)[len(user.drive):],
                **dict.fromkeys(("TEMP", "TMP", "USERPROFILE", "HOME", "APPDATA", "LOCALAPPDATA",
                                 "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME"), str(user)),
            },
        )
        project_before = {path.name: path.read_bytes() for path in project.iterdir()}
        async with stdio_client(params) as streams:
            async with ClientSession(*streams, read_timeout_seconds=60.0) as client:
                hello = await client.initialize()
                assert hello.server_info.name == "ngspice", hello
                assert hello.capabilities.resources is None and hello.capabilities.prompts is None, hello
                tools = (await client.list_tools()).tools
                assert [tool.name for tool in tools] == ["list_approved_jobs", "run_approved_job"], tools
                assert all(tool.input_schema["additionalProperties"] is False for tool in tools)
                listed = await client.call_tool("list_approved_jobs", {})
                assert not listed.is_error, listed
                assert [entry["job_id"] for entry in listed.structured_content["jobs"]] == sorted(catalog["jobs"])

                async def run(job_id):
                    reply = await client.call_tool("run_approved_job", {"job_id": job_id})
                    assert not reply.is_error, reply
                    payload = reply.structured_content
                    assert payload["job_id"] == job_id and payload["backend"] == "ngspice-cli", payload
                    assert not list(output.iterdir()), "temporary files remain after success"
                    return payload

                op = await run("divider-op")
                assert op["analysis"] == "operating-point" and op["x_label"] is None
                assert [trace["name"] for trace in op["traces"]] == ["in", "out"]
                assert_series([trace["values"][0] for trace in op["traces"]], [10, 5])

                ac = await run("divider-ac")
                assert ac["analysis"] == "ac" and ac["x_label"] == "frequency"
                assert_series([ac["x_values"][0], ac["x_values"][-1]], [10, 1000])
                assert_series(ac["traces"][0]["values"], [0.5] * len(ac["x_values"]))
                assert_series(ac["traces"][0]["phase_values"], [0] * len(ac["x_values"]))

                tran = await run("divider-transient")
                assert tran["analysis"] == "transient" and tran["x_label"] == "time"
                assert_series([tran["x_values"][0], tran["x_values"][-1]], [0, 0.001])
                assert_series(tran["traces"][0]["values"], [5] * len(tran["x_values"]))

                dc = await run("divider-dc")
                assert dc["analysis"] == "dc" and dc["x_label"] == "sweep"
                assert_series(dc["x_values"], [0, 5, 10])
                assert_series(dc["traces"][0]["values"], [0, 2.5, 5])

                for tool, arguments, code in (
                    ("list_approved_jobs", {"project": str(project)}, "invalid_arguments"),
                    ("run_approved_job", {}, "invalid_arguments"),
                    ("run_approved_job", {"job_id": "divider-op", "netlist": "outside.cir"}, "invalid_arguments"),
                    ("run_approved_job", {"job_id": "../divider.cir"}, "invalid_arguments"),
                    ("run_approved_job", {"job_id": "unknown"}, "job_not_approved"),
                    ("run_approved_job", {"job_id": "outside"}, "invalid_deck_path"),
                    ("run_approved_job", {"job_id": "broken"}, "solver_failed"),
                ):
                    failure = await client.call_tool(tool, arguments)
                    assert failure.is_error and failure.content[0].text.startswith(code + ":"), failure
                    assert str(root) not in failure.content[0].text
                    assert not list(output.iterdir()), "temporary files remain after failure"

                assert (await run("divider-op")) == op
        assert {path.name: path.read_bytes() for path in project.iterdir()} == project_before
        print("MCP stdio passed: operating point 10 V / 5 V, AC 0.5 V, transient 5 V, DC 0 / 2.5 / 5 V.")
        print("Unicode and spaces, failure recovery, unchanged project bytes and empty output confirmed.")


def check_boundaries(workspace: Path) -> None:
    server = runpy.run_path(str(DIRECTORY / "server.py"))
    budget = server["validate_budget"]
    job_error = server["JobError"]
    catalog = server["Catalog"].model_validate_json((EXAMPLES / "divider-jobs.json").read_bytes())
    try:
        budget(catalog.jobs["divider-transient"], 10)
    except job_error as exc:
        assert "max_result_points" in str(exc), exc
    else:
        raise AssertionError("oversized nominal transient was admitted")
    solver = server["ConfiguredNgspice"](workspace / "unavailable.exe", workspace)
    try:
        solver.resolve_cli()
    except job_error as exc:
        assert str(exc).startswith("solver_unavailable:"), exc
    else:
        raise AssertionError("an unavailable solver was accepted")
    long_result = server["JobList"](jobs=[server["JobInfo"](job_id="a" * (1024 * 1024), analysis="ac")])
    blocked = server["success"](long_result)
    assert blocked.is_error and blocked.content[0].text.startswith("response_too_large:"), blocked.is_error
    print("Sample and wire budgets and explicit missing-solver checks passed.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--workspace", type=Path, required=True)
    parser.add_argument("--solver", type=Path, required=True)
    args = parser.parse_args()
    assert args.workspace.is_absolute() and args.solver.is_absolute()
    os.environ["OTEL_SDK_DISABLED"] = "true"
    check_boundaries(args.workspace)
    anyio.run(check_solver, args.workspace, args.solver)
