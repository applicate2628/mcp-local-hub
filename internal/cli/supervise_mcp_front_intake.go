package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"path/filepath"
	"strings"
	"sync/atomic"

	"mcp-local-hub/internal/api"
)

type mcpFrontRouteIntakeStatus uint8

const (
	mcpFrontRouteIntakeUncertain mcpFrontRouteIntakeStatus = iota
	mcpFrontRouteIntakeClear
	mcpFrontRouteIntakeLinkedPending
	mcpFrontRouteIntakeParentMissing
)

type mcpFrontRouteDecision struct {
	parent  string
	refusal string
}

const (
	mcpFrontRoutePendingRefusal = "linked-pending"
	mcpFrontRouteParentRefusal  = "state-root-identity-changed"
)

var errMCPFrontRouteIntakeHeld = errors.New("reserved Route is withheld pending owner review")

// Each supervisor observes its canonical journal off the event loop. A
// published refusal is terminal for this non-issuing supervisor instance.
type mcpFrontRouteIntake struct {
	reportPath string
	decision   atomic.Pointer[mcpFrontRouteDecision]
}

type mcpFrontRouteObservation struct {
	status mcpFrontRouteIntakeStatus
	parent string
}

func (r *mcpFrontRouteIntake) sample(ctx context.Context) mcpFrontRouteObservation {
	if r == nil || r.routeHeld() {
		return mcpFrontRouteObservation{}
	}
	// Use the existing Route recovery deadline for its canonical journal;
	// a reconcile request can supply a shorter deadline.
	readCtx, cancel := context.WithTimeout(ctx, mcpFrontRouteActivationRecoveryTimeout)
	defer cancel()
	status, parent, _ := observeMCPFrontRouteIntake(readCtx, r.reportPath)
	return mcpFrontRouteObservation{status: status, parent: parent}
}

func (r *mcpFrontRouteIntake) nextDecision(observation mcpFrontRouteObservation) mcpFrontRouteDecision {
	if r == nil {
		return mcpFrontRouteDecision{}
	}
	var current mcpFrontRouteDecision
	if last := r.decision.Load(); last != nil {
		current = *last
	}
	if current.refusal != "" {
		return current
	}
	if current.parent != "" && ((observation.parent != "" && observation.parent != current.parent) ||
		observation.status == mcpFrontRouteIntakeParentMissing) {
		current.refusal = mcpFrontRouteParentRefusal
		return current
	}
	if observation.parent != "" {
		current.parent = observation.parent
		if observation.status == mcpFrontRouteIntakeLinkedPending {
			current.refusal = mcpFrontRoutePendingRefusal
		}
	}
	return current
}

func (r *mcpFrontRouteIntake) wouldHold(observation mcpFrontRouteObservation) bool {
	return r.nextDecision(observation).refusal != ""
}

// Only the controller FIFO commits warm observations. Startup seeds the same
// decision before registering the controller. Other goroutines only sample
// disk or read the published decision.
func (r *mcpFrontRouteIntake) acceptObservation(observation mcpFrontRouteObservation) bool {
	if r == nil {
		return false
	}
	next := r.nextDecision(observation)
	current := r.decision.Load()
	if (current != nil && *current == next) || (current == nil && next.parent == "") {
		return next.refusal != ""
	}
	r.decision.Store(&next)
	return next.refusal != ""
}

func (r *mcpFrontRouteIntake) routeHeld() bool {
	if r == nil {
		return false
	}
	decision := r.decision.Load()
	return decision != nil && decision.refusal != ""
}

func enqueueMCPFrontRouteObservation(ctx context.Context, loop *api.EventLoop, intake *mcpFrontRouteIntake, observation mcpFrontRouteObservation) error {
	if intake == nil || intake.routeHeld() || observation == (mcpFrontRouteObservation{}) {
		return nil
	}
	current := intake.decision.Load()
	if current != nil && *current == intake.nextDecision(observation) {
		return nil
	}
	return loop.PostCtx(ctx, api.LoopEvent{
		Kind: evReapScan,
		Body: map[string]any{reapScanRouteObservationBodyKey: observation},
	})
}

func (r *mcpFrontRouteIntake) holdsTask(task string) bool {
	return canonicalSupervisorTaskName(task) == api.BuiltinRouteTaskName && r.routeHeld()
}

func observeMCPFrontRouteIntake(ctx context.Context, path string) (mcpFrontRouteIntakeStatus, string, error) {
	raw, proof, err := api.ReadStateFileInodeAnchoredObserved(ctx, path, mcpFrontReconcileReportMaxBytes)
	observation := proof.Snapshot()
	if err != nil {
		if missingErr := proof.ValidateAbsence(ctx, path, api.StateFileReadLeafNotFound); missingErr == nil && observation.ParentIdentitySHA256 != nil {
			return mcpFrontRouteIntakeClear, *observation.ParentIdentitySHA256, nil
		}
		if missingErr := proof.ValidateAbsence(ctx, path, api.StateFileReadParentNotFound); missingErr == nil {
			return mcpFrontRouteIntakeParentMissing, "", err
		}
		return mcpFrontRouteIntakeUncertain, "", err
	}
	if observation.ContentSHA256 == nil || observation.ParentIdentitySHA256 == nil {
		return mcpFrontRouteIntakeUncertain, "", errors.New("canonical Route report read has no content or parent binding")
	}
	if err := proof.Validate(ctx, path, mcpFrontReconcileReportMaxBytes, raw, *observation.ContentSHA256); err != nil {
		return mcpFrontRouteIntakeUncertain, "", err
	}
	parent := *observation.ParentIdentitySHA256
	version, linked, unambiguous := readMCPFrontRouteIntakeEnvelope(raw)
	if unambiguous && version == 7 && linked {
		return mcpFrontRouteIntakeLinkedPending, parent, nil
	}
	report, err := decodeMCPFrontReconcileReport(raw, path)
	if err != nil {
		return mcpFrontRouteIntakeUncertain, parent, err
	}
	if err := validateMCPFrontReconcileReport(report, path); err != nil {
		return mcpFrontRouteIntakeUncertain, parent, err
	}
	if !unambiguous {
		return mcpFrontRouteIntakeUncertain, parent, errors.New("canonical Route report envelope is ambiguous")
	}
	return mcpFrontRouteIntakeClear, parent, nil
}

// Read only the envelope facts. The future marker can withhold Route with an
// invalid body. Only the ordinary journal owner can admit legacy reports.
func readMCPFrontRouteIntakeEnvelope(raw []byte) (int, bool, bool) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return 0, false, false
	}
	version := 0
	hasVersion, linked := false, false
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return 0, false, false
		}
		name, ok := key.(string)
		if !ok {
			return 0, false, false
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return 0, false, false
		}
		switch {
		case strings.EqualFold(name, "version"):
			if name != "version" || hasVersion || json.Unmarshal(value, &version) != nil {
				return 0, false, false
			}
			hasVersion = true
		case strings.EqualFold(name, "linked_route_activation"):
			if name != "linked_route_activation" || linked {
				return 0, false, false
			}
			linked = true
		}
	}
	token, err = decoder.Token()
	if err != nil || token != json.Delim('}') {
		return 0, false, false
	}
	_, err = decoder.Token()
	return version, linked, hasVersion && errors.Is(err, io.EOF)
}

func prepareSupervisorRouteIntent(stateDir string, intent *api.SupervisorIntentFile, events *api.SupervisorEventLog, holdRoute bool) (*api.SupervisorIntentFile, error) {
	if intent != nil {
		image, err := api.ConvergeGeneratedSupervisorImage(filepath.Join(stateDir, "supervisor-intent.json"))
		if err != nil {
			return nil, err
		}
		intent = image.Intent
	}
	if holdRoute {
		return keepAcceptedMCPFrontRoute(intent, nil, api.DaemonIntent{}), nil
	}
	return ensureBuiltinRouteDaemonAtStartup(stateDir, intent, events), nil
}

func keepAcceptedMCPFrontRoute(intent *api.SupervisorIntentFile, acceptedRoute *api.SupervisorDaemon, acceptedStop api.DaemonIntent) *api.SupervisorIntentFile {
	if intent == nil {
		return nil
	}
	snapshot := *intent
	snapshot.Daemons = make([]api.SupervisorDaemon, 0, len(intent.Daemons))
	for _, daemon := range intent.Daemons {
		if canonicalTaskNameForReconcile(daemon.TaskName) != api.BuiltinRouteTaskName {
			snapshot.Daemons = append(snapshot.Daemons, daemon)
		}
	}
	if acceptedRoute != nil {
		snapshot.Daemons = append(snapshot.Daemons, *acceptedRoute)
	}
	snapshot.Stops = keepAcceptedMCPFrontRouteStops(intent.StopsAsDaemonIntentFile(), acceptedStop).Tasks
	return &snapshot
}

func keepAcceptedMCPFrontRouteStops(stops *api.DaemonIntentFile, acceptedStop api.DaemonIntent) *api.DaemonIntentFile {
	if stops == nil {
		return nil
	}
	tasks := maps.Clone(stops.Tasks)
	for key := range tasks {
		if canonicalTaskNameForReconcile(key) == api.BuiltinRouteTaskName {
			delete(tasks, key)
		}
	}
	if acceptedStop.Desired != "" {
		if tasks == nil {
			tasks = make(map[string]api.DaemonIntent)
		}
		tasks[api.BuiltinRouteTaskName] = acceptedStop
	}
	return &api.DaemonIntentFile{Tasks: tasks}
}

func applyWatcherIntentSnapshot(ctrl *supervisorController, loop *api.EventLoop, intent *api.SupervisorIntentFile, rawStops *api.DaemonIntentFile, stopsReadFailed, intentReadFailed bool, previousStops *api.DaemonIntentFile, observation mcpFrontRouteObservation) (*api.DaemonIntentFile, bool) {
	stops := resolveWatcherDaemonIntent(intent, rawStops, stopsReadFailed, intentReadFailed, previousStops)
	delta := diffIntentSnapshots(previousStops, stops)
	routeDelta := false
	for _, task := range delta {
		if canonicalSupervisorTaskName(task) == api.BuiltinRouteTaskName {
			routeDelta = true
			break
		}
	}
	// Successful enqueue owns the Route delta even if processing is delayed.
	// A full queue leaves the file observation pending for the same watcher.
	if !ctrl.refreshSupervisorIntent(intent, stops, observation, routeDelta) {
		return previousStops, false
	}
	for _, task := range delta {
		if canonicalSupervisorTaskName(task) != api.BuiltinRouteTaskName {
			loop.Post(api.LoopEvent{Kind: api.EvIntentUpdate, TaskName: task})
		}
	}
	return stops, true
}
