# Windows functional acceptance from a checkout

[Scope](#scope) | [Preflight](#preflight) | [Source identity](#source-identity) | [Module inputs](#module-inputs) | [Producer](#producer) | [Full run](#full-run) | [Profile A after the full run](#profile-a-after-the-full-run) | [Failure handling](#failure-handling)

## Scope

Use these scripts from the workflow checkout and select a **separate clean component checkout**. The scripts contain the current controller, producer, launcher and receiver sources. No historical run directory, preservation package, prior build cache or old approval is an input. A prepared directory contains paths and hashes specific to one attempt. Never copy that directory to qualify another checkout.

| Profile | Component contract | Full-run inputs |
| --- | --- | --- |
| `a` | Current Windows Product, version 0.4.66 | Current command Product and independent state-isolated native Product, verified publisher and runtime descriptors |
| `b` | Windows Product schema 3, version 0.4.65 or 0.4.66 | [B-specific sources](profiles/b/) for the build, launcher, primitives, adapter, driver and receiver |

Profile `b` reads the default version in the pinned component builder and checks the schema of its artifact registry. An explicit `release_version` must match that default. Both completed Product plans must report the same version.

Specify `profile` in **both** requests. The default is `a`. The runtime checks the profile recorded by the producer. The two profiles share `roles/bind.py`, the source checkout's `tools/test-job-entry/owner_windows.go`, the private scope and the helper producer's guard and Windows Job owner. Native compiler supervision stays separate in `native_compiler/`. Its runner reads explicit pinned tools and starts with its own fresh cache and temporary directories.

## Preflight

Use ordinary, physical, absolute Windows paths and isolated Python 3.13 or later. Run from the workflow checkout. Set `$Source` to the component checkout, `$Workspace` to an existing private working directory, `$Short` to a **fresh** short directory with an existing parent, and `$Python`, `$Go`, `$Git` to the declared executable paths. The private runs and inputs directories are direct children of the workspace.

```powershell
$Workflow = Join-Path $PWD 'scripts\acceptance\windows'
$Runs = Join-Path $Workspace 'runs'
$Inputs = Join-Path $Workspace 'inputs'
$Prepare = Join-Path $Workflow 'prepare.py'
$Base = @('--source', $Source, '--workspace', $Workspace, '--runs', $Runs,
          '--short-parent', $Short, '--go', $Go)
& $Python -I -S -B "$Workflow\test_prepare.py"
& $Python -I -S -B "$Workflow\roles\check_bind.py" $Source $Go
& $Python -I -S -B $Prepare @Base
```

The default preflight renders seven Go files and six build commands in memory. `--output` writes a new directory using exclusive creation. Run the source-only preflight without `--output` when planning a producer in the same directory. Neither form starts the producer or a full run.

`$Short\d` is the Go compiler's temporary directory for the literal test run. Each case gets a sibling named `x` plus twelve hexadecimal digits. Even the latter path must fit 31 characters. Neither the workspace nor an entire drive is an allowed image root. Build caches, helper images and their temporary files belong under `$Workspace\producer-output`. They must leave `$Short` and `$Runs` absent until the original runtime owner creates them.

## Source identity

Use the exact component commit and tree IDs verified for the PR. Only use the following Git-based mapper with a disposable, private checkout. It checks status, HEAD and the tree before and after scanning. A full source scan rejects unexpected Git modes, links, mismatching file bytes and missing snapshot entries.

Run the checkout's official publisher owner with a fresh absolute export path and a separate snapshot file. Set `$Commit` and `$Tree` to the expected 40-digit IDs. Run tool commands under the approved execution owner for the target machine. Stop on any nonzero exit.

```powershell
$Export = Join-Path $Workspace 'publisher-export'
$Publisher = Join-Path $Workspace 'publisher-source-snapshot.json'
$Maps = Join-Path $Workspace 'source-maps'
function Get-InputDigest([string]$File) {
    (Get-FileHash -LiteralPath $File -Algorithm SHA256).Hash.ToLowerInvariant()
}
& $Go -C $Source run ./tools/windows-product-validate --prepare-source $Export --source-checkout $Source --source-snapshot-output $Publisher --expected-commit $Commit
if ($LASTEXITCODE) { throw 'Publisher export failed' }
$Identity = & $Go -C $Source run ./tools/windows-product-validate --source-root $Export --source-snapshot $Publisher
if ($LASTEXITCODE) { throw 'Publisher validation failed' }
$Epoch = ($Identity | ConvertFrom-Json).source_epoch
$MapArgs = @('--source', $Source, '--export', $Export, '--publisher', $Publisher,
             '--publisher-sha256', (Get-InputDigest $Publisher), '--git', $Git,
             '--git-sha256', (Get-InputDigest $Git), '--commit', $Commit,
             '--tree', $Tree, '--output', $Maps)
& $Python -I -S -B "$Workflow\source_map.py" @MapArgs
```

Review the two maps against the verified Git tree, ordinary checkout, prepared export and issuer snapshot. After acceptance, supply the reviewed SHA-256 of `root-source-freeze.candidate.json`. The script repeats the comparison and requires the original candidate bytes before writing the source-only freeze. This step grants no build, native execution or acceptance credit.

```powershell
& $Python -I -S -B "$Workflow\source_map.py" @MapArgs --reviewed-freeze-sha256 $ReviewedFreeze
```

## Module inputs

Perform a fresh standard `go mod download -json` for the selected source with a dedicated module cache at `$Seed`, the approved Go proxy and checksum database, and the local toolchain. The closed standard output must be UTF-8. In PowerShell 7.5+ a scoped invocation can use the following commands.

```powershell
$Download = Join-Path $Workspace 'download.json'
$ToolDownloads = Join-Path $Workspace 'build-tools.json'
$ModuleInputs = Join-Path $Workspace 'module-inputs.json'
$PreviousModuleCache = $env:GOMODCACHE
try {
    $env:GOMODCACHE = $Seed
    & $Go -C $Source mod download -json > $Download
    if ($LASTEXITCODE) { throw 'Go module acquisition failed' }
    & $Go -C $Workspace mod download -json github.com/josephspurrier/goversioninfo@v1.5.0 github.com/akavel/rsrc@v0.10.2 > $ToolDownloads
    if ($LASTEXITCODE) { throw 'Go build-tool acquisition failed' }
} finally {
    $env:GOMODCACHE = $PreviousModuleCache
}
& $Python -I -S -B "$Workflow\module_inputs.py" --source $Source --download-json $Download --tools-json $ToolDownloads --proxy "$Seed\cache\download" --output $ModuleInputs
```

The projection checks both checksums for each selected module against `go.sum` and records the physical file proxy. The separate Go checksum-verified downloads cover `build.ps1`'s pinned goversioninfo 1.5.0 and its rsrc 0.10.2 dependency. Keep the proxy read-only. The producer initializes its own empty Go caches from this projection and checks its own selected module list. It cannot import another run's build cache.

## Producer

The input request is UTF-8 JSON. Use `{"path": "<absolute file>", "sha256": "<lowercase digest>"}` for each file pin. Set `$BuildShell` to the PowerShell executable used by the existing Product builder. Supply a reviewed, credential-free `$BuildEnvironment` string map. Include the system directories, shell, compiler, exact tool search path, Go root, Git isolation settings and Go profile. `PATH` must resolve the declared Go and Git. Use `GOENV=off`, `GOWORK=off`, `GOTOOLCHAIN=local`, `GOOS=windows`, `GOARCH=amd64`, `CGO_ENABLED=1` and `GOFLAGS=-mod=readonly -p=1` for the helper producer. The stock native compiler has its own profile.

```powershell
function Get-WorkflowPin([string]$File) {
    @{path=$File; sha256=(Get-InputDigest $File)}
}
$Modules = Get-Content -LiteralPath $ModuleInputs -Raw | ConvertFrom-Json
$BuildEnvironment.GOPROXY = $Modules.original_file_proxy
$BuildEnvironment.GOSUMDB = $Modules.original_file_sumdb
$Private = Join-Path $Workspace 'producer-output\private'
foreach ($Key in 'TEMP','TMP','TMPDIR','GOTMPDIR','XDG_CONFIG_HOME','USERPROFILE','APPDATA','LOCALAPPDATA') {
    $BuildEnvironment[$Key] = Join-Path $Private $Key
}
$BuildEnvironment.GOCACHE = Join-Path $Private 'go-build'
$BuildEnvironment.GOMODCACHE = Join-Path $Private 'go-mod'
$Producer = @{
    profile=$Profile
    tools=@{python=(Get-WorkflowPin $Python); git=(Get-WorkflowPin $Git); powershell=(Get-WorkflowPin $BuildShell)}
    source_map=(Get-WorkflowPin "$Maps\source-map.json")
    source_git_map=(Get-WorkflowPin "$Maps\source-git-map.json")
    source_context=(Get-WorkflowPin "$Maps\root-source-freeze.json")
    cold_cache_inputs=(Get-WorkflowPin $ModuleInputs)
    source_epoch=$Epoch
    release_build_date=$ReleaseBuildDateUtc
    environment=$BuildEnvironment
}
$Request = Join-Path $Workspace 'producer-request.json'
$Producer | ConvertTo-Json -Depth 20 | Out-File $Request -Encoding utf8NoBOM -NoClobber
& $Python -I -S -B $Prepare @Base --producer-request $Request --request-sha256 (Get-InputDigest $Request) --output $Inputs --preview
```

Use UTC in `yyyy-MM-ddTHH:mm:ssZ` format. Review the 12 commands, executable pins, source paths, physical input map and deadline. Set `reviewed_candidate_sha256` in a **new** request to the accepted digest of `helper-product-plan.candidate.json` from the preview. The binder recomputes it. The digest identifies the reviewed bytes. The authority to launch remains with the user and the existing run owner.

```powershell
& $Python -I -S -B $Prepare @Base --producer-request $ReviewedRequest --request-sha256 (Get-InputDigest $ReviewedRequest) --output $Inputs
if ($LASTEXITCODE) { throw 'Producer binding failed' }
$Bound = Join-Path $Inputs 'producer\bound-v1'
$PlanSHA = Get-InputDigest "$Bound\helper-product-plan.json"
& "$Bound\launch_final_product_helper.ps1" -PlanSHA $PlanSHA
```

Wait for the original owner to return and check its outer control and the parent closure. Run `receive_final_producer_data.ps1 -ApprovedPlanSHA256 $PlanSHA` from `$Bound` with the approved PowerShell 7.5+ host only once the originals have closed. Its 12-command result covers source staging, module initialization, six helper builds, the CLI parser test, two Product builds and compiled data receiving. It does not establish full acceptance.

## Full run

A requires the upstream runtime downloads specified by its checked-in `runtimes/python/release.yaml` and `runtimes/uv/release.yaml`. The component's `internal/binaryadmission/runtime_stage.go` looks up each **original distribution** by SHA-256 filename. The following PowerShell 7.5+ example uses an empty, declared `$ReleaseInputs` directory. No preservation bundle is involved.

```powershell
& $Go -C $Source run ./tools/windows-product-validate --runtime-fetch-plan --source-root $Export --source-snapshot $Publisher --expected-source-epoch $Epoch
if ($LASTEXITCODE) { throw 'Release plan rejected' }
foreach ($Component in 'python','uv') {
    $Descriptor = Get-Content -LiteralPath "$Export\runtimes\$Component\release.yaml" -Raw | ConvertFrom-Json
    $File = Join-Path $ReleaseInputs $Descriptor.archive_sha256
    if (Test-Path -LiteralPath $File) { throw 'Use a new release input path' }
    Invoke-WebRequest -Uri $Descriptor.archive_url -OutFile $File
    if ((Get-Item -LiteralPath $File).Length -ne $Descriptor.archive_size -or (Get-InputDigest $File) -cne $Descriptor.archive_sha256) {
        throw 'Release bytes differ from the checked-in descriptor'
    }
}
```

For A, generate the prior component inputs by following [prior.md](prior.md). Its three distinct prior builds provide the prior fixtures after all 18 command owners and 36 captures have closed. Also generate the stock tool inputs using [STOCK.md](STOCK.md). B uses those same stock tools with its own component freeze.

### Current A compiler

The native compiler request is UTF-8 JSON containing the following fields.

- Supply `source_plan` for `$Inputs\source-plan.json` and `receiving` and `bindings` for the fresh files in the table below. Each value is an absolute path and SHA-256 pair.
- Set `export` to the prepared publisher export, `releases` to the directory with exactly the two verified distributions, `source_epoch` to the official validation result, and `cold_cache_inputs` to the file proxy projection pin.
- Provide `tools` pins for `go`, `git`, `pwsh`, `python` and `gcc` plus a credential-free `environment` with the reviewed PATH. The native runner owns its temporary and cache paths. It rejects overrides for TEMP, TMP, TMPDIR, GOTMPDIR, GOCACHE and GOMODCACHE. Use a physical short path for this private attempt.

```powershell
$Native = Join-Path $Inputs 'native_compiler'
$Current = "$Workflow\current.py"
$BuildArgs = @('--inputs', $Inputs, '--request', $CurrentRequest,
               '--request-sha256', (Get-InputDigest $CurrentRequest))
& $Python -I -S -B $Current prepare @BuildArgs
```

Review both plans and the exact file map. Supply the accepted candidate digest. Run the two compiler configurations sequentially with the original parent. Each must return successfully and publish its original `root-receiving.json`. A failure stops the sequence and keeps the original files.

```powershell
& $Python -I -S -B $Current prepare @BuildArgs --reviewed-candidate-sha256 $ReviewedCurrent
if ($LASTEXITCODE) { throw 'Current compiler binding failed' }
foreach ($Name in 'build-command','build-native') {
    & $Python -I -S -B "$Native\run_wave_commands_v2.py" "$Name.json"
    if ($LASTEXITCODE) { throw "Original $Name failed" }
}
$Closed = @('--plan-sha256', $ReviewedCurrent,
            '--command-parent-sha256', (Get-InputDigest "$Native\build-command\root-receiving.json"),
            '--native-parent-sha256', (Get-InputDigest "$Native\build-native\root-receiving.json"),
            '--prior-inputs', $PriorInputs, '--prior-inputs-sha256', (Get-InputDigest $PriorInputs))
& $Python -I -S -B $Current receive @BuildArgs @Closed
```

The two configurations contain eight and six original commands including each initial Git head check. `current-inputs.json` binds the default current CLI image, independently built state-isolated native image, registry, retained resources and genuine prior default and tagged fixtures. Final Product admission remains with `command_product_pins` in the closed-data receiver. The runtime calls it before publishing the A configuration and again during final receiving.

### Runtime request

The full runtime request supplies `profile`, `ordinary_context` with `host`, numeric `session` and `user_sid_sha256`, and `configuration` using `literal-successor-inputs-v2`. Add the following top-level pins from the **new** closed producer.

| Key | Relative to workspace |
| --- | --- |
| `parent` | `producer-output/parent.json` |
| `execution` | `producer-output/commands/execution.json` |
| `outer` | `inputs/producer/bound-v1/helper-product-outer-original.json` |
| `receiving` | `inputs/producer/bound-v1/helper-product-root-receiving.json` |
| `plan` | `inputs/producer/bound-v1/helper-product-plan.json` |
| `bindings` | `inputs/producer/bound-v1/helper-build-bindings.json` |

Add top-level `stock_inputs` for the freshly received `stock-inputs.json` and, for A, `current_inputs` for `$Inputs\native_compiler\current-inputs.json`. Supply the independently reviewed `producer_acceptance` and `cache_custody` pins for this attempt. The original root issues the former under `root-final-source-producer-acceptance-v1` after checking all original producer controls. The latter uses `root-closed-producer-cache-handoff-grant-v1`, with the selected run, short parent, exact producer cache donors and the SHA-256 of the checked-in `runtime/copy_closed_final_caches.py.in`. `preflight.py` checks both. No previous run's grant is transferable.

The `configuration` object supplies `source_dir`, `source_commit`, `source_tree`, `source_file_count`, `task_root`, `runs_root`, `short_temp_parent`, `run_name` and `trash_root`. The resource owner restores a generated object by renaming it to trash. Provide an existing ordinary trash directory on the **source volume**, disjoint from the source, workspace and short parent, with no previous `full-go-<run_name>` directory. A cross-volume move would break that operation.

The ordinary Windows daemon tests also call the component's `servers/electromagnetics-mcp/native/cst-runtime/build_test_frontend.ps1`. Follow that source's actual toolchain selection: `vswhere` chooses the Visual C++ installation, its default-version file chooses MSVC, and the script chooses the newest installed Windows SDK containing `um/Windows.h`. Record the selected compiler/linker, MSVC headers, SDK `ucrt`/`shared`/`um` headers and `kernel32.lib` in the current input map. These are installed toolchain inputs; obtain their paths and hashes from the current machine instead of importing a previous run's map or a work archive.

Use a separate environment map for the full runtime. A compiler CPU cap must not accidentally reduce the test runner's concurrency: the normal `go test` parallel limit follows the target's `GOMAXPROCS`. If an acceptance scenario deliberately requires a different limit, record it explicitly. The default package suite includes `internal/perftools/TestRunCaptureLimited_EnforcesStdoutLimit`, which looks up `bash` and otherwise skips. On Windows, include the selected Git `usr/bin` directory in this task's PATH and pin its `bash.exe`. Extra Node/native-image opt-ins remain separate scenarios.

Supply the five `tools` pins listed above, `canonical_tools` pins for Windows `powershell`, `netstat`, `netsh` and `conhost`, and a fresh `environment` string map containing the exact Windows baseline required by `preflight.py`. Python, the input path and the runs path must be free of whitespace and quotes because the current Go `-exec` operand cannot encode nested quoting. The default outer deadline is 7,200 seconds. The binder projects the mandatory test lists from the selected driver, the two Products from closed producer evidence, and the stock tool and current A command inputs from their corresponding receipts. It binds the new cache copy script and six runtime modules into the seven-file manifest.

```powershell
& $Python -I -S -B $Prepare @Base --runtime-request $RuntimeRequest --request-sha256 (Get-InputDigest $RuntimeRequest) --output $Inputs --preview
```

Review the manifest and the request. Add the reviewed SHA-256 of `runtime-manifest.candidate.json` as `reviewed_candidate_sha256` to a new runtime request and rerun with its new request digest and without `--preview`. The fresh output goes to `$Inputs\full`. The existing outer entry is `launch_full_final_original.ps1 -ManifestSHA <digest>` using `runtime-prepared-v1/runtime-manifest.json`. The closed-data receiver takes `--outer-sha256`, `--parent-sha256`, `--main-sha256` and `--output`. Do not start a second attempt while the previous owner still holds a conflicting scope.

Profile A also checks the five native CLI tests and their 22 subtests in each phase after physical closure. Inspect `literal_phases.default.native_five` and `literal_phases.state.native_five`. Both the CLI package stream and the complete phase stream must record exactly one pass for each name. Missing, skipped, repeated or extra cases under these roots fail qualification. The two phases cover 54 results using the same test runs.

For a launcher running from an elevated Windows PowerShell 5.1 console, use the existing interactive Explorer desktop. The dispatcher accepts physical absolute paths without spaces or quotes. Run the probe from the intended working directory with a fresh JSON destination, then use the returned values as `ordinary_context` before binding the runtime.

```powershell
$Dispatch = Join-Path $Workflow 'dispatch_ordinary.ps1'
& $Dispatch -ProbeFile "$Workspace\ordinary-context.json"
```

After reviewing the bound outer script and the final manifest, dispatch once using both reviewed SHA-256 values.

```powershell
& $Dispatch -Full "$Inputs\full" -OuterSHA $OuterSHA -ManifestSHA $ManifestSHA
```

A dispatch acknowledgment only records the request to Explorer. Check the original outer and parent receipts for completion. The original launcher still validates the exact identity, session, job and runtime inputs. If a control is missing, determine the original owner's state before considering another attempt.

## Profile A after the full run

### Ordinary package

Use the [ordinary build and installed V2 workflow](ORDINARY.md). Its [ordinary.py](ordinary.py) reuses the reviewed current native compiler, removes the state-isolated test switch and receives the new ordinary package. The existing [foreground owner](installed_owner.py) retains the original launcher and observed file captures for installed operations. Package construction, original foreground receiving and Product transaction acceptance have separate results.

### Native Scheduler checks

These tests register real, uniquely named Windows tasks. Run them within the authorized target, user-session and cleanup scope. Use a separate native owner per row, a private temporary directory and native Task Scheduler, with `MCPHUB_E2E_SCHEDULER` absent and only the listed opt-in set. Pass each selector as a single argument to `go test -p=1 -count=1 -mod=readonly -timeout=5m -v -run <selector> <package>`.

| Package | Opt-in | Selector |
| --- | --- | --- |
| `./internal/autostart` | `MCPHUB_TARGET_SCHEDULER_QA=1` | `^(TestWindowsBackend_EnableNativeRegistrationRoundTrip\|TestWindowsBackend_ProjectAutorunDisabledNativeRoundTrip)$` |
| `./internal/api` | `MCPHUB_TARGET_LIVENESS_QA=1` | `^(TestEnsureLivenessTaskResolved_NativeXMLRoundTrip\|TestLivenessTaskPublicRecoveryNativeRoundTrip)$` |
| `./internal/scheduler` | `MCPHUB_TARGET_SCHEDULER_QA=1` | `^TestSchedulerCOMTargetLifecycle$` |

Require a single pass per selected test, original process and stream closure and verified cleanup. The public liveness recovery fixture requires the approved temporary parent specified by the component's fixture contract; preserve its private recovery XML. The COM test may clean up only after successful creation of its task. It does not retry an explicit failed Delete from cleanup. For the COM action, compile the existing `internal/process` test helper with `-H=windowsgui` into the approved private TEMP parent as `process.test.exe`. Verify its package, test selector, exact arguments and digest and set `MCPHUB_TARGET_SCHEDULER_QA_ACTION_SHA256` to the digest expected by the source. The helper runs `TestProvisionalNoSpawnReviewHelper`, writes its marker and sleeps without spawning children. Keep the parent restricted to the current user, Administrators and SYSTEM. The test admits the exact image and command line, holds a query/synchronize-only native handle while the action is live, then requires that same handle to signal exit after Task Stop. Receive this action separately from the test Job. Registration visibility does not hide an action's console.

### Installed lifecycle

For the authorized installation and recovery scope, recheck the actual installation transaction, launcher, Product, identity, task XML, policy and recovery records before each operation. A missing autorun preference is legacy state. Establish explicit OFF through the Product and independent policy and task observations. For a dry run, compare the same records afterwards and require a single dry-run result with no client, task or policy mutations.

## Failure handling

- Wait on the **original** owner before reading a mutable receipt, pending file or capture. While a process is writing, another reader can prevent Windows from replacing its file. A replacement error alone cannot identify the reader.
- Require the original terminal exit, closed capture handles, completed native supervision and joined readers. A deadline, PID observation or completed subcommand cannot establish those facts. Leave unresolved ownership with the original controller.
- The inventory and suite receivers are attached before launch. A status-73 pre-child refusal requires the exact original request hash, nonce, arguments and controller, an affirmative `child_stage_entered=false` and a typed reason. A closed refusal is still **FAIL**. Missing control data or an ordinary exit 1 cannot prove it.
- The historical R6 attempt stays failed. A source preflight, syntax check or helper compile leaves both repository test gates unqualified. Full acceptance requires the ordinary and tagged commands in [AGENTS.md](../../../AGENTS.md), their case coverage and original owner receipts.
