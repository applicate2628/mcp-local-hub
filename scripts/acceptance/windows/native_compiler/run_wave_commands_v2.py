"""Use the existing qualified native command owner for this isolated source checkout."""
import sys
sys.dont_write_bytecode = True
import hashlib, importlib.util, json, os, subprocess, time
from pathlib import Path
from types import SimpleNamespace

ROOT = Path(__file__).resolve().parent
GUARD = ROOT / "guard-custody.py"
GUARD_SHA = "81b1ddee3336c4dd39aa263f1e15a66d3c7f223c678e274a678c11cc385a15aa"

def sha(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()

def write_json(path, value):
    tmp = path.with_suffix(path.suffix + ".pending")
    tmp.write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")
    tmp.replace(path)

class CoreRun:
    def __init__(self, root, env):
        self.root, self.env = root, env
        self.receipt = {"commands": [], "guard_sha256": GUARD_SHA}
    def save(self):
        write_json(self.root / "receipt.json", self.receipt)

def child(config, out):
    raw = GUARD.read_bytes()
    if hashlib.sha256(raw).hexdigest() != GUARD_SHA:
        raise RuntimeError("qualified command owner changed")
    spec = importlib.util.spec_from_file_location("audit_qualified_guard", GUARD)
    guard = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = guard
    exec(compile(raw, str(GUARD), "exec"), guard.__dict__)
    env = dict(os.environ)
    for key in list(env):
        if key.startswith("MCPHUB_"):
            del env[key]
    temp = out / "tmp"
    temp.mkdir()
    cache = out / "go-build"
    cache.mkdir()
    env.update(TEMP=str(temp), TMP=str(temp), TMPDIR=str(temp), GOTMPDIR=str(temp),
               GOCACHE=str(cache), GOMODCACHE=str(out / "go-mod"),
               GOPROXY="off", GOSUMDB="off", GOTOOLCHAIN="local", GOFLAGS="-mod=readonly",
               CGO_ENABLED="0", PYTHONDONTWRITEBYTECODE="1")
    overrides = config.get("environment", {})
    reserved = {"TEMP", "TMP", "TMPDIR", "GOTMPDIR", "GOCACHE", "GOMODCACHE"}
    if any(key.upper() in reserved for key in overrides):
        raise RuntimeError("native build caches and temporary paths belong to the new native run")
    env.update(overrides)
    tools = config["tools"]
    for name in ("go", "git"):
        tool = tools[name]
        if not Path(tool["path"]).is_absolute() or sha(tool["path"]) != tool["sha256"]:
            raise RuntimeError("native compiler tool changed: " + name)
    core = SimpleNamespace(Run=CoreRun, REPO=Path(config["source"]), sha=sha, subprocess=subprocess)
    run = guard.make_guarded_run_class(core)(out, env)
    run.receipt.update(config_sha256=sha(ROOT / config["config_file"]),
                       expected_head=config["head"], source=config["source"], status="RUNNING")
    run.save()
    try:
        head = run.command([tools["git"]["path"], "rev-parse", "HEAD"], "head", timeout=30).strip()
        if head != config["head"]:
            raise RuntimeError("source head changed")
        for index, step in enumerate(config["steps"]):
            for rel, contents in step.get("files", {}).items():
                target = Path(config["source"]) / rel
                if not target.resolve().is_relative_to(Path(config["source"]).resolve()):
                    raise RuntimeError("input path escaped checkout")
                target.write_text(contents, encoding="utf-8", newline="\n")
            pins = {rel: sha(Path(config["source"]) / rel) for rel in config.get("observed_files", [])}
            run.receipt.setdefault("step_inputs", []).append({"name":step["name"], "files":pins})
            run.save()
            argv = list(step["argv"])
            if argv[0] in ("go", "git", "gofmt"):
                tool = tools[argv[0]]
                if not Path(tool["path"]).is_absolute() or sha(tool["path"]) != tool["sha256"]:
                    raise RuntimeError("native compiler step tool changed")
                argv[0] = tool["path"]
            run.command(argv, step["name"], timeout=step.get("timeout",360), check=False)
            row = run.receipt["commands"][-1]
            expected = step.get("expected_exit", 0)
            if row["exit_code"] != expected:
                raise RuntimeError(step["name"] + " exit " + str(row["exit_code"]) + " expected " + str(expected))
            if step.get("stdout_contains"):
                output = Path(row["stdout"]).read_text(encoding="utf-8-sig")
                for marker in step["stdout_contains"]:
                    if marker not in output:
                        raise RuntimeError("expected negative-control diagnostic absent: " + marker)
            if not step.get("mutates_inputs", False):
                after = {rel: sha(Path(config["source"]) / rel) for rel in pins}
                if after != pins:
                    raise RuntimeError("test changed observed source inputs")
            run.receipt.setdefault("steps_received", []).append(step["name"])
            run.save()
        run.receipt["status"] = "PASS"
        run.save()
        return 0
    except BaseException as error:
        run.receipt.update(status="FAIL", error=type(error).__name__ + ": " + str(error))
        run.save()
        if not run.commands_quiescent():
            # Physical receiving has its own window. The failed command and gate stay failed.
            physical_receiving_seconds = 30.0
            try:
                physical = run.receive_failed_worker_closure(
                    time.monotonic() + physical_receiving_seconds)
                write_json(out / "failed-worker-physical-closure.json", physical)
            except BaseException as receiving_error:
                run.receipt["physical_receiving_error"] = (
                    type(receiving_error).__name__ + ": " + str(receiving_error))
            else:
                if physical["status"] == "CLOSED" and physical["deadline_exceeded"] is False:
                    return 1
            # Keep the same owners alive if original physical receiving remains unresolved.
            run.receipt["retained_owner_wait"] = True
            try:
                run.save()
            finally:
                while True:
                    time.sleep(1)
        return 1

def parent(config):
    out = ROOT / config["run"]
    out.mkdir(parents=True, exist_ok=False)
    env = dict(os.environ)
    env.update(PYTHONDONTWRITEBYTECODE="1", TEMP=str(ROOT), TMP=str(ROOT))
    startup = subprocess.STARTUPINFO()
    startup.dwFlags = subprocess.STARTF_USESHOWWINDOW
    startup.wShowWindow = subprocess.SW_HIDE
    started = time.monotonic()
    with (out/"controller.stdout").open("xb") as stdout, (out/"controller.stderr").open("xb") as stderr:
        proc = subprocess.Popen([sys.executable,"-I","-S","-B",str(Path(__file__).resolve()),config["config_file"],"--child"],
                                cwd=ROOT,env=env,stdin=subprocess.DEVNULL,stdout=stdout,stderr=stderr,
                                startupinfo=startup,creationflags=subprocess.CREATE_NEW_CONSOLE)
        try:
            write_json(out/"launch.json", {"pid":proc.pid, "original_controller_retained":True})
            code = proc.wait()
        finally:
            # Retain the original controller and captures even if publication or
            # waiting is interrupted. Its child keeps the original native owners.
            while True:
                try:
                    if proc.wait(timeout=1) is not None:
                        break
                except subprocess.TimeoutExpired:
                    continue
                except BaseException:
                    continue
    result={"controller_exit_code":code,"original_controller_reaped":True,
            "controller_capture_handles_closed":stdout.closed and stderr.closed,
            "seconds":time.monotonic()-started,"receipt_sha256":sha(out/"receipt.json")}
    physical = out/"failed-worker-physical-closure.json"
    if physical.is_file():
        result["physical_closure_receipt_sha256"] = sha(physical)
    write_json(out/"root-receiving.json",result)
    print(json.dumps(result),flush=True)
    return code

if __name__ == "__main__":
    if not (sys.flags.isolated and sys.flags.no_site and sys.flags.dont_write_bytecode):
        raise RuntimeError("isolated interpreter flags required")
    config = json.loads((ROOT/sys.argv[1]).read_text(encoding="utf-8"))
    if Path(config["run"]).name != config["run"] or config["run"] in ("", ".", ".."):
        raise RuntimeError("a new direct native run directory is required")
    names = ["head", *(step["name"] for step in config["steps"])]
    if any(not isinstance(name, str) or not name or Path(name).name != name for name in names):
        raise RuntimeError("command capture names must be nonempty strings")
    capture_paths = [os.path.normcase(os.path.abspath(ROOT / config["run"] / (name + suffix)))
                     for name in names for suffix in (".stdout.txt", ".stderr.txt")]
    if len(capture_paths) != len(set(capture_paths)):
        raise RuntimeError("command capture paths must be unique, including reserved head")
    config["config_file"] = sys.argv[1]
    raise SystemExit(child(config, ROOT/config["run"]) if len(sys.argv)==3 and sys.argv[2]=="--child" else parent(config))
