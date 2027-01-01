"""Neutral Windows native directory custody for one private workspace."""

from __future__ import annotations

import hashlib
import os
import re
import secrets
from collections.abc import Iterator
from contextlib import contextmanager
from dataclasses import dataclass
from pathlib import Path

from .windows_path_identity import (
    PathIdentityFailure,
    WindowsPathIdentityV1,
    WindowsPathPlatform,
    _close_handle,
    _evidence_from_handle,
    _file_change_token,
    _kernel32,
    _open_nofollow,
    _read_held_file,
    validate_component,
    validate_private_path_evidence,
    validate_windows_path_lexical,
)


def _open_relative_native(
    parent_handle: int,
    name: str,
    *,
    directory: bool,
    create: bool = False,
    delete_access: bool = False,
    stable_read: bool = False,
    security_descriptor: int | None = None,
) -> int:
    import ctypes
    from ctypes import wintypes

    class UnicodeString(ctypes.Structure):
        _fields_ = [
            ("Length", wintypes.USHORT),
            ("MaximumLength", wintypes.USHORT),
            ("Buffer", wintypes.LPWSTR),
        ]

    class ObjectAttributes(ctypes.Structure):
        _fields_ = [
            ("Length", wintypes.ULONG),
            ("RootDirectory", wintypes.HANDLE),
            ("ObjectName", ctypes.POINTER(UnicodeString)),
            ("Attributes", wintypes.ULONG),
            ("SecurityDescriptor", wintypes.LPVOID),
            ("SecurityQualityOfService", wintypes.LPVOID),
        ]

    class IoStatusBlock(ctypes.Structure):
        _fields_ = [("Status", ctypes.c_void_p), ("Information", ctypes.c_size_t)]

    buffer = ctypes.create_unicode_buffer(name)
    unicode_name = UnicodeString(
        len(name.encode("utf-16-le")),
        len(buffer) * 2,
        ctypes.cast(buffer, wintypes.LPWSTR),
    )
    attributes = ObjectAttributes(
        ctypes.sizeof(ObjectAttributes),
        wintypes.HANDLE(parent_handle),
        ctypes.pointer(unicode_name),
        0x00000040,
        wintypes.LPVOID(security_descriptor) if security_descriptor is not None else None,
        None,
    )
    io_status = IoStatusBlock()
    handle = wintypes.HANDLE()
    ntdll = ctypes.WinDLL("ntdll", use_last_error=True)
    ntdll.NtCreateFile.restype = ctypes.c_long
    desired = 0x00100080 | (0x00000027 if directory and not stable_read else 0)
    if directory and stable_read:
        desired |= 0x00000020  # FILE_TRAVERSE
    if stable_read:
        desired |= 0x00000001  # FILE_READ_DATA
    share = 0x00000001 if stable_read else 0x00000001 | 0x00000002
    if delete_access:
        desired |= 0x00010000 | 0x00020000 | 0x00040000 | 0x00080000
    status = int(
        ntdll.NtCreateFile(
            ctypes.byref(handle),
            desired,
            ctypes.byref(attributes),
            ctypes.byref(io_status),
            None,
            0x00000080,
            share,
            2 if create else 1,
            0x00000020 | (0x00000001 if directory else 0x00000040) | 0x00200000,
            None,
            0,
        )
    )
    if status < 0:
        error = ntdll.RtlNtStatusToDosError(status)
        raise OSError(int(error), "relative NtCreateFile failed")
    return int(handle.value)


def _native_directory_rows(handle: int):
    import ctypes
    from ctypes import wintypes

    class IoStatusBlock(ctypes.Structure):
        _fields_ = [("Status", ctypes.c_void_p), ("Information", ctypes.c_size_t)]

    ntdll = ctypes.WinDLL("ntdll", use_last_error=True)
    ntdll.NtQueryDirectoryFile.restype = ctypes.c_long
    storage = ctypes.create_string_buffer(64 * 1024)
    io_status = IoStatusBlock()
    restart = True
    while True:
        status = int(
            ntdll.NtQueryDirectoryFile(
                wintypes.HANDLE(handle),
                None,
                None,
                None,
                ctypes.byref(io_status),
                storage,
                len(storage),
                1,
                False,
                None,
                restart,
            )
        )
        restart = False
        if ctypes.c_uint32(status).value == 0x80000006:
            return
        if status < 0:
            error = ntdll.RtlNtStatusToDosError(status)
            raise OSError(int(error), "relative NtQueryDirectoryFile failed")
        used = int(io_status.Information)
        if used == 0:
            return
        offset = 0
        while offset < used:
            next_offset = int.from_bytes(storage[offset : offset + 4], "little")
            attributes = int.from_bytes(storage[offset + 56 : offset + 60], "little")
            name_length = int.from_bytes(storage[offset + 60 : offset + 64], "little")
            name = bytes(storage[offset + 64 : offset + 64 + name_length]).decode("utf-16-le")
            if name not in {".", ".."}:
                yield name, bool(attributes & 0x00000010), bool(attributes & 0x00000400)
            if next_offset == 0:
                break
            offset += next_offset


def _mark_native_delete(handle: int) -> None:
    import ctypes
    from ctypes import wintypes

    class FileDispositionInfoEx(ctypes.Structure):
        _fields_ = [("Flags", wintypes.DWORD)]

    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel32.SetFileInformationByHandle.argtypes = (
        wintypes.HANDLE,
        ctypes.c_int,
        ctypes.c_void_p,
        wintypes.DWORD,
    )
    kernel32.SetFileInformationByHandle.restype = wintypes.BOOL
    disposition = FileDispositionInfoEx(0x00000001 | 0x00000002 | 0x00000010)
    if not kernel32.SetFileInformationByHandle(
        wintypes.HANDLE(handle),
        21,
        ctypes.byref(disposition),
        ctypes.sizeof(disposition),
    ):
        raise ctypes.WinError(ctypes.get_last_error())


def _delete_tree_from_handle(root_handle: int) -> None:
    import ctypes
    from ctypes import wintypes

    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel32.CloseHandle.argtypes = (wintypes.HANDLE,)
    kernel32.CloseHandle.restype = wintypes.BOOL
    for name, is_directory, is_reparse in _native_directory_rows(root_handle):
        if is_reparse:
            raise OSError("workspace contains a reparse point")
        child = _open_relative_native(
            root_handle,
            name,
            directory=is_directory,
            delete_access=True,
        )
        operation_error: BaseException | None = None
        try:
            _assert_opened_nofollow_kind(child, directory=is_directory)
            if is_directory:
                _delete_tree_from_handle(child)
            else:
                _mark_native_delete(child)
        except BaseException as exc:
            operation_error = exc
        uncertain = _close_owned_handles(kernel32, (("tree_child", child),))
        if uncertain:
            nested = (
                operation_error
                if isinstance(operation_error, PrivateDirectoryFailure)
                and operation_error.reason == "cleanup_failed"
                else None
            )
            raise PrivateDirectoryFailure(
                "cleanup_failed",
                retained_path=nested.retained_path if nested is not None else None,
                retained_identity=nested.retained_identity if nested is not None else None,
                uncertain_closes=(nested.uncertain_closes if nested is not None else ()) + uncertain,
                original_error=nested.original_error if nested is not None else operation_error,
                delete_error=nested.delete_error if nested is not None else operation_error,
            ) from (operation_error or uncertain[0].cause)
        if operation_error is not None:
            raise operation_error
    _mark_native_delete(root_handle)


def _assert_opened_nofollow_kind(handle: int, *, directory: bool) -> None:
    import ctypes
    from ctypes import wintypes

    class FileAttributeTagInfo(ctypes.Structure):
        _fields_ = [("FileAttributes", wintypes.DWORD), ("ReparseTag", wintypes.DWORD)]

    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    info = FileAttributeTagInfo()
    if not kernel32.GetFileInformationByHandleEx(
        wintypes.HANDLE(handle), 9, ctypes.byref(info), ctypes.sizeof(info)
    ):
        raise ctypes.WinError(ctypes.get_last_error())
    if info.FileAttributes & 0x00000400:
        raise OSError("workspace contains a reparse point")
    if bool(info.FileAttributes & 0x00000010) != directory:
        raise OSError("workspace child kind changed")


def _owner_only_access(path: Path) -> bool:
    if os.name != "nt":
        return False
    import ctypes
    from ctypes import wintypes

    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel32.CreateFileW.restype = wintypes.HANDLE
    handle = kernel32.CreateFileW(
        str(path),
        0x00020000 | 0x0080,
        0x00000001 | 0x00000002 | 0x00000004,
        None,
        3,
        0x00200000 | 0x02000000,
        None,
    )
    invalid = ctypes.c_void_p(-1).value
    if handle in {None, invalid}:
        return False
    try:
        return _owner_only_access_handle(handle)
    finally:
        kernel32.CloseHandle(handle)


def _sddl_access_is_restricted(sddl: str, owner_sid: str) -> bool:
    owner_match = re.search(r"O:(.*?)(?=[GDS]:)", sddl)
    if owner_match is None or owner_match.group(1) != owner_sid or "D:" not in sddl:
        return False
    allowed = {owner_sid, "SY", "BA"}
    observed: set[str] = set()
    for raw_ace in re.findall(r"\(([^()]*)\)", sddl.split("D:", 1)[1]):
        fields = raw_ace.split(";")
        if len(fields) != 6:
            return False
        ace_type, flags, _rights, _object_guid, _inherit_guid, sid = fields
        if ace_type not in {"A", "D"} or "ID" in flags:
            return False
        if ace_type == "A":
            if sid not in allowed:
                return False
            observed.add(sid)
    return observed == allowed


def _owner_only_access_handle(handle: int) -> bool:
    if os.name != "nt":
        return False
    import ctypes
    from ctypes import wintypes

    advapi32 = ctypes.WinDLL("advapi32", use_last_error=True)
    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel32.GetCurrentProcess.restype = wintypes.HANDLE
    advapi32.OpenProcessToken.argtypes = (
        wintypes.HANDLE,
        wintypes.DWORD,
        ctypes.POINTER(wintypes.HANDLE),
    )
    advapi32.OpenProcessToken.restype = wintypes.BOOL
    advapi32.GetTokenInformation.argtypes = (
        wintypes.HANDLE,
        ctypes.c_int,
        ctypes.c_void_p,
        wintypes.DWORD,
        ctypes.POINTER(wintypes.DWORD),
    )
    advapi32.GetTokenInformation.restype = wintypes.BOOL
    advapi32.EqualSid.argtypes = (ctypes.c_void_p, ctypes.c_void_p)
    advapi32.EqualSid.restype = wintypes.BOOL
    advapi32.ConvertSidToStringSidW.argtypes = (
        ctypes.c_void_p,
        ctypes.POINTER(wintypes.LPWSTR),
    )
    advapi32.ConvertSidToStringSidW.restype = wintypes.BOOL
    advapi32.ConvertSecurityDescriptorToStringSecurityDescriptorW.argtypes = (
        ctypes.c_void_p,
        wintypes.DWORD,
        wintypes.DWORD,
        ctypes.POINTER(wintypes.LPWSTR),
        ctypes.POINTER(wintypes.DWORD),
    )
    advapi32.ConvertSecurityDescriptorToStringSecurityDescriptorW.restype = wintypes.BOOL
    kernel32.LocalFree.argtypes = (ctypes.c_void_p,)
    kernel32.LocalFree.restype = ctypes.c_void_p
    kernel32.CloseHandle.argtypes = (wintypes.HANDLE,)
    kernel32.CloseHandle.restype = wintypes.BOOL
    owner = ctypes.c_void_p()
    dacl = ctypes.c_void_p()
    descriptor = ctypes.c_void_p()
    status = advapi32.GetSecurityInfo(
        handle,
        6,
        0x00000001 | 0x00000004,
        ctypes.byref(owner),
        None,
        ctypes.byref(dacl),
        None,
        ctypes.byref(descriptor),
    )
    if status != 0 or not owner.value or not dacl.value or not descriptor.value:
        return False
    token = wintypes.HANDLE()
    owner_text = wintypes.LPWSTR()
    descriptor_text = wintypes.LPWSTR()
    try:
        if not advapi32.OpenProcessToken(kernel32.GetCurrentProcess(), 0x0008, ctypes.byref(token)):
            return False
        needed = wintypes.DWORD()
        advapi32.GetTokenInformation(token, 1, None, 0, ctypes.byref(needed))
        token_buffer = ctypes.create_string_buffer(needed.value)
        if not advapi32.GetTokenInformation(token, 1, token_buffer, len(token_buffer), ctypes.byref(needed)):
            return False
        token_sid = ctypes.c_void_p.from_buffer(token_buffer).value
        if not token_sid or not advapi32.EqualSid(owner, token_sid):
            return False
        if not advapi32.ConvertSidToStringSidW(owner, ctypes.byref(owner_text)):
            return False
        if not advapi32.ConvertSecurityDescriptorToStringSecurityDescriptorW(
            descriptor, 1, 0x00000001 | 0x00000004, ctypes.byref(descriptor_text), None
        ):
            return False
        return _sddl_access_is_restricted(descriptor_text.value or "", owner_text.value or "")
    finally:
        if owner_text:
            kernel32.LocalFree(owner_text)
        if descriptor_text:
            kernel32.LocalFree(descriptor_text)
        if token:
            kernel32.CloseHandle(token)
        kernel32.LocalFree(descriptor)


@contextmanager
def _restricted_security_descriptor() -> Iterator[int]:
    import ctypes
    from ctypes import wintypes

    advapi32 = ctypes.WinDLL("advapi32", use_last_error=True)
    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel32.GetCurrentProcess.restype = wintypes.HANDLE
    token = wintypes.HANDLE()
    owner_text = wintypes.LPWSTR()
    descriptor = ctypes.c_void_p()
    advapi32.OpenProcessToken.argtypes = (
        wintypes.HANDLE,
        wintypes.DWORD,
        ctypes.POINTER(wintypes.HANDLE),
    )
    advapi32.OpenProcessToken.restype = wintypes.BOOL
    advapi32.GetTokenInformation.argtypes = (
        wintypes.HANDLE,
        ctypes.c_int,
        ctypes.c_void_p,
        wintypes.DWORD,
        ctypes.POINTER(wintypes.DWORD),
    )
    advapi32.GetTokenInformation.restype = wintypes.BOOL
    advapi32.ConvertSidToStringSidW.argtypes = (
        ctypes.c_void_p,
        ctypes.POINTER(wintypes.LPWSTR),
    )
    advapi32.ConvertSidToStringSidW.restype = wintypes.BOOL
    try:
        if not advapi32.OpenProcessToken(kernel32.GetCurrentProcess(), 0x0008, ctypes.byref(token)):
            raise ctypes.WinError(ctypes.get_last_error())
        needed = wintypes.DWORD()
        advapi32.GetTokenInformation(token, 1, None, 0, ctypes.byref(needed))
        token_buffer = ctypes.create_string_buffer(needed.value)
        if not advapi32.GetTokenInformation(token, 1, token_buffer, len(token_buffer), ctypes.byref(needed)):
            raise ctypes.WinError(ctypes.get_last_error())
        token_sid = ctypes.c_void_p.from_buffer(token_buffer).value
        if not token_sid or not advapi32.ConvertSidToStringSidW(token_sid, ctypes.byref(owner_text)):
            raise ctypes.WinError(ctypes.get_last_error())
        sddl = f"O:{owner_text.value}D:P(A;OICI;FA;;;{owner_text.value})(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
        if not advapi32.ConvertStringSecurityDescriptorToSecurityDescriptorW(
            sddl, 1, ctypes.byref(descriptor), None
        ):
            raise ctypes.WinError(ctypes.get_last_error())
        yield int(descriptor.value)
    finally:
        if descriptor:
            kernel32.LocalFree(descriptor)
        if owner_text:
            kernel32.LocalFree(owner_text)
        if token:
            kernel32.CloseHandle(token)


def _harden_owner_access_handle(handle: int) -> None:
    import ctypes
    from ctypes import wintypes

    advapi32 = ctypes.WinDLL("advapi32", use_last_error=True)
    owner = ctypes.c_void_p()
    dacl = ctypes.c_void_p()
    with _restricted_security_descriptor() as descriptor:
        owner_defaulted = wintypes.BOOL()
        dacl_present = wintypes.BOOL()
        dacl_defaulted = wintypes.BOOL()
        if not advapi32.GetSecurityDescriptorOwner(
            ctypes.c_void_p(descriptor), ctypes.byref(owner), ctypes.byref(owner_defaulted)
        ) or not advapi32.GetSecurityDescriptorDacl(
            ctypes.c_void_p(descriptor),
            ctypes.byref(dacl_present),
            ctypes.byref(dacl),
            ctypes.byref(dacl_defaulted),
        ):
            raise ctypes.WinError(ctypes.get_last_error())
        status = advapi32.SetSecurityInfo(
            wintypes.HANDLE(handle),
            1,
            0x00000001 | 0x00000004 | 0x80000000,
            owner,
            None,
            dacl,
            None,
        )
        if status != 0:
            raise OSError(int(status), "SetSecurityInfo failed")


@dataclass(frozen=True, slots=True)
class _UncertainClose:
    slot: str
    handle: int
    cause: BaseException


def _close_owned_handles(kernel32, handles: tuple[tuple[str, int], ...]) -> tuple[_UncertainClose, ...]:
    uncertain: list[_UncertainClose] = []
    for slot, handle in handles:
        try:
            _close_handle(kernel32, handle)
        except BaseException as exc:
            uncertain.append(_UncertainClose(slot, handle, exc))
    return tuple(uncertain)


class PrivateDirectoryFailure(OSError):
    """A private-directory failure with explicit uncertain resource custody."""

    def __init__(
        self,
        reason: str,
        *,
        retained_path: Path | None = None,
        retained_identity: WindowsPathIdentityV1 | None = None,
        uncertain_closes: tuple[_UncertainClose, ...] = (),
        original_error: BaseException | None = None,
        delete_error: BaseException | None = None,
    ) -> None:
        self.reason = reason
        self.retained_path = retained_path
        self.retained_identity = retained_identity
        self.uncertain_closes = uncertain_closes
        self.original_error = original_error
        self.delete_error = delete_error
        super().__init__(reason)

    @property
    def uncertain_handles(self) -> tuple[int, ...]:
        return tuple(failure.handle for failure in self.uncertain_closes)


@dataclass(slots=True)
class OwnedPrivateDirectory:
    """The caller owns these handles until settled deletion or explicit quarantine close."""

    path: Path
    evidence: WindowsPathIdentityV1
    restricted: bool
    handle: int
    _parent_handles: list[int]
    _closed: bool = False
    _quarantine: PrivateDirectoryFailure | None = None
    _close_attempted: bool = False

    def revalidate(self) -> WindowsPathIdentityV1:
        if self._quarantine is not None:
            raise self._quarantine
        if self._closed:
            raise PrivateDirectoryFailure("closed")
        kernel32 = _kernel32()
        current = _evidence_from_handle(kernel32, self.handle, str(self.path), "directory")
        validate_private_path_evidence(str(self.path), current, kind="directory")
        if current != self.evidence or not _owner_only_access_handle(self.handle):
            raise PrivateDirectoryFailure("changed")
        return current


    @contextmanager
    def _held_read_member(
        self, parts: tuple[str, ...],
    ) -> Iterator[tuple[object, int, WindowsPathIdentityV1]]:
        if not parts:
            raise PathIdentityFailure("namespace")
        for name in parts:
            validate_component(name)
        self.revalidate()
        kernel32 = _kernel32()
        handles: list[tuple[str, int]] = []
        parent_handle = self.handle
        path = self.path
        operation_error = None
        try:
            for index, name in enumerate(parts):
                directory = index < len(parts) - 1
                kind = "directory" if directory else "file"
                handle = _open_relative_native(parent_handle, name, directory=directory, stable_read=True)
                handles.append((kind, handle))
                path /= name
                _assert_opened_nofollow_kind(handle, directory=directory)
                evidence = _evidence_from_handle(kernel32, handle, str(path), kind)
                validate_private_path_evidence(str(path), evidence, kind=kind)
                if evidence.volume_serial != self.evidence.volume_serial:
                    raise PrivateDirectoryFailure("changed")
                parent_handle = handle
            yield kernel32, handle, evidence
        except BaseException as exc:
            operation_error = exc
            raise
        finally:
            uncertain = _close_owned_handles(kernel32, tuple(reversed(handles)))
            if uncertain:
                previous = self._quarantine
                self._quarantine = PrivateDirectoryFailure(
                    "cleanup_failed", retained_path=self.path, retained_identity=self.evidence,
                    uncertain_closes=(previous.uncertain_closes if previous is not None else ()) + uncertain,
                    original_error=previous.original_error if previous is not None else operation_error,
                    delete_error=previous.delete_error if previous is not None else None,
                )
                raise self._quarantine from (previous or operation_error or uncertain[0].cause)

    @staticmethod
    def _read_stable_member(kernel32: object, handle: int, maximum: int, *, allow_empty: bool) -> bytes:
        token = _file_change_token(kernel32, handle)
        if not (0 if allow_empty else 1) <= token[2] <= maximum:
            raise PathIdentityFailure("limit")
        data = _read_held_file(kernel32, handle, maximum)
        if len(data) != token[2] or _file_change_token(kernel32, handle) != token:
            raise PrivateDirectoryFailure("changed")
        return data

    @contextmanager
    def held_read_leaf(self, name: str, *, maximum: int) -> Iterator[tuple[WindowsPathIdentityV1, bytes]]:
        """Read one plain child through its anchored handle and keep it pinned for the caller."""
        with self._held_read_member((name,)) as (kernel32, handle, evidence):
            yield evidence, self._read_stable_member(kernel32, handle, maximum, allow_empty=False)

    @contextmanager
    def hold_verified_member(self, parts: tuple[str, ...], *, maximum: int, sha256: str) -> Iterator[None]:
        """Bind one digest-verified aggregate member until its native consumer settles."""
        with self._held_read_member(parts) as (kernel32, handle, _):
            content = self._read_stable_member(kernel32, handle, maximum, allow_empty=True)
            digest = hashlib.sha256(content).hexdigest()
            del content
            if digest != sha256:
                raise PrivateDirectoryFailure("changed")
            yield

    def read_leaf(self, name: str, *, maximum: int) -> bytes:
        with self.held_read_leaf(name, maximum=maximum) as (_, data):
            return data


    def close(self) -> None:
        if self._close_attempted:
            if self._quarantine is not None:
                raise self._quarantine
            return
        kernel32 = _kernel32()
        self._close_attempted = True
        handles = (("child", self.handle),) + tuple(
            (f"parent[{index}]", handle) for index, handle in enumerate(reversed(self._parent_handles))
        )
        uncertain = _close_owned_handles(kernel32, handles)
        previous = self._quarantine
        if uncertain:
            failed_handles = {failure.handle for failure in uncertain}
            if self.handle not in failed_handles:
                self.handle = 0
            self._parent_handles[:] = [handle for handle in self._parent_handles if handle in failed_handles]
        else:
            self.handle = 0
            self._parent_handles.clear()
            if previous is None:
                self._closed = True
        if previous is not None or uncertain:
            self._quarantine = PrivateDirectoryFailure(
                "cleanup_failed",
                retained_path=self.path,
                retained_identity=self.evidence,
                uncertain_closes=(previous.uncertain_closes if previous is not None else ()) + uncertain,
                original_error=previous.original_error if previous is not None else None,
                delete_error=previous.delete_error if previous is not None else None,
            )
            raise self._quarantine from (previous if previous is not None else uncertain[0].cause)

    def delete_tree(self, *, children_settled: bool) -> None:
        if self._quarantine is not None:
            raise self._quarantine
        if children_settled is not True:
            raise PrivateDirectoryFailure(
                "children_unsettled", retained_path=self.path, retained_identity=self.evidence
            )
        if self._closed:
            raise PrivateDirectoryFailure("closed", retained_path=self.path, retained_identity=self.evidence)
        self.revalidate()
        try:
            _delete_tree_from_handle(self.handle)
        except PrivateDirectoryFailure as exc:
            if exc.reason == "cleanup_failed":
                self._quarantine = PrivateDirectoryFailure(
                    "cleanup_failed",
                    retained_path=self.path,
                    retained_identity=self.evidence,
                    uncertain_closes=exc.uncertain_closes,
                    original_error=exc.original_error,
                    delete_error=exc.delete_error,
                )
                raise self._quarantine from exc
            raise


def _open_parent_for_creation(kernel32, path: str) -> int:
    import ctypes

    handle = kernel32.CreateFileW(
        path,
        0x001200A7,
        0x00000001 | 0x00000002,
        None,
        3,
        0x00200000 | 0x02000000,
        None,
    )
    if handle in {None, ctypes.c_void_p(-1).value}:
        raise PathIdentityFailure("open") from ctypes.WinError(ctypes.get_last_error())
    return int(handle)


def _hold_parent_lineage(parent: Path) -> list[int]:
    raw = str(parent)
    components = validate_windows_path_lexical(raw, absolute=True)
    if not WindowsPathPlatform().drive_is_local(raw[:2]):
        raise PathIdentityFailure("open")
    kernel32 = _kernel32()
    handles: list[int] = []
    current = raw[:3]
    try:
        for index, part in enumerate((None, *components)):
            if part is not None:
                current = current + ("" if current.endswith("\\") else "\\") + part
            handle = (
                _open_parent_for_creation(kernel32, current)
                if index == len(components)
                else _open_nofollow(kernel32, current, kind="directory", stable=True)
            )
            handles.append(handle)
            evidence = _evidence_from_handle(kernel32, handle, current, "directory")
            validate_private_path_evidence(current, evidence, kind="directory")
        return handles
    except BaseException as original:
        uncertain = _close_owned_handles(
            kernel32,
            tuple((f"parent[{index}]", handle) for index, handle in enumerate(reversed(handles))),
        )
        if uncertain:
            raise PrivateDirectoryFailure(
                "cleanup_failed", uncertain_closes=uncertain, original_error=original
            ) from original
        raise


def create_private_directory(parent: Path, *, prefix: str = "mcphub-private-") -> OwnedPrivateDirectory:
    """Create one unpredictable, private-at-create child relative to a held fixed-local parent."""
    validate_component(prefix + "0" * 32)
    parent = Path(parent)
    handles = _hold_parent_lineage(parent)
    kernel32 = _kernel32()
    child: int | None = None
    child_path: Path | None = None
    evidence: WindowsPathIdentityV1 | None = None
    try:
        for _attempt in range(8):
            name = prefix + secrets.token_hex(16)
            validate_component(name)
            child_path = parent / name
            try:
                with _restricted_security_descriptor() as descriptor:
                    child = _open_relative_native(
                        handles[-1],
                        name,
                        directory=True,
                        create=True,
                        delete_access=True,
                        security_descriptor=descriptor,
                    )
            except OSError as exc:
                if exc.errno in {80, 183}:
                    continue
                raise
            evidence = _evidence_from_handle(kernel32, child, str(child_path), "directory")
            validate_private_path_evidence(str(child_path), evidence, kind="directory")
            restricted = _owner_only_access_handle(child)
            if not restricted:
                raise PrivateDirectoryFailure("access")
            return OwnedPrivateDirectory(child_path, evidence, restricted, child, handles)
        raise PrivateDirectoryFailure("collision")
    except BaseException as original:
        delete_error: BaseException | None = None
        if child is not None:
            try:
                _delete_tree_from_handle(child)
            except BaseException as exc:
                delete_error = exc
        owned_handles = (() if child is None else (("child", child),)) + tuple(
            (f"parent[{index}]", handle) for index, handle in enumerate(reversed(handles))
        )
        nested_uncertain = (
            delete_error.uncertain_closes
            if isinstance(delete_error, PrivateDirectoryFailure) and delete_error.reason == "cleanup_failed"
            else ()
        )
        uncertain = nested_uncertain + _close_owned_handles(kernel32, owned_handles)
        if delete_error is not None or uncertain:
            raise PrivateDirectoryFailure(
                "cleanup_failed",
                retained_path=child_path if child is not None else None,
                retained_identity=evidence,
                uncertain_closes=uncertain,
                original_error=original,
                delete_error=delete_error,
            ) from original
        raise
