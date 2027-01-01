"""One neutral owner for exact Windows path and held-handle source identity."""

from __future__ import annotations

import hashlib
import os
import re
import unicodedata
from collections.abc import Callable
from contextlib import ExitStack
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Literal, Protocol

PATH_SCALAR_MAX = 4_096
PATH_UTF8_MAX = 16_384
RELATIVE_SCALAR_MAX = 1_024
RELATIVE_UTF8_MAX = 4_096
RELATIVE_DEPTH_MAX = 32
FILE_ID_RE = re.compile(r"[0-9a-f]{32}\Z")
_RESERVED = {
    "CON",
    "PRN",
    "AUX",
    "NUL",
    "CLOCK$",
    "CONIN$",
    "CONOUT$",
    *(f"COM{digit}" for digit in range(1, 10)),
    *(f"LPT{digit}" for digit in range(1, 10)),
}
_SUPERSCRIPT_DIGITS = str.maketrans({"¹": "1", "²": "2", "³": "3"})
_FORBIDDEN_COMPONENT = frozenset('<>:"/\\|?*')


@dataclass(frozen=True, slots=True)
class WindowsPathIdentityV1:
    canonical_path: str
    volume_serial: int
    file_id: str
    link_count: int
    reparse: bool
    streams: tuple[str, ...]
    long_name_exact: bool
    short_name_present: bool
    long_form_path: str = ""


@dataclass(frozen=True, slots=True)
class SourceSnapshot:
    identity: SourcePathEvidence
    content: bytes


@dataclass(frozen=True, slots=True)
class SourcePathEvidence:
    """Call-local held-handle proof; unavailable is never a synthetic identity."""

    canonical_path: str
    nt_path: str
    volume_serial: int
    file_id_state: Literal["observed", "unavailable"]
    file_id: str | None
    named_streams: Literal["observed", "unsupported"]
    streams: tuple[str, ...] | None
    link_count: int
    reparse: bool
    long_name_exact: bool
    short_name_present: bool
    kind: Literal["file", "directory"]


class PathIdentityFailure(OSError):
    """A path refusal without domain-specific error IDs or path disclosure."""

    def __init__(
        self,
        reason: Literal[
            "namespace", "identity", "open", "limit", "changed",
            "source_volume_unproved", "source_capability_unproved", "source_identity_unproved",
        ],
    ):
        self.reason = reason
        super().__init__(reason)


class WindowsPathProvider(Protocol):
    def prove(self, path: Path, *, kind: Literal["file", "directory"]) -> WindowsPathIdentityV1: ...


def _strict_encoded_length(value: str, encoding: str) -> int:
    try:
        return len(value.encode(encoding))
    except UnicodeEncodeError:
        raise PathIdentityFailure("namespace") from None


def validate_component(component: str) -> None:
    if (
        not component
        or component in {".", ".."}
        or component.endswith((".", " "))
        or component != unicodedata.normalize("NFC", component)
        or "~" in component
        or any(character in _FORBIDDEN_COMPONENT or ord(character) < 32 for character in component)
        or _strict_encoded_length(component, "utf-16-le") // 2 > 255
    ):
        raise PathIdentityFailure("namespace")
    comparison_key = component.casefold().split(".", 1)[0].rstrip(". ").translate(_SUPERSCRIPT_DIGITS)
    if comparison_key.upper() in _RESERVED:
        raise PathIdentityFailure("namespace")


def validate_windows_path_lexical(raw: str, *, absolute: bool) -> tuple[str, ...]:
    if not isinstance(raw, str):
        raise PathIdentityFailure("namespace")
    scalar_limit = PATH_SCALAR_MAX if absolute else RELATIVE_SCALAR_MAX
    byte_limit = PATH_UTF8_MAX if absolute else RELATIVE_UTF8_MAX
    if not raw or len(raw) > scalar_limit or _strict_encoded_length(raw, "utf-8") > byte_limit:
        raise PathIdentityFailure("namespace")
    if absolute:
        if (
            len(raw) < 4
            or raw[0] not in "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
            or raw[1:3] != ":\\"
            or raw.count(":") != 1
            or "/" in raw
        ):
            raise PathIdentityFailure("namespace")
        components = tuple(raw[3:].split("\\"))
    else:
        if raw.startswith(("\\", "/")) or ":" in raw or "\\" in raw:
            raise PathIdentityFailure("namespace")
        components = tuple(raw.split("/"))
        if len(components) > RELATIVE_DEPTH_MAX:
            raise PathIdentityFailure("namespace")
    if not components:
        raise PathIdentityFailure("namespace")
    for component in components:
        validate_component(component)
    return components


def validate_evidence(
    raw: str, evidence: WindowsPathIdentityV1, *, kind: Literal["file", "directory"]
) -> None:
    expected_streams = () if kind == "directory" else ("::$DATA",)
    if (
        evidence.canonical_path != raw
        or not isinstance(evidence.volume_serial, int)
        or isinstance(evidence.volume_serial, bool)
        or not 0 <= evidence.volume_serial <= (1 << 64) - 1
        or not isinstance(evidence.file_id, str)
        or FILE_ID_RE.fullmatch(evidence.file_id) is None
        or evidence.link_count != 1
        or evidence.reparse
        or evidence.streams != expected_streams
        or not evidence.long_name_exact
        or evidence.short_name_present
    ):
        raise PathIdentityFailure("identity")


def _ordinal_case_equal(left: str, right: str) -> bool:
    """Compare complete Windows paths without locale or Python case folding."""
    import ctypes
    from ctypes import wintypes

    try:
        left_units = len(left.encode("utf-16-le")) // 2
        right_units = len(right.encode("utf-16-le")) // 2
    except (AttributeError, UnicodeEncodeError):
        return False
    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel32.CompareStringOrdinal.argtypes = (
        wintypes.LPCWSTR,
        ctypes.c_int,
        wintypes.LPCWSTR,
        ctypes.c_int,
        wintypes.BOOL,
    )
    kernel32.CompareStringOrdinal.restype = ctypes.c_int
    return kernel32.CompareStringOrdinal(left, left_units, right, right_units, True) == 2


def validate_private_path_evidence(
    raw: str, evidence: WindowsPathIdentityV1, *, kind: Literal["file", "directory"]
) -> None:
    """Accept only case-only spelling drift for a held, no-follow private path."""
    expected_streams = () if kind == "directory" else ("::$DATA",)
    if (
        not isinstance(evidence.volume_serial, int)
        or isinstance(evidence.volume_serial, bool)
        or not 0 < evidence.volume_serial <= (1 << 64) - 1
        or not isinstance(evidence.file_id, str)
        or FILE_ID_RE.fullmatch(evidence.file_id) is None
        or evidence.file_id == "0" * 32
        or evidence.link_count != 1
        or evidence.reparse is not False
        or evidence.streams != expected_streams
        or evidence.short_name_present is not False
    ):
        raise PathIdentityFailure("identity")
    if evidence.canonical_path == raw and evidence.long_name_exact is True:
        return
    if not (
        isinstance(evidence.long_form_path, str)
        and evidence.long_form_path
        and _ordinal_case_equal(raw, evidence.canonical_path)
        and _ordinal_case_equal(raw, evidence.long_form_path)
    ):
        raise PathIdentityFailure("identity")


def _kernel32():
    import ctypes
    from ctypes import wintypes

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
    kernel32.CloseHandle.argtypes = (wintypes.HANDLE,)
    kernel32.CloseHandle.restype = wintypes.BOOL
    kernel32.GetFileInformationByHandleEx.argtypes = (
        wintypes.HANDLE,
        ctypes.c_int,
        ctypes.c_void_p,
        wintypes.DWORD,
    )
    kernel32.GetFileInformationByHandleEx.restype = wintypes.BOOL
    kernel32.GetFinalPathNameByHandleW.argtypes = (
        wintypes.HANDLE,
        wintypes.LPWSTR,
        wintypes.DWORD,
        wintypes.DWORD,
    )
    kernel32.GetFinalPathNameByHandleW.restype = wintypes.DWORD
    kernel32.GetLongPathNameW.argtypes = (wintypes.LPCWSTR, wintypes.LPWSTR, wintypes.DWORD)
    kernel32.GetLongPathNameW.restype = wintypes.DWORD
    kernel32.GetShortPathNameW.argtypes = (wintypes.LPCWSTR, wintypes.LPWSTR, wintypes.DWORD)
    kernel32.GetShortPathNameW.restype = wintypes.DWORD
    kernel32.ReadFile.argtypes = (
        wintypes.HANDLE,
        ctypes.c_void_p,
        wintypes.DWORD,
        ctypes.POINTER(wintypes.DWORD),
        wintypes.LPVOID,
    )
    kernel32.ReadFile.restype = wintypes.BOOL
    return kernel32


def _open_nofollow(
    kernel32: Any,
    raw: str,
    *,
    kind: Literal["file", "directory"],
    stable: bool,
    read_access: bool = False,
) -> int:
    import ctypes

    access = (
        0x80000000 | (0x00020000 if not stable else 0)
        if kind == "file" and (stable or read_access)
        else 0x00000080
    )
    share = 0x00000001 if stable else 0x00000001 | 0x00000002 | 0x00000004
    flags = 0x00200000 | (0x02000000 if kind == "directory" else 0)
    handle = kernel32.CreateFileW(raw, access, share, None, 3, flags, None)
    if handle in {None, ctypes.c_void_p(-1).value}:
        raise PathIdentityFailure("open") from ctypes.WinError(ctypes.get_last_error())
    return int(handle)


def _close_handle(kernel32: Any, handle: int) -> None:
    import ctypes
    from ctypes import wintypes

    if not kernel32.CloseHandle(wintypes.HANDLE(handle)):
        raise PathIdentityFailure("open") from ctypes.WinError(ctypes.get_last_error())


def _evidence_from_handle(kernel32: Any, handle: int, raw: str, kind: str) -> WindowsPathIdentityV1:
    import ctypes
    from ctypes import wintypes

    class FileIdInfo(ctypes.Structure):
        _fields_ = [("VolumeSerialNumber", ctypes.c_uint64), ("FileId", ctypes.c_ubyte * 16)]

    class FileStandardInfo(ctypes.Structure):
        _fields_ = [
            ("AllocationSize", ctypes.c_int64),
            ("EndOfFile", ctypes.c_int64),
            ("NumberOfLinks", wintypes.DWORD),
            ("DeletePending", wintypes.BOOLEAN),
            ("Directory", wintypes.BOOLEAN),
        ]

    class FileAttributeTagInfo(ctypes.Structure):
        _fields_ = [("FileAttributes", wintypes.DWORD), ("ReparseTag", wintypes.DWORD)]

    def query(info_class: int, value: Any) -> None:
        if not kernel32.GetFileInformationByHandleEx(
            wintypes.HANDLE(handle), info_class, ctypes.byref(value), ctypes.sizeof(value)
        ):
            raise ctypes.WinError(ctypes.get_last_error())

    file_id = FileIdInfo()
    standard = FileStandardInfo()
    attributes = FileAttributeTagInfo()
    query(18, file_id)
    query(1, standard)
    query(9, attributes)
    if bool(standard.Directory) != (kind == "directory"):
        raise OSError("object kind changed")

    final_size = kernel32.GetFinalPathNameByHandleW(wintypes.HANDLE(handle), None, 0, 0)
    if not final_size:
        raise ctypes.WinError(ctypes.get_last_error())
    final_buffer = ctypes.create_unicode_buffer(final_size + 1)
    if not kernel32.GetFinalPathNameByHandleW(wintypes.HANDLE(handle), final_buffer, len(final_buffer), 0):
        raise ctypes.WinError(ctypes.get_last_error())
    canonical = final_buffer.value
    if canonical.startswith("\\\\?\\"):
        canonical = canonical[4:]

    streams: list[str] = []
    stream_buffer = ctypes.create_string_buffer(65_536)
    if kernel32.GetFileInformationByHandleEx(wintypes.HANDLE(handle), 7, stream_buffer, len(stream_buffer)):
        offset = 0
        while True:
            next_offset = int.from_bytes(stream_buffer.raw[offset : offset + 4], "little")
            name_bytes = int.from_bytes(stream_buffer.raw[offset + 4 : offset + 8], "little")
            name = stream_buffer.raw[offset + 24 : offset + 24 + name_bytes].decode("utf-16-le")
            streams.append(name)
            if next_offset == 0:
                break
            offset += next_offset
            if offset >= len(stream_buffer):
                raise OSError("invalid stream inventory")
    elif ctypes.get_last_error() != 38:
        raise ctypes.WinError(ctypes.get_last_error())

    long_size = kernel32.GetLongPathNameW(raw, None, 0)
    short_size = kernel32.GetShortPathNameW(raw, None, 0)
    if not long_size or not short_size:
        raise ctypes.WinError(ctypes.get_last_error())
    long_buffer = ctypes.create_unicode_buffer(long_size + 1)
    short_buffer = ctypes.create_unicode_buffer(short_size + 1)
    if not kernel32.GetLongPathNameW(raw, long_buffer, len(long_buffer)):
        raise ctypes.WinError(ctypes.get_last_error())
    if not kernel32.GetShortPathNameW(raw, short_buffer, len(short_buffer)):
        raise ctypes.WinError(ctypes.get_last_error())
    return WindowsPathIdentityV1(
        canonical_path=canonical,
        volume_serial=int(file_id.VolumeSerialNumber),
        file_id=bytes(file_id.FileId).hex(),
        link_count=int(standard.NumberOfLinks),
        reparse=bool(attributes.FileAttributes & 0x00000400),
        streams=tuple(streams),
        long_name_exact=long_buffer.value == raw,
        short_name_present=short_buffer.value.casefold() != raw.casefold(),
        long_form_path=long_buffer.value,
    )


def _file_change_token(kernel32: Any, handle: int) -> tuple[int, int, int]:
    import ctypes
    from ctypes import wintypes

    class FileBasicInfo(ctypes.Structure):
        _fields_ = [
            ("CreationTime", ctypes.c_int64),
            ("LastAccessTime", ctypes.c_int64),
            ("LastWriteTime", ctypes.c_int64),
            ("ChangeTime", ctypes.c_int64),
            ("FileAttributes", wintypes.DWORD),
        ]

    class FileStandardInfo(ctypes.Structure):
        _fields_ = [
            ("AllocationSize", ctypes.c_int64),
            ("EndOfFile", ctypes.c_int64),
            ("NumberOfLinks", wintypes.DWORD),
            ("DeletePending", wintypes.BOOLEAN),
            ("Directory", wintypes.BOOLEAN),
        ]

    basic = FileBasicInfo()
    standard = FileStandardInfo()
    for info_class, value in ((0, basic), (1, standard)):
        if not kernel32.GetFileInformationByHandleEx(
            wintypes.HANDLE(handle), info_class, ctypes.byref(value), ctypes.sizeof(value)
        ):
            raise ctypes.WinError(ctypes.get_last_error())
    return basic.LastWriteTime, basic.ChangeTime, standard.EndOfFile


def _read_held_file(kernel32: Any, handle: int, maximum: int) -> bytes:
    import ctypes
    from ctypes import wintypes

    if maximum < 0:
        raise PathIdentityFailure("limit")
    content = bytearray()
    buffer = ctypes.create_string_buffer(min(1_048_576, maximum + 1))
    while True:
        count = wintypes.DWORD()
        if not kernel32.ReadFile(wintypes.HANDLE(handle), buffer, len(buffer), ctypes.byref(count), None):
            raise ctypes.WinError(ctypes.get_last_error())
        if count.value == 0:
            break
        content.extend(buffer.raw[: count.value])
        if len(content) > maximum:
            raise PathIdentityFailure("limit")
    return bytes(content)


class WindowsPathPlatform:
    """Generic Win32 proof; CST policy and HFSS admission compose it separately."""

    def __init__(self) -> None:
        if os.name != "nt":
            raise OSError("Windows path proof is unavailable on this platform")

    def prove_file(self, path: Path) -> WindowsPathIdentityV1:
        return self._prove(path, kind="file")

    def prove_directory(self, path: Path) -> WindowsPathIdentityV1:
        return self._prove(path, kind="directory")

    def _prove(self, path: Path, *, kind: Literal["file", "directory"]) -> WindowsPathIdentityV1:
        kernel32 = _kernel32()
        handle = _open_nofollow(kernel32, str(path), kind=kind, stable=False)
        try:
            return _evidence_from_handle(kernel32, handle, str(path), kind)
        finally:
            _close_handle(kernel32, handle)

    def read_verified_file(
        self, path: Path, *, maximum: int, inspect_handle: Callable[[int], Any] | None = None
    ) -> tuple[WindowsPathIdentityV1, bytes, Any]:
        kernel32 = _kernel32()
        handle = _open_nofollow(kernel32, str(path), kind="file", stable=False, read_access=True)
        try:
            evidence = _evidence_from_handle(kernel32, handle, str(path), "file")
            inspected = inspect_handle(handle) if inspect_handle is not None else None
            return evidence, _read_held_file(kernel32, handle, maximum), inspected
        finally:
            _close_handle(kernel32, handle)

    def drive_is_local(self, drive: str) -> bool:
        import ctypes

        kernel32 = _kernel32()
        if kernel32.GetDriveTypeW(f"{drive}\\") != 3:
            return False
        target = ctypes.create_unicode_buffer(32_768)
        size = kernel32.QueryDosDeviceW(drive, target, len(target))
        return bool(size) and target.value.startswith("\\Device\\HarddiskVolume")


_DIRECT_SOURCE_DEVICE = re.compile(
    r"\\Device\\(?:HarddiskVolume[0-9]+|Volume\{[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}\})\Z"
)


def _source_drive_target(kernel32: Any, drive: str) -> str:
    """The first complete DOS-device target is the current direct mapping."""
    import ctypes

    if kernel32.GetDriveTypeW(f"{drive}\\") != 3:
        raise PathIdentityFailure("source_volume_unproved")
    buffer = ctypes.create_unicode_buffer(32_768)
    size = kernel32.QueryDosDeviceW(drive, buffer, len(buffer))
    first = buffer.value
    if (
        not size or size > len(buffer) or len(first) + 2 > size
        or _DIRECT_SOURCE_DEVICE.fullmatch(first) is None
    ):
        raise PathIdentityFailure("source_volume_unproved")
    return first


def _source_final_path(kernel32: Any, handle: int, flags: int) -> str:
    import ctypes
    from ctypes import wintypes

    size = kernel32.GetFinalPathNameByHandleW(wintypes.HANDLE(handle), None, 0, flags)
    if not size or size > PATH_SCALAR_MAX + 128:
        raise PathIdentityFailure("source_identity_unproved")
    buffer = ctypes.create_unicode_buffer(size + 1)
    written = kernel32.GetFinalPathNameByHandleW(wintypes.HANDLE(handle), buffer, len(buffer), flags)
    if not written or written >= len(buffer):
        raise ctypes.WinError(ctypes.get_last_error())
    return buffer.value


def _source_nt_path(kernel32: Any, handle: int) -> str:
    return _source_final_path(kernel32, handle, 2)  # VOLUME_NAME_NT


def _source_file_id(
    kernel32: Any, handle: int, serial: int
) -> tuple[Literal["observed", "unavailable"], str | None]:
    import ctypes
    from ctypes import wintypes

    class FileIdInfo(ctypes.Structure):
        _fields_ = [("VolumeSerialNumber", ctypes.c_uint64), ("FileId", ctypes.c_ubyte * 16)]

    info = FileIdInfo()
    if not kernel32.GetFileInformationByHandleEx(
        wintypes.HANDLE(handle), 18, ctypes.byref(info), ctypes.sizeof(info)
    ):
        if ctypes.get_last_error() == 87:  # ERROR_INVALID_PARAMETER: unsupported on this held volume
            return "unavailable", None
        raise ctypes.WinError(ctypes.get_last_error())
    if info.VolumeSerialNumber != serial:
        # Class 18 reports a 64-bit serial, while the held lineage above uses
        # the legacy 32-bit serial. Do not promote an uncomparable optional ID.
        return "unavailable", None
    file_id = bytes(info.FileId)
    return ("observed", file_id.hex()) if any(file_id) else ("unavailable", None)


def _source_stream_state(
    kernel32: Any, handle: int, kind: Literal["file", "directory"]
) -> tuple[Literal["observed", "unsupported"], tuple[str, ...] | None, int]:
    import ctypes
    from ctypes import wintypes

    kernel32.GetVolumeInformationByHandleW.argtypes = (
        wintypes.HANDLE, wintypes.LPWSTR, wintypes.DWORD, ctypes.POINTER(wintypes.DWORD),
        ctypes.POINTER(wintypes.DWORD), ctypes.POINTER(wintypes.DWORD), wintypes.LPWSTR, wintypes.DWORD,
    )
    kernel32.GetVolumeInformationByHandleW.restype = wintypes.BOOL
    serial = wintypes.DWORD()
    flags = wintypes.DWORD()
    if not kernel32.GetVolumeInformationByHandleW(
        wintypes.HANDLE(handle), None, 0, ctypes.byref(serial), None, ctypes.byref(flags), None, 0
    ):
        raise PathIdentityFailure("source_capability_unproved") from ctypes.WinError(ctypes.get_last_error())
    if not flags.value & 0x00040000:  # FILE_NAMED_STREAMS
        return "unsupported", None, serial.value

    buffer = ctypes.create_string_buffer(65_536)
    if not kernel32.GetFileInformationByHandleEx(wintypes.HANDLE(handle), 7, buffer, len(buffer)):
        if kind == "directory" and ctypes.get_last_error() == 38:  # no directory streams
            return "observed", (), serial.value
        raise PathIdentityFailure("source_capability_unproved") from ctypes.WinError(ctypes.get_last_error())
    raw = buffer.raw
    offset = 0
    streams: list[str] = []
    while True:
        if offset + 24 > len(raw):
            raise PathIdentityFailure("source_capability_unproved")
        next_offset = int.from_bytes(raw[offset : offset + 4], "little")
        name_bytes = int.from_bytes(raw[offset + 4 : offset + 8], "little")
        end = offset + 24 + name_bytes
        if name_bytes % 2 or end > len(raw):
            raise PathIdentityFailure("source_capability_unproved")
        streams.append(raw[offset + 24 : end].decode("utf-16-le"))
        if next_offset == 0:
            break
        if next_offset < 24 or offset + next_offset < end or offset + next_offset >= len(raw):
            raise PathIdentityFailure("source_capability_unproved")
        offset += next_offset
    expected = () if kind == "directory" else ("::$DATA",)
    if tuple(streams) != expected:
        raise PathIdentityFailure("source_capability_unproved")
    return "observed", tuple(streams), serial.value


def _source_handle_evidence(
    kernel32: Any, handle: int, raw: str, kind: Literal["file", "directory"], target: str
) -> SourcePathEvidence:
    import ctypes
    from ctypes import wintypes

    class FileTime(ctypes.Structure):
        _fields_ = [("Low", wintypes.DWORD), ("High", wintypes.DWORD)]

    class ByHandleFileInformation(ctypes.Structure):
        _fields_ = [
            ("FileAttributes", wintypes.DWORD), ("CreationTime", FileTime), ("LastAccessTime", FileTime),
            ("LastWriteTime", FileTime), ("VolumeSerialNumber", wintypes.DWORD),
            ("FileSizeHigh", wintypes.DWORD), ("FileSizeLow", wintypes.DWORD),
            ("NumberOfLinks", wintypes.DWORD), ("FileIndexHigh", wintypes.DWORD),
            ("FileIndexLow", wintypes.DWORD),
        ]

    class FileStandardInfo(ctypes.Structure):
        _fields_ = [
            ("AllocationSize", ctypes.c_int64), ("EndOfFile", ctypes.c_int64),
            ("NumberOfLinks", wintypes.DWORD), ("DeletePending", wintypes.BOOLEAN),
            ("Directory", wintypes.BOOLEAN),
        ]

    class FileAttributeTagInfo(ctypes.Structure):
        _fields_ = [("FileAttributes", wintypes.DWORD), ("ReparseTag", wintypes.DWORD)]

    kernel32.GetFileInformationByHandle.argtypes = (wintypes.HANDLE, ctypes.c_void_p)
    kernel32.GetFileInformationByHandle.restype = wintypes.BOOL
    legacy = ByHandleFileInformation()
    standard = FileStandardInfo()
    attributes = FileAttributeTagInfo()
    if not kernel32.GetFileInformationByHandle(wintypes.HANDLE(handle), ctypes.byref(legacy)):
        raise ctypes.WinError(ctypes.get_last_error())
    for info_class, value in ((1, standard), (9, attributes)):
        if not kernel32.GetFileInformationByHandleEx(
            wintypes.HANDLE(handle), info_class, ctypes.byref(value), ctypes.sizeof(value)
        ):
            raise ctypes.WinError(ctypes.get_last_error())
    if (
        bool(standard.Directory) != (kind == "directory")
        or bool(legacy.FileAttributes & 0x10) != (kind == "directory")
        or standard.NumberOfLinks != 1
        or legacy.NumberOfLinks != 1
        or standard.DeletePending
        or bool(attributes.FileAttributes & 0x400)
        or bool(legacy.FileAttributes & 0x400)
        or standard.EndOfFile != (legacy.FileSizeHigh << 32 | legacy.FileSizeLow)
    ):
        raise PathIdentityFailure("source_identity_unproved")
    serial = int(legacy.VolumeSerialNumber)
    if not serial:
        raise PathIdentityFailure("source_volume_unproved")
    nt_path = _source_nt_path(kernel32, handle)
    expected_nt = target + ("\\" if len(raw) == 3 else raw[2:])
    if nt_path != expected_nt:
        raise PathIdentityFailure("source_volume_unproved")
    canonical = _source_final_path(kernel32, handle, 0)
    if canonical.startswith("\\\\?\\"):
        canonical = canonical[4:]
    if canonical != raw:
        raise PathIdentityFailure("source_identity_unproved")
    long_size = kernel32.GetLongPathNameW(raw, None, 0)
    short_size = kernel32.GetShortPathNameW(raw, None, 0)
    if not long_size or not short_size:
        raise ctypes.WinError(ctypes.get_last_error())
    long_buffer = ctypes.create_unicode_buffer(long_size + 1)
    short_buffer = ctypes.create_unicode_buffer(short_size + 1)
    if not kernel32.GetLongPathNameW(raw, long_buffer, len(long_buffer)):
        raise ctypes.WinError(ctypes.get_last_error())
    if not kernel32.GetShortPathNameW(raw, short_buffer, len(short_buffer)):
        raise ctypes.WinError(ctypes.get_last_error())
    if long_buffer.value != raw or short_buffer.value.casefold() != raw.casefold():
        raise PathIdentityFailure("source_identity_unproved")
    file_id_state, file_id = _source_file_id(kernel32, handle, serial)
    named_streams, streams, volume_serial = _source_stream_state(kernel32, handle, kind)
    if volume_serial != serial:
        raise PathIdentityFailure("source_volume_unproved")
    return SourcePathEvidence(
        canonical, nt_path, serial, file_id_state, file_id, named_streams, streams,
        1, False, True, False, kind,
    )


def _reset_held_source(kernel32: Any, handle: int) -> None:
    import ctypes
    from ctypes import wintypes

    kernel32.SetFilePointerEx.argtypes = (wintypes.HANDLE, ctypes.c_int64, ctypes.c_void_p, wintypes.DWORD)
    kernel32.SetFilePointerEx.restype = wintypes.BOOL
    if not kernel32.SetFilePointerEx(wintypes.HANDLE(handle), 0, None, 0):
        raise ctypes.WinError(ctypes.get_last_error())


def snapshot_source_file(raw: str, *, maximum: int) -> SourceSnapshot:
    """Capture a local file through non-reparse ancestor and leaf handles.

    All handles exclude write/delete sharing for the whole bounded read. No
    pathname is reopened after its ancestor has been released.
    """
    components = validate_windows_path_lexical(raw, absolute=True)
    if not isinstance(maximum, int) or isinstance(maximum, bool) or maximum < 0:
        raise PathIdentityFailure("limit")
    kernel32 = _kernel32()
    target = _source_drive_target(kernel32, raw[:2])
    held_directories: list[tuple[str, int, SourcePathEvidence]] = []
    capability: Literal["observed", "unsupported"] | None = None
    serial: int | None = None
    with ExitStack() as handles:
        current = raw[:3]
        directory_parts = (None, *components[:-1])
        for part in directory_parts:
            if part is not None:
                current = current + ("" if current.endswith("\\") else "\\") + part
            try:
                handle = _open_nofollow(kernel32, current, kind="directory", stable=True)
            except PathIdentityFailure as exc:
                raise PathIdentityFailure("source_identity_unproved") from exc
            handles.callback(_close_handle, kernel32, handle)
            try:
                evidence = _source_handle_evidence(kernel32, handle, current, "directory", target)
                if capability is not None and evidence.named_streams != capability:
                    raise PathIdentityFailure("source_capability_unproved")
                if serial is not None and evidence.volume_serial != serial:
                    raise PathIdentityFailure("source_volume_unproved")
                capability, serial = evidence.named_streams, evidence.volume_serial
            except PathIdentityFailure:
                raise
            except (OSError, ValueError) as exc:
                raise PathIdentityFailure("source_identity_unproved") from exc
            held_directories.append((current, handle, evidence))

        try:
            leaf = _open_nofollow(kernel32, raw, kind="file", stable=True)
        except PathIdentityFailure as exc:
            raise PathIdentityFailure("source_identity_unproved") from exc
        handles.callback(_close_handle, kernel32, leaf)
        try:
            before = _source_handle_evidence(kernel32, leaf, raw, "file", target)
            token_before = _file_change_token(kernel32, leaf)
            if before.named_streams != capability:
                raise PathIdentityFailure("source_capability_unproved")
            if before.volume_serial != serial:
                raise PathIdentityFailure("source_volume_unproved")
        except PathIdentityFailure:
            raise
        except (OSError, ValueError) as exc:
            raise PathIdentityFailure("source_identity_unproved") from exc
        if token_before[2] > maximum:
            raise PathIdentityFailure("limit")
        try:
            _reset_held_source(kernel32, leaf)
            content = _read_held_file(kernel32, leaf, maximum)
            between = _source_handle_evidence(kernel32, leaf, raw, "file", target)
            token_between = _file_change_token(kernel32, leaf)
            _reset_held_source(kernel32, leaf)
            repeated = _read_held_file(kernel32, leaf, maximum)
            after = _source_handle_evidence(kernel32, leaf, raw, "file", target)
            token_after = _file_change_token(kernel32, leaf)
            if (
                before != between or before != after or token_before != token_between
                or token_before != token_after or len(content) != token_before[2]
                or len(repeated) != len(content)
                or hashlib.sha256(content).digest() != hashlib.sha256(repeated).digest()
            ):
                raise PathIdentityFailure("changed")
            for directory_path, directory_handle, directory_before in held_directories:
                directory_after = _source_handle_evidence(
                    kernel32, directory_handle, directory_path, "directory", target
                )
                if directory_before != directory_after:
                    raise PathIdentityFailure("changed")
            if _source_drive_target(kernel32, raw[:2]) != target:
                raise PathIdentityFailure("changed")
        except PathIdentityFailure:
            raise
        except (OSError, ValueError) as exc:
            raise PathIdentityFailure("changed") from exc
        return SourceSnapshot(before, content)
