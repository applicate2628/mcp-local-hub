//go:build windows

package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"mcp-local-hub/internal/process"
)

const schedulerCOMDeadline = 15 * time.Second

const schedulerCOMUTF8Preamble = `$utf8=[System.Text.UTF8Encoding]::new($false);[Console]::InputEncoding=$utf8;[Console]::OutputEncoding=$utf8;`

type schedulerCOMRequest struct {
	Operation          string `json:"operation"`
	Name               string `json:"name,omitempty"`
	VisibleOnly        bool   `json:"visible_only,omitempty"`
	Prefix             string `json:"prefix,omitempty"`
	ExpectedCommand    string `json:"expected_command,omitempty"`
	ExpectedArguments  string `json:"expected_arguments,omitempty"`
	ExpectedWorkingDir string `json:"expected_working_dir,omitempty"`
	ExpectedRole       string `json:"expected_role,omitempty"`
	ExpectedXML        string `json:"expected_xml,omitempty"`
	ExpectedOwner      string `json:"expected_owner,omitempty"`
	ExpectedStrictMode *bool  `json:"expected_strict_mode,omitempty"`
	StartUnlessActive  bool   `json:"start_unless_active,omitempty"`
}

type schedulerCOMTask struct {
	Name  string `json:"name"`
	State int    `json:"state"`
	XML   string `json:"xml,omitempty"`
	Owner string `json:"owner,omitempty"`
}

type schedulerCOMResponse struct {
	OK              bool               `json:"ok"`
	Started         bool               `json:"started,omitempty"`
	AlreadyStarting bool               `json:"already_starting,omitempty"`
	Stopped         bool               `json:"stopped,omitempty"`
	Kind            string             `json:"kind,omitempty"`
	Phase           string             `json:"phase,omitempty"`
	HRESULT         uint32             `json:"hresult,omitempty"`
	Task            *schedulerCOMTask  `json:"task,omitempty"`
	Tasks           []schedulerCOMTask `json:"tasks,omitempty"`
}

// The script is fixed code. Request values arrive solely through JSON stdin;
// task names are never interpolated into PowerShell source.
const schedulerCOMScript = `$r=[Console]::In.ReadToEnd()|ConvertFrom-Json;try{
$readOperation=$r.operation -in @('list','status','export','observe_entrypoint_task','verify_owned_gui')
function Get-TaskProperty($object,[string]$name){
 if(!$readOperation -or $null -eq $object){return ,$object.$name}
 # Invoke the getter as a method. PowerShell property syntax can suppress
 # getter failures and return null, losing the native HRESULT.
 $property=$object.PSObject.Properties[$name]
 if($null -ne $property){return ,($property.get_Value())}
}
function Get-TaskOwner($task){
 $definition=Get-TaskProperty $task 'Definition'
 $principal=Get-TaskProperty $definition 'Principal'
 Get-TaskProperty $principal 'UserId'
}
function Get-TaskRow($task){
 [pscustomobject]@{
  name=Get-TaskProperty $task 'Name'
  state=[int](Get-TaskProperty $task 'State')
  xml=[string](Get-TaskProperty $task 'Xml')
  owner=[string](Get-TaskOwner $task)
 }
}
function Get-NativeHRESULT($exception){
 $native=$null;$last=$exception
 while($null -ne $exception){
  $last=$exception
  if($exception -is [System.Runtime.InteropServices.COMException]){$native=$exception.HResult}
  $exception=$exception.InnerException
 }
 if($null -eq $native){$native=$last.HResult}
 return [uint32]([int64]$native -band 0xffffffffL)
}
function Get-OwnerSID([string]$owner){
 if([string]::IsNullOrWhiteSpace($owner)){return ''}
 if($owner.StartsWith('S-1-')){return ([System.Security.Principal.SecurityIdentifier]::new($owner)).Value}
 return ([System.Security.Principal.NTAccount]::new($owner)).Translate([System.Security.Principal.SecurityIdentifier]).Value
}
function Test-OwnedDefinition($task,[string]$snapshot,$request){
 try{
  if([string]::IsNullOrWhiteSpace([string]$request.expected_owner)){return $false}
  $role=[string]$request.expected_role
  $run=$request.operation -ceq 'run_owned'
  if($run){
   if(@('gui','supervise') -cnotcontains $role){return $false}
  }elseif($role -cne 'gui'){return $false}
  $command=[string]$request.expected_command
  if($command -notmatch '^(?:[A-Za-z]:\\|\\\\[^\\]+\\[^\\]+\\)' -or [IO.Path]::GetFullPath($command) -ine $command){return $false}
  $settings=[System.Xml.XmlReaderSettings]::new();$settings.DtdProcessing=[System.Xml.DtdProcessing]::Prohibit;$settings.XmlResolver=$null
  $reader=[System.Xml.XmlReader]::Create([System.IO.StringReader]::new($snapshot),$settings)
  try{$doc=[System.Xml.XmlDocument]::new();$doc.XmlResolver=$null;$doc.Load($reader)}finally{$reader.Dispose()}
  $ns=[System.Xml.XmlNamespaceManager]::new($doc.NameTable);$ns.AddNamespace('t','http://schemas.microsoft.com/windows/2004/02/mit/task')
  if($doc.DocumentElement.LocalName -cne 'Task' -or $doc.DocumentElement.NamespaceURI -cne $ns.LookupNamespace('t')){return $false}
  foreach($path in @('/t:Task/t:RegistrationInfo','/t:Task/t:RegistrationInfo/t:URI','/t:Task/t:Principals','/t:Task/t:Principals/t:Principal','/t:Task/t:Principals/t:Principal/t:UserId','/t:Task/t:Settings','/t:Task/t:Actions','/t:Task/t:Actions/*','/t:Task/t:Actions/t:Exec','/t:Task/t:Actions/t:Exec/t:Command','/t:Task/t:Actions/t:Exec/t:Arguments')){
   if($doc.SelectNodes($path,$ns).Count -ne 1){return $false}
  }
  $uri=$doc.SelectSingleNode('/t:Task/t:RegistrationInfo/t:URI',$ns)
  $principal=$doc.SelectSingleNode('/t:Task/t:Principals/t:Principal',$ns)
  $owner=$doc.SelectSingleNode('/t:Task/t:Principals/t:Principal/t:UserId',$ns)
  $actions=$doc.SelectSingleNode('/t:Task/t:Actions',$ns)
  $exec=$doc.SelectSingleNode('/t:Task/t:Actions/t:Exec',$ns)
  $cmd=$exec.SelectSingleNode('t:Command',$ns);$args=$exec.SelectSingleNode('t:Arguments',$ns)
  $enabledNodes=$doc.SelectNodes('/t:Task/t:Settings/t:Enabled',$ns)
  if($enabledNodes.Count -gt 1 -or $doc.SelectNodes('/t:Task/t:Settings/*[local-name()="Enabled"]',$ns).Count -ne $enabledNodes.Count){return $false}
  # Task Scheduler settingsType defaults an omitted Enabled element to true.
  $xmlEnabled=$true
  if($enabledNodes.Count -eq 1){
   $enabled=$enabledNodes[0]
   if($enabled.SelectNodes('*').Count -ne 0){return $false}
   $xmlEnabled=[System.Xml.XmlConvert]::ToBoolean($enabled.InnerText.Trim())
  }
  foreach($node in @($uri,$owner,$cmd,$args)){if($node.SelectNodes('*').Count -ne 0){return $false}}
  if($exec.SelectNodes('*').Count -gt 3 -or $exec.SelectNodes('*[not(self::t:Command or self::t:Arguments or self::t:WorkingDirectory)]',$ns).Count -ne 0 -or $exec.SelectNodes('t:WorkingDirectory',$ns).Count -gt 1){return $false}
  if($uri.InnerText -cne [string]$request.name -or ('\'+[string](Get-TaskProperty $task 'Name')) -cne [string]$request.name -or $cmd.InnerText -ine $command){return $false}
  if([string]::IsNullOrWhiteSpace($principal.GetAttribute('id')) -or $actions.GetAttribute('Context') -cne $principal.GetAttribute('id')){return $false}
  if((Get-OwnerSID $owner.InnerText) -cne [string]$request.expected_owner -or (Get-OwnerSID ([string](Get-TaskOwner $task))) -cne [string]$request.expected_owner){return $false}
  if(!$run -and ($doc.SelectNodes('/t:Task/t:Triggers/*',$ns).Count -ne 1 -or $doc.SelectNodes('/t:Task/t:Triggers/t:LogonTrigger',$ns).Count -ne 1)){return $false}
  $expectedArgs=if($role -ceq 'gui'){'^gui\s+--no-browser(?:\s+--strict-mode)?$'}else{'^supervise(?:\s+--strict-mode)?$'}
  if($args.InnerText -cnotmatch $expectedArgs){return $false}
  if($run){
   if(!$xmlEnabled -or !$task.Enabled -or [int]$task.State -notin @(2,3,4)){return $false}
   $strict=$request.expected_strict_mode
   if($null -ne $strict -and ($strict -isnot [bool] -or $strict -ne $args.InnerText.EndsWith('--strict-mode',[System.StringComparison]::Ordinal))){return $false}
  }
  return $true
 }catch [System.Management.Automation.GetValueException]{
  if($readOperation){throw}
  return $false
 }catch{return $false}
}
function Test-OwnedWorkspaceAction($task,$request){
 $def=$task.Definition
 if([string]$task.Path -cne [string]$request.name -or [int]$def.Actions.Count -ne 1 -or [int]$def.Principal.LogonType -ne 3){return $false}
 $action=$def.Actions.Item(1)
 if([int]$action.Type -ne 0 -or [string]$action.Path -ine [string]$request.expected_command -or [string]$action.Arguments -cne [string]$request.expected_arguments -or [string]$action.WorkingDirectory -ine [string]$request.expected_working_dir){return $false}
 return (Get-OwnerSID ([string]$def.Principal.UserId)) -ceq [System.Security.Principal.WindowsIdentity]::GetCurrent().User.Value
}
$s=New-Object -ComObject 'Schedule.Service';$s.Connect();$f=$s.GetFolder('\');
# Named absence checks include hidden registrations. Isolating a failed list row keeps its visible-only scope.
$flags=1;if($r.operation -eq 'list' -or ($r.operation -eq 'observe_entrypoint_task' -and $r.visible_only)){$flags=0};$all=@($f.GetTasks($flags));$n=([string]$r.name).TrimStart('\');
if($r.operation -in @('observe_entrypoint_task','verify_owned_gui','delete_owned_gui')){
 $matches=@($all|Where-Object {(Get-TaskProperty $_ 'Name') -ieq $n});
 if($matches.Count -gt 1 -or ($matches.Count -eq 1 -and (Get-TaskProperty $matches[0] 'Name') -cne $n)){[pscustomobject]@{ok=$false;kind='task_definition_mismatch'}|ConvertTo-Json -Compress;exit}
}else{$matches=@($all|Where-Object {(Get-TaskProperty $_ 'Name') -ceq $n})}
$t=$matches[0];
if($r.operation -eq 'list'){$rows=@($all|Where-Object {(Get-TaskProperty $_ 'Name').StartsWith([string]$r.prefix)}|ForEach-Object{Get-TaskRow $_});[pscustomobject]@{ok=$true;tasks=$rows}|ConvertTo-Json -Compress -Depth 4;exit};
if($null -eq $t){[pscustomobject]@{ok=$false;kind='task_absent'}|ConvertTo-Json -Compress;exit};
if($r.operation -in @('run_owned','verify_owned_gui','delete_owned_gui')){
 $snapshot=[string](Get-TaskProperty $t 'Xml')
 if($r.operation -cne 'run_owned' -and $snapshot -cne [string]$r.expected_xml){[pscustomobject]@{ok=$false;kind='task_definition_mismatch'}|ConvertTo-Json -Compress;exit}
 if($matches.Count -ne 1 -or !(Test-OwnedDefinition $t $snapshot $r)){[pscustomobject]@{ok=$false;kind='task_definition_mismatch'}|ConvertTo-Json -Compress;exit}
 # The recovery caller owns the cooperative lease. These reads detect observed
 # drift; Task Scheduler exposes no atomic compare-and-mutate for external writers.
 $current=$f.GetTask($n)
 if([string](Get-TaskProperty $t 'Xml') -cne $snapshot -or [string](Get-TaskProperty $current 'Xml') -cne $snapshot -or !(Test-OwnedDefinition $current $snapshot $r)){
  [pscustomobject]@{ok=$false;kind='task_definition_mismatch'}|ConvertTo-Json -Compress;exit
 }
 if($r.operation -ceq 'verify_owned_gui'){[pscustomobject]@{ok=$true}|ConvertTo-Json -Compress;exit}
 if($r.operation -ceq 'delete_owned_gui'){$f.DeleteTask($current.Name,0);[pscustomobject]@{ok=$true}|ConvertTo-Json -Compress;exit}
 if($r.start_unless_active){
  # StopExisting can interrupt an active owner even when
  # RegisteredTask.State still reports Ready.
  $instances=@($current.GetInstances(0))
  $state=[int]$current.State
  if($state -notin @(2,3,4)){[pscustomobject]@{ok=$false;kind='task_definition_mismatch'}|ConvertTo-Json -Compress;exit}
  foreach($instance in $instances){
   if([string]$instance.Path -cne [string]$r.name -or [guid]$instance.InstanceGuid -eq [guid]::Empty -or [int]$instance.State -notin @(2,4)){
    [pscustomobject]@{ok=$false;kind='task_definition_mismatch'}|ConvertTo-Json -Compress;exit
   }
  }
  if($state -in @(2,4) -or $instances.Count -gt 0){[pscustomobject]@{ok=$true;already_starting=$true}|ConvertTo-Json -Compress;exit}
 }
 $running=$current.Run($null)
 if($null -eq $running){[pscustomobject]@{ok=$false;kind='scheduler_unavailable';phase='run_unconfirmed'}|ConvertTo-Json -Compress;exit}
 [pscustomobject]@{ok=$true;started=$true}|ConvertTo-Json -Compress;exit
};
if($r.operation -eq 'stop_owned_workspace'){
 $snapshot=[string]$t.Xml
 if($matches.Count -ne 1 -or !(Test-OwnedWorkspaceAction $t $r)){[pscustomobject]@{ok=$false;kind='task_definition_mismatch'}|ConvertTo-Json -Compress;exit}
 $instances=@($t.GetInstances(0))
 if($instances.Count -eq 0){[pscustomobject]@{ok=$false;kind='task_not_running'}|ConvertTo-Json -Compress;exit}
 $running=$instances[0]
 $instance=[guid]$running.InstanceGuid
 $current=$f.GetTask($n)
 $checked=@($current.GetInstances(0))
 if($instances.Count -ne 1 -or [string]$running.Path -cne [string]$r.name -or $instance -eq [guid]::Empty -or [int]$running.State -ne 4 -or [string]$t.Xml -cne $snapshot -or [string]$current.Xml -cne $snapshot -or !(Test-OwnedWorkspaceAction $current $r) -or $checked.Count -ne 1 -or [guid]$checked[0].InstanceGuid -ne $instance){
  [pscustomobject]@{ok=$false;kind='task_definition_mismatch'}|ConvertTo-Json -Compress;exit
 }
 # Stop only the original COM instance. A later instance cannot inherit authority.
 $running.Stop()
 $after=$f.GetTask($n)
 if([string]$after.Xml -cne $snapshot -or @($after.GetInstances(0)).Count -ne 0){
  [pscustomobject]@{ok=$false;kind='scheduler_unavailable';phase='stop_unconfirmed'}|ConvertTo-Json -Compress;exit
 }
 [pscustomobject]@{ok=$true;stopped=$true}|ConvertTo-Json -Compress;exit
};
if($r.operation -eq 'delete'){$f.DeleteTask($t.Name,0);[pscustomobject]@{ok=$true}|ConvertTo-Json -Compress;exit};
if($r.operation -eq 'stop'){if([int]$t.State -ne 4){[pscustomobject]@{ok=$false;kind='task_not_running'}|ConvertTo-Json -Compress;exit};$t.Stop(0);[pscustomobject]@{ok=$true}|ConvertTo-Json -Compress;exit};
if($r.operation -notin @('status','export','observe_entrypoint_task')){[pscustomobject]@{ok=$false;kind='scheduler_unavailable';phase='operation'}|ConvertTo-Json -Compress;exit};
[pscustomobject]@{ok=$true;task=(Get-TaskRow $t)}|ConvertTo-Json -Compress -Depth 4
}catch{
 $h=[uint32]([int64]$_.Exception.HResult -band 0xffffffffL);$kind='scheduler_unavailable'
 if($readOperation){
  $native=Get-NativeHRESULT $_.Exception
  if(('{0:X8}' -f $native) -eq '80070005'){$h=$native;$kind='permission_denied'}
 }
 [pscustomobject]@{ok=$false;kind=$kind;phase='com';hresult=$h}|ConvertTo-Json -Compress
}`

var schedulerCOMRun = func(ctx context.Context, request schedulerCOMRequest) (schedulerCOMResponse, error) {
	raw, err := json.Marshal(request)
	if err != nil {
		return schedulerCOMResponse{}, err
	}
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", schedulerCOMUTF8Preamble+schedulerCOMScript)
	process.NoConsole(cmd)
	cmd.Stdin = strings.NewReader(string(raw))
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return schedulerCOMResponse{}, fmt.Errorf("%w: timeout", ErrUnavailable)
	}
	if err != nil {
		return schedulerCOMResponse{}, fmt.Errorf("%w: bridge", ErrUnavailable)
	}
	var response schedulerCOMResponse
	if err := json.Unmarshal(out, &response); err != nil {
		return schedulerCOMResponse{}, fmt.Errorf("%w: protocol", ErrUnavailable)
	}
	return response, nil
}

func schedulerCOM(ctx context.Context, request schedulerCOMRequest) (schedulerCOMResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, schedulerCOMDeadline)
	defer cancel()
	response, err := schedulerCOMRun(ctx, request)
	if err != nil {
		return schedulerCOMResponse{}, fmt.Errorf("%w: bridge execution: %v", ErrUnavailable, err)
	}
	if response.OK {
		return response, nil
	}
	switch response.Kind {
	case "task_absent":
		return response, ErrTaskNotFound
	case "task_not_running":
		return response, ErrTaskNotRunning
	case "permission_denied":
		return response, ErrPermissionDenied
	case "task_corrupt":
		return response, ErrTaskCorrupt
	case "task_definition_mismatch":
		return response, fmt.Errorf("%w: guarded task definition mismatch", ErrTaskCorrupt)
	default:
		return response, fmt.Errorf("%w: %s", ErrUnavailable, response.Phase)
	}
}

func taskStatusFromCOM(task schedulerCOMTask) (TaskStatus, error) {
	state := TaskRuntimeUnknown
	switch task.State {
	case 1:
		state = TaskRuntimeDisabled
	case 2:
		state = TaskRuntimeQueued
	case 3:
		state = TaskRuntimeReady
	case 4:
		state = TaskRuntimeRunning
	default:
		return TaskStatus{}, fmt.Errorf("%w: unknown task state %d", ErrUnavailable, task.State)
	}
	return TaskStatus{Name: `\` + strings.TrimPrefix(task.Name, `\`), RuntimeState: state, Owner: task.Owner, State: map[TaskRuntimeState]string{TaskRuntimeDisabled: "Disabled", TaskRuntimeQueued: "Queued", TaskRuntimeReady: "Ready", TaskRuntimeRunning: "Running"}[state]}, nil
}
