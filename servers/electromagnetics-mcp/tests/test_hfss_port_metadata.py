from __future__ import annotations

import json
from hashlib import sha256
from pathlib import Path

import pytest

from mcphub_em_mcp import hfss
from mcphub_em_mcp.hfss_port_metadata import parse_hfss_port_metadata, read_hfss_port_metadata
from mcphub_em_mcp.jobs import JobRecord
from mcphub_em_mcp.provenance import artifact_record, write_json

_JOB = "successful-hfss-fixture"
_GENERATION = "hfss_sparams_fixture"
_TWO_PORT = """! Touchstone file exported from HFSS 2021.2.0
!Data is not renormalized
# GHz S RI R 48
! Terminal data exported
! Port[1] = feed 1
! Port[2] = feed 2
9 0 0 0 0 0 0 0 0
! Gamma 0.125 490.75 -0.25 490.875
! Port Impedance 48.375 -0.0625 48.625 0.125
10 0 0 0 0 0 0 0 0
! Gamma 0 540 0 541
! Port Impedance 49 0 50 0
"""


def _export_manifest(root: Path, source: Path, job_id: str = _JOB) -> tuple[Path, str]:
    manifest = source.parent / "hfss_sparams_manifest.json"
    write_json(
        manifest,
        {
            "schema": "mcphub.hfss.sparams.v1",
            "job_id": job_id,
            "generalized": artifact_record(source, root, media_type="application/touchstone"),
        },
    )
    return manifest, artifact_record(manifest, root, media_type="application/json")["sha256"]


def _two_port_export(root: Path) -> tuple[Path, Path, str]:
    source = root / _GENERATION / "hfss_generalized.s2p"
    source.parent.mkdir(exist_ok=True)
    source.write_text(_TWO_PORT, encoding="utf-8")
    manifest, digest = _export_manifest(root, source)
    return source, manifest, digest


def _successful_job(root: Path, monkeypatch) -> JobRecord:
    record = JobRecord(
        job_id=_JOB,
        solver="hfss",
        project_path=root / "solved.aedt",
        output_dir=root,
        settings={},
        timeout_s=10.0,
        state="succeeded",
        stage="completed",
        progress=1.0,
    )

    def successful(job_id: str) -> JobRecord:
        assert job_id == record.job_id
        return record

    monkeypatch.setattr(hfss._jobs, "successful", successful)
    return record


def _stub_network_export(root: Path, monkeypatch) -> list[str]:
    write_json(root / "manifest.json", {"solver": "hfss", "project": {}, "settings": {}, "determinism": {}})
    calls: list[str] = []

    def export_script(ctx, executable, *, name, source, config, stage):
        assert ctx.record.output_dir == root
        assert executable == "test-aedt"
        assert name == "export-sparameters"
        calls.append(name)
        Path(config["generalized"]).write_text(_TWO_PORT, encoding="utf-8")
        Path(config["renormalized"]).write_text(
            _TWO_PORT.replace("!Data is not renormalized", "!Data is renormalized").replace(
                "# GHz S RI R 48", f"# GHz S RI R {config['reference_ohm']}"
            ),
            encoding="utf-8",
        )

    monkeypatch.setattr(hfss, "find_ansysedt", lambda: "test-aedt")
    monkeypatch.setattr(hfss, "_run_script", export_script)
    return calls


def test_pinned_export_keeps_complex_pairs_for_each_frequency(tmp_path: Path, monkeypatch) -> None:
    _successful_job(tmp_path, monkeypatch)
    calls = _stub_network_export(tmp_path, monkeypatch)
    exported = hfss.hfss_export_sparams(_JOB)
    digest = exported["manifest"]["sha256"]
    result = hfss.hfss_port_info(_JOB, digest)
    assert calls == ["export-sparameters"]
    assert result["job_id"] == _JOB
    assert result["outcome"] == "partial"
    assert result["manifest_sha256"] == digest
    assert result["port_count"] == 2
    assert set(result["unavailable"]) == {
        "Zpv",
        "Zpi",
        "Zvi",
        "eps_eff",
        "integration_line",
        "convergence",
        "gamma_unit",
        "gamma_convention",
    }
    first, second = result["points"]
    assert first["frequency_hz"] == 9_000_000_000
    assert first["ports"] == [
        {
            "port": 1,
            "name": "feed 1",
            "gamma": {"real": 0.125, "imag": 490.75},
            "port_impedance_ohm": {"real": 48.375, "imag": -0.0625},
        },
        {
            "port": 2,
            "name": "feed 2",
            "gamma": {"real": -0.25, "imag": 490.875},
            "port_impedance_ohm": {"real": 48.625, "imag": 0.125},
        },
    ]
    assert second["frequency_hz"] == 10_000_000_000
    assert second["ports"][1]["gamma"] == {"real": 0, "imag": 541}
    assert second["ports"][1]["port_impedance_ohm"] == {"real": 50, "imag": 0}
    assert result["generalized"] == exported["generalized"]


@pytest.mark.parametrize("port_count", [1, 3, 5])
def test_port_count_and_wrapped_matrix_come_from_the_export(tmp_path: Path, port_count: int) -> None:
    source = tmp_path / _GENERATION / f"hfss_generalized.s{port_count}p"
    source.parent.mkdir()
    matrix = ["0"] * (2 * port_count * port_count)
    rows = [" ".join(matrix[i : i + 8]) for i in range(0, len(matrix), 8)]
    gamma = [f"{index} {-index}" for index in range(1, port_count + 1)]
    impedance = [f"{40 + index} {index}" for index in range(1, port_count + 1)]
    source.write_text(
        "\n".join(
            [
                "! Touchstone file exported from HFSS 2021.2.0",
                "!Data is not renormalized",
                "# MHz S RI",
                *(f"! Port[{index}] = P{index}" for index in range(1, port_count + 1)),
                f"250 {rows[0]}",
                *rows[1:],
                "! Gamma " + gamma[0],
                *("! " + pair for pair in gamma[1:]),
                "! Port Impedance " + " ".join(impedance),
            ]
        ),
        encoding="utf-8",
    )
    manifest, digest = _export_manifest(tmp_path, source)
    result = read_hfss_port_metadata(
        _JOB, tmp_path, digest, manifest_path=manifest.relative_to(tmp_path).as_posix()
    )
    assert result["port_count"] == port_count
    assert len(result["points"]) == 1
    point = result["points"][0]
    assert point["frequency_hz"] == 250_000_000
    assert len(point["ports"]) == port_count
    for index, port in enumerate(point["ports"], 1):
        assert port == {
            "port": index,
            "name": f"P{index}",
            "gamma": {"real": index, "imag": -index},
            "port_impedance_ohm": {"real": 40 + index, "imag": index},
        }


@pytest.mark.parametrize(
    ("before", "after", "error"),
    [
        ("!Data is not renormalized", "!Data is renormalized", "renormalized"),
        ("# GHz S RI R 48", "# GHz S MA R 48", "native RI"),
        ("! Port[2] = feed 2", "! Port[1] = other", "port label"),
        ("! Port[2] = feed 2", "! label not available", "port labels"),
        ("490.75 -0.25", "NaN -0.25", "invalid numeric"),
        ("! Gamma 0 540 0 541", "! Gamma 0 540 0", "metadata must follow"),
        ("9 0 0 0 0 0 0 0 0", "9 0 0 0 0 0 0 0", "metadata must follow"),
        ("! Port Impedance 48.375 -0.0625 48.625 0.125", "", "incomplete HFSS Gamma"),
        ("! Gamma 0 540 0 541", "! Gamma 0 540 0 541\n! Gamma 0 1 0 1", "duplicate HFSS gamma"),
        ("10 0 0 0 0 0 0 0 0", "9 0 0 0 0 0 0 0 0", "frequencies"),
    ],
)
def test_native_metadata_requires_unambiguous_complete_records(before: str, after: str, error: str) -> None:
    with pytest.raises(ValueError, match=error):
        parse_hfss_port_metadata(_TWO_PORT.replace(before, after).splitlines(), 2)


def test_receiving_rejects_manifest_tampering_and_wrong_job(tmp_path: Path) -> None:
    source, manifest, digest = _two_port_export(tmp_path)
    _export_manifest(tmp_path, source, job_id="different-successful-job")
    with pytest.raises(ValueError, match="manifest SHA-256"):
        read_hfss_port_metadata(
            _JOB, tmp_path, digest, manifest_path=manifest.relative_to(tmp_path).as_posix()
        )
    new_digest = artifact_record(manifest, tmp_path, media_type="application/json")["sha256"]
    with pytest.raises(ValueError, match="does not identify this successful job"):
        read_hfss_port_metadata(
            _JOB, tmp_path, new_digest, manifest_path=manifest.relative_to(tmp_path).as_posix()
        )


def test_receiving_rejects_even_a_parseable_same_size_artifact_replacement(tmp_path: Path) -> None:
    source, manifest, digest = _two_port_export(tmp_path)
    source.write_text(_TWO_PORT.replace("feed 2", "feed 3"), encoding="utf-8")
    with pytest.raises(ValueError, match="artifact hash or size"):
        read_hfss_port_metadata(
            _JOB, tmp_path, digest, manifest_path=manifest.relative_to(tmp_path).as_posix()
        )


@pytest.mark.parametrize(
    "artifact",
    [
        "../hfss_generalized.s2p",
        f"{_GENERATION}/hfss_renormalized.s2p",
        "hfss_sparams_other/hfss_generalized.s2p",
        f"{_GENERATION}/../hfss_generalized.s2p",
    ],
)
def test_receiving_cannot_select_a_foreign_or_renormalized_artifact(tmp_path: Path, artifact: str) -> None:
    source, manifest, _ = _two_port_export(tmp_path)
    raw_record = artifact_record(source, tmp_path, media_type="application/touchstone")
    write_json(
        manifest,
        {
            "schema": "mcphub.hfss.sparams.v1",
            "job_id": _JOB,
            "generalized": dict(raw_record, path=artifact),
        },
    )
    digest = artifact_record(manifest, tmp_path, media_type="application/json")["sha256"]
    with pytest.raises(ValueError, match="invalid generalized HFSS S export artifact path"):
        read_hfss_port_metadata(
            _JOB, tmp_path, digest, manifest_path=manifest.relative_to(tmp_path).as_posix()
        )


def test_tool_requires_current_successful_job_before_reading_manifest(monkeypatch) -> None:
    def rejected(_job_id: str):
        raise RuntimeError("job is not successful")

    monkeypatch.setattr(hfss._jobs, "successful", rejected)
    with pytest.raises(RuntimeError, match="job is not successful"):
        hfss.hfss_port_info(_JOB, "0" * 64)


def test_port_info_refuses_unpublished_manifest_for_successful_solve(tmp_path: Path, monkeypatch) -> None:
    _successful_job(tmp_path, monkeypatch)
    _, _, forged_digest = _two_port_export(tmp_path)
    with pytest.raises(RuntimeError, match="has not published an HFSS S export"):
        hfss.hfss_port_info(_JOB, forged_digest)


def test_owned_port_info_refuses_rewritten_manifest_after_publication(tmp_path: Path, monkeypatch) -> None:
    _successful_job(tmp_path, monkeypatch)
    _stub_network_export(tmp_path, monkeypatch)
    issued = hfss.hfss_export_sparams(_JOB)["manifest"]
    _, foreign_manifest, forged = _two_port_export(tmp_path)
    assert forged != issued["sha256"]
    with pytest.raises(ValueError, match="does not match the job's published HFSS S export"):
        hfss.hfss_port_info(_JOB, forged)
    (tmp_path / issued["path"]).write_bytes(foreign_manifest.read_bytes())
    with pytest.raises(ValueError, match="manifest SHA-256 does not match"):
        hfss.hfss_port_info(_JOB, issued["sha256"])


def _verify_export_receipt(root: Path, receipt: dict) -> list[bytes]:
    manifest_path = root / receipt["manifest"]["path"]
    manifest = manifest_path.read_bytes()
    decoded = json.loads(manifest)
    assert decoded["renormalized_reference_ohm"] == receipt["reference_ohm"]
    contents = [manifest]
    for key in ("generalized", "renormalized", "manifest"):
        entry = receipt[key]
        path = root / entry["path"]
        data = path.read_bytes()
        assert path.parent == manifest_path.parent
        assert sha256(data).hexdigest() == entry["sha256"]
        assert len(data) == entry["bytes"]
        if key != "manifest":
            assert entry == decoded[key]
            contents.append(data)
    return contents


def test_reexport_preserves_receipts_and_revokes_port_info_on_failure(tmp_path: Path, monkeypatch) -> None:
    _successful_job(tmp_path, monkeypatch)
    calls = _stub_network_export(tmp_path, monkeypatch)
    first = hfss.hfss_export_sparams(_JOB, 50)
    first_bytes = _verify_export_receipt(tmp_path, first)
    second = hfss.hfss_export_sparams(_JOB, 75)
    assert _verify_export_receipt(tmp_path, first) == first_bytes
    second_bytes = _verify_export_receipt(tmp_path, second)
    assert first["manifest"]["path"] != second["manifest"]["path"]
    assert b"# GHz S RI R 50" in first_bytes[2]
    assert b"# GHz S RI R 75" in second_bytes[2]
    assert calls == ["export-sparameters", "export-sparameters"]
    with pytest.raises(ValueError, match="does not match the job's published HFSS S export"):
        hfss.hfss_port_info(_JOB, first["manifest"]["sha256"])
    second_hash = second["manifest"]["sha256"]
    assert hfss.hfss_port_info(_JOB, second_hash)["manifest_sha256"] == second_hash
    job_entries = set(tmp_path.rglob("*"))

    def failed_export(*args, config, **kwargs):
        Path(config["generalized"]).write_bytes(b"partially exported")
        assert _verify_export_receipt(tmp_path, first) == first_bytes
        assert _verify_export_receipt(tmp_path, second) == second_bytes
        raise RuntimeError("stub replacement export failed")

    monkeypatch.setattr(hfss, "_run_script", failed_export)
    with pytest.raises(RuntimeError, match="stub replacement export failed"):
        hfss.hfss_export_sparams(_JOB)
    assert set(tmp_path.rglob("*")) == job_entries
    assert _verify_export_receipt(tmp_path, first) == first_bytes
    assert _verify_export_receipt(tmp_path, second) == second_bytes
    with pytest.raises(RuntimeError, match="has not published an HFSS S export"):
        hfss.hfss_port_info(_JOB, second_hash)
