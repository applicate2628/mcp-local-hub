param(
    [Parameter(Mandatory=$true)][string]$PublicationRoot,
    [Parameter(Mandatory=$true)][string]$ScopeRoot,
    [Parameter(Mandatory=$true)][string]$AuthorizedWorkRoot,
    [Parameter(Mandatory=$true)][string]$GitExe,
    [Parameter(Mandatory=$true)][string]$PythonExe,
    [Parameter(Mandatory=$true)][string]$SourceVerifier
)

$ErrorActionPreference = 'Stop'
$publicationHead = '785c49dd2bc63a969318fe822b0b14652c25ce38'
$baseCommit = '62c853e8a9e9b2817f5fcaf15018450b76798690'
$baseTree = '32b55d2e5708462a2bf4cddb4a5cc7143ddf59e4'
$targetTree = '67c13b8fc1317b4fd60e3135a3eb8a376fe01817'
$publicEvidence = Join-Path $PublicationRoot 'experiments\rust-process-owner\ffi\verification\stdio-consumer-2026-11-26'
$capsule = Join-Path $publicEvidence 'source-capsule-3ebe'
$continuation = Join-Path $publicEvidence 'continuation-363b'
$clock = Join-Path $continuation 'clock-diagnostic-20261129'
$baseOverlay = Join-Path $continuation 'testdata\zz_rust_adoption_stdio_consumer_windows_test.go'
$patch = Join-Path $capsule 'source.patch'
$clockPatch = Join-Path $clock 'clock-diagnostic.patch'

function Require-Hash([string]$Path, [long]$Bytes, [string]$Hash) {
    $item = Get-Item -LiteralPath $Path -Force
    if ($item.PSIsContainer -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0 -or
        $item.Length -ne $Bytes) {
        throw "Pinned input differs: $Path"
    }
    $hasher = [System.Security.Cryptography.SHA256]::Create()
    $stream = $null
    try {
        $stream = [IO.File]::OpenRead($Path)
        $actualHash = [BitConverter]::ToString($hasher.ComputeHash($stream)).Replace('-', '').ToLowerInvariant()
    } finally {
        try {
            if ($null -ne $stream) { $stream.Dispose() }
        } finally {
            $hasher.Dispose()
        }
    }
    if ($actualHash -ne $Hash) {
        throw "Pinned input differs: $Path"
    }
}

function Invoke-Git([string[]]$Arguments) {
    $output = & $GitExe @Arguments
    if ($LASTEXITCODE -ne 0) { throw "Git failed: $($Arguments -join ' ')" }
    return $output
}

$PublicationRoot = [IO.Path]::GetFullPath($PublicationRoot)
$ScopeRoot = [IO.Path]::GetFullPath($ScopeRoot)
$AuthorizedWorkRoot = [IO.Path]::GetFullPath($AuthorizedWorkRoot)
$separators = [char[]]@([IO.Path]::DirectorySeparatorChar, [IO.Path]::AltDirectorySeparatorChar)
$authorizedPrefix = $AuthorizedWorkRoot.TrimEnd($separators) + [IO.Path]::DirectorySeparatorChar
if ($ScopeRoot.Length -le $authorizedPrefix.Length -or
    -not $ScopeRoot.StartsWith($authorizedPrefix, [StringComparison]::OrdinalIgnoreCase)) {
    throw 'Scope must be a strict child of the explicitly authorized work root'
}
if (Test-Path -LiteralPath $ScopeRoot) { throw 'Scope already exists; do not overwrite or resume it implicitly' }
foreach ($directory in @($AuthorizedWorkRoot, (Split-Path -Parent $ScopeRoot))) {
    $item = Get-Item -LiteralPath $directory -Force
    if (-not $item.PSIsContainer -or ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) {
        throw 'Authorized root and scope parent must be ordinary directories'
    }
}
Require-Hash $patch 3471196 '10af6f1b1b179c04299c13024ca75b4dc868fb945574a3e941b34ac343d7c03e'
Require-Hash (Join-Path $capsule 'verify_capsule.py') 3844 '83142a14a81e41747ee2b1d82d2a99c217446f1b45ce1a9d799909bb27a95e1f'
Require-Hash $baseOverlay 11107 'c7218f274e9ef00906eff79975ca439f48974ef0fd9593f7198fc27a65a7b6c8'
Require-Hash $clockPatch 12002 'dfb29f476291606a67460e30412db8c436708adb1647e44ddb717a7c0484318c'

# This shell is a child of the unchanged original command owner. Environment
# changes affect this preparation process and its children only.
# Preserve installed configuration and gates. Refuse conflicting inherited
# repository addressing instead of silently redirecting another repository.
foreach ($name in @('GIT_DIR','GIT_COMMON_DIR','GIT_WORK_TREE','GIT_OBJECT_DIRECTORY','GIT_INDEX_FILE','GIT_ALTERNATE_OBJECT_DIRECTORIES')) {
    if ([Environment]::GetEnvironmentVariable($name)) { throw "Inherited Git addressing requires explicit review: $name" }
}
# Exact objects must not be replaced or fetched implicitly during reconstruction.
$env:GIT_NO_REPLACE_OBJECTS = '1'
$env:GIT_NO_LAZY_FETCH = '1'
$head = ((Invoke-Git -Arguments @('-C', $PublicationRoot, '-c', 'core.fsmonitor=false', 'rev-parse', 'HEAD')) -join "`n").Trim()
if ($head -ne $publicationHead) { throw 'Publication head differs' }
$publicObjects = ((Invoke-Git -Arguments @('-C', $PublicationRoot, 'rev-parse', '--path-format=absolute', '--git-path', 'objects')) -join "`n").Trim()
if (-not [IO.Path]::IsPathRooted($publicObjects)) { throw 'Public object-store path is not absolute' }
& $PythonExe -I -S -B (Join-Path $capsule 'verify_capsule.py') $capsule
if ($LASTEXITCODE -ne 0) { throw 'Capsule metadata/byte verification failed' }

[IO.Directory]::CreateDirectory($ScopeRoot) | Out-Null
$source = Join-Path $ScopeRoot 'source'
$bare = Join-Path $ScopeRoot 'rebuild.git'
[IO.Directory]::CreateDirectory($source) | Out-Null
Invoke-Git -Arguments @('-c', 'core.autocrlf=false', 'init', '--bare', $bare) | Out-Null
$env:GIT_ALTERNATE_OBJECT_DIRECTORIES = $publicObjects
$env:GIT_INDEX_FILE = Join-Path $ScopeRoot 'rebuild.index'
$gitScope = @(('--git-dir=' + $bare), ('--work-tree=' + $source),
    '-c', 'core.bare=false', '-c', 'core.fsmonitor=false',
    '-c', 'core.autocrlf=false', '-c', 'core.eol=lf')
$actualBaseTree = ((Invoke-Git -Arguments ($gitScope + @('rev-parse', ($baseCommit + '^{tree}')))) -join "`n").Trim()
if ($actualBaseTree -ne $baseTree) { throw 'Public base tree differs or is missing; no private fallback' }
Invoke-Git -Arguments ($gitScope + @('read-tree', $baseCommit)) | Out-Null
Invoke-Git -Arguments ($gitScope + @('apply', '--cached', '--binary', '--whitespace=nowarn', $patch)) | Out-Null
$actualTree = ((Invoke-Git -Arguments ($gitScope + @('write-tree'))) -join "`n").Trim()
if ($actualTree -ne $targetTree) { throw 'Reconstructed index tree differs' }
Invoke-Git -Arguments ($gitScope + @('checkout-index', '--all')) | Out-Null
& $PythonExe -I -S -B $SourceVerifier --inventory (Join-Path $capsule 'source-files.json') --source $source
if ($LASTEXITCODE -ne 0) { throw 'Complete materialized source census failed' }

# Reconstruct the published candidate in a separate data directory. Production
# Source still has no overlay; the fresh-DLL binding tool creates that later.
$overlayRoot = Join-Path $ScopeRoot 'overlay-input'
$candidate = Join-Path $overlayRoot 'internal\daemon\zz_rust_adoption_stdio_consumer_windows_test.go'
[IO.Directory]::CreateDirectory((Split-Path -Parent $candidate)) | Out-Null
[IO.File]::Copy($baseOverlay, $candidate, $false)
Invoke-Git -Arguments @('-C', $overlayRoot, '-c', 'core.autocrlf=false', 'apply', '--no-index', '--binary', '--whitespace=nowarn', $clockPatch) | Out-Null
Require-Hash $candidate 20103 '4a3bd69e328a0c534473e2925f67ce5529db137066f1d948aab6cdefdd07a8a9'
Require-Hash $patch 3471196 '10af6f1b1b179c04299c13024ca75b4dc868fb945574a3e941b34ac343d7c03e'
Require-Hash $baseOverlay 11107 'c7218f274e9ef00906eff79975ca439f48974ef0fd9593f7198fc27a65a7b6c8'

@{ schema='c-clock-public-source-preparation-v1'; status='PREPARED';
   source_commit='3ebe335a2f666a5279d7fafc31a6f4dc3feedff4'; source_tree=$actualTree;
   source=$source; candidate=$candidate; publication_head=$head; public_base=$baseCommit;
   source_has_git_admin=$false; publication_worktree_used_readonly=$true;
   private_ancestor_objects_imported=$false; builds_or_consumer_runs_performed=$false
} | ConvertTo-Json -Compress
