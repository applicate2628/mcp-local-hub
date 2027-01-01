package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"mcp-local-hub/internal/api"
)

const ordinaryLSPRuntimeCreatorEnv = "MCPHUB_LSP_RUNTIME_CREATOR"

// The original creator retains this binding. A launch selector never carries
// the registration or creator closure to the child.
type ordinaryLSPRuntimeLaunch struct {
	RegistryPath string
	Registration api.LSPRuntimeRegistration
	Workspace    string
	Selector     string
}

var errOrdinaryLSPRuntimeLaunch = errors.New("ordinary workspace proxy creator binding does not match its registration")

func takeOrdinaryLSPRuntimeLaunch() (*api.ProjectProxyLaunchV1, error) {
	var raw string
	var found, duplicate bool
	for _, entry := range os.Environ() {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || !strings.EqualFold(key, ordinaryLSPRuntimeCreatorEnv) {
			continue
		}
		if err := os.Unsetenv(key); err != nil {
			return nil, fmt.Errorf("remove workspace proxy creator binding from the environment: %w", err)
		}
		duplicate, found, raw = found, true, value
	}
	if !found || runtime.GOOS != "windows" {
		return nil, nil
	}
	if duplicate {
		return nil, errOrdinaryLSPRuntimeLaunch
	}
	launch, err := api.DecodeProjectProxyLaunch(raw)
	if err != nil {
		return nil, errors.Join(errOrdinaryLSPRuntimeLaunch, err)
	}
	return &launch, nil
}

func (l *ordinaryLSPRuntimeLaunch) matches(registryPath, canonical string, row api.WorkspaceEntry) error {
	if !samePath(l.RegistryPath, registryPath) || !l.Registration.Matches(row) ||
		l.Selector != row.ProjectSelector || !samePath(canonical, l.Workspace) || !samePath(canonical, row.WorkspacePath) ||
		canonicalSupervisorTaskName(row.TaskName) != api.LSPIntentTaskNameForWorkspaceLanguage(row.WorkspaceKey, row.Language) {
		return errOrdinaryLSPRuntimeLaunch
	}
	selector, err := api.ProjectBindingSelector(canonical)
	if err != nil || selector != l.Selector {
		return errors.Join(errOrdinaryLSPRuntimeLaunch, err)
	}
	return nil
}

func (l *ordinaryLSPRuntimeLaunch) writer(pid int, startedAt time.Time) api.LSPRuntimeWriter {
	return api.NewOwnedLSPRuntimeWriter(l.RegistryPath, l.Registration, api.LSPRuntimeProxyOwner{
		PID: pid, StartedAt: startedAt.UTC().Format(time.RFC3339Nano), Selector: l.Selector,
	})
}

// Called only in the ordinary retained Windows Job start branch, before the
// native child can receive the environment.
func (r *daemonCreatorRecords) prepareOrdinaryLSPRuntimeLaunch(operation *daemonCreatorOperation, d api.SupervisorDaemon, cmd *exec.Cmd) error {
	if runtime.GOOS != "windows" || r == nil || r.routeAggregate == nil || operation == nil || cmd == nil ||
		!samePath(d.Command, r.routeAggregate.launch.Peer.ImagePath) ||
		!isLSPWorkspaceProxyDescriptor(d) || d.LSPRegistrationID == "" || !filepath.IsAbs(d.Workspace) {
		return nil
	}
	language := lspWorkspaceProxyArgValue(d, "--language")
	port, err := strconv.Atoi(lspWorkspaceProxyArgValue(d, "--port"))
	if err != nil || port < 1 || port > 65535 || d.Port != port || language == "" ||
		!samePath(lspWorkspaceProxyArgValue(d, "--workspace"), d.Workspace) ||
		!samePath(cmd.Path, d.Command) || !samePath(cmd.Dir, d.Workspace) ||
		len(cmd.Args) == 0 || !slices.Equal(cmd.Args[1:], d.Args) {
		return nil
	}
	registryPath, err := api.DefaultRegistryPath()
	if err != nil {
		return fmt.Errorf("resolve ordinary workspace proxy registry: %w", err)
	}
	if !filepath.IsAbs(registryPath) {
		return errOrdinaryLSPRuntimeLaunch
	}
	registryPath = filepath.Clean(registryPath)
	reg := api.NewRegistry(registryPath)
	if err := reg.Load(); err != nil {
		return fmt.Errorf("read ordinary workspace proxy registration: %w", err)
	}
	canonical, err := api.CanonicalWorkspacePath(d.Workspace)
	if err != nil {
		return fmt.Errorf("resolve ordinary workspace proxy root: %w", err)
	}
	key := api.WorkspaceKey(canonical)
	row, ok := reg.Get(key, language)
	if !ok || row.ProjectSelector == "" {
		return nil
	}
	launch := &ordinaryLSPRuntimeLaunch{
		RegistryPath: registryPath,
		Registration: api.LSPRuntimeRegistration{WorkspaceKey: key, Language: language, RegistrationID: d.LSPRegistrationID, Port: port},
		Workspace:    canonical,
		Selector:     row.ProjectSelector,
	}
	if canonicalSupervisorTaskName(d.TaskName) != api.LSPIntentTaskNameForWorkspaceLanguage(key, language) ||
		(d.ProjectDemandSelector != "" && d.ProjectDemandSelector != row.ProjectSelector) ||
		launch.matches(registryPath, canonical, row) != nil {
		return nil
	}
	raw, err := api.EncodeProjectProxyLaunch(api.ProjectProxyLaunchV1{
		Supervisor: r.routeAggregate.launch, TaskName: operation.task, CreatorID: operation.id,
	})
	if err != nil {
		return err
	}
	r.mu.Lock()
	if !r.ownsOperationLocked(operation) || operation.task != d.TaskName || !operation.starting ||
		!operation.preparedEntered || operation.owner != nil || operation.projectLaunch != nil || operation.ordinaryLSPRuntime != nil {
		r.mu.Unlock()
		return errOrdinaryLSPRuntimeLaunch
	}
	operation.ordinaryLSPRuntime = launch
	operation.routeAggregateStarted = make(chan struct{})
	r.mu.Unlock()
	cmd.Env = append(cmd.Environ(), ordinaryLSPRuntimeCreatorEnv+"="+raw)
	return nil
}

func (r *daemonCreatorRecords) authorizeOrdinaryLSPProxy(ctx context.Context, tracker *DaemonRuntimeTracker, peer api.SupervisorProcessIdentityV1, task string, creatorID uint64) (api.OrdinaryLSPProxyProofV1, error) {
	var proof api.OrdinaryLSPProxyProofV1
	r.mu.Lock()
	// begin assigns IDs in the same append-only roster as the immutable slots.
	if creatorID == 0 || creatorID > uint64(len(r.operations)) {
		r.mu.Unlock()
		return proof, errProjectProxyPeer
	}
	operation := r.operations[creatorID-1]
	if !r.ownsOperationLocked(operation) || operation.id != creatorID || operation.task != task ||
		operation.ordinaryLSPRuntime == nil || operation.ordinaryLSPProofClaimed ||
		operation.owner == nil || operation.routeAggregateStarted == nil {
		r.mu.Unlock()
		return proof, errProjectProxyPeer
	}
	creator, started := operation.owner, operation.routeAggregateStarted
	r.mu.Unlock()

	supervisor := r.routeAggregate.launch
	if _, err := observeOriginalAggregatePeer(ctx, creator, peer, supervisor.Peer); err != nil {
		return proof, errors.Join(errProjectProxyPeer, err)
	}
	if err := waitForAggregateCreatorStart(ctx, started); err != nil {
		return proof, err
	}
	original, err := observeOriginalAggregatePeer(ctx, creator, peer, supervisor.Peer)
	if err != nil {
		return proof, errors.Join(errProjectProxyPeer, err)
	}
	birth, err := time.Parse(time.RFC3339Nano, original.StartedAt)
	if err != nil {
		return proof, errors.Join(errProjectProxyPeer, err)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	entry, present := tracker.Get(task)
	if !present || !r.ownsOperationLocked(operation) || operation.owner != creator ||
		operation.starting || operation.startupErr != nil || operation.ordinaryLSPProofClaimed ||
		operation.root.Known || operation.rootErr != nil || operation.terminalAttempt != nil ||
		operation.terminal != nil || operation.terminalErr != nil || operation.otherTerminationSelected ||
		operation.forceStopTarget != nil || operation.removalTarget != nil || operation.generation <= 0 ||
		operation.pid != original.PID || !operation.startedAt.Equal(birth) ||
		entry.CurrentPID != original.PID || entry.PIDGeneration != operation.generation || !entry.StartedAt.Equal(birth) {
		return proof, errProjectProxyPeer
	}
	if err := ctx.Err(); err != nil {
		return proof, err
	}
	launch := operation.ordinaryLSPRuntime
	operation.ordinaryLSPProofClaimed = true
	return api.OrdinaryLSPProxyProofV1{
		RegistryPath:   launch.RegistryPath,
		Owner:          supervisor.Owner,
		CreatorID:      operation.id,
		TaskName:       operation.task,
		Workspace:      launch.Workspace,
		WorkspaceKey:   launch.Registration.WorkspaceKey,
		Language:       launch.Registration.Language,
		Selector:       launch.Selector,
		RegistrationID: launch.Registration.RegistrationID,
		Port:           launch.Registration.Port,
		ProxyPID:       original.PID,
		ProxyStartedAt: original.StartedAt,
	}, nil
}

// Retire only through the original creator's positive resource closure.
func (r *daemonCreatorRecords) settleOrdinaryLSPRuntime(operation *daemonCreatorOperation) error {
	r.mu.Lock()
	launch := operation.ordinaryLSPRuntime
	if launch == nil {
		r.mu.Unlock()
		return nil
	}
	if !r.ownsOperationLocked(operation) || operation.owner == nil || operation.terminalErr != nil ||
		operation.terminal == nil || operation.terminal.Closure() == nil {
		r.mu.Unlock()
		return errOrdinaryLSPRuntimeLaunch
	}
	proof := operation.terminal.Closure()
	pid, startedAt := operation.pid, operation.startedAt
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), api.DefaultReconcileTimeout)
	defer cancel()
	return launch.writer(pid, startedAt).SettleOrdinaryCreator(ctx, proof)
}
