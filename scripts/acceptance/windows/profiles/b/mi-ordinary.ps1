# One diagnostic owner in the reviewed ordinary desktop context.
[CmdletBinding()]
param(
    [Parameter(Mandatory)][string]$Control,
    [Parameter(Mandatory)][string]$Private,
    [Parameter(Mandatory)][string]$Python,
    [Parameter(Mandatory)][ValidatePattern('^[0-9a-f]{64}\z')][string]$ConfigSHA,
    [Parameter(Mandatory)][ValidatePattern('^[0-9a-f]{64}\z')][string]$InputsSHA
)
$ErrorActionPreference = 'Stop'
if ($PSVersionTable.PSEdition -ne 'Desktop' -or $PSVersionTable.PSVersion.Major -ne 5 -or
    (Get-Location).Path -ine $Control) { throw 'Start Windows PowerShell 5.1 in the control directory' }
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
if (([Security.Principal.WindowsPrincipal]$identity).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    throw 'An ordinary desktop user is required'
}
foreach ($path in $Control,$Private,$Python) {
    if ($path -cnotmatch '^[A-Za-z]:\\' -or [IO.Path]::GetFullPath($path) -cne $path) {
        throw 'Use ordinary absolute paths'
    }
}
function Get-DiagnosticHash([string]$Path) {
    $stream = [IO.File]::OpenRead($Path)
    $hash = [Security.Cryptography.SHA256]::Create()
    try { [BitConverter]::ToString($hash.ComputeHash($stream)).Replace('-','').ToLowerInvariant() }
    finally { $stream.Dispose(); $hash.Dispose() }
}
$config = Join-Path $Control 'mi-all.json'
$inputs = Join-Path $Control 'mi-inputs.json'
$context = Join-Path $Control 'ordinary-context.json'
$receiver = Join-Path $Control 'mi-all-outer.json'
$runner = Join-Path $Control 'run_wave_commands_v2.py'
if ((Get-DiagnosticHash $config) -cne $ConfigSHA -or (Get-DiagnosticHash $inputs) -cne $InputsSHA) {
    throw 'Diagnostic configuration or input list changed'
}
$cfg = [IO.File]::ReadAllText($config) | ConvertFrom-Json
$pins = [IO.File]::ReadAllText($inputs) | ConvertFrom-Json
$seen = @{}
foreach ($pin in $pins) {
    if ($seen.ContainsKey($pin.path) -or (Get-DiagnosticHash $pin.path) -cne $pin.sha256) {
        throw "Duplicate or changed input $($pin.path)"
    }
    $seen[$pin.path] = $pin.sha256
}
foreach ($file in $PSCommandPath,$Python,$context,$runner,"$Control\guard-custody.py","$Control\windows_job.py") {
    if (-not $seen.ContainsKey($file)) { throw "Missing launch input $file" }
}
if ($cfg.tools.python.path -ine $Python) { throw 'Control interpreter differs' }
foreach ($tool in $cfg.tools.go,$cfg.tools.git,$cfg.tools.python) {
    if ($seen[$tool.path] -cne $tool.sha256) { throw 'Tool binding differs' }
}
$expected = [IO.File]::ReadAllText($context) | ConvertFrom-Json
$session = [Diagnostics.Process]::GetCurrentProcess().SessionId
$hash = [Security.Cryptography.SHA256]::Create()
try { $sid = [BitConverter]::ToString($hash.ComputeHash([Text.Encoding]::UTF8.GetBytes($identity.User.Value))) }
finally { $hash.Dispose() }
if ([Environment]::MachineName -cne $expected.host -or $session -le 0 -or $session -ne $expected.session -or
    $sid.Replace('-','').ToLowerInvariant() -cne $expected.user_sid_sha256) {
    throw 'Ordinary desktop context required'
}
$step = $cfg.steps[0]
$evidence = Join-Path $Private 'evidence'
$fixture = Join-Path $Private 'fixture.json'
if ($cfg.run -cne 'mi-all' -or $cfg.steps.Count -ne 1 -or $step.name -cne 'migration' -or
    $step.timeout -ne 360 -or $step.argv[0] -ine $cfg.tools.go.path -or
    $step.argv.Count -ne 11 -or ($step.argv[1..6] -join ' ') -cne 'test -json -count=1 -timeout 5m -run' -or
    $step.argv[8] -cne '-ldflags' -or $step.argv[10] -cne './internal/cli/' -or
    $cfg.environment.MCPHUB_E2E_SCHEDULER -cne 'none' -or
    $cfg.environment.MCPHUB_SERENA_INTEGRATION_EVIDENCE -ine $evidence -or
    $cfg.environment.MCPHUB_SERENA_INTEGRATION_FIXTURE -ine $fixture -or
    $seen[$fixture] -cne $cfg.environment.MCPHUB_SERENA_INTEGRATION_FIXTURE_SHA256 -or
    -not $seen.ContainsKey($fixture)) { throw 'Wrong migration scope' }
if ((Test-Path -LiteralPath $receiver) -or (Test-Path -LiteralPath "$Control\mi-all") -or
    [IO.Directory]::GetFileSystemEntries($evidence).Length -ne 0) { throw 'Use an empty diagnostic scope' }
$start = [Diagnostics.ProcessStartInfo]::new()
$start.FileName = $Python
$start.Arguments = '-I -S -B "' + $runner + '" mi-all.json'
$start.UseShellExecute = $false
$start.CreateNoWindow = $true
$start.WorkingDirectory = $Control
$start.EnvironmentVariables.Clear()
foreach ($item in $cfg.environment.PSObject.Properties) {
    $start.EnvironmentVariables[$item.Name] = [string]$item.Value
}
$process = [Diagnostics.Process]::Start($start)
if ($null -eq $process) { throw 'No original command owner' }
$waitErrors = 0
while ($true) {
    try { $process.WaitForExit(); break }
    catch { $waitErrors++; Start-Sleep -Milliseconds 100 }
}
$exitCode = $process.ExitCode
$runnerID = $process.Id
$process.Dispose()
$record = @{
    runner_original_wait=$true; disposed=$true; waitErrors=$waitErrors; runnerPID=$runnerID
    exit=$exitCode; host=[Environment]::MachineName; session=$session; ordinary=$true
    configSHA=$ConfigSHA; inputsSHA=$InputsSHA
}
$output = [IO.File]::Open($receiver, 'CreateNew', 'Write', 'None')
try {
    $bytes = [Text.Encoding]::UTF8.GetBytes(($record | ConvertTo-Json))
    $output.Write($bytes, 0, $bytes.Length)
    $output.Flush($true)
} finally { $output.Dispose() }
exit $exitCode
