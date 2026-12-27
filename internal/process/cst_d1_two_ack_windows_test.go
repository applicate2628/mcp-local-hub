//go:build windows && cst_vptr_probe

package process

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

var cstD1TwoACKEventNames = []string{
	"preVendorReady", "releaseVendor", "readyE", "releaseE",
	"readyH", "releaseH", "postflightReady", "releaseSettle", "cancel",
}

var cstD1TwoACKReady = []string{"preVendorReady", "readyE", "readyH", "postflightReady"}
var cstD1TwoACKRelease = []string{"releaseVendor", "releaseE", "releaseH", "releaseSettle"}

type cstD1RunnerStart struct {
	job *Job
	pid int
}

type cstD1RunnerDone struct {
	result StrictRunResult
	err    error
}

type cstD1TwoACKEvents struct {
	names     map[string]string
	handles   map[string]windows.Handle
	nonce     string
	phase     int
	readySeen bool
}

func cstD1NewTwoACKEvents() (_ *cstD1TwoACKEvents, retErr error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	encoded := hex.EncodeToString(nonce[:])
	prefix := "Local\\McpHubCSTD1TwoACK-" + encoded
	events := &cstD1TwoACKEvents{names: make(map[string]string, len(cstD1TwoACKEventNames)), handles: make(map[string]windows.Handle, len(cstD1TwoACKEventNames)), nonce: encoded}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, events.close())
		}
	}()
	for _, key := range cstD1TwoACKEventNames {
		name := prefix + "-" + key
		ptr, err := windows.UTF16PtrFromString(name)
		if err != nil {
			return nil, err
		}
		h, err := windows.CreateEvent(nil, 1, 0, ptr)
		if err != nil {
			if h != 0 {
				err = errors.Join(err, windows.CloseHandle(h))
			}
			return nil, fmt.Errorf("create unique D1 %s event: %w", key, err)
		}
		events.names[key], events.handles[key] = name, h
	}
	return events, nil
}

func (e *cstD1TwoACKEvents) close() error {
	if e == nil {
		return nil
	}
	var issues error
	for key, handle := range e.handles {
		issues = errors.Join(issues, windows.CloseHandle(handle))
		delete(e.handles, key)
	}
	return issues
}

func (e *cstD1TwoACKEvents) signaled(key string) (bool, error) {
	handle, ok := e.handles[key]
	if !ok || handle == 0 {
		return false, fmt.Errorf("D1 event %s absent", key)
	}
	state, err := windows.WaitForSingleObject(handle, 0)
	if err != nil {
		return false, err
	}
	switch state {
	case windows.WAIT_OBJECT_0:
		return true, nil
	case uint32(windows.WAIT_TIMEOUT):
		return false, nil
	default:
		return false, fmt.Errorf("D1 event %s wait state %d", key, state)
	}
}

func (e *cstD1TwoACKEvents) rejectFutureSignals() error {
	for i := e.phase; i < len(cstD1TwoACKRelease); i++ {
		signaled, err := e.signaled(cstD1TwoACKRelease[i])
		if err != nil {
			return fmt.Errorf("BLOCKED:barrier_lost future release query %s: %w", cstD1TwoACKRelease[i], err)
		}
		if signaled {
			return fmt.Errorf("BLOCKED:barrier_order future release %s already signaled", cstD1TwoACKRelease[i])
		}
	}
	for i := e.phase + 1; i < len(cstD1TwoACKReady); i++ {
		signaled, err := e.signaled(cstD1TwoACKReady[i])
		if err != nil {
			return fmt.Errorf("BLOCKED:barrier_lost future ready query %s: %w", cstD1TwoACKReady[i], err)
		}
		if signaled {
			return fmt.Errorf("BLOCKED:barrier_order future ready %s already signaled", cstD1TwoACKReady[i])
		}
	}
	return nil
}

func (e *cstD1TwoACKEvents) awaitReady(ctx context.Context, key string) error {
	if e.phase >= len(cstD1TwoACKReady) || e.readySeen || key != cstD1TwoACKReady[e.phase] {
		return errors.New("BLOCKED:barrier_order wrong or duplicate ready")
	}
	for {
		if err := e.rejectFutureSignals(); err != nil {
			return err
		}
		if canceled, err := e.signaled("cancel"); err != nil || canceled {
			return fmt.Errorf("BLOCKED:barrier_lost canceled: %w", err)
		}
		ready, err := e.signaled(key)
		if err != nil {
			return fmt.Errorf("BLOCKED:barrier_lost %s: %w", key, err)
		}
		if ready {
			e.readySeen = true
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("BLOCKED:barrier_lost %s deadline: %w", key, ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (e *cstD1TwoACKEvents) release(key string) error {
	if e.phase >= len(cstD1TwoACKRelease) || !e.readySeen || key != cstD1TwoACKRelease[e.phase] {
		return errors.New("BLOCKED:barrier_order wrong or duplicate release")
	}
	if err := e.rejectFutureSignals(); err != nil {
		return err
	}
	if err := windows.SetEvent(e.handles[key]); err != nil {
		return fmt.Errorf("BLOCKED:barrier_lost release %s: %w", key, err)
	}
	e.phase++
	e.readySeen = false
	return nil
}

type cstD1TwoACKRequest struct {
	Events  map[string]string `json:"events"`
	Journal string            `json:"journal"`
}

func cstD1TwoACKChildMark(path, marker string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := io.WriteString(f, marker+"\n")
	return errors.Join(writeErr, f.Sync(), f.Close())
}

func cstD1TwoACKChildWait(events map[string]windows.Handle, release string) (bool, error) {
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		state, err := windows.WaitForSingleObject(events["cancel"], 0)
		if err != nil {
			return false, err
		}
		if state == windows.WAIT_OBJECT_0 {
			return false, nil
		}
		state, err = windows.WaitForSingleObject(events[release], 10)
		if err != nil {
			return false, err
		}
		if state == windows.WAIT_OBJECT_0 {
			cancelState, cancelErr := windows.WaitForSingleObject(events["cancel"], 0)
			return cancelErr == nil && cancelState != windows.WAIT_OBJECT_0, cancelErr
		}
	}
	return false, errors.New("synthetic child release timeout")
}

func cstD1TwoACKSyntheticChild() error {
	var request cstD1TwoACKRequest
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 4096)).Decode(&request); err != nil {
		return err
	}
	if len(request.Events) != len(cstD1TwoACKEventNames) || !filepath.IsAbs(request.Journal) {
		return errors.New("synthetic child request shape")
	}
	handles := make(map[string]windows.Handle, len(request.Events))
	defer func() {
		for _, handle := range handles {
			_ = windows.CloseHandle(handle)
		}
	}()
	for _, key := range cstD1TwoACKEventNames {
		name := request.Events[key]
		if !strings.HasPrefix(name, "Local\\McpHubCSTD1TwoACK-") {
			return fmt.Errorf("synthetic child event %s invalid", key)
		}
		ptr, err := windows.UTF16PtrFromString(name)
		if err != nil {
			return err
		}
		handle, err := windows.OpenEvent(windows.SYNCHRONIZE|windows.EVENT_MODIFY_STATE, false, ptr)
		if err != nil {
			return err
		}
		handles[key] = handle
	}
	for i, ready := range cstD1TwoACKReady {
		before := []string{"transfer-equal", "ready-E", "ready-H", "vendor-closed"}[i]
		if err := cstD1TwoACKChildMark(request.Journal, before); err != nil {
			return err
		}
		if err := windows.SetEvent(handles[ready]); err != nil {
			return err
		}
		accepted, err := cstD1TwoACKChildWait(handles, cstD1TwoACKRelease[i])
		if err != nil || !accepted {
			return err
		}
		for _, marker := range [][]string{{"pre-vendor-ack", "vendor-sentinel"}, {"release-E"}, {"release-H"}, {"postflight-ack", "lease-settled"}}[i] {
			if err := cstD1TwoACKChildMark(request.Journal, marker); err != nil {
				return err
			}
		}
	}
	return nil
}

// The synthetic child stands in for vendor entry and lease settlement. The
// contract under test is the real event/strict-Job ordering, not CST behavior.
func TestCSTD1TwoACKSyntheticOrder(t *testing.T) {
	if os.Getenv("MCPHUB_CST_D1_TWO_ACK_CHILD") == "1" {
		if err := cstD1TwoACKSyntheticChild(); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := cstD1RunSyntheticTwoACK(t, "normal")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"transfer-equal", "pre-vendor-ack", "vendor-sentinel",
		"ready-E", "release-E", "ready-H", "release-H",
		"vendor-closed", "postflight-ack", "lease-settled",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("two-ACK order = %v, want %v", got, want)
	}
}

func TestCSTD1TwoACKRejectsPrematureFutureRelease(t *testing.T) {
	got, err := cstD1RunSyntheticTwoACK(t, "presignal-settle")
	if err == nil || !strings.Contains(err.Error(), "BLOCKED:barrier_order") {
		t.Fatalf("pre-signaled settle release was accepted: journal=%v err=%v", got, err)
	}
	if !reflect.DeepEqual(got, []string{"transfer-equal"}) {
		t.Fatalf("vendor advanced past withheld pre-vendor ACK: %v", got)
	}
}

func TestCSTD1TwoACKRejectsDuplicateRelease(t *testing.T) {
	got, err := cstD1RunSyntheticTwoACK(t, "duplicate-vendor")
	if err == nil || !strings.Contains(err.Error(), "BLOCKED:barrier_order") {
		t.Fatalf("duplicate release was accepted: journal=%v err=%v", got, err)
	}
	for _, marker := range got {
		if marker == "release-E" || marker == "lease-settled" {
			t.Fatalf("duplicate release advanced a later phase: %v", got)
		}
	}
}

func TestCSTD1TwoACKCancelAtHeldPhases(t *testing.T) {
	for _, test := range []struct {
		mode      string
		wantLast  string
		forbidden string
	}{
		{"cancel-pre-vendor", "transfer-equal", "vendor-sentinel"},
		{"cancel-postflight", "vendor-closed", "lease-settled"},
	} {
		t.Run(test.mode, func(t *testing.T) {
			got, err := cstD1RunSyntheticTwoACK(t, test.mode)
			if err == nil || !strings.Contains(err.Error(), "BLOCKED:barrier_lost") {
				t.Fatalf("held cancellation was accepted: journal=%v err=%v", got, err)
			}
			if len(got) == 0 || got[len(got)-1] != test.wantLast {
				t.Fatalf("held cancellation journal=%v, want last %s", got, test.wantLast)
			}
			for _, marker := range got {
				if marker == test.forbidden {
					t.Fatalf("held cancellation advanced to %s: %v", marker, got)
				}
			}
		})
	}
}

func cstD1RunSyntheticTwoACK(t *testing.T, mode string) (out []string, retErr error) {
	t.Helper()
	switch mode {
	case "normal", "presignal-settle", "duplicate-vendor", "cancel-pre-vendor", "cancel-postflight":
	default:
		return nil, errors.New("synthetic two-ACK mode unavailable")
	}
	root := t.TempDir()
	journal := filepath.Join(root, "journal.txt")
	events, err := cstD1NewTwoACKEvents()
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, events.close()) }()
	input, err := json.Marshal(cstD1TwoACKRequest{Events: events.names, Journal: journal})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Second)
	defer cancel()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCSTD1TwoACKSyntheticOrder$")
	cmd.Env = append(os.Environ(), "MCPHUB_CST_D1_TWO_ACK_CHILD=1")
	cmd.Dir = root
	started := make(chan cstD1RunnerStart, 1)
	finished := make(chan cstD1RunnerDone, 1)
	go func() {
		result, runErr := RunStrictlyContained(ctx, StrictRunInvocation{
			Command: cmd, Input: input, InputLimit: 4096, StdoutLimit: 4096, StderrLimit: 4096,
			started: func(job *Job, pid int) {
				select {
				case started <- cstD1RunnerStart{job: job, pid: pid}:
				default:
				}
			},
		})
		finished <- cstD1RunnerDone{result: result, err: runErr}
	}()
	select {
	case start := <-started:
		if start.job == nil || start.pid <= 0 {
			retErr = errors.New("synthetic strict start incomplete")
		}
	case done := <-finished:
		return nil, errors.Join(fmt.Errorf("synthetic strict runner exited before start: settled exit=%+v", done.result.SettledExit), done.err)
	case <-time.After(3 * time.Second):
		retErr = errors.New("synthetic strict start deadline")
	}
	if retErr == nil {
		for i, ready := range cstD1TwoACKReady {
			waitCtx, waitCancel := context.WithTimeout(ctx, 3*time.Second)
			waitErr := events.awaitReady(waitCtx, ready)
			waitCancel()
			if waitErr != nil {
				retErr = waitErr
				break
			}
			data, readErr := os.ReadFile(journal)
			if readErr != nil || !strings.HasSuffix(string(data), []string{"transfer-equal\n", "ready-E\n", "ready-H\n", "vendor-closed\n"}[i]) {
				retErr = fmt.Errorf("synthetic phase %s proof unavailable: %w", ready, readErr)
				break
			}
			if i == 0 && mode == "presignal-settle" {
				if err := windows.SetEvent(events.handles["releaseSettle"]); err != nil {
					retErr = err
					break
				}
			}
			if (i == 0 && mode == "cancel-pre-vendor") || (i == 3 && mode == "cancel-postflight") {
				retErr = errors.Join(errors.New("BLOCKED:barrier_lost held phase canceled"), windows.SetEvent(events.handles["cancel"]))
				break
			}
			if releaseErr := events.release(cstD1TwoACKRelease[i]); releaseErr != nil {
				retErr = releaseErr
				break
			}
			if i == 0 && mode == "duplicate-vendor" {
				retErr = events.release("releaseVendor")
				break
			}
		}
	}
	if retErr != nil {
		retErr = errors.Join(retErr, windows.SetEvent(events.handles["cancel"]))
		cancel()
	}
	var done cstD1RunnerDone
	select {
	case done = <-finished:
	case <-time.After(5 * time.Second):
		cancel()
		t.Error(errors.Join(retErr, errors.New("synthetic strict runner did not join within 5s")))
		// Keep the test-owned events and journal until the runner returns.
		done = <-finished
	}
	if done.result.SettledExit == nil {
		t.Fatal(errors.Join(retErr, errors.New("synthetic strict runner lacks SettledExit"), done.err))
	}
	if retErr == nil && (done.err != nil || done.result.SettledExit.ExitCode != 0 || done.result.SettledExit.TimedOut) {
		retErr = fmt.Errorf("synthetic strict runner unsuccessful: %v %+v", done.err, done.result.SettledExit)
	}
	data, readErr := os.ReadFile(journal)
	if readErr != nil {
		t.Fatal(errors.Join(retErr, fmt.Errorf("read synthetic phase journal: %w", readErr)))
	}
	markers := strings.Fields(string(data))
	if len(markers) == 0 {
		t.Fatal(errors.Join(retErr, errors.New("synthetic phase journal is empty")))
	}
	return markers, retErr
}
