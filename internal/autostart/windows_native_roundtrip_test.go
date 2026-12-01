//go:build windows

package autostart

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mcp-local-hub/internal/scheduler"
)

// This opt-in shares the existing Scheduler QA prefix and factory seam. Only
// registration, native export, Ready, and repeat Enable are qualified: the
// command deliberately does not exist, and the fixture never requests Run.
func TestWindowsBackend_EnableNativeRegistrationRoundTrip(t *testing.T) {
	if os.Getenv("MCPHUB_TARGET_SCHEDULER_QA") != "1" {
		t.Skip("set MCPHUB_TARGET_SCHEDULER_QA=1 for the native autostart registration round trip")
	}
	if os.Getenv("MCPHUB_E2E_SCHEDULER") == "none" {
		t.Fatal("native autostart qualification cannot use the noop Scheduler")
	}

	// The native command owner sets TEMP/TMP to its isolated fixture root.
	command := filepath.Join(t.TempDir(), "absent-mcphub.exe")
	if !filepath.IsAbs(command) {
		t.Fatal("native fixture requires an absolute temporary directory")
	}
	if _, err := os.Lstat(command); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixture command must not exist: %v", err)
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatalf("random task suffix: %v", err)
	}
	name := fmt.Sprintf(`\mcp-local-hub-qa-scheduler-%d-%x`, time.Now().UTC().UnixNano(), suffix)
	native, err := scheduler.New()
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}
	fixture := &nativeAutostartScheduler{fakeScheduler: &fakeScheduler{}, native: native, name: name}
	previous := schedulerFactoryFn
	schedulerFactoryFn = func() (scheduler.Scheduler, error) { return fixture, nil }
	t.Cleanup(func() { schedulerFactoryFn = previous })
	t.Cleanup(func() {
		// Randomness avoids collisions; it grants no generation authority.
		// This explicit QA-name cleanup follows only a successful own Create.
		if !fixture.created {
			return
		}
		if err := native.Delete(name); err != nil {
			t.Errorf("cleanup delete %q: %v", name, err)
		}
		if raw, err := native.ExportXML(name); len(raw) != 0 || !errors.Is(err, scheduler.ErrTaskNotFound) {
			t.Errorf("cleanup export %q: bytes=%d err=%v, want typed absence", name, len(raw), err)
		} else {
			t.Log("native fixture cleanup confirmed typed absence")
		}
	})
	t.Logf("native fixture task: %q", name)

	opts := Options{MCPHubPath: command}
	backend := &windowsBackend{}
	if err := backend.Enable(opts); err != nil {
		t.Fatalf("fresh Enable: %v", err)
	}
	if !fixture.created || len(fixture.createCalls) != 1 {
		t.Fatal("fresh Enable did not create exactly one native fixture registration")
	}
	before, err := native.ExportXML(name)
	if err != nil || len(before) == 0 {
		t.Fatalf("export created task: bytes=%d err=%v", len(before), err)
	}
	status, err := native.Status(name)
	if err != nil || status.Name != name || status.RuntimeState != scheduler.TaskRuntimeReady {
		t.Fatalf("created task state=%v name=%q err=%v, want exact fixture in Ready", status.RuntimeState, status.Name, err)
	}
	t.Logf("native export bytes=%d sha256=%x; state=Ready", len(before), sha256.Sum256(before))
	for range 2 {
		if err := backend.Enable(opts); err != nil {
			t.Fatalf("repeat Enable: %v", err)
		}
	}
	if len(fixture.createCalls) != 1 || len(fixture.deleteCalls) != 0 || len(fixture.exportCalls) != 3 || len(fixture.statusCalls) != 2 {
		t.Fatalf("repeat Enable mutated or skipped native observations: create=%d delete=%d export=%d status=%d", len(fixture.createCalls), len(fixture.deleteCalls), len(fixture.exportCalls), len(fixture.statusCalls))
	}
	after, err := native.ExportXML(name)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("repeat Enable changed the native definition: before=%x after=%x err=%v", sha256.Sum256(before), sha256.Sum256(after), err)
	}
}

// This separate native criterion covers the OFF projection's Delete and
// independent Status readback. The explicit QA-name operation and its cleanup
// have the same absent-action boundary as the registration-only fixture above;
// no installed Product task or action is admitted by this test.
func TestWindowsBackend_ProjectAutorunDisabledNativeRoundTrip(t *testing.T) {
	if os.Getenv("MCPHUB_TARGET_SCHEDULER_QA") != "1" {
		t.Skip("set MCPHUB_TARGET_SCHEDULER_QA=1 for the authorized native autorun OFF round trip")
	}
	if os.Getenv("MCPHUB_E2E_SCHEDULER") == "none" {
		t.Fatal("native autorun OFF qualification cannot use the noop Scheduler")
	}

	command := filepath.Join(t.TempDir(), "absent-mcphub.exe")
	if !filepath.IsAbs(command) {
		t.Fatal("native fixture requires an absolute temporary directory")
	}
	if _, err := os.Lstat(command); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixture command must not exist: %v", err)
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatalf("random task suffix: %v", err)
	}
	name := fmt.Sprintf(`\mcp-local-hub-qa-scheduler-off-%d-%x`, time.Now().UTC().UnixNano(), suffix)
	native, err := scheduler.New()
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}
	fixture := &nativeAutostartScheduler{
		fakeScheduler: &fakeScheduler{}, native: native, name: name, allowDelete: true,
	}
	previous := schedulerFactoryFn
	schedulerFactoryFn = func() (scheduler.Scheduler, error) { return fixture, nil }
	t.Cleanup(func() { schedulerFactoryFn = previous })
	t.Cleanup(func() {
		// The cleanup is a separately authorized QA-name operation, not a
		// rollback right inferred from the receipt, random name, or XML.
		if !fixture.created {
			return
		}
		current, err := native.ExportXML(name)
		if errors.Is(err, scheduler.ErrTaskNotFound) && len(current) == 0 {
			t.Log("native OFF fixture cleanup confirmed typed absence")
			return
		}
		if fixture.deleteOutcomeUnknown {
			t.Errorf("retain QA task %q: prior native Delete failed; cleanup will not retry", name)
			return
		}
		if err != nil || len(fixture.deleteXML) == 0 || !bytes.Equal(current, fixture.deleteXML) {
			t.Errorf("retain QA task %q: cleanup definition is unconfirmed or changed (read error: %v)", name, err)
			return
		}
		if err := fixture.Delete(WindowsTaskName); err != nil {
			t.Errorf("cleanup delete QA task %q: %v", name, err)
		}
		if raw, err := native.ExportXML(name); len(raw) != 0 || !errors.Is(err, scheduler.ErrTaskNotFound) {
			t.Errorf("cleanup export QA task %q: bytes=%d err=%v, want typed absence", name, len(raw), err)
		} else {
			t.Log("native OFF fixture cleanup confirmed typed absence")
		}
	})
	t.Logf("native OFF fixture task: %q", name)

	opts := Options{MCPHubPath: command}
	backend := &windowsBackend{}
	if err := backend.Enable(opts); err != nil {
		t.Fatalf("seed Enable: %v", err)
	}
	if !fixture.created || len(fixture.createCalls) != 1 || len(fixture.exportCalls) != 1 ||
		len(fixture.deleteCalls) != 0 || len(fixture.statusCalls) != 0 {
		t.Fatalf("seed must create once from observed absence: created=%t create=%d export=%d delete=%d status=%d",
			fixture.created, len(fixture.createCalls), len(fixture.exportCalls), len(fixture.deleteCalls), len(fixture.statusCalls))
	}
	before, err := native.ExportXML(name)
	if err != nil || len(before) == 0 {
		t.Fatalf("export seeded QA task: bytes=%d err=%v", len(before), err)
	}
	fixture.deleteXML = bytes.Clone(before)
	status, err := native.Status(name)
	if err != nil || status.Name != name || status.RuntimeState != scheduler.TaskRuntimeReady {
		t.Fatalf("seeded task state=%v name=%q err=%v, want exact QA task in Ready", status.RuntimeState, status.Name, err)
	}
	t.Logf("native OFF seed export bytes=%d sha256=%x; state=Ready", len(before), sha256.Sum256(before))

	enabled := false
	for round := 1; round <= 2; round++ {
		if err := ProjectAutorunDisabled(&enabled, backend, opts); err != nil {
			t.Fatalf("OFF round %d: %v", round, err)
		}
		if enabled || len(fixture.createCalls) != 1 || len(fixture.exportCalls) != 1 ||
			len(fixture.deleteCalls) != round || len(fixture.statusCalls) != round {
			t.Fatalf("OFF round %d changed policy, recreated, or missed independent Status: enabled=%t create=%d export=%d delete=%d status=%d",
				round, enabled, len(fixture.createCalls), len(fixture.exportCalls), len(fixture.deleteCalls), len(fixture.statusCalls))
		}
		if raw, err := native.ExportXML(name); len(raw) != 0 || !errors.Is(err, scheduler.ErrTaskNotFound) {
			t.Fatalf("OFF round %d independent export: bytes=%d err=%v, want typed absence", round, len(raw), err)
		}
		t.Logf("native OFF round=%d delete=%d status=%d; independent export confirmed typed absence",
			round, len(fixture.deleteCalls), len(fixture.statusCalls))
	}
}

// Reuse the existing recording fake for forbidden operations: Run/Stop/ImportXML/List
// panic. The overrides never forward a product task name. Delete additionally
// requires the OFF fixture's explicit opt-in and confirmed own creation/readback.
type nativeAutostartScheduler struct {
	*fakeScheduler
	native               scheduler.Scheduler
	name                 string
	created              bool
	allowDelete          bool
	deleteXML            []byte
	deleteOutcomeUnknown bool
}

func (s *nativeAutostartScheduler) Create(spec scheduler.TaskSpec) error {
	s.createCalls = append(s.createCalls, spec)
	if spec.Name != WindowsTaskName || len(s.createCalls) != 1 {
		return errors.New("native fixture refuses unexpected or repeated Create")
	}
	spec.Name = s.name
	if err := s.native.Create(spec); err != nil {
		return fmt.Errorf("fixture Create %q failed; any observed registration is retained: %w", s.name, err)
	}
	s.created = true
	return nil
}

func (s *nativeAutostartScheduler) Delete(name string) error {
	s.deleteCalls = append(s.deleteCalls, name)
	if name != WindowsTaskName || !s.allowDelete || !s.created || len(s.deleteXML) == 0 || s.deleteOutcomeUnknown {
		return errors.New("native fixture refuses unadmitted Delete")
	}
	// Explicit authorization for this QA-name operation is the authority.
	// XML equality only narrows it: an unknown or changed registration is
	// retained, and equality is never claimed as a generation-ownership proof.
	current, err := s.native.ExportXML(s.name)
	if !errors.Is(err, scheduler.ErrTaskNotFound) || len(current) != 0 {
		if err != nil || !bytes.Equal(current, s.deleteXML) {
			return fmt.Errorf("retain QA task %q: delete definition is unconfirmed or changed (read error: %v)", s.name, err)
		}
	}
	err = s.native.Delete(s.name)
	if err != nil {
		// A failed mutation is not retried by cleanup, even if an equal XML
		// definition is later observed. Typed absence can still settle it.
		s.deleteOutcomeUnknown = true
	}
	return err
}

func (s *nativeAutostartScheduler) ExportXML(name string) ([]byte, error) {
	s.exportCalls = append(s.exportCalls, name)
	if name != WindowsTaskName {
		return nil, errors.New("native fixture refuses unexpected ExportXML name")
	}
	return s.native.ExportXML(s.name)
}

func (s *nativeAutostartScheduler) Status(name string) (scheduler.TaskStatus, error) {
	s.statusCalls = append(s.statusCalls, name)
	if name != WindowsTaskName {
		return scheduler.TaskStatus{}, errors.New("native fixture refuses unexpected Status name")
	}
	return s.native.Status(s.name)
}
