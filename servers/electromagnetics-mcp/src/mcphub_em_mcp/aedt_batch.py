from __future__ import annotations

import os
import re
import subprocess
import threading
import time
from collections.abc import Mapping, Sequence
from contextlib import ExitStack
from pathlib import Path

from .aedt_discovery import aedt_candidates, file_product_version
from .jobs import JobCancelled, JobContext, JobTimedOut
from .safety import require_windows

CONFIGURE_SCRIPT = r"""# -*- coding: utf-8 -*-
import json
import os
import traceback
import ScriptEnv

project_path = os.environ["MCPHUB_HFSS_PROJECT"]
config_path = os.environ["MCPHUB_HFSS_CONFIG"]
result_path = os.environ["MCPHUB_HFSS_RESULT"]
result = {"status": "error"}
try:
    cfg = json.load(open(config_path, "r"))
    ScriptEnv.Initialize("Ansoft.ElectronicsDesktop")
    project = oDesktop.OpenProject(project_path)
    design = project.SetActiveDesign(cfg["design"]) if cfg.get("design") else project.GetActiveDesign()
    if design is None:
        raise RuntimeError("HFSS project has no active design")
    analysis = design.GetModule("AnalysisSetup")
    analysis.EditSetup(cfg["setup"], [
        "NAME:" + cfg["setup"],
        "Frequency:=", cfg["adaptation_frequency"],
        "MaxDeltaS:=", cfg["maximum_delta_s"],
        "MaximumPasses:=", cfg["maximum_passes"],
        "MinimumPasses:=", cfg["minimum_passes"],
        "MinimumConvergedPasses:=", cfg["minimum_converged_passes"],
        "BasisOrder:=", cfg["basis_order"],
        "DoMaterialLambda:=", cfg["do_material_lambda"],
    ])
    project.Save()
    result = {
        "status": "ok",
        "version": str(oDesktop.GetVersion()),
        "project": str(project.GetName()),
        "design": str(design.GetName()),
    }
except Exception:
    result = {"status": "error", "traceback": traceback.format_exc()}
    raise
finally:
    with open(result_path, "w") as handle:
        json.dump(result, handle, sort_keys=True)
    try:
        if "project" in globals() and project is not None:
            oDesktop.CloseProject(project.GetName())
    except Exception:
        pass
    try:
        oDesktop.QuitApplication()
    except Exception:
        pass
"""


EXPORT_SCRIPT = r"""# -*- coding: utf-8 -*-
import json
import os
import traceback
import ScriptEnv

project_path = os.environ["MCPHUB_HFSS_PROJECT"]
config_path = os.environ["MCPHUB_HFSS_CONFIG"]
result_path = os.environ["MCPHUB_HFSS_RESULT"]
result = {"status": "error"}
try:
    cfg = json.load(open(config_path, "r"))
    ScriptEnv.Initialize("Ansoft.ElectronicsDesktop")
    project = oDesktop.OpenProject(project_path)
    design = project.SetActiveDesign(cfg["design"]) if cfg.get("design") else project.GetActiveDesign()
    if design is None:
        raise RuntimeError("HFSS project has no active design")
    if cfg.get("convergence"):
        design.ExportConvergence(cfg["setup"], "", cfg["convergence"], True)
    if cfg.get("mesh_stats"):
        design.ExportMeshStats(cfg["setup"], "", cfg["mesh_stats"], True)
    if cfg.get("generalized") or cfg.get("renormalized"):
        solutions = design.GetModule("Solutions")
        solution = cfg["setup"] + ":" + cfg["sweep"]
        if cfg.get("generalized"):
            solutions.ExportNetworkData(
                "", [solution], 3, cfg["generalized"], ["All"], False,
                cfg["reference_ohm"], "S", -1, 1, 17, True, True, True)
        if cfg.get("renormalized"):
            solutions.ExportNetworkData(
                "", [solution], 3, cfg["renormalized"], ["All"], True,
                cfg["reference_ohm"], "S", -1, 1, 17, True, True, True)
    result = {
        "status": "ok",
        "version": str(oDesktop.GetVersion()),
        "project": str(project.GetName()),
        "design": str(design.GetName()),
    }
except Exception:
    result = {"status": "error", "traceback": traceback.format_exc()}
    raise
finally:
    with open(result_path, "w") as handle:
        json.dump(result, handle, sort_keys=True)
    try:
        if "project" in globals() and project is not None:
            oDesktop.CloseProject(project.GetName())
    except Exception:
        pass
    try:
        oDesktop.QuitApplication()
    except Exception:
        pass
"""


def find_ansysedt(environ: Mapping[str, str] | None = None) -> Path:
    require_windows()
    override, candidates = aedt_candidates(environ)
    if override:
        if candidates:
            return candidates[0]
        raise FileNotFoundError("MCPHUB_ANSYSEDT_EXE is not a regular ansysedt.exe")

    # Keep legacy installations without readable metadata behind versioned ones.
    regular = []
    for candidate in candidates:
        try:
            version = tuple(map(int, file_product_version(candidate).split(".")))
        except OSError:
            version = ()
        regular.append((version, candidate))
    if not regular:
        raise FileNotFoundError("Ansys Electronics Desktop executable was not found")
    return max(regular)[1]


def aedt_command(
    executable: Path,
    operation: str,
    target: Path,
    *,
    wait_for_license: bool = False,
) -> list[str]:
    if operation == "run_script":
        return [str(executable), "-features=beta", "-ng", "-RunScriptAndExit", str(target)]
    if operation == "batch_save":
        return [str(executable), "-ng", "-BatchSave", str(target)]
    if operation == "batch_solve":
        command = [str(executable), "-ng"]
        if wait_for_license:
            command.append("-WaitForLicense")
        return [*command, "-BatchSolve", str(target)]
    raise ValueError(f"unsupported AEDT operation: {operation}")


def batch_failure_code(text: str) -> str | None:
    lowered = text.lower()
    if "requires parasolid migration" in lowered or "created with acis geometry kernel" in lowered:
        return "hfss_project_kernel_migration_required"
    if "license" in lowered and any(word in lowered for word in ("unavailable", "not available", "failed")):
        return "hfss_license_unavailable"
    if re.search(r"(?im)^\s*(?:error|fatal)\b|call failed|batch solve failed", text):
        return "hfss_batch_failed"
    return None


# Retain the original handles when bounded teardown cannot verify exit.
_pending_processes: set[subprocess.Popen[bytes]] = set()
_pending_processes_lock = threading.Lock()

def _stop_process_handle(ctx: JobContext, process: subprocess.Popen[bytes]) -> bool:
    if process.poll() is None:
        ctx.cleanup("stop AEDT process", process.kill)
    return ctx.cleanup("wait for AEDT process exit", lambda: process.wait(timeout=15))


def terminate_process_tree(ctx: JobContext, process: subprocess.Popen[bytes]) -> bool:
    """Confirm a stop only when the owned tree stop succeeds and the original process exits."""
    if process.poll() is not None:
        return False
    system_root = Path(os.environ.get("SYSTEMROOT", r"C:\Windows"))
    taskkill = system_root / "System32" / "taskkill.exe"

    def stop_tree() -> None:
        stopped = subprocess.run(
            [str(taskkill), "/PID", str(process.pid), "/T", "/F"],
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            timeout=15,
            check=False,
            creationflags=getattr(subprocess, "CREATE_NO_WINDOW", 0),
        )
        if stopped.returncode != 0:
            raise RuntimeError(f"AEDT process tree stop exited with code {stopped.returncode}")

    confirmed = taskkill.is_file() and ctx.cleanup("stop AEDT process tree", stop_tree)
    reaped = _stop_process_handle(ctx, process)
    return confirmed and reaped


def run_aedt_process(
    ctx: JobContext,
    command: Sequence[str],
    *,
    stage: str,
    output_log: Path,
    environ: Mapping[str, str] | None = None,
) -> int:
    ctx.update(stage, None)
    creationflags = getattr(subprocess, "CREATE_NO_WINDOW", 0) | getattr(
        subprocess, "CREATE_NEW_PROCESS_GROUP", 0
    )
    merged_env = os.environ.copy()
    if environ is not None:
        merged_env.update(environ)
    with ExitStack() as launch_resources:
        with _pending_processes_lock:
            exited = {process for process in _pending_processes if process.poll() is not None}
            _pending_processes.difference_update(exited)
            if _pending_processes:
                raise RuntimeError(
                    "AEDT cannot start while an earlier owned process still has unconfirmed exit"
                )
            ctx.check()
            stream = launch_resources.enter_context(output_log.open("wb"))
            process = subprocess.Popen(
                list(command),
                cwd=ctx.output_dir,
                env=merged_env,
                stdin=subprocess.DEVNULL,
                stdout=stream,
                stderr=subprocess.STDOUT,
                creationflags=creationflags,
            )
        stop_lock = threading.Lock()
        interruption: JobCancelled | JobTimedOut | None = None
        stop_attempted = False

        def stop_for_request() -> None:
            nonlocal interruption, stop_attempted
            with stop_lock:
                cause = ctx.interruption()
                if cause is None or stop_attempted or process.poll() is not None:
                    return
                stop_attempted = True
                if terminate_process_tree(ctx, process):
                    interruption = cause

        try:
            ctx.install_cancel(stop_for_request)
            while True:
                if ctx.interruption() is not None:
                    stop_for_request()
                with stop_lock:
                    if interruption is not None:
                        raise interruption
                    returncode = process.poll()
                    if returncode is not None:
                        return returncode
                    if stop_attempted:
                        raise RuntimeError("AEDT process exit could not be confirmed after a stop request")
                time.sleep(min(0.2, max(0.01, ctx.remaining())))
        finally:
            ctx.remove_cancel(stop_for_request)
            with stop_lock:
                try:
                    if process.poll() is None:
                        if stop_attempted:
                            _stop_process_handle(ctx, process)
                        else:
                            terminate_process_tree(ctx, process)
                    elif not stop_attempted:
                        ctx.cleanup("wait for AEDT process exit", lambda: process.wait(timeout=5))
                finally:
                    with _pending_processes_lock:
                        if process.returncode is None:
                            _pending_processes.add(process)
