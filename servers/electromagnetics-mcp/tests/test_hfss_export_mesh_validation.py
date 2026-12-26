from __future__ import annotations

import csv
import os
from collections import Counter
from pathlib import Path
from types import SimpleNamespace

import numpy as np
import pytest

from mcphub_em_mcp import hfss
from mcphub_em_mcp.hfss_mesh_vendor import extract_hfss_solver_mesh as mesh

METRICS = (
    "count",
    "min_max_edge",
    "max_max_edge",
    "rms_max_edge",
    "min_volume",
    "max_volume",
    "mean_volume",
    "std_volume",
)


@pytest.fixture
def saved_mesh(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> tuple[Path, Path, dict[str, float]]:
    results = tmp_path / "case.aedtresults"
    results.mkdir()
    cache = results / "current.ngmesh"
    stats = results / "current.stats"
    coords = np.array([[0.0, 0.0, 0.0], [1.0, 0.0, 0.0], [0.0, 1.0, 0.0], [0.0, 0.0, 1.0]])
    tets = np.array([[1, 2, 3, 4]], dtype=np.int64)
    bodies = np.array([10], dtype=np.int64)
    candidate = SimpleNamespace(path=cache, source_format="fixture", body_counts=Counter({10: 1}))
    monkeypatch.setattr(mesh, "choose_mesh_candidate", lambda *_: candidate)
    monkeypatch.setattr(mesh, "parse_mesh_source", lambda *_: (np.array([]), coords, tets, bodies, {}))
    record = SimpleNamespace(output_dir=tmp_path, project_path=Path("case.aedt"))
    monkeypatch.setattr(hfss._jobs, "successful", lambda _: record)
    return results, stats, mesh.tet_quality_by_body(coords, tets, bodies)[10]


@pytest.mark.parametrize("mismatch", [False, True])
def test_hfss_export_requires_validation(
    tmp_path: Path, saved_mesh: tuple[Path, Path, dict[str, float]], mismatch: bool
) -> None:
    _, stats, metrics = saved_mesh
    if mismatch:
        metrics["min_max_edge"] *= 2
    stats.write_text("10 " + " ".join(str(metrics[field]) for field in METRICS) + "\n", encoding="ascii")

    paths = [
        tmp_path / "hfss_mesh_manifest.json",
        tmp_path / "hfss_latest_solver_mesh_ascii.msh",
        tmp_path / "hfss_latest_solver_mesh_validation.csv",
    ]
    if mismatch:
        prior = {path: path.name.encode("ascii") for path in paths}
        for path, content in prior.items():
            path.write_bytes(content)
        with pytest.raises(RuntimeError, match="hfss_mesh_validation_failed"):
            hfss.hfss_export_mesh("synthetic-saved-job")
        assert {path: path.read_bytes() for path in paths} == prior
        assert not (tmp_path / "hfss_latest_solver_mesh_export_summary.txt").exists()
    else:
        response = hfss.hfss_export_mesh("synthetic-saved-job")
        assert response["manifest"]["path"] == paths[0].name
        assert all(path.is_file() for path in paths)
        with paths[2].open(newline="") as stream:
            assert {row["status"] for row in csv.DictReader(stream)} == {"PASS"}


def test_default_extractor_retains_metric_failure_diagnostics(
    tmp_path: Path, saved_mesh: tuple[Path, Path, dict[str, float]]
) -> None:
    results, stats, metrics = saved_mesh
    metrics["min_max_edge"] *= 2
    stats.write_text("10 " + " ".join(str(metrics[field]) for field in METRICS) + "\n", encoding="ascii")
    exported = mesh.extract_solver_mesh(results, out_dir=tmp_path, prefix="diagnostic", no_sections=True)
    assert exported["validation_pass"] is False
    assert Path(exported["mesh_path"]).is_file()
    with Path(exported["validation_path"]).open(newline="") as stream:
        failures = [row["metric"] for row in csv.DictReader(stream) if row["status"] == "FAIL"]
        assert failures == ["min_max_edge"]


@pytest.mark.parametrize("sibling_count", [1, 2])
def test_hfss_export_prefers_matching_sibling_stats(
    tmp_path: Path,
    saved_mesh: tuple[Path, Path, dict[str, float]],
    sibling_count: int,
) -> None:
    results, sibling, metrics = saved_mesh
    nested = results / "other.cmesh"
    nested.mkdir()
    foreign = nested / "current.stats"
    foreign_metrics = dict(metrics)
    if sibling_count == 1:
        foreign_metrics["min_max_edge"] *= 2
    sibling_metrics = dict(metrics, count=sibling_count)
    for path, values, modified in (
        (sibling, sibling_metrics, 1_600_000_000),
        (foreign, foreign_metrics, 1_600_000_060),
    ):
        path.write_text("10 " + " ".join(str(values[key]) for key in METRICS) + "\n", encoding="ascii")
        os.utime(path, (modified, modified))

    # The standalone extractor keeps its original discovery/diagnostics.
    cli_result = mesh.extract_solver_mesh(results, out_dir=tmp_path / "cli", no_sections=True)
    assert cli_result["validation_pass"] == (sibling_count == 2)
    exported = hfss.hfss_export_mesh("synthetic-saved-job")
    assert exported["manifest"]["path"] == "hfss_mesh_manifest.json"
