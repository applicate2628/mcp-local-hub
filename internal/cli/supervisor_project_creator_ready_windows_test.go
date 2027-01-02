//go:build windows

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"mcp-local-hub/internal/api"
)

func readNativeReadyProjectPublication(registryPath, selector string) (published bool, phase string, err error) {
	var snapshot struct {
		Projects []struct {
			Definition struct {
				Selector string `yaml:"selector"`
			} `yaml:"definition"`
			Published bool `yaml:"published"`
			Attempt   *struct {
				Phase string `yaml:"phase"`
			} `yaml:"attempt"`
		} `yaml:"projects"`
	}
	data, err := api.ReadStateFileInodeAnchoredWithAuditSink(registryPath+".project-demand.yaml", nil)
	if err != nil {
		return false, "", err
	}
	if err := yaml.Unmarshal(data, &snapshot); err != nil {
		return false, "", err
	}
	for _, project := range snapshot.Projects {
		if project.Definition.Selector == selector {
			if project.Attempt != nil {
				phase = project.Attempt.Phase
			}
			return project.Published, phase, nil
		}
	}
	return false, "", nil
}

func nativeReadyProjectTicket(f *nativeReadyProjectFixture) *automaticCreatorTicket {
	return (&projectCreatorFixture{base: f.automaticReservationFixture, records: f.records}).latestTicket(0)
}

func checkNativeReadyProjectRefusal(t *testing.T, f *nativeReadyProjectFixture, opened <-chan automaticReservationResult) {
	t.Helper()
	result := receiveAutomaticReservation(t, opened)
	if result.claim != nil || result.err == nil || f.starts.Load() != 1 {
		t.Fatalf("failed readiness granted a claim or repeated native creation: started=%d err=%v", f.starts.Load(), result.err)
	}
	exit := receiveAutomaticReservation(t, f.fifoExits)
	ticket := nativeReadyProjectTicket(f)
	if ticket == nil || !exit.Valid || exit.CanonicalTaskName != canonicalSupervisorTaskName(ticket.descriptor.TaskName) {
		t.Fatal("the native fixture did not observe its exact original exit")
	}
	f.records.mu.Lock()
	op := ticket.operation
	closed := op.owner != nil && op.terminalErr == nil && op.terminal != nil && op.terminal.Closure() != nil &&
		op.pid == exit.PID && op.generation == exit.PIDGeneration && op.startedAt.UTC().Format(time.RFC3339Nano) == exit.StartedAt
	f.records.mu.Unlock()
	if !closed {
		t.Fatal("the refusal path did not preserve real original creator closure")
	}
	f.unchangedOrdinaryStores(t)
}

func TestProjectCreatorReadyRejectsWrongListenerOrTerminalProof(t *testing.T) {
	for _, mode := range []string{"wrong listener owner", "original exits after observation"} {
		t.Run(mode, func(t *testing.T) {
			f := newNativeReadyProjectFixture(t)
			c := f.controller
			actualProbe := c.targetLivenessProbe
			if actualProbe == nil {
				t.Fatal("native readiness fixture did not install its real listener probe")
			}
			var injecting, injected atomic.Bool
			c.targetLivenessProbe = func(ctx context.Context, descriptor api.SupervisorDaemon, entry DaemonRuntimeEntry, now time.Time) supervisorLivenessVerdict {
				verdict := actualProbe(ctx, descriptor, entry, now)
				if !verdict.TargetReady() || verdict.OwnershipProof != supervisorLivenessProofPortOwnerPID {
					return verdict
				}
				if mode == "wrong listener owner" {
					injected.Store(true)
					return supervisorLivenessVerdict{PortBound: true, Reason: supervisorLivenessReasonPortOwnerMismatch}
				}
				if !injecting.CompareAndSwap(false, true) {
					return verdict
				}
				published, phase, err := readNativeReadyProjectPublication(f.registryPath, f.projects[0].Selector)
				if err != nil || published || phase != "dispatched" {
					t.Error("terminal injection did not reach the dispatched-only listener sample")
					return supervisorLivenessVerdict{Reason: supervisorLivenessReasonPIDDead}
				}
				ticket := nativeReadyProjectTicket(f)
				if ticket == nil || ticket.operation == nil {
					t.Error("terminal injection lacks the exact native creator")
					return supervisorLivenessVerdict{Reason: supervisorLivenessReasonPIDDead}
				}
				f.records.mu.Lock()
				owner := ticket.operation.owner
				f.records.mu.Unlock()
				if owner == nil {
					t.Error("terminal injection lacks the original process retention")
					return supervisorLivenessVerdict{Reason: supervisorLivenessReasonPIDDead}
				}
				closure, err := f.records.completeTerminal(ctx, ticket.operation, owner.TerminateCreatorAndWait)
				if err != nil || closure == nil || closure.Closure() == nil {
					t.Errorf("could not close the original fixture creator before confirmation: %v", err)
					return supervisorLivenessVerdict{Reason: supervisorLivenessReasonPIDDead}
				}
				injected.Store(true)
				// Return the genuine sample taken before the original exited.
				// The confirmation path must detect that it is already stale.
				return verdict
			}
			opened := f.begin(f.ctx, f.projects[0], f.start)
			checkNativeReadyProjectRefusal(t, f, opened)
			if !injected.Load() {
				t.Fatal("fixture did not reach the exact live listener boundary")
			}
			published, _, err := readNativeReadyProjectPublication(f.registryPath, f.projects[0].Selector)
			if err != nil || published {
				t.Fatalf("unproved or terminated listener published a binding: %v", err)
			}
		})
	}
}

func TestProjectCreatorReadyDoesNotPublishAfterMarkerLossDuringConfirmation(t *testing.T) {
	f := newNativeReadyProjectFixture(t)
	c := f.controller
	actualProbe := c.targetLivenessProbe
	if actualProbe == nil {
		t.Fatal("native readiness fixture did not install its real listener probe")
	}
	project := f.projects[0]
	marker := filepath.Join(project.Directory, "go.mod")
	var positiveSamples atomic.Int32
	var removed atomic.Bool
	c.targetLivenessProbe = func(ctx context.Context, descriptor api.SupervisorDaemon, entry DaemonRuntimeEntry, now time.Time) supervisorLivenessVerdict {
		verdict := actualProbe(ctx, descriptor, entry, now)
		if !verdict.TargetReady() || verdict.OwnershipProof != supervisorLivenessProofPortOwnerPID {
			return verdict
		}
		switch positiveSamples.Add(1) {
		case 1:
			// The initial successful probe precedes registry confirmation.
			published, phase, err := readNativeReadyProjectPublication(f.registryPath, project.Selector)
			if err != nil || published || phase != "dispatched" {
				t.Error("the initial listener sample did not observe an unpublished dispatch")
			}
		case 2:
			// The second positive sample is the real verification inside
			// confirmation. Change only the fixture marker while the owner
			// holds its locks. Return the genuine listener proof unchanged.
			if err := os.Remove(marker); err != nil {
				t.Error("could not remove the fixture project marker")
			} else {
				removed.Store(true)
			}
		}
		return verdict
	}
	opened := f.begin(f.ctx, project, f.start)
	checkNativeReadyProjectRefusal(t, f, opened)
	if !removed.Load() || f.terminations.Load() != 1 {
		t.Fatalf("confirmation did not refuse the changed marker and drain the original child once: marker removed=%t terminations=%d", removed.Load(), f.terminations.Load())
	}
	published, phase, err := readNativeReadyProjectPublication(f.registryPath, project.Selector)
	if err != nil || published || phase != "" {
		t.Fatalf("stale qualification retained a published or current attempt after original closure: published=%t phase=%q err=%v", published, phase, err)
	}
}

func TestProjectCreatorReadyRejectsStopQueuedBeforePublication(t *testing.T) {
	f := newNativeReadyProjectFixture(t)
	c := f.controller
	actualProbe := c.targetLivenessProbe
	if actualProbe == nil {
		t.Fatal("native readiness fixture did not install its real listener probe")
	}
	type confirmedSample struct {
		ticket    *automaticCreatorTicket
		confirmed api.ProjectDemandReservation
		entry     DaemonRuntimeEntry
		err       error
	}
	sampled := make(chan confirmedSample, 1)
	allowProbeReturn := make(chan struct{})
	resume := sync.OnceFunc(func() { close(allowProbeReturn) })
	defer resume()
	var captured atomic.Bool
	c.targetLivenessProbe = func(ctx context.Context, descriptor api.SupervisorDaemon, entry DaemonRuntimeEntry, now time.Time) supervisorLivenessVerdict {
		verdict := actualProbe(ctx, descriptor, entry, now)
		if !verdict.TargetReady() || verdict.OwnershipProof != supervisorLivenessProofPortOwnerPID || captured.Load() {
			return verdict
		}
		project := f.projects[0]
		published, phase, err := readNativeReadyProjectPublication(f.registryPath, project.Selector)
		if err != nil || !published || phase != "confirmed" || !captured.CompareAndSwap(false, true) {
			return verdict
		}
		// Only the post-confirmation probe can enter this branch. Reading
		// the immutable confirmed reservation here never reenters the
		// registry while the confirmation verifier holds its locks.
		sample := confirmedSample{ticket: nativeReadyProjectTicket(f), entry: entry}
		if sample.ticket == nil {
			sample.err = errors.New("confirmed sample did not retain a creator ticket")
		} else {
			observedOnly := errors.New("test observed the existing reservation without attaching")
			err := f.registry.WithProjectDemandReservation(ctx, project.Directory, project.Selector, project.Language, descriptor.LSPRegistrationID,
				func(current api.ProjectDemandReservation, newlyReserved bool) error {
					if newlyReserved || !current.SameAttempt(sample.ticket.dispatched) {
						return errors.New("confirmed sample did not match the original dispatch")
					}
					sample.confirmed = current
					return observedOnly
				})
			if !errors.Is(err, observedOnly) {
				sample.err = errors.Join(errors.New("could not observe the confirmed reservation"), err)
			}
		}
		sampled <- sample
		select {
		case <-allowProbeReturn:
		case <-ctx.Done():
		}
		return verdict
	}
	opened := f.begin(f.ctx, f.projects[0], f.start)
	sample := receiveAutomaticReservation(t, sampled)
	if sample.err != nil {
		t.Fatal(sample.err)
	}
	task := canonicalSupervisorTaskName(f.task(0))
	stopBarrier := make(chan struct{})
	stopApplied := make(chan struct{})
	c.eventLoop.RegisterHandler(func(event api.LoopEvent) {
		if event.Kind != evControllerBarrier || event.Body[controllerBarrierResultBodyKey] != stopBarrier {
			return
		}
		c.daemonIntent.Refresh(&api.DaemonIntentFile{Tasks: map[string]api.DaemonIntent{
			task: {Desired: api.IntentDesiredStopped, Reason: api.IntentReasonUserDisabled, UpdatedAt: time.Now().UTC()},
		}})
		close(stopApplied)
	})
	if err := c.eventLoop.PostCtx(f.ctx, api.LoopEvent{
		Kind: evControllerBarrier, Body: map[string]any{controllerBarrierResultBodyKey: stopBarrier},
	}); err != nil {
		t.Fatal(err)
	}
	err := c.publishAutomaticCreatorReady(f.ctx, sample.ticket, sample.confirmed, sample.entry)
	receiveAutomaticReservation(t, stopApplied)
	if err == nil || !strings.Contains(err.Error(), "stop") {
		t.Fatalf("queued stop did not refuse genuine confirmed readiness: %v", err)
	}
	resume()
	checkNativeReadyProjectRefusal(t, f, opened)
}
