"""Query-only AEDT child owner. Never use this path for solve/export jobs.

The caller owns a private project copy and workspace. This module returns only
after its exact Windows Job Object is empty, so the caller may then remove that
workspace. An uncertain settlement is an error, not a cleanup instruction.
"""

from __future__ import annotations

import ctypes
import math
import os
import stat
import subprocess
import threading
import time
from collections.abc import Callable, Mapping, Sequence
from ctypes import wintypes
from dataclasses import dataclass
from pathlib import Path

from .aedt_batch import aedt_command
from .windows_private_directory import OwnedPrivateDirectory

_CREATE_SUSPENDED = 0x00000004
_CREATE_UNICODE_ENVIRONMENT = 0x00000400
_CREATE_NO_WINDOW = 0x08000000
_EXTENDED_STARTUPINFO_PRESENT = 0x00080000
_STARTF_USESTDHANDLES = 0x00000100
_PROC_THREAD_ATTRIBUTE_HANDLE_LIST = 0x00020002
_JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE = 0x00002000
_JOB_OBJECT_EXTENDED_LIMIT_INFORMATION = 9
_JOB_OBJECT_BASIC_ACCOUNTING_INFORMATION = 1
_JOB_OBJECT_BASIC_PROCESS_ID_LIST = 3
_WAIT_OBJECT_0 = 0
_WAIT_TIMEOUT = 0x102
_STILL_ACTIVE = 259
_SYNCHRONIZE = 0x00100000
_ERROR_MORE_DATA = 234
_ERROR_INVALID_PARAMETER = 87
_POLL_SECONDS = 0.01
_RESULT_MAX_BYTES = 1_048_576
_OUTPUT_MAX_BYTES = 65_536
_CLEANUP_SECONDS = 5.0


class WorkspaceBoundaryFailure(ValueError):
    """The held private workspace or an immediate child changed before launch."""


def _plain_immediate_file(path: Path, workspace: Path) -> bool:
    if str(path.parent) != str(workspace):
        return False
    try:
        info = path.lstat()
    except OSError:
        return False
    return stat.S_ISREG(info.st_mode) and not (getattr(info, "st_file_attributes", 0) & 0x400)


def _check_bound_workspace(
    owner: OwnedPrivateDirectory,
    workspace: Path,
    script: Path,
    result_path: Path,
    environ: Mapping[str, str] | None,
) -> None:
    try:
        owner.revalidate()
        if (
            str(workspace) != str(owner.path)
            or script.name not in {"sentinel.py", "query.py"}
            or not _plain_immediate_file(script, owner.path)
            or str(result_path.parent) != str(owner.path)
            or result_path.name != "result.json"
            or environ is None
            or environ.get("MCPHUB_HFSS_RESULT") != str(result_path)
        ):
            raise WorkspaceBoundaryFailure("private workspace boundary changed")
        try:
            result_path.lstat()
        except FileNotFoundError:
            pass
        else:
            if not _plain_immediate_file(result_path, owner.path):
                raise WorkspaceBoundaryFailure("private workspace boundary changed")
        if script.name == "query.py":
            request = owner.path / "request.json"
            if (
                environ.get("MCPHUB_HFSS_CONFIG") != str(request)
                or not _plain_immediate_file(request, owner.path)
            ):
                raise WorkspaceBoundaryFailure("private workspace boundary changed")
        elif "MCPHUB_HFSS_CONFIG" in environ:
            raise WorkspaceBoundaryFailure("private workspace boundary changed")
    except OSError as exc:
        raise WorkspaceBoundaryFailure("private workspace boundary changed") from exc


class _StartupInfo(ctypes.Structure):
    _fields_ = [
        ("cb", wintypes.DWORD),
        ("lpReserved", wintypes.LPWSTR),
        ("lpDesktop", wintypes.LPWSTR),
        ("lpTitle", wintypes.LPWSTR),
        ("dwX", wintypes.DWORD),
        ("dwY", wintypes.DWORD),
        ("dwXSize", wintypes.DWORD),
        ("dwYSize", wintypes.DWORD),
        ("dwXCountChars", wintypes.DWORD),
        ("dwYCountChars", wintypes.DWORD),
        ("dwFillAttribute", wintypes.DWORD),
        ("dwFlags", wintypes.DWORD),
        ("wShowWindow", wintypes.WORD),
        ("cbReserved2", wintypes.WORD),
        ("lpReserved2", ctypes.POINTER(ctypes.c_ubyte)),
        ("hStdInput", wintypes.HANDLE),
        ("hStdOutput", wintypes.HANDLE),
        ("hStdError", wintypes.HANDLE),
    ]


class _StartupInfoEx(ctypes.Structure):
    _fields_ = [("StartupInfo", _StartupInfo), ("lpAttributeList", wintypes.LPVOID)]


class _ProcessInformation(ctypes.Structure):
    _fields_ = [
        ("hProcess", wintypes.HANDLE),
        ("hThread", wintypes.HANDLE),
        ("dwProcessId", wintypes.DWORD),
        ("dwThreadId", wintypes.DWORD),
    ]


class _BasicLimitInformation(ctypes.Structure):
    _fields_ = [
        ("PerProcessUserTimeLimit", ctypes.c_int64),
        ("PerJobUserTimeLimit", ctypes.c_int64),
        ("LimitFlags", wintypes.DWORD),
        ("MinimumWorkingSetSize", ctypes.c_size_t),
        ("MaximumWorkingSetSize", ctypes.c_size_t),
        ("ActiveProcessLimit", wintypes.DWORD),
        ("Affinity", ctypes.c_size_t),
        ("PriorityClass", wintypes.DWORD),
        ("SchedulingClass", wintypes.DWORD),
    ]


class _IoCounters(ctypes.Structure):
    _fields_ = [
        (name, ctypes.c_uint64)
        for name in (
            "ReadOperationCount",
            "WriteOperationCount",
            "OtherOperationCount",
            "ReadTransferCount",
            "WriteTransferCount",
            "OtherTransferCount",
        )
    ]


class _ExtendedLimitInformation(ctypes.Structure):
    _fields_ = [
        ("BasicLimitInformation", _BasicLimitInformation),
        ("IoInfo", _IoCounters),
        ("ProcessMemoryLimit", ctypes.c_size_t),
        ("JobMemoryLimit", ctypes.c_size_t),
        ("PeakProcessMemoryUsed", ctypes.c_size_t),
        ("PeakJobMemoryUsed", ctypes.c_size_t),
    ]


class _BasicAccountingInformation(ctypes.Structure):
    _fields_ = [
        ("TotalUserTime", ctypes.c_int64),
        ("TotalKernelTime", ctypes.c_int64),
        ("ThisPeriodTotalUserTime", ctypes.c_int64),
        ("ThisPeriodTotalKernelTime", ctypes.c_int64),
        ("TotalPageFaultCount", wintypes.DWORD),
        ("TotalProcesses", wintypes.DWORD),
        ("ActiveProcesses", wintypes.DWORD),
        ("TotalTerminatedProcesses", wintypes.DWORD),
    ]


@dataclass(frozen=True)
class QueryProcessResult:
    pid: int
    exit_code: int
    total_processes: int
    active_processes: int
    stdout: bytes
    stderr: bytes
    stdout_truncated: bool
    stderr_truncated: bool
    result_bytes: bytes
    owned_pids: tuple[int, ...]


@dataclass(frozen=True)
class JobFailurePoint:
    phase: str
    branch: str
    native_error_code: int | None = None


@dataclass(frozen=True)
class JobObservation:
    phase: str
    job_total: int | None
    job_active: int | None
    pid_list_assigned_count: int | None
    pid_list_returned_count: int | None
    opened_unique_count: int
    open_invalid_parameter_skip_attempts: int
    parent_wait_state: str | None
    opened_wait_state: str | None
    observation_error_operation: str | None = None
    observation_error_code: int | None = None


@dataclass(frozen=True)
class JobOperationOutcome:
    status: str = "not_attempted"
    native_error_code: int | None = None


@dataclass(frozen=True)
class JobCloseOutcome:
    attempted_count: int = 0
    failed_count: int = 0
    first_native_error_code: int | None = None


@dataclass(frozen=True)
class JobCleanupDiagnostic:
    pre_termination_census: JobOperationOutcome
    job_termination: JobOperationOutcome
    launch_termination: JobOperationOutcome
    drain: str
    readers: str
    descriptor_closes: JobCloseOutcome
    job_handle_close: JobOperationOutcome
    other_handle_closes: JobCloseOutcome
    attribute_list: str


@dataclass(frozen=True)
class JobSettlementDiagnostic:
    first_failure: JobFailurePoint
    final_failure_id: str
    first_failure_sample: JobObservation | None
    last_sample: JobObservation | None
    cleanup: JobCleanupDiagnostic


class _JobDiagnosticState:
    """Bounded, owner-local observations; never participates in settlement."""

    def __init__(self) -> None:
        self.job_total: int | None = None
        self.job_active: int | None = None
        self.pid_list_assigned_count: int | None = None
        self.pid_list_returned_count: int | None = None
        self.open_invalid_parameter_skip_attempts = 0
        self.parent_wait_state: str | None = None
        self.opened_wait_state: str | None = None
        self.observation_error_operation: str | None = None
        self.observation_error_code: int | None = None
        self.first_failure: JobFailurePoint | None = None
        self.first_failure_sample: JobObservation | None = None
        self.last_sample: JobObservation | None = None

    def sample(self, phase: str, opened_count: int) -> None:
        if (
            self.pid_list_assigned_count is None
            and self.job_total is None
            and self.observation_error_operation is None
        ):
            return
        self.last_sample = JobObservation(
            phase, self.job_total, self.job_active, self.pid_list_assigned_count,
            self.pid_list_returned_count, opened_count,
            self.open_invalid_parameter_skip_attempts, self.parent_wait_state,
            self.opened_wait_state, self.observation_error_operation,
            self.observation_error_code,
        )

    def fail(self, phase: str, branch: str, opened_count: int, code: int | None = None) -> None:
        if self.first_failure is None:
            self.sample(phase, opened_count)
            self.first_failure = JobFailurePoint(phase, branch, code)
            self.first_failure_sample = self.last_sample

    def finish(self, failure_id: str, cleanup: JobCleanupDiagnostic) -> JobSettlementDiagnostic:
        assert self.first_failure is not None
        return JobSettlementDiagnostic(
            self.first_failure, failure_id, self.first_failure_sample, self.last_sample, cleanup
        )


class QueryProcessFailure(RuntimeError):
    def __init__(
        self,
        failure_id: str,
        *,
        pid: int | None,
        settled: bool,
        owned_pids: tuple[int, ...] = (),
        exit_code: int | None = None,
        stdout: bytes = b"",
        stderr: bytes = b"",
        diagnostic: JobSettlementDiagnostic | None = None,
    ) -> None:
        super().__init__(failure_id)
        self.failure_id = failure_id
        self.pid = pid
        self.settled = settled
        self.owned_pids = owned_pids
        self.exit_code = exit_code
        self.stdout = stdout
        self.stderr = stderr
        self.diagnostic = diagnostic


def _kernel32():
    dll = ctypes.WinDLL("kernel32", use_last_error=True)
    handle = wintypes.HANDLE
    dll.CreateJobObjectW.argtypes = [wintypes.LPVOID, wintypes.LPCWSTR]
    dll.CreateJobObjectW.restype = handle
    dll.SetInformationJobObject.argtypes = [handle, ctypes.c_int, wintypes.LPVOID, wintypes.DWORD]
    dll.QueryInformationJobObject.argtypes = [
        handle,
        ctypes.c_int,
        wintypes.LPVOID,
        wintypes.DWORD,
        wintypes.LPVOID,
    ]
    dll.IsProcessInJob.argtypes = [handle, handle, ctypes.POINTER(wintypes.BOOL)]
    dll.InitializeProcThreadAttributeList.argtypes = [
        wintypes.LPVOID,
        wintypes.DWORD,
        wintypes.DWORD,
        ctypes.POINTER(ctypes.c_size_t),
    ]
    dll.UpdateProcThreadAttribute.argtypes = [
        wintypes.LPVOID,
        wintypes.DWORD,
        ctypes.c_size_t,
        wintypes.LPVOID,
        ctypes.c_size_t,
        wintypes.LPVOID,
        wintypes.LPVOID,
    ]
    dll.DeleteProcThreadAttributeList.argtypes = [wintypes.LPVOID]
    dll.CreateProcessW.argtypes = [
        wintypes.LPCWSTR,
        wintypes.LPWSTR,
        wintypes.LPVOID,
        wintypes.LPVOID,
        wintypes.BOOL,
        wintypes.DWORD,
        wintypes.LPVOID,
        wintypes.LPCWSTR,
        ctypes.POINTER(_StartupInfoEx),
        ctypes.POINTER(_ProcessInformation),
    ]
    dll.ResumeThread.argtypes = [handle]
    dll.ResumeThread.restype = wintypes.DWORD
    dll.WaitForSingleObject.argtypes = [handle, wintypes.DWORD]
    dll.WaitForSingleObject.restype = wintypes.DWORD
    dll.GetExitCodeProcess.argtypes = [handle, ctypes.POINTER(wintypes.DWORD)]
    dll.OpenProcess.argtypes = [wintypes.DWORD, wintypes.BOOL, wintypes.DWORD]
    dll.OpenProcess.restype = handle
    dll.TerminateProcess.argtypes = [handle, wintypes.UINT]
    dll.TerminateJobObject.argtypes = [handle, wintypes.UINT]
    dll.CloseHandle.argtypes = [handle]
    return dll


def _checked(ok: int, action: str) -> None:
    if not ok:
        raise ctypes.WinError(ctypes.get_last_error(), action)


def _assign_process_to_job(job: int, process: int, pid: int) -> None:
    del pid  # the caller retains the exact identity for failed pre-assignment cleanup
    kernel32 = _kernel32()
    kernel32.AssignProcessToJobObject.argtypes = [wintypes.HANDLE, wintypes.HANDLE]
    _checked(kernel32.AssignProcessToJobObject(job, process), "AssignProcessToJobObject")


def _accounting(kernel32, job: int) -> _BasicAccountingInformation:
    info = _BasicAccountingInformation()
    _checked(
        kernel32.QueryInformationJobObject(
            job,
            _JOB_OBJECT_BASIC_ACCOUNTING_INFORMATION,
            ctypes.byref(info),
            ctypes.sizeof(info),
            None,
        ),
        "QueryInformationJobObject",
    )
    return info


def _job_pids(
    kernel32, job: int, diagnostic: _JobDiagnosticState | None = None
) -> tuple[int, ...]:
    capacity = 16
    while capacity <= 4096:
        buffer = ctypes.create_string_buffer(8 + capacity * ctypes.sizeof(ctypes.c_size_t))
        ok = kernel32.QueryInformationJobObject(
            job,
            _JOB_OBJECT_BASIC_PROCESS_ID_LIST,
            buffer,
            ctypes.sizeof(buffer),
            None,
        )
        assigned = ctypes.cast(buffer, ctypes.POINTER(wintypes.DWORD))[0]
        returned = ctypes.cast(buffer, ctypes.POINTER(wintypes.DWORD))[1]
        if diagnostic is not None and (ok or ctypes.get_last_error() == _ERROR_MORE_DATA):
            diagnostic.pid_list_assigned_count = int(assigned)
            diagnostic.pid_list_returned_count = int(returned)
        if not ok and ctypes.get_last_error() != _ERROR_MORE_DATA:
            if diagnostic is not None:
                diagnostic.observation_error_operation = "pid_list_query"
                diagnostic.observation_error_code = ctypes.get_last_error() or None
            raise ctypes.WinError(ctypes.get_last_error(), "QueryInformationJobObject(PIDs)")
        if not ok or returned < assigned or returned > capacity:
            capacity = max(capacity * 2, int(assigned))
            continue
        ids = ctypes.cast(ctypes.byref(buffer, 8), ctypes.POINTER(ctypes.c_size_t))
        return tuple(int(ids[index]) for index in range(returned))
    if diagnostic is not None:
        diagnostic.observation_error_operation = "pid_list_query"
    raise RuntimeError("owned Job Object process list exceeded bounded census")


def _observe_job_processes(
    kernel32, job: int, processes: dict[int, int], handles: list[int],
    diagnostic: _JobDiagnosticState | None = None,
) -> None:
    for pid in _job_pids(kernel32, job, diagnostic):
        if pid in processes:
            continue
        handle = kernel32.OpenProcess(_SYNCHRONIZE, False, pid)
        if not handle:
            if ctypes.get_last_error() == _ERROR_INVALID_PARAMETER:
                if diagnostic is not None:
                    diagnostic.open_invalid_parameter_skip_attempts += 1
                continue  # the enumerated process already terminated
            if diagnostic is not None:
                diagnostic.observation_error_operation = "pid_open"
                diagnostic.observation_error_code = ctypes.get_last_error() or None
            raise ctypes.WinError(ctypes.get_last_error(), "OpenProcess(owned Job PID)")
        processes[pid] = handle
        handles.append(handle)


def _all_processes_signaled(
    kernel32, processes: dict[int, int], diagnostic: _JobDiagnosticState | None = None
) -> bool:
    observed = [kernel32.WaitForSingleObject(handle, 0) for handle in processes.values()]
    if any(result not in (_WAIT_OBJECT_0, _WAIT_TIMEOUT) for result in observed):
        if diagnostic is not None:
            diagnostic.opened_wait_state = "error"
            diagnostic.observation_error_operation = "opened_wait"
        raise RuntimeError("owned process handle wait failed")
    all_signaled = all(result == _WAIT_OBJECT_0 for result in observed)
    if diagnostic is not None:
        diagnostic.opened_wait_state = "all_signaled" if all_signaled else "pending"
    return all_signaled


def _capture_pipe(
    fd: int, maximum: int, data: bytearray, truncated: list[bool], errors: list[OSError]
) -> None:
    try:
        while chunk := os.read(fd, 8192):
            room = max(0, maximum - len(data))
            data.extend(chunk[:room])
            if len(chunk) > room:
                truncated[0] = True
    except OSError as exc:
        errors.append(exc)


def _environment_block(environ: Mapping[str, str] | None):
    if environ is None:
        return None
    merged = dict(os.environ)
    merged.update(environ)
    if any("\0" in key or "=" in key or "\0" in value for key, value in merged.items()):
        raise ValueError("invalid process environment")
    return ctypes.create_unicode_buffer(
        "\0".join(
            f"{key}={value}" for key, value in sorted(merged.items(), key=lambda item: item[0].casefold())
        )
        + "\0\0"
    )


def _run_contained_query_command(
    command: Sequence[str],
    *,
    workspace: Path,
    result_path: Path,
    timeout_s: float,
    cancel_event: threading.Event | None = None,
    environ: Mapping[str, str] | None = None,
    read_result: Callable[[], bytes],
    max_output_bytes: int = _OUTPUT_MAX_BYTES,
    cleanup_timeout_s: float = _CLEANUP_SECONDS,
    workspace_owner: OwnedPrivateDirectory | None = None,
    script_path: Path | None = None,
) -> QueryProcessResult:
    """Private real-process seam used by the query wrapper and synthetic tests."""
    if os.name != "nt":
        raise OSError("HFSS contained query requires Windows")
    import msvcrt

    if not command or any(not isinstance(arg, str) or "\0" in arg for arg in command):
        raise ValueError("invalid command")
    if (
        not math.isfinite(timeout_s)
        or timeout_s <= 0
        or not math.isfinite(cleanup_timeout_s)
        or cleanup_timeout_s <= 0
    ):
        raise ValueError("invalid process deadline")
    if not 1 <= max_output_bytes <= _RESULT_MAX_BYTES:
        raise ValueError("invalid output cap")
    if cancel_event is not None and cancel_event.is_set():
        raise QueryProcessFailure(
            "hfss_query.cancel", pid=None, settled=True,
            diagnostic=JobSettlementDiagnostic(
                JobFailurePoint("setup", "cancel"), "hfss_query.cancel", None, None,
                JobCleanupDiagnostic(
                    JobOperationOutcome(), JobOperationOutcome(), JobOperationOutcome(),
                    "not_attempted", "not_started",
                    JobCloseOutcome(), JobOperationOutcome(), JobCloseOutcome(), "not_initialized",
                ),
            ),
        )
    if workspace_owner is not None:
        if script_path is None:
            raise WorkspaceBoundaryFailure("private workspace script absent")
        _check_bound_workspace(workspace_owner, workspace, script_path, result_path, environ)
    elif not workspace.is_dir() or str(result_path.parent) != str(workspace):
        raise ValueError("result must be an immediate child of the private workspace")
    executable = Path(command[0]).resolve(strict=True)
    if not executable.is_file():
        raise ValueError("executable must be a regular file")
    environment = _environment_block(environ)
    deadline = time.monotonic() + timeout_s
    kernel32 = _kernel32()
    handles: list[int] = []
    fds: list[int] = []
    threads: list[threading.Thread] = []
    output = [bytearray(), bytearray()]
    truncated = [[False], [False]]
    read_errors: list[OSError] = []
    job = 0
    process = _ProcessInformation()
    attributes = None
    attributes_initialized = False
    startup = _StartupInfoEx()
    assigned = False
    settled = False
    failure: BaseException | None = None
    outcome: QueryProcessResult | None = None
    pid: int | None = None
    processes: dict[int, int] = {}
    census_failed = False
    cleanup_failed = False
    cleanup_cause: OSError | None = None
    diagnostic = _JobDiagnosticState()
    phase = "setup"
    branch = "create_job"
    pre_termination_census = JobOperationOutcome()
    job_termination = JobOperationOutcome()
    launch_termination = JobOperationOutcome()
    drain = "not_attempted"
    readers = "not_started"
    fd_close_attempts = fd_close_failures = 0
    fd_close_error: int | None = None
    handle_close_attempts = handle_close_failures = 0
    handle_close_error: int | None = None
    job_handle_close = JobOperationOutcome()
    attribute_list = "not_initialized"
    try:
        job = kernel32.CreateJobObjectW(None, None)
        _checked(job, "CreateJobObjectW")
        handles.append(job)
        branch = "set_job_limits"
        limits = _ExtendedLimitInformation()
        limits.BasicLimitInformation.LimitFlags = _JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
        _checked(
            kernel32.SetInformationJobObject(
                job,
                _JOB_OBJECT_EXTENDED_LIMIT_INFORMATION,
                ctypes.byref(limits),
                ctypes.sizeof(limits),
            ),
            "SetInformationJobObject",
        )

        branch = "pipe_setup"
        stdin_fd = os.open(os.devnull, os.O_RDONLY)
        fds.append(stdin_fd)
        stdout_read, stdout_write = os.pipe()
        fds.extend((stdout_read, stdout_write))
        stderr_read, stderr_write = os.pipe()
        fds.extend((stderr_read, stderr_write))
        child_handles = [msvcrt.get_osfhandle(fd) for fd in (stdin_fd, stdout_write, stderr_write)]
        for child_handle in child_handles:
            os.set_handle_inheritable(child_handle, True)
        size = ctypes.c_size_t()
        kernel32.InitializeProcThreadAttributeList(None, 1, 0, ctypes.byref(size))
        attributes = ctypes.create_string_buffer(size.value)
        startup.lpAttributeList = ctypes.cast(attributes, wintypes.LPVOID)
        branch = "attribute_list_initialize"
        _checked(
            kernel32.InitializeProcThreadAttributeList(
                startup.lpAttributeList,
                1,
                0,
                ctypes.byref(size),
            ),
            "InitializeProcThreadAttributeList",
        )
        attributes_initialized = True
        branch = "attribute_list_update"
        handle_list = (wintypes.HANDLE * 3)(*child_handles)
        _checked(
            kernel32.UpdateProcThreadAttribute(
                startup.lpAttributeList,
                0,
                _PROC_THREAD_ATTRIBUTE_HANDLE_LIST,
                ctypes.byref(handle_list),
                ctypes.sizeof(handle_list),
                None,
                None,
            ),
            "UpdateProcThreadAttribute",
        )
        startup.StartupInfo.cb = ctypes.sizeof(startup)
        startup.StartupInfo.dwFlags = _STARTF_USESTDHANDLES
        startup.StartupInfo.hStdInput = child_handles[0]
        startup.StartupInfo.hStdOutput = child_handles[1]
        startup.StartupInfo.hStdError = child_handles[2]
        command_line = ctypes.create_unicode_buffer(subprocess.list2cmdline(command))
        flags = (
            _CREATE_SUSPENDED
            | _CREATE_UNICODE_ENVIRONMENT
            | _CREATE_NO_WINDOW
            | _EXTENDED_STARTUPINFO_PRESENT
        )
        if workspace_owner is not None:
            assert script_path is not None
            _check_bound_workspace(workspace_owner, workspace, script_path, result_path, environ)
        branch = "create_process"
        _checked(
            kernel32.CreateProcessW(
                str(executable),
                command_line,
                None,
                None,
                True,
                flags,
                environment,
                str(workspace),
                ctypes.byref(startup),
                ctypes.byref(process),
            ),
            "CreateProcessW",
        )
        pid = int(process.dwProcessId)
        handles.extend((process.hProcess, process.hThread))
        processes[pid] = process.hProcess
        for fd in (stdin_fd, stdout_write, stderr_write):
            os.close(fd)
            fds.remove(fd)
        for index, fd in enumerate((stdout_read, stderr_read)):
            worker = threading.Thread(
                target=_capture_pipe,
                args=(fd, max_output_bytes, output[index], truncated[index], read_errors),
                daemon=True,
            )
            worker.start()
            threads.append(worker)

        phase = "pre_assignment"
        branch = "assign_job"
        _assign_process_to_job(job, process.hProcess, pid)
        assigned = True
        in_job = wintypes.BOOL()
        branch = "job_membership"
        _checked(kernel32.IsProcessInJob(process.hProcess, job, ctypes.byref(in_job)), "IsProcessInJob")
        if not in_job.value:
            raise RuntimeError("suspended child not in owned Job Object")
        branch = "pid_list_query"
        diagnostic.pid_list_assigned_count = None
        diagnostic.pid_list_returned_count = None
        _observe_job_processes(kernel32, job, processes, handles, diagnostic)
        if cancel_event is not None and cancel_event.is_set():
            raise QueryProcessFailure("hfss_query.cancel", pid=pid, settled=False)
        if time.monotonic() >= deadline:
            raise QueryProcessFailure("hfss_query.timeout", pid=pid, settled=False)
        branch = "resume_thread"
        if kernel32.ResumeThread(process.hThread) != 1:
            raise RuntimeError("suspended child did not resume exactly once")

        phase = "poll"
        while True:
            if cancel_event is not None and cancel_event.is_set():
                raise QueryProcessFailure("hfss_query.cancel", pid=pid, settled=False)
            if time.monotonic() >= deadline:
                raise QueryProcessFailure("hfss_query.timeout", pid=pid, settled=False)
            diagnostic.observation_error_operation = None
            diagnostic.observation_error_code = None
            diagnostic.parent_wait_state = None
            diagnostic.opened_wait_state = None
            diagnostic.pid_list_assigned_count = None
            diagnostic.pid_list_returned_count = None
            diagnostic.job_total = None
            diagnostic.job_active = None
            branch = "pid_list_query"
            _observe_job_processes(kernel32, job, processes, handles, diagnostic)
            branch = "accounting_query"
            state = _accounting(kernel32, job)
            diagnostic.job_total = int(state.TotalProcesses)
            diagnostic.job_active = int(state.ActiveProcesses)
            branch = "parent_wait"
            wait = kernel32.WaitForSingleObject(process.hProcess, 0)
            diagnostic.parent_wait_state = (
                "signaled" if wait == _WAIT_OBJECT_0 else
                "pending" if wait == _WAIT_TIMEOUT else "error"
            )
            branch = "opened_wait"
            if (
                wait == _WAIT_OBJECT_0
                and state.ActiveProcesses == 0
                and _all_processes_signaled(kernel32, processes, diagnostic)
            ):
                if state.TotalProcesses != len(processes):
                    census_failed = True
                    diagnostic.fail("poll", "census_mismatch", len(processes))
                    raise QueryProcessFailure("hfss_query.settlement_failed", pid=pid, settled=False)
                settled = True
                diagnostic.sample("poll", len(processes))
                exit_code = wintypes.DWORD()
                branch = "child_exit"
                _checked(
                    kernel32.GetExitCodeProcess(process.hProcess, ctypes.byref(exit_code)),
                    "GetExitCodeProcess",
                )
                if exit_code.value == _STILL_ACTIVE:
                    raise RuntimeError("signaled child still reported active")
                outcome = QueryProcessResult(
                    pid,
                    int(exit_code.value),
                    int(state.TotalProcesses),
                    0,
                    b"",
                    b"",
                    False,
                    False,
                    b"",
                    (),
                )
                break
            if wait not in (_WAIT_OBJECT_0, _WAIT_TIMEOUT):
                diagnostic.fail("poll", "parent_wait", len(processes))
                raise RuntimeError("WaitForSingleObject failed")
            diagnostic.sample("poll", len(processes))
            time.sleep(min(_POLL_SECONDS, max(0, deadline - time.monotonic())))
    except BaseException as exc:
        failed_branch = (
            exc.failure_id.rsplit(".", 1)[-1]
            if isinstance(exc, QueryProcessFailure)
            else diagnostic.observation_error_operation or branch
        )
        native_code = getattr(exc, "winerror", None) or getattr(exc, "errno", None)
        if failed_branch in {"pid_list_query", "pid_open", "accounting_query", "opened_wait"}:
            diagnostic.observation_error_operation = failed_branch
            diagnostic.observation_error_code = native_code
        diagnostic.fail(phase, failed_branch, len(processes), native_code)
        failure = exc
    finally:
        cleanup_deadline = time.monotonic() + cleanup_timeout_s
        diagnostic.parent_wait_state = None
        diagnostic.opened_wait_state = None
        if pid is not None and not settled:
            if assigned:
                try:
                    diagnostic.pid_list_assigned_count = None
                    diagnostic.pid_list_returned_count = None
                    diagnostic.job_total = None
                    diagnostic.job_active = None
                    diagnostic.observation_error_operation = None
                    diagnostic.observation_error_code = None
                    _observe_job_processes(kernel32, job, processes, handles, diagnostic)
                    pre_termination_census = JobOperationOutcome("succeeded")
                    diagnostic.sample("job_cleanup", len(processes))
                except (OSError, RuntimeError) as exc:
                    census_failed = True
                    native_code = getattr(exc, "winerror", None) or getattr(exc, "errno", None)
                    pre_termination_census = JobOperationOutcome("failed", native_code)
                    if diagnostic.observation_error_operation is None:
                        diagnostic.observation_error_operation = "cleanup_observation"
                        diagnostic.observation_error_code = native_code
                    diagnostic.sample("job_cleanup", len(processes))
                    diagnostic.fail(
                        "job_cleanup", diagnostic.observation_error_operation or "cleanup_observation",
                        len(processes), native_code,
                    )
                if not kernel32.TerminateJobObject(job, 1):
                    job_termination = JobOperationOutcome("failed", ctypes.get_last_error() or None)
                    diagnostic.fail(
                        "job_cleanup", "terminate_job", len(processes),
                        job_termination.native_error_code,
                    )
                    failure = QueryProcessFailure("hfss_query.settlement_failed", pid=pid, settled=False)
                else:
                    job_termination = JobOperationOutcome("succeeded")
                    while time.monotonic() < cleanup_deadline:
                        try:
                            diagnostic.pid_list_assigned_count = None
                            diagnostic.pid_list_returned_count = None
                            diagnostic.job_total = None
                            diagnostic.job_active = None
                            diagnostic.opened_wait_state = None
                            diagnostic.observation_error_operation = None
                            diagnostic.observation_error_code = None
                            _observe_job_processes(kernel32, job, processes, handles, diagnostic)
                            state = _accounting(kernel32, job)
                            diagnostic.job_total = int(state.TotalProcesses)
                            diagnostic.job_active = int(state.ActiveProcesses)
                            if state.ActiveProcesses == 0 and _all_processes_signaled(
                                kernel32, processes, diagnostic
                            ):
                                settled = True
                                drain = "settled"
                                diagnostic.sample("job_cleanup", len(processes))
                                if state.TotalProcesses != len(processes):
                                    census_failed = True
                                    diagnostic.fail("job_cleanup", "census_mismatch", len(processes))
                                break
                            diagnostic.sample("job_cleanup", len(processes))
                        except (OSError, RuntimeError) as exc:
                            census_failed = True
                            drain = "observation_error"
                            if diagnostic.observation_error_operation is None:
                                diagnostic.observation_error_operation = "cleanup_observation"
                                diagnostic.observation_error_code = (
                                    getattr(exc, "winerror", None) or getattr(exc, "errno", None)
                                )
                            diagnostic.sample("job_cleanup", len(processes))
                            diagnostic.fail(
                                "job_cleanup",
                                diagnostic.observation_error_operation or "cleanup_observation",
                                len(processes), getattr(exc, "winerror", None) or getattr(exc, "errno", None),
                            )
                            break
                        time.sleep(_POLL_SECONDS)
                    else:
                        drain = "deadline"
                        diagnostic.fail("job_cleanup", "cleanup_deadline", len(processes))
            else:
                terminated = kernel32.TerminateProcess(process.hProcess, 1)
                launch_termination = JobOperationOutcome(
                    "succeeded" if terminated else "failed",
                    None if terminated else ctypes.get_last_error() or None,
                )
                if not terminated:
                    diagnostic.fail(
                        "job_cleanup", "terminate_launch_process", len(processes),
                        launch_termination.native_error_code,
                    )
                settled = (
                    kernel32.WaitForSingleObject(
                        process.hProcess, max(0, int((cleanup_deadline - time.monotonic()) * 1000))
                    )
                    == _WAIT_OBJECT_0
                )
                drain = "settled" if settled else "deadline"
                if not settled:
                    diagnostic.fail("job_cleanup", "cleanup_deadline", len(processes))
        for worker in threads:
            worker.join(max(0, cleanup_deadline - time.monotonic()))
        readers = (
            "not_started" if not threads else
            "still_alive" if any(worker.is_alive() for worker in threads) else "all_stopped"
        )
        if readers == "still_alive":
            cleanup_failed = True
            diagnostic.fail("reader_cleanup", "reader_join", len(processes))
        if census_failed:
            cleanup_failed = True
        for fd in reversed(fds):
            fd_close_attempts += 1
            try:
                os.close(fd)
            except OSError as exc:
                fd_close_failures += 1
                if fd_close_error is None:
                    fd_close_error = getattr(exc, "winerror", None) or getattr(exc, "errno", None)
                diagnostic.fail("resource_close", "fd_close", len(processes), fd_close_error)
                cleanup_failed = True
                if cleanup_cause is None:
                    cleanup_cause = exc
        if attributes_initialized:
            kernel32.DeleteProcThreadAttributeList(startup.lpAttributeList)
            attribute_list = "invoked"
        for handle in reversed(handles):
            is_job_handle = handle == job
            if not is_job_handle:
                handle_close_attempts += 1
            if not kernel32.CloseHandle(handle):
                cleanup_failed = True
                native_code = ctypes.get_last_error()
                if is_job_handle:
                    job_handle_close = JobOperationOutcome("failed", native_code or None)
                else:
                    handle_close_failures += 1
                    if handle_close_error is None:
                        handle_close_error = native_code or None
                diagnostic.fail("resource_close", "handle_close", len(processes), native_code or None)
                if cleanup_cause is None:
                    cleanup_cause = (
                        ctypes.WinError(native_code, "CloseHandle")
                        if native_code
                        else OSError("CloseHandle failed without a Win32 error code")
                    )
            elif is_job_handle:
                job_handle_close = JobOperationOutcome("succeeded")
        if cleanup_failed:
            settled = False
        elif pid is None:
            settled = True
        if not settled:
            diagnostic.fail("job_cleanup", "cleanup_observation", len(processes))
            failure = QueryProcessFailure(
                "hfss_query.settlement_failed",
                pid=pid,
                settled=False,
                owned_pids=tuple(sorted(processes)),
            )

    cleanup_diagnostic = JobCleanupDiagnostic(
        pre_termination_census,
        job_termination,
        launch_termination,
        drain,
        readers,
        JobCloseOutcome(fd_close_attempts, fd_close_failures, fd_close_error),
        job_handle_close,
        JobCloseOutcome(handle_close_attempts, handle_close_failures, handle_close_error),
        attribute_list,
    )
    if failure is not None:
        if isinstance(failure, WorkspaceBoundaryFailure) and settled:
            raise failure
        if isinstance(failure, QueryProcessFailure) and failure.failure_id != "hfss_query.settlement_failed":
            raise QueryProcessFailure(
                failure.failure_id,
                pid=pid,
                settled=settled,
                owned_pids=tuple(sorted(processes)),
                diagnostic=diagnostic.finish(failure.failure_id, cleanup_diagnostic),
            ) from failure
        if isinstance(failure, QueryProcessFailure):
            failure.diagnostic = diagnostic.finish(failure.failure_id, cleanup_diagnostic)
            if cleanup_cause is not None:
                raise failure from cleanup_cause
            raise failure
        failure_id = (
            "hfss_query.containment_start_failed"
            if pid is not None and not assigned
            else "hfss_query.launch_failed"
        )
        raise QueryProcessFailure(
            failure_id,
            pid=pid,
            settled=settled,
            owned_pids=tuple(sorted(processes)),
            diagnostic=diagnostic.finish(failure_id, cleanup_diagnostic),
        ) from (cleanup_cause if cleanup_cause is not None else failure)
    assert outcome is not None
    if read_errors:
        diagnostic.fail(
            "post_settlement", "output_read", len(processes),
            getattr(read_errors[0], "winerror", None) or getattr(read_errors[0], "errno", None),
        )
        raise QueryProcessFailure(
            "hfss_query.output_failed", pid=pid, settled=True,
            diagnostic=diagnostic.finish("hfss_query.output_failed", cleanup_diagnostic),
        ) from read_errors[0]
    if outcome.exit_code != 0:
        diagnostic.fail("post_settlement", "child_exit", len(processes))
        raise QueryProcessFailure(
            "hfss_query.process_failed",
            pid=pid,
            settled=True,
            owned_pids=tuple(sorted(processes)),
            exit_code=outcome.exit_code,
            stdout=bytes(output[0]),
            stderr=bytes(output[1]),
            diagnostic=diagnostic.finish("hfss_query.process_failed", cleanup_diagnostic),
        )
    try:
        result_bytes = read_result()
        if not 0 < len(result_bytes) <= _RESULT_MAX_BYTES:
            raise ValueError("missing or oversized query result")
    except (OSError, ValueError) as exc:
        diagnostic.fail(
            "post_settlement", "result_read", len(processes),
            getattr(exc, "winerror", None) or getattr(exc, "errno", None),
        )
        raise QueryProcessFailure(
            "hfss_query.result_unavailable",
            pid=pid,
            settled=True,
            owned_pids=tuple(sorted(processes)),
            exit_code=outcome.exit_code,
            stdout=bytes(output[0]),
            stderr=bytes(output[1]),
            diagnostic=diagnostic.finish("hfss_query.result_unavailable", cleanup_diagnostic),
        ) from exc
    return QueryProcessResult(
        outcome.pid,
        outcome.exit_code,
        outcome.total_processes,
        outcome.active_processes,
        bytes(output[0]),
        bytes(output[1]),
        truncated[0][0],
        truncated[1][0],
        result_bytes,
        tuple(sorted(processes)),
    )


def run_aedt_query_script(
    executable: Path,
    script: Path,
    *,
    workspace: Path,
    workspace_owner: OwnedPrivateDirectory,
    result_path: Path,
    timeout_s: float,
    cancel_event: threading.Event | None = None,
    environ: Mapping[str, str] | None = None,
) -> QueryProcessResult:
    """Run only an AEDT script query, never the existing save/solve/export command."""
    _check_bound_workspace(workspace_owner, workspace, script, result_path, environ)
    return _run_contained_query_command(
        aedt_command(executable, "run_script", script),
        workspace=workspace,
        result_path=result_path,
        timeout_s=timeout_s,
        cancel_event=cancel_event,
        environ=environ,
        workspace_owner=workspace_owner,
        script_path=script,
        read_result=lambda: workspace_owner.read_leaf(result_path.name, maximum=_RESULT_MAX_BYTES),
    )
