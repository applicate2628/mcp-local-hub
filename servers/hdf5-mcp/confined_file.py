"""Open the Windows file authorized by a project-relative name."""

import ctypes
from contextlib import ExitStack, contextmanager
from ctypes import wintypes
from dataclasses import dataclass
import msvcrt
import os
from pathlib import PureWindowsPath


class FileScopeError(ValueError):
    """The requested root or file cannot be opened within the project scope."""


_READ_DATA = 0x80000000  # GENERIC_READ
_READ_ATTRIBUTES = 0x80
_SHARE_READ = 1
_OPEN_EXISTING = 3
_OPEN_REPARSE_POINT = 0x00200000
_BACKUP_SEMANTICS = 0x02000000
_ATTRIBUTE_REPARSE_POINT = 0x400
_FILE_TYPE_DISK = 1
_INVALID_HANDLE = ctypes.c_void_p(-1).value
_VOLUME_NAME_GUID = 1


class _FileAttributeTagInfo(ctypes.Structure):
    _fields_ = [("attributes", wintypes.DWORD), ("tag", wintypes.DWORD)]


class _FileStandardInfo(ctypes.Structure):
    _fields_ = [
        ("allocation_size", ctypes.c_longlong),
        ("end_of_file", ctypes.c_longlong),
        ("number_of_links", wintypes.DWORD),
        ("delete_pending", ctypes.c_ubyte),
        ("directory", ctypes.c_ubyte),
    ]


class _FileIdInfo(ctypes.Structure):
    _fields_ = [("volume", ctypes.c_ulonglong), ("id", ctypes.c_ubyte * 16)]


_kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
_kernel32.CreateFileW.argtypes = (
    wintypes.LPCWSTR, wintypes.DWORD, wintypes.DWORD, ctypes.c_void_p,
    wintypes.DWORD, wintypes.DWORD, wintypes.HANDLE,
)
_kernel32.CreateFileW.restype = wintypes.HANDLE
_kernel32.CloseHandle.argtypes = (wintypes.HANDLE,)
_kernel32.CloseHandle.restype = wintypes.BOOL
_kernel32.GetFileType.argtypes = (wintypes.HANDLE,)
_kernel32.GetFileType.restype = wintypes.DWORD
_kernel32.GetFileInformationByHandleEx.argtypes = (
    wintypes.HANDLE, ctypes.c_int, ctypes.c_void_p, wintypes.DWORD,
)
_kernel32.GetFileInformationByHandleEx.restype = wintypes.BOOL
_kernel32.GetFinalPathNameByHandleW.argtypes = (
    wintypes.HANDLE, wintypes.LPWSTR, wintypes.DWORD, wintypes.DWORD,
)
_kernel32.GetFinalPathNameByHandleW.restype = wintypes.DWORD


@dataclass(frozen=True)
class _Entry:
    final_path: PureWindowsPath
    volume: int
    file_id: bytes


def _filename_components(filename: str) -> tuple[str, ...]:
    parts = tuple(filename.replace("\\", "/").split("/"))
    for part in parts:
        if (
            not part
            or part.endswith((".", " "))
            or PureWindowsPath(part).is_reserved()
            or any(ord(char) < 32 or char in '<>:"|?*' for char in part)
        ):
            raise FileScopeError("Use an ordinary filename relative to the configured project root.")
    return parts


def _open_native(path: PureWindowsPath, *, directory: bool) -> int:
    handle = _kernel32.CreateFileW(
        str(path), _READ_ATTRIBUTES if directory else _READ_DATA, _SHARE_READ,
        None, _OPEN_EXISTING, _OPEN_REPARSE_POINT | _BACKUP_SEMANTICS, None,
    )
    if handle == _INVALID_HANDLE:
        raise ctypes.WinError(ctypes.get_last_error())
    return handle


def _query_info(handle: int, info_class: int, info: ctypes.Structure) -> None:
    if not _kernel32.GetFileInformationByHandleEx(handle, info_class, ctypes.byref(info), ctypes.sizeof(info)):
        raise ctypes.WinError(ctypes.get_last_error())


def _final_path(handle: int) -> PureWindowsPath:
    size = _kernel32.GetFinalPathNameByHandleW(handle, None, 0, _VOLUME_NAME_GUID)
    if not size:
        raise ctypes.WinError(ctypes.get_last_error())
    buffer = ctypes.create_unicode_buffer(size)
    written = _kernel32.GetFinalPathNameByHandleW(handle, buffer, size, _VOLUME_NAME_GUID)
    if not written or written >= size:
        raise FileScopeError("The opened entry's final Windows path could not be verified.")
    return PureWindowsPath(buffer.value)


def _entry_from_handle(handle: int, *, directory: bool, parent: _Entry | None) -> _Entry:
    attributes = _FileAttributeTagInfo()
    _query_info(handle, 9, attributes)  # FileAttributeTagInfo
    if attributes.attributes & _ATTRIBUTE_REPARSE_POINT:
        raise FileScopeError("Windows reparse points are outside the project file scope.")

    info = _FileStandardInfo()
    _query_info(handle, 1, info)  # FileStandardInfo
    if _kernel32.GetFileType(handle) != _FILE_TYPE_DISK or bool(info.directory) != directory or info.delete_pending:
        raise FileScopeError("The requested path is not an ordinary Windows file or directory.")
    if not directory and info.number_of_links != 1:
        raise FileScopeError("Project data files must have a single Windows file name.")

    identity = _FileIdInfo()
    _query_info(handle, 18, identity)  # FileIdInfo
    final_path = _final_path(handle)
    if parent is not None and (
        identity.volume != parent.volume or str(final_path.parent) != str(parent.final_path)
    ):
        raise FileScopeError("The opened entry is outside its verified project directory.")
    return _Entry(final_path, identity.volume, bytes(identity.id))


def _hold_directory(stack: ExitStack, path: PureWindowsPath, parent: _Entry | None) -> _Entry:
    handle = _open_native(path, directory=True)
    stack.callback(_kernel32.CloseHandle, handle)
    return _entry_from_handle(handle, directory=True, parent=parent)


class ProjectFiles:
    """Bind to the operator's local-disk project root without scanning it."""

    def __init__(self, root: str) -> None:
        path = PureWindowsPath(root)
        if not path.is_absolute() or len(path.drive) != 2 or path.drive[1] != ":":
            raise FileScopeError("--root must be an absolute directory on a local Windows volume.")
        self._anchor = PureWindowsPath(f"\\\\?\\{path.anchor}")
        self._root_parts = _filename_components("/".join(path.parts[1:])) if path.parts[1:] else ()
        with ExitStack() as stack:
            self._root = self._hold_root(stack)

    def _hold_root(self, stack: ExitStack) -> _Entry:
        # Retain all directory handles without delete sharing. Every later open
        # uses the verified volume GUID path, independent of DOS drive aliases.
        entry = _hold_directory(stack, self._anchor, None)
        for component in self._root_parts:
            entry = _hold_directory(stack, entry.final_path / component, entry)
        return entry

    @contextmanager
    def open(self, filename: str):
        parts = _filename_components(filename)
        with ExitStack() as stack:
            directory = self._hold_root(stack)
            if directory != self._root:
                raise FileScopeError("The configured project root has changed since startup.")
            for component in parts[:-1]:
                directory = _hold_directory(stack, directory.final_path / component, directory)

            handle = _open_native(directory.final_path / parts[-1], directory=False)
            try:
                _entry_from_handle(handle, directory=False, parent=directory)
                descriptor = msvcrt.open_osfhandle(handle, os.O_RDONLY | os.O_BINARY)
            except BaseException:
                _kernel32.CloseHandle(handle)
                raise
            try:
                stream = os.fdopen(descriptor, "rb")
            except BaseException:
                os.close(descriptor)
                raise
            # The descriptor owns the checked native handle. No second open by name.
            with stream:
                yield stream
