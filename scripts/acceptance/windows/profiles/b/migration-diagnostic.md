# B migration diagnostic on Windows

[Scope](#scope) | [Inputs](#inputs) | [Build](#build) | [Run](#run) | [Receive](#receive)

## Scope

This isolated measurement answers whether the 15 Serena integration roots complete within their five-minute package budget. It does not authorize a full run or replace either required Go suite. Keep any earlier failure, retained owner and withheld captures unchanged. Do not use this selector in the full adapter.

The parent runs 14 migration cases and the workspace registration case. Each launches a dedicated publisher through `RunContainedStreamObserved`. The post-commit timeout case owns two namespaces. The workspace registration case uses the private test endpoint. Supervisor effects are stubbed. No installed Hub, real scheduler or desktop fixture is needed.

## Inputs

Follow the [Windows workflow](../../README.md) through the **B** producer and [stock tools](../../STOCK.md). Use the reviewed component commit, the corresponding ordinary checkout, the verified publisher export and snapshot, and the closed producer's marked bundle and validator. Obtain non-overlapping, private absolute paths for the command owner (`$Control`) and the diagnostic (`$Private`). Use an ordinary Windows user. Keep all paths short enough for the component's namespace and temporary path limits.

Use the existing native command owner. The workflow's `native_compiler` directory contains the portable `run_wave_commands_v2.py`, `guard-custody.py` and `windows_job.py`. Stage all three together in a fresh `$Control`. Supply the reviewed `tools.go`, `tools.git` and `tools.python` absolute path and SHA-256 pins, `source`, `head`, `observed_files`, `environment`, a unique direct-child `run` name and `steps` in each owner configuration. Each command below is an **argv array** for a named step. Execute via the approved owner, never by invoking a Go test image directly. Set `expected_exit` to zero. Wait for the original `root-receiving.json` and check its receipt digest, controller reap, native closure, readers and captures before consuming outputs or changing an input.

The portable runner owns TEMP, TMP, TMPDIR, GOTMPDIR, GOCACHE and GOMODCACHE for each run. Omit those six overrides. Use a fresh, credential-free build environment from the producer guide with the verified Go module proxy, checksum settings, `GOFLAGS=-mod=readonly -p=1` and a local toolchain. Provide the stock uv, uvx and Python first on PATH. The control Python is separate. Use the machine's existing approved private-directory mechanism for `$Private` with fresh `bundle`, `evidence`, `profile`, `appdata`, `localappdata` and separate XDG directories. Set USERPROFILE, HOME and SERENA_HOME to `profile`. Use a private `serena_config.yml` there containing `projects: []`, `gui_log_window: false`, `web_dashboard: false` and `web_dashboard_open_on_launch: false` on separate lines.

## Build

Set `$Version`, `$Commit`, `$Date` (UTC), `$Epoch`, `$Export`, `$Publisher`, `$BuildShell`, `$Go` and `$Validator` from that producer. Request the component's own integration plan and parse its closed JSON output as `$Plan`.

```powershell
$PlanArgv = @($BuildShell, '-NoProfile', '-NonInteractive', '-File', "$Export\build.ps1",
    '-PrintIntegrationPublisherPlanJson', '-WindowsTargetArch', 'amd64',
    '-ReleaseVersion', $Version, '-ReleaseCommit', $Commit, '-ReleaseBuildDate', $Date,
    '-SourceSnapshotPath', $Publisher, '-OutputDirectory', $Private)
```

Check the integration publisher role, `testOnly`, `serena-integration-v1` purpose, AMD64 console subsystem, source epoch, file count, snapshot digest and exact version, commit and date. Write only `$Plan.resourceConfig` to a new UTF-8 JSON file `$Private\versioninfo.json`. Keep its icon path bound to the exported source. Use the plan's pinned resource generator.

```powershell
$ResourceArgv = @($Go, '-C', $Export, 'run', $Plan.resourceGenerator) +
    @($Plan.resourceGeneratorArgs) + @('-o', $Plan.resourceOutput, "$Private\versioninfo.json")
$Image = "$Private\integration.exe"
$CompileArgv = @($Go, 'test', '-c', '-o', $Image, '-ldflags',
    ($Plan.linkerFlags -join ' '), './internal/cli')
$BuildInfoArgv = @($Go, 'version', '-m', '-json', $Image)
$IdentityArgv = @($Validator, '--integration-publisher', $Image,
    '--expected-version', $Version, '--expected-commit', $Commit,
    '--expected-build-date', $Date, '--expected-source-epoch', $Epoch)
```

The only temporary package resource is `internal/cli/zz_qualified_cli_versioninfo_windows_amd64.syso` in the isolated checkout. Require its absence and no conflicting package resources. For the compile step exclusively copy the closed generator output to that path and compare both hashes. After physical closure of the build, verify its digest and move only that copy to a fresh path on the same volume. Keep the integration resource distinct from the marked Product resource required by the parent. Require a successful identity validation, the exact image digest, the integration purpose and no state-path tag in the default build.

Copy the three files from the marked Product into `$Private\bundle` preserving `mcphub.exe`, `mcphub-product\mcphub.exe` and `windows-product-identity.json`. Verify all three hashes against the marked fixture. Save it as `$Private\product-fixture.json` changing only `product_root` to the private bundle. Pin the marked resource from the producer's `product-inputs.json` as `$Private\product-versioninfo.syso`.

## Run

Create a fresh `$Private\fixture.json` with the following UTF-8 fields. The digest function is defined in the main workflow. Treat JSON pins as byte identities.

```powershell
function Get-DiagnosticPin([string]$File) {
    @{path=$File; bytes=(Get-Item -LiteralPath $File).Length; sha256=(Get-InputDigest $File)}
}
$Fixture = @{
    schema='serena-integration-test-fixture-v1'; mode='default'
    source_epoch=$Epoch; version=$Version; commit=$Commit; build_date=$Date
    image=(Get-DiagnosticPin $Image)
    command_product_fixture=(Get-DiagnosticPin "$Private\product-fixture.json")
}
$Table = [IO.File]::ReadAllText("$Source\internal\cli\migrate_serena_integration_windows_test.go")
$Body = [regex]::Match($Table, '(?s)var migrateIntegrationRoots = map\[string\]bool\{([^}]*)\}').Groups[1].Value
$Roots = @([regex]::Matches($Body, '"(Test\w+)":\s+true,') | ForEach-Object { $_.Groups[1].Value })
if ($Roots.Count -ne 15 -or ($Roots | Sort-Object -Unique).Count -ne 15) { throw 'Root count changed' }
$Selector = '^(' + ($Roots -join '|') + ')$'
$ProductFlags = @('-H=windowsgui', '-s', '-w',
    "-X=mcp-local-hub/internal/buildinfo.version=$Version",
    "-X=mcp-local-hub/internal/buildinfo.commit=$Commit",
    "-X=mcp-local-hub/internal/buildinfo.date=$Date",
    "-X=mcp-local-hub/internal/buildinfo.publisherSourceEpoch=$Epoch") -join ' '
$Step = @{
    name='migration'; timeout=360; expected_exit=0
    argv=@($Go,'test','-json','-count=1','-timeout','5m','-run',
           $Selector,'-ldflags',$ProductFlags,'./internal/cli/')
}
```

Write both mi-all.json and mi-inputs.json as UTF-8 without a byte order mark. In Windows PowerShell 5.1 use [Text.UTF8Encoding]::new($false) with a create-new stream. Review the entire step, including the exact selector, linker flags and expected exit, before launch.

Compare the 15 names to `INTEGRATION_ROOTS` in [the B driver](driver_successor.py.in). Use a single step, `run=mi-all`, in `$Control\mi-all.json`. Leave GOMAXPROCS unset. Add only these MCPHub variables to the isolated environment.

| Variable | Value |
| --- | --- |
| `MCPHUB_E2E_SCHEDULER` | `none` |
| `MCPHUB_SERENA_INTEGRATION_FIXTURE` | Absolute path of `$Private\fixture.json` |
| `MCPHUB_SERENA_INTEGRATION_FIXTURE_SHA256` | Lowercase SHA-256 of that file |
| `MCPHUB_SERENA_INTEGRATION_EVIDENCE` | Absolute path of the empty `$Private\evidence` |

Create a fresh ordinary-context record through the [desktop probe](../../dispatch_ordinary.ps1) from Windows PowerShell 5.1 and wait for its final JSON. Review the record against the intended ordinary desktop user and session.

```powershell
& "$Workflow\dispatch_ordinary.ps1" -ProbeFile "$Control\ordinary-context.json"
```

Review the source and stock maps, tools, owner code, launch script, fixture files, bundle, resources and image. Pin these files in `$Control\mi-inputs.json` as an array of absolute `path` and lowercase `sha256` pairs. Require the temporary package path to be absent during planning. Pin it to the digest of **product-versioninfo.syso**. Include the probe JSON, the exact [ordinary launcher](mi-ordinary.ps1), control Python, the three staged native owner files, Go, Git and every command owner's `observed_files` entry in the input list using absolute paths. Observe the CLI source containing the root map, the fixture, the image, the Product descriptor and all three members of the marked bundle. Record the reviewed configuration and input-list digests separately as `$ConfigSHA` and `$InputsSHA`.

For an approved run copy that marked Product resource exclusively to the package path. Use a Windows PowerShell 5.1 console on the reviewed ordinary desktop. Start the [launcher](mi-ordinary.ps1) in `$Control`, with absolute paths and the exact approved digests. It verifies the original context and pins before starting one native owner. It waits on the original process object, disposes it and writes `mi-all-outer.json` with its actual status. Do not issue a second launch after a missing receipt.

```powershell
Set-Location -LiteralPath $Control
& "$Workflow\profiles\b\mi-ordinary.ps1" -Control $Control -Private $Private -Python $Python -ConfigSHA $ConfigSHA -InputsSHA $InputsSHA
```

## Receive

After the original launcher and controller have closed, use the [read-only receiver](mi-receive.py) with the reviewed digests.

```powershell
& $Python -I -S -B "$Workflow\profiles\b\mi-receive.py" $Control $Private $ConfigSHA $InputsSHA
if ($LASTEXITCODE) { throw 'Migration evidence was not accepted' }
```

The receiver checks the original observed inputs against the reviewed list and compares the selector to the pinned component's `migrateIntegrationRoots`. Keep this source available until receiving is complete. It checks all 15 child owners before reading any test captures. It verifies the Git head, parent and child stream hashes, package events, publisher identity and native creation times, the build ID and three retained Product files, and all 16 namespace leaves. File creation time differences are estimates for comparison. They do not prove process exit or the instant a test entered its body.

A missing or unresolved original blocks capture access, automatic retry and resource restoration. Preserve the scope. Once all physical closures are proven, compare the temporary package resource to the marked resource again and move only the verified copy to a fresh path on the same volume. Confirm a clean checkout. A failed diagnostic remains failed even when cleanup succeeds.

The receiver was exercised against the closed B run on `253e7b54b6c1e63b960c7865d97b4a7192b333f4`. It accepted 15 parents, 15 native children and 16 namespace leaves in a package time of 194.442 seconds. It rejected an incorrect input-list digest and Python optimization. The measured run reused a separate, closed diagnostic compiler cache under the existing host owner. The portable checkout owner creates fresh caches, so its setup time can differ. No cache, machine path or prior approval from the measured run is required.
