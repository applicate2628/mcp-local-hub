from __future__ import annotations

import json
import shutil
import threading
from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
from pathlib import Path
from types import SimpleNamespace

import pytest

from mcphub_em_mcp import aedt_batch, cst, hfss
from mcphub_em_mcp.jobs import JobContext, JobManager, JobRecord


@pytest.mark.parametrize("outcome", ["cancel", "timeout", "independent", "unconfirmed"])
def test_hfss_batch_exit_distinguishes_confirmed_stop_from_late_cancel(tmp_path, monkeypatch, outcome):
    sleeping = threading.Event()
    wake = threading.Event()

    def sleep(_duration):
        sleeping.set()
        assert wake.wait(10)

    class Process:
        pid = 731
        returncode = None

        def poll(self):
            return self.returncode

        def kill(self):
            assert self.returncode is None
            self.returncode = 1

        def wait(self, *, timeout):
            assert self.returncode is not None
            return self.returncode

    process = Process()
    stops = []

    def stop(args, **_kwargs):
        assert args[args.index("/PID") + 1] == str(process.pid)
        assert process.returncode is None
        stops.append(args)
        if outcome == "unconfirmed":
            return SimpleNamespace(returncode=5)
        process.returncode = 1
        return SimpleNamespace(returncode=0)

    windows = tmp_path / "Windows"
    (windows / "System32").mkdir(parents=True)
    (windows / "System32" / "taskkill.exe").touch()
    monkeypatch.setenv("SYSTEMROOT", str(windows))
    monkeypatch.setattr(aedt_batch, "time", SimpleNamespace(sleep=sleep))
    monkeypatch.setattr(aedt_batch.subprocess, "Popen", lambda *args, **kwargs: process)
    monkeypatch.setattr(aedt_batch.subprocess, "run", stop)
    manager = JobManager("hfss")
    project = tmp_path / "model.aedt"

    def runner(ctx):
        hfss._run_batch_solve(ctx, Path("test-aedt"), project, 0, 1)
        raise AssertionError("process did not succeed")

    job = manager.start(project_path=project, output_root=tmp_path, settings={}, timeout_s=60, runner=runner)
    job_id = job["job_id"]
    try:
        assert sleeping.wait(10)
        if outcome == "independent":
            process.returncode = 7
        if outcome == "timeout":
            manager._expire(manager._record(job_id))
        else:
            manager.cancel(job_id)
    finally:
        wake.set()
        manager._executor.shutdown()
    result = manager.snapshot(job_id, include_result=True)
    expected = {
        "cancel": ("cancelled", "cancelled"),
        "timeout": ("timed_out", "timeout"),
        "independent": ("failed", "solver_error"),
        "unconfirmed": ("failed", "solver_error"),
    }
    assert (result["state"], result["error"]["code"]) == expected[outcome]
    assert result["result"] is None
    if outcome == "independent":
        assert "exited with code 7" in result["error"]["message"]
        assert stops == []
    else:
        assert len(stops) == 1
    if outcome == "unconfirmed":
        assert result["error"]["cleanup_errors"] == [{
            "operation": "stop AEDT process tree",
            "message": "AEDT process tree stop exited with code 5",
            "exception": "RuntimeError",
        }]


def _cst_backend(monkeypatch, *, close_project=lambda: None, close_environment=lambda: None,
                 run_solver=lambda: None, before_open=lambda _: None):
    monkeypatch.setattr(cst, "_cst_module", lambda _: None)
    monkeypatch.setattr(cst, "_settings_history", lambda _: "fixture")
    env = SimpleNamespace(close=close_environment, version=lambda: "This is CST Design Environment fixture")
    model = SimpleNamespace(add_to_history=lambda *_: None, run_solver=run_solver)

    def open_project(_interface, project_path):
        before_open(project_path)
        return SimpleNamespace(model3d=model, save=lambda **_: None, close=close_project), env

    monkeypatch.setattr(cst, "_open_owned_project", open_project)


@pytest.mark.parametrize("solver", ["cst", "hfss"])
def test_input_digest_is_of_staged_main_file_before_solver_mutates_it(tmp_path, monkeypatch, solver):
    before, replacement, solved = b"input A", b"replacement B", b"solver bytes"
    source = tmp_path / ("model.cst" if solver == "cst" else "model.aedt")
    source.write_bytes(before)
    output = tmp_path / "job"
    output.mkdir()
    ctx = JobContext(JobRecord("job", solver, source, output, {}, 60))

    def replace_after_copy(input_file, project_copy):
        assert Path(input_file) == source
        project_copy.write_bytes(source.read_bytes())
        temp = source.with_suffix(".new")
        temp.write_bytes(replacement)
        temp.replace(source)
        return project_copy

    def mutate_when_solver_opens(project_copy):
        assert project_copy.read_bytes() == before
        project_copy.write_bytes(solved)

    if solver == "cst":
        monkeypatch.setattr(cst, "_copy_cst_bundle", lambda src, out: replace_after_copy(src, out / src.name))
        _cst_backend(monkeypatch, before_open=mutate_when_solver_opens)
        runner = cst._runner(source, {}, 0, 1)
    else:
        monkeypatch.setattr(hfss, "require_windows", lambda: None)
        monkeypatch.setattr(hfss, "find_ansysedt", lambda: Path("test-aedt"))
        monkeypatch.setattr(shutil, "copy2", replace_after_copy)
        monkeypatch.setattr(hfss, "_run_batch_save", lambda _ctx, _exe, path: mutate_when_solver_opens(path))
        monkeypatch.setattr(hfss, "_run_batch_solve", lambda *_: None)
        monkeypatch.setattr(hfss, "_run_script", lambda *_, **_kw: {"version": "fixture"})
        runner = hfss._runner(source, None, "Setup1", "Sweep1", {}, 0, 1)

    runner(ctx)
    manifest = json.loads((output / "manifest.json").read_bytes())
    assert manifest["input"]["sha256"] == sha256(before).hexdigest()
    assert manifest["project"]["sha256"] == sha256(solved).hexdigest()
    assert source.read_bytes() == replacement


@pytest.mark.parametrize("independent_error", [False, True])
def test_cst_retains_cleanup_failure_alongside_original_outcome(tmp_path, monkeypatch, independent_error):
    cleanup = []

    def close_project():
        cleanup.append("project")
        raise OSError("project close failed")

    def close_environment():
        cleanup.append("environment")
        raise OSError("environment close failed")

    def solve():
        if independent_error:
            raise RuntimeError("independent solver failure")

    _cst_backend(
        monkeypatch, close_project=close_project, close_environment=close_environment, run_solver=solve
    )
    project = tmp_path / "model.cst"
    project.write_bytes(b"input")
    manager = JobManager("cst")
    job = manager.start(
        project_path=project, output_root=tmp_path, settings={}, timeout_s=60,
        runner=cst._runner(project, {}, 0, 1),
    )
    manager._executor.shutdown()
    result = manager.snapshot(job["job_id"], include_result=True)
    assert cleanup == ["project", "environment"]
    assert result["state"] == "failed"
    assert result["result"] is None
    error = result["error"]
    if independent_error:
        assert error["message"] == "independent solver failure"
    assert [item["message"] for item in error["cleanup_errors"]] == [
        "project close failed", "environment close failed",
    ]


@pytest.mark.parametrize("recovered", [True, False])
def test_aedt_retries_handle_cleanup_when_both_stop_and_wait_fail(tmp_path, monkeypatch, recovered):
    calls = []
    launches = []
    pending = set()
    monkeypatch.setattr(aedt_batch, "_pending_processes", pending)

    class Process:
        pid = 731
        returncode = None

        def poll(self):
            return self.returncode

        def kill(self):
            calls.append("kill")
            if calls.count("kill") == 1 or not recovered:
                raise OSError("handle stop failed")
            self.returncode = 1

        def wait(self, *, timeout):
            calls.append("wait")
            if self.returncode is None:
                raise aedt_batch.subprocess.TimeoutExpired("test-aedt", timeout)
            return self.returncode

    process = Process()
    windows = tmp_path / "Windows"
    (windows / "System32").mkdir(parents=True)
    (windows / "System32" / "taskkill.exe").touch()
    monkeypatch.setenv("SYSTEMROOT", str(windows))
    monkeypatch.setattr(aedt_batch.subprocess, "run", lambda *_, **_kw: SimpleNamespace(returncode=5))
    def launch(*_, **_kw):
        launches.append(process)
        return process

    monkeypatch.setattr(aedt_batch.subprocess, "Popen", launch)
    ctx = JobContext(JobRecord("job", "hfss", tmp_path / "model.aedt", tmp_path, {}, 60))
    monkeypatch.setattr(aedt_batch, "time", SimpleNamespace(sleep=lambda _: ctx.record.cancel_event.set()))

    with pytest.raises(RuntimeError, match="exit could not be confirmed"):
        aedt_batch.run_aedt_process(ctx, ["test-aedt"], stage="solving", output_log=tmp_path / "output.log")

    assert calls == ["kill", "wait", "kill", "wait"]
    assert [item["operation"] for item in ctx.cleanup_errors][:3] == [
        "stop AEDT process tree",
        "stop AEDT process",
        "wait for AEDT process exit",
    ]
    if recovered:
        assert process.poll() == 1
        assert not pending
        assert len(ctx.cleanup_errors) == 3
    else:
        assert pending == {process}
        assert process.poll() is None
        assert len(ctx.cleanup_errors) == 5
        next_ctx = JobContext(JobRecord("next", "hfss", tmp_path / "model.aedt", tmp_path, {}, 60))
        with pytest.raises(RuntimeError, match="earlier owned process still has unconfirmed exit"):
            aedt_batch.run_aedt_process(
                next_ctx, ["test-aedt"], stage="solving", output_log=tmp_path / "next.log"
            )
        assert launches == [process]
        assert not (tmp_path / "next.log").exists()
        process.returncode = 1
        assert aedt_batch.run_aedt_process(
            next_ctx, ["test-aedt"], stage="solving", output_log=tmp_path / "next.log"
        ) == 1
        assert launches == [process, process]
        assert not pending


def test_cst_close_does_not_relabel_ambiguous_sdk_error(tmp_path, monkeypatch):
    running = threading.Event()
    closed = threading.Event()
    closes = []

    def solve():
        running.set()
        assert closed.wait(10)
        raise RuntimeError("generic CST solver error")

    def close_environment():
        closes.append("environment")
        closed.set()

    _cst_backend(monkeypatch, close_environment=close_environment, run_solver=solve)
    project = tmp_path / "model.cst"
    project.write_bytes(b"input")
    manager = JobManager("cst")
    job = manager.start(
        project_path=project, output_root=tmp_path, settings={}, timeout_s=60,
        runner=cst._runner(project, {}, 0, 1),
    )
    try:
        assert running.wait(10)
        manager.cancel(job["job_id"])
    finally:
        closed.set()
        manager._executor.shutdown()
    result = manager.snapshot(job["job_id"], include_result=True)
    assert closes == ["environment"]
    assert result["state"] == "failed"
    assert result["error"]["code"] == "solver_error"
    assert result["error"]["message"] == "generic CST solver error"


def test_aedt_launch_and_pending_registration_share_one_lock(tmp_path, monkeypatch):
    polling = threading.Event()
    fail_initial = threading.Event()
    first_done = threading.Event()
    pending = set()
    launches_with_pending = []
    first_ctx = JobContext(JobRecord("first", "hfss", tmp_path / "model.aedt", tmp_path, {}, 60))
    next_ctx = JobContext(JobRecord("next", "hfss", tmp_path / "model.aedt", tmp_path, {}, 60))

    class FirstProcess:
        returncode = None

        def poll(self):
            return self.returncode

        def kill(self):
            raise OSError("fixture stop was denied")

        def wait(self, *, timeout):
            raise aedt_batch.subprocess.TimeoutExpired("fixture", timeout)

    first_process = FirstProcess()
    next_process = SimpleNamespace(returncode=0, poll=lambda: 0, wait=lambda **_: 0)
    next_thread = None
    lock = threading.Lock()

    class InterleavingLock:
        def __enter__(self):
            lock.acquire()

        def __exit__(self, *_):
            lock.release()
            if threading.current_thread() is next_thread and not fail_initial.is_set():
                fail_initial.set()
                assert first_done.wait(10)

    def poll_delay(_):
        polling.set()
        assert fail_initial.wait(10)
        first_ctx.record.cancel_event.set()

    def launch(command, **_):
        if command[0] == "first":
            return first_process
        launches_with_pending.append(bool(pending))
        return next_process

    def run_first():
        try:
            aedt_batch.run_aedt_process(
                first_ctx, ["first"], stage="solving", output_log=tmp_path / "first.log"
            )
        finally:
            first_done.set()

    def run_next():
        nonlocal next_thread
        next_thread = threading.current_thread()
        return aedt_batch.run_aedt_process(
            next_ctx, ["next"], stage="solving", output_log=tmp_path / "next.log"
        )

    monkeypatch.setenv("SYSTEMROOT", str(tmp_path))
    monkeypatch.setattr(aedt_batch, "_pending_processes", pending)
    monkeypatch.setattr(aedt_batch, "_pending_processes_lock", InterleavingLock())
    monkeypatch.setattr(aedt_batch, "time", SimpleNamespace(sleep=poll_delay))
    monkeypatch.setattr(aedt_batch.subprocess, "Popen", launch)
    with ThreadPoolExecutor(max_workers=2) as executor:
        first = executor.submit(run_first)
        try:
            assert polling.wait(10)
            assert executor.submit(run_next).result(timeout=10) == 0
        finally:
            fail_initial.set()
        with pytest.raises(RuntimeError, match="exit could not be confirmed"):
            first.result(timeout=10)
    assert pending == {first_process}
    assert launches_with_pending == [False]
