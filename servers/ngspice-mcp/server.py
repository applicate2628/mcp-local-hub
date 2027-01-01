"""Run operator-approved SPICE jobs over MCP stdio using the KiCad ngspice runner."""

import argparse
import json
import math
import os
import subprocess
from importlib.metadata import version
from importlib.util import find_spec
from pathlib import Path, PureWindowsPath
from tempfile import TemporaryDirectory
from typing import Annotated, Literal

import anyio
import mcp_types as types
from kicad_mcp.utils.ngspice import NgspiceRunner, SimulationResult
from mcp.server.lowlevel import Server
from mcp.server.stdio import stdio_server
from pydantic import BaseModel, ConfigDict, Field, FiniteFloat, ValidationError


JobId = Annotated[str, Field(pattern=r"^[A-Za-z0-9][A-Za-z0-9_-]*$")]
SpiceName = Annotated[str, Field(pattern=r"^[A-Za-z0-9_./#+-]+$")]
PositiveFloat = Annotated[FiniteFloat, Field(gt=0)]
PositiveInt = Annotated[int, Field(gt=0)]
Analysis = Literal["operating-point", "ac", "transient", "dc"]

# The Hub stdio host reads lines up to 1 MiB (internal/daemon/host.go).
HUB_RESPONSE_LINE_BYTES = 1024 * 1024
# Leave ten seconds of the Hub aggregator's 60 s deadline for file and protocol work.
SOLVER_TIMEOUT_SECONDS = 50


class StrictModel(BaseModel):
    model_config = ConfigDict(strict=True, extra="forbid")


class JobSettings(StrictModel):
    netlist: str
    probe_nets: Annotated[list[SpiceName], Field(min_length=1)]


class OperatingPoint(JobSettings):
    analysis: Literal["operating-point"]


class AC(JobSettings):
    analysis: Literal["ac"]
    start_freq_hz: PositiveFloat
    stop_freq_hz: PositiveFloat
    points_per_decade: PositiveInt


class Transient(JobSettings):
    analysis: Literal["transient"]
    stop_time_s: PositiveFloat
    step_time_s: PositiveFloat


class DC(JobSettings):
    analysis: Literal["dc"]
    source_ref: Annotated[str, Field(pattern=r"^[vV][A-Za-z0-9_./#+-]*$")]
    start_v: FiniteFloat
    stop_v: FiniteFloat
    step_v: FiniteFloat


Job = Annotated[OperatingPoint | AC | Transient | DC, Field(discriminator="analysis")]


class Catalog(StrictModel):
    max_result_points: PositiveInt
    jobs: dict[JobId, Job]


class ListArguments(StrictModel):
    pass


class RunArguments(StrictModel):
    job_id: JobId


class JobInfo(StrictModel):
    job_id: JobId
    analysis: Analysis


class JobList(StrictModel):
    jobs: list[JobInfo]


class Trace(StrictModel):
    name: SpiceName
    values: list[FiniteFloat]
    phase_values: list[FiniteFloat] | None


class JobResult(JobInfo):
    backend: Literal["ngspice-cli"]
    x_label: Literal["frequency", "time", "sweep"] | None
    x_values: list[FiniteFloat]
    traces: list[Trace]


class JobError(ValueError):
    """An actionable diagnostic safe to expose across the MCP boundary."""


class ConfiguredNgspice(NgspiceRunner):
    """Keep upstream's execution and data handling, with no executable discovery fallback."""

    def __init__(self, executable: Path, project: Path):
        super().__init__(ngspice_cli=executable, cli_timeout=SOLVER_TIMEOUT_SECONDS, model_roots=(project,))
        self.executable = executable

    def resolve_cli(self) -> Path:
        try:
            if self.executable.resolve(strict=True) == self.executable and self.executable.is_file():
                return self.executable
        except FileNotFoundError as exc:
            raise JobError("solver_unavailable: the configured ngspice executable is missing.") from exc
        raise JobError("solver_unavailable: the configured ngspice executable is unavailable.")


def absolute_path(raw: str, label: str) -> Path:
    path = Path(raw)
    if not path.is_absolute():
        raise JobError(f"{label} must be an absolute path.")
    try:
        return path.resolve(strict=True)
    except (OSError, ValueError) as exc:
        raise JobError(f"{label} must identify an existing accessible path.") from exc


def resolve_netlist(project: Path, name: str) -> Path:
    windows = PureWindowsPath(name)
    relative = Path(name)
    if windows.anchor or relative.anchor or ".." in windows.parts or ":" in name or not relative.name:
        raise JobError("invalid_deck_path: the netlist must be project-relative.")
    candidate = (project / relative).resolve(strict=True)
    if not candidate.is_relative_to(project) or not candidate.is_file():
        raise JobError("invalid_deck_path: the netlist must be a file within the configured project.")
    return candidate


def validate_budget(job: Job, maximum: int) -> None:
    intervals = 0.0
    if isinstance(job, AC):
        if job.start_freq_hz >= job.stop_freq_hz:
            raise JobError("AC jobs require strictly increasing frequencies.")
        decades = math.log10(job.stop_freq_hz) - math.log10(job.start_freq_hz)
        if job.points_per_decade > maximum:
            raise JobError("AC points per decade exceed max_result_points.")
        intervals = decades * job.points_per_decade
    elif isinstance(job, Transient):
        if job.step_time_s > job.stop_time_s:
            raise JobError("Transient jobs require a step no greater than the stop time.")
        intervals = job.stop_time_s / job.step_time_s
    elif isinstance(job, DC):
        voltage_span = job.stop_v - job.start_v
        if job.step_v == 0 or voltage_span == 0 or (job.step_v > 0) != (voltage_span > 0):
            raise JobError("DC jobs require a nonzero voltage step toward a distinct stop voltage.")
        intervals = voltage_span / job.step_v
    if not math.isfinite(intervals) or intervals > maximum - 1:
        raise JobError("The nominal sweep exceeds max_result_points.")
    if len({probe.casefold() for probe in job.probe_nets}) != len(job.probe_nets):
        raise JobError("Duplicate probe nodes are ambiguous.")


def summarize(job_id: str, job: Job, result: SimulationResult, maximum: int) -> JobResult:
    point_count = 1 if job.analysis == "operating-point" else len(result.x_values)
    if point_count > maximum:
        raise JobError("result_too_large: ngspice returned more than max_result_points.")
    expected_axis = {"operating-point": None, "ac": "frequency", "transient": "time", "dc": "sweep"}
    if result.analysis != job.analysis or result.x_label != expected_axis[job.analysis] or not point_count:
        raise JobError("invalid_result: ngspice omitted the expected analysis data.")
    traces = {trace.name.casefold(): trace for trace in result.traces}
    data = []
    for probe in job.probe_nets:
        trace = traces.get(probe.casefold())
        if trace is None or len(trace.values) != point_count or (
            job.analysis == "ac" and (trace.phase_values is None or len(trace.phase_values) != point_count)
        ):
            raise JobError("probe_data_missing: ngspice omitted an approved probe's data.")
        data.append(Trace(name=probe, values=trace.values, phase_values=trace.phase_values))
    return JobResult(
        job_id=job_id,
        analysis=result.analysis,
        backend=result.backend,
        x_label=result.x_label,
        x_values=result.x_values,
        traces=data,
    )


def error(message: str) -> types.CallToolResult:
    return types.CallToolResult(is_error=True, content=[types.TextContent(type="text", text=message)])


def success(result: StrictModel) -> types.CallToolResult:
    reply = types.CallToolResult(
        structured_content=result.model_dump(mode="json"),
        content=[types.TextContent(type="text", text=result.model_dump_json())],
    )
    # The Hub rewrites request IDs to signed 64-bit integers. Use the longest
    # possible ID so the SDK-serialized response and newline always fit.
    envelope = types.JSONRPCResponse(
        jsonrpc="2.0", id=-(2**63), result=reply.model_dump(mode="json", by_alias=True, exclude_unset=True)
    )
    line = envelope.model_dump_json(by_alias=True, exclude_unset=True)
    if len(line.encode("utf-8")) + 1 >= HUB_RESPONSE_LINE_BYTES:
        return error("response_too_large: the result exceeds the Hub stdio response line budget.")
    return reply


async def serve(catalog: Catalog, project: Path, output: Path, solver: Path) -> None:
    runner = ConfiguredNgspice(solver, project)
    active = anyio.Lock()
    list_tool = types.Tool(
        name="list_approved_jobs",
        description="List operator-approved ngspice jobs by ID and analysis.",
        input_schema=ListArguments.model_json_schema(),
        output_schema=JobList.model_json_schema(),
    )
    run_tool = types.Tool(
        name="run_approved_job",
        description="Run an approved ngspice job using its ID.",
        input_schema=RunArguments.model_json_schema(),
        output_schema=JobResult.model_json_schema(),
    )
    available = JobList(jobs=[JobInfo(job_id=name, analysis=job.analysis) for name, job in sorted(catalog.jobs.items())])
    run_analysis = {
        "operating-point": runner.run_operating_point,
        "ac": runner.run_ac_analysis,
        "transient": runner.run_transient_analysis,
        "dc": runner.run_dc_sweep,
    }

    def run_job(job_id: str, job: Job) -> JobResult:
        runner.resolve_cli()
        if project.resolve(strict=True) != project or output.resolve(strict=True) != output:
            raise JobError("directory_changed: the configured project or output directory has changed.")
        netlist = resolve_netlist(project, job.netlist)
        parameters = job.model_dump(exclude={"analysis", "netlist", "probe_nets"})
        with TemporaryDirectory(prefix="spice-job-", dir=output) as directory:
            result = run_analysis[job.analysis](netlist, Path(directory), job.probe_nets, **parameters)
            return summarize(job_id, job, result, catalog.max_result_points)

    async def list_tools(_context, _params):
        return types.ListToolsResult(tools=[list_tool, run_tool])

    async def call_tool(_context, params):
        arguments = params.arguments if params.arguments is not None else {}
        try:
            if params.name == list_tool.name:
                ListArguments.model_validate(arguments)
                return success(available)
            if params.name != run_tool.name:
                return error("unknown_tool: select a tool from tools/list.")
            job_id = RunArguments.model_validate(arguments).job_id
        except ValidationError:
            return error("invalid_arguments: list takes no arguments and run takes only an approved job ID.")
        job = catalog.jobs.get(job_id)
        if job is None:
            return error("job_not_approved: select an ID from list_approved_jobs.")
        try:
            active.acquire_nowait()
        except anyio.WouldBlock:
            return error("solver_busy: one ngspice job is already running.")
        try:
            # With AnyIO's default cancellation behavior the worker finishes and reaps
            # its subprocess before this handler releases its slot.
            return success(await anyio.to_thread.run_sync(run_job, job_id, job))
        except JobError as exc:
            return error(str(exc))
        except subprocess.TimeoutExpired:
            return error("solver_timeout: ngspice exceeded its execution deadline.")
        except FileNotFoundError:
            return error("file_unavailable: the configured deck, model, or runtime file is missing.")
        except OSError:
            return error("file_io_failed: the job could not read an input, run ngspice, or settle its temporary output.")
        except ValueError:
            return error("invalid_input_or_result: KiCad rejected the deck, model, or numeric data.")
        except RuntimeError:
            return error("solver_failed: ngspice failed or did not produce fresh data.")
        finally:
            active.release()

    server = Server("ngspice", version="1.0.0", on_list_tools=list_tools, on_call_tool=call_tool)
    async with stdio_server() as (read, write):
        await server.run(read, write, server.create_initialization_options())


def unique_fields(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise JobError("Duplicate fields or job IDs in the operator catalog.")
        result[key] = value
    return result


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--jobs", required=True, help="Absolute path to the private operator job catalog.")
    args = parser.parse_args()
    try:
        if version("kicad-mcp-pro") != "4.44.0" or find_spec("InSpice") is not None:
            raise JobError("Use the patched KiCad MCP Pro 4.44.0 environment without optional InSpice.")
        project = absolute_path(os.environ.get("KICAD_MCP_PROJECT_DIR", ""), "KICAD_MCP_PROJECT_DIR")
        output = absolute_path(os.environ.get("KICAD_MCP_READ_OUTPUT_DIR", ""), "KICAD_MCP_READ_OUTPUT_DIR")
        solver = absolute_path(os.environ.get("KICAD_MCP_NGSPICE_CLI", ""), "KICAD_MCP_NGSPICE_CLI")
        catalog_path = absolute_path(args.jobs, "--jobs")
        if not project.is_dir() or not output.is_dir():
            raise JobError("The configured project and private output directories must already exist.")
        if output.is_relative_to(project) or project.is_relative_to(output):
            raise JobError("The private output directory and project directory must be disjoint.")
        if not solver.is_file() or (os.name == "nt" and solver.suffix.casefold() != ".exe"):
            raise JobError("KICAD_MCP_NGSPICE_CLI must identify a native ngspice executable.")
        if solver.is_relative_to(project) or solver.is_relative_to(output):
            raise JobError("The executable must be installed outside the project and private output directories.")
        if catalog_path.is_relative_to(project) or catalog_path.is_relative_to(output):
            raise JobError("The private job catalog must be outside the project and solver output directories.")
        catalog = Catalog.model_validate(
            json.loads(catalog_path.read_text(encoding="utf-8-sig"), object_pairs_hook=unique_fields)
        )
        for job_id, job in catalog.jobs.items():
            try:
                validate_budget(job, catalog.max_result_points)
            except JobError as exc:
                raise JobError(f"Job {job_id}: {exc}") from exc
    except JobError as exc:
        parser.error(str(exc))
    except (json.JSONDecodeError, UnicodeError):
        parser.error("The operator job catalog must be valid UTF-8 JSON.")
    except ValidationError:
        parser.error("The operator job catalog does not match the analysis settings schema.")
    except OSError:
        parser.error("The operator job catalog could not be read.")
    anyio.run(serve, catalog, project, output, solver)


if __name__ == "__main__":
    main()
