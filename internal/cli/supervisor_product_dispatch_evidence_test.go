package cli

import (
	"context"
	"testing"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/process"
)

func TestProductDispatchEvidenceRequiresCurrentCreator(t *testing.T) {
	started := time.Unix(8, 0).UTC()
	for _, tc := range []struct {
		name   string
		change func(*daemonCreatorOperation, *DaemonRuntimeEntry, *int)
		want   bool
	}{
		{"same owner", func(*daemonCreatorOperation, *DaemonRuntimeEntry, *int) {}, true},
		{"old generation", func(_ *daemonCreatorOperation, e *DaemonRuntimeEntry, _ *int) { e.PIDGeneration++ }, false},
		{"new root birth", func(_ *daemonCreatorOperation, e *DaemonRuntimeEntry, _ *int) {
			e.StartedAt = e.StartedAt.Add(time.Second)
		}, false},
		{"another task", func(o *daemonCreatorOperation, _ *DaemonRuntimeEntry, _ *int) { o.task = "other" }, false},
		{"other listener", func(_ *daemonCreatorOperation, _ *DaemonRuntimeEntry, candidate *int) { *candidate = 43 }, false},
		{"old adoption without creator", func(o *daemonCreatorOperation, _ *DaemonRuntimeEntry, _ *int) { o.owner = nil }, false},
		{"stop requested", func(o *daemonCreatorOperation, _ *DaemonRuntimeEntry, _ *int) { o.forceStopRequested = true }, false},
		{"root already exited", func(o *daemonCreatorOperation, _ *DaemonRuntimeEntry, _ *int) { o.root.Known = true }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := &daemonCreatorOperation{task: "fixture", generation: 5, pid: 9, startedAt: started, owner: &process.ProvisionalProcess{}}
			entry := DaemonRuntimeEntry{PIDGeneration: 5, CurrentPID: 9, StartedAt: started, State: daemonRuntimeStateRunning}
			r := &daemonCreatorRecords{operations: []*daemonCreatorOperation{root}}
			identity := process.ProductDispatchIdentity{PID: 42, NativeBirthFILETIME: 84}
			r.recordProductDispatch(root, 4, 9, process.ProductDispatchIdentity{PID: 43, NativeBirthFILETIME: 85})
			r.recordProductDispatch(root, 5, 9, identity)
			r.recordProductDispatch(root, 5, 9, process.ProductDispatchIdentity{PID: 43, NativeBirthFILETIME: 85})
			if root.productDispatch != identity {
				t.Fatalf("original data overwritten or never bound: %+v", root.productDispatch)
			}
			candidate := 42
			tc.change(root, &entry, &candidate)
			got := r.currentProductDispatch("fixture", entry, candidate)
			if (got.owner != nil) != tc.want {
				t.Fatalf("matched wrong creator: matched=%t want=%t", got.owner != nil, tc.want)
			}
		})
	}
}

func TestProductDispatchEvidenceRequiresExactLiveMemberBirth(t *testing.T) {
	identity := process.ProductDispatchIdentity{PID: 42, NativeBirthFILETIME: 84}
	row := process.OriginalJobMemberRowV1{
		PID: 42, NativeBirthFILETIME: 84, MembershipDefined: true, IsMember: true, LiveDefined: true, Live: true,
	}
	good := process.OriginalJobMemberSnapshotV1{Complete: true, Rows: []process.OriginalJobMemberRowV1{row}}
	if !productDispatchMemberPresent(good, identity) {
		t.Fatal("exact live original member missing")
	}
	for i := range 4 {
		bad := good
		bad.Rows = []process.OriginalJobMemberRowV1{row}
		switch i {
		case 0:
			bad.Complete = false
		case 1:
			bad.Rows[0].NativeBirthFILETIME++
		case 2:
			bad.Rows[0].IsMember = false
		case 3:
			bad.Rows[0].Live = false
		}
		if productDispatchMemberPresent(bad, identity) {
			t.Fatalf("unproved observation %d matched: %+v", i, bad)
		}
	}
}

func TestProductDispatchEvidenceIsReadinessOnlyAndRechecksSocket(t *testing.T) {
	d := api.SupervisorDaemon{TaskName: "fixture", Port: 9127}
	base := supervisorLivenessVerdict{Reason: supervisorLivenessReasonPortOwnerMismatch, ObservedPortOwnerPID: 42}
	for _, tc := range []struct {
		name      string
		verified  bool
		socketPID int
		want      bool
	}{
		{"exact owner", true, 42, true},
		{"foreign job or birth", false, 42, false},
		{"owner changed after proof", true, 43, false},
		{"owner vanished after proof", true, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := observeAdmittedProductListener(t.Context(), d, DaemonRuntimeEntry{}, base,
				func(_ context.Context, task string, _ DaemonRuntimeEntry, owner int, sample func() bool) bool {
					if task != d.TaskName || owner != 42 {
						t.Fatal("proof was retargeted")
					}
					return tc.verified && sample()
				},
				func(ctx context.Context, port int) (int, bool, error) {
					if _, ok := ctx.Deadline(); !ok {
						t.Fatal("socket observation must be bounded")
					}
					if port != 9127 || !tc.verified {
						t.Fatal("unexpected fresh socket check")
					}
					return tc.socketPID, tc.socketPID > 0, nil
				})
			if (got.Live && got.PortBound) != tc.want || got.TargetReady() {
				t.Fatalf("unexpected readiness or permission projection: %+v", got)
			}
			if !tc.want && got != base {
				t.Fatalf("negative evidence changed the direct verdict: %+v", got)
			}
		})
	}
}
