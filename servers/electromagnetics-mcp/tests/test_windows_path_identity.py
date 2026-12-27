"""Real Windows fault cells for the shared strict source-snapshot owner."""

from __future__ import annotations

import ctypes
import importlib
import importlib.util
import mmap
import os
from ctypes import wintypes
from dataclasses import replace
from pathlib import Path

import pytest

pytestmark = pytest.mark.skipif(os.name != "nt", reason="Win32 handle contract")


def _identity():
    name = "mcphub_em_mcp.windows_path_identity"
    assert importlib.util.find_spec(name) is not None, "neutral Windows path owner is missing"
    return importlib.import_module(name)


def _writable_handle(path: Path) -> int:
    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel32.CreateFileW.argtypes = (
        wintypes.LPCWSTR,
        wintypes.DWORD,
        wintypes.DWORD,
        wintypes.LPVOID,
        wintypes.DWORD,
        wintypes.DWORD,
        wintypes.HANDLE,
    )
    kernel32.CreateFileW.restype = wintypes.HANDLE
    handle = kernel32.CreateFileW(str(path), 0x40000000, 7, None, 3, 0, None)
    if handle in {None, ctypes.c_void_p(-1).value}:
        raise ctypes.WinError(ctypes.get_last_error())
    return int(handle)


def _close(handle: int) -> None:
    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel32.CloseHandle.argtypes = (wintypes.HANDLE,)
    kernel32.CloseHandle.restype = wintypes.BOOL
    assert kernel32.CloseHandle(wintypes.HANDLE(handle))


def test_stable_source_snapshot_returns_same_handle_bytes_and_identity(tmp_path: Path) -> None:
    identity = _identity()
    source = tmp_path / "source.aedt"
    source.write_bytes(b"saved-project-v1")

    snapshot = identity.snapshot_source_file(str(source), maximum=64)

    assert snapshot.content == b"saved-project-v1"
    assert snapshot.identity.canonical_path == str(source)
    assert snapshot.identity.file_id != "0" * 32
    assert snapshot.identity.link_count == 1


@pytest.mark.parametrize("device_class", ("harddisk", "volume_guid"))
def test_source_snapshot_proves_direct_device_with_unavailable_id_and_streams(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, device_class: str
) -> None:
    """A direct device with no ID/stream capability still yields only settled bytes."""
    identity = _identity()
    source = tmp_path / "source.aedt"
    source.write_bytes(b"saved-project-v1")
    real_target = identity._source_drive_target(identity._kernel32(), str(source)[:2])
    target = (
        real_target
        if device_class == "harddisk"
        else r"\Device\Volume{12345678-1234-1234-1234-123456789abc}"
    )
    real_nt_path = identity._source_nt_path
    real_stream_state = identity._source_stream_state

    def nt_path(kernel32, handle: int) -> str:
        return real_nt_path(kernel32, handle).replace(real_target, target, 1)

    monkeypatch.setattr(identity, "_source_drive_target", lambda _kernel, _drive: target)
    monkeypatch.setattr(identity, "_source_nt_path", nt_path)
    monkeypatch.setattr(identity, "_source_file_id", lambda _kernel, _handle, _serial: ("unavailable", None))
    monkeypatch.setattr(
        identity, "_source_stream_state",
        lambda kernel, handle, kind: ("unsupported", None, real_stream_state(kernel, handle, kind)[2]),
    )

    snapshot = identity.snapshot_source_file(str(source), maximum=64)

    assert snapshot.content == b"saved-project-v1"
    assert snapshot.identity.file_id_state == "unavailable"
    assert snapshot.identity.file_id is None
    assert snapshot.identity.named_streams == "unsupported"
    assert snapshot.identity.streams is None


def test_source_snapshot_rejects_mapping_change_and_releases_handles(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    identity = _identity()
    source = tmp_path / "source.aedt"
    source.write_bytes(b"saved-project-v1")
    target = identity._source_drive_target(identity._kernel32(), str(source)[:2])
    queries = 0

    def mapping(_kernel, _drive):
        nonlocal queries
        queries += 1
        return target if queries == 1 else r"\Device\HarddiskVolume999999"

    monkeypatch.setattr(identity, "_source_drive_target", mapping)
    with pytest.raises(identity.PathIdentityFailure) as raised:
        identity.snapshot_source_file(str(source), maximum=64)
    assert raised.value.reason == "changed"
    assert queries >= 2
    source.rename(tmp_path / "released.aedt")


def test_source_snapshot_rejects_second_read_drift_even_with_stable_metadata(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    identity = _identity()
    source = tmp_path / "source.aedt"
    source.write_bytes(b"saved-project-v1")
    original = identity._read_held_file
    reads = 0

    def read(kernel32, handle: int, maximum: int) -> bytes:
        nonlocal reads
        reads += 1
        content = original(kernel32, handle, maximum)
        return content if reads == 1 else b"saved-project-v2"

    monkeypatch.setattr(identity, "_read_held_file", read)
    with pytest.raises(identity.PathIdentityFailure) as raised:
        identity.snapshot_source_file(str(source), maximum=64)
    assert raised.value.reason == "changed"
    assert reads == 2


@pytest.mark.parametrize(
    "target",
    (
        r"\??\C:\real-root",
        r"\Device\Mup\server\share",
        r"\Device\HarddiskVolume12\subdirectory",
        r"\Device\Volume{12345678-1234-1234-1234-123456789abc}\subdirectory",
        r"\Device\Volume{not-a-guid}",
        "",
    ),
)
def test_source_drive_refuses_non_direct_or_missing_mapping(target: str) -> None:
    identity = _identity()

    class Kernel:
        def GetDriveTypeW(self, _root):
            return 3

        def QueryDosDeviceW(self, _drive, buffer, _length):
            buffer.value = target
            return len(target) + 2 if target else 0

    with pytest.raises(identity.PathIdentityFailure) as raised:
        identity._source_drive_target(Kernel(), "C:")
    assert raised.value.reason == "source_volume_unproved"


def test_source_drive_refuses_non_fixed_even_with_direct_target() -> None:
    identity = _identity()

    class Kernel:
        def GetDriveTypeW(self, _root):
            return 4

        def QueryDosDeviceW(self, _drive, _buffer, _length):
            raise AssertionError("non-fixed drive must not query mapping")

    with pytest.raises(identity.PathIdentityFailure) as raised:
        identity._source_drive_target(Kernel(), "C:")
    assert raised.value.reason == "source_volume_unproved"


@pytest.mark.parametrize(
    "target",
    (
        r"\Device\HarddiskVolume12",
        r"\Device\Volume{12345678-1234-1234-1234-123456789abc}",
    ),
)
def test_source_drive_accepts_complete_direct_mapping(target: str) -> None:
    identity = _identity()

    class Kernel:
        def GetDriveTypeW(self, _root):
            return 3

        def QueryDosDeviceW(self, _drive, buffer, _length):
            buffer.value = target
            return len(target) + 2

    assert identity._source_drive_target(Kernel(), "C:") == target


def test_source_snapshot_refuses_held_nt_device_mismatch_before_read(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    identity = _identity()
    source = tmp_path / "source.aedt"
    source.write_bytes(b"saved-project-v1")
    monkeypatch.setattr(
        identity, "_source_nt_path", lambda _kernel, _handle: "\\Device\\HarddiskVolume999999\\"
    )
    monkeypatch.setattr(
        identity, "_read_held_file", lambda *_args: (_ for _ in ()).throw(AssertionError("read before proof"))
    )
    with pytest.raises(identity.PathIdentityFailure) as raised:
        identity.snapshot_source_file(str(source), maximum=64)
    assert raised.value.reason == "source_volume_unproved"
    source.rename(tmp_path / "released.aedt")


@pytest.mark.parametrize("error", (None, 87, 5))
def test_source_file_id_zero_or_unsupported_is_not_observed(error: int | None) -> None:
    identity = _identity()

    class Kernel:
        def GetFileInformationByHandleEx(self, _handle, _kind, info, _size):
            if error is not None:
                ctypes.set_last_error(error)
                return False
            ctypes.cast(info, ctypes.POINTER(ctypes.c_uint64)).contents.value = 42
            return True

    if error == 5:
        with pytest.raises(OSError):
            identity._source_file_id(Kernel(), 1, 42)
    else:
        assert identity._source_file_id(Kernel(), 1, 42) == ("unavailable", None)


def test_source_snapshot_ignores_unrelated_sibling_directory_time_change(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch,
) -> None:
    identity = _identity()
    parent = tmp_path
    source = parent / "source.aedt"
    sibling = parent / "unrelated.dat"
    source.write_bytes(b"saved-project-v1")
    kernel32 = identity._kernel32()
    ancestor = identity._open_nofollow(kernel32, str(parent), kind="directory", stable=True)
    original_read = identity._read_held_file
    reads: list[bytes] = []
    try:
        directory_before = identity._file_change_token(kernel32, ancestor)

        def read_with_sibling_churn(kernel32, handle: int, maximum: int) -> bytes:
            if not reads:
                sibling.write_bytes(b"unrelated")
                sibling.unlink()
            content = original_read(kernel32, handle, maximum)
            reads.append(content)
            return content

        monkeypatch.setattr(identity, "_read_held_file", read_with_sibling_churn)
        snapshot = identity.snapshot_source_file(str(source), maximum=64)
        assert directory_before != identity._file_change_token(kernel32, ancestor)
        assert snapshot.content == b"saved-project-v1"
        assert reads == [b"saved-project-v1", b"saved-project-v1"]
        assert source.read_bytes() == b"saved-project-v1"
        assert not sibling.exists()
    finally:
        identity._close_handle(kernel32, ancestor)


@pytest.mark.parametrize(
    ("flags", "stream", "expected"),
    (
        (0, None, ("unsupported", None, 42)),
        (0x00040000, "::$DATA", ("observed", ("::$DATA",), 42)),
        (0x00040000, ":extra:$DATA", None),
        (0x00040000, None, None),
    ),
)
def test_source_stream_capability_requires_complete_held_inventory(
    flags: int, stream: str | None, expected: tuple | None
) -> None:
    identity = _identity()

    class WinFunction:
        def __init__(self, callback):
            self.callback = callback

        def __call__(self, *args):
            return self.callback(*args)

    def volume(_handle, _name, _name_size, serial, _max_component, attributes, _fs_name, _fs_size):
        ctypes.cast(serial, ctypes.POINTER(wintypes.DWORD)).contents.value = 42
        ctypes.cast(attributes, ctypes.POINTER(wintypes.DWORD)).contents.value = flags
        return True

    def streams(_handle, _kind, buffer, _length):
        if stream is None:
            ctypes.set_last_error(87)
            return False
        encoded = stream.encode("utf-16-le")
        ctypes.memmove(buffer, b"\0" * 4 + len(encoded).to_bytes(4, "little"), 8)
        ctypes.memmove(ctypes.addressof(buffer) + 24, encoded, len(encoded))
        return True

    class Kernel:
        GetVolumeInformationByHandleW = WinFunction(volume)
        GetFileInformationByHandleEx = WinFunction(streams)

    if expected is None:
        with pytest.raises(identity.PathIdentityFailure) as raised:
            identity._source_stream_state(Kernel(), 1, "file")
        assert raised.value.reason == "source_capability_unproved"
    else:
        assert identity._source_stream_state(Kernel(), 1, "file") == expected


@pytest.mark.parametrize("fault", ("short_alias", "wrong_kind", "refusal", "cancel", "timeout"))
def test_source_fault_closes_every_held_handle(tmp_path: Path, monkeypatch, fault: str) -> None:
    identity = _identity()
    source = tmp_path / "source.aedt"
    source.write_bytes(b"saved-project-v1")
    kernel32 = identity._kernel32()
    original_open = identity._open_nofollow
    original_close = identity._close_handle
    opened: list[int] = []
    closed: list[int] = []
    leaf_handle: int | None = None
    reads = 0

    def open_counted(kernel, raw, **kwargs):
        nonlocal leaf_handle
        handle = original_open(kernel, raw, **kwargs)
        opened.append(handle)
        if raw == str(source):
            leaf_handle = handle
        return handle

    def close_counted(kernel, handle):
        closed.append(handle)
        original_close(kernel, handle)

    monkeypatch.setattr(identity, "_kernel32", lambda: kernel32)
    monkeypatch.setattr(identity, "_open_nofollow", open_counted)
    monkeypatch.setattr(identity, "_close_handle", close_counted)
    if fault == "short_alias":
        original_short = kernel32.GetShortPathNameW
        alias = str(source.with_name("SOURCE~1.AED"))

        def short_alias(raw, buffer, length):
            if raw != str(source):
                return original_short(raw, buffer, length)
            if buffer is not None:
                buffer.value = alias
            return len(alias)

        monkeypatch.setattr(kernel32, "GetShortPathNameW", short_alias)
    elif fault == "wrong_kind":
        original_info = kernel32.GetFileInformationByHandleEx

        class Standard(ctypes.Structure):
            _fields_ = [
                ("AllocationSize", ctypes.c_int64), ("EndOfFile", ctypes.c_int64),
                ("NumberOfLinks", wintypes.DWORD), ("DeletePending", wintypes.BOOLEAN),
                ("Directory", wintypes.BOOLEAN),
            ]

        def wrong_kind(handle, info_class, buffer, length):
            result = original_info(handle, info_class, buffer, length)
            if result and info_class == 1 and handle.value == leaf_handle:
                ctypes.cast(buffer, ctypes.POINTER(Standard)).contents.Directory = 1
            return result

        monkeypatch.setattr(kernel32, "GetFileInformationByHandleEx", wrong_kind)
    else:
        def fail_read(_kernel, _handle, _maximum):
            nonlocal reads
            reads += 1
            if fault == "refusal":
                raise identity.PathIdentityFailure("source_identity_unproved")
            if fault == "cancel":
                raise KeyboardInterrupt
            raise TimeoutError("synthetic held-read deadline")

        monkeypatch.setattr(identity, "_read_held_file", fail_read)
    with pytest.raises(
        identity.PathIdentityFailure if fault in {"short_alias", "wrong_kind", "refusal"}
        else KeyboardInterrupt if fault == "cancel" else identity.PathIdentityFailure
    ) as raised:
        identity.snapshot_source_file(str(source), maximum=64)
    if isinstance(raised.value, identity.PathIdentityFailure):
        assert raised.value.reason == (
            "changed" if fault == "timeout" else "source_identity_unproved"
        )
    assert reads == (0 if fault in {"short_alias", "wrong_kind"} else 1)
    assert opened and leaf_handle is not None
    assert closed == list(reversed(opened))
    source.rename(tmp_path / "released.aedt")


@pytest.mark.parametrize(
    "fault",
    (
        "control", "nt_path", "canonical_path", "volume_serial", "kind", "link_count",
        "reparse", "long_name_exact", "short_name_present", "named_streams",
        "leaf_write", "leaf_change", "leaf_size", "reset_second",
    ),
)
def test_source_after_read_evidence_drift_or_reset_refuses(
    tmp_path: Path, monkeypatch, fault: str
) -> None:
    identity = _identity()
    source = tmp_path / "source.aedt"
    source.write_bytes(b"saved-project-v1")
    original_evidence = identity._source_handle_evidence
    original_token = identity._file_change_token
    original_reset = identity._reset_held_source
    original_read = identity._read_held_file
    reads = 0
    resets = 0

    def read_counted(kernel, handle, maximum):
        nonlocal reads
        value = original_read(kernel, handle, maximum)
        reads += 1
        return value

    def changed_evidence(kernel, handle, raw, kind, target):
        evidence = original_evidence(kernel, handle, raw, kind, target)
        if reads != 2 or raw != str(source.parent) or fault not in {
            "nt_path", "canonical_path", "volume_serial", "kind", "link_count",
            "reparse", "long_name_exact", "short_name_present", "named_streams",
        }:
            return evidence
        changed = {
            "nt_path": evidence.nt_path + "-drift",
            "canonical_path": evidence.canonical_path + "-drift",
            "volume_serial": evidence.volume_serial + 1,
            "kind": "file",
            "link_count": 2,
            "reparse": True,
            "long_name_exact": False,
            "short_name_present": True,
            "named_streams": "unsupported" if evidence.named_streams == "observed" else "observed",
        }
        return replace(evidence, **{fault: changed[fault]})

    def changed_token(kernel, handle):
        token = original_token(kernel, handle)
        if reads and fault in {"leaf_write", "leaf_change", "leaf_size"}:
            offset = {"leaf_write": 0, "leaf_change": 1, "leaf_size": 2}[fault]
            return tuple(value + (1 if index == offset else 0) for index, value in enumerate(token))
        return token

    def reset_or_fail(kernel, handle):
        nonlocal resets
        resets += 1
        if fault == "reset_second" and resets == 2:
            raise OSError("synthetic pointer reset failure")
        return original_reset(kernel, handle)

    monkeypatch.setattr(identity, "_read_held_file", read_counted)
    monkeypatch.setattr(identity, "_source_handle_evidence", changed_evidence)
    monkeypatch.setattr(identity, "_file_change_token", changed_token)
    monkeypatch.setattr(identity, "_reset_held_source", reset_or_fail)
    if fault == "control":
        assert identity.snapshot_source_file(str(source), maximum=64).content == b"saved-project-v1"
    else:
        with pytest.raises(identity.PathIdentityFailure) as raised:
            identity.snapshot_source_file(str(source), maximum=64)
        assert raised.value.reason == "changed"
    assert reads == (1 if fault == "reset_second" else 2)
    assert source.read_bytes() == b"saved-project-v1"


@pytest.mark.parametrize("fault", ("invalid_next", "partial_name", "mixed_flags"))
def test_source_partial_stream_or_mixed_capability_refuses_before_read(
    tmp_path: Path, monkeypatch, fault: str
) -> None:
    identity = _identity()
    if fault != "mixed_flags":
        def volume(_handle, _name, _size, serial, _maximum, flags, _fs, _fs_size):
            ctypes.cast(serial, ctypes.POINTER(wintypes.DWORD)).contents.value = 42
            ctypes.cast(flags, ctypes.POINTER(wintypes.DWORD)).contents.value = 0x00040000
            return True

        def streams(_handle, _kind, buffer, _length):
            ctypes.memmove(buffer, (65_535 if fault == "invalid_next" else 0).to_bytes(4, "little"), 4)
            ctypes.memmove(
                ctypes.addressof(buffer) + 4,
                (3 if fault == "partial_name" else 14).to_bytes(4, "little"),
                4,
            )
            return True

        class Kernel:
            GetVolumeInformationByHandleW = staticmethod(volume)
            GetFileInformationByHandleEx = staticmethod(streams)

        with pytest.raises(identity.PathIdentityFailure) as raised:
            identity._source_stream_state(Kernel(), 1, "file")
        assert raised.value.reason == "source_capability_unproved"
        return

    source = tmp_path / "source.aedt"
    source.write_bytes(b"saved-project-v1")
    kernel32 = identity._kernel32()
    original_open = identity._open_nofollow
    original_volume = kernel32.GetVolumeInformationByHandleW
    leaf_handle: int | None = None
    reads = 0

    def open_tracked(kernel, raw, **kwargs):
        nonlocal leaf_handle
        handle = original_open(kernel, raw, **kwargs)
        if raw == str(source):
            leaf_handle = handle
        return handle

    def mixed_volume(handle, name, name_size, serial, maximum, flags, fs, fs_size):
        result = original_volume(handle, name, name_size, serial, maximum, flags, fs, fs_size)
        if result and handle.value == leaf_handle:
            ctypes.cast(flags, ctypes.POINTER(wintypes.DWORD)).contents.value ^= 0x00040000
        return result

    def read_forbidden(*_args):
        nonlocal reads
        reads += 1
        pytest.fail("source read preceded capability proof")

    monkeypatch.setattr(identity, "_kernel32", lambda: kernel32)
    monkeypatch.setattr(identity, "_open_nofollow", open_tracked)
    monkeypatch.setattr(kernel32, "GetVolumeInformationByHandleW", mixed_volume)
    monkeypatch.setattr(identity, "_read_held_file", read_forbidden)
    with pytest.raises(identity.PathIdentityFailure) as raised:
        identity.snapshot_source_file(str(source), maximum=64)
    assert raised.value.reason == "source_capability_unproved"
    assert reads == 0
    source.rename(tmp_path / "released.aedt")


def test_snapshot_refuses_writer_already_holding_leaf(tmp_path: Path) -> None:
    identity = _identity()
    source = tmp_path / "source.aedt"
    source.write_bytes(b"saved-project-v1")
    writer = _writable_handle(source)
    try:
        with pytest.raises(identity.PathIdentityFailure) as raised:
            identity.snapshot_source_file(str(source), maximum=64)
        assert raised.value.reason == "source_identity_unproved"
    finally:
        _close(writer)
    assert source.read_bytes() == b"saved-project-v1"


def test_snapshot_refuses_existing_writable_mapping_change_during_read(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    identity = _identity()
    source = tmp_path / "source.aedt"
    source.write_bytes(b"saved-project-v1")
    with source.open("r+b") as stream:
        mapped = mmap.mmap(stream.fileno(), 0, access=mmap.ACCESS_WRITE)
    original_read = identity._read_held_file
    changed = False

    def change_during_read(kernel32, handle: int, maximum: int) -> bytes:
        nonlocal changed
        content = original_read(kernel32, handle, maximum)
        mapped[:] = b"saved-project-v2"
        changed = True
        return content

    monkeypatch.setattr(identity, "_read_held_file", change_during_read)
    try:
        with pytest.raises(identity.PathIdentityFailure) as raised:
            identity.snapshot_source_file(str(source), maximum=64)
        assert raised.value.reason == ("changed" if changed else "source_identity_unproved")
    finally:
        mapped.close()


def test_snapshot_holds_parent_against_swap_and_leaf_against_write(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    identity = _identity()
    parent = tmp_path / "held-parent"
    parent.mkdir()
    source = parent / "source.aedt"
    source.write_bytes(b"saved-project-v1")
    attempted = []
    original_read = identity._read_held_file

    def attempt_mutation(kernel32, handle: int, maximum: int) -> bytes:
        with pytest.raises(OSError):
            parent.rename(tmp_path / "swapped-parent")
        attempted.append("parent rename rejected")
        with pytest.raises(OSError):
            _writable_handle(source)
        attempted.append("leaf write open rejected")
        return original_read(kernel32, handle, maximum)

    monkeypatch.setattr(identity, "_read_held_file", attempt_mutation)
    snapshot = identity.snapshot_source_file(str(source), maximum=64)

    assert attempted == ["parent rename rejected", "leaf write open rejected"] * 2
    assert snapshot.content == b"saved-project-v1"
    assert source.read_bytes() == b"saved-project-v1"
    assert not (tmp_path / "swapped-parent").exists()


def test_snapshot_refuses_reparse_ancestor_without_following_it(tmp_path: Path) -> None:
    identity = _identity()
    real = tmp_path / "real"
    real.mkdir()
    (real / "source.aedt").write_bytes(b"secret-project")
    alias = tmp_path / "alias"
    try:
        os.symlink(real, alias, target_is_directory=True)
    except OSError as exc:
        pytest.skip(f"directory symlink unavailable: {exc.winerror}")

    with pytest.raises(identity.PathIdentityFailure) as raised:
        identity.snapshot_source_file(str(alias / "source.aedt"), maximum=64)
    assert raised.value.reason == "source_identity_unproved"
    assert (real / "source.aedt").read_bytes() == b"secret-project"


def test_snapshot_rejects_hardlink_and_alternate_stream(tmp_path: Path) -> None:
    identity = _identity()
    source = tmp_path / "source.aedt"
    source.write_bytes(b"saved-project-v1")
    alias = tmp_path / "alias.aedt"
    os.link(source, alias)

    with pytest.raises(identity.PathIdentityFailure) as linked:
        identity.snapshot_source_file(str(source), maximum=64)
    assert linked.value.reason == "source_identity_unproved"

    with pytest.raises(identity.PathIdentityFailure) as streamed:
        identity.snapshot_source_file(f"{source}:secret", maximum=64)
    assert streamed.value.reason == "namespace"


@pytest.mark.parametrize("entry", ("absolute", "relative", "component"))
def test_malformed_unicode_is_typed_namespace(entry: str, tmp_path: Path) -> None:
    identity = _identity()
    component = "sensitive_" + chr(0xD800)
    with pytest.raises(identity.PathIdentityFailure) as raised:
        if entry == "absolute":
            identity.validate_windows_path_lexical(str(tmp_path / component), absolute=True)
        elif entry == "relative":
            identity.validate_windows_path_lexical(component, absolute=False)
        else:
            identity.validate_component(component)
    assert raised.value.reason == "namespace"
    assert str(raised.value) == "namespace"
    assert "sensitive_" not in str(raised.value)


def test_valid_unicode_remains_lexically_accepted() -> None:
    identity = _identity()
    raw = "C:\\é\\𝄞.aedt"
    assert identity.validate_windows_path_lexical(raw, absolute=True) == ("é", "𝄞.aedt")
    assert identity.validate_windows_path_lexical("é/𝄞.aedt", absolute=False) == ("é", "𝄞.aedt")
