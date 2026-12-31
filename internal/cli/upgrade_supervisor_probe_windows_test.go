//go:build windows

package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestUpgradeSupervisorProbeProtocol(t *testing.T) {
	for _, args := range [][]string{nil, {"Product"}, {"Product", upgradeSupervisorProbeArg + "=x"}, {"Product", upgradeSupervisorProbeArg, "extra"}} {
		if handled, _ := HandleUpgradeSupervisorProbe(args); handled {
			t.Fatal("unexpected probe invocation")
		}
	}
	for _, tc := range []struct {
		name     string
		member   bool
		queryErr error
		want     string
		code     int
	}{
		{"independent", false, nil, upgradeSupervisorOutsideJob, 0},
		{"member", true, nil, upgradeSupervisorInsideJob, 0},
		{"unknown", false, io.ErrUnexpectedEOF, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			code := writeUpgradeSupervisorProbe(strings.NewReader(upgradeSupervisorProbeRelease), &out, func() (bool, error) { return tc.member, tc.queryErr })
			if code != tc.code || out.String() != tc.want {
				t.Fatal("unexpected probe result")
			}
		})
	}
}

func TestUpgradeSupervisorProbeSettlement(t *testing.T) {
	for _, tc := range []struct {
		name           string
		reply          string
		identity, exit error
		cancel         bool
		success        bool
	}{
		{"normal", upgradeSupervisorOutsideJob, nil, nil, false, true},
		{"membership", upgradeSupervisorInsideJob, nil, nil, false, false},
		{"empty", "", nil, nil, false, false},
		{"extra", upgradeSupervisorOutsideJob + "x", nil, nil, false, false},
		{"identity", upgradeSupervisorOutsideJob, io.ErrUnexpectedEOF, nil, false, false},
		{"exit", upgradeSupervisorOutsideJob, nil, io.ErrClosedPipe, false, false},
		{"cancel", upgradeSupervisorOutsideJob, nil, nil, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var reply bytes.Buffer
			var events string
			release := &probeReleaseRecorder{events: &events}
			err := settleUpgradeSupervisorProbe(ctx, &reply, release, func() error {
				events += "verify"
				if tc.cancel {
					cancel()
				}
				return tc.identity
			}, func() error {
				events += " wait"
				reply.WriteString(tc.reply)
				return tc.exit
			})
			want := "verify release close wait"
			if tc.identity != nil || tc.cancel {
				want = "verify close wait"
			}
			if (err == nil) != tc.success || events != want {
				t.Fatalf("settlement=%v events=%s", err, events)
			}
			for _, cause := range []error{tc.identity, tc.exit, ctx.Err()} {
				if cause != nil && !errors.Is(err, cause) {
					t.Fatalf("lost cause: %v", cause)
				}
			}
		})
	}
}

type syntheticUpgradeProbeSource struct{ checks int }

func (s *syntheticUpgradeProbeSource) VerifyOriginalProductProcessHandle(uintptr) error {
	s.checks++
	return nil
}
func (*syntheticUpgradeProbeSource) Close() error { return nil }

func TestUpgradeSupervisorProbeLaunchRefusal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	source := &syntheticUpgradeProbeSource{}
	attempts := 0
	const exe = "X:\\synthetic\\Product.exe"
	start := func(cmd *exec.Cmd, _ func() *exec.Cmd) (*exec.Cmd, error) {
		attempts++
		if cmd.Path != exe || len(cmd.Args) != 2 || cmd.Args[1] != upgradeSupervisorProbeArg || cmd.Env == nil || len(cmd.Env) != 0 || cmd.Stdin == nil || cmd.Cancel == nil || cmd.SysProcAttr == nil {
			t.Fatal("probe command is not isolated")
		}
		return nil, io.ErrClosedPipe
	}
	if err := preflightUpgradeSupervisorWithStart(ctx, exe, source, start); !errors.Is(err, io.ErrClosedPipe) || attempts != 1 || source.checks != 1 {
		t.Fatalf("launch refusal: %v", err)
	}
	cancel()
	if err := preflightUpgradeSupervisorWithStart(ctx, exe, source, start); !errors.Is(err, context.Canceled) || attempts != 1 {
		t.Fatal("cancelled launch attempted")
	}
}

type probeReleaseRecorder struct{ events *string }

func (r *probeReleaseRecorder) Write(b []byte) (int, error) {
	if string(b) != upgradeSupervisorProbeRelease {
		return 0, io.ErrUnexpectedEOF
	}
	*r.events += " release"
	return len(b), nil
}

func (r *probeReleaseRecorder) Close() error {
	*r.events += " close"
	return nil
}

func TestUpgradeSupervisorProbeRelease(t *testing.T) {
	for _, malformed := range []string{"", "release", upgradeSupervisorProbeRelease + "x", "incorrect"} {
		if writeUpgradeSupervisorProbe(strings.NewReader(malformed), io.Discard, func() (bool, error) {
			t.Fatal("Job queried without exact release")
			return false, nil
		}) == 0 {
			t.Fatal("accepted invalid release")
		}
	}
	for _, cancelEarly := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		reader, release := io.Pipe()
		var reply bytes.Buffer
		done := make(chan int, 1)
		go func() {
			defer reader.Close()
			done <- writeUpgradeSupervisorProbe(reader, &reply, func() (bool, error) { return false, nil })
		}()
		result := -1
		err := settleUpgradeSupervisorProbe(ctx, &reply, release, func() error {
			select {
			case <-done:
				t.Fatal("child exited before proof")
			default:
			}
			if cancelEarly {
				cancel()
			}
			return nil
		}, func() error {
			select {
			case result = <-done:
				return nil
			case <-time.After(time.Second):
				reader.Close()
				<-done
				return errors.New("child stayed blocked after release close")
			}
		})
		cancel()
		if cancelEarly {
			if !errors.Is(err, context.Canceled) || result != 1 || reply.Len() != 0 {
				t.Fatalf("cancelled release: %v", err)
			}
		} else if err != nil || result != 0 {
			t.Fatalf("verified release: %v", err)
		}
	}
}
