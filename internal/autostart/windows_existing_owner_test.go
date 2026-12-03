//go:build windows

package autostart

import (
	"errors"
	"testing"

	"mcp-local-hub/internal/scheduler"
)

func TestObserveExistingWindowsAutostartNeverMutates(t *testing.T) {
	const product = `C:\installed\mcphub.exe`
	const invoking = `D:\candidate\mcphub.exe`
	exact := buildEnabledAutostartXML(t, product, "gui --no-browser")
	wrong := buildEnabledAutostartXML(t, invoking, "gui --no-browser")
	wrongMode := buildEnabledAutostartXML(t, product, "supervise")
	for _, tc := range []struct {
		name, path        string
		xml               []byte
		xmlErr            error
		state             scheduler.TaskRuntimeState
		ok                bool
		exports, statuses int
	}{
		{"ready", product, exact, nil, scheduler.TaskRuntimeReady, true, 1, 1},
		{"running", product, exact, nil, scheduler.TaskRuntimeRunning, true, 1, 1},
		{"queued", product, exact, nil, scheduler.TaskRuntimeQueued, true, 1, 1},
		{"wrong_image", product, wrong, nil, scheduler.TaskRuntimeReady, false, 1, 0},
		{"wrong_mode", product, wrongMode, nil, scheduler.TaskRuntimeReady, false, 1, 0},
		{"disabled", product, exact, nil, scheduler.TaskRuntimeDisabled, false, 1, 1},
		{"unknown_runtime", product, exact, nil, scheduler.TaskRuntimeState(0), false, 1, 1},
		{"absent", product, nil, scheduler.ErrTaskNotFound, scheduler.TaskRuntimeReady, false, 1, 0},
		{"missing_XML", product, nil, nil, scheduler.TaskRuntimeReady, false, 1, 0},
		{"malformed_XML", product, []byte("<Task"), nil, scheduler.TaskRuntimeReady, false, 1, 0},
		{"unspecified_product", "", exact, nil, scheduler.TaskRuntimeReady, false, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeScheduler{xmlReturn: tc.xml, xmlErr: tc.xmlErr, statusReturn: scheduler.TaskStatus{RuntimeState: tc.state}}
			withFakeScheduler(t, f)
			got, err := ObserveExistingWindowsAutostart(Options{MCPHubPath: tc.path})
			if (err == nil) != tc.ok || (tc.ok && got.RuntimeState != tc.state) {
				t.Fatalf("runtime = %v, error = %v; want admitted = %v", got.RuntimeState, err, tc.ok)
			}
			if tc.xmlErr != nil && !errors.Is(err, tc.xmlErr) {
				t.Fatalf("error = %v, want %v", err, tc.xmlErr)
			}
			if len(f.createCalls) != 0 || len(f.deleteCalls) != 0 || len(f.exportCalls) != tc.exports || len(f.statusCalls) != tc.statuses {
				t.Fatalf("create=%v delete=%v export=%v status=%v", f.createCalls, f.deleteCalls, f.exportCalls, f.statusCalls)
			}
		})
	}
}
