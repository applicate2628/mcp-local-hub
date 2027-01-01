from __future__ import annotations

import json
from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
from pathlib import Path
from threading import Barrier
from types import SimpleNamespace

import pytest

from mcphub_em_mcp import cst
from mcphub_em_mcp.slim import SlimMesh


@pytest.fixture
def solved_mesh(tmp_path, monkeypatch):
    result_dir = tmp_path / "sample" / "Result"
    result_dir.mkdir(parents=True)
    for name in ("3d.slim", "Port1.slim"):
        (result_dir / name).write_bytes(name.encode())
    nodes = ((0.0, 0.0, 0.0, 0), (1.0, 0.0, 0.0, 0), (0.0, 1.0, 0.0, 0), (0.0, 0.0, 1.0, 0))
    volume = SlimMesh(nodes, ((0, 1, 2, 3, 1),), (), 0)
    surface = SlimMesh(nodes[:3], (), ((0, 1, 2, 1),), 0)
    monkeypatch.setattr(cst, "read_slim", lambda path: volume if path.name == "3d.slim" else surface)
    base = {"solver": {}, "project": {}, "settings": {}, "determinism": {}}
    (tmp_path / "manifest.json").write_text(json.dumps(base), encoding="utf-8")
    record = SimpleNamespace(output_dir=tmp_path, project_path=Path("sample.cst"))
    monkeypatch.setattr(cst._jobs, "successful", lambda _job: record)


def _read_receipt(root, receipt, unit):
    manifest_path = root / receipt["manifest"]["path"]
    contents = {}
    for entry in [receipt["manifest"], *receipt["artifacts"]]:
        path = root / entry["path"]
        assert path.parent == manifest_path.parent
        data = path.read_bytes()
        assert len(data) == entry["bytes"]
        assert sha256(data).hexdigest() == entry["sha256"]
        contents[path.name] = data
    manifest = json.loads(contents[manifest_path.name])
    assert manifest["artifacts"] == receipt["artifacts"]
    assert manifest["coordinate_unit"] == unit
    assert len(contents) == 3
    for name, data in contents.items():
        if name.endswith(".msh"):
            assert f"coordinate_unit={unit}\n".encode() in data
    return contents


def test_cst_mesh_failure_after_volume_write_preserves_receipt(tmp_path, solved_mesh, monkeypatch):
    first = cst.cst_export_mesh("job", "mm")
    original = _read_receipt(tmp_path, first, "mm")
    entries = set(tmp_path.rglob("*"))

    def fail_port(path, *_):
        path.write_bytes(b"unfinished")
        assert _read_receipt(tmp_path, first, "mm") == original
        raise OSError("port write interrupted")

    with monkeypatch.context() as patch:
        patch.setattr(cst, "write_surface_gmsh", fail_port)
        with pytest.raises(OSError, match="port write interrupted"):
            cst.cst_export_mesh("job", "m")
    assert set(tmp_path.rglob("*")) == entries
    assert _read_receipt(tmp_path, first, "mm") == original
    second = cst.cst_export_mesh("job", "m")
    _read_receipt(tmp_path, second, "m")
    assert first["manifest"]["path"] != second["manifest"]["path"]
    assert _read_receipt(tmp_path, first, "mm") == original


def test_concurrent_cst_mesh_exports_have_independent_receipts(tmp_path, solved_mesh, monkeypatch):
    ready = Barrier(2, timeout=10)
    original = cst.write_volume_gmsh

    def concurrent_volume(*args):
        original(*args)
        ready.wait()

    monkeypatch.setattr(cst, "write_volume_gmsh", concurrent_volume)
    units = ["mm", "m"]
    with ThreadPoolExecutor(max_workers=2) as pool:
        receipts = list(pool.map(lambda unit: cst.cst_export_mesh("job", unit), units))
    assert receipts[0]["manifest"]["path"] != receipts[1]["manifest"]["path"]
    for receipt, unit in zip(receipts, units, strict=True):
        _read_receipt(tmp_path, receipt, unit)
