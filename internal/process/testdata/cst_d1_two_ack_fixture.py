"""Opt-in D1 test child: transfer-owned synthetic two-ACK custody only.

The synthetic branch never imports CST. Native vendor execution is deliberately
unavailable until the process-side frame/GDB/postflight owner is complete.
"""

from __future__ import annotations

import ctypes
import hashlib
import json
import os
import sys
import time
from pathlib import Path


EVENTS = (
    "preVendorReady", "releaseVendor", "readyE", "releaseE", "readyH",
    "releaseH", "postflightReady", "releaseSettle", "cancel",
)
KEYS = frozenset((
    "version", "mode", "runNonce", "events", "sourceProject", "workspaceChild",
    "controlRoot", "sourceManifestSha256", "helperSha256", "timeoutMs",
))


class Blocked(Exception):
    def __init__(self, status: str):
        super().__init__(status)
        self.status = status


def exact_object(pairs: list[tuple[str, object]]) -> dict[str, object]:
    result: dict[str, object] = {}
    for key, value in pairs:
        if key in result:
            raise Blocked("BLOCKED:request_duplicate_key")
        result[key] = value
    return result


def digest_file(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1 << 20), b""):
            digest.update(chunk)
    return digest.hexdigest()


def identity_sha(path: Path) -> str:
    info = path.stat(follow_symlinks=False)
    if not path.is_dir() or info.st_nlink != 1 or info.st_ino < 0 or info.st_ino >= (1 << 64):
        raise Blocked("BLOCKED:workspace_identity")
    # Match BY_HANDLE_FILE_INFORMATION's 32-bit volume serial and 64-bit file
    # index. Go confirms that pair on its independent no-follow held handle.
    return hashlib.sha256(f"{info.st_dev & 0xffffffff}:{info.st_ino}".encode("ascii")).hexdigest()


class Events:
    def __init__(self, names: dict[str, str], timeout_ms: int):
        if type(names) is not dict or set(names) != set(EVENTS) or len(set(names.values())) != len(EVENTS):
            raise Blocked("BLOCKED:event_names")
        self.kernel = ctypes.WinDLL("kernel32", use_last_error=True)
        self.kernel.OpenEventW.argtypes = [ctypes.c_uint32, ctypes.c_int, ctypes.c_wchar_p]
        self.kernel.OpenEventW.restype = ctypes.c_void_p
        self.kernel.WaitForSingleObject.argtypes = [ctypes.c_void_p, ctypes.c_uint32]
        self.kernel.WaitForSingleObject.restype = ctypes.c_uint32
        self.kernel.SetEvent.argtypes = [ctypes.c_void_p]
        self.kernel.SetEvent.restype = ctypes.c_int
        self.kernel.CloseHandle.argtypes = [ctypes.c_void_p]
        self.kernel.CloseHandle.restype = ctypes.c_int
        self.timeout_ms = timeout_ms
        self.handles: dict[str, int] = {}
        try:
            for key in EVENTS:
                name = names[key]
                if type(name) is not str or not name.startswith("Local\\McpHubCSTD1TwoACK-") or "\0" in name:
                    raise Blocked("BLOCKED:event_names")
                handle = self.kernel.OpenEventW(0x100002, 0, name)
                if not handle:
                    raise Blocked("BLOCKED:event_open")
                self.handles[key] = handle
        except BaseException:
            self.close()
            raise

    def close(self) -> None:
        for handle in self.handles.values():
            self.kernel.CloseHandle(handle)
        self.handles.clear()

    def signaled(self, key: str, wait_ms: int = 0) -> bool:
        state = self.kernel.WaitForSingleObject(self.handles[key], wait_ms)
        if state == 0:
            return True
        if state == 0x102:
            return False
        raise Blocked("BLOCKED:event_wait")

    def ready_wait(self, ready: str, release: str) -> None:
        if self.signaled(release) or self.signaled("cancel"):
            raise Blocked("BLOCKED:barrier_order")
        if not self.kernel.SetEvent(self.handles[ready]):
            raise Blocked("BLOCKED:event_ready")
        end = time.monotonic() + self.timeout_ms / 1000.0
        while time.monotonic() < end:
            if self.signaled("cancel"):
                raise Blocked("BLOCKED:barrier_lost")
            if self.signaled(release, 10):
                if self.signaled("cancel"):
                    raise Blocked("BLOCKED:barrier_lost")
                return
        raise Blocked("BLOCKED:barrier_lost")


def proof(control: Path, name: str, payload: dict[str, object]) -> None:
    data = json.dumps(payload, sort_keys=True, separators=(",", ":")).encode("utf-8")
    if len(data) > 4096:
        raise Blocked("BLOCKED:proof_size")
    with (control / name).open("xb") as output:
        output.write(data)
        output.flush()
        os.fsync(output.fileno())


def request_from_stdin() -> dict[str, object]:
    raw = sys.stdin.buffer.read(4097)
    if len(raw) > 4096:
        raise Blocked("BLOCKED:request_size")
    request = json.loads(raw, object_pairs_hook=exact_object)
    if type(request) is not dict or set(request) != KEYS or request["version"] != 2 or request["mode"] != "synthetic":
        raise Blocked("BLOCKED:request_shape")
    if type(request["runNonce"]) is not str or len(request["runNonce"]) != 32 or any(c not in "0123456789abcdef" for c in request["runNonce"]):
        raise Blocked("BLOCKED:run_nonce")
    if type(request["timeoutMs"]) is not int or not 100 <= request["timeoutMs"] <= 10000:
        raise Blocked("BLOCKED:timeout")
    for key in ("sourceProject", "workspaceChild", "controlRoot"):
        if type(request[key]) is not str or not Path(request[key]).is_absolute():
            raise Blocked("BLOCKED:request_path")
    for key in ("sourceManifestSha256", "helperSha256"):
        value = request[key]
        if type(value) is not str or len(value) != 64 or any(c not in "0123456789abcdef" for c in value):
            raise Blocked("BLOCKED:request_hash")
    if digest_file(Path(__file__)) != request["helperSha256"]:
        raise Blocked("BLOCKED:helper_hash")
    return request


def run(request: dict[str, object], events: Events) -> dict[str, object]:
    from mcphub_em_mcp.cst_saved_field_transfer import AuthorizedBundleTransfer, inventory_manifest_v2

    source = Path(request["sourceProject"])
    workspace = Path(request["workspaceChild"])
    control = Path(request["controlRoot"])
    if workspace.parent != control or workspace.exists() or not control.is_dir():
        raise Blocked("BLOCKED:workspace_path")
    source_manifest = inventory_manifest_v2(source)
    if source_manifest.aggregate_sha256 != request["sourceManifestSha256"]:
        raise Blocked("BLOCKED:source_manifest")
    snapshot = AuthorizedBundleTransfer(source_manifest).execute(source, workspace)
    settled = False
    identity = identity_sha(workspace)
    try:
        shared = {"version": 2, "runNonce": request["runNonce"],
                  "sourceManifestSha256": source_manifest.aggregate_sha256,
                  "copyManifestSha256": snapshot.manifest.aggregate_sha256,
                  "rowCount": len(snapshot.manifest.rows),
                  "workspaceIdentitySha256": identity}
        proof(control, "pre-vendor.json", {**shared, "phase": "preVendor"})
        events.ready_wait("preVendorReady", "releaseVendor")
        if inventory_manifest_v2(source) != source_manifest or identity_sha(workspace) != identity:
            raise Blocked("BLOCKED:pre_vendor_drift")
        # The synthetic marker is the only vendor stand-in. No CST import occurs.
        proof(control, "vendor-entered.json", {"runNonce": request["runNonce"], "phase": "vendor"})
        for field in ("E", "H"):
            proof(control, f"stage-{field}.json", {"runNonce": request["runNonce"], "phase": field})
            events.ready_wait("ready" + field, "release" + field)
        post_source = inventory_manifest_v2(source)
        post_copy = inventory_manifest_v2(workspace / source.name)
        if post_source != source_manifest or post_copy != snapshot.manifest or identity_sha(workspace) != identity:
            raise Blocked("BLOCKED:postflight_drift")
        proof(control, "postflight.json", {**shared, "phase": "postflight",
                  "sourcePreserved": True, "copyAudited": True, "vendorClosed": True,
                  "vendorLease": "not-created"})
        events.ready_wait("postflightReady", "releaseSettle")
        if identity_sha(workspace) != identity or inventory_manifest_v2(source) != source_manifest:
            raise Blocked("BLOCKED:pre_settle_drift")
        snapshot.settle()
        settled = snapshot.settled and not workspace.exists()
        if not settled:
            raise Blocked("BLOCKED:lease_settlement")
        return {"status": "PASS:synthetic_two_ack", "leaseSettled": True}
    finally:
        if not settled and identity_sha(workspace) == identity:
            snapshot.settle()


def main() -> int:
    events = None
    result: dict[str, object] = {"status": "BLOCKED:preflight", "leaseSettled": False}
    try:
        request = request_from_stdin()
        events = Events(request["events"], request["timeoutMs"])
        result = run(request, events)
    except Blocked as exc:
        result["status"] = exc.status
    except BaseException as exc:
        result["status"] = "BLOCKED:runtime_exception"
        result["errorType"] = type(exc).__name__
    finally:
        if events is not None:
            events.close()
    sys.stdout.write(json.dumps(result, sort_keys=True, separators=(",", ":")) + "\n")
    sys.stdout.flush()
    return 0 if result["status"] == "PASS:synthetic_two_ack" else 1


if __name__ == "__main__":
    raise SystemExit(main())
