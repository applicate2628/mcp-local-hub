from __future__ import annotations

import importlib.util
import json
import os
from pathlib import Path

import pytest


def _transfer():
    name = "mcphub_em_mcp.cst_saved_field_transfer"
    assert importlib.util.find_spec(name) is not None, "manifest-v2 transfer owner is missing"
    return __import__(name, fromlist=["*"])


def test_workspace_policy_keeps_quarantined_root_capability_after_failed_close() -> None:
    module = _transfer()
    from mcphub_em_mcp.cst_saved_field_policy import HeldDirectoryCapability
    from mcphub_em_mcp.windows_path_identity import WindowsPathIdentityV1
    from mcphub_em_mcp.windows_private_directory import PrivateDirectoryFailure

    path = Path(r"C:\synthetic")
    evidence = WindowsPathIdentityV1(path.as_posix(), 1, "1" * 32, 1, False, (), True, False)
    attempts: list[int] = []
    held = HeldDirectoryCapability(path, evidence, True, 29, lambda handle: attempts.append(handle) or False)
    policy = module.TrustedWorkspacePolicy(path, evidence, root_capability=held)
    with pytest.raises(PrivateDirectoryFailure) as raised:
        policy.close()
    assert raised.value.reason == "cleanup_failed"
    assert policy.root_capability is held
    with pytest.raises(PrivateDirectoryFailure):
        policy.close()
    assert attempts == [29]


def test_workspace_lease_never_settles_after_failed_tree_delete_and_closed_root(monkeypatch) -> None:
    module = _transfer()
    from mcphub_em_mcp import cst_saved_field_policy as policy
    from mcphub_em_mcp.windows_private_directory import PrivateDirectoryFailure, _UncertainClose

    path = Path(r"C:\synthetic")
    evidence = policy.WindowsPathIdentityV1(path.as_posix(), 1, "1" * 32, 1, False, (), True, False)
    closes: list[int] = []
    deletes: list[int] = []
    held = policy.HeldDirectoryCapability(
        path, evidence, True, 29, lambda handle: closes.append(handle) or True
    )
    nested = PrivateDirectoryFailure(
        "cleanup_failed",
        uncertain_closes=(_UncertainClose("tree_child", 31, OSError("nested close fault")),),
    )

    def fail_delete(handle: int) -> None:
        deletes.append(handle)
        raise nested

    monkeypatch.setattr(policy, "_delete_tree_from_handle", fail_delete)
    lease = module.WorkspaceLease(path, held, policy.WindowsPolicyPlatform().delete_restricted_tree)
    for _attempt in range(2):
        with pytest.raises(PrivateDirectoryFailure) as refused:
            lease.settle()
        assert refused.value.delete_error is nested
        assert lease.settled is False
    assert closes == [29]
    assert deletes == [29]


def _bundle(root: Path) -> Path:
    root.mkdir(parents=True)
    project = root / "model.cst"
    project.write_bytes(b"project")
    result = root / "model" / "Result"
    result.mkdir(parents=True)
    (result / "3d.slim").write_bytes(b"mesh")
    (result / "meta.bin").write_bytes(b"ancillary")
    saved = result / "saved"
    saved.mkdir()
    (saved / "e1.sct").write_bytes(b"field")
    return project


@pytest.mark.asyncio
async def test_failed_cst_settlement_keeps_public_failure_id_and_stage(tmp_path: Path, monkeypatch) -> None:
    module = _transfer()
    from mcphub_em_mcp import cst
    from mcphub_em_mcp import cst_saved_field_policy as policy
    from mcphub_em_mcp.cst_saved_field_daemon_client_windows import DaemonClientFailure
    from mcphub_em_mcp.strict_fastmcp import strict_fastmcp

    project = _bundle(tmp_path / "source")
    expected = module.inventory_manifest_v2(project)
    workspace = tmp_path / "workspace"
    evidence = policy.WindowsPathIdentityV1(
        workspace.as_posix(), 1, "1" * 32, 1, False, (), True, False
    )
    closes: list[int] = []
    held = policy.HeldDirectoryCapability(
        workspace, evidence, True, 29, lambda handle: closes.append(handle) or True
    )
    delete_cause = OSError("PRIVATE_PATH=C:\\synthetic; ACL=S-1-5-21; HANDLE=29")

    def fail_delete(_handle: int) -> None:
        raise delete_cause

    def fail_at_enumerate(stage: str, _relative: str | None) -> None:
        raise module.TransferFailure("cst_saved_field.source_changed", stage)

    monkeypatch.setattr(policy, "_delete_tree_from_handle", fail_delete)
    lease = module.WorkspaceLease(workspace, held, policy.WindowsPolicyPlatform().delete_restricted_tree)
    with pytest.raises(module.TransferFailure) as raised:
        module.AuthorizedBundleTransfer(expected, boundary_hook=fail_at_enumerate).execute(
            project, workspace, workspace_lease=lease
        )
    assert raised.value.failure_id == "cst_saved_field.workspace_settle_failed"
    assert raised.value.stage == "enumerate"
    assert raised.value.workspace_settlement.child_removed is False
    assert lease.settled is False
    assert closes == [29]

    class Snapshot:
        def authorize(self, project_bundle: str):
            assert project_bundle == str(project)
            return {"entry_id": "synthetic", "project_bundle": project_bundle}

    def failed_daemon(_request, _descriptor):
        raise DaemonClientFailure(raised.value.failure_id) from raised.value

    server = strict_fastmcp("cst-settlement-public-test")
    cst._register_saved_field_tool(server, Snapshot(), failed_daemon)
    response = await server.call_tool(
        "cst_sample_saved_field",
        {
            "project_bundle": str(project),
            "expected_project_sha256": None,
            "field": "E",
            "result": {
                "port": 1,
                "mode": 1,
                "frequency_hz": 3e9,
                "frequency_tolerance_hz": 0.0,
                "frame_selector": "frame-e1",
                "expected_field_sha256": None,
                "expected_mesh_sha256": None,
                "adaptive_pass": None,
            },
            "points": [{"id": "p1", "xyz": [1.0, 2.0, 3.0]}],
            "coordinate_unit": "mm",
            "allow_solve": False,
            "max_points": 1,
        },
    )
    assert response.isError is True
    assert response.structuredContent is None
    assert len(response.content) == 1
    assert response.content[0].text == "cst_saved_field.workspace_settle_failed"
    assert "PRIVATE_PATH" not in json.dumps(response.model_dump(mode="json"))


def test_manifest_v2_is_complete_canonical_and_order_independent(tmp_path: Path) -> None:
    module = _transfer()
    project = _bundle(tmp_path / "source")
    first = module.inventory_manifest_v2(project)
    second = module.inventory_manifest_v2(project, enumeration_order="reverse")
    assert first == second
    assert first.schema == "sha256-canonical-file-list-v2"
    assert [row.path for row in first.rows] == sorted(
        (row.path for row in first.rows), key=lambda value: value.encode("utf-8")
    )
    assert {row.path for row in first.rows} == {
        "model.cst",
        "model/Result/3d.slim",
        "model/Result/meta.bin",
        "model/Result/saved/e1.sct",
    }
    assert all(row.type == "regular" and row.stream == "::$DATA" for row in first.rows)


@pytest.mark.parametrize(
    "boundary",
    ["enumerate", "pre_open", "read", "copy", "source_close", "destination_enumerate", "pre_commit"],
)
@pytest.mark.parametrize("mutation", ["add", "remove", "rename", "replace", "size", "hash", "metadata"])
def test_saved_field_complete_manifest_transfer(tmp_path: Path, boundary: str, mutation: str) -> None:
    module = _transfer()
    project = _bundle(tmp_path / "source")
    expected = module.inventory_manifest_v2(project)
    workspace = tmp_path / "workspace"
    vendor_calls: list[str] = []

    def mutate(stage: str, _relative: str | None) -> None:
        if stage != boundary:
            return
        ancillary = project.with_suffix("") / "Result" / "meta.bin"
        if mutation == "add":
            (project.with_suffix("") / "Result" / "added.bin").write_bytes(b"added")
        elif mutation == "remove":
            ancillary.unlink(missing_ok=True)
        elif mutation == "rename":
            if ancillary.exists():
                ancillary.rename(ancillary.with_name("renamed.bin"))
        elif mutation in {"replace", "hash"}:
            ancillary.write_bytes(b"changed")
        elif mutation == "size":
            ancillary.write_bytes(b"a different size")
        else:
            ancillary.touch()

    transfer = module.AuthorizedBundleTransfer(expected, boundary_hook=mutate)
    with pytest.raises(module.TransferFailure) as raised:
        transfer.execute(project, workspace, on_vendor_start=lambda _snapshot: vendor_calls.append("vendor"))
    assert raised.value.failure_id in {
        "cst_saved_field.source_changed",
        "cst_saved_field.authorized_copy_changed",
    }
    assert vendor_calls == []
    assert not workspace.exists()


def test_transfer_exact_destination_equality_commits_one_snapshot(tmp_path: Path) -> None:
    module = _transfer()
    project = _bundle(tmp_path / "source")
    expected = module.inventory_manifest_v2(project)
    workspace = tmp_path / "workspace"
    seen = []
    snapshot = module.AuthorizedBundleTransfer(expected).execute(
        project, workspace, on_vendor_start=seen.append
    )
    assert snapshot.manifest == expected
    assert all(row.stream == "::$DATA" for row in snapshot.manifest.rows)
    assert len({(row.path, row.sha256) for row in snapshot.manifest.rows}) == len(snapshot.manifest.rows)
    assert seen == [snapshot]
    assert (workspace / "model.cst").read_bytes() == b"project"
    snapshot.settle()
    assert not workspace.exists()


def test_transfer_workspace_creation_is_transactional_and_preserves_siblings(tmp_path: Path) -> None:
    module = _transfer()
    project = _bundle(tmp_path / "source")
    expected = module.inventory_manifest_v2(project)
    parent = tmp_path / "workspaces"
    parent.mkdir()
    sibling = parent / "sibling"
    sibling.mkdir()
    child = parent / "child"
    for stage in ("create", "permission", "identity", "initialize", "before_transfer"):
        with pytest.raises(module.TransferFailure) as raised:
            module.create_workspace_lease(child, fail_stage=stage)
        settlement = raised.value.workspace_settlement
        assert settlement is not None
        assert settlement.stage == stage
        assert type(settlement.child_removed) is bool
        assert type(settlement.lease_transferred) is bool
        assert not child.exists()
        assert sibling.is_dir()
    lease = module.create_workspace_lease(child)
    transfer = module.AuthorizedBundleTransfer(expected)
    snapshot = transfer.execute(project, lease.path, workspace_lease=lease)
    snapshot.settle()
    assert not child.exists()
    assert sibling.is_dir()


def test_saved_field_budget_boundaries(tmp_path: Path) -> None:
    module = _transfer()
    project = _bundle(tmp_path / "source")
    expected = module.inventory_manifest_v2(project)
    budgets = (
        module.TransferBudget(max_depth=2),
        module.TransferBudget(max_entries=len(expected.rows) - 1),
        module.TransferBudget(max_files=len(expected.rows) - 1),
        module.TransferBudget(max_file_bytes=6),
        module.TransferBudget(max_total_bytes=10),
        module.TransferBudget(absolute_deadline=0.0),
    )
    for index, budget in enumerate(budgets):
        workspace = tmp_path / f"workspace-{index}"
        with pytest.raises(module.TransferFailure) as raised:
            module.AuthorizedBundleTransfer(expected, budget=budget).execute(project, workspace)
        assert raised.value.failure_id == "cst_saved_field.resource_limit_exceeded"
        assert not workspace.exists()


@pytest.mark.parametrize(
    "budget",
    [
        lambda module: module.TransferBudget(max_depth=2),
        lambda module: module.TransferBudget(max_entries=3),
        lambda module: module.TransferBudget(max_files=3),
        lambda module: module.TransferBudget(max_file_bytes=6),
        lambda module: module.TransferBudget(max_total_bytes=10),
        lambda module: module.TransferBudget(absolute_deadline=0.0),
    ],
)
def test_inventory_rejects_each_crossing_budget_before_copy(tmp_path: Path, budget) -> None:
    module = _transfer()
    project = _bundle(tmp_path / "source")
    with pytest.raises(module.TransferFailure) as raised:
        module.inventory_manifest_v2(project, budget=budget(module))
    assert raised.value.failure_id == "cst_saved_field.resource_limit_exceeded"


@pytest.mark.parametrize(
    "mutation",
    ["missing", "extra", "path", "type", "stream", "size", "hash", "cardinality"],
)
def test_destination_mismatch_removes_workspace_with_complete_settlement(
    tmp_path: Path, mutation: str
) -> None:
    module = _transfer()
    project = _bundle(tmp_path / "source")
    expected = module.inventory_manifest_v2(project)
    workspace = tmp_path / "workspace"
    vendor_calls: list[object] = []

    def mutate(stage: str, _relative: str | None) -> None:
        if stage != "destination_enumerate":
            return
        ancillary = workspace / "model" / "Result" / "meta.bin"
        if mutation == "missing":
            ancillary.unlink()
        elif mutation == "extra":
            (workspace / "model" / "Result" / "extra.bin").write_bytes(b"extra")
        elif mutation == "path":
            ancillary.rename(ancillary.with_name("renamed.bin"))
        elif mutation == "type":
            ancillary.unlink()
            ancillary.mkdir()
        elif mutation == "stream":
            Path(f"{ancillary}:hidden").write_bytes(b"hidden")
        elif mutation == "size":
            ancillary.write_bytes(b"different-size")
        elif mutation == "hash":
            ancillary.write_bytes(b"changed!!")
        else:
            (workspace / "model" / "Result" / "another.bin").write_bytes(b"another")

    transfer = module.AuthorizedBundleTransfer(expected, boundary_hook=mutate)
    with pytest.raises(module.TransferFailure) as raised:
        transfer.execute(project, workspace, on_vendor_start=vendor_calls.append)
    assert raised.value.failure_id == "cst_saved_field.authorized_copy_changed"
    assert raised.value.workspace_settlement is not None
    assert raised.value.workspace_settlement.stage == "destination_enumerate"
    assert raised.value.workspace_settlement.child_removed is True
    assert raised.value.workspace_settlement.lease_transferred is False
    assert vendor_calls == []
    assert not workspace.exists()


@pytest.mark.skipif(not hasattr(Path, "is_junction"), reason="requires Windows NTFS streams")
def test_destination_alternate_stream_is_rejected_and_settled(tmp_path: Path) -> None:
    module = _transfer()
    project = _bundle(tmp_path / "source")
    expected = module.inventory_manifest_v2(project)
    workspace = tmp_path / "workspace"

    def add_stream(stage: str, _relative: str | None) -> None:
        if stage == "destination_enumerate":
            Path(f"{workspace / 'model' / 'Result' / 'meta.bin'}:canary").write_bytes(b"hidden")

    with pytest.raises(module.TransferFailure) as raised:
        module.AuthorizedBundleTransfer(expected, boundary_hook=add_stream).execute(project, workspace)
    assert raised.value.failure_id == "cst_saved_field.authorized_copy_changed"
    assert raised.value.workspace_settlement is not None
    assert not workspace.exists()


@pytest.mark.skipif(os.name != "nt", reason="requires native RootDirectory-relative open")
def test_native_relative_owner_stays_on_held_root_across_name_swap(tmp_path: Path) -> None:
    module = _transfer()
    root = tmp_path / "root"
    moved = tmp_path / "moved"
    root.mkdir()
    (root / "input.bin").write_bytes(b"trusted")
    with module._relative_file_owner(root) as owner:  # noqa: SLF001
        root.rename(moved)
        root.mkdir()
        (root / "input.bin").write_bytes(b"attacker")
        source_fd = owner.open("input.bin")
        try:
            assert os.read(source_fd, 7) == b"trusted"
        finally:
            os.close(source_fd)
        destination_fd = owner.open("created.bin", create=True)
        try:
            os.write(destination_fd, b"owned")
        finally:
            os.close(destination_fd)
    assert (moved / "created.bin").read_bytes() == b"owned"
    assert not (root / "created.bin").exists()
