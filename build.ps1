#Requires -Version 5.1
# Build script for mcp-local-hub on Windows.
#
# Produces the Windows product payload declared in
# windows-product-artifacts.json:
#   * mcphub.exe: the waiting CUI entry; mcphub-product/mcphub.exe: GUI Product.
#   * windows-product-identity.json: generated non-executable admitted identity.
# The product receives VERSIONINFO and linker metadata from one captured
# version/commit/build-date tuple.
#
# The build provides:
#   * Windows version resources embedded in the product executable.
#   * Build metadata (version, commit, build date) embedded via ldflags -X;
#     visible via `./mcphub.exe version`.
#   * Reproducible output via -trimpath.
#
# Prerequisites: Go 1.26+, git. Goversioninfo is pinned to v1.5.0 via
# `go run github.com/josephspurrier/goversioninfo/cmd/goversioninfo@v1.5.0`.
#
# Note on antivirus: unsigned Go binaries can trip Windows Defender's ML
# heuristic (Wacatac.B!ml and friends). If mcphub.exe disappears after build,
# add <repo-root> to Defender exclusions. See INSTALL.md.

param(
    [switch]$PrintPlanJson,
    [switch]$PrintIntegrationPublisherPlanJson,
    [switch]$PrepareCLIPrivatePreparationInputs,
    [ValidateSet("default", "test_state_path_env")]
    [string]$PrivateCLIPreparationLane = "default",
    [switch]$TestStateIsolatedProduct,
    [switch]$CurrentStateIsolatedTestProduct,
    [switch]$CanonicalEntryCommandTestProduct,
    [ValidateSet("amd64", "arm64")]
    [string]$WindowsTargetArch,
    [string]$OutputDirectory = "bin",
    [string]$ReleaseVersion,
    [string]$ReleaseCommit,
    [string]$ReleaseBuildDate,
    [string]$SourceSnapshotPath,
    [string]$RuntimeArchiveDirectory,
    [switch]$CurrentWindowsPackage
)

$ErrorActionPreference = "Stop"
$privateTestBuild = [bool]($TestStateIsolatedProduct -or $CurrentStateIsolatedTestProduct)

if ($PrintIntegrationPublisherPlanJson -and
    ($PrintPlanJson -or $privateTestBuild -or $CurrentWindowsPackage -or
     $PrepareCLIPrivatePreparationInputs -or $CanonicalEntryCommandTestProduct -or
     $PSBoundParameters.ContainsKey("PrivateCLIPreparationLane") -or $PSBoundParameters.ContainsKey("RuntimeArchiveDirectory") -or
     [string]::IsNullOrWhiteSpace($SourceSnapshotPath) -or
     [string]::IsNullOrWhiteSpace($WindowsTargetArch) -or
     -not $PSBoundParameters.ContainsKey("OutputDirectory") -or
     $OutputDirectory -notmatch '^(?:[A-Za-z]:[\\/]|\\\\[^\\/]+[\\/][^\\/]+(?:[\\/]|$))')) {
    throw "INTEGRATION_PUBLISHER_PLAN_INVALID: explicit Source, target, outside-Source output and exclusive mode required"
}

if ($PSBoundParameters.ContainsKey("PrivateCLIPreparationLane") -and -not $PrepareCLIPrivatePreparationInputs) {
    throw "PrivateCLIPreparationLane requires private preparation inputs"
}
if ($CurrentStateIsolatedTestProduct -and -not $CurrentWindowsPackage) {
    throw "CurrentStateIsolatedTestProduct requires CurrentWindowsPackage"
}
if ($PrepareCLIPrivatePreparationInputs) {
    if ($TestStateIsolatedProduct -or $CurrentStateIsolatedTestProduct -or $CurrentWindowsPackage -or $CanonicalEntryCommandTestProduct) {
        throw "Private CLI compiler inputs are a separate publisher-test role"
    }
    if (@("default", "test_state_path_env") -cnotcontains $PrivateCLIPreparationLane -or $WindowsTargetArch -cne "amd64") {
        throw "Private CLI inputs require the exact default/state lane and WindowsTargetArch amd64"
    }
    foreach ($operand in @("SourceSnapshotPath", "OutputDirectory")) {
        if (-not $PSBoundParameters.ContainsKey($operand) -or
            [string]$PSBoundParameters[$operand] -notmatch '^(?:[A-Za-z]:[\\/]|\\\\[^\\/]+[\\/][^\\/]+(?:[\\/]|$))') {
            throw "Private CLI inputs require an explicit absolute $operand"
        }
    }
}
if ($PrepareCLIPrivatePreparationInputs -or $CurrentStateIsolatedTestProduct) {
    if (-not [string]::IsNullOrWhiteSpace($env:GOFLAGS) -and $env:GOFLAGS -cne "-mod=readonly") {
        throw "Private current builds refuse ambient Go compiler overrides"
    }
    if (-not $PSBoundParameters.ContainsKey("OutputDirectory") -or
        $OutputDirectory -notmatch '^(?:[A-Za-z]:[\\/]|\\\\[^\\/]+[\\/][^\\/]+(?:[\\/]|$))') {
        throw "Private current builds require an explicit absolute output directory"
    }
    if (Test-Path -LiteralPath $OutputDirectory) {
        throw "Private current build output must be a fresh directory"
    }
}

if ($CurrentWindowsPackage) {
    if ($TestStateIsolatedProduct) {
        throw "CurrentWindowsPackage cannot be combined with TestStateIsolatedProduct"
    }
    if ($WindowsTargetArch -cne "amd64") {
        throw "CurrentWindowsPackage requires WindowsTargetArch amd64"
    }
    # Validate operand paths on the build host, independent of the PE target.
    $windowsBuildHost = [Environment]::OSVersion.Platform -eq [PlatformID]::Win32NT
    foreach ($pathOperand in @("SourceSnapshotPath", "RuntimeArchiveDirectory")) {
        $inputPath = [string]$PSBoundParameters[$pathOperand]
        if (-not [IO.Path]::IsPathRooted($inputPath) -or
            ($windowsBuildHost -and $inputPath -notmatch '^(?:[A-Za-z]:[\\/]|[\\/]{2}[^\\/]+[\\/][^\\/]+(?:[\\/]|$))')) {
            throw "CurrentWindowsPackage requires an explicit absolute $pathOperand"
        }
    }
    $SourceSnapshotPath = [IO.Path]::GetFullPath($SourceSnapshotPath)
    $RuntimeArchiveDirectory = [IO.Path]::GetFullPath($RuntimeArchiveDirectory)
    $snapshotInput = Get-Item -LiteralPath $SourceSnapshotPath -Force
    $archiveInput = Get-Item -LiteralPath $RuntimeArchiveDirectory -Force
    if ($snapshotInput.PSIsContainer -or -not $archiveInput.PSIsContainer -or
        (($snapshotInput.Attributes -bor $archiveInput.Attributes) -band [IO.FileAttributes]::ReparsePoint)) {
        throw "CurrentWindowsPackage requires an ordinary source snapshot file and runtime archive directory"
    }
} elseif ($PSBoundParameters.ContainsKey("RuntimeArchiveDirectory")) {
    throw "RuntimeArchiveDirectory requires CurrentWindowsPackage"
}

$version = "0.4.66"
try { $commit = (git -C $PSScriptRoot rev-parse HEAD 2>$null) } catch { $commit = "unknown" }
if ([string]::IsNullOrWhiteSpace($commit)) { $commit = "unknown" }
$buildDate = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
$releaseTupleSupplied = -not [string]::IsNullOrWhiteSpace($ReleaseVersion) -or
    -not [string]::IsNullOrWhiteSpace($ReleaseCommit) -or
    -not [string]::IsNullOrWhiteSpace($ReleaseBuildDate)
if ($CanonicalEntryCommandTestProduct -and -not $TestStateIsolatedProduct) {
    throw "CanonicalEntryCommandTestProduct requires TestStateIsolatedProduct"
}
if ($TestStateIsolatedProduct -and $releaseTupleSupplied) {
    throw "TestStateIsolatedProduct does not accept release metadata"
}
if ($TestStateIsolatedProduct) {
    if (-not $PSBoundParameters.ContainsKey("OutputDirectory")) {
        throw "TestStateIsolatedProduct requires an explicit absolute OutputDirectory beneath .scratch"
    }
    if ($OutputDirectory -notmatch '^(?:[A-Za-z]:[\\/]|\\\\[^\\/]+[\\/][^\\/]+(?:[\\/]|$))') {
        throw "TestStateIsolatedProduct OutputDirectory must be absolute"
    }
    $testScratchRoot = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot ".scratch")).TrimEnd(
        [IO.Path]::DirectorySeparatorChar,
        [IO.Path]::AltDirectorySeparatorChar)
    $testOutputDirectory = [IO.Path]::GetFullPath($OutputDirectory).TrimEnd(
        [IO.Path]::DirectorySeparatorChar,
        [IO.Path]::AltDirectorySeparatorChar)
    $testScratchPrefix = $testScratchRoot + [IO.Path]::DirectorySeparatorChar
    if (-not $testOutputDirectory.StartsWith(
        $testScratchPrefix,
        [StringComparison]::OrdinalIgnoreCase)) {
        throw "TestStateIsolatedProduct OutputDirectory must be strictly beneath $testScratchRoot"
    }
    $OutputDirectory = $testOutputDirectory
    if (Test-Path -LiteralPath $OutputDirectory) {
        throw "TestStateIsolatedProduct output must be a fresh directory"
    }
}
if ([string]::IsNullOrWhiteSpace($WindowsTargetArch) -and $releaseTupleSupplied) {
    throw "ReleaseVersion, ReleaseCommit, and ReleaseBuildDate require WindowsTargetArch"
}
if (-not [string]::IsNullOrWhiteSpace($WindowsTargetArch)) {
    if ([string]::IsNullOrWhiteSpace($ReleaseVersion) -or
        [string]::IsNullOrWhiteSpace($ReleaseCommit) -or
        [string]::IsNullOrWhiteSpace($ReleaseBuildDate)) {
        throw "WindowsTargetArch requires ReleaseVersion, ReleaseCommit, and ReleaseBuildDate"
    }
    if ($ReleaseCommit -notmatch '^[0-9a-f]{40}$') {
        throw "ReleaseCommit must be the full lowercase 40-hex Git commit"
    }
    if ($ReleaseBuildDate -notmatch '^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$') {
        throw "ReleaseBuildDate must use strict UTC-seconds format"
    }
    try {
        $parsedBuildDate = [datetime]::ParseExact(
            $ReleaseBuildDate,
            "yyyy-MM-ddTHH:mm:ssZ",
            [Globalization.CultureInfo]::InvariantCulture,
            [Globalization.DateTimeStyles]::AssumeUniversal)
    } catch {
        throw "ReleaseBuildDate must be a real strict UTC-seconds timestamp"
    }
    if ($parsedBuildDate.ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ") -ne $ReleaseBuildDate) {
        throw "ReleaseBuildDate must be canonical UTC"
    }
    $version = $ReleaseVersion
    $commit = $ReleaseCommit
    $buildDate = $ReleaseBuildDate
}
$versionCore = $version.Split('-', 2)[0].Split('+', 2)[0].Split('.')
if ($versionCore.Count -ne 3 -or @($versionCore | Where-Object { $_ -notmatch '^(0|[1-9][0-9]*)$' }).Count -ne 0) {
    throw "product version must have a three-component SemVer core: $version"
}

$outDir = $OutputDirectory
$publisherSource = $null
function Get-VerifiedPublisherSourceInput {
    # Root's full Source/table/helper preflight precedes this helper compilation.
    # This script selects no source files and never serializes the epoch body.
    Push-Location -LiteralPath $PSScriptRoot
    try {
        $rows = @(& go run ./tools/windows-product-validate --source-snapshot $SourceSnapshotPath --source-root $PSScriptRoot)
        if ($LASTEXITCODE -ne 0 -or $rows.Count -ne 1) { throw "PUBLISHER_SOURCE_TABLE_INVALID: verifier failed" }
        $row = $rows[0] | ConvertFrom-Json
        if ($row.schema -cne "windows-publisher-source-input-v1" -or
            [string]$row.source_epoch -cnotmatch '^[0-9a-f]{64}$' -or
            [string]$row.source_snapshot_sha256 -cnotmatch '^[0-9a-f]{64}$' -or
            [int]$row.file_count -le 0) { throw "PUBLISHER_SOURCE_TABLE_INVALID: verifier output" }
        return $row
    } finally { Pop-Location }
}
if (-not [string]::IsNullOrEmpty($SourceSnapshotPath)) {
    if ($TestStateIsolatedProduct) { throw "PUBLISHER_SOURCE_TABLE_INVALID: test product cannot issue prepared source" }
    $SourceSnapshotPath = [IO.Path]::GetFullPath($SourceSnapshotPath)
    $sourcePrefix = [IO.Path]::GetFullPath($PSScriptRoot).TrimEnd([IO.Path]::DirectorySeparatorChar) + [IO.Path]::DirectorySeparatorChar
    $outputAbsolute = [IO.Path]::GetFullPath($outDir)
    if ($outputAbsolute.StartsWith($sourcePrefix, [StringComparison]::OrdinalIgnoreCase) -or [string]::Equals($outputAbsolute.TrimEnd([IO.Path]::DirectorySeparatorChar), $sourcePrefix.TrimEnd([IO.Path]::DirectorySeparatorChar), [StringComparison]::OrdinalIgnoreCase)) {
        throw "PUBLISHER_SOURCE_TABLE_INVALID: output must be outside Source"
    }
    $publisherSource = Get-VerifiedPublisherSourceInput
}
if ($PrintIntegrationPublisherPlanJson) {
    # This distinct plan supplies resource/linker inputs to the literal Go-test
    # compilation. It builds no Product, creates no namespace and grants no
    # native-image authority. The actual image is admitted by the separate
    # integration reader after that original compilation.
    $integrationPurpose = "serena-integration-v1"
    $integrationRole = "integration-publisher"
    $integrationConfig = Get-Content -Raw -Encoding UTF8 -LiteralPath (Join-Path $PSScriptRoot "cmd/mcphub/versioninfo.json") | ConvertFrom-Json
    $integrationComments = [string]$integrationConfig.StringFileInfo.Comments
    if ($integrationComments.Contains("mcphub-source-v1;sha256=") -or
        $integrationComments.ToUpperInvariant().Contains("MCPHUB-CANONICAL-ENTRY-")) {
        throw "INTEGRATION_PUBLISHER_PLAN_INVALID: source or canonical-entry marker already present"
    }
    $integrationResourceArgs = @("-64")
    if ($WindowsTargetArch -eq "arm64") { $integrationResourceArgs += "-arm" }
    $integrationVersionInfo = [ordered]@{
        ProductName = "mcp-local-hub"
        ProductVersion = $version
        PrivateBuild = "mcphub-build-v1;commit=$commit;build_date=$buildDate"
        SpecialBuild = "mcphub-role-v1;role=$integrationRole"
        InternalName = "mcphub-integration-publisher"
        OriginalFilename = "mcphub-integration-publisher.exe"
        Comments = $integrationComments + [char]10 + "mcphub-source-v1;sha256=$($publisherSource.source_epoch)"
    }
    $integrationConfig.IconPath = Join-Path $PSScriptRoot "cmd/mcphub/mcphub.ico"
    foreach ($integrationVersionField in @("FileVersion", "ProductVersion")) {
        $integrationConfig.FixedFileInfo.($integrationVersionField).Major = [int]$versionCore[0]
        $integrationConfig.FixedFileInfo.($integrationVersionField).Minor = [int]$versionCore[1]
        $integrationConfig.FixedFileInfo.($integrationVersionField).Patch = [int]$versionCore[2]
        $integrationConfig.FixedFileInfo.($integrationVersionField).Build = 0
    }
    $integrationConfig.StringFileInfo.FileVersion = "$($versionCore[0]).$($versionCore[1]).$($versionCore[2]).0"
    foreach ($integrationEntry in $integrationVersionInfo.GetEnumerator()) {
        if ($integrationConfig.StringFileInfo.PSObject.Properties.Name -contains $integrationEntry.Key) {
            $integrationConfig.StringFileInfo.($integrationEntry.Key) = $integrationEntry.Value
        } else {
            $integrationConfig.StringFileInfo | Add-Member -NotePropertyName $integrationEntry.Key -NotePropertyValue $integrationEntry.Value
        }
    }
    [ordered]@{
        schema = "windows-integration-publisher-plan-v1"
        purpose = $integrationPurpose
        role = $integrationRole
        testOnly = $true
        version = $version
        commit = $commit
        buildDate = $buildDate
        windowsTargetArch = $WindowsTargetArch
        expectedMachine = $(if ($WindowsTargetArch -eq "arm64") { 0xaa64 } else { 0x8664 })
        subsystem = 3
        publisherSource = [ordered]@{
            source_epoch = [string]$publisherSource.source_epoch
            source_snapshot_sha256 = [string]$publisherSource.source_snapshot_sha256
            file_count = [int]$publisherSource.file_count
        }
        linkerFlags = @(
            "-s", "-w",
            "-X=mcp-local-hub/internal/buildinfo.version=$version",
            "-X=mcp-local-hub/internal/buildinfo.commit=$commit",
            "-X=mcp-local-hub/internal/buildinfo.date=$buildDate",
            "-X=mcp-local-hub/internal/buildinfo.publisherSourceEpoch=$($publisherSource.source_epoch)",
            "-X=mcp-local-hub/internal/buildinfo.publisherSourcePurpose=$integrationPurpose"
        )
        resourceGenerator = "github.com/josephspurrier/goversioninfo/cmd/goversioninfo@v1.5.0"
        resourceGeneratorArgs = $integrationResourceArgs
        resourceOutput = Join-Path ([IO.Path]::GetFullPath($outDir)) "integration-publisher.syso"
        versionInfo = $integrationVersionInfo
        resourceConfig = $integrationConfig
        nativeImageQualified = $false
        namespaceAdmitted = $false
    } | ConvertTo-Json -Depth 6
    exit 0
}
$contractPath = Join-Path $PSScriptRoot "windows-product-artifacts.json"
$contractBytes = [IO.File]::ReadAllBytes($contractPath)
$contract = [Text.UTF8Encoding]::new($false, $true).GetString($contractBytes) | ConvertFrom-Json
$registryProducts = @($contract.artifacts | Where-Object { $_.role -ceq "product" })
$registryLaunchers = @($contract.artifacts | Where-Object { $_.role -ceq "launcher" })
if (($contract.schemaVersion -ne 3 -and $contract.schemaVersion -ne 4) -or @($contract.artifacts).Count -ne 2 -or
    $registryProducts.Count -ne 1 -or $registryLaunchers.Count -ne 1 -or
    $registryProducts[0].filename -cne "mcphub-product/mcphub.exe" -or
    $registryProducts[0].source -cne "./cmd/mcphub" -or $registryProducts[0].subsystem -ne 2 -or
    -not $registryProducts[0].productMetadata -or -not $registryProducts[0].npmPayload -or $registryProducts[0].npmBin -or
    $registryLaunchers[0].filename -cne "mcphub.exe" -or
    $registryLaunchers[0].source -cne "./cmd/mcphub-launcher" -or $registryLaunchers[0].subsystem -ne 3 -or
    $registryLaunchers[0].productMetadata -or -not $registryLaunchers[0].npmPayload -or $registryLaunchers[0].npmBin -or
    ($contract.schemaVersion -eq 3 -and $contract.identityManifest.schema -cne "windows-product-identity-v1") -or
    ($contract.schemaVersion -eq 4 -and $contract.identityManifest.schema -cne "windows-product-identity-v2") -or
    $contract.identityManifest.filename -cne "windows-product-identity.json") {
    throw "Windows registry requires its explicit schema3/V1 or schema4/V2 CUI entry and nested GUI Product"
}
if ($contract.schemaVersion -eq 3 -and $contract.PSObject.Properties.Name -ccontains "runtimePayload") {
    throw "Windows schema3 registry cannot contain a current runtime extension"
}
function New-WindowsVersionResourceConfiguration {
    param([Collections.IDictionary]$VersionInfo)
    $templatePath = Join-Path $PSScriptRoot "cmd/mcphub/versioninfo.json"
    $config = Get-Content -Raw -LiteralPath $templatePath | ConvertFrom-Json
    $config.IconPath = (Join-Path $PSScriptRoot "cmd/mcphub/mcphub.ico")
    $config.FixedFileInfo.FileVersion.Major = [int]$versionCore[0]
    $config.FixedFileInfo.FileVersion.Minor = [int]$versionCore[1]
    $config.FixedFileInfo.FileVersion.Patch = [int]$versionCore[2]
    $config.FixedFileInfo.FileVersion.Build = 0
    $config.FixedFileInfo.ProductVersion.Major = [int]$versionCore[0]
    $config.FixedFileInfo.ProductVersion.Minor = [int]$versionCore[1]
    $config.FixedFileInfo.ProductVersion.Patch = [int]$versionCore[2]
    $config.FixedFileInfo.ProductVersion.Build = 0
    $config.StringFileInfo.FileVersion = "$($versionCore[0]).$($versionCore[1]).$($versionCore[2]).0"
    foreach ($entry in $VersionInfo.GetEnumerator()) {
        if ($config.StringFileInfo.PSObject.Properties.Name -contains $entry.Key) {
            $config.StringFileInfo.($entry.Key) = $entry.Value
        } else {
            $config.StringFileInfo | Add-Member -NotePropertyName $entry.Key -NotePropertyValue $entry.Value
        }
    }
    return $config
}
$entrySetBuildID = [Guid]::NewGuid().ToString("N")
$productRelativePath = [string]$registryProducts[0].filename
$entryRelativePath = [string]$registryLaunchers[0].filename
$canonicalEntryReverseProjection = "../" + $entryRelativePath
$unreceivedEntryHash = "<actual-launcher-sha256>"
$templateComments = [string](Get-Content -Raw -Encoding UTF8 -LiteralPath (Join-Path $PSScriptRoot "cmd/mcphub/versioninfo.json") | ConvertFrom-Json).StringFileInfo.Comments
# The same executable roles serve the separate explicit output domains.
# Only the current package receives compiled V4 and staged-runtime evidence.
$bundleBuild = [bool]$CurrentWindowsPackage
$runtimePlan = $null
$compiledWindowsProductRegistryBase64 = $null
if ($bundleBuild -or $PrepareCLIPrivatePreparationInputs) {
    if ($contract.schemaVersion -ne 4 -or $null -eq $publisherSource -or
        $contract.runtimePayload.schema -cne "hub-runtime-payload-v1" -or
        $contract.runtimePayload.filename -cne "mcphub-product/runtime-payload.json" -or
        (@($contract.runtimePayload.releaseDescriptors) -join ',') -cne "runtimes/python/release.yaml,runtimes/uv/release.yaml") {
        throw "Current Product and private CLI inputs require the prepared Windows V4 runtime registry"
    }
    $compiledWindowsProductRegistryBase64 = [Convert]::ToBase64String($contractBytes)
}
if ($bundleBuild) {
    $runtimeProductDirectory = [IO.Path]::GetDirectoryName($productRelativePath)
    $runtimeOutput = [IO.Path]::GetFullPath((Join-Path $outDir $runtimeProductDirectory))
    $runtimeRelativePath = [IO.Path]::GetFileName([string]$contract.runtimePayload.filename)
    $runtimePlan = [ordered]@{
        schema = "hub-runtime-payload-v1"
        filename = $runtimeRelativePath
        output = (Join-Path $runtimeOutput $runtimeRelativePath)
        releaseDescriptors = @($contract.runtimePayload.releaseDescriptors)
        stageCommand = [ordered]@{
            executable = "go"
            argv = @("run", "./tools/windows-product-validate", "--stage-runtime",
                "--source-root", $PSScriptRoot, "--source-snapshot", $SourceSnapshotPath,
                "--runtime-output", $runtimeOutput, "--runtime-archives", $RuntimeArchiveDirectory)
        }
    }
    if ($PrintPlanJson) {
        $runtimePlan.precompileStagingRequired = $true
    } else {
        # The Stage owner receives both pinned local archives and prepared
        # source before authorizing creation of its own output directory.
        Push-Location -LiteralPath $PSScriptRoot
        try {
            $runtimeStageArgs = @($runtimePlan.stageCommand.argv)
            $runtimeRows = @(& go @runtimeStageArgs)
            if ($LASTEXITCODE -ne 0) { throw "RUNTIME_STAGING_FAILED: exit=$LASTEXITCODE" }
            if ($runtimeRows.Count -ne 1) { throw "RUNTIME_STAGING_RESULT_INVALID" }
            $runtimeResult = [string]$runtimeRows[0] | ConvertFrom-Json
            if ($runtimeResult.schema -cne "hub-runtime-staging-v1" -or
                [string]$runtimeResult.runtime_payload_sha256 -cnotmatch '^[0-9a-f]{64}$' -or
                [int]$runtimeResult.file_count -le 0) { throw "RUNTIME_STAGING_RESULT_INVALID" }
            $runtimePayloadSHA256 = [string]$runtimeResult.runtime_payload_sha256
            if ((Get-FileHash -LiteralPath $runtimePlan.output -Algorithm SHA256).Hash.ToLowerInvariant() -cne $runtimePayloadSHA256) {
                throw "RUNTIME_STAGING_RESULT_INVALID: original index digest differs from the Stage receipt"
            }
            $runtimePlan.sha256 = $runtimePayloadSHA256
        } finally { Pop-Location }
    }
}

$canonicalCommandTestPackage = "./internal/cli"
$canonicalCommandFixtureName = "windows-canonical-command-test-fixture.json"
$artifacts = @(
    foreach ($artifact in $contract.artifacts) {
        if ($artifact.subsystem -notin @(2, 3)) {
            throw "unsupported PE subsystem $($artifact.subsystem) for role $($artifact.role)"
        }
        $flags = @()
        $artifactSource = [string]$artifact.source
        if ($CanonicalEntryCommandTestProduct -and $artifact.role -ceq "product") {
            $artifactSource = $canonicalCommandTestPackage
        }
        if ($artifact.role -eq "product" -and -not $CanonicalEntryCommandTestProduct) {
            $flags += "-X main.version=$version"
            $flags += "-X main.commit=$commit"
            $flags += "-X main.buildDate=$buildDate"
            if ($null -ne $publisherSource) {
                $flags += "-X mcp-local-hub/internal/buildinfo.publisherSourceEpoch=$($publisherSource.source_epoch)"
            }
        }
        if ($artifact.role -ceq "launcher") {
            $flags += "-X main.productRelativePath=$productRelativePath"
            $flags += "-X main.publicEntrySetBuildID=$entrySetBuildID"
        } elseif ($artifact.role -ceq "product" -and -not $CanonicalEntryCommandTestProduct) {
            $flags += "-X main.entrySetBuildID=$entrySetBuildID"
            $flags += "-X main.expectedCanonicalEntrySHA256=$unreceivedEntryHash"
            $flags += "-X main.canonicalEntryReverseProjection=$canonicalEntryReverseProjection"
        }
        if ($bundleBuild) {
            $flags += "-X mcp-local-hub/internal/binaryadmission.compiledWindowsProductRegistryBase64=$compiledWindowsProductRegistryBase64"
        }
        if ($artifact.subsystem -eq 2) {
            $flags += "-H windowsgui"
        }
        $versionInfo = $null
        if ($artifact.productMetadata) {
            $versionInfo = [ordered]@{
                ProductName = "mcp-local-hub"
                ProductVersion = $version
                PrivateBuild = "mcphub-build-v1;commit=$commit;build_date=$buildDate"
                SpecialBuild = "mcphub-role-v1;role=$($artifact.role)"
                InternalName = "mcphub"
                OriginalFilename = [IO.Path]::GetFileName([string]$artifact.filename)
                Comments = $templateComments
            }
            if ($null -ne $publisherSource) {
                $originalComments = [string](Get-Content -Raw -Encoding UTF8 -LiteralPath (Join-Path $PSScriptRoot "cmd/mcphub/versioninfo.json") | ConvertFrom-Json).StringFileInfo.Comments
                if ($originalComments.Contains("mcphub-source-v1;sha256=")) { throw "PUBLISHER_SOURCE_TABLE_INVALID: template already stamped" }
                $versionInfo.Comments = $originalComments + [char]10 + "mcphub-source-v1;sha256=$($publisherSource.source_epoch)"
                if ($bundleBuild) {
                    if ($originalComments.Contains("mcphub-runtime-")) { throw "RUNTIME_BUILD_TEMPLATE_ALREADY_MARKED" }
                    $markerDigest = if ($PrintPlanJson) { "<precompile-runtime-payload-sha256>" } else { $runtimePayloadSHA256 }
                    $versionInfo.Comments += [char]10 + "mcphub-runtime-v1;sha256=$markerDigest"
                }
            }
        }
        $artifactOutput = "$outDir/$($artifact.filename)"
        if ($bundleBuild) {
            # Current validation receives the actual fully qualified native path
            # for each executable, shared by all its artifact/validator consumers.
            $artifactOutput = [IO.Path]::GetFullPath([IO.Path]::Combine($outputAbsolute, [string]$artifact.filename))
        }
        [ordered]@{
            role = [string]$artifact.role
            filename = [string]$artifact.filename
            source = $artifactSource
            subsystem = [int]$artifact.subsystem
            productMetadata = [bool]$artifact.productMetadata
            npmPayload = [bool]$artifact.npmPayload
            npmBin = [bool]$artifact.npmBin
            ldflags = ($flags -join " ")
            versionInfo = $versionInfo
            output = $artifactOutput
        }
    }
)

$productArtifacts = @($artifacts | Where-Object productMetadata)
$launcherArtifacts = @($artifacts | Where-Object { $_.role -ceq "launcher" })
$orderedArtifacts = @($launcherArtifacts) + @($productArtifacts)
if ($productArtifacts.Count -ne 1 -or $productArtifacts[0].role -ne "product" -or
    $productArtifacts[0].subsystem -ne 2 -or $productArtifacts[0].npmBin) {
    throw "Windows artifact contract must declare one GUI product with no platform-package bin owner"
}
$effectiveWindowsTargetArch = $WindowsTargetArch
if ([string]::IsNullOrWhiteSpace($effectiveWindowsTargetArch)) {
    $effectiveWindowsTargetArch = (& go env GOARCH).Trim()
}
if ($effectiveWindowsTargetArch -notin @("amd64", "arm64")) {
    throw "Windows build target must resolve to amd64 or arm64, got $effectiveWindowsTargetArch"
}
$expectedMachine = if ($effectiveWindowsTargetArch -eq "arm64") { 0xaa64 } else { 0x8664 }
$resourceGeneratorArgs = @("-64")
if ($effectiveWindowsTargetArch -eq "arm64") {
    $resourceGeneratorArgs += "-arm"
}
if ($PrepareCLIPrivatePreparationInputs) {
    # Restore the original explicit compiler-DATA producer. Actual image,
    # publisher, namespace and native admission remain receiving operations.
    $inputDirectory = [IO.Path]::GetFullPath($outDir)
    $inputParent = Get-Item -LiteralPath (Split-Path -Parent $inputDirectory) -Force -ErrorAction Stop
    if (-not $inputParent.PSIsContainer -or ($inputParent.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
        throw "Private CLI input parent must be an ordinary directory"
    }
    $testVersionInfo = [ordered]@{}
    foreach ($entry in $productArtifacts[0].versionInfo.GetEnumerator()) { $testVersionInfo[$entry.Key] = $entry.Value }
    $testVersionInfo.SpecialBuild = "mcphub-role-v1;role=publisher-test"
    $testVersionInfo.InternalName = "mcphub-cli-publisher-test"
    $testVersionInfo.OriginalFilename = "cli.test.exe"
    $privateCLIInputTags = @()
    if ($PrivateCLIPreparationLane -ceq "test_state_path_env") { $privateCLIInputTags = @("test_state_path_env") }
    $testFlags = @("-H windowsgui",
        "-X mcp-local-hub/internal/buildinfo.version=$version",
        "-X mcp-local-hub/internal/buildinfo.commit=$commit",
        "-X mcp-local-hub/internal/buildinfo.date=$buildDate",
        "-X mcp-local-hub/internal/buildinfo.publisherSourceEpoch=$($publisherSource.source_epoch)",
        "-X mcp-local-hub/internal/binaryadmission.compiledWindowsProductRegistryBase64=$compiledWindowsProductRegistryBase64") -join " "
    $inputData = [ordered]@{
        schema = "windows-cli-publisher-test-inputs-v1"
        purpose = "private-serena-migration-integration"
        prepared = $false
        sourceRoot = [IO.Path]::GetFullPath($PSScriptRoot)
        sourceSnapshotPath = $SourceSnapshotPath
        publisherSource = [ordered]@{
            source_epoch = [string]$publisherSource.source_epoch
            source_snapshot_sha256 = [string]$publisherSource.source_snapshot_sha256
            file_count = [int]$publisherSource.file_count
        }
        package = "./internal/cli"
        goEntrypoint = "mcp-local-hub/internal/cli.test"
        role = "publisher-test"
        subsystem = 2
        machine = $expectedMachine
        windowsTargetArch = $effectiveWindowsTargetArch
        version = $version
        commit = $commit
        buildDate = $buildDate
        buildTags = @($privateCLIInputTags)
        ldflags = $testFlags
        stagedResource = "internal/cli/zz_publisher_test_versioninfo.syso"
        resourcePath = Join-Path $inputDirectory "cli-publisher-test.syso"
        resourceSHA256 = $null
        resourceConfigurationPath = Join-Path $inputDirectory "cli-publisher-test.json"
        versionInfo = $testVersionInfo
    }
    if ($PrintPlanJson) { $inputData | ConvertTo-Json -Depth 6; exit 0 }
    New-Item -ItemType Directory -Path $inputDirectory -ErrorAction Stop | Out-Null
    $config = New-WindowsVersionResourceConfiguration -VersionInfo $testVersionInfo
    [IO.File]::WriteAllText($inputData.resourceConfigurationPath,
        ($config | ConvertTo-Json -Depth 8), (New-Object Text.UTF8Encoding($false)))
    Push-Location -LiteralPath $PSScriptRoot
    try {
        & go run github.com/josephspurrier/goversioninfo/cmd/goversioninfo@v1.5.0 @resourceGeneratorArgs -o $inputData.resourcePath $inputData.resourceConfigurationPath
        if ($LASTEXITCODE -ne 0) { throw "Private CLI VERSIONINFO generation failed with exit $LASTEXITCODE" }
    } finally { Pop-Location }
    $resource = Get-Item -LiteralPath $inputData.resourcePath -Force -ErrorAction Stop
    if ($resource.PSIsContainer -or $resource.Length -le 0 -or ($resource.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
        throw "Private CLI VERSIONINFO output must be a nonempty ordinary file"
    }
    $afterSource = Get-VerifiedPublisherSourceInput
    if ($afterSource.source_epoch -cne $publisherSource.source_epoch -or
        $afterSource.source_snapshot_sha256 -cne $publisherSource.source_snapshot_sha256 -or
        [int]$afterSource.file_count -ne [int]$publisherSource.file_count) {
        throw "PUBLISHER_SOURCE_EPOCH_MISMATCH: private CLI resource generation changed Source"
    }
    $inputData.resourceSHA256 = (Get-FileHash -LiteralPath $inputData.resourcePath -Algorithm SHA256).Hash.ToLowerInvariant()
    $inputData.prepared = $true
    $inputJSON = $inputData | ConvertTo-Json -Depth 6
    [IO.File]::WriteAllText((Join-Path $inputDirectory "cli-publisher-test-inputs.json"),
        ($inputJSON + [char]10), (New-Object Text.UTF8Encoding($false)))
    # Retain both compiler inputs and failure residue for the original owner's
    # exact-path receiving and trash disposition. No test or Product runs here.
    Write-Output $inputJSON
    exit 0
}
$identityRelativePath = [string]$contract.identityManifest.filename
$identitySchema = "windows-product-identity-v1"
if ($bundleBuild) {
    $identityRelativePath = ([IO.Path]::Combine([IO.Path]::GetDirectoryName($productRelativePath), $identityRelativePath)).Replace([IO.Path]::DirectorySeparatorChar, [char]'/')
    $identitySchema = [string]$contract.identityManifest.schema
}
$identityManifest = [ordered]@{
    schema = $identitySchema
    filename = [string]$contract.identityManifest.filename
    output = "$outDir/$identityRelativePath"
}
$admissionCommand = [ordered]@{
    executable = "go"
    argv = @(
        "run",
        "./tools/windows-product-validate",
        "--candidate",
        $productArtifacts[0].output,
        "--expected-version",
        $version,
        "--expected-commit",
        $commit,
        "--expected-build-date",
        $buildDate
    )
}
$retiredOutputFiles = @("mcphub-windowless.exe", "mcphub-pe-admit.exe")
if ($null -ne $publisherSource) {
    $admissionCommand.argv += @("--expected-source-epoch", [string]$publisherSource.source_epoch)
}
if ($bundleBuild) {
    $admissionCommand.argv += @("--helper", $launcherArtifacts[0].output, "--runtime-payload", $runtimeRelativePath,
        "--source-root", $PSScriptRoot, "--source-snapshot", $SourceSnapshotPath)
}
$entryBuildPath = if ($bundleBuild) {
    $launcherArtifacts[0].output
} else {
    [IO.Path]::GetFullPath($launcherArtifacts[0].output)
}
$entrySetAdmissionCommand = [ordered]@{
    executable = "go"
    argv = @("run", "./tools/windows-product-validate",
        "--validate-entry-set-build", $entryBuildPath,
        "--expected-entry-set-build-id", $entrySetBuildID,
        "--expected-canonical-entry-sha256", $unreceivedEntryHash,
        "--canonical-entry-reverse-projection", $canonicalEntryReverseProjection,
        "--expected-version", $version, "--expected-commit", $commit,
        "--expected-build-date", $buildDate)
}
if ($bundleBuild) {
    $entrySetAdmissionCommand.argv += @("--source-root", $PSScriptRoot, "--source-snapshot", $SourceSnapshotPath, "--runtime-payload", $runtimeRelativePath)
}
$buildTags = @()
if ($null -ne $publisherSource) {
    $entrySetAdmissionCommand.argv += @("--expected-source-epoch", [string]$publisherSource.source_epoch)
}
if ($TestStateIsolatedProduct -or $CurrentStateIsolatedTestProduct) {
    $buildTags = @("test_state_path_env")
}
$canonicalCommandFixturePath = if ($CanonicalEntryCommandTestProduct) {
    [IO.Path]::GetFullPath((Join-Path $outDir $canonicalCommandFixtureName))
} else { $null }
$plan = [ordered]@{
    schemaVersion = 3
    testOnly = [bool]($TestStateIsolatedProduct -or $CurrentStateIsolatedTestProduct)
    buildTags = @($buildTags)
    version = $version
    commit = $commit
    buildDate = $buildDate
    windowsTargetArch = $WindowsTargetArch
    expectedMachine = $expectedMachine
    resourceGeneratorArgs = $resourceGeneratorArgs
    artifacts = $artifacts
    identityManifest = $identityManifest
    admissionCommand = $admissionCommand
    entrySetBuildID = $entrySetBuildID
    canonicalEntry = [ordered]@{ entryRelativePath = $entryRelativePath; productRelativePath = $productRelativePath; identityRelativePath = $identityRelativePath; reverseProjection = $canonicalEntryReverseProjection; expectedCanonicalEntrySHA256 = $null; received = $false; buildOrder = @("launcher", "product") }
    entrySetAdmissionCommand = $entrySetAdmissionCommand
    retiredOutputFiles = $retiredOutputFiles
}
if ($CanonicalEntryCommandTestProduct) {
    $plan.canonicalEntryCommandTestProduct = $true
    $plan.testProductPackage = $canonicalCommandTestPackage
    $plan.canonicalCommandFixture = $canonicalCommandFixturePath
}
if ($CurrentStateIsolatedTestProduct) {
    $plan.currentStateIsolatedTestProduct = $true
    $plan.canonicalRuntimeActorFixture = [IO.Path]::GetFullPath((Join-Path $outDir "private-serena-runtime-product.json"))
}
if ($null -ne $publisherSource) {
    $plan.publisherSource = [ordered]@{
        source_epoch = [string]$publisherSource.source_epoch
        source_snapshot_sha256 = [string]$publisherSource.source_snapshot_sha256
        file_count = [int]$publisherSource.file_count
    }
}

if ($bundleBuild) { $plan.runtimePayload = $runtimePlan }

if ($PrintPlanJson) {
    $plan | ConvertTo-Json -Depth 6
    exit 0
}

if ($CanonicalEntryCommandTestProduct -and (Test-Path -LiteralPath $canonicalCommandFixturePath)) {
    throw "Canonical command fixture output must not already exist: $canonicalCommandFixturePath"
}
if (-not (Test-Path $outDir)) {
    New-Item -ItemType Directory -Path $outDir | Out-Null
}
foreach ($retiredFilename in $retiredOutputFiles) {
    $retiredPath = Join-Path $outDir $retiredFilename
    if (Test-Path -LiteralPath $retiredPath) {
        if ($privateTestBuild) { throw "Unexpected retired output in fresh private test build" }
        Remove-Item -LiteralPath $retiredPath -Force
    }
}
$identityManifestPath = Join-Path $outDir $identityRelativePath
if (Test-Path -LiteralPath $identityManifestPath) {
    if ($privateTestBuild) { throw "Unexpected identity output in fresh private test build" }
    Remove-Item -LiteralPath $identityManifestPath -Force
}
$privateBuildRetained = $null
if ($privateTestBuild) {
    $privateBuildRetained = Join-Path $outDir "retained-build-inputs"
    New-Item -ItemType Directory -Path $privateBuildRetained -ErrorAction Stop | Out-Null
}

$resourceScratch = Join-Path (Join-Path $PSScriptRoot ".scratch") "windows-versioninfo-$PID-$([Guid]::NewGuid().ToString('N'))"
$generatedResources = @()
$hadGOOS = Test-Path Env:GOOS
$hadGOARCH = Test-Path Env:GOARCH
$priorGOOS = $env:GOOS
$priorGOARCH = $env:GOARCH
$hadGOFLAGS = Test-Path Env:GOFLAGS
$priorGOFLAGS = $env:GOFLAGS
if ($TestStateIsolatedProduct) {
    $env:GOFLAGS = ""
} elseif ($CurrentStateIsolatedTestProduct) {
    $env:GOFLAGS = "-mod=readonly"
}
$builderPrimaryError = $null
$builderPrimaryExitCode = $null
$builderPrimaryExitStage = $null
try {
    New-Item -ItemType Directory -Force -Path $resourceScratch | Out-Null
    foreach ($artifact in $orderedArtifacts) {
        if ($artifact.productMetadata) {
            if (-not $plan.canonicalEntry.received -or
                (Get-FileHash -LiteralPath $launcherArtifacts[0].output -Algorithm SHA256).Hash.ToLowerInvariant() -cne $plan.canonicalEntry.expectedCanonicalEntrySHA256) {
                throw "Canonical entry was not received or changed before GUI compilation"
            }
            # Reuse this owner's product.json scratch leaf for the encoder request;
            # the codec's actual result becomes the supported Comments field.
            $commentsRequestPath = Join-Path $resourceScratch "$($artifact.role).json"
            $commentsRequest = [ordered]@{
                existing_comments = [string]$artifact.versionInfo.Comments
                build_id = $entrySetBuildID
                launcher_sha256 = $plan.canonicalEntry.expectedCanonicalEntrySHA256
                reverse_projection = $canonicalEntryReverseProjection
            }
            [IO.File]::WriteAllText($commentsRequestPath, ($commentsRequest | ConvertTo-Json -Compress), (New-Object Text.UTF8Encoding($false)))
            $encodedRows = @(& go run ./tools/windows-product-validate --encode-entry-comments $commentsRequestPath)
            if ($LASTEXITCODE -ne 0) { $builderPrimaryExitCode = [int]$LASTEXITCODE; $builderPrimaryExitStage = "entry-comments"; exit $LASTEXITCODE }
            if ($encodedRows.Count -ne 1) { throw "Entry comments encoder must emit exactly one JSON line" }
            $encoded = [string]$encodedRows[0] | ConvertFrom-Json
            if (@($encoded.PSObject.Properties).Count -ne 1 -or
                $encoded.PSObject.Properties.Name -cne "comments" -or $encoded.comments -isnot [string]) {
                throw "Entry comments encoder response shape changed"
            }
            $artifact.versionInfo.Comments = [string]$encoded.comments
            $config = New-WindowsVersionResourceConfiguration -VersionInfo $artifact.versionInfo
            $resourceJson = Join-Path $resourceScratch "$($artifact.role).json"
            [IO.File]::WriteAllText($resourceJson, ($config | ConvertTo-Json -Depth 8), (New-Object Text.UTF8Encoding($false)))
            $commandDir = Join-Path $PSScriptRoot ($artifact.source -replace '^\./', '')
            $resourcePath = Join-Path $commandDir "zz_product_versioninfo.syso"
            if (Test-Path -LiteralPath $resourcePath) {
                if ($privateTestBuild) { throw "Private test Product resource output must be fresh" }
                Remove-Item -LiteralPath $resourcePath -Force
            }
            $generatedResources += $resourcePath
            Write-Host "==> Generating VERSIONINFO role=$($artifact.role)"
            & go run github.com/josephspurrier/goversioninfo/cmd/goversioninfo@v1.5.0 @resourceGeneratorArgs -o $resourcePath $resourceJson
            if ($LASTEXITCODE -ne 0) {
                $builderPrimaryExitCode = [int]$LASTEXITCODE
                $builderPrimaryExitStage = "version-resource"
                exit $LASTEXITCODE
            }
        }
        # Host-run metadata/resource tools keep the caller's GOOS/GOARCH.
        # Only each actual artifact compilation selects the requested target.
        if (-not [string]::IsNullOrWhiteSpace($WindowsTargetArch)) {
            $env:GOOS = "windows"
            $env:GOARCH = $WindowsTargetArch
        }
        $outFile = Join-Path $outDir $artifact.filename
        New-Item -ItemType Directory -Force -Path (Split-Path -Parent $outFile) | Out-Null
        $buildArgs = if ($CanonicalEntryCommandTestProduct -and $artifact.role -ceq "product") {
            @("test", "-c", "-trimpath")
        } else {
            @("build", "-trimpath")
        }
        if (($TestStateIsolatedProduct -and $artifact.role -eq "product") -or $CurrentStateIsolatedTestProduct) {
            $buildArgs += @("-tags", $buildTags[0])
        }
        if (-not [string]::IsNullOrWhiteSpace($artifact.ldflags)) {
            $buildArgs += @("-ldflags", $artifact.ldflags)
        }
        $buildArgs += @("-o", $outFile, $artifact.source)
        Write-Host "==> Building role=$($artifact.role) subsystem=$($artifact.subsystem) metadata=$($artifact.productMetadata) -> $outFile"
        & go @buildArgs
        if ($LASTEXITCODE -ne 0) {
            $builderPrimaryExitCode = [int]$LASTEXITCODE
            $builderPrimaryExitStage = "product-build"
            exit $LASTEXITCODE
        }
        if ($hadGOOS) { $env:GOOS = $priorGOOS } elseif (Test-Path Env:GOOS) { Remove-Item Env:GOOS -ErrorAction Stop }
        if ($hadGOARCH) { $env:GOARCH = $priorGOARCH } elseif (Test-Path Env:GOARCH) { Remove-Item Env:GOARCH -ErrorAction Stop }
        if ($artifact.role -ceq "launcher") {
            $actualEntryHash = (Get-FileHash -LiteralPath $outFile -Algorithm SHA256).Hash.ToLowerInvariant()
            $plan.canonicalEntry.expectedCanonicalEntrySHA256 = $actualEntryHash
            $plan.canonicalEntry.received = $true
            $productArtifacts[0].ldflags = $productArtifacts[0].ldflags.Replace($unreceivedEntryHash, $actualEntryHash)
            $entrySetAdmissionCommand.argv = @($entrySetAdmissionCommand.argv | ForEach-Object {
                if ($_ -ceq $unreceivedEntryHash) { $actualEntryHash } else { $_ }
            })
        }
    }
} catch {
    $builderPrimaryError = $_
    throw
} finally {
    $builderCleanupErrors = [Collections.Generic.List[Exception]]::new()
    try {
        if ($hadGOOS) { $env:GOOS = $priorGOOS } elseif (Test-Path Env:GOOS) { Remove-Item Env:GOOS -ErrorAction Stop }
    } catch { $builderCleanupErrors.Add($_.Exception) }
    try {
        if ($hadGOARCH) { $env:GOARCH = $priorGOARCH } elseif (Test-Path Env:GOARCH) { Remove-Item Env:GOARCH -ErrorAction Stop }
    } catch { $builderCleanupErrors.Add($_.Exception) }
    try {
        if ($TestStateIsolatedProduct -or $CurrentStateIsolatedTestProduct) {
            if ($hadGOFLAGS) { $env:GOFLAGS = $priorGOFLAGS } elseif (Test-Path Env:GOFLAGS) { Remove-Item Env:GOFLAGS -ErrorAction Stop }
        }
    } catch { $builderCleanupErrors.Add($_.Exception) }

    # This original builder owns only its declared syso files and the private
    # resource JSON directory. An error in one target never skips another.
    $cleanupTargets = @(
        foreach ($ownedResource in $generatedResources) { @{ Path = $ownedResource; Directory = $false } }
        @{ Path = $resourceScratch; Directory = $true }
    )
    foreach ($cleanupTarget in $cleanupTargets) {
        if ($privateTestBuild -and ($null -ne $builderPrimaryError -or $null -ne $builderPrimaryExitCode -or $builderCleanupErrors.Count -gt 0)) {
            # A failed private build leaves the same original resource/scratch
            # paths intact for receiving. It does not authorize disposition.
            continue
        }
        $cleanupAbsolute = $null
        try {
            $sourceAbsolute = [IO.Path]::GetFullPath($PSScriptRoot).TrimEnd([IO.Path]::DirectorySeparatorChar)
            $cleanupAbsolute = [IO.Path]::GetFullPath([string]$cleanupTarget.Path)
            $sourcePrefix = $sourceAbsolute + [IO.Path]::DirectorySeparatorChar
            if (-not $cleanupAbsolute.StartsWith($sourcePrefix, [StringComparison]::OrdinalIgnoreCase)) { throw "PUBLISHER_SOURCE_TABLE_INVALID: cleanup target outside owned Source" }
            if ($cleanupTarget.Directory) {
                $scratchParent = Join-Path $sourceAbsolute ".scratch"
                if (-not [string]::Equals([IO.Path]::GetDirectoryName($cleanupAbsolute), $scratchParent, [StringComparison]::OrdinalIgnoreCase) -or
                    [IO.Path]::GetFileName($cleanupAbsolute) -cnotmatch ('^windows-versioninfo-' + $PID + '-[0-9a-f]{32}$')) { throw "PUBLISHER_SOURCE_TABLE_INVALID: cleanup directory is not original resource scratch" }
            } else {
                $knownResource = $false
                foreach ($artifact in $productArtifacts) {
                    $expectedResource = [IO.Path]::GetFullPath((Join-Path (Join-Path $sourceAbsolute ($artifact.source -replace '^\./', '')) "zz_product_versioninfo.syso"))
                    if ([string]::Equals($cleanupAbsolute, $expectedResource, [StringComparison]::OrdinalIgnoreCase)) { $knownResource = $true }
                }
                if (-not $knownResource) { throw "PUBLISHER_SOURCE_TABLE_INVALID: unregistered resource cleanup target" }
            }
            # Inspect every existing absolute path component before any removal;
            # a missing component is absence, an inspection error is refusal.
            $componentPath = [IO.Path]::GetPathRoot($cleanupAbsolute)
            $componentTail = $cleanupAbsolute.Substring($componentPath.Length)
            $components = @($componentTail.Split([IO.Path]::DirectorySeparatorChar, [StringSplitOptions]::RemoveEmptyEntries))
            $inspectPaths = @($componentPath)
            foreach ($component in $components) { $componentPath = Join-Path $componentPath $component; $inspectPaths += $componentPath }
            foreach ($inspectPath in $inspectPaths) {
                if (-not (Test-Path -LiteralPath $inspectPath -ErrorAction Stop)) { break }
                $entry = Get-Item -LiteralPath $inspectPath -Force -ErrorAction Stop
                if ($entry.Attributes -band [IO.FileAttributes]::ReparsePoint) { throw "PUBLISHER_SOURCE_TABLE_INVALID: linked cleanup path" }
            }
            if (Test-Path -LiteralPath $cleanupAbsolute -ErrorAction Stop) {
                $entry = Get-Item -LiteralPath $cleanupAbsolute -Force -ErrorAction Stop
                if ([bool]$entry.PSIsContainer -ne [bool]$cleanupTarget.Directory) { throw "PUBLISHER_SOURCE_TABLE_INVALID: cleanup target type changed" }
                if ($cleanupTarget.Directory) {
                    # The existing generator writes no nested directories here.
                    # Refuse unknown leaves rather than deleting foreign data.
                    foreach ($child in @(Get-ChildItem -LiteralPath $cleanupAbsolute -Force -ErrorAction Stop)) {
                        if ($child.Attributes -band [IO.FileAttributes]::ReparsePoint -or $child.PSIsContainer) { throw "PUBLISHER_SOURCE_TABLE_INVALID: unknown or linked scratch descendant" }
                        $knownJSON = $false
                        foreach ($artifact in $productArtifacts) {
                            if ([string]::Equals($child.FullName, (Join-Path $cleanupAbsolute "$($artifact.role).json"), [StringComparison]::OrdinalIgnoreCase)) { $knownJSON = $true }
                        }
                        if (-not $knownJSON) { throw "PUBLISHER_SOURCE_TABLE_INVALID: unowned scratch leaf" }
                    }
                }
                if ($privateTestBuild) {
                    $retainedPath = Join-Path $privateBuildRetained ([IO.Path]::GetFileName($cleanupAbsolute))
                    if (Test-Path -LiteralPath $retainedPath) { throw "Private build retained-input destination already exists" }
                    Move-Item -LiteralPath $cleanupAbsolute -Destination $retainedPath -ErrorAction Stop
                } elseif ($cleanupTarget.Directory) {
                    Remove-Item -LiteralPath $cleanupAbsolute -Recurse -Force -ErrorAction Stop
                } else { Remove-Item -LiteralPath $cleanupAbsolute -Force -ErrorAction Stop }
            }
        } catch { $builderCleanupErrors.Add($_.Exception) }
        # Receive residue independently even when the one removal attempt fails.
        if ($null -ne $cleanupAbsolute) {
            try {
                if (Test-Path -LiteralPath $cleanupAbsolute -ErrorAction Stop) { throw "PUBLISHER_SOURCE_TABLE_INVALID: owned generated output remains" }
            } catch { $builderCleanupErrors.Add($_.Exception) }
        }
    }
    if ($builderCleanupErrors.Count -gt 0) {
        $builderAllErrors = [Collections.Generic.List[Exception]]::new()
        if ($null -ne $builderPrimaryError) { $builderAllErrors.Add($builderPrimaryError.Exception) }
        if ($null -ne $builderPrimaryExitCode) { $builderAllErrors.Add([Exception]::new("Marked builder native exit $builderPrimaryExitStage=$builderPrimaryExitCode")) }
        foreach ($cleanupError in $builderCleanupErrors) { $builderAllErrors.Add($cleanupError) }
        throw [AggregateException]::new("PUBLISHER_SOURCE_TABLE_INVALID: generated cleanup incomplete", [Exception[]]$builderAllErrors)
    }
}

if ($null -ne $publisherSource) {
    $afterSource = Get-VerifiedPublisherSourceInput
    if ($afterSource.source_epoch -cne $publisherSource.source_epoch -or
        $afterSource.source_snapshot_sha256 -cne $publisherSource.source_snapshot_sha256 -or
        [int]$afterSource.file_count -ne [int]$publisherSource.file_count) { throw "PUBLISHER_SOURCE_EPOCH_MISMATCH: postcompile Source" }
    Write-Host ("publisherSource=" + ($plan.publisherSource | ConvertTo-Json -Compress))
}

$candidate = $productArtifacts[0].output -replace '/', [IO.Path]::DirectorySeparatorChar
$validatorArgs = @($admissionCommand.argv)
$validatorOutput = @(& go @validatorArgs)
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
if ($validatorOutput.Count -ne 1 -or [string]::IsNullOrWhiteSpace([string]$validatorOutput[0])) {
    Write-Error "windows-product-validate must emit exactly one nonempty JSON line"
    exit 1
}
$identityLine = [string]$validatorOutput[0]
try {
    $identity = $identityLine | ConvertFrom-Json
} catch {
    Write-Error "windows-product-validate emitted invalid JSON: $($_.Exception.Message)"
    exit 1
}
$identityBuildDate = if ($identity.build_date -is [datetime]) {
    $identity.build_date.ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
} else {
    [string]$identity.build_date
}
$identityChecks = @(
    @("schema", [string]$identity.schema, $identityManifest.schema),
    @("role", [string]$identity.role, "product"),
    @("filename", [string]$identity.filename, [IO.Path]::GetFileName($productArtifacts[0].filename)),
    @("subsystem", [int]$identity.subsystem, 2),
    @("machine", [int]$identity.machine, $expectedMachine),
    @("version", [string]$identity.version, $version),
    @("commit", [string]$identity.commit, $commit),
    @("build_date", $identityBuildDate, $buildDate)
)
foreach ($check in $identityChecks) {
    if ($check[1] -ne $check[2]) {
        Write-Error "windows product identity $($check[0]) mismatch: actual=$($check[1]) expected=$($check[2])"
        exit 1
    }
}
if ([string]$identity.sha256 -cnotmatch '^[0-9a-f]{64}$') {
    Write-Error "windows product identity sha256 must be lowercase 64-hex"
    exit 1
}
$candidateHash = (Get-FileHash -LiteralPath $candidate -Algorithm SHA256).Hash.ToLowerInvariant()
if ([string]$identity.sha256 -cne $candidateHash) {
    Write-Error "windows product identity SHA-256 does not match the built product"
    exit 1
}
if ($bundleBuild) {
    $helperHash = (Get-FileHash -LiteralPath $launcherArtifacts[0].output -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($helperHash -cne $plan.canonicalEntry.expectedCanonicalEntrySHA256) { throw "launcher changed during validation" }
    if ($bundleBuild -and (
        [string]$identity.source_epoch -cne [string]$publisherSource.source_epoch -or
        [string]$identity.launcher_sha256 -cne $helperHash -or
        [string]$identity.runtime_payload_path -cne $runtimeRelativePath -or
        [string]$identity.runtime_payload_sha256 -cne $runtimePayloadSHA256)) { throw "RUNTIME_PRODUCT_IDENTITY_MISMATCH" }
}
[IO.File]::WriteAllText(
    $identityManifestPath,
    $identityLine + [char]10,
    (New-Object Text.UTF8Encoding($false)))
$identityHash = (Get-FileHash -LiteralPath $identityManifestPath -Algorithm SHA256).Hash.ToLowerInvariant()

$entrySetValidatorArgs = @($entrySetAdmissionCommand.argv)
$entrySetRows = @(& go @entrySetValidatorArgs)
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
if ($entrySetRows.Count -ne 1) { throw "Complete entry-set validator must emit exactly one JSON line" }
$entrySetResult = [string]$entrySetRows[0] | ConvertFrom-Json
if ($entrySetResult.schema -cne "windows-canonical-entry-build-observation-v1" -or
    $entrySetResult.build_id -cne $entrySetBuildID -or
    $entrySetResult.canonical_entry_sha256 -cne $plan.canonicalEntry.expectedCanonicalEntrySHA256 -or
    $entrySetResult.product_sha256 -cne $candidateHash -or
    $entrySetResult.identity_sha256 -cne $identityHash) {
    throw "Actual portable entry-set observation does not match this original build"
}
if ($null -ne $publisherSource -and $entrySetResult.source_epoch -cne [string]$publisherSource.source_epoch) {
    throw "Portable build observation does not preserve the original Source epoch"
}
foreach ($artifact in $artifacts) {
    $outFile = Join-Path $outDir $artifact.filename
    if (-not (Test-Path -LiteralPath $outFile -PathType Leaf)) {
        Write-Error "$outFile missing after build - check Defender exclusions (see INSTALL.md)."
        exit 1
    }
}
if (-not (Test-Path -LiteralPath $identityManifestPath -PathType Leaf)) {
    Write-Error "$identityManifestPath missing after product admission."
    exit 1
}
# Compare registry-relative paths so ancestor spelling does not affect the exact executable set.
$mcpHubExecutables = @(Get-ChildItem -LiteralPath $outDir -File -Filter "mcphub*.exe" -Recurse -Name |
    ForEach-Object { $_.Replace([IO.Path]::DirectorySeparatorChar, [char]'/') } | Sort-Object)
$expectedExecutables = @($artifacts | ForEach-Object { $_.filename } | Sort-Object)
if (-not [string]::Equals(($mcpHubExecutables -join [char]0), ($expectedExecutables -join [char]0), [StringComparison]::Ordinal)) {
    throw "Windows output must contain exactly the registry's CUI and GUI executable paths"
}
if ($CanonicalEntryCommandTestProduct) {
    if (Test-Path -LiteralPath $canonicalCommandFixturePath) {
        throw "Canonical command fixture output appeared before issuance"
    }
    $fixtureInput = [ordered]@{
        product_root = [IO.Path]::GetFullPath($outDir)
        source_epoch = ""
        product_version = $version
        build_id = $entrySetBuildID
        reverse_projection = $canonicalEntryReverseProjection
        canonical_entry_sha256 = $plan.canonicalEntry.expectedCanonicalEntrySHA256
        product_sha256 = $candidateHash
        identity_sha256 = $identityHash
    }
    [IO.File]::WriteAllText(
        $canonicalCommandFixturePath,
        (($fixtureInput | ConvertTo-Json -Compress) + [char]10),
        (New-Object Text.UTF8Encoding($false)))
}
if ($CurrentStateIsolatedTestProduct) {
    if (Test-Path -LiteralPath $plan.canonicalRuntimeActorFixture) {
        throw "Current native actor fixture appeared before complete build issuance"
    }
    $runtimeActorInput = [ordered]@{
        entry_set = [ordered]@{
            product_root = [IO.Path]::GetFullPath($outDir)
            source_epoch = [string]$publisherSource.source_epoch
            product_version = $version
            build_id = $entrySetBuildID
            reverse_projection = $canonicalEntryReverseProjection
            canonical_entry_sha256 = $plan.canonicalEntry.expectedCanonicalEntrySHA256
            product_sha256 = $candidateHash
            identity_sha256 = $identityHash
        }
        runtime_payload_sha256 = $runtimePayloadSHA256
    }
    [IO.File]::WriteAllText($plan.canonicalRuntimeActorFixture,
        (($runtimeActorInput | ConvertTo-Json -Depth 6 -Compress) + [char]10),
        (New-Object Text.UTF8Encoding($false)))
}
if ([System.Environment]::OSVersion.Platform -eq [System.PlatformID]::Win32NT) {
    Write-Host "==> Product VERSIONINFO resources:"
    foreach ($artifact in $productArtifacts) {
        (Get-Item (Join-Path $outDir $artifact.filename)).VersionInfo | Format-List ProductVersion,PrivateBuild,SpecialBuild,InternalName,OriginalFilename
    }
}
if ($CanonicalEntryCommandTestProduct) { Write-Host "canonicalCommandFixture=$canonicalCommandFixturePath" }
if ($privateTestBuild) {
    # Only the complete builder success makes its generated inputs disposable.
    # Postcompile Source/admission/fixture failures retain them outside trash.
    $privateBuildTrash = Join-Path $outDir "trash"
    if (Test-Path -LiteralPath $privateBuildTrash) { throw "Private test build trash destination already exists" }
    Move-Item -LiteralPath $privateBuildRetained -Destination $privateBuildTrash -ErrorAction Stop
}
Write-Host "==> Done. Complete canonical entry-set build observation passed; identity manifest=$identityManifestPath version=$version commit=$commit buildDate=$buildDate."
