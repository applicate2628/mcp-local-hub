from __future__ import annotations

import csv
import sys
from contextlib import nullcontext
from types import SimpleNamespace

import pytest

from mcphub_em_mcp import cst
from mcphub_em_mcp.cst import _cst_version, _settings_history, cst_solve
from mcphub_em_mcp.cst_results import (
    CONVERGENCE_PATHS,
    PORT_PATHS,
    PORTMODE_PROGRESSION_PATH,
    REFERENCE_PATHS,
    S_PATHS,
    export_result_tree,
)


class _Environment:
    def version(self) -> str:
        return (
            "This is CST DESIGN ENVIRONMENT 2026.2 Release\n"
            "Using install path: X:/machine/local/\nAccess is denied.\n"
        )


def test_cst_version_excludes_machine_path_and_noise() -> None:
    assert _cst_version(_Environment()) == "CST DESIGN ENVIRONMENT 2026.2 Release"


def test_cst_history_uses_explicit_precision_and_fixed_command_shape() -> None:
    history = _settings_history(
        {
            "adaptation_frequency_ghz": 5.0,
            "frequency_range_ghz": [1.0, 20.0],
            "frequency_samples_ghz": [1.0, 20.0],
            "minimum_passes": 3,
            "maximum_passes": 12,
            "maximum_delta_s": 0.005,
            "propagation_constant_accuracy": 1e-5,
            "propagation_constant_checks": 2,
            "accuracy_tet": 1e-10,
            "order_tet": "First",
            "port_mesh_matches_3d": True,
        }
    )
    assert ".PropagationConstantAccuracy 1.0000000000000001e-05" in history
    assert ".MaxDeltaS 0.0050000000000000001" in history
    assert ".SetPortMeshMatches3DMeshTet True" in history
    assert "Solver.FrequencyRange 1, 20" in history
    assert history.index("Solver.FrequencyRange") < history.index("With FDSolver")
    assert '.SetMethod "Tetrahedral", "Discrete samples only"' in history
    assert '.AddSampleInterval 1, 1, 1, "Single", False' in history
    assert '.AddSampleInterval 20, 20, 1, "Single", False' in history
    assert "@" not in history


def test_cst_history_marks_only_explicit_adaptation_frequency() -> None:
    history = _settings_history(
        {
            "adaptation_frequency_ghz": 5.0,
            "frequency_range_ghz": [1.0, 20.0],
            "frequency_samples_ghz": [1.0, 5.0, 20.0],
            "minimum_passes": 3,
            "maximum_passes": 12,
            "maximum_delta_s": 0.005,
            "propagation_constant_accuracy": 1e-5,
            "propagation_constant_checks": 2,
            "accuracy_tet": 1e-10,
            "order_tet": "First",
            "port_mesh_matches_3d": True,
        }
    )
    assert history.count(', "Single", True') == 1
    assert '.AddSampleInterval 5, 5, 1, "Single", True' in history


def test_cst_solve_rejects_missing_frequency_range(tmp_path) -> None:
    project = tmp_path / "model.cst"
    project.write_bytes(b"fixture")
    with pytest.raises(ValueError, match="frequency_range_ghz"):
        cst_solve(
            project_path=str(project),
            output_root=str(tmp_path),
            adaptation_frequency_ghz=5.0,
            frequency_samples_ghz=[5.0],
            confirm=True,
        )


def test_cst_solve_rejects_samples_outside_frequency_range(tmp_path) -> None:
    project = tmp_path / "model.cst"
    project.write_bytes(b"fixture")
    with pytest.raises(ValueError, match="inside frequency_range_ghz"):
        cst_solve(
            project_path=str(project),
            output_root=str(tmp_path),
            adaptation_frequency_ghz=5.0,
            frequency_range_ghz=[1.0, 10.0],
            frequency_samples_ghz=[5.0, 20.0],
            confirm=True,
        )


class _ResultItem:
    def __init__(self, rows):
        self._rows = rows

    def get_data(self):
        return self._rows


class _ResultModule:
    def __init__(self) -> None:
        self._rows = {
            **{path: [(1.0, 0.1 + 0.01j)] for path in S_PATHS.values()},
            **{path: [(1.0, 50.0 + 0j)] for path in REFERENCE_PATHS.values()},
            **{path: [(1.0, 1.0 + 0j)] for path in PORT_PATHS.values()},
            **{path: [(1.0, 0.0 + 0j)] for path in CONVERGENCE_PATHS.values()},
            PORTMODE_PROGRESSION_PATH: [(1.0, 0.1), (2.0, 0.004), (3.0, 0.003)],
        }

    def get_result_item(self, path):
        return _ResultItem(self._rows[path])


def test_cst_results_exports_portmode_refinement_progression(tmp_path) -> None:
    paths = export_result_tree(
        _ResultModule(),
        tmp_path,
        propagation_constant_accuracy=0.005,
        propagation_constant_checks=2,
    )
    progression = tmp_path / "cst_portmode_refinement_progression.csv"
    assert progression in paths
    with progression.open(encoding="utf-8", newline="") as stream:
        rows = list(csv.DictReader(stream))
    assert [row["port_mesh_refinement_pass"] for row in rows] == ["1", "2", "3"]
    assert [row["consecutive_met"] for row in rows] == ["0", "1", "2"]
    assert [row["terminates_loop"] for row in rows] == ["False", "False", "True"]

@pytest.fixture
def discovery(monkeypatch):
    if sys.platform != "win32":
        pytest.skip("CST installation discovery requires Windows paths")
    monkeypatch.delenv("CST_INSTALL_ROOT", raising=False)
    monkeypatch.delenv("PROGRAMFILES", raising=False)
    monkeypatch.delenv("ProgramW6432", raising=False)
    monkeypatch.setattr(cst, "require_windows", lambda: None)
    records = {}
    uninstall = r"SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall"

    def open_key(parent, name, reserved=0, access=0):
        if parent is machine and name == uninstall and access == 257:
            return nullcontext(records)
        if parent is records and name in records:
            return nullcontext(records[name])
        raise FileNotFoundError

    def query_value(key, name):
        if name not in key:
            raise FileNotFoundError
        return key[name], 1

    machine = object()
    registry = SimpleNamespace(
        HKEY_LOCAL_MACHINE=machine,
        KEY_READ=1,
        KEY_WOW64_64KEY=256,
        REG_SZ=1,
        OpenKey=open_key,
        QueryInfoKey=lambda key: (len(key), 0, 0),
        EnumKey=lambda key, i: list(key)[i],
        QueryValueEx=query_value,
    )
    monkeypatch.setitem(sys.modules, "winreg", registry)
    return records


def _install(root):
    package = root / "AMD64" / "python_cst_libraries" / "cst"
    package.mkdir(parents=True)
    for module in ("__init__", "interface", "results"):
        (package / f"{module}.py").touch()
    (root / "CST DESIGN ENVIRONMENT.exe").touch()
    return package.parent


def test_discovery_override(discovery, monkeypatch, tmp_path):
    root = tmp_path / "custom"
    library = _install(root)
    monkeypatch.setenv("CST_INSTALL_ROOT", str(root))
    assert cst._cst_library_root() == library
    monkeypatch.setenv("PROGRAMFILES", str(tmp_path))
    _install(tmp_path / "CST Studio Suite 2030")
    (library / "cst" / "results.py").unlink()
    with pytest.raises(RuntimeError, match="CST_INSTALL_ROOT"):
        cst._cst_library_root()


def test_discovery_registered_and_standard(discovery, monkeypatch, tmp_path):
    def register(year, publisher="Dassault Systemes"):
        root = tmp_path / f"custom-{year}"
        discovery[str(year)] = dict(DisplayName=f"CST Studio Suite {year}", Publisher=publisher,
                                    InstallLocation=str(root))
        return _install(root)

    registered = register(2009)
    register(2011, "Other")
    (register(2012) / "cst" / "interface.py").unlink()
    register(2013).parents[1].joinpath("CST DESIGN ENVIRONMENT.exe").unlink()
    discovery["stale"] = {}
    assert cst._cst_library_root() == registered
    monkeypatch.setenv("PROGRAMFILES", str(tmp_path))
    standard = _install(tmp_path / "CST Studio Suite 2010")
    assert cst._cst_library_root() == standard
    discovery.clear()
    assert cst._cst_library_root() == standard


@pytest.mark.parametrize("candidate", [r"\\host\share\CST", r"\\?\C:\CST", r"\\.\C:\CST", "relative"])
def test_discovery_rejects_nonlocal(discovery, monkeypatch, candidate):
    def unexpected_probe(*args):
        pytest.fail("nonlocal path reached filesystem")

    monkeypatch.setattr(cst.Path, "is_file", unexpected_probe)
    monkeypatch.setattr(cst.Path, "glob", unexpected_probe)
    monkeypatch.setenv("CST_INSTALL_ROOT", candidate)
    with pytest.raises(RuntimeError, match="CST_INSTALL_ROOT"):
        cst._cst_library_root()
    monkeypatch.delenv("CST_INSTALL_ROOT")
    monkeypatch.setenv("PROGRAMFILES", candidate)
    discovery["foreign"] = dict(DisplayName="CST Studio Suite 2050", Publisher="Dassault Systemes",
                                InstallLocation=candidate)
    with pytest.raises(RuntimeError, match="not found"):
        cst._cst_library_root()


def test_discovery_cached_installation(discovery, tmp_path, monkeypatch):
    first = _install(tmp_path / "first")
    _install(tmp_path / "second")
    monkeypatch.setattr(sys, "path", sys.path.copy())
    with monkeypatch.context() as isolated:
        for key in ("cst", "cst.interface", "cst.results"):
            isolated.setitem(sys.modules, key, None)
            del sys.modules[key]
        monkeypatch.setenv("CST_INSTALL_ROOT", str(tmp_path / "first"))
        assert cst.Path(cst._cst_module("cst.interface").__file__).is_relative_to(first)
        monkeypatch.setenv("CST_INSTALL_ROOT", str(tmp_path / "second"))
        with pytest.raises(RuntimeError, match="restart"):
            cst._cst_module("cst.results")
