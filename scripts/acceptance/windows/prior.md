# Prior Windows Product builds for A

[Inputs](#inputs) | [Plan](#plan) | [Build and receive](#build-and-receive)

## Inputs

Use a separate PowerShell 7.5+ session and fresh, short, physical paths for the prior source. Leave the current component workspace intact. The prior checkout in [applicate2628/mcp-local-hub](https://github.com/applicate2628/mcp-local-hub/commit/d113f5594d9f58ccd897385cee9beb9354d7a31b) has 3,647 tracked files. Set the following identifiers before preparing its inputs.

```powershell
$Commit = 'd113f5594d9f58ccd897385cee9beb9354d7a31b'
$Tree = '9a30b30d2880675e0f07f2523b611e191bcf19b9'
```

Follow [preflight](README.md#preflight) for tool variables, [source identity](README.md#source-identity) for the prior issuer export and approved maps, [module inputs](README.md#module-inputs) for both Go downloads, and [full run](README.md#full-run) for the two upstream distributions specified by the prior runtime descriptors. Use the `Get-WorkflowPin` function in [producer](README.md#producer). There is no dependency on a previous machine's files, plans or receipts.

Use **Go 1.27.5** for Windows AMD64, Git, PowerShell and isolated Python 3.13+. Run with a reviewed, credential-free process environment. Set `$NativeEnvironment` to a string map with the exact `PATH` resolving the declared Go and Git, Go root, Windows system and private profile paths and Git isolation settings. Omit `MCPHUB_*`, `TEMP`, `TMP`, `TMPDIR`, `GOTMPDIR`, `GOCACHE` and `GOMODCACHE`. Each native run owns its temporary directories and empty caches. The binder selects the observed local file proxy and checksum database, the local toolchain, read-only Go modules, `CGO_ENABLED=0` and `GOAMD64=v1`.

Keep the workflow checkout, prior checkout, publisher export, proxy, release inputs and new prior output disjoint. Keep the proxy read-only. Provide a new UTC `$ReleaseBuildDateUtc` string in `yyyy-MM-ddTHH:mm:ssZ` format.

## Plan

```powershell
$Prior = Join-Path $Workspace 'prior'
$PriorTool = Join-Path $Workflow 'prior.py'
$PriorRequest = Join-Path $Workspace 'prior-request.json'
$PriorData = @{
    tools = @{
        python = Get-WorkflowPin $Python
        go = Get-WorkflowPin $Go
        git = Get-WorkflowPin $Git
        pwsh = Get-WorkflowPin $BuildShell
    }
    source_map = Get-WorkflowPin "$Maps\source-map.json"
    source_git_map = Get-WorkflowPin "$Maps\source-git-map.json"
    source_context = Get-WorkflowPin "$Maps\root-source-freeze.json"
    cold_cache_inputs = Get-WorkflowPin $ModuleInputs
    source_epoch = $Epoch
    export = $Export
    releases = $ReleaseInputs
    release_version = '0.4.66'
    release_build_date = $ReleaseBuildDateUtc
    environment = $NativeEnvironment
}
$PriorData | ConvertTo-Json -Depth 8 | Out-File -LiteralPath $PriorRequest -Encoding utf8NoBOM -NoClobber
$PriorArgs = @('--request', $PriorRequest, '--request-sha256', (Get-InputDigest $PriorRequest), '--output', $Prior)
& $Python -I -S -B $PriorTool @PriorArgs
if ($LASTEXITCODE) { throw 'Prior preview failed' }
```

The preview reads inputs and prints the plan digest, configuration digests and commands. Check the pinned files, directories, tools, release identity and commands. Use that reviewed digest as `$ReviewedPriorPlan`. Each configuration adds the runner's initial Git head check before the five displayed steps. Every build uses `-CurrentWindowsPackage` and the same export, snapshot and two original release files.

| Role | Additional build switches | Product Go package | Build tags |
| --- | --- | --- | --- |
| native | `-CurrentStateIsolatedTestProduct` | `mcp-local-hub/cmd/mcphub` | `test_state_path_env` |
| default | `-CanonicalEntryCommandTestProduct` | `mcp-local-hub/internal/cli.test` | none |
| tagged | `-CanonicalEntryCommandTestProduct -CurrentStateIsolatedTestProduct` | `mcp-local-hub/internal/cli.test` | `test_state_path_env` |

```powershell
$PriorArgs += @('--reviewed-plan-sha256', $ReviewedPriorPlan)
& $Python -I -S -B $PriorTool @PriorArgs
if ($LASTEXITCODE) { throw 'Prior binding failed' }
$PlanFile = Join-Path $Prior 'prior-plan.json'
if ((Get-InputDigest $PlanFile) -cne $ReviewedPriorPlan) { throw 'Prior plan changed' }
$PriorPlan = Get-Content -LiteralPath $PlanFile -Raw | ConvertFrom-Json -AsHashtable
```

## Build and receive

Preparation writes only the reviewed plan, three configurations, the existing native compiler owner files and a completion marker in a new directory. Start builds only in the assigned execution slot. Use the original parent sequentially and wait for its return. If it fails or remains active, preserve that attempt and follow [failure handling](README.md#failure-handling). Leave live receipts and captures to their owner.

```powershell
$Parents = @()
foreach ($Role in 'native','default','tagged') {
    foreach ($Name in 'run_wave_commands_v2.py','guard-custody.py','windows_job.py') {
        $OwnerFile = Join-Path $Prior $Name
        if ((Get-InputDigest $OwnerFile) -cne $PriorPlan.observed_files[$OwnerFile]) { throw 'Prior owner changed' }
    }
    $Config = "build-$Role.json"
    if ((Get-InputDigest "$Prior\$Config") -cne $PriorPlan.configs[$Role]) { throw 'Prior config changed' }
    & $Python -I -S -B "$Prior\run_wave_commands_v2.py" $Config
    if ($LASTEXITCODE) { throw "Original prior $Role failed" }
    $Parents += Get-InputDigest "$Prior\build-$Role\root-receiving.json"
}
& $Python -I -S -B $PriorTool @PriorArgs --closed-sha256 @Parents
if ($LASTEXITCODE) { throw 'Prior receiving failed' }
$PriorInputs = Join-Path $Prior 'prior-inputs.json'
```

The receiver checks all three original parents, 18 successful commands and 36 complete streams, including exact byte counts and SHA-256. Standard error can contain local Go download progress. The validator must return the exact source JSON on standard output. The receiver also compares immutable inputs, publisher observations, executable headers, Go settings, fixtures, three distinct build IDs and a common runtime payload.

Keep `prior-receiving.json` with its original evidence. Pass the absolute `$PriorInputs` path and its digest to [the current A compiler](README.md#current-a-compiler). This supplies the independent default and tagged fixtures. The native role stays separate. The result covers builds only. Product execution, installed behavior and the full Go suite require separate evidence.

The command `& $Python -I -S -B "$Workflow\test_prior.py"` checks offline contracts in memory and starts no compiler.
