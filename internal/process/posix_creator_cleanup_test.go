//go:build !windows

package process

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestPOSIXOriginalCreatorCleanupWait(t *testing.T) {
	// Synthetic immutable observations only. The Process and Cmd below are
	// inert identity carriers: no method starts, queries or signals an OS PID.
	const pid = 42
	original := &posixContainedChild{pid: pid, cmd: &exec.Cmd{Process: &os.Process{Pid: pid}}}
	other := &posixContainedChild{pid: pid, cmd: &exec.Cmd{Process: &os.Process{Pid: pid}}}
	state, foreign := new(os.ProcessState), new(os.ProcessState)
	original.cmd.ProcessState, other.cmd.ProcessState = state, foreign
	cause := &exec.ExitError{ProcessState: state}
	observation := errors.New("independent observation failed")
	normal, nonzero := syscall.WaitStatus(0), syscall.WaitStatus(7<<8)
	signal := syscall.WaitStatus(syscall.SIGTERM)
	for _, tc := range []struct {
		name              string
		state             *os.ProcessState
		pid               int
		status            any
		waitErr, finalErr error
		want              bool
	}{
		{"normal", state, pid, normal, nil, nil, true},
		{"nonzero", state, pid, nonzero, cause, cause, true},
		{"signal", state, pid, signal, cause, cause, true},
		{"stopped", state, pid, syscall.WaitStatus(int(syscall.SIGSTOP)<<8 | 0x7f), cause, cause, false},
		{"continued", state, pid, syscall.WaitStatus(0xffff), cause, cause, false},
		{"wrong-pid", state, pid + 1, normal, nil, nil, false},
		{"unknown-status", state, pid, struct{}{}, nil, nil, false},
		{"missing-state", nil, pid, normal, nil, nil, false},
		{"foreign-exit-cause", state, pid, signal, &exec.ExitError{ProcessState: foreign}, nil, false},
		{"missing-exit-cause", state, pid, signal, nil, nil, false},
		{"spurious-exit-cause", state, pid, normal, cause, cause, false},
		{"bad-wait", state, pid, normal, observation, observation, false},
		{"joined-at-wait", state, pid, nonzero, errors.Join(observation, cause), cause, false},
		{"joined-after-reap", state, pid, nonzero, cause, errors.Join(observation, cause), false},
		{"error-after-success", state, pid, normal, nil, observation, false},
		{"replaced-exit-cause", state, pid, signal, cause, &exec.ExitError{ProcessState: state}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, _ := tc.status.(syscall.WaitStatus)
			r := containedWaitResult{exitCode: status.ExitStatus(), exited: status.Exited(), err: tc.finalErr,
				posixReap: original.creatorReapEvidence(tc.state, tc.pid, tc.status, tc.waitErr)}
			err := r.creatorCleanupError(original)
			if (err == nil) != tc.want {
				t.Fatalf("cleanup error=%v; want proved=%v", err, tc.want)
			}
			if errors.Is(tc.finalErr, observation) && !errors.Is(err, observation) {
				t.Fatal("lost independent error")
			}
			if err := r.creatorCleanupError(other); err == nil {
				t.Fatal("borrowed wait accepted for distinct owner with same pid")
			}
			if tc.name == "signal" && (r.exited || r.exitCode != -1 || r.err != cause) {
				t.Fatal("signal became a numeric exit or lost original cause")
			}
		})
	}
	if (&posixContainedChild{pid: pid + 1, cmd: original.cmd}).creatorReapEvidence(state, pid+1, normal, nil) != nil {
		t.Fatal("owner and original Cmd.Process disagree")
	}
}

type inertCreatorReap struct {
	*creatorClosureUnitChild
	result containedWaitResult
	done   bool
}

func (c *inertCreatorReap) reapBy(time.Time) (containedWaitResult, bool) { return c.result, c.done }

func TestPOSIXCreatorCleanupRequiresFinalOwnerWait(t *testing.T) {
	for _, tc := range []string{"signal", "joined", "incomplete", "borrowed"} {
		t.Run(tc, func(t *testing.T) {
			p, fake := creatorClosureUnitFixture(creatorExitObservation{})
			owner := &inertCreatorReap{creatorClosureUnitChild: fake, done: true}
			p.owner = owner
			cause := &exec.ExitError{ProcessState: new(os.ProcessState)}
			other := errors.New("observation failed")
			owner.result = containedWaitResult{exitCode: -1, err: cause, posixReap: &creatorReapEvidence{owner: owner, waitErr: cause}}
			switch tc {
			case "joined":
				owner.result.err = errors.Join(other, cause)
			case "incomplete":
				owner.done = false
				// Even an accidental normal-exit flag on the observer cannot
				// become a final reap if the dedicated reaper is incomplete.
				fake.waitResult = containedWaitResult{exited: true}
			case "borrowed":
				owner.result.posixReap.owner = &inertCreatorReap{creatorClosureUnitChild: fake}
			}
			observed, err := p.terminateAndWaitObserved(time.Second)
			want := tc == "signal"
			if observed != want || (err == nil) != want || (fake.closes.Load() == 1) != want || fake.terminations.Load() != 1 {
				t.Fatalf("observed=%v err=%v closes=%d fake requests=%d", observed, err, fake.closes.Load(), fake.terminations.Load())
			}
			if tc == "joined" && !errors.Is(err, other) {
				t.Fatal("lost independent observation error")
			}
		})
	}
}

func TestPOSIXCreatorReapRejectsForeignState(t *testing.T) {
	const pid = 42
	foreignState, actualState := new(os.ProcessState), new(os.ProcessState)
	o := &posixContainedChild{pid: pid, cmd: &exec.Cmd{Process: &os.Process{Pid: pid}, ProcessState: actualState}}
	if proof := o.creatorReapEvidence(foreignState, pid, syscall.WaitStatus(0), nil); proof != nil {
		t.Fatal("foreign ProcessState with same PID accepted")
	}
}
