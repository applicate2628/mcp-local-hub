# Request a single desktop dispatch. Only the original outer script receives the process.
[CmdletBinding(DefaultParameterSetName='Probe')]
param(
    [Parameter(Mandatory,ParameterSetName='Probe')][string]$ProbeFile,
    [Parameter(Mandatory,ParameterSetName='Launch')][string]$Full,
    [Parameter(Mandatory,ParameterSetName='Launch')][ValidatePattern('^[0-9a-f]{64}\z')][string]$ManifestSHA,
    [Parameter(Mandatory,ParameterSetName='Launch')][ValidatePattern('^[0-9a-f]{64}\z')][string]$OuterSHA
)
$ErrorActionPreference = 'Stop'
if ($PSVersionTable.PSEdition -ne 'Desktop' -or $PSVersionTable.PSVersion.Major -ne 5) {
    throw 'Use Windows PowerShell 5.1'
}
$cwd = (Get-Location).Path
$machine = [Environment]::MachineName
$session = [Diagnostics.Process]::GetCurrentProcess().SessionId
$target = if ($Full) { $Full } else { $ProbeFile }
foreach ($value in $target,$cwd) {
    if ($value -cnotmatch '^[A-Za-z]:\\[A-Za-z0-9_.\\-]+\z' -or $value.Split('\') -match '^\.\.?$') {
        throw 'An ordinary absolute path without spaces or quotes is required'
    }
}
if ($machine -cnotmatch '^[A-Za-z0-9-]{1,63}\z' -or $session -le 0) { throw 'Interactive desktop required' }

# Only validated literal operands enter the fixed command sent to the desktop.
$check = {
    $ErrorActionPreference = 'Stop'
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $session = [Diagnostics.Process]::GetCurrentProcess().SessionId
    if ([Environment]::MachineName -cne $args[0] -or $session -ne $args[1] -or
        (Get-Location).Path -ine $args[2] -or $PSVersionTable.PSEdition -ne 'Desktop' -or
        ([Security.Principal.WindowsPrincipal]$identity).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
        throw 'Ordinary desktop context required'
    }
}
if ($PSCmdlet.ParameterSetName -eq 'Probe') {
    if ($target -notmatch '\.json\z' -or (Test-Path -LiteralPath $target)) { throw 'Use a fresh probe JSON path' }
    $action = {
        $hash = [Security.Cryptography.SHA256]::Create()
        try { $sid = [BitConverter]::ToString($hash.ComputeHash([Text.Encoding]::UTF8.GetBytes($identity.User.Value))) }
        finally { $hash.Dispose() }
        $data = @{host=[Environment]::MachineName;session=$session;user_sid_sha256=$sid.Replace('-','').ToLowerInvariant()}
        $temp = $args[3] + '.writing'
        $stream = [IO.File]::Open($temp,'CreateNew','Write','None')
        try { $bytes = [Text.Encoding]::UTF8.GetBytes(($data | ConvertTo-Json)); $stream.Write($bytes,0,$bytes.Length) }
        finally { $stream.Dispose() }
        [IO.File]::Move($temp,$args[3])
    }
} else {
    if ($Full -cnotmatch '\\inputs\\full\z') { throw 'Expected the bound inputs\full directory' }
    $verify = {
        $outer = Join-Path $args[3] 'launch_full_final_original.ps1'
        $manifest = Join-Path $args[3] 'runtime-prepared-v1\runtime-manifest.json'
        $hash = [Security.Cryptography.SHA256]::Create()
        try {
            foreach ($file in $outer,$manifest) {
                $actual = [BitConverter]::ToString($hash.ComputeHash([IO.File]::ReadAllBytes($file))).Replace('-','').ToLowerInvariant()
                $expected = if ($file -eq $outer) { $args[4] } else { $args[5] }
                if ($actual -cne $expected) { throw 'Reviewed outer or manifest changed' }
            }
        } finally { $hash.Dispose() }
    }
    & $verify $machine $session $cwd $Full $OuterSHA $ManifestSHA
    $action = $verify.ToString() + [char]10 + '& $outer -ManifestSHA $args[5]' + [char]10 + 'exit $LASTEXITCODE'
}
$command = '& { ' + $check + [char]10 + $action + [char]10 + '} ' +
    "'$machine' $session '$cwd' '$target' '$OuterSHA' '$ManifestSHA'"
$arguments = '-NoLogo -NoProfile -NonInteractive -Command "' + $command + '"'
# IShellWindows.Item(VT_UI4) selects SWC_DESKTOP even with no open folder windows.
$desktop = (New-Object -ComObject Shell.Application).Windows().Item([uint32]8)
if ($null -eq $desktop) { throw 'No Explorer desktop available' }
$desktop.Document.Application.ShellExecute("$PSHOME\powershell.exe",$arguments,$cwd,'open',1)
Write-Output 'Desktop dispatch requested. Check the original controls before proceeding.'
