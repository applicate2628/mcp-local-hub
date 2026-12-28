from pathlib import Path

import pytest

from mcphub_em_mcp import aedt_batch as batch
from mcphub_em_mcp import aedt_discovery as discovery
from mcphub_em_mcp import hfss_saved_source_query as query


def _install(directory: Path) -> Path:
    directory.mkdir(parents=True)
    executable = directory / "ansysedt.exe"
    executable.touch()
    return executable.resolve()


@pytest.fixture(autouse=True)
def isolated_discovery(monkeypatch):
    monkeypatch.setattr(batch, "require_windows", lambda: None)
    monkeypatch.setattr(discovery.os, "environ", {})
    monkeypatch.setattr(discovery, "_registered_directories", lambda: ())
    monkeypatch.setattr(query, "_executable_identity", lambda path: (path,))


def test_registered_and_environment_roots_share_selection_without_duplicate_matches(tmp_path, monkeypatch):
    old = _install(tmp_path / "Z" / "custom install")
    new = _install(tmp_path / "A" / "other install")
    monkeypatch.setattr(discovery, "_registered_directories", lambda: [str(old.parent), str(new.parent)])
    monkeypatch.setenv("ANSYSEM_ROOT212", str(old.parent))
    versions = {old: "2021.2.0", new: "2021.10.0"}
    monkeypatch.setattr(batch, "file_product_version", versions.__getitem__)
    monkeypatch.setattr(query, "file_product_version", versions.__getitem__)

    assert batch.find_ansysedt() == new
    assert query._select_aedt() == (old, "2021.2.0", (old,))
    with pytest.raises(FileNotFoundError):
        batch.find_ansysedt({})
    assert batch.find_ansysedt({"ANSYSEM_ROOT212": str(old.parent)}) == old


def test_override_is_exclusive_even_when_a_qualified_installation_exists(tmp_path, monkeypatch):
    old = _install(tmp_path / "ANSYS Inc/v212/AnsysEM")
    new = _install(tmp_path / "new")
    monkeypatch.setenv("ProgramFiles", str(tmp_path))
    monkeypatch.setenv("MCPHUB_ANSYSEDT_EXE", str(new))
    monkeypatch.setattr(query, "file_product_version", {old: "2021.2.0", new: "2025.1.0"}.__getitem__)
    assert batch.find_ansysedt() == new
    with pytest.raises(query._QueryFailure) as error:
        query._select_aedt()
    assert error.value.failure_id == "hfss_query.executable_version_mismatch"
    monkeypatch.setenv("MCPHUB_ANSYSEDT_EXE", str(tmp_path / "missing/ansysedt.exe"))
    with pytest.raises(FileNotFoundError):
        batch.find_ansysedt()
    with pytest.raises(query._QueryFailure) as error:
        query._select_aedt()
    assert error.value.failure_id == "hfss_query.executable_unavailable"


def test_distinct_qualified_installs_require_disambiguation(tmp_path, monkeypatch):
    first = _install(tmp_path / "AnsysEM/AnsysEM21.2/Win64")
    second = _install(tmp_path / "custom")
    monkeypatch.setenv("ProgramW6432", str(tmp_path))
    monkeypatch.setenv("ANSYSEM_ROOT212", str(second.parent))
    monkeypatch.setattr(query, "file_product_version", lambda path: "2021.2.0")
    with pytest.raises(query._QueryFailure) as error:
        query._select_aedt()
    assert error.value.failure_id == "hfss_query.executable_ambiguous"
    monkeypatch.setenv("MCPHUB_ANSYSEDT_EXE", str(first))
    assert query._select_aedt()[0] == first


def test_legacy_metadata_fallback_and_invalid_roots(tmp_path, monkeypatch):
    legacy = _install(tmp_path / "ANSYS Inc/v999/AnsysEM")
    newer = _install(tmp_path / "custom")

    def product_version(path):
        if path == legacy:
            raise OSError("missing version")
        return "2025.1.0"

    monkeypatch.setattr(batch, "file_product_version", product_version)
    env = {"ProgramFiles": str(tmp_path), "ANSYSEM_ROOT": str(newer.parent), "ANSYSEM_ROOT123": "relative"}
    assert batch.find_ansysedt(env) == legacy
    assert batch.find_ansysedt({**env, "ANSYSEM_ROOT251": str(newer.parent)}) == newer


@pytest.mark.parametrize(
    "invalid",
    ["relative", r"\\host\share", r"\\?\C:\device", r"\\.\C:\device", "bad\x00path"],
)
def test_invalid_paths_are_rejected_before_filesystem_access(invalid, monkeypatch):
    def forbidden(*args, **kwargs):
        pytest.fail("invalid candidate reached filesystem")

    with monkeypatch.context() as guard:
        guard.setattr(Path, "resolve", forbidden)
        guard.setattr(Path, "glob", forbidden)
        guard.setenv("MCPHUB_ANSYSEDT_EXE", invalid + "/ansysedt.exe")
        with pytest.raises(FileNotFoundError):
            batch.find_ansysedt()
        with pytest.raises(query._QueryFailure) as error:
            query._select_aedt()
        assert error.value.failure_id == "hfss_query.executable_unavailable"
        env = {"ProgramFiles": invalid, "ProgramW6432": invalid, "ANSYSEM_ROOT212": invalid}
        assert discovery.aedt_candidates(env) == (False, [])


def test_case_insensitive_mappings_and_legacy_layout(tmp_path, monkeypatch):
    old = _install(tmp_path / "AnsysEM/AnsysEM21.2/Win64")
    newer = _install(tmp_path / "renamed")
    monkeypatch.setattr(batch, "file_product_version", lambda path: "2021.2.0")
    assert batch.find_ansysedt({"pRoGrAmFiLeS": str(tmp_path)}) == old
    env = {"ansysem_root251": str(newer.parent), "ANSYSEM_ROOT212": str(tmp_path / "stale")}
    assert batch.find_ansysedt(env) == newer
    assert batch.find_ansysedt({**env, "mcphub_ansysedt_exe": str(old)}) == old


def test_aliases_are_deduplicated_after_resolution(tmp_path, monkeypatch):
    executable = _install(tmp_path / "custom")
    alias = tmp_path / "alias"
    real_resolve = Path.resolve

    def resolve(path, *, strict=False):
        if path == alias / "ansysedt.exe":
            return executable
        return real_resolve(path, strict=strict)

    monkeypatch.setattr(Path, "resolve", resolve)
    monkeypatch.setattr(discovery, "_registered_directories", lambda: [str(alias), str(executable.parent)])
    monkeypatch.setattr(query, "file_product_version", lambda path: "2021.2.0")
    assert discovery.aedt_candidates() == (False, [executable])
    assert query._select_aedt()[0] == executable


def test_explicit_directory_cannot_be_selected_as_executable(tmp_path, monkeypatch):
    directory = tmp_path / "ansysedt.exe"
    directory.mkdir()
    monkeypatch.setenv("MCPHUB_ANSYSEDT_EXE", str(directory))
    with pytest.raises(FileNotFoundError):
        batch.find_ansysedt()
    with pytest.raises(query._QueryFailure) as error:
        query._select_aedt()
    assert error.value.failure_id == "hfss_query.executable_unavailable"
