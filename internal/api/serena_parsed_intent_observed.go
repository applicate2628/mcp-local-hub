package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"reflect"
	"strconv"
	"strings"
	"time"
)

func (opts InstallParsedManifestOpts) planClientSelection() InstallOpts {
	return InstallOpts{
		ClientsInclude:         opts.ClientsInclude,
		IncludeAllClients:      opts.IncludeAllClients,
		SkipClientConfigWrites: opts.SerenaMaintenanceAppend,
	}
}

// ErrSerenaMaintenancePublicationPending reports that the original intent
// writer entered publication without a qualified postimage.
var ErrSerenaMaintenancePublicationPending = errors.New("Serena maintenance publication outcome pending")

func serenaMaintenanceTaskKey(task string) string {
	return strings.ToLower(canonicalIntentTaskKey(task))
}

func projectSerenaMaintenanceAppend(prior *SupervisorIntentFile, selection []SupervisorDaemon) (*SupervisorIntentFile, []int, error) {
	if prior == nil || len(selection) == 0 {
		return nil, nil, errors.New("SERENA_MAINTENANCE_APPEND_SCOPE_MISSING")
	}
	tasks := make(map[string]SupervisorDaemon, len(prior.Daemons))
	workspaces := make(map[string]string, len(prior.Daemons))
	for _, row := range prior.Daemons {
		key := serenaMaintenanceTaskKey(row.TaskName)
		if _, duplicate := tasks[key]; key == "" || duplicate {
			return nil, nil, fmt.Errorf("serena maintenance has a conflicting task identity %q", row.TaskName)
		}
		tasks[key] = row
		if IsSerenaServer(row.Server) {
			if row.Workspace == "" {
				return nil, nil, fmt.Errorf("serena maintenance cannot displace legacy descriptor %q", row.TaskName)
			}
			workspace := WorkspaceKey(row.Workspace)
			if _, duplicate := workspaces[workspace]; duplicate {
				return nil, nil, fmt.Errorf("serena maintenance has conflicting descriptors for %q", row.Workspace)
			}
			workspaces[workspace] = key
		}
	}

	var additions []SupervisorDaemon
	seen := make(map[string]bool, len(selection))
	for _, row := range selection {
		key := serenaMaintenanceTaskKey(row.TaskName)
		spec := row.RuntimeSpec
		if !IsSerenaServer(row.Server) || row.Workspace == "" || row.TaskName != SerenaTaskNameForWorkspace(row.Workspace) ||
			spec == nil || spec.PreparedRuntime == nil || spec.ExternalPort != row.Port || seen[key] {
			return nil, nil, errors.New("SERENA_MAINTENANCE_WORKSPACE_DESCRIPTOR_REQUIRED")
		}
		seen[key] = true
		if existing, exists := tasks[key]; exists {
			if !reflect.DeepEqual(existing, row) {
				return nil, nil, fmt.Errorf("serena maintenance descriptor drift for %q", row.TaskName)
			}
			continue
		}
		if existing, exists := workspaces[WorkspaceKey(row.Workspace)]; exists {
			return nil, nil, fmt.Errorf("serena maintenance workspace %q is already claimed by %q", row.Workspace, existing)
		}
		additions = append(additions, row)
	}
	if len(additions) == 0 {
		return nil, nil, nil
	}

	claimed, err := captureSupervisorIntentPorts(priorForSerenaMaintenancePorts(prior), resolveManifestDaemonPort, false)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve prior supervisor port claims: %w", err)
	}
	used := make(map[int]bool, len(claimed)+2*len(additions))
	for _, row := range claimed {
		used[row.Port] = true
	}
	for _, row := range prior.Daemons {
		if row.RuntimeSpec != nil {
			used[row.RuntimeSpec.UpstreamPort] = true
		}
	}
	ports := make([]int, 0, 2*len(additions))
	for _, row := range additions {
		for _, port := range []int{row.RuntimeSpec.ExternalPort, row.RuntimeSpec.UpstreamPort} {
			if port <= 0 || port > 65535 || used[port] {
				return nil, nil, fmt.Errorf("serena maintenance port %d is invalid or already claimed", port)
			}
			used[port] = true
			ports = append(ports, port)
		}
	}
	desired := cloneSupervisorIntentFile(prior)
	desired.Daemons = append(desired.Daemons, additions...)
	desired.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if err := normalizePreparedSupervisorIntentMerge(prior, desired); err != nil {
		return nil, nil, err
	}
	return desired, ports, nil
}

func priorForSerenaMaintenancePorts(prior *SupervisorIntentFile) *SupervisorIntentFile {
	if prior.Daemons != nil {
		return prior
	}
	empty := *prior
	empty.Daemons = []SupervisorDaemon{}
	return &empty
}

// ReserveSerenaMaintenancePorts retains the selected loopback ports until
// the caller finishes publication. Always call release, including on partial error.
func ReserveSerenaMaintenancePorts(ctx context.Context, ports []int) (func() error, error) {
	listeners := make([]net.Listener, 0, len(ports))
	release := func() error {
		var err error
		for _, listener := range listeners {
			err = errors.Join(err, listener.Close())
		}
		return err
	}
	reserved := make(map[int]bool, len(ports))
	for _, port := range ports {
		if reserved[port] {
			continue
		}
		reserved[port] = true
		if port <= 0 || port > 65535 {
			return release, fmt.Errorf("serena maintenance cannot reserve invalid port %d", port)
		}
		listener, err := NewListenerWithSOExclusiveContext(ctx, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err != nil {
			return release, fmt.Errorf("serena maintenance requires released port %d: %w", port, err)
		}
		listeners = append(listeners, listener)
	}
	return release, nil
}

type heldSerenaIntentMutation struct {
	observation *SupervisorFileMutationObservation
	input       SupervisorFileMutationPrecondition
	afterSHA    string
}

func (s *PreparedSerenaConsumerInvocation) readParsedIntentObserved(ctx context.Context, lease *StateFileObservedLease) (*SupervisorIntentFile, bool, string, error) {
	return s.readParsedIntentForScopeObserved(ctx, lease, false)
}

func (s *PreparedSerenaConsumerInvocation) readParsedIntentForScopeObserved(ctx context.Context, lease *StateFileObservedLease, maintenanceAppend bool) (*SupervisorIntentFile, bool, string, error) {
	if s == nil || lease == nil || s.borrowedIntent != lease || s.intentNamespace == nil {
		return nil, false, "", errors.New("SERENA_PARSED_INTENT_OWNER_MISSING")
	}
	if err := lease.ValidateHeld(ctx, s.io.IntentPath); err != nil {
		return nil, false, "", err
	}
	if err := s.intentNamespace.ValidateOperation(ctx, s.request.OperationID, s.requestSHA); err != nil {
		return nil, false, "", err
	}
	raw, present, reader, err := readSerenaParsedIntentPreimageObserved(ctx, s.io.IntentPath)
	s.readers = append(s.readers, reader)
	if err != nil {
		return nil, false, "", err
	}
	if !present {
		return &SupervisorIntentFile{Version: 1}, false, "", nil
	}
	prior, err := decodeSerenaParsedIntentPrior(s.io.IntentPath, raw, maintenanceAppend)
	return prior, true, preparedSerenaHash(raw), err
}

func readSerenaParsedIntentPreimageObserved(ctx context.Context, path string) ([]byte, bool, *StateFileReadObservation, error) {
	cap := stateFileReadCapBytes(path)
	raw, reader, readErr := ReadStateFileInodeAnchoredObserved(ctx, path, cap)
	if reader == nil {
		return nil, false, nil, errors.Join(readErr, errors.New("SERENA_PARSED_INTENT_READER_MISSING"))
	}
	if readErr != nil {
		absenceErr := reader.ValidateAbsence(ctx, path, StateFileReadLeafNotFound)
		if absenceErr != nil {
			return nil, false, reader, errors.Join(readErr, absenceErr)
		}
		return nil, false, reader, nil
	}
	if err := reader.Validate(ctx, path, cap, raw, preparedSerenaHash(raw)); err != nil {
		return nil, false, reader, err
	}
	return raw, true, reader, nil
}

func decodeSerenaParsedIntentPrior(path string, raw []byte, maintenanceAppend bool) (*SupervisorIntentFile, error) {
	prior, _, err := decodeSupervisorIntentFile(path, raw)
	if err == nil && maintenanceAppend {
		err = validateSerenaMaintenancePrior(raw, prior)
	}
	return prior, err
}

func validateSerenaMaintenancePrior(raw []byte, decoded *SupervisorIntentFile) error {
	// The ordinary intent reader normalizes stop maps and removes obsolete
	// one-shot rows. Maintenance cannot publish those changes or erase an
	// unrecognized field while appending a workspace.
	var original SupervisorIntentFile
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&original); err != nil {
		return fmt.Errorf("serena maintenance cannot preserve the original supervisor intent: %w", err)
	}
	if !reflect.DeepEqual(&original, decoded) {
		return errors.New("SERENA_MAINTENANCE_PRIOR_WOULD_BE_NORMALIZED")
	}
	return nil
}

func (s *PreparedSerenaConsumerInvocation) replaceParsedIntentObserved(ctx context.Context, lease *StateFileObservedLease, beforeSHA string, desired *SupervisorIntentFile) (*SupervisorFileMutationObservation, string, error) {
	return s.publishParsedIntentObserved(ctx, lease, true, beforeSHA, desired)
}

func (s *PreparedSerenaConsumerInvocation) parsedIntentPrecondition(beforeDefined bool, beforeSHA string) SupervisorFileMutationPrecondition {
	input := SupervisorFileMutationPrecondition{NamespaceSource: s.intentNamespace, Apply: true, SourceOperationID: s.request.OperationID, RequestSHA256: s.requestSHA, NamespaceSHA256: s.intentNamespace.NamespaceSHA256(), BeforeDefined: beforeDefined}
	if beforeDefined {
		input.BeforeSHA256 = &beforeSHA
	}
	return input
}

func (s *PreparedSerenaConsumerInvocation) preflightParsedIntentObserved(ctx context.Context, lease *StateFileObservedLease, beforeDefined bool, beforeSHA string, desired *SupervisorIntentFile) error {
	if s == nil || lease == nil || lease != s.borrowedIntent {
		return errors.New("SERENA_PARSED_PREFLIGHT_OWNER_MISSING")
	}
	return preflightPreparedSupervisorIntentLockHeld(ctx, s.io.IntentPath, s.parsedIntentPrecondition(beforeDefined, beforeSHA), lease, desired)
}

func (s *PreparedSerenaConsumerInvocation) publishParsedIntentObserved(ctx context.Context, lease *StateFileObservedLease, beforeDefined bool, beforeSHA string, desired *SupervisorIntentFile) (*SupervisorFileMutationObservation, string, error) {
	if s == nil || lease == nil || lease != s.borrowedIntent || desired == nil || (beforeDefined && !preparedSerenaDigest(beforeSHA)) || (!beforeDefined && beforeSHA != "") {
		return nil, "", errors.New("SERENA_PARSED_REPLACEMENT_INPUT_MISSING")
	}
	input := s.parsedIntentPrecondition(beforeDefined, beforeSHA)
	observation, err := MutateSupervisorIntentLockHeldObserved(ctx, s.io.IntentPath, input, lease, func(current *SupervisorIntentFile) (bool, error) {
		replacement, err := cloneSupervisorIntentReplacement(current, desired)
		if err != nil {
			return false, err
		}
		if reflect.DeepEqual(current, replacement) {
			return false, nil
		}
		*current = *replacement
		return true, nil
	})
	after := ""
	if observation != nil {
		snapshot := observation.Snapshot()
		if snapshot.IntendedAfterSHA256 != nil {
			after = *snapshot.IntendedAfterSHA256
		}
		s.heldMutations = append(s.heldMutations, heldSerenaIntentMutation{observation, input, after})
	}
	if err != nil {
		return observation, after, err
	}
	if observation == nil {
		return nil, "", errors.New("SERENA_PARSED_REPLACEMENT_OBSERVATION_MISSING")
	}
	return observation, after, observation.ValidateHeldProgress(ctx, input, after, lease)
}

func (s *PreparedSerenaConsumerInvocation) restoreParsedIntentAbsenceObserved(ctx context.Context, lease *StateFileObservedLease, commit *SupervisorFileMutationObservation, commitSHA string) error {
	if s == nil || lease == nil || lease != s.borrowedIntent {
		return errors.New("SERENA_PARSED_RESTORATION_OWNER_MISSING")
	}
	input := s.parsedIntentPrecondition(true, commitSHA)
	observation, err := RestoreSupervisorIntentAbsenceLockHeldObserved(ctx, s.io.IntentPath, input, lease, commit)
	if observation != nil {
		s.heldRestorations = append(s.heldRestorations, observation)
	}
	if err != nil {
		return err
	}
	return observation.ValidateHeldProgress(ctx, input, lease, commit)
}
