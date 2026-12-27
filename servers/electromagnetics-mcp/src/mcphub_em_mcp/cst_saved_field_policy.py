from __future__ import annotations

import hashlib
import json
import re
from collections.abc import Mapping
from dataclasses import dataclass
from pathlib import Path, PureWindowsPath
from types import MappingProxyType
from typing import Any, Literal, Protocol

from .cst_saved_field_endpoints import ENDPOINT_DESCRIPTOR_V1
from .cst_saved_field_endpoints import EXACT_ENDPOINTS as EXACT_ENDPOINTS
from .windows_path_identity import (
    FILE_ID_RE,
    PathIdentityFailure,
    WindowsPathIdentityV1,
    WindowsPathPlatform,
    WindowsPathProvider,
    _close_handle,
    _evidence_from_handle,
)
from .windows_path_identity import (
    validate_component as _validate_component_neutral,
)
from .windows_path_identity import (
    validate_evidence as _validate_evidence_neutral,
)
from .windows_path_identity import (
    validate_windows_path_lexical as _validate_windows_path_lexical_neutral,
)
from .windows_private_directory import (
    PrivateDirectoryFailure,
    _delete_tree_from_handle,
    _harden_owner_access_handle,
    _open_relative_native,
    _owner_only_access,
    _owner_only_access_handle,
    _UncertainClose,
)
from .windows_private_directory import (
    _sddl_access_is_restricted as _sddl_access_is_restricted,
)

POLICY_SCHEMA = "mcphub.cst.saved_field_authority.v1"
MANIFEST_SCHEMA = "sha256-canonical-file-list-v2"
POLICY_FILE_MAX = 1_048_576
POLICY_ENTRY_MAX = 128
ENTRY_ID_RE = re.compile(r"[a-z0-9][a-z0-9._-]{0,63}\Z")
LOWER_SHA256_RE = re.compile(r"[0-9a-f]{64}\Z")


@dataclass
class PolicyFailure(Exception):
    failure_id: str
    stage: str

    def __str__(self) -> str:
        return f"{self.failure_id}: {self.stage}"


@dataclass(slots=True)
class HeldDirectoryCapability:
    path: Path
    evidence: WindowsPathIdentityV1
    restricted: bool
    handle: int
    _close_handle: Any
    _closed: bool = False
    _quarantine: PrivateDirectoryFailure | None = None

    def close(self) -> None:
        if self._quarantine is not None:
            raise self._quarantine
        if self._closed:
            return
        try:
            if self._close_handle(self.handle) is False:
                raise OSError("verified directory handle close failed")
        except BaseException as exc:
            self._quarantine = PrivateDirectoryFailure(
                "cleanup_failed",
                retained_path=self.path,
                retained_identity=self.evidence,
                uncertain_closes=(_UncertainClose("cst_root", self.handle, exc),),
                original_error=exc,
            )
            raise self._quarantine from exc
        self._closed = True

    def require_open(self) -> None:
        if self._quarantine is not None:
            raise self._quarantine
        if self._closed:
            raise OSError("verified directory capability is closed")


class PolicyPlatform(Protocol):
    def read_verified_file(
        self, path: Path, *, maximum: int
    ) -> tuple[WindowsPathIdentityV1, bytes, bool]: ...

    def prove_file(self, path: Path) -> WindowsPathIdentityV1: ...

    def prove_directory(self, path: Path) -> WindowsPathIdentityV1: ...

    def prove_restricted_directory(self, path: Path) -> tuple[WindowsPathIdentityV1, bool]: ...

    def hold_restricted_directory(self, path: Path) -> HeldDirectoryCapability: ...

    def revalidate_held_directory(
        self, held: HeldDirectoryCapability
    ) -> tuple[WindowsPathIdentityV1, bool]: ...

    def create_restricted_child(
        self, held: HeldDirectoryCapability, name: str
    ) -> HeldDirectoryCapability: ...

    def delete_restricted_tree(self, held: HeldDirectoryCapability) -> None: ...

    def access_is_restricted(self, path: Path) -> bool: ...

    def drive_is_local(self, drive: str) -> bool: ...


class WindowsPolicyPlatform(WindowsPathPlatform):
    """CST-specific restricted workspace and access proof on neutral path handles."""

    def read_verified_file(self, path: Path, *, maximum: int) -> tuple[WindowsPathIdentityV1, bytes, bool]:
        evidence, content, restricted = super().read_verified_file(
            path, maximum=maximum, inspect_handle=_owner_only_access_handle
        )
        return evidence, content, bool(restricted)

    def prove_restricted_directory(self, path: Path) -> tuple[WindowsPathIdentityV1, bool]:
        held = self.hold_restricted_directory(path)
        try:
            return held.evidence, held.restricted
        finally:
            held.close()

    def hold_restricted_directory(self, path: Path) -> HeldDirectoryCapability:
        import ctypes
        from ctypes import wintypes

        kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
        kernel32.CreateFileW.restype = wintypes.HANDLE
        handle = kernel32.CreateFileW(
            str(path),
            0x001200A7,
            0x00000001 | 0x00000002,
            None,
            3,
            0x00200000 | 0x02000000,
            None,
        )
        invalid = ctypes.c_void_p(-1).value
        if handle in {None, invalid}:
            raise ctypes.WinError(ctypes.get_last_error())
        try:
            evidence = _evidence_from_handle(kernel32, handle, str(path), "directory")
            restricted = _owner_only_access_handle(handle)
        except BaseException as original:
            try:
                _close_handle(kernel32, int(handle))
            except BaseException as close_error:
                raise PrivateDirectoryFailure(
                    "cleanup_failed",
                    retained_path=path,
                    uncertain_closes=(_UncertainClose("cst_root", int(handle), close_error),),
                    original_error=original,
                ) from original
            raise
        return HeldDirectoryCapability(
            Path(path),
            evidence,
            restricted,
            int(handle),
            lambda raw: bool(kernel32.CloseHandle(wintypes.HANDLE(raw))),
        )

    def create_restricted_child(self, held: HeldDirectoryCapability, name: str) -> HeldDirectoryCapability:
        held.require_open()
        _validate_component(name, stage="workspace_child")
        handle = _open_relative_native(
            held.handle,
            name,
            directory=True,
            create=True,
            delete_access=True,
        )
        child_path = Path(held.path) / name
        import ctypes
        from ctypes import wintypes

        kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
        kernel32.CloseHandle.argtypes = (wintypes.HANDLE,)
        kernel32.CloseHandle.restype = wintypes.BOOL
        evidence: WindowsPathIdentityV1 | None = None
        try:
            _harden_owner_access_handle(handle)
            evidence = _evidence_from_handle(kernel32, handle, str(child_path), "directory")
            restricted = _owner_only_access_handle(handle)
            if evidence.reparse or evidence.link_count != 1 or evidence.streams != () or not restricted:
                raise OSError("new workspace child failed identity or access proof")
        except BaseException as original:
            delete_error: BaseException | None = None
            try:
                _delete_tree_from_handle(handle)
            except BaseException as exc:
                delete_error = exc
            close_error: BaseException | None = None
            try:
                _close_handle(kernel32, handle)
            except BaseException as exc:
                close_error = exc
            if delete_error is not None or close_error is not None:
                nested = (
                    delete_error.uncertain_closes if isinstance(delete_error, PrivateDirectoryFailure) else ()
                )
                uncertain = nested + (
                    (_UncertainClose("cst_child", handle, close_error),) if close_error is not None else ()
                )
                raise PrivateDirectoryFailure(
                    "cleanup_failed",
                    retained_path=child_path,
                    retained_identity=evidence,
                    uncertain_closes=uncertain,
                    original_error=original,
                    delete_error=delete_error,
                ) from original
            raise
        return HeldDirectoryCapability(
            child_path,
            evidence,
            restricted,
            handle,
            lambda raw: bool(kernel32.CloseHandle(wintypes.HANDLE(raw))),
        )

    def delete_restricted_tree(self, held: HeldDirectoryCapability) -> None:
        if held._quarantine is not None:
            raise held._quarantine
        if held._closed:
            return
        delete_error: BaseException | None = None
        try:
            _delete_tree_from_handle(held.handle)
        except BaseException as exc:
            delete_error = exc
        close_error: BaseException | None = None
        try:
            held.close()
        except BaseException as exc:
            close_error = exc
        if delete_error is not None:
            nested = (
                delete_error.uncertain_closes if isinstance(delete_error, PrivateDirectoryFailure) else ()
            )
            root: tuple[_UncertainClose, ...] = ()
            if close_error is not None:
                root = (
                    close_error.uncertain_closes
                    if isinstance(close_error, PrivateDirectoryFailure)
                    else (_UncertainClose("cst_root", held.handle, close_error),)
                )
            held._quarantine = PrivateDirectoryFailure(
                "cleanup_failed",
                retained_path=held.path,
                retained_identity=held.evidence,
                uncertain_closes=nested + root,
                original_error=delete_error,
                delete_error=delete_error,
            )
            raise held._quarantine from delete_error
        if close_error is not None:
            raise close_error

    def revalidate_held_directory(self, held: HeldDirectoryCapability) -> tuple[WindowsPathIdentityV1, bool]:
        held.require_open()
        import ctypes

        kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
        return (
            _evidence_from_handle(kernel32, held.handle, str(held.path), "directory"),
            _owner_only_access_handle(held.handle),
        )

    def access_is_restricted(self, path: Path) -> bool:
        return _owner_only_access(path)


def _namespace_failure(stage: str) -> PolicyFailure:
    return PolicyFailure("cst_saved_field.path_namespace_invalid", stage)


def _identity_failure(stage: str) -> PolicyFailure:
    return PolicyFailure("cst_saved_field.path_identity_ambiguous", stage)


def _validate_component(component: str, *, stage: str) -> None:
    try:
        _validate_component_neutral(component)
    except PathIdentityFailure as exc:
        raise _namespace_failure(stage) from exc


def validate_windows_path_lexical(
    raw: str,
    *,
    absolute: bool,
    role: str,
) -> tuple[str, ...]:
    try:
        return _validate_windows_path_lexical_neutral(raw, absolute=absolute)
    except PathIdentityFailure as exc:
        raise _namespace_failure(role) from exc


def _validate_evidence(raw: str, evidence: WindowsPathIdentityV1, *, role: str) -> None:
    try:
        _validate_evidence_neutral(raw, evidence, kind="directory" if role == "root" else "file")
    except PathIdentityFailure as exc:
        raise _identity_failure(role) from exc


def prove_windows_path(
    raw: str,
    *,
    provider: WindowsPathProvider,
    kind: Literal["file", "directory"],
    role: str,
) -> WindowsPathIdentityV1:
    validate_windows_path_lexical(raw, absolute=True, role=role)
    try:
        evidence = provider.prove(Path(raw), kind=kind)
    except PolicyFailure:
        raise
    except Exception as exc:
        raise _identity_failure(role) from exc
    _validate_evidence(raw, evidence, role=role)
    return evidence


@dataclass(frozen=True, slots=True)
class RootIdentityV1:
    volume_serial: int
    file_id: str


@dataclass(frozen=True, slots=True)
class AuthorityEntry:
    entry_id: str
    root: str
    root_identity: RootIdentityV1
    project_relative: str
    project_sha256: str
    mesh_sha256: str
    bundle_manifest_sha256: str


@dataclass(frozen=True, slots=True)
class AuthorizedBundleDescriptor:
    entry_id: str
    policy_revision: str
    root: str
    root_identity: RootIdentityV1
    project_relative: str
    project_sha256: str
    mesh_sha256: str
    bundle_manifest_sha256: str


@dataclass(frozen=True, slots=True)
class AuthoritySnapshot:
    revision: str
    entries: tuple[AuthorityEntry, ...]
    _projects: Mapping[str, AuthorityEntry]

    def authorize(self, project_bundle: str) -> AuthorizedBundleDescriptor:
        validate_windows_path_lexical(project_bundle, absolute=True, role="project")
        entry = self._projects.get(project_bundle)
        if entry is None:
            raise PolicyFailure("cst_saved_field.not_authorized", "lexical_authority")
        return AuthorizedBundleDescriptor(
            entry_id=entry.entry_id,
            policy_revision=self.revision,
            root=entry.root,
            root_identity=entry.root_identity,
            project_relative=entry.project_relative,
            project_sha256=entry.project_sha256,
            mesh_sha256=entry.mesh_sha256,
            bundle_manifest_sha256=entry.bundle_manifest_sha256,
        )


@dataclass(frozen=True, slots=True)
class PolicyLoadResult:
    enabled: bool
    snapshot: AuthoritySnapshot | None
    failure_id: str | None


def _canonical_json(value: object) -> bytes:
    return json.dumps(
        value,
        ensure_ascii=False,
        allow_nan=False,
        sort_keys=True,
        separators=(",", ":"),
    ).encode("utf-8")


def canonical_disabled_policy(entries: list[dict[str, object]]) -> bytes:
    return _canonical_json(
        {
            "enabled": False,
            "endpoints": dict(ENDPOINT_DESCRIPTOR_V1),
            "entries": entries,
            "manifest_schema": MANIFEST_SCHEMA,
            "schema": POLICY_SCHEMA,
        }
    )


def _require_exact_keys(value: Mapping[str, Any], expected: frozenset[str], stage: str) -> None:
    if frozenset(value) != expected:
        raise PolicyFailure("cst_saved_field.policy_invalid", stage)


def _parse_identity(value: object) -> RootIdentityV1:
    if not isinstance(value, dict):
        raise PolicyFailure("cst_saved_field.policy_invalid", "root_identity")
    _require_exact_keys(value, frozenset({"volume_serial", "file_id"}), "root_identity")
    volume = value["volume_serial"]
    file_id = value["file_id"]
    if (
        not isinstance(volume, int)
        or isinstance(volume, bool)
        or not 0 <= volume <= (1 << 64) - 1
        or not isinstance(file_id, str)
        or FILE_ID_RE.fullmatch(file_id) is None
    ):
        raise PolicyFailure("cst_saved_field.policy_invalid", "root_identity")
    return RootIdentityV1(volume, file_id)


def _parse_entry(value: object, platform: PolicyPlatform) -> AuthorityEntry:
    if not isinstance(value, dict):
        raise PolicyFailure("cst_saved_field.policy_invalid", "entry")
    _require_exact_keys(
        value,
        frozenset(
            {
                "entry_id",
                "root",
                "root_identity",
                "project_relative",
                "project_sha256",
                "mesh_sha256",
                "bundle_manifest_sha256",
            }
        ),
        "entry",
    )
    entry_id = value["entry_id"]
    root = value["root"]
    relative = value["project_relative"]
    hashes = (
        value["project_sha256"],
        value["mesh_sha256"],
        value["bundle_manifest_sha256"],
    )
    if (
        not isinstance(entry_id, str)
        or ENTRY_ID_RE.fullmatch(entry_id) is None
        or not isinstance(root, str)
        or not isinstance(relative, str)
        or any(not isinstance(item, str) or LOWER_SHA256_RE.fullmatch(item) is None for item in hashes)
    ):
        raise PolicyFailure("cst_saved_field.policy_invalid", "entry")
    validate_windows_path_lexical(root, absolute=True, role="root")
    components = validate_windows_path_lexical(relative, absolute=False, role="project_relative")
    if not components[-1].lower().endswith(".cst"):
        raise PolicyFailure("cst_saved_field.policy_invalid", "project_relative")
    drive = root[:2]
    if not platform.drive_is_local(drive):
        raise PolicyFailure("cst_saved_field.policy_invalid", "root_locality")
    root_path = Path(root)
    evidence, restricted = platform.prove_restricted_directory(root_path)
    _validate_evidence(root, evidence, role="root")
    identity = _parse_identity(value["root_identity"])
    if (evidence.volume_serial, evidence.file_id) != (identity.volume_serial, identity.file_id):
        raise PolicyFailure("cst_saved_field.policy_invalid", "root_identity")
    if not restricted:
        raise PolicyFailure("cst_saved_field.policy_invalid", "root_access")
    return AuthorityEntry(
        entry_id=entry_id,
        root=root,
        root_identity=identity,
        project_relative=relative,
        project_sha256=hashes[0],
        mesh_sha256=hashes[1],
        bundle_manifest_sha256=hashes[2],
    )


def _disabled(failure_id: str) -> PolicyLoadResult:
    return PolicyLoadResult(enabled=False, snapshot=None, failure_id=failure_id)


def load_authority_snapshot(raw_path: str | None, platform: PolicyPlatform) -> PolicyLoadResult:
    if raw_path is None or raw_path == "":
        return _disabled("cst_saved_field.policy_disabled")
    try:
        validate_windows_path_lexical(raw_path, absolute=True, role="policy")
        if not platform.drive_is_local(raw_path[:2]):
            raise PolicyFailure("cst_saved_field.policy_invalid", "policy_locality")
        path = Path(raw_path)
        evidence, raw, restricted = platform.read_verified_file(path, maximum=POLICY_FILE_MAX)
        _validate_evidence(raw_path, evidence, role="policy")
        if not restricted:
            raise PolicyFailure("cst_saved_field.policy_invalid", "policy_access")
        if len(raw) > POLICY_FILE_MAX:
            raise PolicyFailure("cst_saved_field.policy_invalid", "policy_read")
        document = json.loads(raw.decode("utf-8"))
        if not isinstance(document, dict):
            raise PolicyFailure("cst_saved_field.policy_invalid", "policy_schema")
        _require_exact_keys(
            document,
            frozenset({"schema", "enabled", "endpoints", "entries", "manifest_schema"}),
            "policy_schema",
        )
        if _canonical_json(document) != raw:
            raise PolicyFailure("cst_saved_field.policy_invalid", "policy_canonical")
        if (
            document["schema"] != POLICY_SCHEMA
            or type(document["enabled"]) is not bool
            or document["endpoints"] != dict(ENDPOINT_DESCRIPTOR_V1)
            or document["manifest_schema"] != MANIFEST_SCHEMA
        ):
            raise PolicyFailure("cst_saved_field.policy_invalid", "policy_schema")
        values = document["entries"]
        if not isinstance(values, list) or len(values) > POLICY_ENTRY_MAX:
            raise PolicyFailure("cst_saved_field.policy_invalid", "policy_entries")
        if not document["enabled"]:
            return _disabled("cst_saved_field.policy_disabled")
        if not values:
            raise PolicyFailure("cst_saved_field.policy_invalid", "policy_entries")
        entries = tuple(_parse_entry(value, platform) for value in values)
        ids = [entry.entry_id for entry in entries]
        projects = [
            str(PureWindowsPath(entry.root) / PureWindowsPath(entry.project_relative)) for entry in entries
        ]
        root_projects = [
            (entry.root_identity.volume_serial, entry.root_identity.file_id, entry.project_relative)
            for entry in entries
        ]
        if len(ids) != len(set(ids)) or len(root_projects) != len(set(root_projects)):
            raise PolicyFailure("cst_saved_field.policy_invalid", "policy_duplicates")
        revision = hashlib.sha256(raw).hexdigest()
        return PolicyLoadResult(
            enabled=True,
            snapshot=AuthoritySnapshot(
                revision=revision,
                entries=entries,
                _projects=MappingProxyType(dict(zip(projects, entries, strict=True))),
            ),
            failure_id=None,
        )
    except (PolicyFailure, OSError, UnicodeError, json.JSONDecodeError, ValueError, TypeError):
        return _disabled("cst_saved_field.policy_invalid")
