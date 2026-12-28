from __future__ import annotations

import ctypes
import os
import subprocess
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import pytest

from mcphub_em_mcp import aedt_query_process_windows as query_process

pytestmark = pytest.mark.skipif(os.name != "nt", reason="Windows Job Object contract")


_CHILD = r"""
import os
import subprocess
import sys
import time
from pathlib import Path

mode, result, pid_file, marker = sys.argv[1:5]
if mode == "grandchild":
    with (Path(result).parent / "source.aedt").open("rb"):
        Path(pid_file).write_text(str(os.getpid()), encoding="ascii")
        while not Path(marker).exists():
            time.sleep(0.01)
        time.sleep(0.3)
        Path(result).write_bytes(b'{"ok":true}')
elif mode == "grandchild_sleep":
    with (Path(result).parent / "source.aedt").open("rb"):
        Path(pid_file).write_text(str(os.getpid()), encoding="ascii")
        time.sleep(30)
elif mode in ("parent_exit", "parent_exit_sleep"):
    child_mode = "grandchild" if mode == "parent_exit" else "grandchild_sleep"
    subprocess.Popen([sys.executable, __file__, child_mode, result, pid_file, marker],
                     close_fds=True, creationflags=subprocess.CREATE_NO_WINDOW)
elif mode == "flood":
    import threading
    out = threading.Thread(target=lambda: os.write(1, b'o' * 1048576))
    err = threading.Thread(target=lambda: os.write(2, b'e' * 1048576))
    out.start()
    err.start()
    out.join()
    err.join()
    Path(result).write_bytes(b'{"ok":true}')
elif mode == "marker":
    Path(marker).write_text("executed", encoding="ascii")
    Path(result).write_bytes(b'{"ok":true}')
elif mode == "no_result":
    pass
elif mode == "empty_result":
    Path(result).write_bytes(b"")
elif mode == "fail":
    os.write(2, b"synthetic failure")
    sys.exit(7)
else:
    raise RuntimeError(mode)
"""


def _alive(pid: int) -> bool:
    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel32.OpenProcess.restype = ctypes.c_void_p
    handle = kernel32.OpenProcess(0x00100000, False, pid)
    if not handle:
        return False
    try:
        return kernel32.WaitForSingleObject(ctypes.c_void_p(handle), 0) == 0x102
    finally:
        kernel32.CloseHandle(ctypes.c_void_p(handle))


def _handle_count() -> int:
    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel32.GetCurrentProcess.restype = ctypes.c_void_p
    kernel32.GetProcessHandleCount.argtypes = [ctypes.c_void_p, ctypes.POINTER(ctypes.c_ulong)]
    count = ctypes.c_ulong()
    assert kernel32.GetProcessHandleCount(kernel32.GetCurrentProcess(), ctypes.byref(count))
    return count.value


def _case(tmp_path: Path, mode: str, **kwargs):
    script = tmp_path / "synthetic_child.py"
    script.write_text(_CHILD, encoding="utf-8")
    source_copy = tmp_path / "source.aedt"
    source_copy.write_bytes(b"synthetic copy")
    result = tmp_path / "result.json"
    pid_file = tmp_path / "grandchild.pid"
    marker = tmp_path / "executed.marker"
    command = [sys.executable, str(script), mode, str(result), str(pid_file), str(marker)]
    return (
        lambda: query_process._run_contained_query_command(
            command, workspace=tmp_path, result_path=result, read_result=result.read_bytes, **kwargs
        ),
        source_copy,
        pid_file,
        marker,
    )


def test_parent_exits_first_waits_for_grandchild_and_copy_can_be_removed(tmp_path: Path) -> None:
    run, copy, pid_file, marker = _case(tmp_path, "parent_exit", timeout_s=5)
    started = time.monotonic()
    with ThreadPoolExecutor(max_workers=1) as executor:
        future = executor.submit(run)
        try:
            deadline = time.monotonic() + 3
            while not pid_file.is_file() and time.monotonic() < deadline:
                time.sleep(0.01)
            assert pid_file.is_file(), "grandchild did not acquire the source copy"
            with pytest.raises(PermissionError):
                copy.unlink()
        finally:
            marker.write_text("release", encoding="ascii")
        result = future.result(timeout=5)
    assert time.monotonic() - started >= 0.25
    assert result.exit_code == 0
    assert result.result_bytes == b'{"ok":true}'
    assert result.total_processes >= 2
    assert result.active_processes == 0
    grandchild_pid = int(pid_file.read_text(encoding="ascii"))
    assert grandchild_pid in result.owned_pids
    assert not _alive(grandchild_pid)
    copy.unlink()
    assert not copy.exists()



def test_live_descendant_handle_must_signal_before_settlement(tmp_path: Path) -> None:
    """Retain one observed-live process handle through the owner's completion."""
    run, copy, pid_file, marker = _case(tmp_path, "parent_exit", timeout_s=10)
    kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel32.OpenProcess.argtypes = (ctypes.c_ulong, ctypes.c_int, ctypes.c_ulong)
    kernel32.OpenProcess.restype = ctypes.c_void_p
    kernel32.WaitForSingleObject.argtypes = (ctypes.c_void_p, ctypes.c_ulong)
    kernel32.WaitForSingleObject.restype = ctypes.c_ulong
    kernel32.CloseHandle.argtypes = (ctypes.c_void_p,)
    kernel32.CloseHandle.restype = ctypes.c_int
    wait_object_0, wait_timeout = 0, 0x102
    handle = None
    with ThreadPoolExecutor(max_workers=1) as executor:
        future = executor.submit(run)
        try:
            deadline = time.monotonic() + 5
            pid_text = ""
            while time.monotonic() < deadline:
                if pid_file.is_file():
                    pid_text = pid_file.read_text(encoding="ascii")
                    if pid_text.isdecimal():
                        break
                time.sleep(0.01)
            assert pid_text.isdecimal(), "owned descendant did not report its identity"
            handle = kernel32.OpenProcess(0x00100000, False, int(pid_text))
            if not handle:
                raise ctypes.WinError(ctypes.get_last_error())

            def assert_exited(status: int) -> None:
                assert status == wait_object_0, f"process not observed exited: {status:#x}"

            live_status = kernel32.WaitForSingleObject(handle, 0)
            assert live_status == wait_timeout, f"descendant was not observed live: {live_status:#x}"
            # Known-bad control: the settlement oracle must reject a live process.
            with pytest.raises(AssertionError, match="not observed exited"):
                assert_exited(live_status)
            assert not future.done(), "owner reported settlement while descendant was live"
            marker.write_text("release", encoding="ascii")
            result = future.result(timeout=10)
            assert result.active_processes == 0
            assert int(pid_text) in result.owned_pids
            assert_exited(kernel32.WaitForSingleObject(handle, 0))
        finally:
            marker.write_text("release", encoding="ascii")
            try:
                future.result(timeout=10)
            finally:
                if handle:
                    assert kernel32.CloseHandle(handle)
    copy.unlink()


def test_both_output_pipes_are_drained_after_capture_limit(tmp_path: Path) -> None:
    run, copy, _, _ = _case(tmp_path, "flood", timeout_s=5, max_output_bytes=4096)
    result = run()
    assert result.result_bytes == b'{"ok":true}'
    assert result.stdout == b"o" * 4096
    assert result.stderr == b"e" * 4096
    assert result.stdout_truncated and result.stderr_truncated
    assert result.active_processes == 0
    copy.unlink()


@pytest.mark.parametrize("trigger", ["timeout", "cancel"])
def test_terminal_abort_settles_grandchild_before_copy_cleanup(tmp_path: Path, trigger: str) -> None:
    cancel = threading.Event()
    timer = None
    if trigger == "cancel":
        timer = threading.Timer(0.5, cancel.set)
        timer.start()
    run, copy, pid_file, _ = _case(
        tmp_path,
        "parent_exit_sleep",
        timeout_s=0.7 if trigger == "timeout" else 5,
        cancel_event=cancel,
    )
    try:
        with pytest.raises(query_process.QueryProcessFailure) as failure:
            run()
    finally:
        if timer is not None:
            timer.cancel()
    assert failure.value.failure_id == f"hfss_query.{trigger}"
    assert failure.value.settled
    assert failure.value.diagnostic.first_failure.branch == trigger
    assert failure.value.diagnostic.cleanup.job_termination.status == "succeeded"
    assert failure.value.diagnostic.cleanup.drain == "settled"
    assert pid_file.is_file()
    grandchild_pid = int(pid_file.read_text(encoding="ascii"))
    assert grandchild_pid in failure.value.owned_pids
    assert not _alive(grandchild_pid)
    copy.unlink()


def test_precancelled_query_does_not_start_child(tmp_path: Path) -> None:
    cancel = threading.Event()
    cancel.set()
    run, copy, _, marker = _case(tmp_path, "marker", timeout_s=5, cancel_event=cancel)
    with pytest.raises(query_process.QueryProcessFailure) as failure:
        run()
    assert failure.value.failure_id == "hfss_query.cancel"
    assert failure.value.pid is None
    assert failure.value.settled
    assert failure.value.diagnostic.first_failure.branch == "cancel"
    assert failure.value.diagnostic.first_failure_sample is None
    assert not marker.exists()
    copy.unlink()


def test_preassignment_failure_terminates_only_the_suspended_pid(tmp_path: Path, monkeypatch) -> None:
    run, copy, _, marker = _case(tmp_path, "marker", timeout_s=5)
    assigned_pid: list[int] = []

    def reject_assignment(job: int, process: int, pid: int) -> None:
        assigned_pid.append(pid)
        raise OSError("synthetic assignment failure")

    monkeypatch.setattr(query_process, "_assign_process_to_job", reject_assignment)
    with pytest.raises(query_process.QueryProcessFailure) as failure:
        run()
    assert failure.value.failure_id == "hfss_query.containment_start_failed"
    assert failure.value.settled
    assert failure.value.diagnostic.first_failure.branch == "assign_job"
    assert failure.value.diagnostic.cleanup.launch_termination.status == "succeeded"
    assert assigned_pid == [failure.value.pid]
    assert not _alive(assigned_pid[0])
    assert not marker.exists()
    copy.unlink()


def test_unobserved_job_descendant_never_authorizes_copy_cleanup(tmp_path: Path, monkeypatch) -> None:
    run, copy, pid_file, marker = _case(tmp_path, "parent_exit", timeout_s=5)
    marker.write_text("release", encoding="ascii")
    monkeypatch.setattr(query_process, "_observe_job_processes", lambda *_: None)
    with pytest.raises(query_process.QueryProcessFailure) as failure:
        run()
    assert pid_file.is_file()
    assert failure.value.failure_id == "hfss_query.settlement_failed"
    assert not failure.value.settled
    assert failure.value.owned_pids == (failure.value.pid,)
    assert not _alive(int(pid_file.read_text(encoding="ascii")))
    copy.unlink()  # test-owned synthetic fixture only; production caller quarantines on this result


def test_census_mismatch_keeps_first_branch_and_independent_cleanup_receipt(
    tmp_path: Path, monkeypatch
) -> None:
    """A lifetime-Total mismatch cannot be accepted after Active reaches zero."""
    run, copy, _, marker = _case(tmp_path, "marker", timeout_s=5)
    real_accounting = query_process._accounting
    injected = False

    def inject_lifetime_total(kernel32, job):
        nonlocal injected
        state = real_accounting(kernel32, job)
        if state.ActiveProcesses == 0:
            state.TotalProcesses += 1
            injected = True
        return state

    monkeypatch.setattr(query_process, "_accounting", inject_lifetime_total)
    with pytest.raises(query_process.QueryProcessFailure) as failure:
        run()
    assert injected
    assert marker.is_file()
    assert failure.value.failure_id == "hfss_query.settlement_failed"
    assert not failure.value.settled
    diagnostic = failure.value.diagnostic
    assert diagnostic is not None
    assert (diagnostic.first_failure.phase, diagnostic.first_failure.branch) == (
        "poll",
        "census_mismatch",
    )
    assert diagnostic.final_failure_id == "hfss_query.settlement_failed"
    sample = diagnostic.first_failure_sample
    assert sample is not None
    assert sample.job_active == 0
    assert sample.job_total == sample.opened_unique_count + 1
    assert sample.pid_list_assigned_count == sample.pid_list_returned_count == 0
    assert sample.open_invalid_parameter_skip_attempts == 0
    assert sample.parent_wait_state == "signaled"
    assert sample.opened_wait_state == "all_signaled"
    assert diagnostic.last_sample is not None
    assert diagnostic.last_sample.phase == "job_cleanup"
    assert diagnostic.last_sample.parent_wait_state is None
    assert diagnostic.cleanup.job_termination.status == "succeeded"
    assert diagnostic.cleanup.drain == "settled"
    assert diagnostic.cleanup.readers == "all_stopped"
    assert diagnostic.cleanup.descriptor_closes.failed_count == 0
    assert diagnostic.cleanup.job_handle_close.status == "succeeded"
    assert diagnostic.cleanup.other_handle_closes.failed_count == 0
    assert str(tmp_path) not in repr(diagnostic)
    assert b'{"ok":true}' not in repr(diagnostic).encode()
    copy.unlink()  # synthetic fixture only; production caller retains an unsettled workspace


def test_failed_pid_acquisition_does_not_inherit_previous_poll_accounting(
    tmp_path: Path, monkeypatch
) -> None:
    run, copy, pid_file, _ = _case(tmp_path, "parent_exit_sleep", timeout_s=5)
    real_job_pids = query_process._job_pids
    calls = 0

    def fail_third_pid_list(kernel32, job, diagnostic=None):
        nonlocal calls
        calls += 1
        if calls == 3:
            raise ctypes.WinError(87, "synthetic PID-list failure")
        return real_job_pids(kernel32, job, diagnostic)

    monkeypatch.setattr(query_process, "_job_pids", fail_third_pid_list)
    with pytest.raises(query_process.QueryProcessFailure) as failure:
        run()
    assert calls >= 3
    assert failure.value.failure_id == "hfss_query.launch_failed"
    assert failure.value.settled
    diagnostic = failure.value.diagnostic
    assert diagnostic.first_failure.phase == "poll"
    assert diagnostic.first_failure.branch == "pid_list_query"
    assert diagnostic.first_failure.native_error_code == 87
    sample = diagnostic.first_failure_sample
    assert sample is not None
    assert sample.phase == "poll"
    assert sample.job_total is None and sample.job_active is None
    assert sample.pid_list_assigned_count is None
    assert sample.pid_list_returned_count is None
    assert sample.observation_error_operation == "pid_list_query"
    assert sample.observation_error_code == 87
    if pid_file.is_file():
        assert not _alive(int(pid_file.read_text(encoding="ascii")))
    assert all(not _alive(pid) for pid in failure.value.owned_pids)
    copy.unlink()


def test_failed_pretermination_census_remains_visible_after_settled_drain(
    tmp_path: Path, monkeypatch
) -> None:
    run, copy, pid_file, _ = _case(tmp_path, "parent_exit_sleep", timeout_s=0.7)
    real_observe = query_process._observe_job_processes
    real_sample = query_process._JobDiagnosticState.sample
    injected = False
    failed_cleanup_samples = []

    def fail_first_cleanup_census(kernel32, job, processes, handles, diagnostic=None):
        nonlocal injected
        if diagnostic is not None and diagnostic.first_failure is not None and not injected:
            assert diagnostic.first_failure.branch == "timeout"
            injected = True
            raise ctypes.WinError(87, "synthetic cleanup PID-list failure")
        return real_observe(kernel32, job, processes, handles, diagnostic)

    def capture_failed_cleanup_sample(self, phase, opened_count):
        real_sample(self, phase, opened_count)
        if phase == "job_cleanup" and self.observation_error_code == 87:
            failed_cleanup_samples.append(self.last_sample)

    monkeypatch.setattr(query_process, "_observe_job_processes", fail_first_cleanup_census)
    monkeypatch.setattr(query_process._JobDiagnosticState, "sample", capture_failed_cleanup_sample)
    with pytest.raises(query_process.QueryProcessFailure) as failure:
        run()
    assert injected
    assert failure.value.failure_id == "hfss_query.settlement_failed"
    assert not failure.value.settled
    diagnostic = failure.value.diagnostic
    assert diagnostic.first_failure.branch == "timeout"
    assert diagnostic.cleanup.pre_termination_census.status == "failed"
    assert diagnostic.cleanup.pre_termination_census.native_error_code == 87
    assert diagnostic.cleanup.job_termination.status == "succeeded"
    assert diagnostic.cleanup.drain == "settled"
    assert diagnostic.cleanup.readers == "all_stopped"
    assert diagnostic.cleanup.descriptor_closes.failed_count == 0
    assert diagnostic.cleanup.job_handle_close.status == "succeeded"
    assert diagnostic.cleanup.other_handle_closes.failed_count == 0
    assert len(failed_cleanup_samples) == 1
    assert failed_cleanup_samples[0].job_total is None
    assert failed_cleanup_samples[0].job_active is None
    assert diagnostic.last_sample is not failed_cleanup_samples[0]
    if pid_file.is_file():
        assert not _alive(int(pid_file.read_text(encoding="ascii")))
    assert all(not _alive(pid) for pid in failure.value.owned_pids)
    copy.unlink()


def test_failed_cleanup_drain_acquisition_has_own_last_sample(
    tmp_path: Path, monkeypatch
) -> None:
    run, copy, pid_file, _ = _case(tmp_path, "parent_exit_sleep", timeout_s=0.7)
    real_observe = query_process._observe_job_processes
    cleanup_calls = 0

    def fail_first_drain_pid_list(kernel32, job, processes, handles, diagnostic=None):
        nonlocal cleanup_calls
        if diagnostic is not None and diagnostic.first_failure is not None:
            assert diagnostic.first_failure.branch == "timeout"
            cleanup_calls += 1
            if cleanup_calls == 2:
                diagnostic.observation_error_operation = "pid_list_query"
                diagnostic.observation_error_code = 87
                raise ctypes.WinError(87, "synthetic drain PID-list failure")
        return real_observe(kernel32, job, processes, handles, diagnostic)

    monkeypatch.setattr(query_process, "_observe_job_processes", fail_first_drain_pid_list)
    with pytest.raises(query_process.QueryProcessFailure) as failure:
        run()
    try:
        assert cleanup_calls == 2
        assert failure.value.failure_id == "hfss_query.settlement_failed"
        assert not failure.value.settled
        diagnostic = failure.value.diagnostic
        assert diagnostic.first_failure.branch == "timeout"
        assert diagnostic.cleanup.pre_termination_census.status == "succeeded"
        assert diagnostic.cleanup.job_termination.status == "succeeded"
        assert diagnostic.cleanup.drain == "observation_error"
        sample = diagnostic.last_sample
        assert sample is not None and sample.phase == "job_cleanup"
        assert sample.job_total is None and sample.job_active is None
        assert sample.pid_list_assigned_count is None
        assert sample.pid_list_returned_count is None
        assert sample.observation_error_operation == "pid_list_query"
        assert sample.observation_error_code == 87
    finally:
        deadline = time.monotonic() + 5
        while any(_alive(pid) for pid in failure.value.owned_pids) and time.monotonic() < deadline:
            time.sleep(0.01)
        assert all(not _alive(pid) for pid in failure.value.owned_pids)
        if pid_file.is_file():
            assert not _alive(int(pid_file.read_text(encoding="ascii")))
        copy.unlink()


def test_unrelated_process_is_not_killed_by_query_timeout(tmp_path: Path) -> None:
    foreign = subprocess.Popen(
        [sys.executable, "-c", "import time; time.sleep(15)"],
        stdin=subprocess.DEVNULL,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        creationflags=subprocess.CREATE_NO_WINDOW,
    )
    try:
        run, _, _, _ = _case(tmp_path, "parent_exit_sleep", timeout_s=0.7)
        with pytest.raises(query_process.QueryProcessFailure) as failure:
            run()
        assert failure.value.failure_id == "hfss_query.timeout"
        assert failure.value.settled
        assert foreign.pid not in failure.value.owned_pids
        assert foreign.poll() is None
    finally:
        foreign.terminate()
        foreign.wait(timeout=5)


def test_result_missing_fails_after_tree_settlement(tmp_path: Path) -> None:
    run, copy, _, _ = _case(tmp_path, "no_result", timeout_s=5)
    with pytest.raises(query_process.QueryProcessFailure) as failure:
        run()
    assert failure.value.failure_id == "hfss_query.result_unavailable"
    assert failure.value.settled
    copy.unlink()


def test_empty_result_is_not_success(tmp_path: Path) -> None:
    run, copy, _, _ = _case(tmp_path, "empty_result", timeout_s=5)
    with pytest.raises(query_process.QueryProcessFailure) as failure:
        run()
    assert failure.value.failure_id == "hfss_query.result_unavailable"
    assert failure.value.settled
    copy.unlink()


def test_process_failure_carries_bounded_stderr_and_exit_code(tmp_path: Path) -> None:
    run, copy, _, _ = _case(tmp_path, "fail", timeout_s=5)
    with pytest.raises(query_process.QueryProcessFailure) as failure:
        run()
    assert failure.value.failure_id == "hfss_query.process_failed"
    assert failure.value.settled
    assert failure.value.exit_code == 7
    assert failure.value.stderr == b"synthetic failure"
    copy.unlink()


def test_pipe_setup_failure_closes_created_handles(tmp_path: Path, monkeypatch) -> None:
    run, copy, _, _ = _case(tmp_path, "marker", timeout_s=5)
    before = _handle_count()
    real_pipe = os.pipe
    calls = 0

    def fail_second_pipe():
        nonlocal calls
        calls += 1
        if calls == 2:
            raise OSError("synthetic pipe setup failure")
        return real_pipe()

    monkeypatch.setattr(query_process.os, "pipe", fail_second_pipe)
    try:
        with pytest.raises(query_process.QueryProcessFailure) as failure:
            run()
    finally:
        monkeypatch.undo()
    assert failure.value.failure_id == "hfss_query.launch_failed"
    assert failure.value.pid is None
    assert failure.value.settled
    assert _handle_count() <= before + 2
    copy.unlink()


def test_job_and_pipe_handles_close_on_success(tmp_path: Path) -> None:
    before = _handle_count()
    for index in range(3):
        case_root = tmp_path / str(index)
        case_root.mkdir()
        run, copy, _, _ = _case(case_root, "marker", timeout_s=5)
        assert run().active_processes == 0
        copy.unlink()
    assert _handle_count() <= before + 2


def test_postclose_native_error_keeps_win32_cause_without_publishing(tmp_path: Path, monkeypatch) -> None:
    run, copy, _, marker = _case(tmp_path, "marker", timeout_s=5)
    real_kernel32 = query_process._kernel32()

    class CloseFailureOnce:
        def __init__(self):
            self.failed = False

        def __getattr__(self, name):
            return getattr(real_kernel32, name)

        def CloseHandle(self, handle):
            closed = real_kernel32.CloseHandle(handle)
            if not self.failed:
                assert closed
                self.failed = True
                ctypes.set_last_error(6)
                return 0
            return closed

    kernel = CloseFailureOnce()
    monkeypatch.setattr(query_process, "_kernel32", lambda: kernel)
    with pytest.raises(query_process.QueryProcessFailure) as failure:
        run()
    assert kernel.failed
    assert failure.value.failure_id == "hfss_query.settlement_failed"
    assert not failure.value.settled
    assert isinstance(failure.value.__cause__, OSError)
    assert failure.value.__cause__.winerror == 6
    assert failure.value.diagnostic.first_failure.branch == "handle_close"
    assert failure.value.diagnostic.cleanup.other_handle_closes.failed_count == 1
    assert failure.value.diagnostic.cleanup.job_handle_close.status == "succeeded"
    assert marker.is_file()
    assert not _alive(failure.value.pid)
    copy.unlink()  # the synthetic fixture is test-owned; production quarantines unsettled copies


def test_public_query_entry_uses_existing_script_command_shape(tmp_path: Path, monkeypatch) -> None:
    executable = tmp_path / "ansysedt.exe"
    executable.write_bytes(b"synthetic executable never launched")
    script = tmp_path / "query.py"
    script.write_text("# synthetic", encoding="utf-8")
    request_path = tmp_path / "request.json"
    request_path.write_text("{}", encoding="utf-8")
    result_path = tmp_path / "result.json"
    observed: list[list[str]] = []

    def record_command(command, *, read_result, **kwargs):
        observed.append(list(command))
        assert read_result() == b"owned-result"
        return "intercepted"

    monkeypatch.setattr(query_process, "_run_contained_query_command", record_command)

    class Owner:
        path = tmp_path

        def revalidate(self):
            return None

        def read_leaf(self, name, *, maximum):
            assert name == "result.json" and maximum > 0
            return b"owned-result"

    assert (
        query_process.run_aedt_query_script(
            executable,
            script,
            workspace=tmp_path,
            workspace_owner=Owner(),
            result_path=result_path,
            timeout_s=5,
            environ={"MCPHUB_HFSS_CONFIG": str(request_path), "MCPHUB_HFSS_RESULT": str(result_path)},
        )
        == "intercepted"
    )
    assert observed == [
        [
            str(executable),
            "-features=beta",
            "-ng",
            "-RunScriptAndExit",
            str(script),
        ]
    ]


def test_public_query_rejects_alias_spelling_before_process_setup(tmp_path: Path, monkeypatch) -> None:
    """Catches Path.resolve accepting a non-immediate lexical script alias."""
    executable = tmp_path / "ansysedt.exe"
    executable.write_bytes(b"synthetic executable never launched")
    script = tmp_path / "query.py"
    script.write_text("# synthetic", encoding="utf-8")
    (tmp_path / "sub").mkdir()

    class Owner:
        path = tmp_path

        def revalidate(self):
            return None

    monkeypatch.setattr(
        query_process,
        "_run_contained_query_command",
        lambda *_a, **_k: pytest.fail("process setup reached"),
    )
    with pytest.raises(ValueError, match="private workspace"):
        query_process.run_aedt_query_script(
            executable,
            tmp_path / "sub" / ".." / "query.py",
            workspace=tmp_path,
            workspace_owner=Owner(),
            result_path=tmp_path / "result.json",
            timeout_s=5,
        )
