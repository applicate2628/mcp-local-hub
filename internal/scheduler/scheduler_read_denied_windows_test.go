package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"mcp-local-hub/internal/process"
)

func TestSchedulerCOMReadPreservesPermissionDenied(t *testing.T) {
	systemRoot := os.Getenv("SystemRoot")
	if !filepath.IsAbs(systemRoot) {
		t.Fatal("qualified absolute SystemRoot required")
	}
	powerShell := filepath.Join(systemRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	const boundary = `$s=New-Object -ComObject 'Schedule.Service';$s.Connect();$f=$s.GetFolder('\');`
	if strings.Count(schedulerCOMScript, boundary) != 1 {
		t.Fatal("COM fixture boundary changed")
	}

	const fixtureOwner = "S-1-5-21-1"
	const fixtureCommand = `C:\private\mcphub.exe`
	fixtureXML := buildCreateXML(TaskSpec{Name: `\fixture`, Command: fixtureCommand, Args: []string{"gui", "--no-browser"}, LogonTrigger: true}, fixtureOwner)
	fixtureXML = strings.Replace(fixtureXML, "<RegistrationInfo>", `<RegistrationInfo><URI>\fixture</URI>`, 1)
	const stubBody = `
function Set-FixtureFault($object,$member,$site){
 if($faultSite -ceq $site){
  $object.PSObject.Properties.Remove($member)
  $object|Add-Member ScriptProperty $member {throw [System.Runtime.InteropServices.COMException]::new('fixture failure',$fixtureHRESULT)}
 }
}
$principal=[pscustomobject]@{UserId='S-1-5-21-1'}
$definition=[pscustomobject]@{Principal=$principal}
$listed=[pscustomobject]@{Name='fixture';State=3;Xml=[string]$r.expected_xml;Definition=$definition}
$currentTask=[pscustomobject]@{Name='fixture';State=3;Xml=[string]$r.expected_xml;Definition=$definition}
Set-FixtureFault $principal 'UserId' 'UserId'
Set-FixtureFault $definition 'Principal' 'Principal'
Set-FixtureFault $listed 'Name' 'Name'
Set-FixtureFault $listed 'State' 'State'
Set-FixtureFault $listed 'Xml' 'Xml'
Set-FixtureFault $listed 'Definition' 'Definition'
Set-FixtureFault $currentTask 'Xml' 'RereadXml'
$f=[pscustomobject]@{}
$f|Add-Member ScriptMethod GetTasks {
 param($flags)
 if($faultSite -ceq 'GetTasks'){throw [System.Runtime.InteropServices.COMException]::new('fixture failure',$fixtureHRESULT)}
 if($faultSite -ceq 'Hidden' -and ($flags -band 1) -eq 0){return @()}
 return @($listed)
}
$f|Add-Member ScriptMethod GetTask {param($name);return $currentTask}
`
	const denied, genericFailure uint32 = 0x80070005, 0x80004005
	for _, tc := range []struct {
		name, operation, site string
		hresult               uint32
		want                  error
	}{
		{"list-denied", "list", "GetTasks", denied, ErrPermissionDenied},
		{"status-denied", "status", "GetTasks", denied, ErrPermissionDenied},
		{"export-denied", "export", "GetTasks", denied, ErrPermissionDenied},
		{"observe-denied", "observe_entrypoint_task", "GetTasks", denied, ErrPermissionDenied},
		{"verify-denied", "verify_owned_gui", "GetTasks", denied, ErrPermissionDenied},
		{"list-name-denied", "list", "Name", denied, ErrPermissionDenied},
		{"status-name-denied", "status", "Name", denied, ErrPermissionDenied},
		{"observe-name-denied", "observe_entrypoint_task", "Name", denied, ErrPermissionDenied},
		{"export-state-denied", "export", "State", denied, ErrPermissionDenied},
		{"observe-xml-denied", "observe_entrypoint_task", "Xml", denied, ErrPermissionDenied},
		{"list-definition-denied", "list", "Definition", denied, ErrPermissionDenied},
		{"status-principal-denied", "status", "Principal", denied, ErrPermissionDenied},
		{"export-user-id-denied", "export", "UserId", denied, ErrPermissionDenied},
		{"verify-definition-denied", "verify_owned_gui", "Definition", denied, ErrPermissionDenied},
		{"verify-reread-xml-denied", "verify_owned_gui", "RereadXml", denied, ErrPermissionDenied},
		{"list-unavailable", "list", "GetTasks", genericFailure, ErrUnavailable},
		{"observe-unavailable", "observe_entrypoint_task", "GetTasks", genericFailure, ErrUnavailable},
		{"list-property-unavailable", "list", "Definition", genericFailure, ErrUnavailable},
		{"verify-property-unavailable", "verify_owned_gui", "Definition", genericFailure, ErrUnavailable},
		{"list-empty", "list", "Definition", denied, nil},
		{"observe-hidden", "observe_entrypoint_task", "Hidden", 0, nil},
		{"verify-matching", "verify_owned_gui", "", 0, nil},
		{"verify-mismatch", "verify_owned_gui", "", 0, ErrTaskCorrupt},
		{"delete-property-contract", "delete_owned_gui", "Definition", denied, ErrTaskCorrupt},
		{"run-contract", "run_owned", "GetTasks", denied, ErrUnavailable},
		{"delete-contract", "delete_owned_gui", "GetTasks", denied, ErrUnavailable},
		{"stop-contract", "stop_owned_workspace", "GetTasks", denied, ErrUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := fmt.Sprintf("$faultSite='%s';$fixtureHRESULT=%d;", tc.site, int32(tc.hresult)) + stubBody
			script := schedulerCOMUTF8Preamble + strings.Replace(schedulerCOMScript, boundary, stub, 1)
			if strings.Contains(script, "New-Object -ComObject") {
				t.Fatal("fixture still contains live COM activation")
			}
			req := schedulerCOMRequest{
				Operation: tc.operation, Name: `\fixture`, Prefix: "fixture",
				ExpectedRole: "gui", ExpectedOwner: fixtureOwner, ExpectedCommand: fixtureCommand, ExpectedXML: fixtureXML,
			}
			switch tc.name {
			case "list-empty":
				req.Prefix = "absent"
			case "verify-mismatch":
				req.ExpectedOwner = "S-1-5-21-2"
			}
			raw, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), schedulerCOMDeadline)
			defer cancel()
			cmd := exec.CommandContext(ctx, powerShell, "-NoProfile", "-NonInteractive", "-Command", script)
			process.NoConsole(cmd)
			cmd.Stdin = bytes.NewReader(raw)
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			var resp schedulerCOMResponse
			if err := json.Unmarshal(out, &resp); err != nil {
				t.Fatalf("COM result JSON=%q: %v", out, err)
			}
			var wantKind, wantPhase string
			switch tc.want {
			case ErrPermissionDenied:
				wantKind, wantPhase = "permission_denied", "com"
			case ErrUnavailable:
				wantKind, wantPhase = "scheduler_unavailable", "com"
			case ErrTaskCorrupt:
				wantKind = "task_definition_mismatch"
			}
			wantTask := tc.name == "observe-hidden"
			if resp.OK != (tc.want == nil) || resp.Kind != wantKind || resp.Phase != wantPhase ||
				(tc.want == ErrPermissionDenied && resp.HRESULT != denied) || len(resp.Tasks) != 0 || (resp.Task != nil) != wantTask {
				t.Errorf("COM result: ok=%t kind=%q phase=%q HRESULT=%08x task=%t rows=%d, want kind=%q phase=%q", resp.OK, resp.Kind, resp.Phase, resp.HRESULT, resp.Task != nil, len(resp.Tasks), wantKind, wantPhase)
			}
			if wantTask && resp.Task != nil && (resp.Task.Name != "fixture" || resp.Task.State != 3 || resp.Task.XML != fixtureXML || resp.Task.Owner != fixtureOwner) {
				t.Errorf("unexpected hidden task row: %+v", resp.Task)
			}
			withCOMRunner(t, func(context.Context, schedulerCOMRequest) (schedulerCOMResponse, error) { return resp, nil })
			if _, err := schedulerCOM(context.Background(), req); !errors.Is(err, tc.want) {
				t.Errorf("COM read result: got %v, want %v", err, tc.want)
			}
		})
	}
}
