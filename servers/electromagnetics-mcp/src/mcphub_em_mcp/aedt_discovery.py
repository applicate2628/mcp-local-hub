"""Installed AEDT candidates shared by batch and release-qualified queries."""

from __future__ import annotations

import ctypes
import os
import re
from collections.abc import Iterator, Mapping
from pathlib import Path


def _registered_directories() -> Iterator[str]:
    if os.name != "nt":
        return
    import winreg

    access = winreg.KEY_READ | winreg.KEY_WOW64_64KEY
    try:
        parent = r"SOFTWARE\Ansoft\ElectronicsDesktop"
        with winreg.OpenKey(winreg.HKEY_LOCAL_MACHINE, parent, 0, access) as key:
            for index in range(winreg.QueryInfoKey(key)[0]):
                try:
                    release = winreg.EnumKey(key, index)
                    with winreg.OpenKey(key, release + r"\Desktop", 0, access) as desktop:
                        directory, kind = winreg.QueryValueEx(desktop, "InstallationDirectory")
                    if kind == winreg.REG_SZ:
                        yield directory
                except OSError:
                    continue
    except OSError:
        return


def _local_absolute(path: Path) -> bool:
    return path.is_absolute() and not path.drive.startswith("\\\\") and "\x00" not in str(path)


def _installed_executables(paths: set[Path]) -> list[Path]:
    installed = set()
    for path in paths:
        if not _local_absolute(path):
            continue
        try:
            resolved = path.resolve(strict=True)
            if (
                _local_absolute(resolved)
                and resolved.name.casefold() == "ansysedt.exe"
                and resolved.is_file()
            ):
                installed.add(resolved)
        except (OSError, ValueError, RuntimeError):
            # A stale installation must not hide another usable release.
            continue
    return sorted(installed)


def aedt_candidates(environ: Mapping[str, str] | None = None) -> tuple[bool, list[Path]]:
    """An explicit executable is exclusive. Injected environments exclude machine state."""
    source = os.environ if environ is None else environ
    env = {name.upper(): value for name, value in source.items()}
    override = env.get("MCPHUB_ANSYSEDT_EXE", "").strip()
    if override:
        return True, _installed_executables({Path(override)})

    directories = {value for name, value in env.items() if re.fullmatch(r"ANSYSEM_ROOT[0-9]+", name)}
    if environ is None:
        directories.update(_registered_directories())
    candidates = set()
    for directory in directories:
        root = Path(directory)
        if _local_absolute(root):
            candidates.add(root / "ansysedt.exe")
    for name in ("PROGRAMFILES", "PROGRAMW6432"):
        root = Path(env.get(name, ""))
        if _local_absolute(root):
            candidates.update(root.glob("ANSYS Inc/v*/AnsysEM/ansysedt.exe"))
            candidates.update(root.glob("AnsysEM/AnsysEM*/Win64/ansysedt.exe"))
    return False, _installed_executables(candidates)


def file_product_version(path: Path) -> str:
    """Read Win32 fixed product version; path names never imply release."""
    from ctypes import wintypes

    version = ctypes.WinDLL("version", use_last_error=True)
    version.GetFileVersionInfoSizeW.argtypes = (wintypes.LPCWSTR, ctypes.POINTER(wintypes.DWORD))
    version.GetFileVersionInfoSizeW.restype = wintypes.DWORD
    size = version.GetFileVersionInfoSizeW(str(path), None)
    if not size:
        raise OSError("AEDT product version metadata unavailable")
    buffer = ctypes.create_string_buffer(size)
    version.GetFileVersionInfoW.argtypes = (wintypes.LPCWSTR, wintypes.DWORD, wintypes.DWORD, wintypes.LPVOID)
    version.GetFileVersionInfoW.restype = wintypes.BOOL
    if not version.GetFileVersionInfoW(str(path), 0, size, buffer):
        raise OSError("AEDT product version metadata unreadable")
    pointer = wintypes.LPVOID()
    length = wintypes.UINT()
    version.VerQueryValueW.argtypes = (
        wintypes.LPCVOID,
        wintypes.LPCWSTR,
        ctypes.POINTER(wintypes.LPVOID),
        ctypes.POINTER(wintypes.UINT),
    )
    version.VerQueryValueW.restype = wintypes.BOOL
    if (
        not version.VerQueryValueW(buffer, "\\", ctypes.byref(pointer), ctypes.byref(length))
        or length.value < 52
    ):
        raise OSError("AEDT fixed product version unavailable")
    fixed = (ctypes.c_uint32 * 13).from_address(pointer.value)
    if fixed[0] != 0xFEEF04BD:
        raise OSError("AEDT fixed product version invalid")
    return f"{fixed[4] >> 16}.{fixed[4] & 0xFFFF}.{fixed[5] >> 16}"
