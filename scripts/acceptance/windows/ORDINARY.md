# A's ordinary Windows package and installed V2 checks

[Build](#build) | [Negative controls](#negative-controls) | [Installed checks](#installed-checks) | [Foreground owner](#foreground-owner) | [Readback and recovery](#readback-and-recovery)

## Build

Follow the [current A compiler](README.md#current-a-compiler) instructions first. Keep the same workflow checkout, component checkout, published source export, approved runtime distributions, native tools and current request. Use the received SHA-256 of `current-inputs.json` as `$CurrentInputsSHA`. Record both full Go phases and their 54 native results separately.

The example uses the README variables `$Python`, `$Workflow`, `$Inputs`, `$Native`, `$BuildArgs` and `Get-InputDigest`. Run the compiler under the same approved Windows execution conditions as the current A compiler. Keep the build directory private and unused by other runs.

```powershell
$Ordinary = Join-Path $Workflow 'ordinary.py'
$OrdinaryArgs = $BuildArgs + @('--current-inputs-sha256', $CurrentInputsSHA)
& $Python -I -S -B $Ordinary prepare @OrdinaryArgs
if ($LASTEXITCODE) { throw 'Ordinary preview failed' }
```

Review the candidate before setting `$ReviewedOrdinary` to its reported SHA-256. The compiler keeps the original publisher, tool pins, environment, command budgets and `-CurrentWindowsPackage`. The output changes to `$Native\ordinary`. The builder drops `-CurrentStateIsolatedTestProduct`. Both image inspections must follow the new output paths. A test Product or a CLI test binary cannot serve as the installation candidate.

```powershell
$Review = @('--reviewed-candidate-sha256', $ReviewedOrdinary)
& $Python -I -S -B $Ordinary prepare @OrdinaryArgs @Review
if ($LASTEXITCODE) { throw 'Ordinary binding failed' }
$Package = Join-Path $Native 'ordinary'
$BuildRun = Join-Path $Native 'build-ordinary'
if ((Test-Path -LiteralPath $Package) -or (Test-Path -LiteralPath $BuildRun)) {
    throw 'Ordinary output already exists'
}
& $Python -I -S -B "$Native\run_wave_commands_v2.py" build-ordinary.json
if ($LASTEXITCODE) { throw 'Retain the original compiler and evidence' }
$ParentSHA = Get-InputDigest "$BuildRun\root-receiving.json"
& $Python -I -S -B $Ordinary receive @OrdinaryArgs @Review --parent-sha256 $ParentSHA
if ($LASTEXITCODE) { throw 'Ordinary receipt failed' }
```

`ordinary-build-receiving.json` binds the six original commands, twelve closed captures, source commit and tree, publisher epoch, and complete package file map. The receiver compares runtime files to the received current native role and checks the new launcher, Product and identity separately. The Go metadata, Windows executable headers and embedded registry observations depend on the exact reviewed publisher and original build chain. This step never runs the Product or changes the installation.

## Negative controls

After successful receiving, use the same approved files. These four changes exist only in memory. The script reads the closed files and does not start the compiler or Product.

```powershell
@'
import base64, copy, json, runpy, sys
from pathlib import Path
script, inputs, request = map(Path, sys.argv[1:])
m = runpy.run_path(str(script))
C = m["C"]
root = inputs / "native_compiler"
q, plan = C["compose"](json.loads(request.read_bytes()), inputs, C["pair"](request)["sha256"])
current = json.loads((root / "current-inputs.json").read_bytes())
run, out = root / "build-ordinary", root / "ordinary"
def reject(message, fn, *args):
    try:
        fn(*args)
    except ValueError as error:
        if message not in str(error):
            raise
        print("Rejected", message)
        return
    raise RuntimeError("Unexpected acceptance of " + message)
for index, argument, reason in ((1, "-CanonicalEntryCommandTestProduct", "state-isolated"),
                                (3, str(root / "tagged/mcphub.exe"), "native image path")):
    bad = copy.deepcopy(plan)
    bad["configs"]["build-native"]["steps"][index]["argv"][-1] = argument
    reject(reason, m["ordinary_config"], q, root, bad, plan["input_files"])
info = json.loads((run / "information-ordinary-product.stdout.txt").read_bytes())
info["Settings"].append({"Key": "-tags", "Value": "test_state_path_env"})
registry = m["read"](current["command_product"]["registry"])
reject("ordinary Go image", m["check_image"], (out / m["PRODUCT"]).read_bytes(),
       info, "mcphub", 2, base64.b64encode(registry), q["source_epoch"])
current["command_product"]["current_native"]["files"]["mcphub-product/runtime-payload.json"] = "0" * 64
reject("runtime differs", m["package_files"], out, q, current, run, plan["source_commit"])
'@ | & $Python -I -S -B - $Ordinary $Inputs $CurrentRequest
if ($LASTEXITCODE) { throw 'Negative controls failed' }
```

## Installed checks

These operations can replace the real user's programs, change tasks and client configuration, and restart a managed supervisor and its daemons. Use an authorized Windows fixture for the selected user. First verify the exact head's full `PASS/CLOSED`, both native result sets, and the received ordinary package. Keep the intended host, user, session, non-elevated token, known folders and normal profile. Use a private, access-controlled, physical fixture directory outside the installation, checkout, export and build roots. Allocate temporary directories under this fixture. The native compiler's Job cannot own this foreground operation.

Before each operation, record and recheck the prior package identities and hashes, V3 receipt, intent and generation, relevant GUI and supervisor ownership, autorun and stop preferences, affected task definitions and permissions, listener ownership, user PATH, affected client files and backup names. Preserve the original state privately. An unresolved recovery journal, backend hold, competing owner, changed baseline or uncertain identity stops normal dispatch. An owner sidecar alone cannot establish live process identity.

Choose **one** route and receive it completely before considering another.

| Fixture state | Exact launcher and arguments | Expected behavior |
| --- | --- | --- |
| Managed V2 replacement with an existing daemon-bearing intent | External `$Package\mcphub.exe install --upgrade` | Admit the candidate, quiesce the prior fleet, replace the managed entry set, verify the successor and publish the V3 receipt. |
| Same installed V2 pair after the upgrade has been received | Installed `$Installed\mcphub.exe setup` | Verify the identical bundle and original upgrade receipt. Also verify the separate setup effects below. |
| Independently admitted fresh fixture with no managed installation | External `$Package\mcphub.exe setup` | Bootstrap the canonical pair and setup effects. This requires a separately established clean baseline. |

`setup --clean` is absent. Plain `setup` refuses a different installed entry set that requires replacement. The upgrade dispatcher uses `api.ReadSupervisorIntent` after filtering maintenance-only rows. Check the component's `internal/cli/install.go`, `upgrade.go`, `windows_product_pair.go` and `windows_canonical_entry_set.go`. Do not invoke the nested GUI executable directly. The routes above use no GUI termination, forced fleet stop, network-range changes or elevated setup flags.

## Foreground owner

Use the existing [foreground owner](installed_owner.py) in an ordinary Windows CPython process outside a Job. It needs only the standard library and Windows CPython's original `Popen._handle` with `Close()` and `closed`. The reviewed implementation uses the original wait and one native close attempt. The legacy capture filenames identify the streams. The recorded argument vector identifies the operation.

The example expects the **reviewed** `$Fixture` directory, the received `$OrdinaryReceiptSHA`, and a single selected `$Phase` value of `upgrade`, `setup` or `fresh`. Recheck phase-specific state and privileges immediately before dispatch. Use the target user's normal profile, isolate TEMP and TMP in the fixture, and remove test overrides only from the child environment. The caller must remain alive through final receiving.

```powershell
$Installed = Join-Path $env:USERPROFILE '.local\bin'
$Receipt = Join-Path $Native 'ordinary-build-receiving.json'
$Owner = Join-Path $Workflow 'installed_owner.py'
if ((Get-InputDigest $Owner) -cne 'fe308553f8cba096d9829563632d63c87c0b3832cf704f377ce969d16b12ccc9') {
    throw 'Foreground owner changed'
}
@'
import ctypes, hashlib, json, os, runpy, sys, time
from pathlib import Path
owner_file, fixture, installed, receipt = map(Path, sys.argv[1:5])
expected, phase = sys.argv[5:]
if ctypes.windll.shell32.IsUserAnAdmin() or not fixture.is_absolute() or not fixture.is_dir():
    raise RuntimeError("Use the approved ordinary caller and fixture")
raw = receipt.read_bytes()
if hashlib.sha256(raw).hexdigest() != expected:
    raise RuntimeError("Ordinary receipt changed")
accepted = json.loads(raw)
package = Path(accepted["package"])
entry = {"upgrade": package, "setup": installed, "fresh": package}[phase]
for name, digest in accepted["files"].items():
    path = entry / name
    if hashlib.sha256(path.read_bytes()).hexdigest() != digest:
        raise RuntimeError("Entry differs at " + name)
argv = [str(entry / "mcphub.exe")] + (["install", "--upgrade"] if phase == "upgrade" else ["setup"])
temp = fixture / ("tmp-" + phase)
temp.mkdir(exist_ok=False)
env = {k: v for k, v in os.environ.items() if not k.upper().startswith("MCPHUB_")}
env.update(TEMP=str(temp), TMP=str(temp), TMPDIR=str(temp))
owner = runpy.run_path(str(owner_file))["A01Foreground"](
    fixture / ("foreground-" + phase), argv, cwd=fixture, env=env, work_seconds=600)
try:
    owner.start()
    owner.wait_work()
except BaseException as error:
    owner.note_interruption(error)
finally:
    while owner.retains_original:
        try:
            record = owner.observation()
            if record["process"]["native_process_handle_close"]["error"] is not None:
                time.sleep(30)
            else:
                owner.receive_for(30)
        except BaseException as error:
            owner.note_interruption(error)
record = owner.observation()
print(record["state"], record["result"])
if record["result"] != "FOREGROUND_OK" or not record["latest_receipt_write_succeeded"]:
    raise SystemExit(1)
'@ | & $Python -I -S -B - $Owner $Fixture $Installed $Receipt $OrdinaryReceiptSHA $Phase
if ($LASTEXITCODE) { throw 'Preserve the failed foreground operation and its evidence' }
```

A timeout or interrupted wait keeps the same owner instance in that Python process. Further waits only receive the original operation. They never extend its work allowance or retry the command. A failed handle close remains unresolved even if the wrapper's closed flag is set. Preserve that process and its evidence. Never substitute a PID lookup, a new observer or a second launch.

## Readback and recovery

`FOREGROUND_OK` covers the original launcher wait and handle close plus the two observed file extents. It grants no proof of descendant closure or Product transaction acceptance. Check `controller-receipt.json`, the two capture digests and lengths, and the independent post-state before advancing.

- For upgrade, compare all received file hashes at the installed paths, the durable V3 entry-bundle receipt and transaction identity, prior lock and port release, exact task actions, successor ownership and readiness. Check the intended autorun and stopped-state policy independently.
- For same-pair setup, verify the upgrade transaction and package remain identical. Check PATH, Language Server Protocol client configuration and backups, the liveness task, legacy watchdog observation and Event Log registration. Record warnings separately. Setup can change these outside the package transaction even when the package is unchanged.
- Preserve a failed operation. Before a durable `commit_decided`, the transaction attempts to restore the prior state and required readiness. After that decision it may only finish the committed identity forward. If a V3 journal remains, identify its exact phase and use only the matching admitted recovery path in `internal/cli/upgrade.go`. Never remove journals, overwrite pending files, kill processes by name or retry the normal operation to infer recovery.
