from __future__ import annotations

import csv
import json
import os
from collections import Counter, OrderedDict
from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
from pathlib import Path
from threading import Barrier
from types import SimpleNamespace

import numpy as np
import pytest

from mcphub_em_mcp import hfss, provenance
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


@pytest.mark.parametrize(
    ("actual_ids", "expected_ids", "failures"),
    [
        ((10,), (10, 20), [("20", "", "20")]),
        ((10, 30), (10,), [("30", "30", "")]),
        ((10, 30), (10, 20), [("20", "", "20"), ("30", "30", "")]),
        ((), (20,), [("20", "", "20")]),
    ],
    ids=["missing", "extra", "missing-and-extra", "empty-actual"],
)
def test_write_validation_reports_body_id_mismatch(
    tmp_path: Path,
    actual_ids: tuple[int, ...],
    expected_ids: tuple[int, ...],
    failures: list[tuple[str, str, str]],
) -> None:
    metrics = dict.fromkeys(METRICS, 1.0)
    actual = {body_id: metrics for body_id in actual_ids}
    expected = OrderedDict((body_id, metrics) for body_id in expected_ids)

    validation = tmp_path / "validation.csv"
    assert mesh.write_validation(validation, actual, expected) is False
    with validation.open(newline="") as stream:
        rows = list(csv.DictReader(stream))
    failed_rows = [row for row in rows if row["status"] == "FAIL"]
    assert all(row["metric"] == "body_id" and row["relative_error"] == "" for row in failed_rows)
    assert [(row["body_id"], row["actual"], row["expected"]) for row in failed_rows] == failures
    assert sum(row["status"] == "PASS" for row in rows) == len(actual.keys() & expected.keys()) * len(METRICS)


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
    results, stats, metrics = saved_mesh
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
        assert set(tmp_path.iterdir()) == {results, *paths}
    else:
        response = hfss.hfss_export_mesh("synthetic-saved-job")
        assert (tmp_path / response["manifest"]["path"]).read_bytes() == paths[0].read_bytes()
        for key in ("mesh", "validation"):
            relative = Path(response[key]["path"])
            assert not relative.is_absolute()
            assert (tmp_path / relative).is_file()
        with (tmp_path / response["validation"]["path"]).open(newline="") as stream:
            assert {row["status"] for row in csv.DictReader(stream)} == {"PASS"}


@pytest.mark.parametrize("failure_point", ["staged-write", "commit-replace"])
def test_hfss_mesh_publication_preserves_old_payloads(
    tmp_path: Path,
    saved_mesh: tuple[Path, Path, dict[str, float]],
    monkeypatch: pytest.MonkeyPatch,
    failure_point: str,
) -> None:
    results, stats, metrics = saved_mesh
    stats.write_text("10 " + " ".join(str(metrics[key]) for key in METRICS) + "\n", encoding="ascii")
    job_id = "synthetic-saved-job"
    first = hfss.hfss_export_mesh(job_id)
    payloads = ("mesh", "validation")
    old_payloads = {key: (tmp_path / first[key]["path"]).read_bytes() for key in payloads}
    manifest_path = tmp_path / first["manifest"]["path"]
    latest_path = tmp_path / "hfss_mesh_manifest.json"
    old_manifest = manifest_path.read_bytes()
    job_entries = set(tmp_path.iterdir())

    # Different valid bytes make accidental overwrites observable.
    _, coords, tets, bodies, _ = mesh.parse_mesh_source(results / "current.ngmesh", "fixture")
    coords *= 2.0
    metrics = mesh.tet_quality_by_body(coords, tets, bodies)[10]
    stats.write_text("10 " + " ".join(str(metrics[key]) for key in METRICS) + "\n", encoding="ascii")

    def fail_manifest_write(path: Path, _manifest: object) -> None:
        path.write_text("incomplete\n", encoding="utf-8")
        raise OSError("fixture interrupted manifest write")

    with monkeypatch.context() as patch:
        if failure_point == "staged-write":
            patch.setattr(hfss, "write_json", fail_manifest_write)
            with pytest.raises(OSError, match="fixture interrupted manifest write"):
                hfss.hfss_export_mesh(job_id)
        else:
            replace_error = OSError("fixture interrupted manifest replacement")

            def fail_manifest_replace(staged: Path, destination: Path) -> None:
                assert destination == latest_path
                assert destination.read_bytes() == old_manifest
                generation = staged.resolve().parent
                assert generation != tmp_path.resolve() and generation.is_relative_to(tmp_path.resolve())
                pending = json.loads(staged.read_bytes())
                for key in payloads:
                    artifact = pending[key]
                    relative = Path(artifact["path"])
                    assert not relative.is_absolute()
                    path = (tmp_path / relative).resolve()
                    assert path.parent == generation
                    content = path.read_bytes()
                    assert content != old_payloads[key]
                    assert sha256(content).hexdigest() == artifact["sha256"]
                    if key == "validation":
                        rows = csv.DictReader(content.decode().splitlines())
                        assert {row["status"] for row in rows} == {"PASS"}
                raise replace_error

            patch.setattr(provenance, "replace", fail_manifest_replace)
            with pytest.raises(OSError) as caught:
                hfss.hfss_export_mesh(job_id)
            assert caught.value is replace_error
    assert set(tmp_path.iterdir()) == job_entries
    assert manifest_path.read_bytes() == old_manifest
    assert {key: (tmp_path / first[key]["path"]).read_bytes() for key in payloads} == old_payloads

    next_result = hfss.hfss_export_mesh(job_id)
    latest = latest_path.read_bytes()
    assert next_result["manifest"]["path"] != first["manifest"]["path"]
    assert (tmp_path / next_result["manifest"]["path"]).read_bytes() == latest
    assert manifest_path.read_bytes() == old_manifest
    assert first["manifest"]["sha256"] == sha256(old_manifest).hexdigest()
    assert next_result["manifest"]["sha256"] == sha256(latest).hexdigest()
    manifest = json.loads(latest)
    for key, original in old_payloads.items():
        assert manifest[key] == next_result[key]
        assert first[key]["path"] != next_result[key]["path"]
        assert (tmp_path / first[key]["path"]).read_bytes() == original
        actual = (tmp_path / next_result[key]["path"]).read_bytes()
        assert actual != original
        assert sha256(original).hexdigest() == first[key]["sha256"]
        assert sha256(actual).hexdigest() == next_result[key]["sha256"]


def test_concurrent_hfss_mesh_exports_have_independent_receipts(tmp_path, saved_mesh, monkeypatch):
    _, stats, metrics = saved_mesh
    stats.write_text("10 " + " ".join(str(metrics[key]) for key in METRICS) + "\n", encoding="ascii")
    ready = Barrier(2, timeout=10)
    original = hfss.extract_solver_mesh

    def delayed_extract(*args, **kwargs):
        extracted = original(*args, **kwargs)
        ready.wait()
        return extracted

    monkeypatch.setattr(hfss, "extract_solver_mesh", delayed_extract)
    with ThreadPoolExecutor(max_workers=2) as pool:
        receipts = list(pool.map(hfss.hfss_export_mesh, ["synthetic-saved-job"] * 2))

    manifests = [tmp_path / receipt["manifest"]["path"] for receipt in receipts]
    assert manifests[0] != manifests[1]
    for manifest, receipt in zip(manifests, receipts, strict=True):
        decoded = json.loads(manifest.read_bytes())
        for key in ("mesh", "validation", "manifest"):
            entry = receipt[key]
            path = tmp_path / entry["path"]
            assert path.parent == manifest.parent
            data = path.read_bytes()
            assert len(data) == entry["bytes"]
            assert sha256(data).hexdigest() == entry["sha256"]
            if key != "manifest":
                assert decoded[key] == entry
    assert (tmp_path / "hfss_mesh_manifest.json").read_bytes() in [path.read_bytes() for path in manifests]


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
    assert (tmp_path / exported["manifest"]["path"]).read_bytes() == (
        tmp_path / "hfss_mesh_manifest.json"
    ).read_bytes()


@pytest.mark.parametrize(
    ("missing_body", "count", "exclude_background", "use_explicit_stats", "refuses"),
    [
        (0, 1, False, False, True),
        (0, 1, True, False, False),
        (20, 1, True, True, True),
        (20, 0, False, False, False),
    ],
)
def test_strict_mesh_validation_covers_requested_bodies(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    missing_body: int,
    count: int,
    exclude_background: bool,
    use_explicit_stats: bool,
    refuses: bool,
) -> None:
    results = tmp_path / "case.aedtresults"
    results.mkdir()
    (results / "current.ngmesh").write_text(
        "unencryptedASC\nnpoints 4\nn_vol_elems 1\n"
        "begin_point_data\npid 1 coords 0 0 0\npid 2 coords 1 0 0\n"
        "pid 3 coords 0 1 0\npid 4 coords 0 0 1\nend_point_data\n"
        "begin_vol_element_data\nveid 1 body_id 10 nv 4 vert_ids 1 2 3 4\nend_vol_element_data\n",
        encoding="ascii",
    )
    edge = 2**0.5
    volume = 1 / 6
    measures = f"{edge} {edge} {edge} {volume} {volume} {volume} 0"
    missing_measures = measures if count else "0 0 0 0 0 0 0"
    stats = results / "current.stats"
    stats.write_text(f"10 1 {measures}\n{missing_body} {count} {missing_measures}\n", encoding="ascii")

    ordinary = mesh.extract_solver_mesh(
        results,
        out_dir=tmp_path / "ordinary",
        stats=stats,
        no_sections=True,
        exclude_background=exclude_background,
    )
    assert ordinary["validation_pass"] is (not refuses)
    with Path(ordinary["validation_path"]).open(newline="") as stream:
        failures = [row for row in csv.DictReader(stream) if row["status"] == "FAIL"]
    assert [(row["body_id"], row["metric"]) for row in failures] == (
        [(str(missing_body), "body_id")] if refuses else []
    )

    if use_explicit_stats:
        # Automatic discovery excludes stats with a different nonbackground body count.
        prior = tmp_path / "strict_solver_mesh_validation.csv"

        def export() -> Path:
            result = mesh.extract_solver_mesh(
                results,
                out_dir=tmp_path,
                prefix="strict",
                stats=stats,
                no_sections=True,
                exclude_background=exclude_background,
                require_validation_pass=True,
            )
            assert result["validation_pass"] is True
            return Path(result["validation_path"])

    else:
        record = SimpleNamespace(output_dir=tmp_path, project_path=Path("case.aedt"))
        monkeypatch.setattr(hfss._jobs, "successful", lambda _: record)
        prior = tmp_path / "hfss_mesh_manifest.json"

        def export() -> Path:
            result = hfss.hfss_export_mesh("synthetic-saved-job", exclude_background=exclude_background)
            return tmp_path / result["validation"]["path"]

    if refuses:
        prior.write_bytes(b"previous export")
        entries = set(tmp_path.iterdir())
        with pytest.raises(RuntimeError, match="hfss_mesh_validation_failed"):
            export()
        assert prior.read_bytes() == b"previous export"
        assert set(tmp_path.iterdir()) == entries
    else:
        with export().open(newline="") as stream:
            assert {(row["body_id"], row["status"]) for row in csv.DictReader(stream)} == {("10", "PASS")}
