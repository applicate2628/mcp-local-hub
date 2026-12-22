$ErrorActionPreference = 'Stop'
$backup = '@WORK@\functional-route-20261126\a-installed-baseline-20261130-root38-v3'
$manifestPath = Join-Path $backup 'baseline-manifest.json'
if ((Get-FileHash -LiteralPath $manifestPath -Algorithm SHA256).Hash.ToLowerInvariant() -cne '2acb3106456effa81f111c56a407ef96d282be9d78dfffec52ba3ffc256ab682') { throw 'Original baseline manifest changed' }
$manifest = Get-Content -LiteralPath $manifestPath -Raw -Encoding UTF8 | ConvertFrom-Json
$acl = Get-Acl -LiteralPath $backup
if (-not $acl.AreAccessRulesProtected -or $acl.Sddl -cne $manifest.private_output_dacl_sddl) { throw 'Private backup custody changed' }
$canonical = '@INSTALLED_WORKING_DIRECTORY@'
$out = Join-Path $backup 'nested-identity-v2-supplement-20261130-root38-v1'
if (Test-Path -LiteralPath $out) { throw 'Supplement output already exists' }
function Assert-UnlinkedPath([string]$Path) {
    $cursor = [IO.Path]::GetFullPath($Path)
    while ($cursor) {
        $item = Get-Item -LiteralPath $cursor -Force -ErrorAction Stop
        if (($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) { throw 'Linked path refused' }
        $parent = [IO.Directory]::GetParent($cursor)
        if ($null -eq $parent) { break }
        $cursor = $parent.FullName
    }
}
function Get-ExactMetadata([string]$Path) {
    Assert-UnlinkedPath $Path
    $before = Get-Item -LiteralPath $Path -Force
    if ($before.PSIsContainer) { throw 'Expected regular file' }
    $length = [int64]$before.Length
    $mtime = $before.LastWriteTimeUtc.ToString('o')
    $hash = (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant()
    $after = Get-Item -LiteralPath $Path -Force
    if ($length -ne $after.Length -or $mtime -cne $after.LastWriteTimeUtc.ToString('o')) { throw 'File changed during metadata read' }
    return [pscustomobject]@{ path=$Path; bytes=$length; sha256=$hash; mtime_utc=$mtime }
}
function Write-NewBytes([string]$Path, [byte[]]$Bytes) {
    $stream = [IO.File]::Open($Path, [IO.FileMode]::CreateNew, [IO.FileAccess]::Write, [IO.FileShare]::Read)
    try { $stream.Write($Bytes,0,$Bytes.Length); $stream.Flush($true) }
    finally { $stream.Dispose() }
}
Assert-UnlinkedPath $backup
$entry = Join-Path $canonical 'mcphub.exe'
$product = Join-Path $canonical 'mcphub-product\mcphub.exe'
$identityPath = Join-Path $canonical 'mcphub-product\windows-product-identity.json'
$payloadPath = Join-Path $canonical 'mcphub-product\runtime-payload.json'
$paths = @($entry,$product,$identityPath,$payloadPath)
$beforeRows = @($paths | ForEach-Object { Get-ExactMetadata $_ })
if ($beforeRows[0].bytes -ne 10347008 -or $beforeRows[0].sha256 -cne '07c60551568c356ab7418ee368271fb1eb83d62698adf532490d8b9d86e3bca0') { throw 'Launcher differs from original observer' }
if ($beforeRows[1].bytes -ne 48395776 -or $beforeRows[1].sha256 -cne 'adfcfaa0c534650489f20c869251df84e527cd15880700ee2f71bb7022be2219') { throw 'Product differs from original observer' }
if ($beforeRows[2].bytes -ne 600 -or $beforeRows[3].bytes -ne 1062) { throw 'Nested document length differs from initial observation' }
$identityBytes = [IO.File]::ReadAllBytes($identityPath)
$payloadBytes = [IO.File]::ReadAllBytes($payloadPath)
$utf8 = New-Object Text.UTF8Encoding($false,$true)
$identity = $utf8.GetString($identityBytes) | ConvertFrom-Json
$payload = $utf8.GetString($payloadBytes) | ConvertFrom-Json
if ($identity.schema -cne 'windows-product-identity-v2' -or $identity.role -cne 'product' -or $identity.filename -cne 'mcphub.exe' -or $identity.subsystem -ne 2 -or $identity.machine -ne 34404) { throw 'Unexpected nested identity contract' }
if ($identity.version -cne '0.4.67' -or $identity.commit -cne 'b01b4969940bf3a3d8cc36f39e35de0043857081' -or $identity.build_date -cne '2026-11-24T19:32:51Z') { throw 'Product metadata differs from native role observation' }
if ($identity.source_epoch -cne '7ae7e0d2c98ecc2639f0a6c2d06e57fbef4b4833f15b679fc43fa89ba110aa20' -or $identity.launcher_sha256 -cne $beforeRows[0].sha256 -or $identity.sha256 -cne $beforeRows[1].sha256) { throw 'Original identity does not bind installed images' }
if ($identity.runtime_payload_path -cne 'runtime-payload.json' -or $identity.runtime_payload_sha256 -cne $beforeRows[3].sha256 -or $beforeRows[3].sha256 -cne '7f5561da5892891bcf622bd831a95500008b7fdca0cf1649982eb32f9e9170bb') { throw 'Runtime index binding differs' }
if ($payload.schema -cne 'hub-runtime-payload-v1' -or $payload.target -cne 'win32-x64' -or (@($payload.components.id) -join ',') -cne 'python,uv') { throw 'Unexpected runtime cohort declaration' }
New-Item -ItemType Directory -Path $out -ErrorAction Stop | Out-Null
Write-NewBytes (Join-Path $out 'windows-product-identity.original.json') $identityBytes
Write-NewBytes (Join-Path $out 'runtime-payload.original.json') $payloadBytes
$copies = @((Get-ExactMetadata (Join-Path $out 'windows-product-identity.original.json')),(Get-ExactMetadata (Join-Path $out 'runtime-payload.original.json')))
if ($copies[0].sha256 -cne $beforeRows[2].sha256 -or $copies[1].sha256 -cne $beforeRows[3].sha256) { throw 'Private document copies differ' }
$afterRows = @($paths | ForEach-Object { Get-ExactMetadata $_ })
if (($beforeRows | ConvertTo-Json -Compress) -cne ($afterRows | ConvertTo-Json -Compress)) { throw 'Installed cohort changed between observations' }
if ((Get-Acl -LiteralPath $backup).Sddl -cne $manifest.private_output_dacl_sddl) { throw 'Private root ACL changed' }
$result = [pscustomobject]@{
    schema='a-installed-nested-identity-observation-v1'; status='STABLE_ORIGINAL_NESTED_DOCUMENTS_BOUND'; observed_utc=[DateTime]::UtcNow.ToString('o');
    original_baseline_sha256='2acb3106456effa81f111c56a407ef96d282be9d78dfffec52ba3ffc256ab682';
    before=$beforeRows; after=$afterRows; private_copies=$copies;
    installed_metadata=[pscustomobject]@{schema=$identity.schema;version=$identity.version;commit=$identity.commit;build_date=$identity.build_date;source_epoch=$identity.source_epoch;runtime_payload_schema=$payload.schema;runtime_components=@($payload.components.id)};
    root_v1_path_previous_scope='Only the V1 root identity path was absent; nested V2 identity exists.';
    full_runtime_tree_checked=$false; full_v4_backup_complete=$false; original_build_issuer_received=$false; installed_mutation=$false;
    scope='Two original documents copied privately; four installed files stable across metadata observations. No Product execution, runtime-tree admission or lifecycle authority.'
}
$json = $result | ConvertTo-Json -Depth 10
Write-NewBytes (Join-Path $out 'supplement-manifest.json') ($utf8.GetBytes($json + [char]10))
[Console]::WriteLine($json)
