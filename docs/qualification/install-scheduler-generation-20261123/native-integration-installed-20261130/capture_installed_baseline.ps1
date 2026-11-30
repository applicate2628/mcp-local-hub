# Source-bound installed Product observation and private recovery copy.
# This script never invokes Product, changes a task, probes a process, or writes
# an installed path. Backups are written only under the new OutputRoot;
# Add-Type uses the separately assigned D: compiler TEMP/TMP.
[CmdletBinding()]
param([Parameter(Mandatory = $true)][string]$OutputRoot)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)
$Utf8 = [System.Text.UTF8Encoding]::new($false)
$WorkRoot = '@WORK@'
$FileLimit = 4MB
$BinaryLimit = 512MB
$Names = @(
    @{ role = 'autostart'; name = '\mcp-local-hub-supervisor' },
    @{ role = 'liveness'; name = '\mcp-local-hub-liveness' },
    @{ role = 'legacy-watchdog'; name = '\mcp-local-hub-watchdog' },
    @{ role = 'hub-weekly-refresh'; name = '\mcp-local-hub-weekly-refresh' },
    @{ role = 'workspace-weekly-refresh'; name = '\mcp-local-hub-workspace-weekly-refresh' }
)

function Hash-Bytes([byte[]]$Bytes) {
    $h = [System.Security.Cryptography.SHA256]::Create()
    try { return ([BitConverter]::ToString($h.ComputeHash($Bytes))).Replace('-', '').ToLowerInvariant() }
    finally { $h.Dispose() }
}

function New-ExactFile([string]$Path, [byte[]]$Bytes) {
    $s = [System.IO.File]::Open($Path, [System.IO.FileMode]::CreateNew, [System.IO.FileAccess]::Write, [System.IO.FileShare]::None)
    try { $s.Write($Bytes, 0, $Bytes.Length); $s.Flush($true) } finally { $s.Dispose() }
    return @{ bytes = $Bytes.Length; sha256 = (Hash-Bytes $Bytes) }
}

function Save-Json([string]$Path, $Value) {
    $text = ($Value | ConvertTo-Json -Depth 24 -Compress) + "`n"
    return New-ExactFile $Path ($Utf8.GetBytes($text))
}

function Assert-WorkPath([string]$Path) {
    $full = [System.IO.Path]::GetFullPath($Path)
    if (-not $full.StartsWith($WorkRoot + '\', [StringComparison]::OrdinalIgnoreCase)) { throw 'OUTPUT_OUTSIDE_AUTHORIZED_WORK_ROOT' }
    return $full
}

function Assert-NoReparseAncestors([string]$Path) {
    $p = [System.IO.Path]::GetFullPath($Path)
    while ($p) {
        $item = Get-Item -LiteralPath $p -Force
        if (($item.Attributes -band [System.IO.FileAttributes]::ReparsePoint) -ne 0) { throw 'REPARSE_PATH_REQUIRES_ROOT_REVIEW' }
        $next = [System.IO.Path]::GetDirectoryName($p)
        if ($next -eq $p) { break }
        $p = $next
    }
}

function Error-Codes($Exception) {
    $codes = @()
    while ($null -ne $Exception) {
        $codes += ('0x{0:X8}' -f ([long]$Exception.HResult -band 0xffffffffL))
        $Exception = $Exception.InnerException
    }
    return @($codes | Select-Object -Unique)
}

function Release-Com($Object) {
    if ($null -ne $Object -and [System.Runtime.InteropServices.Marshal]::IsComObject($Object)) {
        [void][System.Runtime.InteropServices.Marshal]::FinalReleaseComObject($Object)
    }
}

function Xml-Text($Node, [string]$XPath, $Namespaces) {
    $found = $Node.SelectSingleNode($XPath, $Namespaces)
    if ($null -eq $found) { return $null }
    return [string]$found.InnerText
}

function Read-Task($Folder, $Target, [bool]$Save) {
    $task = $null
    try { $task = $Folder.GetTask($Target.name.TrimStart('\')) }
    catch {
        $codes = @(Error-Codes $_.Exception)
        if ($codes -contains '0x80070002') { return [ordered]@{ role = $Target.role; name = $Target.name; observation = 'absent'; hresult_codes = $codes } }
        throw
    }
    try {
        $xml = [string]$task.Xml
        $sddl = [string]$task.GetSecurityDescriptor(7) # OWNER | GROUP | DACL; not SACL/credentials.
        $xmlBytes = [System.Text.Encoding]::Unicode.GetPreamble() + [System.Text.Encoding]::Unicode.GetBytes($xml)
        if ($xmlBytes.Length -gt $FileLimit) { throw 'TASK_XML_OVER_LIMIT' }
        $readerSettings = [System.Xml.XmlReaderSettings]::new()
        $readerSettings.DtdProcessing = [System.Xml.DtdProcessing]::Prohibit
        $readerSettings.XmlResolver = $null
        $textReader = [System.IO.StringReader]::new($xml)
        $reader = $null
        try {
            $reader = [System.Xml.XmlReader]::Create($textReader, $readerSettings)
            $doc = [System.Xml.XmlDocument]::new()
            $doc.XmlResolver = $null
            $doc.Load($reader)
        } finally {
            if ($null -ne $reader) { $reader.Dispose() }
            $textReader.Dispose()
        }
        $ns = [System.Xml.XmlNamespaceManager]::new($doc.NameTable)
        $ns.AddNamespace('t', $doc.DocumentElement.NamespaceURI)
        $principals = @()
        foreach ($p in $doc.SelectNodes('/t:Task/t:Principals/t:Principal', $ns)) {
            $principals += [ordered]@{ user_id = (Xml-Text $p 't:UserId' $ns); group_id = (Xml-Text $p 't:GroupId' $ns); logon_type = (Xml-Text $p 't:LogonType' $ns); run_level = (Xml-Text $p 't:RunLevel' $ns) }
        }
        $actions = @()
        foreach ($a in $doc.SelectNodes('/t:Task/t:Actions/*', $ns)) {
            $actionArguments = Xml-Text $a 't:Arguments' $ns
            $role = 'unrecognized'
            if ($actionArguments -match '^\s*(gui|supervise|watchdog|weekly-refresh|workspace|restart|scheduler)(?=\s|$)') { $role = $Matches[1] }
            $actions += [ordered]@{
                kind = [string]$a.LocalName; command = (Xml-Text $a 't:Command' $ns)
                working_directory = (Xml-Text $a 't:WorkingDirectory' $ns); observed_command_role = $role
                arguments_utf8_sha256 = (Hash-Bytes ($Utf8.GetBytes([string]$actionArguments)))
                strict_mode_token_present = [bool]($actionArguments -match '(?:^|\s)--strict-mode(?:\s|$)')
                ensure_alive_token_present = [bool]($actionArguments -match '(?:^|\s)--ensure-alive(?:\s|$)')
            }
        }
        $triggers = @()
        foreach ($t in $doc.SelectNodes('/t:Task/t:Triggers/*', $ns)) {
            $triggers += [ordered]@{ kind = [string]$t.LocalName; start_boundary = (Xml-Text $t 't:StartBoundary' $ns); end_boundary = (Xml-Text $t 't:EndBoundary' $ns); enabled_xml = (Xml-Text $t 't:Enabled' $ns) }
        }
        if ($Save) {
            [void](New-ExactFile (Join-Path $OutputRoot ($Target.role + '.task.xml')) $xmlBytes)
            [void](New-ExactFile (Join-Path $OutputRoot ($Target.role + '.task.sddl.txt')) ($Utf8.GetBytes($sddl)))
        }
        return [ordered]@{
            role = $Target.role; name = $Target.name; observation = 'present'
            task_enabled = [bool]$task.Enabled; runtime_state_code = [int]$task.State
            xml_bytes = $xmlBytes.Length; xml_sha256 = (Hash-Bytes $xmlBytes)
            sddl_sha256 = (Hash-Bytes ($Utf8.GetBytes($sddl))); principals = $principals; actions = $actions; triggers = $triggers
        }
    } finally { Release-Com $task }
}

function Read-FileRecord($Target, [bool]$Save) {
    $path = [string]$Target.path
    $limit = $(if ($Target.kind -eq 'binary-member') { $BinaryLimit } else { $FileLimit })
    $stream = $null
    try {
        # Opening the exact file distinguishes typed absence from access denial.
        $stream = [System.IO.File]::Open($path, [System.IO.FileMode]::Open, [System.IO.FileAccess]::Read, ([System.IO.FileShare]::ReadWrite -bor [System.IO.FileShare]::Delete))
    } catch {
        $codes = @(Error-Codes $_.Exception)
        if (($codes -contains '0x80070002') -or ($codes -contains '0x80070003')) { return [ordered]@{ role = $Target.role; path = $path; kind = $Target.kind; observation = 'absent'; hresult_codes = $codes } }
        if ($Target.kind -eq 'runtime-observation') { return [ordered]@{ role = $Target.role; path = $path; kind = $Target.kind; observation = 'unknown'; hresult_codes = $codes } }
        throw
    }
    try {
        Assert-NoReparseAncestors $path
        $length = $stream.Length
        if ($length -gt $limit) { throw 'EXACT_FILE_OVER_LIMIT' }
        $sddl = (Get-Acl -LiteralPath $path).GetSecurityDescriptorSddlForm([System.Security.AccessControl.AccessControlSections]::Access -bor [System.Security.AccessControl.AccessControlSections]::Owner -bor [System.Security.AccessControl.AccessControlSections]::Group)
        $hasher = [System.Security.Cryptography.SHA256]::Create()
        try { $sha = ([BitConverter]::ToString($hasher.ComputeHash($stream))).Replace('-', '').ToLowerInvariant() } finally { $hasher.Dispose() }
        if ($stream.Length -ne $length) { throw 'FILE_LENGTH_CHANGED_DURING_READ' }
        $row = [ordered]@{ role = $Target.role; path = $path; kind = $Target.kind; observation = 'present'; bytes = $length; sha256 = $sha; sddl_sha256 = (Hash-Bytes ($Utf8.GetBytes($sddl))); private_copy = [bool]$Target.copy }
        if ($Save -and $Target.copy) {
            $stream.Position = 0
            $destination = Join-Path $OutputRoot ($Target.role + '.original.bin')
            $copy = [System.IO.File]::Open($destination, [System.IO.FileMode]::CreateNew, [System.IO.FileAccess]::Write, [System.IO.FileShare]::None)
            try {
                $buffer = [byte[]]::new(1MB)
                [long]$remaining = $length
                while ($remaining -gt 0) {
                    $count = [int][Math]::Min([long]$buffer.Length, $remaining)
                    $n = $stream.Read($buffer, 0, $count)
                    if ($n -eq 0) { throw 'SHORT_PRIVATE_BACKUP_READ' }
                    $copy.Write($buffer, 0, $n)
                    $remaining -= $n
                }
                if ($stream.ReadByte() -ne -1) { throw 'FILE_GREW_DURING_PRIVATE_COPY' }
                $copy.Flush($true)
            } finally { $copy.Dispose() }
            $verification = [System.IO.File]::OpenRead($destination)
            $copyHasher = [System.Security.Cryptography.SHA256]::Create()
            try {
                $copySha = ([BitConverter]::ToString($copyHasher.ComputeHash($verification))).Replace('-', '').ToLowerInvariant()
                if ($verification.Length -ne $length -or $copySha -ne $sha) { throw 'PRIVATE_BACKUP_READBACK_DIFFERS' }
            } finally {
                $copyHasher.Dispose()
                $verification.Dispose()
            }
            [void](New-ExactFile (Join-Path $OutputRoot ($Target.role + '.file.sddl.txt')) ($Utf8.GetBytes($sddl)))
        }
        return $row
    } catch {
        # A held runtime file is an unknown observation, not evidence of a dead
        # owner. Keep configuration backups useful without probing that owner.
        if ($Target.kind -eq 'runtime-observation') { return [ordered]@{ role = $Target.role; path = $path; kind = $Target.kind; observation = 'unknown'; hresult_codes = @(Error-Codes $_.Exception) } }
        throw
    } finally { if ($null -ne $stream) { $stream.Dispose() } }
}

function Stable-Key($Row) {
    if ($Row.observation -eq 'absent') { return 'absent' }
    if ($Row.observation -eq 'unknown') { return ('unknown:' + ($Row.hresult_codes -join ',')) }
    if ($Row.Contains('xml_sha256')) { return ($Row.xml_sha256 + ':' + $Row.sddl_sha256 + ':' + $Row.task_enabled) }
    return ($Row.sha256 + ':' + $Row.bytes + ':' + $Row.sddl_sha256)
}

function Read-DirectoryAcl([string]$Role, [string]$Path, [bool]$Save) {
    try { $attributes = [System.IO.File]::GetAttributes($Path) }
    catch {
        $codes = @(Error-Codes $_.Exception)
        if (($codes -contains '0x80070002') -or ($codes -contains '0x80070003')) { return [ordered]@{ role = $Role; path = $Path; observation = 'absent' } }
        throw
    }
    if (($attributes -band [IO.FileAttributes]::Directory) -eq 0) { throw 'STATE_PARENT_IS_NOT_DIRECTORY' }
    Assert-NoReparseAncestors $Path
    $sddl = (Get-Acl -LiteralPath $Path).GetSecurityDescriptorSddlForm([System.Security.AccessControl.AccessControlSections]::Access -bor [System.Security.AccessControl.AccessControlSections]::Owner -bor [System.Security.AccessControl.AccessControlSections]::Group)
    $bytes = $Utf8.GetBytes($sddl)
    if ($Save) { [void](New-ExactFile (Join-Path $OutputRoot ($Role + '.directory.sddl.txt')) $bytes) }
    return [ordered]@{ role = $Role; path = $Path; observation = 'present'; sha256 = (Hash-Bytes $bytes); bytes = $bytes.Length; sddl_sha256 = (Hash-Bytes $bytes) }
}

$OutputRoot = Assert-WorkPath $OutputRoot
if (Test-Path -LiteralPath $OutputRoot) { throw 'OUTPUT_ALREADY_EXISTS_PRESERVE_PRIOR_RESULT' }
Assert-NoReparseAncestors ([System.IO.Path]::GetDirectoryName($OutputRoot))
foreach ($key in @('TEMP', 'TMP')) {
    $value = [Environment]::GetEnvironmentVariable($key)
    if (-not $value) { throw 'TEMP_ENV_MISSING' }
    [void](Assert-WorkPath $value)
}
$identity = [System.Security.Principal.WindowsIdentity]::GetCurrent()
try { $Sid = $identity.User.Value } finally { $identity.Dispose() }
[void][System.IO.Directory]::CreateDirectory($OutputRoot)
$acl = [System.Security.AccessControl.DirectorySecurity]::new()
$acl.SetAccessRuleProtection($true, $false)
$sidObject = [System.Security.Principal.SecurityIdentifier]::new($Sid)
$acl.SetOwner($sidObject)
foreach ($principal in @($sidObject, [System.Security.Principal.SecurityIdentifier]::new('S-1-5-18'))) {
    $rule = [System.Security.AccessControl.FileSystemAccessRule]::new($principal, [System.Security.AccessControl.FileSystemRights]::FullControl, ([System.Security.AccessControl.InheritanceFlags]::ContainerInherit -bor [System.Security.AccessControl.InheritanceFlags]::ObjectInherit), [System.Security.AccessControl.PropagationFlags]::None, [System.Security.AccessControl.AccessControlType]::Allow)
    $acl.AddAccessRule($rule)
}
Set-Acl -LiteralPath $OutputRoot -AclObject $acl
$actualAcl = Get-Acl -LiteralPath $OutputRoot
if (-not $actualAcl.AreAccessRulesProtected) { throw 'PRIVATE_OUTPUT_DACL_NOT_PROTECTED' }
$actualRules = @($actualAcl.GetAccessRules($true, $true, [System.Security.Principal.SecurityIdentifier]))
if ($actualRules.Count -ne 2) { throw 'PRIVATE_OUTPUT_DACL_UNEXPECTED_RULES' }
foreach ($rule in $actualRules) {
    if ($rule.IsInherited -or $rule.AccessControlType -ne 'Allow' -or $rule.IdentityReference.Value -notin @($Sid, 'S-1-5-18') -or $rule.FileSystemRights -ne 'FullControl') { throw 'PRIVATE_OUTPUT_DACL_UNEXPECTED_RULE' }
}

# Add-Type's compiler temporary files inherit the controller's validated D: TEMP.
Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
public static class InstalledAcceptanceKnownFolder {
    [DllImport("shell32.dll", CharSet=CharSet.Unicode)]
    static extern int SHGetKnownFolderPath(ref Guid id, uint flags, IntPtr token, out IntPtr path);
    public static string LocalAppData() {
        Guid id = new Guid("f1b32785-6fba-4fcf-9d55-7b8e7f157091");
        IntPtr path; int result = SHGetKnownFolderPath(ref id, 0, IntPtr.Zero, out path);
        try { if (result != 0) Marshal.ThrowExceptionForHR(result); return Marshal.PtrToStringUni(path); }
        finally { if (path != IntPtr.Zero) Marshal.FreeCoTaskMem(path); }
    }
}
'@
$known = [InstalledAcceptanceKnownFolder]::LocalAppData()
$state = Join-Path $known 'mcp-local-hub'
$userProfile = [Environment]::GetEnvironmentVariable('USERPROFILE')
if (-not $userProfile) { throw 'USERPROFILE_REQUIRED_FOR_CANONICAL_LAYOUT_OBSERVATION' }
$settingsBase = [Environment]::GetEnvironmentVariable('LOCALAPPDATA')
$settingsSource = 'LOCALAPPDATA'
if (-not $settingsBase) { $settingsBase = [Environment]::GetEnvironmentVariable('XDG_DATA_HOME'); $settingsSource = 'XDG_DATA_HOME' }
if (-not $settingsBase) { $settingsBase = Join-Path $userProfile '.local\share'; $settingsSource = 'USERPROFILE fallback' }
$settingsPath = Join-Path $settingsBase 'mcp-local-hub\gui-preferences.yaml'
$bin = Join-Path $userProfile '.local\bin'
$files = @(
    @{ role = 'gui-preferences'; path = $settingsPath; kind = 'configuration'; copy = $true },
    @{ role = 'supervisor-intent'; path = (Join-Path $state 'supervisor-intent.json'); kind = 'configuration'; copy = $true },
    @{ role = 'strict-mode-breadcrumb'; path = (Join-Path $state 'strict-mode-mutation-incomplete.json'); kind = 'configuration'; copy = $true },
    @{ role = 'supervisor-state'; path = (Join-Path $state 'supervisor-state.json'); kind = 'runtime-observation'; copy = $false },
    @{ role = 'supervisor-lock'; path = (Join-Path $state 'supervisor.lock'); kind = 'runtime-observation'; copy = $false },
    @{ role = 'canonical-entry'; path = (Join-Path $bin 'mcphub.exe'); kind = 'binary-member'; copy = $true },
    @{ role = 'product-image'; path = (Join-Path $bin 'mcphub-product\mcphub.exe'); kind = 'binary-member'; copy = $true },
    @{ role = 'product-identity'; path = (Join-Path $bin 'windows-product-identity.json'); kind = 'identity-observation'; copy = $true }
)
$started = [DateTime]::UtcNow.ToString('o')
$service = $null
$folder = $null
try {
    $service = New-Object -ComObject 'Schedule.Service'
    $service.Connect()
    $folder = $service.GetFolder('\')
    $directoriesBefore = @((Read-DirectoryAcl 'state-root' $state $true), (Read-DirectoryAcl 'settings-parent' ([IO.Path]::GetDirectoryName($settingsPath)) $true))
    $tasksBefore = @($Names | ForEach-Object { Read-Task $folder $_ $true })
    $filesBefore = @($files | ForEach-Object { Read-FileRecord $_ $true })
    $filesAfter = @($files | ForEach-Object { Read-FileRecord $_ $false })
    $tasksAfter = @($Names | ForEach-Object { Read-Task $folder $_ $false })
    $directoriesAfter = @((Read-DirectoryAcl 'state-root' $state $false), (Read-DirectoryAcl 'settings-parent' ([IO.Path]::GetDirectoryName($settingsPath)) $false))
} finally { Release-Com $folder; Release-Com $service }
$differences = @()
for ($i = 0; $i -lt $tasksBefore.Count; $i++) { if ((Stable-Key $tasksBefore[$i]) -ne (Stable-Key $tasksAfter[$i])) { $differences += ('task:' + $tasksBefore[$i].role) } }
for ($i = 0; $i -lt $filesBefore.Count; $i++) { if ((Stable-Key $filesBefore[$i]) -ne (Stable-Key $filesAfter[$i])) { $differences += ('file:' + $filesBefore[$i].role) } }
for ($i = 0; $i -lt $directoriesBefore.Count; $i++) { if ((Stable-Key $directoriesBefore[$i]) -ne (Stable-Key $directoriesAfter[$i])) { $differences += ('directory-acl:' + $directoriesBefore[$i].role) } }
$restoreBlockers = @()
foreach ($task in $tasksAfter) {
    if ($task.observation -ne 'present') { continue }
    if ($task.principals.Count -ne 1 -or $task.principals[0].user_id -ne $Sid -or $task.principals[0].logon_type -ne 'InteractiveToken') { $restoreBlockers += ('task-principal-needs-original-restore-owner:' + $task.role) }
    if ($task.runtime_state_code -in @(2, 4)) { $restoreBlockers += ('task-active-at-observation:' + $task.role) }
}
$report = [ordered]@{
    schema = 'a-installed-baseline-private-backup-v1'; status = $(if ($differences.Count) { 'OBSERVED_CHANGE_RETAIN_BACKUP_DO_NOT_MUTATE' } else { 'TWO_PASS_STABLE_METADATA_ROOT_REVIEW_REQUIRED' })
    started_utc = $started; finished_utc = [DateTime]::UtcNow.ToString('o'); current_user_sid = $Sid
    source_contract_head = '004c54b8f564d9cd93a9662a1f8def4f56bbc3d5'; source_overlay_head = '9566953d00ba509686caff50ff050bad405731ce'
    installed_binary_source_qualification = 'NOT_ESTABLISHED_BY_THIS_OBSERVER'
    entry_set_coverage = 'Exact installed entry/Product/identity trio is copied. Identity/compiled-registry admission and any additional current runtime-payload member remain for the original Product owner; no one-executable assumption.'
    output_root = $OutputRoot; state_path = $state; state_resolution = 'SHGetKnownFolderPath(FOLDERID_LocalAppData), flags=0'
    settings_path = $settingsPath; settings_resolution = $settingsSource; canonical_directory = $bin
    settings_and_state_paths_equal = [string]::Equals([IO.Path]::GetDirectoryName($settingsPath), $state, [StringComparison]::OrdinalIgnoreCase)
    tasks_before = $tasksBefore; tasks_after = $tasksAfter; files_before = $filesBefore; files_after = $filesAfter; directory_acls_before = $directoriesBefore; directory_acls_after = $directoriesAfter
    changed_between_passes = $differences; task_restore_review_blockers = $restoreBlockers
    private_output_dacl_sddl = $actualAcl.GetSecurityDescriptorSddlForm([System.Security.AccessControl.AccessControlSections]::Access -bor [System.Security.AccessControl.AccessControlSections]::Owner -bor [System.Security.AccessControl.AccessControlSections]::Group)
    representation = 'Task COM Xml strings are saved as UTF-16LE with BOM; these are explicitly encoded strings, not claimed original Scheduler storage bytes. File copies preserve original bytes. Task arguments, intent payload, and config contents remain only in private files.'
    scope = 'Five exact task getters; eight exact file paths; ACL metadata of the two resolved configuration parent directories and reparse checks on their path ancestors. Configuration copies cover the first autorun OFF/strict policy stage. No task mutation, process probe, Product invocation, registry write, recursive scan, or installed-path write.'
    limits = @('Two stable observations are not an atomic host snapshot or ownership/generation authority.', 'Task SDDL includes owner/group/DACL only; stored credentials, SACL, running process state, and Scheduler history are not backed up.', 'The installed entry/Product/identity trio is copied but not admitted; any additional identity-v2 runtime payload needs separate exact-member binding. Full setup/client configuration/whole Product restoration remains outside this packet.', 'Lock/runtime records are observations, never an instruction to overwrite/delete a live owner or replay a PID.')
}
$manifest = Save-Json (Join-Path $OutputRoot 'baseline-manifest.json') $report
[ordered]@{ schema = 'a-installed-baseline-completion-v1'; status = $report.status; output_root = $OutputRoot; manifest_bytes = $manifest.bytes; manifest_sha256 = $manifest.sha256; fixed_tasks = 5; exact_files = 8; differences = $differences; task_restore_review_blockers = $restoreBlockers; native_product_mutation = $false } | ConvertTo-Json -Depth 5 -Compress
if ($differences.Count) { exit 3 }
