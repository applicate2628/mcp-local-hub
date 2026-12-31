//go:build windows

package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/process"
)

func TestSchedulerRunOwnedAdmissionAndPositiveReply(t *testing.T) {
	request := OwnedRunRequest{Name: `\fixture`, ExpectedCommand: `C:\private\mcphub.exe`, ExpectedRole: "gui", ExpectedOwner: "S-1-5-21-1"}
	s := &windowsScheduler{}
	calls := 0
	withCOMRunner(t, func(_ context.Context, wire schedulerCOMRequest) (schedulerCOMResponse, error) {
		calls++
		if wire.Operation != "run_owned" || wire.Name != request.Name || wire.ExpectedCommand != request.ExpectedCommand || wire.ExpectedRole != request.ExpectedRole || wire.ExpectedOwner != request.ExpectedOwner {
			t.Fatalf("wire=%+v", wire)
		}
		return schedulerCOMResponse{OK: true}, nil // a query/noop success must not authorize startup
	})
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, ctx := range []context.Context{nil, canceled} {
		if err := s.RunOwned(ctx, request); err == nil {
			t.Fatal("invalid context admitted")
		}
	}
	bad := request
	bad.ExpectedOwner = ""
	if err := s.RunOwned(context.Background(), bad); err == nil {
		t.Fatal("missing owner admitted")
	}
	if calls != 0 {
		t.Fatal("invalid input reached bridge")
	}
	if err := s.RunOwned(context.Background(), request); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("noop reply error=%v", err)
	}
	withCOMRunner(t, func(context.Context, schedulerCOMRequest) (schedulerCOMResponse, error) {
		return schedulerCOMResponse{OK: true, Started: true}, nil
	})
	if err := s.RunOwned(context.Background(), request); err != nil {
		t.Fatal(err)
	}
}

func TestSchedulerRunOwnedAlreadyStartingReceipt(t *testing.T) {
	nonStrict := false
	request := OwnedRunRequest{
		Name: `\fixture`, ExpectedCommand: `C:\private\mcphub.exe`, ExpectedRole: "gui",
		ExpectedOwner: "S-1-5-21-1", ExpectedStrictMode: &nonStrict, StartUnlessActive: true,
	}
	s := &windowsScheduler{}
	for _, tc := range []struct {
		name  string
		optIn bool
		reply schedulerCOMResponse
		want  error
	}{
		{"already starting", true, schedulerCOMResponse{OK: true, AlreadyStarting: true}, ErrTaskAlreadyStarting},
		{"start accepted", true, schedulerCOMResponse{OK: true, Started: true}, nil},
		{"conflicting response", true, schedulerCOMResponse{OK: true, AlreadyStarting: true, Started: true}, ErrUnavailable},
		{"legacy cannot report already starting", false, schedulerCOMResponse{OK: true, AlreadyStarting: true}, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request.StartUnlessActive = tc.optIn
			calls := 0
			withCOMRunner(t, func(ctx context.Context, wire schedulerCOMRequest) (schedulerCOMResponse, error) {
				calls++
				if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > schedulerCOMDeadline {
					t.Fatal("bridge deadline missing or exceeds its budget")
				}
				if wire.StartUnlessActive != tc.optIn || wire.ExpectedStrictMode == nil || *wire.ExpectedStrictMode {
					t.Fatalf("incorrect request: %+v", wire)
				}
				return tc.reply, nil
			})
			if err := s.RunOwned(context.Background(), request); !errors.Is(err, tc.want) || calls != 1 {
				t.Fatalf("RunOwned error=%v, want=%v, bridge calls=%d", err, tc.want, calls)
			}
		})
	}
}

// Execute the production JSON consumer and validator against PowerShell
// object fixtures. The fixture never creates, queries, or runs an OS task.
func TestSchedulerCOMGuardedGUIDefinition(t *testing.T) {
	systemRoot := os.Getenv("SystemRoot")
	if !filepath.IsAbs(systemRoot) {
		t.Fatal("qualified absolute SystemRoot required")
	}
	powerShell := filepath.Join(systemRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if info, err := os.Stat(powerShell); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("qualified PowerShell executable %q: %v", powerShell, err)
	}
	const serviceConnection = `$s=New-Object -ComObject 'Schedule.Service';$s.Connect();`
	if strings.Count(schedulerCOMScript, serviceConnection) != 1 {
		t.Fatal("scheduler COM script must have exactly one service connection to replace")
	}
	const valid = `<Task xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task"><RegistrationInfo><URI>\fixture</URI></RegistrationInfo><Principals><Principal id="Owner"><UserId>S-1-5-21-1</UserId></Principal></Principals><Settings><Enabled>true</Enabled></Settings><Actions Context="Owner"><Exec><Command>C:\private\mcphub.exe</Command><Arguments>gui --no-browser</Arguments></Exec></Actions></Task>`
	creatorXML := buildCreateXML(TaskSpec{Name: `\fixture`, Command: `C:\private\mcphub.exe`, Args: []string{"gui", "--no-browser"}, LogonTrigger: true}, "S-1-5-21-1")
	// Task Scheduler supplies the registered URI when exporting creator XML.
	creatorXML = strings.Replace(creatorXML, "<RegistrationInfo>", `<RegistrationInfo><URI>\fixture</URI>`, 1)
	for _, tc := range []struct {
		name, xml, owner string
		state            int
		drift, started   bool
	}{
		{"matching", valid, "S-1-5-21-1", 3, false, true},
		{"legacy-running", valid, "S-1-5-21-1", 4, false, true},
		{"active-ready", creatorXML, "S-1-5-21-1", 3, false, true},
		{"active-queued", creatorXML, "S-1-5-21-1", 2, false, false},
		{"active-running", creatorXML, "S-1-5-21-1", 4, false, false},
		{"active-instance-while-ready", creatorXML, "S-1-5-21-1", 3, false, false},
		{"active-foreign-instance", creatorXML, "S-1-5-21-1", 3, false, false},
		{"active-state-became-unknown", creatorXML, "S-1-5-21-1", 3, false, false},
		{"active-definition-drift", creatorXML, "S-1-5-21-1", 4, true, false},
		{"hidden-matching", strings.Replace(valid, "<Settings>", "<Settings><Hidden>true</Hidden>", 1), "S-1-5-21-1", 3, false, true},
		{"hidden-wrong-owner", strings.Replace(valid, "<Settings>", "<Settings><Hidden>true</Hidden>", 1), "S-1-5-21-2", 3, false, false},
		{"omitted-enabled-defaults-true", strings.Replace(valid, "<Enabled>true</Enabled>", "", 1), "S-1-5-21-1", 3, false, true},
		{"numeric-true", strings.Replace(valid, "<Enabled>true</Enabled>", "<Enabled>1</Enabled>", 1), "S-1-5-21-1", 3, false, true},
		{"xml-disabled", strings.Replace(valid, "<Enabled>true</Enabled>", "<Enabled>false</Enabled>", 1), "S-1-5-21-1", 3, false, false},
		{"numeric-false", strings.Replace(valid, "<Enabled>true</Enabled>", "<Enabled>0</Enabled>", 1), "S-1-5-21-1", 3, false, false},
		{"empty-enabled", strings.Replace(valid, "<Enabled>true</Enabled>", "<Enabled/>", 1), "S-1-5-21-1", 3, false, false},
		{"malformed-enabled", strings.Replace(valid, "<Enabled>true</Enabled>", "<Enabled>enabled</Enabled>", 1), "S-1-5-21-1", 3, false, false},
		{"duplicate-enabled", strings.Replace(valid, "<Enabled>true</Enabled>", "<Enabled>true</Enabled><Enabled>true</Enabled>", 1), "S-1-5-21-1", 3, false, false},
		{"nested-enabled", strings.Replace(valid, "<Enabled>true</Enabled>", "<Enabled><Value>true</Value></Enabled>", 1), "S-1-5-21-1", 3, false, false},
		{"foreign-enabled-namespace", strings.Replace(valid, "<Enabled>true</Enabled>", `<Enabled xmlns="urn:foreign">true</Enabled>`, 1), "S-1-5-21-1", 3, false, false},
		{"native-disabled", strings.Replace(valid, "<Enabled>true</Enabled>", "", 1), "S-1-5-21-1", 3, false, false},
		{"creator-shape", creatorXML, "S-1-5-21-1", 3, false, true},
		{"strict-gui", strings.Replace(valid, "gui --no-browser", "gui --no-browser --strict-mode", 1), "S-1-5-21-1", 3, false, true},
		{"foreign-target", strings.Replace(valid, `C:\private`, `C:\installed`, 1), "S-1-5-21-1", 3, false, false},
		{"wrong-native-owner", valid, "S-1-5-21-2", 3, false, false},
		{"wrong-xml-owner", strings.Replace(valid, "S-1-5-21-1", "S-1-5-21-2", 1), "S-1-5-21-1", 3, false, false},
		{"wrong-uri", strings.Replace(valid, `\fixture</URI>`, `\foreign</URI>`, 1), "S-1-5-21-1", 3, false, false},
		{"strict-gui-required", strings.Replace(valid, "gui --no-browser", "gui --no-browser --strict-mode", 1), "S-1-5-21-1", 3, false, true},
		{"strict-gui-mismatch", valid, "S-1-5-21-1", 3, false, false},
		{"non-strict-gui-mismatch", strings.Replace(valid, "gui --no-browser", "gui --no-browser --strict-mode", 1), "S-1-5-21-1", 3, false, false},
		{"headless-matching", strings.Replace(valid, "gui --no-browser", "supervise", 1), "S-1-5-21-1", 3, false, true},
		{"wrong-role", strings.Replace(valid, "gui --no-browser", "supervise", 1), "S-1-5-21-1", 3, false, false},
		{"extra-argument", strings.Replace(valid, "gui --no-browser", "gui --no-browser --other", 1), "S-1-5-21-1", 3, false, false},
		{"multi-action", strings.Replace(valid, "</Actions>", "<Exec><Command>C:\\foreign.exe</Command></Exec></Actions>", 1), "S-1-5-21-1", 3, false, false},
		{"malformed", "<Task>", "S-1-5-21-1", 3, false, false},
		{"missing-expectation", valid, "S-1-5-21-1", 3, false, false},
		{"wrong-expected-role", valid, "S-1-5-21-1", 3, false, false},
		{"empty-expected-target", valid, "S-1-5-21-1", 3, false, false},
		{"disabled", valid, "S-1-5-21-1", 1, false, false},
		{"definition-drift", valid, "S-1-5-21-1", 3, true, false},
		{"reread-definition-drift", valid, "S-1-5-21-1", 3, false, false},
		{"delete-matching", creatorXML, "S-1-5-21-1", 3, false, true},
		{"delete-disabled", strings.Replace(creatorXML, "<Enabled>true</Enabled>", "<Enabled>false</Enabled>", 1), "S-1-5-21-1", 1, false, true},
		{"delete-headless-role", strings.Replace(creatorXML, "gui --no-browser", "supervise", 1), "S-1-5-21-1", 3, false, false},
		{"delete-no-logon-trigger", valid, "S-1-5-21-1", 3, false, false},
		{"delete-foreign-owner", creatorXML, "S-1-5-21-2", 3, false, false},
		{"delete-case-drift", creatorXML, "S-1-5-21-1", 3, false, false},
		{"delete-definition-drift", creatorXML, "S-1-5-21-1", 3, true, false},
		{"delete-xml-mismatch", creatorXML, "S-1-5-21-1", 3, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := "fixture"
			if tc.name == "delete-case-drift" {
				name = "Fixture"
			}
			fixtureJSON, _ := json.Marshal(map[string]any{"scenario": tc.name, "name": name, "xml": tc.xml, "owner": tc.owner, "state": tc.state, "drift": tc.drift, "enabled": tc.name != "native-disabled", "hidden": strings.HasPrefix(tc.name, "hidden-")})
			// GetTasks and GetTask return distinct registrations, even when
			// their XML matches. Record which registration receives Run.
			fixture := `$fixture='` + strings.ReplaceAll(string(fixtureJSON), "'", "''") + `'|ConvertFrom-Json
$script:listedReads=0
function New-FixtureTask($source,$xml){
 $task=[pscustomobject]@{
  Source=$source;DefinitionXml=$xml;Name=[string]$fixture.name;State=[int]$fixture.state;
  Enabled=[bool]$fixture.enabled;Hidden=[bool]$fixture.hidden;
  Definition=[pscustomobject]@{Principal=[pscustomobject]@{UserId=$fixture.owner}}
 }
 $task|Add-Member ScriptProperty Xml {
  if($this.Source -ceq 'listed'){
   $script:listedReads++
   if($fixture.drift -and $script:listedReads -gt 1){return '<changed/>'}
  }
  return [string]$this.DefinitionXml
 }
 $task|Add-Member ScriptMethod Run {
  param($args)
  [Console]::Error.WriteLine('fixture-run-'+$this.Source)
  return [pscustomobject]@{InstanceGuid='fixture'}
 }
 $task|Add-Member ScriptMethod GetInstances {
  if($fixture.scenario -ceq 'active-state-became-unknown'){$this.State=0}
  if($fixture.scenario -in @('active-instance-while-ready','active-foreign-instance')){
   $path='\fixture'
   if($fixture.scenario -ceq 'active-foreign-instance'){$path='\foreign'}
   return [pscustomobject]@{Path=$path;State=4;InstanceGuid='f8835174-2f51-4208-b788-605bfa782f14'}
  }
 }
 return $task
}
$listed=New-FixtureTask 'listed' $fixture.xml
$currentXML=$fixture.xml
if($fixture.scenario -ceq 'reread-definition-drift'){$currentXML='<changed/>'}
$currentTask=New-FixtureTask 'reread' $currentXML
$folder=[pscustomobject]@{}
$folder|Add-Member ScriptMethod GetTasks {
 param($flags)
 if(!$listed.Hidden -or ($flags -band 1) -ne 0){return @($listed)}
 return @()
}
$folder|Add-Member ScriptMethod GetTask {param($name);return $currentTask}
$folder|Add-Member ScriptMethod DeleteTask {
 param($name,$flags)
 if($name -cne $fixture.name){throw 'unexpected deletion target'}
 [Console]::Error.WriteLine('fixture-delete')
}
$s=[pscustomobject]@{}
$s|Add-Member ScriptMethod GetFolder {param($name);return $folder}
`
			code := strings.Replace(schedulerCOMUTF8Preamble+schedulerCOMScript, serviceConnection, fixture, 1)
			request := schedulerCOMRequest{Operation: "run_owned", Name: `\fixture`, ExpectedCommand: `C:\private\mcphub.exe`, ExpectedRole: "gui", ExpectedOwner: "S-1-5-21-1"}
			deleteCase := strings.HasPrefix(tc.name, "delete-")
			if deleteCase {
				request.Operation = "delete_owned_gui"
				request.ExpectedXML = tc.xml
			}
			strict, nonStrict := true, false
			if strings.HasPrefix(tc.name, "active-") {
				request.StartUnlessActive = true
				request.ExpectedStrictMode = &nonStrict
			}
			switch tc.name {
			case "strict-gui-required", "strict-gui-mismatch":
				request.ExpectedStrictMode = &strict
			case "non-strict-gui-mismatch":
				request.ExpectedStrictMode = &nonStrict
			case "missing-expectation":
				request.ExpectedOwner = ""
			case "headless-matching", "wrong-expected-role", "delete-headless-role":
				request.ExpectedRole = "supervise"
			case "empty-expected-target":
				request.ExpectedCommand = ""
			case "delete-xml-mismatch":
				request.ExpectedXML += " "
			}
			raw, _ := json.Marshal(request)
			ctx, cancel := context.WithTimeout(context.Background(), schedulerCOMDeadline)
			defer cancel()
			cmd := exec.CommandContext(ctx, powerShell, "-NoProfile", "-NonInteractive", "-Command", code)
			process.NoConsole(cmd)
			cmd.Stdin = strings.NewReader(string(raw))
			var runEvidence bytes.Buffer
			cmd.Stderr = &runEvidence
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("fixture failed: %v", err)
			}
			var result schedulerCOMResponse
			if err := json.Unmarshal(out, &result); err != nil {
				t.Fatalf("JSON=%q err=%v", out, err)
			}
			wantStart := tc.started && !deleteCase
			wantDelete := tc.started && deleteCase
			if got := strings.Count(runEvidence.String(), "fixture-run"); got != map[bool]int{false: 0, true: 1}[wantStart] {
				t.Fatalf("fixture Run count=%d stderr=%q", got, runEvidence.String())
			}
			if wantStart && !strings.Contains(runEvidence.String(), "fixture-run-reread") {
				t.Fatalf("fixture Run must use only the revalidated registration, stderr=%q", runEvidence.String())
			}
			if got := strings.Count(runEvidence.String(), "fixture-delete"); got != map[bool]int{false: 0, true: 1}[wantDelete] {
				t.Fatalf("fixture Delete count=%d stderr=%q", got, runEvidence.String())
			}
			wantAlreadyStarting := tc.name == "active-queued" || tc.name == "active-running" || tc.name == "active-instance-while-ready"
			if result.AlreadyStarting != wantAlreadyStarting {
				t.Fatalf("already-starting outcome=%+v, want already starting=%v", result, wantAlreadyStarting)
			}
			if tc.started || wantAlreadyStarting {
				if !result.OK || result.Started != wantStart {
					t.Fatalf("matching result=%+v", result)
				}
			} else if result.OK || result.Started || result.Kind != "task_definition_mismatch" {
				t.Fatalf("unsafe result=%+v", result)
			}
		})
	}
}

func TestSchedulerGuardsWorkspaceStopReceipt(t *testing.T) {
	task := TaskSpec{
		Name:       `mcp-local-hub-lsp-a-go`,
		Command:    `C:\private\mcphub.exe`,
		WorkingDir: `C:\fixture workspace`,
		Args:       []string{"daemon", "workspace-proxy", "--port", "9123", "--workspace", `C:\fixture workspace`, "--language", "go"},
	}
	sch := &windowsScheduler{}
	for _, tc := range []struct {
		name     string
		response schedulerCOMResponse
		want     error
	}{
		{"exact instance stopped", schedulerCOMResponse{OK: true, Stopped: true}, nil},
		{"another instance or definition", schedulerCOMResponse{Kind: "task_definition_mismatch"}, ErrTaskCorrupt},
		{"unconfirmed stop", schedulerCOMResponse{OK: true}, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withCOMRunner(t, func(ctx context.Context, wire schedulerCOMRequest) (schedulerCOMResponse, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Fatal("owner request must be bounded")
				}
				if wire.Operation != "stop_owned_workspace" || wire.Name != `\mcp-local-hub-lsp-a-go` || wire.ExpectedCommand != task.Command || wire.ExpectedWorkingDir != task.WorkingDir || wire.ExpectedArguments != joinTaskArgs(task.Args) {
					t.Fatalf("incorrect scheduler owner wire: %+v", wire)
				}
				return tc.response, nil
			})
			if err := sch.StopOwnedWorkspaceTask(context.Background(), task); !errors.Is(err, tc.want) {
				t.Fatalf("stop err=%v want=%v", err, tc.want)
			}
		})
	}
}
