package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
)

func TestRouteOwnerStatusIncumbent(t *testing.T) {
	const port, originalPID = 9137, 412
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	application := filepath.Join(t.TempDir(), "mcphub.exe")
	creators := &daemonCreatorRecords{routeAggregate: &routeAggregateSupervisor{
		ctx: ctx, launch: api.RouteAggregateLaunch{Peer: api.SupervisorProcessIdentityV1{ImagePath: application}},
	}}
	descriptor := api.BuildBuiltinRouteDaemon(application, port)
	operation, err := creators.begin(api.BuiltinRouteTaskName)
	if err != nil {
		t.Fatal(err)
	}
	cmd := &exec.Cmd{Path: application, Args: append([]string{application}, descriptor.Args...)}
	creators.prepareRouteAggregateLaunch(operation, descriptor, cmd)
	if operation.routeOwnerLaunch == nil {
		t.Fatal("exact launch was not retained")
	}
	descriptor.Args[2] = "1"
	if operation.routeOwnerLaunch.descriptor.Args[2] != "9137" {
		t.Fatal("caller mutation changed the retained launch descriptor")
	}
	wrongCommand := &exec.Cmd{Path: application, Args: []string{application, "route", "--port", "9138"}}
	wrongOperation := &daemonCreatorOperation{task: api.BuiltinRouteTaskName}
	creators.prepareRouteAggregateLaunch(wrongOperation, api.BuildBuiltinRouteDaemon(application, port), wrongCommand)
	if wrongOperation.routeOwnerLaunch != nil {
		t.Fatal("descriptor without matching launch command supplied evidence")
	}
	tracker := NewDaemonRuntimeTracker()
	birth := time.Date(2026, 1, 2, 0, 0, 0, 123, time.UTC)
	tracker.MarkSpawned(api.BuiltinRouteTaskName, 242, birth.Add(-time.Second))
	operation.generation = tracker.MarkSpawned(api.BuiltinRouteTaskName, originalPID, birth)
	creators.endStart(operation, nil)
	binding := &routeAggregateBinding{operation: operation, originalPID: originalPID, generation: operation.generation, ready: true}
	creators.routeAggregate.binding = binding
	checks := 0
	checkPeer := func(ctx context.Context, b *routeAggregateBinding, gotTracker *DaemonRuntimeTracker) error {
		checks++
		if b != binding || gotTracker != tracker {
			return errAggregatePeerChanged
		}
		generation, err := creators.currentRouteAggregateGeneration(gotTracker, b.operation, originalPID, birth)
		if err != nil || generation != b.generation {
			return errAggregatePeerChanged
		}
		return ctx.Err()
	}
	listener := func(pid uint32) func(context.Context, uint16) (uint32, error) {
		return func(ctx context.Context, gotPort uint16) (uint32, error) {
			if gotPort != port || checks != 1 {
				t.Fatalf("port=%d, peer checks at observation=%d", gotPort, checks)
			}
			return pid, ctx.Err()
		}
	}
	before := tracker.Snapshot()
	for _, tc := range []struct {
		pid     uint32
		verdict string
	}{{originalPID, api.RouteOwnerVerified}, {originalPID + 1, api.RouteOwnerUnverified}, {0, api.RouteOwnerUnverified}} {
		checks = 0
		got, err := creators.verifyRouteOwnerStatus(ctx, tracker, checkPeer, listener(tc.pid))
		want := api.RouteOwnerStatus{Verdict: tc.verdict, Port: port, Generation: 2}
		if got != want || err != nil || checks != 2 {
			t.Fatalf("listener %d: got %+v, checks=%d, error=%v; want %+v", tc.pid, got, checks, err, want)
		}
	}
	for _, tc := range []struct {
		name   string
		second uint32
	}{{"absent", 0}, {"moved", originalPID + 1}, {"stable", originalPID}} {
		t.Run("second listener "+tc.name, func(t *testing.T) {
			checks, reads := 0, 0
			probePeer := func(ctx context.Context, b *routeAggregateBinding, tracker *DaemonRuntimeTracker) error {
				checks++
				if reads != 0 && reads != 2 {
					t.Errorf("creator checked after %d reads, want the two samples inside the fence", reads)
				}
				generation, err := creators.currentRouteAggregateGeneration(tracker, b.operation, originalPID, birth)
				if err != nil || generation != b.generation {
					return errAggregatePeerChanged
				}
				return ctx.Err()
			}
			got, err := creators.verifyRouteOwnerStatus(ctx, tracker, probePeer, func(gotContext context.Context, gotPort uint16) (uint32, error) {
				if gotContext != ctx || gotPort != port || checks != 1 {
					t.Fatalf("listener sample used a different deadline, launch port or peer fence")
				}
				reads++
				if reads == 1 {
					return originalPID, nil
				}
				return tc.second, nil
			})
			want := api.RouteOwnerUnverified
			if tc.second == originalPID {
				want = api.RouteOwnerVerified
			}
			if err != nil || checks != 2 || reads != 2 || got.Verdict != want || got.Port != port || got.Generation != 2 {
				t.Errorf("unchanged creator with second listener %s: got %+v, checks=%d, reads=%d, err=%v; want verdict=%s", tc.name, got, checks, reads, err, want)
			}
		})
	}
	if !reflect.DeepEqual(tracker.Snapshot(), before) || creators.routeAggregate.binding != binding || binding.pending != nil {
		t.Fatal("read-only status changed route, tracker or child exchange")
	}
	goodLaunch := operation.routeOwnerLaunch
	badLaunch := *goodLaunch
	badLaunch.sourceDigest, err = bindMCPFrontRouteDescriptor("destination", &badLaunch.descriptor)
	if err != nil {
		t.Fatal(err)
	}
	operation.routeOwnerLaunch = &badLaunch
	checks = 0
	if got, err := creators.verifyRouteOwnerStatus(ctx, tracker, checkPeer, listener(originalPID)); got != (api.RouteOwnerStatus{}) || !errors.Is(err, errAggregateUnavailable) {
		t.Fatalf("wrong-role descriptor evidence: %+v, %v", got, err)
	}
	operation.routeOwnerLaunch = goodLaunch

	observing := make(chan struct{})
	release := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		reads := 0
		_, err := creators.verifyRouteOwnerStatus(ctx, tracker, checkPeer, func(context.Context, uint16) (uint32, error) {
			reads++
			if reads > 1 {
				return originalPID, nil
			}
			close(observing)
			select {
			case <-release:
				return originalPID, nil
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		})
		finished <- err
	}()
	select {
	case <-observing:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := creators.verifyRouteOwnerStatus(ctx, tracker, checkPeer, listener(originalPID)); !errors.Is(err, errAggregateBusy) {
		t.Fatalf("overlapping listener scan returned %v", err)
	}

	// Simulate a same-port, same-number PID replacement during the scan.
	// If the scan holds a controller/creator lock this transition cannot finish.
	replaced := make(chan struct{})
	go func() {
		creators.mu.Lock()
		replacementBirth := birth.Add(time.Second)
		newGeneration := tracker.MarkSpawned(api.BuiltinRouteTaskName, originalPID, replacementBirth)
		creators.operations = append(creators.operations, &daemonCreatorOperation{
			task: api.BuiltinRouteTaskName, generation: newGeneration, routeOwnerLaunch: goodLaunch,
		})
		creators.mu.Unlock()
		close(replaced)
	}()
	select {
	case <-replaced:
		close(release)
	case <-ctx.Done():
		t.Fatal("controller state inaccessible during listener scan")
	}
	select {
	case err := <-finished:
		if !errors.Is(err, errAggregatePeerChanged) {
			t.Fatalf("same-port replacement was not refused: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestRouteOwnerStatusRequiresLive(t *testing.T) {
	cmd := NewRootCmd()
	cmd.SetArgs([]string{"hub-mcp", "status", "--verify-route-owner"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--verify-route-owner requires --live") || out.Len() != 0 {
		t.Fatalf("flag alone: output=%q, error=%v", out.String(), err)
	}
}
