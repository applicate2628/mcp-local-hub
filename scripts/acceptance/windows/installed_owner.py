"""Original foreground custody for A01; transaction acceptance is a separate owner.

The instance and its Python process must stay alive while ``retains_original`` is
true. A deadline or an interrupted wait returns observations, never kills the
launcher, reopens a PID, retries the command, or accepts a Product transaction.
"""

from __future__ import annotations

import ctypes
import hashlib
import json
import math
import os
from pathlib import Path
from subprocess import DEVNULL, Popen, TimeoutExpired
from time import monotonic
from typing import Mapping, Sequence
import uuid


def observe_own_job() -> dict:
    """Observe this caller, using a pseudo-handle which must not be closed."""
    if os.name != "nt":
        raise OSError("A01 native launch requires Windows IsProcessInJob")
    from ctypes import wintypes

    kernel = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel.GetCurrentProcess.argtypes = []
    kernel.GetCurrentProcess.restype = wintypes.HANDLE
    kernel.IsProcessInJob.argtypes = [
        wintypes.HANDLE, wintypes.HANDLE, ctypes.POINTER(wintypes.BOOL)
    ]
    kernel.IsProcessInJob.restype = wintypes.BOOL
    in_job = wintypes.BOOL()
    if not kernel.IsProcessInJob(kernel.GetCurrentProcess(), None, ctypes.byref(in_job)):
        raise ctypes.WinError(ctypes.get_last_error())
    return {"api": "IsProcessInJob", "api_ok": True, "in_job": bool(in_job.value)}


def _finite_seconds(value: float) -> float:
    value = float(value)
    if not math.isfinite(value) or value <= 0:
        raise ValueError("a finite positive receiving/work interval is required")
    return value


class A01Foreground:
    """One invocation, original Popen and two original seekable file owners.

    ``work_seconds`` is the admitted time to receive the foreground result,
    beginning immediately before Popen. Creation itself is not cancellable by
    this deadline. ``receive_for`` is a distinct bounded receiving window; it
    does not reset the work deadline or erase a failed/interrupted attempt.
    """

    def __init__(
        self, run_dir: Path, argv: Sequence[str], *, cwd: Path,
        env: Mapping[str, str], work_seconds: float,
    ) -> None:
        if not argv or any(not isinstance(arg, str) or not arg for arg in argv):
            raise ValueError("explicit nonempty argv strings are required")
        if any(key.upper().startswith("MCPHUB_") for key in env):
            raise ValueError("A01 must use the ordinary environment without MCPHUB_ overrides")
        self.run_dir = Path(run_dir).absolute()
        self.argv = list(argv)
        self.cwd = Path(cwd).absolute()
        self.env = dict(env)
        self.work_seconds = _finite_seconds(work_seconds)
        self.invocation_id = uuid.uuid4().hex
        self._directory_owned = False
        self._start_attempted = False
        self._start_finished = False
        self._process = None
        self._process_created = False
        self._process_context_exited = False
        self._process_context_exit_attempted = False
        self._original_process_handle = None
        self._native_process_handle_close = {
            "original_handle_acquired": False,
            "same_original_handle": False,
            "attempted": False, "returned": False,
            "closed_flag_after": None, "confirmed": False, "error": None,
        }
        self._pid = None
        self._wait_received = False
        self._exit_code = None
        self._started = None
        self._deadline = None
        self._received_at = None
        self._deadline_exceeded = False
        self._interrupted = False
        self._job = None
        self._files = {}
        self._captures = {}
        self._errors = []
        self._persisted = False

    @property
    def retains_original(self) -> bool:
        return self._process is not None or any(not stream.closed for stream in self._files.values())

    @property
    def is_settled(self) -> bool:
        return self._start_finished and not self.retains_original

    def _error(self, phase: str, exc: BaseException) -> None:
        self._errors.append({"phase": phase, "type": type(exc).__name__, "message": str(exc)})
        self._persisted = False

    def _record(self) -> dict:
        captures_received = (
            set(self._captures) == {"stdout", "stderr"}
            and all(row["opened"] and row["data_received"] and row["closed"]
                    for row in self._captures.values())
        )
        if not self._start_finished and self._process is None:
            state = "PREPARING" if self._start_attempted else "NEW"
        elif not self._process_created:
            state = "NOT_STARTED" if not self.retains_original else "PENDING_FINALIZATION"
        elif not self._wait_received:
            state = "PENDING_FOREGROUND"
        elif self.retains_original:
            state = "PENDING_FINALIZATION"
        else:
            state = "FOREGROUND_CLOSED"
        if not self.is_settled:
            result = "PENDING"
        elif (self._wait_received and self._exit_code == 0 and captures_received
              and self._process_context_exited and not self._errors
              and self._native_process_handle_close["confirmed"]
              and not self._deadline_exceeded and not self._interrupted):
            result = "FOREGROUND_OK"
        else:
            result = "FOREGROUND_FAILED"
        return {
            "schema": "a01-original-foreground-observation-v2",
            "invocation_id": self.invocation_id,
            "invocation_id_is_product_transaction_id": False,
            "argv": self.argv, "cwd": str(self.cwd),
            "run_directory_owned": self._directory_owned,
            "state": state, "result": result,
            "transaction_peer_recovery_acceptance": "NOT_EVALUATED",
            "capture_scope": "original-file extent after foreground receipt; no descendant-writer absence proof",
            "own_job_observation": self._job,
            "process": {
                "popen_returned": self._process_created, "pid": self._pid,
                "original_wait_received": self._wait_received, "exit_code": self._exit_code,
                "popen_context_exited": self._process_context_exited,
                "original_object_retained": self._process is not None,
                "popen_context_exit_attempted": self._process_context_exit_attempted,
                "native_process_handle_close_observed": self._native_process_handle_close["confirmed"],
                "native_process_handle_close": dict(self._native_process_handle_close),
            },
            "work": {
                "seconds": self.work_seconds, "started_monotonic": self._started,
                "deadline_monotonic": self._deadline,
                "terminal_received_monotonic": self._received_at,
                "deadline_exceeded": self._deadline_exceeded,
                "interrupted": self._interrupted,
            },
            "captures": self._captures,
            "errors": self._errors,
            "no_termination_or_retry_issued": True,
        }

    def observation(self) -> dict:
        # The consumer cannot rewrite the retained original outcomes through a returned dict.
        result = json.loads(json.dumps(self._record()))
        result["latest_receipt_write_succeeded"] = self._persisted
        return result

    def _persist(self) -> bool:
        self._persisted = False
        if not self._directory_owned:
            return False
        try:
            raw = (json.dumps(self._record(), indent=2, ensure_ascii=False) + "\n").encode("utf-8")
            pending = self.run_dir / "controller-receipt.json.pending"
            with pending.open("wb") as stream:
                stream.write(raw)
                stream.flush()
                os.fsync(stream.fileno())
            pending.replace(self.run_dir / "controller-receipt.json")
        except BaseException as exc:
            self._error("receipt-persistence", exc)
            return False
        self._persisted = True
        return True

    def start(self) -> dict:
        if self._start_attempted:
            raise RuntimeError("one controller instance may start only one invocation")
        self._start_attempted = True
        try:
            self.run_dir.mkdir(parents=False, exist_ok=False)
            self._directory_owned = True
            self._job = observe_own_job()
            if self._job != {"api": "IsProcessInJob", "api_ok": True, "in_job": False}:
                raise RuntimeError("caller is in a Job; a compatible A01 envelope has not been received")
            if not self._persist():
                raise RuntimeError("prelaunch receipt persistence failed; child not started")
            for name in ("stdout", "stderr"):
                path = self.run_dir / ("a01-setup-clean." + name + ".bin")
                self._captures[name] = {
                    "path": str(path), "opened": False, "closed": False,
                    "data_received": False, "bytes": None, "sha256": None,
                }
                # FileIO keeps the same original readable handle for receipt hashing.
                self._files[name] = path.open("x+b", buffering=0)
                self._captures[name]["opened"] = True
            if not self._persist():
                raise RuntimeError("prelaunch capture receipt persistence failed; child not started")
            self._started = monotonic()
            self._deadline = self._started + self.work_seconds
            self._process = Popen(
                self.argv, cwd=self.cwd, env=self.env, stdin=DEVNULL,
                stdout=self._files["stdout"], stderr=self._files["stderr"],
                shell=False, close_fds=True,
            )
            self._process_created = True
            self._pid = self._process.pid
            # Retain the exact handle wrapper returned by this original Popen.
            # No PID lookup, new OpenProcess or independent replacement handle.
            self._original_process_handle = self._process._handle
            self._native_process_handle_close["original_handle_acquired"] = True
            self._process.__enter__()
        except BaseException as exc:
            self._error("launch", exc)
            if self._process is None:
                self._finish_captures()
        self._start_finished = True
        # A post-launch persistence/interpretation error never discards this object's custody.
        self._persist()
        return self.observation()

    def wait_work(self) -> dict:
        if not self._start_attempted:
            raise RuntimeError("start must be called first")
        if self._wait_received or self._process is None:
            return self._finish()
        remaining = self._deadline - monotonic()
        if remaining <= 0:
            self._deadline_exceeded = True
            self._persist()
            return self.observation()
        return self._receive(remaining, work_window=True)

    def receive_for(self, seconds: float) -> dict:
        seconds = _finite_seconds(seconds)
        if not self._start_attempted:
            raise RuntimeError("start must be called first")
        if self._wait_received or self._process is None:
            return self._finish()
        return self._receive(seconds, work_window=False)

    def note_interruption(self, exc: BaseException) -> dict:
        """Retain a caller interruption between receiving calls, without losing custody."""
        self._interrupted = True
        self._error("caller-interruption", exc)
        self._persist()
        return self.observation()

    def _receive(self, seconds: float, *, work_window: bool) -> dict:
        try:
            code = self._process.wait(timeout=seconds)
            if not isinstance(code, int) or isinstance(code, bool):
                raise RuntimeError("original Popen.wait did not return a terminal integer")
            self._received_at = monotonic()
            self._wait_received = True
            self._exit_code = code
            if self._received_at > self._deadline:
                self._deadline_exceeded = True
        except TimeoutExpired:
            if work_window or monotonic() >= self._deadline:
                self._deadline_exceeded = True
        except BaseException as exc:
            self._interrupted = True
            self._error("original-wait", exc)
        return self._finish()

    def _finish_captures(self) -> None:
        for name, stream in self._files.items():
            record = self._captures[name]
            if stream.closed:
                record["closed"] = True
                continue
            if not record["data_received"]:
                try:
                    before = os.fstat(stream.fileno())
                    stream.seek(0)
                    digest, size = hashlib.sha256(), 0
                    # A failed foreground may leave an inherited writer. Receive
                    # only the observed extent; never chase its moving EOF.
                    while size < before.st_size:
                        block = stream.read(min(1024 * 1024, before.st_size - size))
                        if not block:
                            raise RuntimeError("original capture ended before its observed extent")
                        digest.update(block)
                        size += len(block)
                    after = os.fstat(stream.fileno())
                    identity = lambda stat: (stat.st_dev, stat.st_ino, stat.st_size, stat.st_mtime_ns)
                    if identity(before) != identity(after) or size != after.st_size:
                        raise RuntimeError("original capture changed while being received")
                    record.update(data_received=True, bytes=size, sha256=digest.hexdigest())
                except BaseException as exc:
                    self._error(name + "-receive", exc)
            try:
                stream.close()
            except BaseException as exc:
                self._error(name + "-close", exc)
            record["closed"] = stream.closed

    def _close_original_process_handle(self) -> None:
        """Receive exactly one Close on this original Popen handle after Wait.

        CPython Handle.Close sets its `closed` flag *before* CloseHandle. The
        flag alone cannot prove native close after an exception. Preserve that
        failure, keep the original object, and never repeat the native attempt.
        """
        row = self._native_process_handle_close
        if not self._wait_received or self._process is None or row["attempted"] or row["error"] is not None:
            return
        try:
            handle = self._original_process_handle
            row["same_original_handle"] = handle is not None and handle is getattr(self._process, "_handle", None)
            if not row["original_handle_acquired"] or not row["same_original_handle"]:
                raise RuntimeError("original Popen process handle was not retained")
            if not callable(getattr(handle, "Close", None)) or getattr(handle, "closed", None) is not False:
                raise RuntimeError("original process handle close is unavailable or was not observed")
            row["attempted"] = True
            result = handle.Close()
            row["returned"] = True
            row["closed_flag_after"] = getattr(handle, "closed", None)
            if result is not None or row["closed_flag_after"] is not True:
                raise RuntimeError("original process handle Close returned an unsupported result")
            row["confirmed"] = True
        except BaseException as exc:
            if self._original_process_handle is not None:
                row["closed_flag_after"] = getattr(self._original_process_handle, "closed", None)
            row["error"] = {"type": type(exc).__name__, "message": str(exc)}
            self._error("original-process-handle-close", exc)
            return
        # Semantic context/capture errors remain in the receipt, even when the
        # original process handle itself is now positively closed.
        self._original_process_handle = None
        self._process = None

    def _finish(self) -> dict:
        if self._wait_received:
            # Only original terminal receipt permits capture receiving/finalization.
            self._finish_captures()
            if self._process is not None:
                if not self._process_context_exit_attempted:
                    self._process_context_exit_attempted = True
                    try:
                        self._process.__exit__(None, None, None)
                    except BaseException as exc:
                        self._error("popen-context-exit", exc)
                    else:
                        self._process_context_exited = True
                self._close_original_process_handle()
        elif not self._process_created:
            self._finish_captures()
        self._persist()
        return self.observation()
