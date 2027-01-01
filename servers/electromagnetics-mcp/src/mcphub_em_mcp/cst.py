from __future__ import annotations

import importlib
import json
import math
import os
import re
import secrets
import sys
import threading
import time
from collections.abc import Callable, Iterator
from contextlib import suppress
from pathlib import Path
from typing import Any

from mcp.types import CallToolResult, TextContent

from .contracts import (
    CSTTetOrder,
    ExclusiveUnitFloat,
    FrequencyRangeGHz,
    FrequencySamplesGHz,
    LicensePollSeconds,
    LicenseWaitSeconds,
    PassCount,
    PortModeChecks,
    PositiveFiniteFloat,
    SolveAction,
    SolveTimeoutSeconds,
    validate_solve_timeout,
)
from .cst_bundle import _copy_cst_bundle
from .cst_results import export_result_tree
from .cst_saved_field import (
    AllowSolveFalse,
    CoordinateUnit,
    MaxPoints,
    OptionalSha256,
    SavedFieldKind,
    SavedFieldPoints,
    SavedFieldRequestV1,
    SavedFieldResultRequestV1,
)
from .cst_saved_field_daemon_client_windows import (
    DaemonClientFailure,
    WindowsDaemonClient,
    inherited_daemon_client,
)
from .cst_saved_field_frontend_protocol import FRONTEND_SAFE_FAILURE_IDS
from .cst_saved_field_policy import (
    AuthoritySnapshot,
    PolicyFailure,
    WindowsPolicyPlatform,
    load_authority_snapshot,
)
from .jobs import JobContext, JobManager, solve_action, utc_now
from .provenance import artifact_record, export_generation, publish_latest_manifest, sha256_file, write_json
from .safety import existing_output_root, existing_project_file, require_confirmation, require_windows
from .slim import read_slim, write_surface_gmsh, write_volume_gmsh
from .strict_fastmcp import fix_tool_validation_error, publish_action_requirements, strict_fastmcp

mcp = strict_fastmcp(
    "mcphub-cst",
    instructions=(
        "Noninteractive CST jobs. cst_solve owns start/status/result/cancel/preflight; "
        "exporters consume one successful job_id and never solve again."
    ),
)
_jobs = JobManager("cst")


def _absolute_drive_path(path: Path) -> bool:
    return path.is_absolute() and re.fullmatch(r"[A-Za-z]:", path.drive) is not None


def _registered_cst_installs() -> Iterator[tuple[str, Path]]:
    import winreg

    uninstall = r"SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall"
    try:
        access = winreg.KEY_READ | winreg.KEY_WOW64_64KEY
        opened = winreg.OpenKey(winreg.HKEY_LOCAL_MACHINE, uninstall, 0, access)
    except OSError:
        return
    with opened as key:
        try:
            count = winreg.QueryInfoKey(key)[0]
        except OSError:
            return
        for index in range(count):
            try:
                with winreg.OpenKey(key, winreg.EnumKey(key, index)) as entry:
                    name, kind = winreg.QueryValueEx(entry, "DisplayName")
                    if kind != winreg.REG_SZ or not re.fullmatch(
                        r"CST Studio Suite \d+(?:\.\d+)*", name, re.I
                    ):
                        continue
                    publisher, kind = winreg.QueryValueEx(entry, "Publisher")
                    if kind != winreg.REG_SZ or publisher.casefold() != "dassault systemes":
                        continue
                    location, kind = winreg.QueryValueEx(entry, "InstallLocation")
                    if kind != winreg.REG_SZ:
                        continue
                    if _absolute_drive_path(Path(location)):
                        yield name, Path(location)
            except OSError:
                continue


def _cst_library(root: Path) -> Path | None:
    package = root / "AMD64" / "python_cst_libraries" / "cst"
    if not _absolute_drive_path(root) or not (root / "CST DESIGN ENVIRONMENT.exe").is_file():
        return None
    if not (package / "__init__.py").is_file():
        return None
    for module in ("interface", "results"):
        if not (package / f"{module}.py").is_file() and not (package / module / "__init__.py").is_file():
            return None
    library = package.parent.resolve(strict=True)
    return library if _absolute_drive_path(library) else None


def _cst_library_root() -> Path:
    require_windows()
    configured = os.environ.get("CST_INSTALL_ROOT", "").strip()
    if configured:
        library = _cst_library(Path(configured))
        if library is None:
            raise RuntimeError("CST_INSTALL_ROOT must identify a complete CST Studio Suite installation")
        return library

    candidates = list(_registered_cst_installs())
    for variable in ("ProgramW6432", "PROGRAMFILES"):
        directory = os.environ.get(variable, "").strip()
        if directory and _absolute_drive_path(Path(directory)):
            candidates.extend((root.name, root) for root in Path(directory).glob("CST Studio Suite *"))

    def version_key(candidate: tuple[str, Path]) -> tuple[tuple[int, ...], str]:
        name, root = candidate
        return tuple(int(value) for value in re.findall(r"\d+", name)), str(root).casefold()

    for _, root in sorted(candidates, key=version_key, reverse=True):
        try:
            library = _cst_library(root)
        except OSError:
            continue
        if library is not None:
            return library
    raise RuntimeError("CST Studio Suite Python libraries were not found")


_cst_import_lock = threading.RLock()


def _check_cst_origin(module: Any, package: Path) -> None:
    source = getattr(module, "__file__", None)
    if not source or not Path(source).resolve().is_relative_to(package):
        raise RuntimeError("CST installation changed or conflicts with loaded modules; restart the server")


def _cst_module(name: str) -> Any:
    with _cst_import_lock:
        library = _cst_library_root()
        package = library / "cst"
        for key in ("cst", name):
            if key in sys.modules:
                _check_cst_origin(sys.modules[key], package)
        if "cst" not in sys.modules and sys.path[:1] != [str(library)]:
            sys.path.insert(0, str(library))
        module = importlib.import_module(name)
        _check_cst_origin(module, package)
        return module


def _is_license_error(exc: BaseException) -> bool:
    text = str(exc).lower()
    return "license" in text or "licensed" in text


def _cst_version(environment: Any) -> str:
    for line in str(environment.version()).splitlines():
        clean = line.strip()
        if clean.lower().startswith("this is cst design environment"):
            return clean.removeprefix("This is ")
    raise RuntimeError("CST version response did not contain a product release line")


def _with_license_wait(ctx: JobContext, wait_s: float, poll_s: float, factory: Any) -> Any:
    deadline = time.monotonic() + wait_s
    while True:
        ctx.check()
        try:
            return factory()
        except Exception as exc:
            if not _is_license_error(exc):
                raise
            if wait_s <= 0 or time.monotonic() >= deadline:
                raise RuntimeError("cst_license_unavailable: configured license wait exhausted") from exc
            ctx.update("waiting_for_license", None)
            ctx.record.cancel_event.wait(min(poll_s, ctx.remaining(), max(0.0, deadline - time.monotonic())))


def _bool(value: bool) -> str:
    return "True" if value else "False"


def _settings_history(settings: dict[str, Any]) -> str:
    """Generate only typed, fixed-shape CST history; caller text is never executable."""

    samples = settings["frequency_samples_ghz"]
    frequency_range = settings["frequency_range_ghz"]
    range_min = format(frequency_range[0], ".17g")
    range_max = format(frequency_range[1], ".17g")
    lines = [
        f"Solver.FrequencyRange {range_min}, {range_max}",
        "With MeshSettings",
        '    .SetMeshType "Tet"',
        "End With",
        "With FDSolver",
        "    .Reset",
        '    .SetMethod "Tetrahedral", "Discrete samples only"',
        '    .Type "Direct"',
        f"    .AccuracyTet {settings['accuracy_tet']:.17g}",
        f'    .OrderTet "{settings["order_tet"]}"',
        "    .MixedOrderTet False",
        '    .Stimulation "All", "All"',
        f"    .SetPortMeshMatches3DMeshTet {_bool(settings['port_mesh_matches_3d'])}",
        "    .ForceRecalculateOldSamples True",
        "End With",
        "With MeshAdaption3D",
        '    .SetType "HighFrequencyTet"',
        '    .SetAdaptionStrategy "ExpertSystem"',
        f"    .MinPasses {settings['minimum_passes']}",
        f"    .MaxPasses {settings['maximum_passes']}",
        f"    .MaxDeltaS {settings['maximum_delta_s']:.17g}",
        "    .NumberOfDeltaSChecks 1",
        "    .EnableInnerSParameterAdaptation True",
        f"    .PropagationConstantAccuracy {settings['propagation_constant_accuracy']:.17g}",
        f"    .NumberOfPropConstChecks {settings['propagation_constant_checks']}",
        "    .EnablePortPropagationConstantAdaptation True",
        "End With",
        "With FDSolver",
        "    .MeshAdaptionTet True",
        '    .ResetSampleIntervals "all"',
    ]
    for sample in samples:
        text = format(sample, ".17g")
        adaptation = _bool(sample == settings["adaptation_frequency_ghz"])
        lines.append(f'    .AddSampleInterval {text}, {text}, 1, "Single", {adaptation}')
    lines.extend(["    .ForceRecalculateOldSamples True", "End With"])
    return "\n".join(lines)


def _open_owned_project(interface: Any, project_path: Path) -> tuple[Any, Any]:
    """Open through CST's reliable Project API and bind only its new DE process."""

    before = {int(pid) for pid in interface.running_design_environments()}
    project: Any = None
    try:
        project = interface.Project.open(project_path)
        after = {int(pid) for pid in interface.running_design_environments()}
        created = after - before
        if len(created) != 1:
            raise RuntimeError("CST Project.open did not create exactly one isolated Design Environment")
        environment = interface.DesignEnvironment.connect(created.pop())
        return project, environment
    except Exception:
        if project is not None:
            with suppress(Exception):
                project.close()
        after = {int(pid) for pid in interface.running_design_environments()}
        for pid in after - before:
            with suppress(Exception):
                interface.DesignEnvironment.connect(pid).close()
        raise


def _runner(
    project: Path,
    settings: dict[str, Any],
    license_wait_timeout_s: float,
    license_poll_s: float,
) -> Any:
    def run(ctx: JobContext) -> dict[str, Any]:
        ctx.update("copying_project", 0.05)
        project_copy = _copy_cst_bundle(project, ctx.output_dir)
        input_sha = sha256_file(project_copy)
        environment: Any = None
        cst_project: Any = None
        close_lock = threading.Lock()
        environment_closed = False
        finalizing = False

        def stop_environment() -> None:
            nonlocal environment_closed
            with close_lock:
                if not finalizing and not environment_closed:
                    environment_closed = ctx.cleanup("close CST design environment", environment.close)

        try:
            interface = _cst_module("cst.interface")
            cst_project, environment = _with_license_wait(
                ctx,
                license_wait_timeout_s,
                license_poll_s,
                lambda: _open_owned_project(interface, project_copy),
            )
            ctx.install_cancel(stop_environment)
            ctx.update("opening_project", 0.1)
            if cst_project.model3d is None:
                raise RuntimeError("CST project has no 3D model")
            ctx.update("configuring_solver", 0.15)
            cst_project.model3d.add_to_history(
                "mcphub: explicit solver and adaptation settings",
                _settings_history(settings),
            )
            cst_project.save(include_results=True)
            ctx.update("solving", None)
            # CST 2026 documents a generic RuntimeError from run_solver. Closing the design
            # environment does not identify the cause of that error as cancellation.
            cst_project.model3d.run_solver()
            ctx.check()
            ctx.update("saving_results", 0.9)
            cst_project.save(include_results=True)
            manifest = {
                "schema": "mcphub.cst.solve.v1",
                "solver": {"product": "CST Studio Suite", "version": _cst_version(environment)},
                "created_utc": ctx.record.created_utc,
                "completed_utc": utc_now(),
                "input": {"name": project.name, "sha256": input_sha},
                "project": {"path": project_copy.name, "sha256": sha256_file(project_copy)},
                "settings": settings,
                "determinism": {
                    "declared": False,
                    "reason": (
                        "CST tetrahedral meshing is order-dependent and exposes no server-controlled seed"
                    ),
                    "settings_command_order": "fixed by mcphub.cst.solve.v1",
                },
                "artifacts": [],
            }
            manifest_path = ctx.output_dir / "manifest.json"
            write_json(manifest_path, manifest)
            return {
                "manifest": artifact_record(manifest_path, ctx.output_dir, media_type="application/json"),
                "capabilities": {
                    "results": True,
                    "mesh": (project_copy.with_suffix("") / "Result" / "3d.slim").is_file(),
                    "mesh_source_format": "CST SLIM 1.4 verified converter",
                },
            }
        finally:
            ctx.remove_cancel(stop_environment)
            with close_lock:
                finalizing = True
                if not environment_closed:
                    if cst_project is not None:
                        ctx.cleanup("close CST project", cst_project.close)
                    if environment is not None:
                        ctx.cleanup("close CST design environment", environment.close)

    return run


@mcp.tool()
def cst_solve(
    action: SolveAction = "start",
    job_id: str | None = None,
    project_path: str | None = None,
    output_root: str | None = None,
    propagation_constant_accuracy: ExclusiveUnitFloat = 1e-5,
    propagation_constant_checks: PortModeChecks = 2,
    accuracy_tet: ExclusiveUnitFloat = 1e-10,
    order_tet: CSTTetOrder = "First",
    port_mesh_matches_3d: bool = True,
    maximum_passes: PassCount = 12,
    minimum_passes: PassCount = 3,
    maximum_delta_s: ExclusiveUnitFloat = 0.005,
    adaptation_frequency_ghz: PositiveFiniteFloat = 5.0,
    frequency_range_ghz: FrequencyRangeGHz | None = None,
    frequency_samples_ghz: FrequencySamplesGHz | None = None,
    timeout_s: SolveTimeoutSeconds = 21600,
    license_wait_timeout_s: LicenseWaitSeconds = 0,
    license_poll_s: LicensePollSeconds = 30,
    confirm: bool = False,
) -> dict[str, Any]:
    """Use start, status, result, cancel, or preflight; start/preflight require an explicit frequency grid."""
    normalized_action = action.strip().lower()
    if normalized_action not in {"start", "preflight"}:
        routed = solve_action(_jobs, normalized_action, job_id=job_id)
        if routed is not None:
            return routed
    validate_solve_timeout(timeout_s)
    if project_path is None or output_root is None:
        raise ValueError(f"project_path and output_root are required for action={normalized_action}")
    project = existing_project_file(project_path, (".cst",))
    root = existing_output_root(output_root)
    if not 0 < propagation_constant_accuracy < 1:
        raise ValueError(
            "propagation_constant_accuracy must be within (0,1); "
            "CST's historical 0.005 default is not silently used"
        )
    if not 1 <= propagation_constant_checks <= 20:
        raise ValueError("propagation_constant_checks must be within [1,20]")
    if not 0 < accuracy_tet < 1:
        raise ValueError("accuracy_tet must be within (0,1)")
    if order_tet not in {"First", "Second"}:
        raise ValueError("order_tet must be First or Second")
    if not 1 <= minimum_passes <= maximum_passes <= 100:
        raise ValueError("passes must satisfy 1 <= minimum_passes <= maximum_passes <= 100")
    if (
        not 0 < maximum_delta_s < 1
        or not math.isfinite(adaptation_frequency_ghz)
        or adaptation_frequency_ghz <= 0
    ):
        raise ValueError("invalid adaptation settings")
    frequency_range = frequency_range_ghz or []
    if (
        len(frequency_range) != 2
        or any(not math.isfinite(value) or value <= 0 for value in frequency_range)
        or frequency_range[0] >= frequency_range[1]
    ):
        raise ValueError("frequency_range_ghz must contain two positive increasing values")
    samples = sorted(frequency_samples_ghz or [])
    if (
        not samples
        or len(samples) > 10000
        or len(set(samples)) != len(samples)
        or any(not math.isfinite(value) or value <= 0 for value in samples)
    ):
        raise ValueError("frequency_samples_ghz must contain 1..10000 positive values")
    if samples[0] < frequency_range[0] or samples[-1] > frequency_range[1]:
        raise ValueError("frequency_samples_ghz values must be inside frequency_range_ghz")
    if adaptation_frequency_ghz not in samples:
        raise ValueError("frequency_samples_ghz must include adaptation_frequency_ghz")
    if not 0 <= license_wait_timeout_s <= 86400 or not 0.1 <= license_poll_s <= 3600:
        raise ValueError("invalid license wait configuration")
    settings = {
        "propagation_constant_accuracy": propagation_constant_accuracy,
        "propagation_constant_checks": propagation_constant_checks,
        "accuracy_tet": accuracy_tet,
        "order_tet": order_tet,
        "port_mesh_matches_3d": port_mesh_matches_3d,
        "maximum_passes": maximum_passes,
        "minimum_passes": minimum_passes,
        "maximum_delta_s": maximum_delta_s,
        "adaptation_frequency_ghz": adaptation_frequency_ghz,
        "frequency_range_ghz": frequency_range,
        "frequency_samples_ghz": samples,
    }
    if normalized_action == "preflight":
        return {
            "valid": True,
            "action": "preflight",
            "solver": "cst",
            "project": {"name": project.name, "suffix": project.suffix.lower()},
            "settings": settings,
        }
    require_confirmation(confirm, "starting a CST solve")
    return _jobs.start(
        project_path=project,
        output_root=root,
        settings=settings,
        timeout_s=timeout_s,
        runner=_runner(project, settings, license_wait_timeout_s, license_poll_s),
    )


publish_action_requirements(
    mcp,
    "cst_solve",
    routed_actions=("status", "result", "cancel"),
    routed_required=("job_id",),
    execution_required=(
        "project_path",
        "output_root",
        "frequency_range_ghz",
        "frequency_samples_ghz",
    ),
    non_nullable_execution_fields=("frequency_range_ghz", "frequency_samples_ghz"),
)


@mcp.tool()
def cst_export_mesh(job_id: str, coordinate_unit: str = "mm", adaptive_pass: int = -1) -> dict[str, Any]:
    """Export the completed CST volume and port meshes as machine-neutral Gmsh 2.2."""
    record = _jobs.successful(job_id)
    if adaptive_pass != -1:
        raise RuntimeError("cst_mesh_pass_unavailable: CST 2026 exposes only the retained final SLIM mesh")
    result_dir = (record.output_dir / record.project_path.stem / "Result").resolve()
    source = result_dir / "3d.slim"
    if not source.is_file():
        raise RuntimeError("cst_mesh_source_unavailable: solved project has no Result/3d.slim")
    mesh = read_slim(source)
    with export_generation(record.output_dir, prefix="cst_mesh_") as generation_dir:
        volume = generation_dir / "cst_volume_mesh.msh"
        write_volume_gmsh(volume, mesh, coordinate_unit)
        artifacts = [artifact_record(volume, record.output_dir, media_type="application/x-gmsh")]
        for index in range(1, 257):
            port_source = result_dir / f"Port{index}.slim"
            if not port_source.is_file():
                continue
            port_mesh = read_slim(port_source)
            port_output = generation_dir / f"cst_port_{index}_mesh.msh"
            write_surface_gmsh(port_output, port_mesh, coordinate_unit, f"port_{index}")
            artifacts.append(artifact_record(port_output, record.output_dir, media_type="application/x-gmsh"))
        manifest_path = generation_dir / "cst_mesh_manifest.json"
        base = json.loads((record.output_dir / "manifest.json").read_text(encoding="utf-8"))
        write_json(
            manifest_path,
            {
                "schema": "mcphub.cst.mesh.v1",
                "job_id": job_id,
                "created_utc": utc_now(),
                "solver": base["solver"],
                "project": base["project"],
                "settings": base["settings"],
                "mesh_hash": mesh.mesh_hash,
                "coordinate_unit": coordinate_unit,
                "numeric_precision": "%.17g",
                "source_format": (
                    "CST SLIM 1.4 binary_little_endian, verified fixed node/edge/triangle/tetrahedron schema"
                ),
                "source_sha256": sha256_file(source),
                "determinism": base["determinism"],
                "artifacts": artifacts,
            },
        )
        return {
            "job_id": job_id,
            "mesh_hash": mesh.mesh_hash,
            "artifacts": artifacts,
            "manifest": artifact_record(manifest_path, record.output_dir, media_type="application/json"),
        }


@mcp.tool()
def cst_export_results(job_id: str) -> dict[str, Any]:
    """Export full-precision S, port, and convergence result-tree data."""
    record = _jobs.successful(job_id)
    results = _cst_module("cst.results")
    project = record.output_dir / record.project_path.name
    module = results.ProjectFile(project).get_3d()
    manifest_path = record.output_dir / "cst_results_manifest.json"
    with export_generation(record.output_dir, prefix="cst_results_") as generation_dir:
        generation_manifest = generation_dir / manifest_path.name
        paths = export_result_tree(
            module,
            generation_dir,
            propagation_constant_accuracy=float(record.settings["propagation_constant_accuracy"]),
            propagation_constant_checks=int(record.settings["propagation_constant_checks"]),
        )
        artifacts = [artifact_record(path, record.output_dir, media_type="text/csv") for path in paths]
        base = json.loads((record.output_dir / "manifest.json").read_text(encoding="utf-8"))
        write_json(
            generation_manifest,
            {
                "schema": "mcphub.cst.results.v1",
                "job_id": job_id,
                "created_utc": utc_now(),
                "solver": base["solver"],
                "project": base["project"],
                "settings": base["settings"],
                "determinism": base["determinism"],
                "numeric_precision": "%.17g",
                "complex_convention": "separate real and imaginary columns",
                "gamma_unit": "rad_per_m",
                "renormalized_reference_ohm": 50.0,
                "artifacts": artifacts,
            },
        )
        manifest_record = artifact_record(
            generation_manifest, record.output_dir, media_type="application/json"
        )
        response = {"job_id": job_id, "artifacts": artifacts, "manifest": manifest_record}
        publish_latest_manifest(generation_manifest, manifest_path)
    return response


SAVED_FIELD_RESPONSE_MAX = 1_048_576


def _saved_field_error(failure_id: str) -> CallToolResult:
    if failure_id not in FRONTEND_SAFE_FAILURE_IDS:
        failure_id = "cst_saved_field.activation_failed"
    return CallToolResult(
        content=[TextContent(type="text", text=failure_id)],
        structuredContent=None,
        isError=True,
    )


def publish_saved_field_text(text: str) -> CallToolResult:
    if len(text.encode("utf-8")) > SAVED_FIELD_RESPONSE_MAX:
        return _saved_field_error("cst_saved_field.response_too_large")
    return CallToolResult(
        content=[TextContent(type="text", text=text)],
        structuredContent=None,
        isError=False,
    )


def _publish_saved_field_value(value: object) -> CallToolResult:
    if isinstance(value, CallToolResult):
        if value.structuredContent is not None or len(value.content) != 1:
            return _saved_field_error("cst_saved_field.broker_protocol_invalid")
        content = value.content[0]
        if not isinstance(content, TextContent):
            return _saved_field_error("cst_saved_field.broker_protocol_invalid")
        return publish_saved_field_text(content.text)
    if isinstance(value, str):
        return publish_saved_field_text(value)
    try:
        text = json.dumps(
            value,
            ensure_ascii=False,
            allow_nan=False,
            sort_keys=True,
            separators=(",", ":"),
        )
    except (TypeError, ValueError):
        return _saved_field_error("cst_saved_field.broker_protocol_invalid")
    return publish_saved_field_text(text)


SavedFieldInvoker = Callable[[SavedFieldRequestV1, object], object]


def _unavailable_saved_field_invoker(_request: SavedFieldRequestV1, _descriptor: object) -> CallToolResult:
    return _saved_field_error("cst_saved_field.cst_unavailable")


def _daemon_saved_field_invoker(client: WindowsDaemonClient) -> object:
    class DaemonInvoker:
        def invoke_authorized(
            self, request: SavedFieldRequestV1, snapshot: AuthoritySnapshot
        ) -> CallToolResult:
            descriptor = snapshot.authorize(request.project_bundle)
            body = request.model_dump(mode="json")
            del body["project_bundle"]
            response = client.invoke(entry_id=descriptor.entry_id, request=body)
            if not response.ok or response.text is None:
                return _saved_field_error(response.failure_id or "cst_saved_field.broker_protocol_invalid")
            return publish_saved_field_text(response.text)

    return DaemonInvoker()


def _inline_sampler_schema(server: Any) -> None:
    tool = server._tool_manager.get_tool("cst_sample_saved_field")  # noqa: SLF001
    if tool is None:
        raise RuntimeError("sampler registration failed")
    schema = tool.parameters
    definitions = schema.get("$defs", {})

    def dereference(value: object) -> object:
        if isinstance(value, dict):
            reference = value.get("$ref")
            if isinstance(reference, str) and reference.startswith("#/$defs/"):
                return dereference(definitions[reference.rsplit("/", 1)[1]])
            return {key: dereference(item) for key, item in value.items() if key != "$defs"}
        if isinstance(value, list):
            return [dereference(item) for item in value]
        return value

    tool.parameters = dereference(schema)  # type: ignore[assignment]


def _register_saved_field_tool(
    server: Any,
    snapshot: AuthoritySnapshot,
    invoker: SavedFieldInvoker | object,
) -> None:
    if server._tool_manager.get_tool("cst_sample_saved_field") is not None:  # noqa: SLF001
        raise RuntimeError("saved-field tool is already registered")

    @server.tool(name="cst_sample_saved_field")
    def cst_sample_saved_field(
        project_bundle: str,
        expected_project_sha256: OptionalSha256,
        field: SavedFieldKind,
        result: SavedFieldResultRequestV1,
        points: SavedFieldPoints,
        coordinate_unit: CoordinateUnit,
        allow_solve: AllowSolveFalse = False,
        max_points: MaxPoints = 256,
    ) -> CallToolResult:
        """Sample one retained CST field on an authorized disposable copy without solving."""
        request = SavedFieldRequestV1(
            project_bundle=project_bundle,
            expected_project_sha256=expected_project_sha256,
            field=field,
            result=result,
            points=points,
            coordinate_unit=coordinate_unit,
            allow_solve=allow_solve,
            max_points=max_points,
        )
        try:
            invoke_authorized = getattr(invoker, "invoke_authorized", None)
            if callable(invoke_authorized):
                return _publish_saved_field_value(invoke_authorized(request, snapshot))
            descriptor = snapshot.authorize(request.project_bundle)
            return _publish_saved_field_value(invoker(request, descriptor))
        except PolicyFailure as exc:
            return _saved_field_error(exc.failure_id)
        except DaemonClientFailure as exc:
            return _saved_field_error(exc.failure_id)
        except Exception:
            return _saved_field_error("cst_saved_field.activation_failed")

    fix_tool_validation_error(server, "cst_sample_saved_field")
    _inline_sampler_schema(server)


def _restart_authority_snapshot() -> AuthoritySnapshot | None:
    raw_path = os.environ.get("MCPHUB_EM_CST_SAVED_FIELD_POLICY")
    if not raw_path:
        return None
    try:
        result = load_authority_snapshot(raw_path, WindowsPolicyPlatform())
    except (OSError, PolicyFailure):
        return None
    return result.snapshot if result.enabled else None


def _compose_saved_field_tool(
    server: Any,
    snapshot: AuthoritySnapshot | None,
    daemon_client: WindowsDaemonClient | None,
) -> bool:
    """Apply the restart-loaded default-off composition decision exactly once."""

    if snapshot is None or daemon_client is None or not daemon_client.startup_ready():
        return False
    _register_saved_field_tool(
        server,
        snapshot,
        _daemon_saved_field_invoker(daemon_client),
    )
    return True


_saved_field_authority = _restart_authority_snapshot()
if _saved_field_authority is not None:
    _saved_field_daemon_client = inherited_daemon_client(
        correlation=lambda: secrets.token_hex(16),
        qpc_frequency=lambda: 1_000_000_000,
        qpc_counter=time.perf_counter_ns,
    )
    _compose_saved_field_tool(mcp, _saved_field_authority, _saved_field_daemon_client)


def main() -> None:
    mcp.run(transport="stdio")


if __name__ == "__main__":
    main()
