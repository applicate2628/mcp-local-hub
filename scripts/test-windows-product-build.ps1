#Requires -Version 5.1

$ErrorActionPreference = "Stop"
$repoRoot = Split-Path -Parent $PSScriptRoot
$buildScript = Join-Path $repoRoot "build.ps1"
$scratchRoot = Join-Path $repoRoot ".scratch"
$fixtureRoot = Join-Path $scratchRoot "windows-build-plan-$PID-$([Guid]::NewGuid().ToString('N'))"
$fakeTools = Join-Path $fixtureRoot "fake-tools"
$fakeBuildTools = Join-Path $fixtureRoot "fake-build-tools"
$fakeBuildLog = Join-Path $fixtureRoot "fake-build-go.jsonl"
$pwsh = (Get-Command pwsh -ErrorAction Stop).Source
$windowsPowerShell = (Get-Command powershell -ErrorAction Stop).Source
$realGo = (Get-Command go -ErrorAction Stop).Source
$system32 = Join-Path $env:SystemRoot "System32"
$releaseVersion = "1.2.3-beta.1"
$releaseCommit = "0123456789abcdef0123456789abcdef01234567"
$releaseBuildDate = "2026-09-07T06:07:08Z"
$fixtureCommit = "abcdef0123456789abcdef0123456789abcdef01"

New-Item -ItemType Directory -Force -Path $fakeTools,$fakeBuildTools | Out-Null
Copy-Item -LiteralPath $buildScript -Destination (Join-Path $fixtureRoot "build.ps1")
$contract = Join-Path $repoRoot "windows-product-artifacts.json"
if (Test-Path -LiteralPath $contract) {
    Copy-Item -LiteralPath $contract -Destination (Join-Path $fixtureRoot "windows-product-artifacts.json")
}
[void](New-Item -ItemType Directory -Force -Path (Join-Path $fixtureRoot "cmd/mcphub"))
Copy-Item -LiteralPath (Join-Path $repoRoot "cmd/mcphub/versioninfo.json") -Destination (Join-Path $fixtureRoot "cmd/mcphub/versioninfo.json")
Copy-Item -LiteralPath (Join-Path $repoRoot "cmd/mcphub/mcphub.ico") -Destination (Join-Path $fixtureRoot "cmd/mcphub/mcphub.ico")
$fakeGit = @"
@echo off
@if not "%~1"=="-C" exit /b 91
@if /I not "%~2"=="$fixtureRoot" exit /b 92
@if not "%~3"=="rev-parse" exit /b 93
@if not "%~4"=="HEAD" exit /b 94
@echo $fixtureCommit
@exit /b 0
"@
[IO.File]::WriteAllText((Join-Path $fakeTools "git.cmd"), $fakeGit)
[IO.File]::WriteAllText((Join-Path $fakeTools "go.cmd"), '@if "%1"=="env" (@echo %MCPHUB_FAKE_GOARCH% & @exit /b 0) else (@echo partial-resource^>cmd\mcphub\zz_product_versioninfo.syso & @exit /b 93)' + "`r`n")
Copy-Item -LiteralPath (Join-Path $fakeTools "git.cmd") -Destination (Join-Path $fakeBuildTools "git.cmd")
$fakeGoScript = @'
$CommandArgs = [string[]]$args
$record = [ordered]@{
    argv = @($CommandArgs)
    goflags = if (Test-Path Env:GOFLAGS) { [string]$env:GOFLAGS } else { $null }
}
[IO.File]::AppendAllText(
    $env:MCPHUB_FAKE_GO_LOG,
    (($record | ConvertTo-Json -Compress) + [char]10),
    (New-Object Text.UTF8Encoding($false)))
if ($CommandArgs.Count -ge 2 -and $CommandArgs[0] -eq "env" -and $CommandArgs[1] -eq "GOARCH") {
    Write-Output $env:MCPHUB_FAKE_GOARCH
    exit 0
}
if ($CommandArgs.Count -ge 2 -and $CommandArgs[0] -eq "run" -and
    $CommandArgs[1] -like "github.com/josephspurrier/goversioninfo/*") {
    $outputIndex = [Array]::IndexOf($CommandArgs, "-o")
    if ($outputIndex -lt 0 -or $outputIndex + 1 -ge $CommandArgs.Count) { exit 81 }
    [IO.File]::WriteAllText($CommandArgs[$outputIndex + 1], "fake-resource")
    if ($env:MCPHUB_FAKE_RESOURCE_EXIT -eq "93") { exit 93 }
    exit 0
}
if ($CommandArgs[0] -eq "build" -or ($CommandArgs[0] -eq "test" -and $CommandArgs -contains "-c")) {
    $outputIndex = [Array]::IndexOf($CommandArgs, "-o")
    if ($outputIndex -lt 0 -or $outputIndex + 1 -ge $CommandArgs.Count) { exit 82 }
    [IO.File]::WriteAllText($CommandArgs[$outputIndex + 1], $(if ($CommandArgs[-1] -eq "./cmd/mcphub-launcher") { "fake-launcher" } else { "fake-product" }))
    exit 0
}
if ($CommandArgs.Count -ge 2 -and $CommandArgs[0] -eq "run" -and
    $CommandArgs[1] -eq "./tools/windows-product-validate") {
    function Value-After([string]$Name) {
        $index = [Array]::IndexOf($CommandArgs, $Name)
        if ($index -lt 0 -or $index + 1 -ge $CommandArgs.Count) { exit 83 }
        return $CommandArgs[$index + 1]
    }
    if ($CommandArgs -contains "--stage-runtime") {
        $runtimeOutput = Value-After "--runtime-output"
        New-Item -ItemType Directory -Path $runtimeOutput | Out-Null
        $index = Join-Path $runtimeOutput "runtime-payload.json"
        [IO.File]::WriteAllText($index, '{"fixture":"control-data-only"}')
        Write-Output ([ordered]@{ schema = "hub-runtime-staging-v1";
            runtime_payload_sha256 = (Get-FileHash -LiteralPath $index -Algorithm SHA256).Hash.ToLowerInvariant();
            file_count = 1 } | ConvertTo-Json -Compress)
        exit 0
    }
    if ($CommandArgs -contains "--source-snapshot" -and $CommandArgs -notcontains "--candidate" -and
        $CommandArgs -notcontains "--validate-entry-set-build") {
        Write-Output ([ordered]@{ schema = "windows-publisher-source-input-v1"; source_epoch = ("a" * 64);
            source_snapshot_sha256 = (Get-FileHash -LiteralPath (Value-After "--source-snapshot") -Algorithm SHA256).Hash.ToLowerInvariant();
            file_count = 1 } | ConvertTo-Json -Compress)
        exit 0
    }
    if ($CommandArgs -contains "--encode-entry-comments") {
        $request = Get-Content -Raw -LiteralPath (Value-After "--encode-entry-comments") | ConvertFrom-Json
        [IO.File]::WriteAllText(($env:MCPHUB_FAKE_GO_LOG + ".comments-request.json"), ($request | ConvertTo-Json -Compress))
        Write-Output '{"comments":"synthetic-codec-result"}'
        exit 0
    }
    if ($CommandArgs -contains "--validate-entry-set-build") {
        $entry = Value-After "--validate-entry-set-build"
        $identityRelative = if ($CommandArgs -contains "--runtime-payload") { "mcphub-product/windows-product-identity.json" } else { "windows-product-identity.json" }
        $identityPath = Join-Path (Split-Path $entry) $identityRelative
        $identity = Get-Content -Raw -LiteralPath $identityPath | ConvertFrom-Json
        $observation = [ordered]@{
            schema = "windows-canonical-entry-build-observation-v1"
            build_id = Value-After "--expected-entry-set-build-id"
            registry_projection_sha256 = ("b" * 64)
            canonical_entry_sha256 = (Get-FileHash $entry -Algorithm SHA256).Hash.ToLowerInvariant()
            product_sha256 = $identity.sha256
            identity_sha256 = (Get-FileHash $identityPath -Algorithm SHA256).Hash.ToLowerInvariant()
        }
        if ($CommandArgs -contains "--expected-source-epoch") {
            $observation.source_epoch = Value-After "--expected-source-epoch"
        }
        Write-Output ($observation | ConvertTo-Json -Compress)
        exit 0
    }
    $candidate = Value-After "--candidate"
    if ($env:MCPHUB_FAKE_MISSING_VERSIONINFO -eq "1") {
        Write-Error "controlled candidate refusal: VERSIONINFO missing" -ErrorAction Continue
        exit 86
    }
    $identity = [ordered]@{
        schema = "windows-product-identity-v1"
        role = "product"
        filename = "mcphub.exe"
        subsystem = 2
        machine = 34404
        version = Value-After "--expected-version"
        commit = Value-After "--expected-commit"
        build_date = Value-After "--expected-build-date"
        sha256 = (Get-FileHash -Algorithm SHA256 -LiteralPath $candidate).Hash.ToLowerInvariant()
    }
    if ($CommandArgs -contains "--runtime-payload") {
        $identity.schema = "windows-product-identity-v2"
        $identity.source_epoch = Value-After "--expected-source-epoch"
        $identity.launcher_sha256 = (Get-FileHash -LiteralPath (Value-After "--helper") -Algorithm SHA256).Hash.ToLowerInvariant()
        $identity.runtime_payload_path = Value-After "--runtime-payload"
        $runtimeIndex = Join-Path (Split-Path -Parent $candidate) $identity.runtime_payload_path
        $identity.runtime_payload_sha256 = (Get-FileHash -LiteralPath $runtimeIndex -Algorithm SHA256).Hash.ToLowerInvariant()
    }
    Write-Output ($identity | ConvertTo-Json -Compress)
    exit 0
}
exit 84
'@
$fakeGoScriptPath = Join-Path $fakeBuildTools "fake-go.ps1"
[IO.File]::WriteAllText($fakeGoScriptPath, $fakeGoScript, (New-Object Text.UTF8Encoding($false)))
$fakeGoCommand = @"
@echo off
"$pwsh" -NoProfile -ExecutionPolicy Bypass -File "$fakeGoScriptPath" %*
@exit /b %ERRORLEVEL%
"@
[IO.File]::WriteAllText((Join-Path $fakeBuildTools "go.cmd"), $fakeGoCommand)
[IO.File]::WriteAllText((Join-Path $fakeTools "go.cmd"), ($fakeGoCommand.Replace("@echo off", "@echo off" + [char]13 + [char]10 + "set MCPHUB_FAKE_RESOURCE_EXIT=93" + [char]13 + [char]10 + "set MCPHUB_FAKE_GO_LOG=" + $fakeBuildLog)))

$priorPath = $env:PATH
try {
    $env:PATH = $fakeTools + [IO.Path]::PathSeparator + $system32
    $priorFakeArch = $env:MCPHUB_FAKE_GOARCH
    $env:MCPHUB_FAKE_GOARCH = "amd64"
    $outsideCwd = Join-Path $fixtureRoot "caller-cwd"
    New-Item -ItemType Directory -Force -Path $outsideCwd | Out-Null
    Push-Location $outsideCwd
    try {
        $outsideJson = & $pwsh -NoProfile -File (Join-Path $fixtureRoot "build.ps1") -PrintPlanJson
        if ($LASTEXITCODE -ne 0) { throw "outside-CWD build plan failed with exit $LASTEXITCODE" }
        $outsidePlan = $outsideJson | ConvertFrom-Json
        if ($outsidePlan.commit -ne $fixtureCommit) {
            throw "outside-CWD build plan commit=$($outsidePlan.commit), want script-root commit $fixtureCommit"
        }
    } finally {
        Pop-Location
    }
    Push-Location $fixtureRoot
    try {
        $json = & $pwsh -NoProfile -File (Join-Path $fixtureRoot "build.ps1") -PrintPlanJson
        if ($LASTEXITCODE -ne 0) {
            throw "build.ps1 -PrintPlanJson failed with exit $LASTEXITCODE"
        }
        $nativeArmJson = & $pwsh -NoProfile -File (Join-Path $fixtureRoot "build.ps1") -PrintPlanJson
        if ($LASTEXITCODE -ne 0) { throw "native amd64 plan failed" }
        $releasePlans = @{}
        foreach ($arch in @("amd64", "arm64")) {
            $releaseJson = & $pwsh -NoProfile -File (Join-Path $fixtureRoot "build.ps1") `
                -PrintPlanJson `
                -WindowsTargetArch $arch `
                -OutputDirectory "npm/packages/win32-$arch/bin" `
                -ReleaseVersion $releaseVersion `
                -ReleaseCommit $releaseCommit `
                -ReleaseBuildDate $releaseBuildDate
            if ($LASTEXITCODE -ne 0) {
                throw "build.ps1 release plan for $arch failed with exit $LASTEXITCODE"
            }
            $releasePlans[$arch] = $releaseJson | ConvertFrom-Json
        }
        $testOutput = Join-Path $fixtureRoot ".scratch/o7-product-contract"
        $testJson = & $pwsh -NoProfile -File (Join-Path $fixtureRoot "build.ps1") `
            -PrintPlanJson `
            -TestStateIsolatedProduct `
            -OutputDirectory $testOutput
        if ($LASTEXITCODE -ne 0) {
            throw "test-state-isolated plan failed with exit $LASTEXITCODE"
        }
        $testPlan = $testJson | ConvertFrom-Json
        if (-not $testPlan.testOnly -or ($testPlan.buildTags -join "|") -ne "test_state_path_env") {
            throw "test-state-isolated plan mode drift: testOnly=$($testPlan.testOnly) tags=$($testPlan.buildTags -join '|')"
        }
        $ordinaryPlan = $json | ConvertFrom-Json
        if ($ordinaryPlan.testOnly -or @($ordinaryPlan.buildTags).Count -ne 0) {
            throw "ordinary plan acquired test-only state"
        }
        foreach ($arch in @("amd64", "arm64")) {
            if ($releasePlans[$arch].testOnly -or @($releasePlans[$arch].buildTags).Count -ne 0) {
                throw "$arch release plan acquired test-only state"
            }
        }
        $invalidTestModeArguments = @(
            @("-PrintPlanJson", "-TestStateIsolatedProduct"),
            @("-PrintPlanJson", "-TestStateIsolatedProduct", "-OutputDirectory", "relative-o7"),
            @("-PrintPlanJson", "-TestStateIsolatedProduct", "-OutputDirectory", (Join-Path $fixtureRoot "outside-scratch")),
            @("-PrintPlanJson", "-TestStateIsolatedProduct", "-OutputDirectory", (Join-Path $fixtureRoot ".scratch")),
            @("-PrintPlanJson", "-TestStateIsolatedProduct", "-OutputDirectory", $testOutput,
                "-ReleaseVersion", $releaseVersion, "-ReleaseCommit", $releaseCommit, "-ReleaseBuildDate", $releaseBuildDate)
        )
        foreach ($invalidArguments in $invalidTestModeArguments) {
            & $pwsh -NoProfile -File (Join-Path $fixtureRoot "build.ps1") @invalidArguments *> $null
            if ($LASTEXITCODE -eq 0) {
                throw "test-state-isolated plan accepted invalid arguments: $($invalidArguments -join ' ')"
            }
        }
        $priorModePath = $env:PATH
        $priorFakeLog = $env:MCPHUB_FAKE_GO_LOG
        try {
            $env:PATH = $fakeBuildTools + [IO.Path]::PathSeparator + $system32
            $env:MCPHUB_FAKE_GO_LOG = $fakeBuildLog
            $escapedBuildScript = (Join-Path $fixtureRoot "build.ps1").Replace("'", "''")
            $escapedTestOutput = $testOutput.Replace("'", "''")
            $escapedFakeGoScript = $fakeGoScriptPath.Replace("'", "''")
            $probeCommand = @"
Set-Alias -Name go -Value '$escapedFakeGoScript' -Scope Local
`$env:GOFLAGS = '-tags=ambient_should_not_apply'
. '$escapedBuildScript' -TestStateIsolatedProduct -OutputDirectory '$escapedTestOutput'
Write-Output ('__GOFLAGS_AFTER__=' + `$env:GOFLAGS)
"@
            $probeOutput = @(& $pwsh -NoProfile -Command $probeCommand)
            if ($LASTEXITCODE -ne 0) {
                throw "test-state-isolated build probe failed with exit $LASTEXITCODE"
            }
        } finally {
            $env:PATH = $priorModePath
            $env:MCPHUB_FAKE_GO_LOG = $priorFakeLog
        }
        if ($probeOutput[-1] -ne "__GOFLAGS_AFTER__=-tags=ambient_should_not_apply") {
            throw "test-state-isolated build did not restore caller GOFLAGS: $($probeOutput[-1])"
        }
        $fakeGoCalls = @(Get-Content -LiteralPath $fakeBuildLog | ForEach-Object { $_ | ConvertFrom-Json })
        $buildCalls = @($fakeGoCalls | Where-Object { $_.argv[0] -eq "build" })
        if ($buildCalls.Count -ne 2 -or $buildCalls[0].argv[-1] -ne "./cmd/mcphub-launcher" -or $buildCalls[1].argv[-1] -ne "./cmd/mcphub") { throw "CUI must compile once before the GUI Product" }
        $buildArgv = @($buildCalls[1].argv)
        $tagIndexes = @(0..($buildArgv.Count - 1) | Where-Object { $buildArgv[$_] -eq "-tags" })
        if ($tagIndexes.Count -ne 1 -or $tagIndexes[0] + 1 -ge $buildArgv.Count -or
            $buildArgv[$tagIndexes[0] + 1] -ne "test_state_path_env") {
            throw "test-state-isolated build tag argv drift: $($buildArgv -join '|')"
        }
        if (@($buildCalls | Where-Object { [string]$_.goflags -ne "" }).Count -ne 0) {
            throw "test-state-isolated build inherited GOFLAGS=$($buildCalls[0].goflags)"
        }
        $compilePhaseCalls = @($fakeGoCalls | Where-Object {
            $_.argv[0] -eq "build" -or
            ($_.argv[0] -eq "run" -and $_.argv[1] -like "github.com/josephspurrier/goversioninfo/*")
        })
        if (@($compilePhaseCalls | Where-Object { [string]$_.goflags -ne "" }).Count -ne 0) {
            throw "test-state-isolated compile phase inherited ambient GOFLAGS"
        }
        $validatorCalls = @($fakeGoCalls | Where-Object {
            $_.argv[0] -eq "run" -and $_.argv[1] -eq "./tools/windows-product-validate"
        })
        $postBuildValidatorCalls = @($validatorCalls | Where-Object { $_.argv -notcontains "--encode-entry-comments" })
        if ($postBuildValidatorCalls.Count -ne 2 -or
            @($postBuildValidatorCalls | Where-Object { [string]$_.goflags -ne "-tags=ambient_should_not_apply" }).Count -ne 0) {
            throw "test-state-isolated build did not restore GOFLAGS before repository validation"
        }
        $cuiFlags = [string]$buildCalls[0].argv[[Array]::IndexOf([string[]]$buildCalls[0].argv, "-ldflags") + 1]
        $guiFlags = [string]$buildCalls[1].argv[[Array]::IndexOf([string[]]$buildCalls[1].argv, "-ldflags") + 1]
        $request = Get-Content -Raw -LiteralPath ($fakeBuildLog + ".comments-request.json") | ConvertFrom-Json
        $fakeEntryHash = (Get-FileHash -LiteralPath (Join-Path $testOutput "mcphub.exe") -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($request.build_id -notmatch '^[0-9a-f]{32}$' -or $request.launcher_sha256 -cne $fakeEntryHash -or $request.reverse_projection -cne "../mcphub.exe" -or
            $cuiFlags -notlike ("*-X main.publicEntrySetBuildID=" + $request.build_id + "*") -or
            $guiFlags -notlike ("*-X main.entrySetBuildID=" + $request.build_id + "*") -or
            $guiFlags -notlike ("*-X main.expectedCanonicalEntrySHA256=" + $fakeEntryHash + "*") -or
            $guiFlags.Contains("<actual-launcher-sha256>")) {
            throw ("Original CUI hash/BuildID did not reach the GUI and encoder; witness=" + ([ordered]@{
                predicates = [ordered]@{
                    buildIDValid = ($request.build_id -match '^[0-9a-f]{32}$')
                    launcherHashMatches = ($request.launcher_sha256 -ceq $fakeEntryHash)
                    reverseProjectionMatches = ($request.reverse_projection -ceq "../mcphub.exe")
                    cuiBuildIDMatches = ($cuiFlags -like ("*-X main.publicEntrySetBuildID=" + $request.build_id + "*"))
                    guiBuildIDMatches = ($guiFlags -like ("*-X main.entrySetBuildID=" + $request.build_id + "*"))
                    guiLauncherHashMatches = ($guiFlags -like ("*-X main.expectedCanonicalEntrySHA256=" + $fakeEntryHash + "*"))
                    guiPlaceholderAbsent = (-not $guiFlags.Contains("<actual-launcher-sha256>"))
                }
                request = [ordered]@{ build_id = $request.build_id; launcher_sha256 = $request.launcher_sha256; reverse_projection = $request.reverse_projection }
                fakeEntryHash = $fakeEntryHash
                cuiFlags = $cuiFlags
                guiFlags = $guiFlags
            } | ConvertTo-Json -Depth 4 -Compress))
        }
        $encoderCalls = @($validatorCalls | Where-Object { $_.argv -contains "--encode-entry-comments" })
        if ($encoderCalls.Count -ne 1 -or $cuiFlags.Contains("expectedCanonicalEntrySHA256") -or $buildCalls[0].argv -contains "-tags") {
            throw "Build topology contains a launcher hash cycle, extra launcher build, or tagged CUI"
        }
        & {
            $currentSource = Join-Path $fixtureRoot "current-source"
            $currentBuild = Join-Path $currentSource "build.ps1"
            $currentArchives = Join-Path $fixtureRoot "current-archives"
            $currentSnapshot = Join-Path $fixtureRoot "current-snapshot.json"
            $commandOutput = Join-Path $fixtureRoot "current-command"
            $stockOutput = Join-Path $fixtureRoot "current-stock"
            $refusedOutput = Join-Path $fixtureRoot "current-refused"
            $fixtureName = "windows-canonical-command-test-fixture.json"
            New-Item -ItemType Directory -Path $currentSource,$currentArchives | Out-Null
            New-Item -ItemType Directory -Path (Join-Path $currentSource "internal/cli") -Force | Out-Null
            Copy-Item -LiteralPath (Join-Path $fixtureRoot "cmd") -Destination $currentSource -Recurse
            Copy-Item -LiteralPath $buildScript,$contract -Destination $currentSource
            [IO.File]::WriteAllText($currentSnapshot, '{"fixture":"control-data-only"}')
            $currentInputs = @{
                CurrentWindowsPackage = $true
                WindowsTargetArch = "amd64"
                SourceSnapshotPath = $currentSnapshot
                RuntimeArchiveDirectory = $currentArchives
            }
            $tuple = @{ ReleaseVersion = $releaseVersion; ReleaseCommit = $releaseCommit; ReleaseBuildDate = $releaseBuildDate }
            $priorFlags = $env:GOFLAGS
            $priorLog = $env:MCPHUB_FAKE_GO_LOG
            $priorMissingMetadata = $env:MCPHUB_FAKE_MISSING_VERSIONINFO
            try {
                Set-Alias -Name go -Value $fakeGoScriptPath -Scope Local
                $env:GOFLAGS = "-mod=readonly"
                $env:MCPHUB_FAKE_GO_LOG = Join-Path $fixtureRoot "current-go.jsonl"
                $env:MCPHUB_FAKE_MISSING_VERSIONINFO = $null
                $metadataRefused = $false
                try {
                    & $currentBuild @currentInputs -CanonicalEntryCommandTestProduct -OutputDirectory $refusedOutput -PrintPlanJson | Out-Null
                } catch {
                    if ($_.Exception.Message -notlike "*requires ReleaseVersion, ReleaseCommit, and ReleaseBuildDate*") { throw }
                    $metadataRefused = $true
                }
                if (-not $metadataRefused -or (Test-Path -LiteralPath $refusedOutput) -or (Test-Path -LiteralPath $env:MCPHUB_FAKE_GO_LOG)) {
                    throw "current command Product must refuse a missing release tuple before invoking Go or writing output"
                }
                $stockPlan = (& $currentBuild @currentInputs @tuple -OutputDirectory $stockOutput -PrintPlanJson) | ConvertFrom-Json
                $commandPlan = (& $currentBuild @currentInputs @tuple -OutputDirectory $commandOutput -PrintPlanJson -CanonicalEntryCommandTestProduct) | ConvertFrom-Json
                $stockProduct = $stockPlan.artifacts | Where-Object { $_.role -ceq "product" }
                if ($stockPlan.testOnly -or $stockPlan.PSObject.Properties.Name -contains "canonicalCommandFixture" -or $stockProduct.source -cne "./cmd/mcphub" -or
                    -not $commandPlan.testOnly -or @($commandPlan.buildTags).Count -ne 0 -or
                    $commandPlan.canonicalCommandFixture -cne (Join-Path $commandOutput $fixtureName) -or
                    (Test-Path -LiteralPath $commandOutput) -or (Test-Path -LiteralPath $stockOutput)) {
                    throw "current command Product plan did not preserve the stock plan or isolate fixture issuance"
                }
                & $currentBuild @currentInputs @tuple -OutputDirectory $commandOutput -CanonicalEntryCommandTestProduct | Out-Null
                if ($LASTEXITCODE -ne 0) { throw "controlled current command Product build failed" }
                $calls = @(Get-Content -LiteralPath $env:MCPHUB_FAKE_GO_LOG | ForEach-Object { $_ | ConvertFrom-Json })
                $compileCalls = @($calls | Where-Object { $_.argv[0] -in @("build", "test") })
                if ($compileCalls.Count -ne 2 -or $compileCalls[0].argv[0] -cne "build" -or $compileCalls[0].argv[-1] -cne "./cmd/mcphub-launcher" -or
                    $compileCalls[1].argv[0] -cne "test" -or $compileCalls[1].argv -notcontains "-c" -or $compileCalls[1].argv[-1] -cne "./internal/cli" -or
                    $compileCalls[1].argv -contains "-tags" -or @($compileCalls | Where-Object { $_.goflags -cne "-mod=readonly" }).Count -ne 0) {
                    throw "current command Product must compile the ordinary launcher and one private CLI test executable in order"
                }
                $argvUsed = [string[]]$compileCalls[1].argv
                $flagsAt = [Array]::IndexOf($argvUsed, "-ldflags")
                $registryBase64 = [Convert]::ToBase64String([IO.File]::ReadAllBytes($contract))
                $requiredFlags = @("buildinfo.publisherSourceEpoch=$("a" * 64)", "buildinfo.version=$releaseVersion", "buildinfo.commit=$releaseCommit",
                    "buildinfo.date=$releaseBuildDate", "compiledWindowsProductRegistryBase64=$registryBase64", "-H windowsgui")
                if ($flagsAt -lt 0 -or @($requiredFlags | Where-Object { -not $argvUsed[$flagsAt + 1].Contains($_) }).Count -ne 0) {
                    throw "current command Product lost its Source, release metadata, registry, or GUI subsystem binding"
                }
                $issued = Get-Content -Raw -LiteralPath (Join-Path $commandOutput $fixtureName) | ConvertFrom-Json
                if ($issued.entry_set.source_epoch -cne ("a" * 64) -or $issued.entry_set.product_root -cne $commandOutput -or
                    $issued.entry_set.product_version -cne $releaseVersion -or $issued.entry_set.reverse_projection -cne "../mcphub.exe" -or
                    $issued.entry_set.build_id -notmatch '^[0-9a-f]{32}$' -or (Test-Path -LiteralPath (Join-Path $commandOutput "private-serena-runtime-product.json"))) {
                    throw "current command Product issued the wrong fixture"
                }
                $artifactFiles = @{
                    canonical_entry_sha256 = "mcphub.exe"
                    product_sha256 = "mcphub-product/mcphub.exe"
                    identity_sha256 = "mcphub-product/windows-product-identity.json"
                }
                foreach ($field in $artifactFiles.Keys) {
                    $actual = (Get-FileHash -LiteralPath (Join-Path $commandOutput $artifactFiles[$field]) -Algorithm SHA256).Hash.ToLowerInvariant()
                    if ($issued.entry_set.$field -cne $actual) { throw "current command Product fixture changed $field" }
                }
                $runtimeHash = (Get-FileHash -LiteralPath (Join-Path $commandOutput "mcphub-product/runtime-payload.json") -Algorithm SHA256).Hash.ToLowerInvariant()
                if ($issued.runtime_payload_sha256 -cne $runtimeHash) { throw "current command Product fixture lost its runtime payload hash" }

                $env:MCPHUB_FAKE_MISSING_VERSIONINFO = "1"
                $candidateRefusal = @(& $currentBuild @currentInputs @tuple -OutputDirectory $refusedOutput -CanonicalEntryCommandTestProduct 2>&1)
                $candidateExit = $LASTEXITCODE
                if ($candidateExit -ne 86 -or ($candidateRefusal -join "`n") -notlike "*VERSIONINFO missing*" -or
                    (Test-Path -LiteralPath (Join-Path $refusedOutput $fixtureName))) {
                    throw "current command Product must preserve validator refusal and leave no issued fixture (exit=$candidateExit)"
                }
                Write-Host "PASS: controlled V4 command fixture issued only after Product and entry-set checks, with release and VERSIONINFO refusals exercised."
            } finally {
                $env:GOFLAGS = $priorFlags
                $env:MCPHUB_FAKE_GO_LOG = $priorLog
                $env:MCPHUB_FAKE_MISSING_VERSIONINFO = $priorMissingMetadata
            }
        }
        $env:MCPHUB_FAKE_GOARCH = "arm64"
        $nativeArmJson = & $pwsh -NoProfile -File (Join-Path $fixtureRoot "build.ps1") -PrintPlanJson
        if ($LASTEXITCODE -ne 0) { throw "native arm64 plan failed" }
        $nativeArmPlan = $nativeArmJson | ConvertFrom-Json
        if ($nativeArmPlan.windowsTargetArch -ne "" -or ($nativeArmPlan.resourceGeneratorArgs -join "|") -ne "-64|-arm") {
            throw "omitted-target arm64 plan=$($nativeArmPlan.resourceGeneratorArgs -join '|')"
        }
        $env:MCPHUB_FAKE_GOARCH = "amd64"
        & $pwsh -NoProfile -File (Join-Path $fixtureRoot "build.ps1") -PrintPlanJson -WindowsTargetArch amd64 *> $null
        if ($LASTEXITCODE -eq 0) { throw "release plan accepted a missing release tuple" }
        & $pwsh -NoProfile -File (Join-Path $fixtureRoot "build.ps1") `
            -PrintPlanJson `
            -WindowsTargetArch amd64 `
            -ReleaseVersion $releaseVersion `
            -ReleaseCommit deadbeef `
            -ReleaseBuildDate $releaseBuildDate *> $null
        if ($LASTEXITCODE -eq 0) { throw "release plan accepted a short commit" }
        & $pwsh -NoProfile -File (Join-Path $fixtureRoot "build.ps1") `
            -PrintPlanJson `
            -ReleaseVersion $releaseVersion `
            -ReleaseCommit $releaseCommit `
            -ReleaseBuildDate $releaseBuildDate *> $null
        if ($LASTEXITCODE -eq 0) { throw "release plan accepted a tuple without WindowsTargetArch" }
        & $pwsh -NoProfile -File (Join-Path $fixtureRoot "build.ps1") `
            -WindowsTargetArch amd64 `
            -OutputDirectory "out" `
            -ReleaseVersion $releaseVersion `
            -ReleaseCommit $releaseCommit `
            -ReleaseBuildDate $releaseBuildDate *> $null
        if ($LASTEXITCODE -ne 93) { throw "failing resource generator exited $LASTEXITCODE, want 93" }
        if (Test-Path -LiteralPath (Join-Path $fixtureRoot "cmd/mcphub/zz_product_versioninfo.syso")) {
            throw "failing resource generation left a partial syso"
        }
        if (@(Get-ChildItem -LiteralPath (Join-Path $fixtureRoot ".scratch") -Directory -Filter "windows-versioninfo-*" -ErrorAction SilentlyContinue).Count -ne 0) {
            throw "failing resource generation left its scratch directory"
        }
    } finally {
        Pop-Location
    }
} finally {
    $env:PATH = $priorPath
    $env:MCPHUB_FAKE_GOARCH = $priorFakeArch
    Remove-Item -LiteralPath $fixtureRoot -Recurse -Force -ErrorAction SilentlyContinue
}

$plan = $json | ConvertFrom-Json

if ($plan.schemaVersion -ne 3) { throw "schemaVersion=$($plan.schemaVersion), want 3" }
if ($plan.artifacts.Count -ne 2) { throw "artifact count=$($plan.artifacts.Count), want 2" }

$expected = @(
    [pscustomobject]@{ role = "product"; filename = "mcphub-product/mcphub.exe"; source = "./cmd/mcphub"; subsystem = 2; productMetadata = $true; npmPayload = $true; npmBin = $false }
    [pscustomobject]@{ role = "launcher"; filename = "mcphub.exe"; source = "./cmd/mcphub-launcher"; subsystem = 3; productMetadata = $false; npmPayload = $true; npmBin = $false }
)

for ($i = 0; $i -lt $expected.Count; $i++) {
    $actual = $plan.artifacts[$i]
    $want = $expected[$i]
    foreach ($field in @("role", "filename", "source", "subsystem", "productMetadata", "npmPayload", "npmBin")) {
        if ($actual.$field -ne $want.$field) {
            throw "artifact[$i].$field=$($actual.$field), want $($want.$field)"
        }
    }
}

if ($plan.entrySetBuildID -notmatch '^[0-9a-f]{32}$' -or $plan.canonicalEntry.received -or
    $null -ne $plan.canonicalEntry.expectedCanonicalEntrySHA256 -or
    ($plan.canonicalEntry.buildOrder -join "|") -cne "launcher|product" -or
    $plan.canonicalEntry.reverseProjection -cne "../mcphub.exe") {
    throw "PrintPlan must expose one build ID and unreceived CUI digest"
}
if ($plan.artifacts[1].productMetadata -or $null -ne $plan.artifacts[1].versionInfo) {
    throw "CUI launcher must not receive Product VERSIONINFO"
}
$product = $plan.artifacts[0]
if ($product.ldflags -notmatch '(?:^| )-H windowsgui(?: |$)') { throw "product linker flags missing -H windowsgui: $($product.ldflags)" }

foreach ($metadata in @("version", "commit", "buildDate")) {
    if ($product.ldflags -notmatch "-X main\.$metadata=") {
        throw "product linker flags do not embed $($metadata): $($product.ldflags)"
    }
}

$wantVersionInfo = @{
    product = @{ InternalName = "mcphub"; OriginalFilename = "mcphub.exe"; SpecialBuild = "mcphub-role-v1;role=product" }
}
$planBuildDate = if ($plan.buildDate -is [datetime]) { $plan.buildDate.ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ") } else { [string]$plan.buildDate }
foreach ($artifact in @($product)) {
    $identity = $artifact.versionInfo
    if ($identity.ProductName -ne "mcp-local-hub" -or $identity.ProductVersion -ne $plan.version) {
        throw "$($artifact.role) VERSIONINFO product identity drift"
    }
    if ($identity.PrivateBuild -ne "mcphub-build-v1;commit=$($plan.commit);build_date=$planBuildDate") {
        throw "$($artifact.role) VERSIONINFO PrivateBuild drift: $($identity.PrivateBuild)"
    }
    foreach ($field in @("InternalName", "OriginalFilename", "SpecialBuild")) {
        if ($identity.$field -ne $wantVersionInfo[$artifact.role][$field]) {
            throw "$($artifact.role) VERSIONINFO ${field}=$($identity.$field), want $($wantVersionInfo[$artifact.role][$field])"
        }
    }
}

if ($plan.identityManifest.filename -ne "windows-product-identity.json" -or
    $plan.identityManifest.schema -ne "windows-product-identity-v1" -or
    $plan.identityManifest.output -ne "bin/windows-product-identity.json") {
    throw "identity manifest plan drift"
}
if (($plan.retiredOutputFiles -join "|") -ne "mcphub-windowless.exe|mcphub-pe-admit.exe") {
    throw "retired output cleanup drift: $($plan.retiredOutputFiles -join '|')"
}
$admissionArgs = @($plan.admissionCommand.argv | ForEach-Object {
    if ($_ -is [datetime]) { $_.ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ") } else { [string]$_ }
})
if ($plan.admissionCommand.executable -ne "go" -or
    ($admissionArgs -join "|") -ne
        "run|./tools/windows-product-validate|--candidate|bin/mcphub-product/mcphub.exe|--expected-version|$($plan.version)|--expected-commit|$($plan.commit)|--expected-build-date|$planBuildDate") {
    throw "product admission command drift: $($admissionArgs -join '|')"
}

foreach ($arch in @("amd64", "arm64")) {
    $releasePlan = $releasePlans[$arch]
    if ($releasePlan.windowsTargetArch -ne $arch) {
        throw "release target arch=$($releasePlan.windowsTargetArch), want $arch"
    }
    $wantGeneratorArgs = if ($arch -eq "arm64") { "-64|-arm" } else { "-64" }
    if (($releasePlan.resourceGeneratorArgs -join "|") -ne $wantGeneratorArgs) {
        throw "$arch resource generator args=$($releasePlan.resourceGeneratorArgs -join '|'), want $wantGeneratorArgs"
    }
    foreach ($artifact in @($releasePlan.artifacts | Where-Object productMetadata)) {
        if ($artifact.versionInfo.ProductVersion -ne $releaseVersion) {
            throw "$arch/$($artifact.role) release ProductVersion drift"
        }
        if ($artifact.versionInfo.PrivateBuild -ne "mcphub-build-v1;commit=$releaseCommit;build_date=$releaseBuildDate") {
            throw "$arch/$($artifact.role) release PrivateBuild drift: $($artifact.versionInfo.PrivateBuild)"
        }
    }
    $wantMachine = if ($arch -eq "arm64") { 0xaa64 } else { 0x8664 }
    if ($releasePlan.expectedMachine -ne $wantMachine) {
        throw "$arch expected machine=$($releasePlan.expectedMachine), want $wantMachine"
    }
}

$publishWorkflow = Get-Content -Raw -LiteralPath (Join-Path $repoRoot ".github/workflows/npm-publish.yml")
if ($publishWorkflow -notmatch "(?m)^\s*node-version:\s*'\d+\.\d+\.\d+'\s*$" -or
    $publishWorkflow -notmatch "(?m)^\s*package-manager-cache:\s*false\s*$") {
    throw "npm publish workflow must select a reproducible Node distribution with package-manager caching disabled"
}
if ($publishWorkflow -notmatch 'actions/setup-node@a0853c24544627f65ddf259abe73b1d18a591444' -or
    $publishWorkflow -notmatch "(?m)^\s*runs-on:\s*ubuntu-latest\s*$" -or
    $publishWorkflow -notmatch "(?m)^\s*id-token:\s*write(?:\s+#.*)?$") {
    throw "npm publish workflow must retain its pinned setup-node action, GitHub-hosted runner, and OIDC permission"
}
if ($publishWorkflow -match 'NPM_TOKEN|NODE_AUTH_TOKEN|_authToken|continue-on-error') {
    throw "npm publish workflow must have no long-lived publishing token or fail-open fallback"
}
if ($publishWorkflow -match "(?m)^\s*environment:\s*" -or
    $publishWorkflow -match 'npm\s+(?:install|i)\s+(?:--global|-g)\s+npm') {
    throw "npm publish workflow must not invent an environment binding or mutate the bundled npm toolchain"
}
$toolchainStepMarker = "      - name: Verify Trusted Publishing toolchain"
$publishStepMarker = "      - name: Publish platform packages, then the meta"
$toolchainStepStart = $publishWorkflow.IndexOf($toolchainStepMarker)
$publishStepStart = $publishWorkflow.IndexOf($publishStepMarker)
$nextStepAfterToolchain = if ($toolchainStepStart -ge 0) {
    $publishWorkflow.IndexOf("`n      - name:", $toolchainStepStart + $toolchainStepMarker.Length)
} else {
    -1
}
if ($toolchainStepStart -lt 0 -or $nextStepAfterToolchain -lt 0 -or
    $publishStepStart -lt 0 -or $toolchainStepStart -ge $publishStepStart) {
    throw "npm publish workflow must run the named Trusted Publishing toolchain gate before the publish step"
}
$toolchainStep = $publishWorkflow.Substring($toolchainStepStart, $nextStepAfterToolchain - $toolchainStepStart)
$toolchainProgramMatch = [regex]::Match($toolchainStep, '(?ms)^ {10}node - "\$NODE_VERSION" "\$NPM_VERSION" <<''NODE''\r?\n(?<program>.*?)^ {10}NODE[ \t]*\r?$')
if (-not $toolchainProgramMatch.Success -or
    $toolchainStep -notmatch '(?m)^ {10}NODE_VERSION="\$\(node --version\)" \|\| \{ echo "::error::could not read Node version"; exit 1; \}' -or
    $toolchainStep -notmatch '(?m)^ {10}NPM_VERSION="\$\(npm --version\)" \|\| \{ echo "::error::could not read npm version"; exit 1; \}') {
    throw "npm publish workflow must read actual Node/npm versions and fail closed through its minimum-version gate"
}
$toolchainProgram = [regex]::Replace($toolchainProgramMatch.Groups['program'].Value, '(?m)^ {10}', '')
$toolchainNode = Get-Command node -CommandType Application -ErrorAction Stop | Select-Object -First 1
function Test-PublishingToolchainGate {
    param([string[]]$Versions, [string]$ExpectedError = '')
    # Expected rejection diagnostics are captured; their nonzero exit remains required.
    $ErrorActionPreference = 'Continue'
    # JSON preserves empty arguments even under Windows PowerShell 5.1.
    $versionArguments = ConvertTo-Json -InputObject @($Versions) -Compress
    $testProgram = "process.argv = [process.argv[0], '-', ...$versionArguments];`n$toolchainProgram"
    $diagnostic = ($testProgram | & $toolchainNode.Source - 2>&1 | Out-String)
    $exitCode = $LASTEXITCODE
    if (($ExpectedError -eq '' -and $exitCode -ne 0) -or
        ($ExpectedError -ne '' -and ($exitCode -eq 0 -or $diagnostic -notmatch [regex]::Escape('::error::' + $ExpectedError)))) {
        throw "Trusted Publishing minimum-version gate returned an unexpected exit or diagnostic: $diagnostic"
    }
}
Test-PublishingToolchainGate -Versions @('v22.14.0', '11.5.1')
Test-PublishingToolchainGate -Versions @('v24.21.0', '11.19.0')
Test-PublishingToolchainGate -Versions @('v26.12.1', '11.11.0')
Test-PublishingToolchainGate -Versions @('v100.0.0', '100.0.0')
Test-PublishingToolchainGate -Versions @('v22.14.0+build.1', '11.5.2-beta.1')
foreach ($versions in @(@('v22.13.99', '11.5.1'), @('v22.9.0', '11.5.1'), @('v22.14.0-rc.1', '11.5.1'), @('v0.0.0', '11.5.1'))) {
    Test-PublishingToolchainGate -Versions $versions -ExpectedError 'Node 22.14.0 or newer is required'
}
foreach ($versions in @(@('v22.14.0', '11.5.0'), @('v22.14.0', '11.5.1-rc.1'), @('v22.14.0', '0.0.0'))) {
    Test-PublishingToolchainGate -Versions $versions -ExpectedError 'npm 11.5.1 or newer is required'
}
foreach ($value in @('', '22', '22.14', '022.14.0', '22.14.0-01', '22.14.0 trailing')) {
    Test-PublishingToolchainGate -Versions @($value, '11.5.1') -ExpectedError 'Node version is missing or malformed'
}
Test-PublishingToolchainGate -Versions @('v22.14.0', '') -ExpectedError 'npm version is missing or malformed'
Test-PublishingToolchainGate -Versions @() -ExpectedError 'Node version is missing or malformed'
Test-PublishingToolchainGate -Versions @('v22.14.0') -ExpectedError 'npm version is missing or malformed'
if ($publishWorkflow -notmatch "(?s)push:\s*\n\s*tags:\s*\n\s*- 'v\*\.\*\.\*'" -or
    $publishWorkflow -notmatch "(?s)workflow_dispatch:.+dry_run:.+default:\s*true" -or
    $publishWorkflow -notmatch "\^\[0-9\]\+\\\.\[0-9\]\+\\\.\[0-9\]\+" -or
    $publishWorkflow -notmatch 'case "\$V" in \*-\*\) TAG="--tag beta"' -or
    @([regex]::Matches($publishWorkflow, 'npm publish "\$(?:PLATFORM|META)_ARCHIVE" --provenance --access public')).Count -ne 2) {
    throw "npm publish workflow must preserve trigger, dry-run, semver, beta-tag, and provenance behavior"
}
$publishStep = $publishWorkflow.Substring($publishStepStart)
$platformPublish = [regex]::Match($publishStep, '(?m)^ {10}npm publish "\$PLATFORM_ARCHIVE" --provenance --access public \$TAG \$DRY[ \t]*\r?$')
$metaPublish = [regex]::Match($publishStep, '(?m)^ {10}npm publish "\$META_ARCHIVE" --provenance --access public \$TAG \$DRY[ \t]*\r?$')
$archiveChecks = [regex]::Match($publishStep, '(?m)^ {10}verify_archive "\$PLATFORM_ARCHIVE" "applicate2628-mcp-local-hub-win32-x64-\$V\.tgz" "\$PLATFORM_ARCHIVE_SHA256"\r?\n {10}verify_archive "\$META_ARCHIVE" "mcp-local-hub-\$V\.tgz" "\$META_ARCHIVE_SHA256"[ \t]*\r?$')
$metaChecks = [regex]::Matches($publishStep, '(?m)^ {10}verify_archive "\$META_ARCHIVE" "mcp-local-hub-\$V\.tgz" "\$META_ARCHIVE_SHA256"[ \t]*\r?$')
if ($publishStep -notmatch '(?m)^ {8}shell: bash[ \t]*\r?$' -or
    $publishStep -match '\|\|\s*true' -or -not $archiveChecks.Success -or
    -not $platformPublish.Success -or -not $metaPublish.Success -or
    $archiveChecks.Index -ge $platformPublish.Index -or $metaChecks.Count -ne 2 -or
    $metaChecks[1].Index -le $platformPublish.Index -or $metaChecks[1].Index -ge $metaPublish.Index) {
    throw "npm publish workflow must preflight both archives and recheck the pending meta after the platform publish"
}
if ($publishWorkflow -match [regex]::Escape("go generate ./cmd/mcphub")) {
    throw "npm publish workflow must not call the retired go:generate resource path"
}
if ($publishWorkflow -notmatch 'COMMIT="\$\(git rev-parse HEAD\)"') {
    throw "npm publish workflow must capture the full Windows release commit"
}
$packageSetStep = [regex]::Match($publishWorkflow, '(?ms)^ {6}- name: Set package versions \+ regenerate platform packages\r?\n.*?(?=^ {6}- name:|\z)').Value
$targetAdmissionPattern = '(?m)^ {10}TARGETS="\$\(node -e "process\.stdout\.write\(Object\.keys\(require\(''\./npm/lib/platform-binary''\)\.PACKAGE_BY_PLATFORM\)\.join\('' ''\)\)"\)"\r?\n {10}if \[ "\$TARGETS" != "win32-x64" \]; then\r?\n {12}echo "::error::[^"\r\n]*"; exit 1\r?\n {10}fi[ \t]*\r?$'
if ($packageSetStep -notmatch $targetAdmissionPattern) {
    throw "npm publish workflow must publish only the admitted Windows x64 catalog target"
}
$nativeBuildStep = [regex]::Match($publishWorkflow, '(?ms)^ {6}- name:[^\r\n]*\r?\n {8}id: native[ \t]*\r?\n.*?(?=^ {6}- name:|\z)').Value
$fetchPlan = [regex]::Match($nativeBuildStep, '(?m)^ {12}go run \./tools/windows-product-validate --runtime-fetch-plan \\\r?\n {14}--source-root "\$SOURCE_EXPORT" \\\r?\n {14}--source-snapshot "\$SOURCE_SNAPSHOT" \\\r?\n {14}--expected-source-epoch "\$SOURCE_EPOCH"\r?\n {10}\) > "\$RUNTIME_PLAN"[ \t]*\r?$')
$fetchProgram = $nativeBuildStep.IndexOf('RUNTIME_PLAN="$RUNTIME_PLAN" RUNTIME_ARCHIVES=')
$planEncoding = $nativeBuildStep.IndexOf("!raw.equals(Buffer.from(JSON.stringify(plan) + '\n'))")
$downloadLoop = $nativeBuildStep.IndexOf('for (const archive of archives) await download(archive);')
if (-not $fetchPlan.Success -or $fetchProgram -le $fetchPlan.Index -or
    $planEncoding -le $fetchProgram -or $downloadLoop -le $planEncoding) {
    throw "npm publish workflow must obtain and verify the compact runtime plan from the original prepared source before acquisition"
}
$directWindowsBuildPattern = '(?m)^ {10}\(\r?\n {12}cd "\$SOURCE_EXPORT"\r?\n {12}pwsh -NoProfile -File \./build\.ps1 \\\r?\n {14}-CurrentWindowsPackage \\\r?\n {14}-WindowsTargetArch amd64 \\\r?\n {14}-OutputDirectory "\$PLATFORM_STAGE/bin" \\\r?\n {14}-ReleaseVersion "\$V" \\\r?\n {14}-ReleaseCommit "\$COMMIT" \\\r?\n {14}-ReleaseBuildDate "\$DATE" \\\r?\n {14}-SourceSnapshotPath "\$SOURCE_SNAPSHOT" \\\r?\n {14}-RuntimeArchiveDirectory "\$RUNTIME_ARCHIVES"\r?\n {10}\)[ \t]*\r?$'
if ($nativeBuildStep -notmatch '(?m)^ {8}shell: bash[ \t]*\r?$' -or
    $nativeBuildStep -notmatch $directWindowsBuildPattern) {
    throw "npm publish workflow must run the snapshot-bound Windows V4 build as an unmasked Bash subshell"
}
$platformPackStep = [regex]::Match($publishWorkflow, '(?ms)^ {6}- name:[^\r\n]*\r?\n {8}id: platform_pack[ \t]*\r?\n.*?(?=^ {6}- name:|\z)').Value
$packValidationPattern = '(?m)^ {12}go run \./tools/windows-product-validate \\\r?\n {14}--candidate "\$PLATFORM_STAGE/bin/mcphub-product/mcphub\.exe" \\\r?\n {14}--helper "\$PLATFORM_STAGE/bin/mcphub\.exe" \\\r?\n {14}--expected-version "\$VERSION" \\\r?\n {14}--expected-commit "\$COMMIT" \\\r?\n {14}--expected-build-date "\$BUILD_DATE" \\\r?\n {14}--expected-source-epoch "\$SOURCE_EPOCH" \\\r?\n {14}--runtime-payload runtime-payload\.json \\\r?\n {14}--pack "\$ARCHIVE" \\\r?\n {14}--pack-source-root "\$SOURCE_EXPORT" \\\r?\n {14}--pack-source-snapshot "\$SOURCE_SNAPSHOT"[ \t]*\r?$'
if ($platformPackStep -notmatch $packValidationPattern -or $publishWorkflow -match 'mcphub-pe-admit') {
    throw "npm publish workflow must use the repository product validator on the actual Windows V4 archive and original prepared source"
}
$metaPackStep = [regex]::Match($publishWorkflow, '(?ms)^ {6}- name:[^\r\n]*\r?\n {8}id: meta_pack[ \t]*\r?\n.*?(?=^ {6}- name:|\z)').Value
$metaValidationPattern = '(?m)^ {12}go run \./tools/windows-product-validate --meta-pack "\$ARCHIVE" \\\r?\n {14}--pack-source-root "\$SOURCE_EXPORT" \\\r?\n {14}--pack-source-snapshot "\$SOURCE_SNAPSHOT" \\\r?\n {14}--expected-source-epoch "\$SOURCE_EPOCH" \\\r?\n {14}--expected-version "\$VERSION"\r?\n {10}\) > "\$PACK_OWNER/verification\.json"[ \t]*\r?$'
$metaEncoding = $metaPackStep.IndexOf("!raw.equals(Buffer.from(JSON.stringify(receipt) + '\n'))")
$metaDigest = $metaPackStep.IndexOf('process.stdout.write(receipt.archive_sha256)')
if ($metaPackStep -notmatch $metaValidationPattern -or $metaEncoding -lt 0 -or $metaDigest -le $metaEncoding) {
    throw "npm publish workflow must check the compact meta verifier receipt before forwarding its digest"
}

$encodingProbe = Join-Path $scratchRoot "windows-build-json-encoding-$PID-$([Guid]::NewGuid().ToString('N'))"
try {
    New-Item -ItemType Directory -Force -Path $encodingProbe | Out-Null
    $decoder = Join-Path $encodingProbe "decode.go"
    [IO.File]::WriteAllText($decoder, 'package main; import ("encoding/json"; "os"); func main(){ var v interface{}; b,_:=os.ReadFile(os.Args[1]); if json.Unmarshal(b,&v)!=nil { os.Exit(1) } }', (New-Object Text.UTF8Encoding($false)))
    $noBOM = Join-Path $encodingProbe "resource.json"
    & $windowsPowerShell -NoProfile -Command "[IO.File]::WriteAllText('$noBOM', '{""probe"":true}', (New-Object Text.UTF8Encoding(`$false)))"
    & $realGo run $decoder $noBOM
    if ($LASTEXITCODE -ne 0) { throw "Windows PowerShell no-BOM JSON failed Go decoder" }
    $bom = Join-Path $encodingProbe "old-bom.json"
    [IO.File]::WriteAllText($bom, '{"probe":true}', (New-Object Text.UTF8Encoding($true)))
    & $realGo run $decoder $bom *> $null
    if ($LASTEXITCODE -eq 0) { throw "Go JSON decoder accepted old UTF8 BOM fixture" }
} finally {
    Remove-Item -LiteralPath $encodingProbe -Recurse -Force -ErrorAction SilentlyContinue
}

function Get-PESubsystem([string]$Path) {
    $bytes = [IO.File]::ReadAllBytes($Path)
    $peOffset = [BitConverter]::ToInt32($bytes, 0x3c)
    return [BitConverter]::ToUInt16($bytes, $peOffset + 24 + 68)
}

$compileRoot = Join-Path $scratchRoot "windows-linker-probe-$PID-$([Guid]::NewGuid().ToString('N'))"
try {
    $source = "package main`nfunc main() {}`n"
    foreach ($name in @("a", "b")) {
        $dir = Join-Path $compileRoot $name
        New-Item -ItemType Directory -Force -Path $dir | Out-Null
        [IO.File]::WriteAllText((Join-Path $dir "main.go"), $source)
        & go build -trimpath -buildvcs=false -o (Join-Path $dir "cui.exe") (Join-Path $dir "main.go")
        if ($LASTEXITCODE -ne 0) { throw "CUI fixture build $name failed with exit $LASTEXITCODE" }
        & go build -trimpath -buildvcs=false -ldflags "-H windowsgui" -o (Join-Path $dir "gui.exe") (Join-Path $dir "main.go")
        if ($LASTEXITCODE -ne 0) { throw "GUI fixture build $name failed with exit $LASTEXITCODE" }
    }

    $cuiA = Join-Path $compileRoot "a\cui.exe"
    $cuiB = Join-Path $compileRoot "b\cui.exe"
    $guiA = Join-Path $compileRoot "a\gui.exe"
    $guiB = Join-Path $compileRoot "b\gui.exe"
    if ((Get-PESubsystem $cuiA) -ne 3) { throw "default Go linker output is not PE subsystem 3" }
    if ((Get-PESubsystem $guiA) -ne 2) { throw "-H windowsgui output is not PE subsystem 2" }
    $cuiHashA = (Get-FileHash -Algorithm SHA256 -LiteralPath $cuiA).Hash
    $cuiHashB = (Get-FileHash -Algorithm SHA256 -LiteralPath $cuiB).Hash
    $guiHashA = (Get-FileHash -Algorithm SHA256 -LiteralPath $guiA).Hash
    $guiHashB = (Get-FileHash -Algorithm SHA256 -LiteralPath $guiB).Hash
    if ($cuiHashA -ne $cuiHashB) { throw "CUI fixture hashes differ across workspace paths" }
    if ($guiHashA -ne $guiHashB) { throw "GUI fixture hashes differ across workspace paths" }
    Write-Output "PASS: linker flag delta observed (default subsystem=3; -H windowsgui subsystem=2); two-path hashes CUI=$cuiHashA GUI=$guiHashA."
} finally {
    Remove-Item -LiteralPath $compileRoot -Recurse -Force -ErrorAction SilentlyContinue
}

Write-Output "PASS: Windows build plan has one GUI-subsystem product, repository-only admission, and a non-executable identity manifest."
