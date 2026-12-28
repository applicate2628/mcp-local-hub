import csv
import json
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from threading import Barrier
from types import SimpleNamespace

import pytest

from mcphub_em_mcp import cst, cst_results
from mcphub_em_mcp.provenance import artifact_record


@pytest.fixture
def results(tmp_path, monkeypatch):
    settings = {"propagation_constant_accuracy": 0.01, "propagation_constant_checks": 2}
    record = SimpleNamespace(output_dir=tmp_path, project_path=Path("sample.cst"), settings=settings)
    base = {"solver": {}, "project": {}, "settings": settings, "determinism": {}}
    (tmp_path / "manifest.json").write_text(json.dumps(base), encoding="utf-8")
    rows = dict.fromkeys(cst_results.S_PATHS.values(), [(1, 0.1), (2, 0.2)])
    rows.update(dict.fromkeys(cst_results.REFERENCE_PATHS.values(), [(2, 50)]))
    rows[cst_results.PORTMODE_PROGRESSION_PATH] = [(1, 0.001)]

    def get_item(path):
        return SimpleNamespace(get_data=lambda: rows.get(path, [(1, 1)]))

    module = SimpleNamespace(get_result_item=get_item)
    vendor = SimpleNamespace(ProjectFile=lambda path: SimpleNamespace(get_3d=lambda: module))
    monkeypatch.setattr(cst, "_jobs", SimpleNamespace(successful=lambda job_id: record))
    monkeypatch.setattr(cst, "_cst_module", lambda name: vendor)
    return rows


def verify_receipt(root, receipt):
    manifest = root / receipt["manifest"]["path"]
    assert receipt["manifest"] == artifact_record(manifest, root, media_type="application/json")
    assert json.loads(manifest.read_text(encoding="utf-8"))["artifacts"] == receipt["artifacts"]
    for item in receipt["artifacts"]:
        assert item == artifact_record(root / item["path"], root, media_type="text/csv")


def test_export_rejects_disjoint_frequencies(results, tmp_path):
    results[cst_results.REFERENCE_PATHS["zref2"]] = [(1, 50)]
    with pytest.raises(ValueError, match="no common frequency"):
        cst.cst_export_results("job")
    assert list(tmp_path.iterdir()) == [tmp_path / "manifest.json"]


@pytest.mark.parametrize("failure", ["progression", "manifest"])
def test_export_refresh_preserves_last_complete_results(results, tmp_path, monkeypatch, failure):
    first = cst.cst_export_results("job")
    verify_receipt(tmp_path, first)
    renormalized = tmp_path / first["artifacts"][1]["path"]
    with renormalized.open(encoding="utf-8", newline="") as stream:
        assert [row["frequency"] for row in csv.DictReader(stream)] == ["2"]
    original = set(tmp_path.rglob("*"))
    results[cst_results.S_PATHS["s11"]] = [(2, 0.3)]
    with monkeypatch.context() as patch:
        if failure == "progression":
            patch.setitem(results, cst_results.PORTMODE_PROGRESSION_PATH, [(0, 1)])
            with pytest.raises(ValueError, match="port-mode progression"):
                cst.cst_export_results("job")
        else:
            def refuse_write(path, value):
                path.write_bytes(b"{")
                raise OSError("interrupted write")

            patch.setattr(cst, "write_json", refuse_write)
            with pytest.raises(OSError, match="interrupted write"):
                cst.cst_export_results("job")
    verify_receipt(tmp_path, first)
    assert set(tmp_path.rglob("*")) == original
    second = cst.cst_export_results("job")
    verify_receipt(tmp_path, second)
    assert second["artifacts"][0]["sha256"] != first["artifacts"][0]["sha256"]
    verify_receipt(tmp_path, first)
    assert (tmp_path / "cst_results_manifest.json").read_bytes() == (
        tmp_path / second["manifest"]["path"]
    ).read_bytes()


def test_overlapping_exports_return_independently_readable_receipts(results, tmp_path, monkeypatch):
    ready = Barrier(2, timeout=10)

    def synchronize(path, root, *, media_type):
        item = artifact_record(path, root, media_type=media_type)
        if media_type == "application/json":
            ready.wait()
        return item

    monkeypatch.setattr(cst, "artifact_record", synchronize)
    with ThreadPoolExecutor(max_workers=2) as pool:
        receipts = list(pool.map(cst.cst_export_results, ["job", "job"]))
    for receipt in receipts:
        verify_receipt(tmp_path, receipt)
    manifests = [tmp_path / receipt["manifest"]["path"] for receipt in receipts]
    assert manifests[0] != manifests[1]
    assert (tmp_path / "cst_results_manifest.json").read_bytes() in [path.read_bytes() for path in manifests]
