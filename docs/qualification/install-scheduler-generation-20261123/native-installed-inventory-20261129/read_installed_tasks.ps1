# Getter-only inventory of five source-defined root-folder tasks.
# No task enumeration, registration, execution, stop, deletion, or import.
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)

function Error-Codes($Exception) {
    $codes = @()
    $current = $Exception
    while ($null -ne $current) {
        $codes += ('0x{0:X8}' -f ([long]$current.HResult -band 0xffffffffL))
        $current = $current.InnerException
    }
    return @($codes | Select-Object -Unique)
}

function Xml-Text($Node, [string]$XPath, $Namespaces) {
    $found = $Node.SelectSingleNode($XPath, $Namespaces)
    if ($null -eq $found) { return $null }
    return [string]$found.InnerText
}

function Release-Com($Object) {
    if ($null -ne $Object -and [System.Runtime.InteropServices.Marshal]::IsComObject($Object)) {
        [void][System.Runtime.InteropServices.Marshal]::FinalReleaseComObject($Object)
    }
}

$targets = @(
    @{ role = 'autostart'; name = '\mcp-local-hub-supervisor' },
    @{ role = 'liveness'; name = '\mcp-local-hub-liveness' },
    @{ role = 'legacy-watchdog'; name = '\mcp-local-hub-watchdog' },
    @{ role = 'hub-weekly-refresh'; name = '\mcp-local-hub-weekly-refresh' },
    @{ role = 'workspace-weekly-refresh'; name = '\mcp-local-hub-workspace-weekly-refresh' }
)
$states = @{ 0 = 'Unknown'; 1 = 'Disabled'; 2 = 'Queued'; 3 = 'Ready'; 4 = 'Running' }
$rows = @()
$service = $null
$folder = $null
try {
    $service = New-Object -ComObject 'Schedule.Service'
    $service.Connect()
    $folder = $service.GetFolder('\')
    foreach ($target in $targets) {
        $task = $null
        try {
            $task = $folder.GetTask($target.name.TrimStart('\'))
            $settings = [System.Xml.XmlReaderSettings]::new()
            $settings.DtdProcessing = [System.Xml.DtdProcessing]::Prohibit
            $settings.XmlResolver = $null
            $text = [System.IO.StringReader]::new([string]$task.Xml)
            $reader = $null
            try {
                $reader = [System.Xml.XmlReader]::Create($text, $settings)
                $document = [System.Xml.XmlDocument]::new()
                $document.XmlResolver = $null
                $document.Load($reader)
            } finally {
                if ($null -ne $reader) { $reader.Dispose() }
                $text.Dispose()
            }
            $ns = [System.Xml.XmlNamespaceManager]::new($document.NameTable)
            $ns.AddNamespace('t', $document.DocumentElement.NamespaceURI)
            $owners = @()
            foreach ($principal in $document.SelectNodes('/t:Task/t:Principals/t:Principal', $ns)) {
                $owners += [ordered]@{
                    user_id = (Xml-Text $principal 't:UserId' $ns)
                    group_id = (Xml-Text $principal 't:GroupId' $ns)
                    logon_type = (Xml-Text $principal 't:LogonType' $ns)
                }
            }
            $actions = @()
            foreach ($action in $document.SelectNodes('/t:Task/t:Actions/*', $ns)) {
                $command = Xml-Text $action 't:Command' $ns
                $arguments = Xml-Text $action 't:Arguments' $ns
                $observedRole = 'unrecognized'
                if ($arguments -match '^\s*(gui|supervise|watchdog|weekly-refresh|scheduler)(?=\s|$)') {
                    $observedRole = $Matches[1]
                }
                $actions += [ordered]@{
                    kind = [string]$action.LocalName
                    command = $command
                    working_directory = (Xml-Text $action 't:WorkingDirectory' $ns)
                    observed_command_role = $observedRole
                    strict_mode_argument = [bool]($arguments -match '(?:^|\s)--strict-mode(?:\s|$)')
                    ensure_alive_argument = [bool]($arguments -match '(?:^|\s)--ensure-alive(?:\s|$)')
                    no_browser_argument = [bool]($arguments -match '(?:^|\s)--no-browser(?:\s|$)')
                    literal_command_under_work_area = [bool]($command -and $command.StartsWith('@WORK@\', [System.StringComparison]::OrdinalIgnoreCase))
                }
            }
            $triggers = @()
            foreach ($trigger in $document.SelectNodes('/t:Task/t:Triggers/*', $ns)) {
                $triggers += [ordered]@{
                    kind = [string]$trigger.LocalName
                    start_boundary = (Xml-Text $trigger 't:StartBoundary' $ns)
                    enabled_xml = (Xml-Text $trigger 't:Enabled' $ns)
                }
            }
            $state = [int]$task.State
            $rows += [ordered]@{
                role = $target.role
                name = $target.name
                observation = 'present'
                runtime_state_code = $state
                runtime_state = $states[$state]
                task_enabled = [bool]$task.Enabled
                settings_enabled_xml = (Xml-Text $document '/t:Task/t:Settings/t:Enabled' $ns)
                principals = $owners
                actions = $actions
                triggers = $triggers
            }
        } catch {
            $codes = @(Error-Codes $_.Exception)
            $absent = ($codes -contains '0x80070002')
            $rows += [ordered]@{
                role = $target.role
                name = $target.name
                observation = $(if ($absent) { 'absent' } else { 'unknown' })
                hresult_codes = $codes
            }
        } finally {
            Release-Com $task
        }
    }
} catch {
    $rows = @([ordered]@{ observation = 'connection-unavailable'; hresult_codes = @(Error-Codes $_.Exception) })
} finally {
    Release-Com $folder
    Release-Com $service
}

$identity = [System.Security.Principal.WindowsIdentity]::GetCurrent()
try { $currentSid = $identity.User.Value } finally { $identity.Dispose() }
[ordered]@{
    schema = 'a-installed-task-role-observation-v1'
    requested_fixed_names = $targets.Count
    current_user_sid = $currentSid
    rows = $rows
    scope = 'Five exact root-folder getters only. No task mutation, process action, service change, or filesystem scan.'
    representation = 'Selected metadata only. Null XML values mean the element was absent; no effective-default or ownership inference. Action arguments are not dumped or executed.'
} | ConvertTo-Json -Depth 10 -Compress
