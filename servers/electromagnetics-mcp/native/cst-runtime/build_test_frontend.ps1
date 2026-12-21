#Requires -Version 5.1
param([Parameter(Mandatory=$true)][string]$OutputPath)
$ErrorActionPreference = 'Stop'

function ConvertTo-CstFixtureArgument([AllowEmptyString()][string]$Value) {
    # ProcessStartInfo.Arguments on .NET Framework takes the Windows CRT command line.
    if ($Value.Contains([string][char]0)) {
        throw 'CST test frontend tool arguments cannot contain NUL.'
    }
    $escaped = [regex]::Replace($Value, '(\\*)"', '$1$1\"')
    $escaped = [regex]::Replace($escaped, '(\\+)\z', '$1$1')
    return '"' + $escaped + '"'
}

function Invoke-CstFixtureTool([string]$Tool, [string[]]$ToolArgs) {
    if ([IO.Path]::GetFullPath($Tool) -ne $Tool) {
        throw "CST test frontend requires an absolute tool path: $Tool"
    }
    $start = New-Object System.Diagnostics.ProcessStartInfo
    $start.FileName = $Tool
    $start.Arguments = ($ToolArgs | ForEach-Object { ConvertTo-CstFixtureArgument $_ }) -join ' '
    $start.UseShellExecute = $false
    $start.CreateNoWindow = $true
    $start.RedirectStandardOutput = $true
    $start.RedirectStandardError = $true
    $child = [System.Diagnostics.Process]::Start($start)
    if ($null -eq $child) {
        throw "CST test frontend could not launch: $Tool"
    }
    try {
        $stdout = $child.StandardOutput.ReadToEndAsync()
        $stderr = $child.StandardError.ReadToEndAsync()
        $child.WaitForExit()
        [Console]::Error.Write($stderr.Result)
        return [pscustomobject]@{ ExitCode = $child.ExitCode; Stdout = $stdout.Result }
    } finally {
        $child.Dispose()
    }
}

$root = $PSScriptRoot
$programFilesX86 = ${env:ProgramFiles(x86)}
if ([string]::IsNullOrWhiteSpace($programFilesX86)) {
    throw 'CST test frontend requires the Windows ProgramFiles(x86) toolchain location.'
}
$vswhere = Join-Path $programFilesX86 'Microsoft Visual Studio\Installer\vswhere.exe'
if (-not (Test-Path -LiteralPath $vswhere -PathType Leaf)) {
    throw "CST test frontend requires vswhere.exe: $vswhere"
}
# The normal stable policy is unchanged. An isolated fixture runner may explicitly select Preview.
$vsChannel = $env:MCPHUB_CST_TEST_VS_CHANNEL
if ([string]::IsNullOrWhiteSpace($vsChannel)) {
    $vsChannel = 'stable'
}
$vcComponent = 'Microsoft.VisualStudio.Component.VC.Tools.x86.x64'
if ($vsChannel -eq 'preview') {
    $vsArgs = @('-prerelease', '-products', '*', '-requires', $vcComponent, '-format', 'json')
} elseif ($vsChannel -eq 'stable') {
    $vsArgs = @('-latest', '-products', '*', '-requires', $vcComponent, '-property', 'installationPath')
} else {
    throw 'MCPHUB_CST_TEST_VS_CHANNEL must be stable or preview.'
}
$vsResult = Invoke-CstFixtureTool $vswhere $vsArgs
if ($vsResult.ExitCode -ne 0) {
    throw "CST test frontend Visual C++ discovery failed: vswhere exit code $($vsResult.ExitCode)"
}
if ($vsChannel -eq 'preview') {
    $instances = ConvertFrom-Json -InputObject $vsResult.Stdout
    $vsPaths = @($instances | Where-Object { $_.isPrerelease -eq $true -and $_.isComplete -eq $true } |
        ForEach-Object { ([string]$_.installationPath).Trim() } | Where-Object { $_ -ne '' })
} else {
    $vsPaths = @(($vsResult.Stdout -split '\r?\n') | ForEach-Object { $_.Trim() } | Where-Object { $_ -ne '' })
}
if ($vsPaths.Count -ne 1) {
    throw "CST test frontend requires one Visual C++ x64 toolchain on channel '$vsChannel' with $vcComponent."
}
$vs = $vsPaths[0]
if (-not (Test-Path -LiteralPath $vs -PathType Container)) {
    throw "CST test frontend Visual C++ installation directory is missing: $vs"
}
$vcVersionPath = Join-Path $vs 'VC\Auxiliary\Build\Microsoft.VCToolsVersion.default.txt'
if (-not (Test-Path -LiteralPath $vcVersionPath -PathType Leaf)) {
    throw "CST test frontend Visual C++ toolchain version file is missing: $vcVersionPath"
}
$vcVersionRaw = Get-Content -LiteralPath $vcVersionPath -Raw
if ([string]::IsNullOrWhiteSpace($vcVersionRaw)) {
    throw "CST test frontend Visual C++ toolchain version is empty: $vcVersionPath"
}
$vcVersion = $vcVersionRaw.Trim()
$vc = Join-Path $vs "VC\Tools\MSVC\$vcVersion"
if (-not (Test-Path -LiteralPath $vc -PathType Container)) {
    throw "CST test frontend selected Visual C++ toolchain directory is missing: $vc"
}
$sdkRoot = Join-Path $programFilesX86 'Windows Kits\10'
$sdkIncludes = Join-Path $sdkRoot 'Include'
if (-not (Test-Path -LiteralPath $sdkIncludes -PathType Container)) {
    throw "CST test frontend requires Windows 10 SDK headers: $sdkIncludes"
}
$sdk = Get-ChildItem -LiteralPath $sdkIncludes -Directory |
    Where-Object { Test-Path -LiteralPath (Join-Path $_.FullName 'um\Windows.h') -PathType Leaf } |
    Sort-Object { [version]$_.Name } -Descending | Select-Object -First 1
if ($null -eq $sdk) {
    throw "CST test frontend requires an installed Windows SDK version containing um\Windows.h: $sdkIncludes"
}
$sdkVersion = $sdk.Name
$cl = Join-Path $vc 'bin\Hostx64\x64\cl.exe'; $link = Join-Path $vc 'bin\Hostx64\x64\link.exe'
$includes = @(Join-Path $vc 'include'; Join-Path $sdkRoot "Include\$sdkVersion\ucrt"; Join-Path $sdkRoot "Include\$sdkVersion\shared"; Join-Path $sdkRoot "Include\$sdkVersion\um")
$kernel32 = Join-Path $sdkRoot "Lib\$sdkVersion\um\x64\kernel32.lib"
$source = Join-Path $root 'mcphub_cst_runtime.c'
foreach ($path in @($cl, $link, $kernel32, $source)) {
    if (-not (Test-Path -LiteralPath $path -PathType Leaf)) {
        throw "CST test frontend required compiler, linker, SDK library, or source file is missing: $path"
    }
}
foreach ($path in $includes) {
    if (-not (Test-Path -LiteralPath $path -PathType Container)) {
        throw "CST test frontend required include directory is missing: $path"
    }
}
if ([string]::IsNullOrWhiteSpace($OutputPath)) {
    throw 'CST test frontend requires a nonempty output path.'
}
$OutputPath = [IO.Path]::GetFullPath($OutputPath)
$outputDirectory = [IO.Path]::GetDirectoryName($OutputPath)
if (-not (Test-Path -LiteralPath $outputDirectory -PathType Container)) {
    throw "CST test frontend requires an existing private output directory: $outputDirectory"
}
$obj = [IO.Path]::ChangeExtension($OutputPath, '.obj')
$flags = @('/nologo','/c','/TC','/O2','/Oi-','/GS-','/GR-','/Zl','/W4','/WX','/guard:cf','/DUNICODE','/D_UNICODE','/DCST_TEST_FRONTEND_E2E')
foreach($path in $includes){$flags += "/I$path"}
$compile = Invoke-CstFixtureTool $cl ($flags + @("/Fo$obj", $source))
[Console]::Out.Write($compile.Stdout)
if ($compile.ExitCode -ne 0) { throw "cl failed: $($compile.ExitCode)" }
$linkFlags = @('/NOLOGO','/NODEFAULTLIB','/ENTRY:mcphub_cst_entry','/SUBSYSTEM:WINDOWS','/MACHINE:X64','/MANIFEST:NO','/INCREMENTAL:NO','/OPT:REF','/OPT:ICF','/DYNAMICBASE','/HIGHENTROPYVA','/NXCOMPAT','/CETCOMPAT','/GUARD:CF','/DEPENDENTLOADFLAG:0x800','/BREPRO','/RELEASE',"/OUT:$OutputPath",$obj,$kernel32)
$linked = Invoke-CstFixtureTool $link $linkFlags
[Console]::Out.Write($linked.Stdout)
if ($linked.ExitCode -ne 0) { throw "link failed: $($linked.ExitCode)" }
$trashDirectory = Join-Path $outputDirectory ('trash-cst-test-frontend-' + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $trashDirectory | Out-Null
Move-Item -LiteralPath $obj -Destination (Join-Path $trashDirectory ([IO.Path]::GetFileName($obj)))
