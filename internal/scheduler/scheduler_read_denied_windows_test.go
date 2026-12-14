package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"mcp-local-hub/internal/process"
)

func TestSchedulerCOMReadPreservesPermissionDenied(t *testing.T) {
	const boundary = `$s=New-Object -ComObject 'Schedule.Service';$s.Connect();$f=$s.GetFolder('\');`
	if strings.Count(schedulerCOMScript, boundary) != 1 {
		t.Fatal("COM fixture boundary changed")
	}
	const stub = `$f=[pscustomobject]@{};$f|Add-Member ScriptMethod GetTasks {param($flags);throw [System.Runtime.InteropServices.COMException]::new('fixture denied',-2147024891)};`
	script := schedulerCOMUTF8Preamble + strings.Replace(schedulerCOMScript, boundary, stub, 1)
	if strings.Contains(script, "New-Object -ComObject") {
		t.Fatal("fixture still contains live COM activation")
	}
	for _, op := range []string{"list", "status"} {
		t.Run(op, func(t *testing.T) {
			req := schedulerCOMRequest{Operation: op}
			if op == "list" {
				req.Prefix = "fixture"
			} else {
				req.Name = `\fixture`
			}
			raw, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), schedulerCOMDeadline)
			defer cancel()
			cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
			process.NoConsole(cmd)
			cmd.Stdin = bytes.NewReader(raw)
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			var resp schedulerCOMResponse
			if err := json.Unmarshal(out, &resp); err != nil {
				t.Fatal(err)
			}
			if resp.OK || resp.Kind != "permission_denied" || resp.Phase != "com" || resp.HRESULT != 0x80070005 {
				t.Errorf("COM read denial: kind=%q phase=%q HRESULT=%08x ok=%t", resp.Kind, resp.Phase, resp.HRESULT, resp.OK)
			}
			withCOMRunner(t, func(context.Context, schedulerCOMRequest) (schedulerCOMResponse, error) { return resp, nil })
			if _, err := schedulerCOM(context.Background(), req); !errors.Is(err, ErrPermissionDenied) || errors.Is(err, ErrUnavailable) {
				t.Errorf("denied read should fail as ErrPermissionDenied, not ErrUnavailable: %v", err)
			}
		})
	}
}
