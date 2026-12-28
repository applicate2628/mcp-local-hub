"""Real Windows custody checks for a fresh private directory."""

from __future__ import annotations

import asyncio
import ctypes
import hashlib
import importlib
import importlib.util
import os
import subprocess
from contextlib import ExitStack
from dataclasses import replace
from pathlib import Path

import pytest

pytestmark = pytest.mark.skipif(os.name != "nt", reason="Windows native directory custody")


def _private():
    name = "mcphub_em_mcp.windows_private_directory"
    assert importlib.util.find_spec(name) is not None, "neutral private directory owner is missing"
    return importlib.import_module(name)


def test_private_spelling_accepts_only_complete_ordinal_case_equivalence() -> None:
    identity = importlib.import_module("mcphub_em_mcp.windows_path_identity")
    raw = r"C:\MiXeD\child"
    evidence = identity.WindowsPathIdentityV1(
        canonical_path=r"c:\mixed\CHILD",
        volume_serial=7,
        file_id="f" * 32,
        link_count=1,
        reparse=False,
        streams=(),
        long_name_exact=False,
        short_name_present=False,
        long_form_path=r"c:\MIXED\Child",
    )
    assert evidence.canonical_path != raw
    assert not evidence.long_name_exact
    identity.validate_private_path_evidence(raw, evidence, kind="directory")
    for changes in (
        {"canonical_path": r"C:\MiXeD\other"},
        {"long_form_path": r"C:\MIXED\other"},
        {"long_form_path": r"C:\MIXED\CHILD~1"},
        {"long_form_path": ""},
        {"volume_serial": 0},
        {"file_id": "0" * 32},
        {"link_count": 2},
        {"reparse": True},
        {"streams": ("::$DATA",)},
        {"short_name_present": True},
    ):
        with pytest.raises(identity.PathIdentityFailure) as refused:
            identity.validate_private_path_evidence(
                raw, replace(evidence, **changes), kind="directory"
            )
        assert refused.value.reason == "identity"


def test_private_spelling_refuses_comparison_api_failure(monkeypatch) -> None:
    identity = importlib.import_module("mcphub_em_mcp.windows_path_identity")
    raw = r"C:\MiXeD\child"
    evidence = identity.WindowsPathIdentityV1(
        canonical_path=r"c:\mixed\CHILD",
        volume_serial=7,
        file_id="f" * 32,
        link_count=1,
        reparse=False,
        streams=(),
        long_name_exact=False,
        short_name_present=False,
        long_form_path=r"c:\MIXED\Child",
    )
    monkeypatch.setattr(identity, "_ordinal_case_equal", lambda _left, _right: False)
    with pytest.raises(identity.PathIdentityFailure) as refused:
        identity.validate_private_path_evidence(raw, evidence, kind="directory")
    assert refused.value.reason == "identity"


def test_mixed_case_held_parent_creates_private_child_and_settles_it(tmp_path: Path) -> None:
    private = _private()
    parent = tmp_path / "MiXeD-Parent"
    parent.mkdir()
    alternate = parent.with_name(parent.name.swapcase())
    if not alternate.is_dir() or not os.path.samefile(parent, alternate):
        parent.rmdir()
        pytest.skip("test volume has no case-insensitive alias for this directory")
    owned = None
    try:
        owned = private.create_private_directory(alternate)
        assert owned.evidence.file_id != "0" * 32
        assert owned.evidence.volume_serial != 0
        assert owned.restricted is True
        assert owned.evidence.canonical_path != str(owned.path)
        assert owned.revalidate().file_id == owned.evidence.file_id
        (owned.path / "synthetic.sidecar").write_bytes(b"owned")
        assert (owned.path / "synthetic.sidecar").read_bytes() == b"owned"
    finally:
        if owned is not None:
            try:
                owned.delete_tree(children_settled=True)
            finally:
                owned.close()
        parent.rmdir()
    assert not owned.path.exists()


def test_held_leaf_binds_one_read_and_blocks_replacement_under_mixed_case_parent(tmp_path: Path) -> None:
    private = _private()
    parent = tmp_path / "MiXeD"
    parent.mkdir()
    alternate = parent.with_name(parent.name.swapcase())
    if not alternate.is_dir() or not os.path.samefile(parent, alternate):
        pytest.skip("test volume has no case-insensitive alias for this directory")
    owner = private.create_private_directory(alternate)
    leaf = owner.path / "Model.aedt"
    replacement = owner.path / "replacement.aedt"
    try:
        leaf.write_bytes(b"original")
        replacement.write_bytes(b"replacement")
        with owner.held_read_leaf("mODEL.AEDT", maximum=64) as (identity, data):
            assert data == b"original"
            assert identity.canonical_path != str(owner.path / "mODEL.AEDT")
            with pytest.raises(PermissionError):
                replacement.replace(leaf)
            with pytest.raises(PermissionError):
                leaf.write_bytes(b"overwrite")
            assert leaf.read_bytes() == b"original"
        replacement.replace(leaf)
        assert owner.read_leaf("Model.aedt", maximum=64) == b"replacement"
    finally:
        try:
            owner.delete_tree(children_settled=True)
        finally:
            owner.close()


@pytest.mark.parametrize("operation_failed", (False, True))
def test_two_held_member_close_faults_preserve_all_uncertain_handles(tmp_path, monkeypatch, operation_failed):
    private = _private()
    owner = private.create_private_directory(tmp_path)
    names = ("first.fld", "second.fld")
    content = b"fixture"
    digest = hashlib.sha256(content).hexdigest()
    for name in names:
        (owner.path / name).write_bytes(content)

    original_open = private._open_relative_native
    original_close = private._close_handle
    opened = {}
    attempts = []
    close_faults = {name: OSError(f"synthetic close fault for {name}") for name in names}
    primary = ValueError("synthetic query error") if operation_failed else None

    def watch_open(*args, **kwargs):
        handle = original_open(*args, **kwargs)
        name = args[1]
        if name in names and kwargs.get("stable_read"):
            opened[name] = handle
        return handle

    def fault_after_close(kernel32, handle):
        attempts.append(handle)
        original_close(kernel32, handle)
        for name, leaf_handle in opened.items():
            if handle == leaf_handle:
                raise close_faults[name]

    monkeypatch.setattr(private, "_open_relative_native", watch_open)
    monkeypatch.setattr(private, "_close_handle", fault_after_close)
    try:
        with pytest.raises(private.PrivateDirectoryFailure) as member_error, ExitStack() as held:
            for name in names:
                held.enter_context(owner.hold_verified_member((name,), maximum=len(content), sha256=digest))
            if primary is not None:
                raise primary
        with pytest.raises(private.PrivateDirectoryFailure) as refused_delete:
            owner.delete_tree(children_settled=True)
        assert refused_delete.value is member_error.value
        with pytest.raises(private.PrivateDirectoryFailure) as owner_error:
            owner.close()
        with pytest.raises(private.PrivateDirectoryFailure) as repeated_error:
            owner.close()

        expected = tuple(opened[name] for name in reversed(names))
        expected_causes = tuple(close_faults[name] for name in reversed(names))
        for failure in (member_error.value, owner_error.value, repeated_error.value):
            assert failure.reason == "cleanup_failed"
            assert failure.uncertain_handles == expected
            assert tuple(uncertain.cause for uncertain in failure.uncertain_closes) == expected_causes
            assert failure.original_error is primary
        assert all(attempts.count(handle) == 1 for handle in expected)
    finally:
        if not owner._close_attempted:
            if owner._quarantine is None:
                owner.close()
            else:
                with pytest.raises(private.PrivateDirectoryFailure, match="cleanup_failed"):
                    owner.close()


def test_held_result_read_refuses_hard_link_to_foreign_leaf(tmp_path: Path) -> None:
    private = _private()
    identity = importlib.import_module("mcphub_em_mcp.windows_path_identity")
    foreign = tmp_path / "foreign.json"
    foreign.write_bytes(b"foreign")
    owner = private.create_private_directory(tmp_path)
    try:
        result = owner.path / "result.json"
        os.link(foreign, result)
        with pytest.raises(identity.PathIdentityFailure):
            owner.read_leaf("result.json", maximum=64)
        result.unlink()
        assert foreign.read_bytes() == b"foreign"
    finally:
        try:
            owner.delete_tree(children_settled=True)
        finally:
            owner.close()


def test_fresh_child_is_private_at_native_create_under_broad_parent(tmp_path: Path, monkeypatch) -> None:
    private = _private()
    parent = tmp_path / "broad-parent"
    parent.mkdir()
    grant = subprocess.run(
        ["icacls", str(parent), "/grant", "*S-1-1-0:(OI)(CI)(RX)"],
        capture_output=True,
        check=False,
    )
    assert grant.returncode == 0
    assert not private._owner_only_access(parent)

    observed_at_create: list[bool] = []
    original_open = private._open_relative_native

    def observe_create(*args, **kwargs):
        handle = original_open(*args, **kwargs)
        if kwargs.get("create"):
            observed_at_create.append(private._owner_only_access_handle(handle))
        return handle

    monkeypatch.setattr(private, "_open_relative_native", observe_create)
    owned = private.create_private_directory(parent)
    try:
        assert observed_at_create == [True]
        assert owned.restricted is True
        assert owned.evidence.canonical_path == str(owned.path)
        assert owned.evidence.file_id != "0" * 32
        assert not owned.evidence.reparse
        assert owned.path.parent == parent
        (owned.path / "query.py").write_bytes(b"synthetic script")
        (owned.path / "project.aedt.lock").write_bytes(b"synthetic sidecar")
        assert (owned.path / "project.aedt.lock").read_bytes() == b"synthetic sidecar"
    finally:
        try:
            owned.delete_tree(children_settled=True)
        finally:
            owned.close()
    assert not owned.path.exists()


def test_row_to_open_reparse_swap_refuses_delete_and_preserves_sibling(tmp_path: Path, monkeypatch) -> None:
    private = _private()
    sibling = tmp_path / "sibling"
    sibling.mkdir()
    sentinel = sibling / "sentinel.bin"
    sentinel.write_bytes(b"unrelated")
    owned = private.create_private_directory(tmp_path)
    swap = owned.path / "swap"
    swap.mkdir()
    native_rows = private._native_directory_rows
    swapped = False

    def rows_then_swap(handle: int):
        nonlocal swapped
        rows = list(native_rows(handle))
        if handle == owned.handle and not swapped:
            assert ("swap", True, False) in rows
            swap.rmdir()
            try:
                os.symlink(sibling, swap, target_is_directory=True)
            except OSError as exc:
                pytest.skip(f"directory symlink unavailable: {exc.winerror}")
            swapped = True
        yield from rows

    monkeypatch.setattr(private, "_native_directory_rows", rows_then_swap)
    try:
        with pytest.raises(OSError, match="reparse"):
            owned.delete_tree(children_settled=True)
        assert swapped
        assert sentinel.read_bytes() == b"unrelated"
        assert owned.path.exists()
    finally:
        owned.close()
        if swap.is_symlink():
            swap.unlink()
        if owned.path.exists():
            owned.path.rmdir()


def test_name_collision_never_adopts_existing_child(tmp_path: Path, monkeypatch) -> None:
    private = _private()
    first = "a" * 32
    second = "b" * 32
    existing = tmp_path / f"mcphub-private-{first}"
    existing.mkdir()
    sentinel = existing / "sentinel.bin"
    sentinel.write_bytes(b"keep")
    names = iter((first, second))
    monkeypatch.setattr(private.secrets, "token_hex", lambda _size: next(names))

    owned = private.create_private_directory(tmp_path)
    try:
        assert owned.path.name == f"mcphub-private-{second}"
        assert sentinel.read_bytes() == b"keep"
    finally:
        try:
            owned.delete_tree(children_settled=True)
        finally:
            owned.close()
    assert sentinel.read_bytes() == b"keep"


def test_parent_reparse_is_refused_during_held_lineage_proof(tmp_path: Path) -> None:
    private = _private()
    real = tmp_path / "real"
    real.mkdir()
    alias = tmp_path / "alias"
    try:
        os.symlink(real, alias, target_is_directory=True)
    except OSError as exc:
        pytest.skip(f"directory symlink unavailable: {exc.winerror}")
    held: list[int] = []
    try:
        with pytest.raises(private.PathIdentityFailure) as raised:
            held = private._hold_parent_lineage(alias)
        assert raised.value.reason == "identity"
        assert not list(real.iterdir())
    finally:
        kernel32 = private._kernel32()
        for handle in reversed(held):
            private._close_handle(kernel32, handle)
        alias.unlink()


def test_unc_parent_is_rejected_before_any_drive_or_filesystem_probe(monkeypatch) -> None:
    private = _private()

    def unexpected_drive(_self, _drive):
        raise AssertionError("UNC path reached drive probe")

    monkeypatch.setattr(private.WindowsPathPlatform, "drive_is_local", unexpected_drive)
    with pytest.raises(private.PathIdentityFailure) as raised:
        private.create_private_directory(Path(r"\\server\share\workspace"))
    assert raised.value.reason == "namespace"


def test_mapped_remote_parent_is_refused_before_open(tmp_path: Path, monkeypatch) -> None:
    private = _private()
    monkeypatch.setattr(private.WindowsPathPlatform, "drive_is_local", lambda _self, _drive: False)

    def unexpected_open(*_args, **_kwargs):
        raise AssertionError("remote drive reached filesystem open")

    monkeypatch.setattr(private, "_open_nofollow", unexpected_open)
    with pytest.raises(private.PathIdentityFailure) as raised:
        private.create_private_directory(tmp_path)
    assert raised.value.reason == "open"


def test_unsettled_child_retains_tree_then_settled_delete_releases_every_handle(tmp_path: Path) -> None:
    private = _private()
    sibling = tmp_path / "sibling.bin"
    sibling.write_bytes(b"preserve")
    owned = private.create_private_directory(tmp_path)
    handles = (owned.handle, *owned._parent_handles)
    (owned.path / "synthetic.sidecar").write_bytes(b"owned")
    try:
        with pytest.raises(private.PrivateDirectoryFailure) as raised:
            owned.delete_tree(children_settled=False)
        assert raised.value.reason == "children_unsettled"
        assert raised.value.retained_path == owned.path
        assert owned.path.is_dir()
        assert sibling.read_bytes() == b"preserve"
        owned.delete_tree(children_settled=True)
    finally:
        owned.close()
    assert not owned.path.exists()
    assert sibling.read_bytes() == b"preserve"
    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    for handle in handles:
        flags = ctypes.c_ulong()
        assert not kernel32.GetHandleInformation(ctypes.c_void_p(handle), ctypes.byref(flags))
        assert ctypes.get_last_error() == 6


def test_failed_acl_readback_deletes_only_new_empty_leaf_and_closes_handles(
    tmp_path: Path, monkeypatch
) -> None:
    private = _private()
    sibling = tmp_path / "sibling.bin"
    sibling.write_bytes(b"preserve")
    created: list[tuple[Path, int]] = []
    parent_handles: list[int] = []
    original_open = private._open_relative_native
    original_hold = private._hold_parent_lineage

    def record_open(parent_handle, name, **kwargs):
        handle = original_open(parent_handle, name, **kwargs)
        if kwargs.get("create"):
            created.append((tmp_path / name, handle))
        return handle

    def record_hold(parent):
        handles = original_hold(parent)
        parent_handles.extend(handles)
        return handles

    monkeypatch.setattr(private, "_open_relative_native", record_open)
    monkeypatch.setattr(private, "_hold_parent_lineage", record_hold)
    monkeypatch.setattr(private, "_owner_only_access_handle", lambda _handle: False)
    try:
        with pytest.raises(private.PrivateDirectoryFailure) as raised:
            private.create_private_directory(tmp_path)
        assert raised.value.reason == "access"
        assert len(created) == 1
        assert not created[0][0].exists()
        assert sibling.read_bytes() == b"preserve"
        kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
        for handle in (created[0][1], *parent_handles):
            flags = ctypes.c_ulong()
            assert not kernel32.GetHandleInformation(ctypes.c_void_p(handle), ctypes.byref(flags))
            assert ctypes.get_last_error() == 6
    finally:
        for path, _handle in created:
            if path.is_dir() and not path.is_symlink():
                path.rmdir()


def test_cancel_without_settlement_closes_handles_but_retains_exact_empty_leaf(tmp_path: Path) -> None:
    private = _private()
    owned = private.create_private_directory(tmp_path)
    handles = (owned.handle, *owned._parent_handles)
    try:
        try:
            raise asyncio.CancelledError
        except asyncio.CancelledError:
            owned.close()
        owned.close()
        assert owned.path.is_dir()
        assert list(owned.path.iterdir()) == []
        kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
        for handle in handles:
            flags = ctypes.c_ulong()
            assert not kernel32.GetHandleInformation(ctypes.c_void_p(handle), ctypes.byref(flags))
            assert ctypes.get_last_error() == 6
    finally:
        if owned.path.is_dir() and not owned.path.is_symlink():
            owned.path.rmdir()


@pytest.mark.parametrize("close_before_error", [False, True])
def test_failed_close_quarantines_token_without_retrying_numeric_handle(
    tmp_path: Path, monkeypatch, close_before_error: bool
) -> None:
    private = _private()
    owned = private.create_private_directory(tmp_path)
    child_handle = owned.handle
    parent_handles = tuple(owned._parent_handles)
    original_close = private._close_handle
    attempts: list[int] = []

    def fail_before_close(kernel32, handle: int) -> None:
        attempts.append(handle)
        if handle == child_handle:
            if close_before_error:
                original_close(kernel32, handle)
            raise private.PathIdentityFailure("open")
        original_close(kernel32, handle)

    monkeypatch.setattr(private, "_close_handle", fail_before_close)
    try:
        with pytest.raises(private.PrivateDirectoryFailure) as raised:
            owned.close()
        assert raised.value.reason == "cleanup_failed"
        assert child_handle in raised.value.uncertain_handles
        assert attempts == [child_handle, *reversed(parent_handles)]
        assert owned._closed is False

        for operation in (owned.close, owned.revalidate):
            with pytest.raises(private.PrivateDirectoryFailure) as refused:
                operation()
            assert refused.value.reason == "cleanup_failed"
        with pytest.raises(private.PrivateDirectoryFailure) as refused:
            owned.delete_tree(children_settled=True)
        assert refused.value.reason == "cleanup_failed"
        assert attempts == [child_handle, *reversed(parent_handles)]
    finally:
        monkeypatch.setattr(private, "_close_handle", original_close)
        if not close_before_error:
            original_close(private._kernel32(), child_handle)
        if owned.path.is_dir() and not owned.path.is_symlink():
            owned.path.rmdir()


def test_parent_proof_close_fault_attempts_every_held_handle(tmp_path: Path, monkeypatch) -> None:
    private = _private()
    original_close = private._close_handle
    original_open = private._open_nofollow
    original_parent_open = private._open_parent_for_creation
    original_validate = private.validate_private_path_evidence
    opened: list[int] = []
    attempts: list[int] = []
    confirmed: list[int] = []

    def record_open(*args, **kwargs):
        handle = original_open(*args, **kwargs)
        opened.append(handle)
        return handle

    def record_parent_open(*args, **kwargs):
        handle = original_parent_open(*args, **kwargs)
        opened.append(handle)
        return handle

    def fail_proof(raw, evidence, *, kind):
        if raw == str(tmp_path):
            raise private.PathIdentityFailure("identity")
        original_validate(raw, evidence, kind=kind)

    def fail_first_close(kernel32, handle: int) -> None:
        attempts.append(handle)
        if len(attempts) == 1:
            raise private.PathIdentityFailure("open")
        original_close(kernel32, handle)
        confirmed.append(handle)

    monkeypatch.setattr(private, "_open_nofollow", record_open)
    monkeypatch.setattr(private, "_open_parent_for_creation", record_parent_open)
    monkeypatch.setattr(private, "validate_private_path_evidence", fail_proof)
    monkeypatch.setattr(private, "_close_handle", fail_first_close)
    try:
        with pytest.raises(private.PrivateDirectoryFailure) as raised:
            private._hold_parent_lineage(tmp_path)
        assert raised.value.reason == "cleanup_failed"
        assert isinstance(raised.value.original_error, private.PathIdentityFailure)
        assert raised.value.original_error.reason == "identity"
        assert len(opened) >= 3
        assert attempts == list(reversed(opened))
        assert raised.value.uncertain_handles == (attempts[0],)
    finally:
        monkeypatch.setattr(private, "_close_handle", original_close)
        for handle in reversed(opened):
            if handle not in confirmed:
                original_close(private._kernel32(), handle)


@pytest.mark.parametrize("delete_fails", [False, True])
def test_create_failure_preserves_delete_and_close_causes(
    tmp_path: Path, monkeypatch, delete_fails: bool
) -> None:
    private = _private()
    original_close = private._close_handle
    original_open = private._open_relative_native
    original_hold = private._hold_parent_lineage
    created: list[tuple[Path, int]] = []
    parents: list[int] = []
    attempts: list[int] = []

    def record_open(parent_handle, name, **kwargs):
        handle = original_open(parent_handle, name, **kwargs)
        if kwargs.get("create"):
            created.append((tmp_path / name, handle))
        return handle

    def record_hold(parent):
        handles = original_hold(parent)
        parents.extend(handles)
        return handles

    def close_after_native(kernel32, handle: int) -> None:
        attempts.append(handle)
        original_close(kernel32, handle)
        if created and handle == created[0][1]:
            raise private.PathIdentityFailure("open")

    monkeypatch.setattr(private, "_open_relative_native", record_open)
    monkeypatch.setattr(private, "_hold_parent_lineage", record_hold)
    monkeypatch.setattr(private, "_owner_only_access_handle", lambda _handle: False)
    monkeypatch.setattr(private, "_close_handle", close_after_native)
    if delete_fails:

        def fail_delete(_handle: int) -> None:
            raise OSError("delete fault")

        monkeypatch.setattr(private, "_delete_tree_from_handle", fail_delete)
    try:
        with pytest.raises(private.PrivateDirectoryFailure) as raised:
            private.create_private_directory(tmp_path)
        assert raised.value.reason == "cleanup_failed"
        assert isinstance(raised.value.original_error, private.PrivateDirectoryFailure)
        assert raised.value.original_error.reason == "access"
        assert (raised.value.delete_error is not None) is delete_fails
        assert len(created) == 1
        assert attempts == [created[0][1], *reversed(parents)]
        assert raised.value.uncertain_handles == (created[0][1],)
        assert raised.value.retained_path == created[0][0]
    finally:
        monkeypatch.setattr(private, "_close_handle", original_close)
        if created and created[0][0].is_dir() and not created[0][0].is_symlink():
            created[0][0].rmdir()


def test_create_failure_carries_nested_uncertain_close_before_outer_closes(
    tmp_path: Path, monkeypatch
) -> None:
    private = _private()
    original_close = private._close_handle
    original_hold = private._hold_parent_lineage
    parents: list[int] = []
    attempts: list[int] = []
    nested_cause = OSError("nested close fault")
    nested_delete = OSError("nested delete fault")
    nested = private.PrivateDirectoryFailure(
        "cleanup_failed",
        uncertain_closes=(private._UncertainClose("nested[0]", 23, nested_cause),),
        delete_error=nested_delete,
    )

    def record_hold(parent: Path) -> list[int]:
        handles = original_hold(parent)
        parents.extend(handles)
        return handles

    def record_close(kernel32, handle: int) -> None:
        attempts.append(handle)
        original_close(kernel32, handle)

    def fail_delete(_handle: int) -> None:
        raise nested

    monkeypatch.setattr(private, "_hold_parent_lineage", record_hold)
    monkeypatch.setattr(private, "_owner_only_access_handle", lambda _handle: False)
    monkeypatch.setattr(private, "_delete_tree_from_handle", fail_delete)
    monkeypatch.setattr(private, "_close_handle", record_close)
    try:
        with pytest.raises(private.PrivateDirectoryFailure) as raised:
            private.create_private_directory(tmp_path)
        assert raised.value.reason == "cleanup_failed"
        assert raised.value.original_error.reason == "access"
        assert raised.value.delete_error is nested
        assert raised.value.delete_error.delete_error is nested_delete
        assert raised.value.uncertain_closes[:1] == nested.uncertain_closes
        assert raised.value.uncertain_handles == (23,)
        assert len(parents) >= 3
        assert len(attempts) == len(parents) + 1
        assert attempts[1:] == list(reversed(parents))
    finally:
        monkeypatch.setattr(private, "_close_handle", original_close)
        for child in tmp_path.glob("mcphub-private-*"):
            if child.is_dir() and not child.is_symlink():
                child.rmdir()


@pytest.mark.parametrize(
    "close_before_error,delete_fails",
    [(False, False), (True, False), (False, True)],
)
def test_nested_delete_close_fault_quarantines_child_but_closes_owned_root(
    tmp_path: Path, monkeypatch, close_before_error: bool, delete_fails: bool
) -> None:
    private = _private()
    owned = private.create_private_directory(tmp_path)
    root_handle = owned.handle
    parent_handles = tuple(owned._parent_handles)
    nested = owned.path / "nested"
    nested.mkdir()
    data = nested / "synthetic.bin"
    data.write_bytes(b"owned")
    sibling = tmp_path / "sibling.bin"
    sibling.write_bytes(b"preserve")
    original_close = private._close_handle
    original_delete = private._mark_native_delete
    attempts: list[int] = []

    def close_first_with_fault(kernel32, handle: int) -> None:
        attempts.append(handle)
        if len(attempts) == 1:
            if close_before_error:
                original_close(kernel32, handle)
            raise private.PathIdentityFailure("open")
        original_close(kernel32, handle)

    def fail_first_delete(handle: int) -> None:
        if not attempts:
            raise OSError("delete fault")
        original_delete(handle)

    monkeypatch.setattr(private, "_close_handle", close_first_with_fault)
    if delete_fails:
        monkeypatch.setattr(private, "_mark_native_delete", fail_first_delete)
    try:
        with pytest.raises(private.PrivateDirectoryFailure) as raised:
            owned.delete_tree(children_settled=True)
        assert raised.value.reason == "cleanup_failed"
        assert len(raised.value.uncertain_handles) == 1
        assert (raised.value.delete_error is not None) is delete_fails
        with pytest.raises(private.PrivateDirectoryFailure) as refused:
            owned.revalidate()
        assert refused.value.reason == "cleanup_failed"
        with pytest.raises(private.PrivateDirectoryFailure) as close_error:
            owned.close()
        assert close_error.value.uncertain_handles == raised.value.uncertain_handles
        assert owned._closed is False
        assert owned.handle == 0
        assert owned._parent_handles == []
        assert attempts[-(len(parent_handles) + 1) :] == [
            root_handle,
            *reversed(parent_handles),
        ]
        attempted_once = tuple(attempts)
        with pytest.raises(private.PrivateDirectoryFailure):
            owned.close()
        with pytest.raises(private.PrivateDirectoryFailure):
            owned.delete_tree(children_settled=True)
        with pytest.raises(private.PrivateDirectoryFailure):
            owned.revalidate()
        assert tuple(attempts) == attempted_once
        assert sibling.read_bytes() == b"preserve"
    finally:
        monkeypatch.setattr(private, "_close_handle", original_close)
        monkeypatch.setattr(private, "_mark_native_delete", original_delete)
        if attempts and not close_before_error:
            original_close(private._kernel32(), attempts[0])
        if data.exists():
            data.unlink()
        if nested.is_dir() and not nested.is_symlink():
            nested.rmdir()
        if owned.path.is_dir() and not owned.path.is_symlink():
            owned.path.rmdir()


@pytest.mark.parametrize("close_before_error", [False, True])
def test_nested_quarantine_never_touches_reused_numeric_handle(monkeypatch, close_before_error: bool) -> None:
    """A failed nested close must not target a later, unrelated owner of that number."""
    private = _private()
    identity = importlib.import_module("mcphub_em_mcp.windows_path_identity")
    path = Path(r"C:\synthetic")
    evidence = identity.WindowsPathIdentityV1(path.as_posix(), 1, "1" * 32, 1, False, (), True, False)
    nested_handle, root_handle, parent_handle = 37, 41, 43
    owners = {nested_handle: "nested", root_handle: "root", parent_handle: "parent"}
    close_attempts: list[int] = []
    delete_attempts: list[int] = []
    close_cause = private.PathIdentityFailure("open")

    def fake_close(_kernel32, handle: int) -> None:
        close_attempts.append(handle)
        assert owners.pop(handle) in {"root", "parent"}

    def fail_nested_delete(handle: int) -> None:
        delete_attempts.append(handle)
        assert handle == root_handle
        try:
            if close_before_error:
                assert owners.pop(nested_handle) == "nested"
            raise close_cause
        except private.PathIdentityFailure:
            if not close_before_error:
                # Another owner closes the still-live handle before reuse.
                assert owners.pop(nested_handle) == "nested"
        owners[nested_handle] = "unrelated"
        raise private.PrivateDirectoryFailure(
            "cleanup_failed",
            uncertain_closes=(private._UncertainClose("nested[0]", nested_handle, close_cause),),
        )

    monkeypatch.setattr(private, "_kernel32", lambda: object())
    monkeypatch.setattr(private, "_evidence_from_handle", lambda *_args: evidence)
    monkeypatch.setattr(private, "validate_private_path_evidence", lambda *_args, **_kwargs: None)
    monkeypatch.setattr(private, "_owner_only_access_handle", lambda _handle: True)
    monkeypatch.setattr(private, "_close_handle", fake_close)
    monkeypatch.setattr(private, "_delete_tree_from_handle", fail_nested_delete)
    owned = private.OwnedPrivateDirectory(path, evidence, True, root_handle, [parent_handle])
    with pytest.raises(private.PrivateDirectoryFailure) as first:
        owned.delete_tree(children_settled=True)
    assert first.value.uncertain_handles == (nested_handle,)
    with pytest.raises(private.PrivateDirectoryFailure):
        owned.close()
    assert owned._closed is False
    for operation in (owned.close, owned.revalidate, lambda: owned.delete_tree(children_settled=True)):
        with pytest.raises(private.PrivateDirectoryFailure):
            operation()
    assert close_attempts == [root_handle, parent_handle]
    assert delete_attempts == [root_handle]
    assert owners == {nested_handle: "unrelated"}
