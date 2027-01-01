//go:build windows

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/daemon"
	"mcp-local-hub/internal/process"
)

// The caller supplies an isolated migration fixture, including its state,
// workspace, and log directory. The same host owns start through settlement.
func exercisePreparedMigrationConsumer(ctx context.Context, installer *api.API, workspace, dir string) (retErr error) {
	if ctx == nil || installer == nil || workspace == "" || dir == "" {
		return errors.New("prepared migration consumer fixture is missing")
	}
	if err := prepareHeadlessSerenaProfile(dir); err != nil {
		return err
	}
	return exerciseObservedSerenaConsumer(ctx, installer, workspace, dir, "native-consumer.log")
}

func exerciseObservedSerenaConsumer(ctx context.Context, installer *api.API, workspace, dir, logName string) (retErr error) {
	task := api.SerenaTaskNameForWorkspace(workspace)
	launch, err := installer.ObservePreparedSerenaLaunch(ctx, task)
	if err != nil || launch == nil {
		return errors.Join(err, errors.New("original prepared launch is unavailable"))
	}
	descriptor, err := launch.Descriptor(ctx)
	if err != nil {
		return err
	}
	if descriptor.TaskName != task || descriptor.Workspace != workspace || descriptor.RuntimeSpec == nil || descriptor.RuntimeSpec.PreparedRuntime == nil {
		return errors.New("installed workspace Ready descriptor is missing")
	}
	ready := *descriptor.RuntimeSpec.PreparedRuntime
	if ready.Schema != api.PreparedSerenaBindingSchema || ready.GenerationID == "" {
		return errors.New("installed Ready generation is missing")
	}

	seconds := api.EffectiveStartupBindDeadlineSeconds(descriptor)
	if seconds <= 0 || int64(seconds) > int64(^uint64(0)>>1)/int64(time.Second) {
		return errors.New("prepared startup deadline is invalid")
	}
	start, cancelStart, err := api.PreparedSerenaStartContext(ctx, time.Duration(seconds)*time.Second)
	if err != nil {
		return err
	}
	defer cancelStart()
	cleanupEnd, err := daemon.PreparedHTTPHostStartupCleanupDeadline(start)
	if err != nil || cleanupEnd.IsZero() {
		return errors.Join(err, errors.New("prepared startup cleanup interval is missing"))
	}
	if end, ok := ctx.Deadline(); ok && cleanupEnd.After(end) {
		return errors.New("prepared startup cleanup interval exceeds the fixture deadline")
	}

	owner, err := installer.PreparedSerenaConsumerOwnerObserved(start, launch)
	if err != nil || owner == nil {
		return errors.Join(err, errors.New("original prepared consumer owner is unavailable"))
	}
	cfg, err := preparedSerenaHTTPHostConfig(start, launch, descriptor, filepath.Join(dir, logName))
	if err != nil {
		return err
	}
	host, adapter, err := newPreparedConsumerHTTPHost(start, owner, descriptor, cfg, launch)
	if err != nil || host == nil {
		return errors.Join(err, errors.New("original prepared host is unavailable"))
	}

	// Qualify the native endpoint directly. Use the same non-serving
	// wrapper scope as the CLI before Serve: StopObserved owns native
	// closure, then the original adapter persists the terminal binding.
	scope := &preparedWrapperServerScope{adapter: adapter}
	adapter.wrapper = scope
	var confirmed api.PreparedConsumerBindingV1
	var binding daemon.MCPHTTPQualificationBinding
	var relay *daemon.HTTPToStdioRelay
	var protocol *daemon.MCPHTTPQualificationObservation
	defer func() {
		parent, cancelParent := context.WithDeadline(context.WithoutCancel(ctx), cleanupEnd)
		defer cancelParent()
		cleanup, cancelCleanup, err := host.PreparedStopContext(parent)
		if err != nil {
			// Still attempt cleanup within the prearmed absolute bound.
			retErr = errors.Join(retErr, err)
			cleanup = parent
		} else {
			defer cancelCleanup()
		}

		// Qualification can refuse the endpoint before creating a relay
		// owner. Only an entered exchange has an observed session to close.
		if protocol != nil {
			closed, closeErr := relay.CloseSessionObserved(cleanup)
			retErr = errors.Join(retErr, closeErr)
			if closed == nil {
				retErr = errors.Join(retErr, errors.New("original MCP session close was not observed"))
			} else {
				retErr = errors.Join(retErr, protocol.ReceiveClose(cleanup, closed))
			}
		}
		if retErr == nil {
			retErr = host.ReceiveQualificationProtocol(cleanup, protocol, binding)
		}

		scope.deadline, _ = cleanup.Deadline()
		terminal, stopErr := host.StopObserved(cleanup)
		retErr = errors.Join(retErr, stopErr)
		// Capture closure inside the host stop limit. The separate state
		// update must finish before the already armed operation deadline.
		retErr = errors.Join(retErr, scope.commitTerminal(cleanup, parent))
		if retErr != nil {
			return
		}
		if !adapter.finishAttempted || adapter.finishError != nil {
			retErr = errors.Join(adapter.finishError, errors.New("original consumer registration did not finish"))
			return
		}
		finalBinding, err := adapter.ticket.Binding()
		if err != nil {
			retErr = err
			return
		}
		expected := confirmed
		expected.StartDisposition = "terminal"
		// Verify the persisted receipt against the original binding and native
		// settlement, without using the terminal ticket as its own oracle.
		if terminal.NativeSettlement == nil || !terminal.NativeSettlement.Complete() {
			retErr = errors.New("original native settlement missing")
			return
		}
		raw, err := json.Marshal(struct {
			Binding api.PreparedConsumerBindingV1
			Native  any
		}{confirmed, terminal.NativeSettlement.Snapshot()})
		if err != nil {
			retErr = err
			return
		}
		digest := preparedQualificationSHA(raw)
		expected.ClosureReceiptSHA256 = &digest
		if finalBinding.ClosureReceiptSHA256 == nil || !reflect.DeepEqual(expected, finalBinding) {
			retErr = errors.New("terminal registration does not match the confirmed Ready consumer")
			return
		}

		intent, err := api.ReadSupervisorIntent(filepath.Join(dir, "supervisor-intent.json"))
		if err != nil || intent == nil || intent.SerenaPreparedConsumers == nil {
			retErr = errors.Join(err, errors.New("persisted terminal binding missing"))
			return
		}
		matched := 0
		for _, row := range intent.SerenaPreparedConsumers.Bindings {
			if row.OperationID == confirmed.OperationID && row.TaskName == task {
				if !reflect.DeepEqual(row, expected) {
					retErr = errors.New("persisted terminal binding differs from original settlement")
					return
				}
				matched++
			}
		}
		if matched != 1 {
			retErr = errors.New("expected exactly one persisted terminal binding")
			return
		}
		ioObservation := terminal.OriginalIOObservation()
		if terminal.NoNativeAcquisition || ioObservation == nil {
			retErr = errors.New("original child or IO settlement is missing")
			return
		}
		retErr = errors.Join(finalBinding.Validate(), adapter.ValidateOriginalIO(parent, finalBinding), protocol.Validate(parent, binding))
		if retErr != nil {
			return
		}

		native := terminal.NativeSettlement.Snapshot()
		root := native.RootIdentity
		if !root.Known || root.PID <= 0 || uint64(root.PID) > uint64(^uint32(0)) ||
			uint32(root.PID) != confirmed.NativeBinding.PID || root.NativeBirthFILETIME == 0 ||
			root.NativeBirthFILETIME != confirmed.NativeBinding.NativeBirthFILETIME ||
			native.NoChildKnown || !native.RootWaitKnown || !native.HandlesClosed ||
			native.FinalActive != 0 || native.Error != nil || !native.MembersExited ||
			!native.AccountingKnown || native.TerminalAction != "request-succeeded" {
			retErr = errors.New("original child identity or owned stop is incomplete")
			return
		}
		identity, err := json.Marshal(root)
		if err != nil || preparedQualificationSHA(identity) != binding.HostStartSHA256 {
			retErr = errors.Join(err, errors.New("original terminal identity differs from the qualified start"))
			return
		}

		io := terminal.IOSettlement
		for _, slot := range [...]process.ContainedStreamSlot{io.Stdin, io.StdoutRead, io.StdoutWrite, io.StderrRead, io.StderrWrite} {
			if !slot.Acquired || !slot.CloseAttempted || !slot.Closed || slot.CloseError != nil {
				retErr = errors.New("original pipe close is incomplete")
				return
			}
		}
		for _, stream := range [...]process.ContainedIOStream{io.Stdout, io.Stderr} {
			if !stream.WorkerStarted || !stream.WorkerComplete || !stream.EOF ||
				stream.Error != nil || stream.LimitExceeded || stream.Bytes < 0 || stream.Limit < 0 {
				retErr = errors.New("original IO worker did not settle")
				return
			}
		}
		order, err := terminal.QualificationEventOrder(host)
		if err != nil || order.ProtocolReceived == 0 || order.OwnedActionStarted <= order.ProtocolReceived ||
			order.OwnedActionCompleted <= order.OwnedActionStarted || order.ResourcesClosed <= order.OwnedActionCompleted ||
			!validLowerHexSHA256(order.OwnedActionReceiptSHA256) ||
			!validLowerHexSHA256(ioObservation.ReceiptSHA256()) ||
			!validLowerHexSHA256(protocol.ReceiptSHA256()) {
			retErr = errors.Join(err, errors.New("original MCP, owned-stop, or resource-close evidence is incomplete"))
		}
	}()

	if adapter == nil || adapter.ticket == nil || adapter.host != host {
		return errors.New("original host registration is missing")
	}
	started, err := host.StartObserved(start)
	if err != nil {
		return err
	}
	if err = started.ValidateOriginalHost(start, host); err != nil || !started.OriginalCreated() ||
		!started.Ready || !started.OriginalLive || started.Error != nil || started.OriginalStart == nil ||
		adapter.OriginalStartObservation() != started.OriginalStart {
		return errors.Join(err, started.Error, errors.New("original workspace host start is unconfirmed"))
	}
	confirmed, err = adapter.ticket.Binding()
	if err != nil || confirmed.ConsumerKind != "workspace" || confirmed.Disposition != "current" ||
		confirmed.StartDisposition != "confirmed" || confirmed.NativeBinding == nil ||
		confirmed.ClosureReceiptSHA256 != nil || confirmed.GenerationID != ready.GenerationID ||
		confirmed.PackageRequestIdentitySHA256 != ready.RequestIdentitySHA256 ||
		confirmed.ReadyRecordSHA256 != ready.RecordSHA256 || confirmed.SourceSHA256 != ready.SourceSHA256 ||
		confirmed.EntrypointSHA256 != ready.EntrypointSHA256 {
		return errors.Join(err, errors.New("bound workspace registration does not confirm the installed Ready generation"))
	}
	if err = errors.Join(confirmed.Validate(), adapter.ValidateOriginalBinding(start, confirmed),
		started.OriginalStart.Validate(start, confirmed.NativeBinding.PID, confirmed.NativeBinding.NativeBirthFILETIME)); err != nil {
		return err
	}
	identity, err := json.Marshal(started.OriginalStart.Identity())
	if err != nil {
		return err
	}
	startSHA := preparedQualificationSHA(identity)
	if startSHA != confirmed.NativeBinding.NativeIdentitySHA256 {
		return errors.New("bound registration does not identify the original host start")
	}

	endpoint, err := started.ExpectedEndpoint(start)
	if err != nil || endpoint == "" {
		return errors.Join(err, errors.New("expected MCP endpoint is missing"))
	}
	endpointSource, err := started.OriginalEndpoint(start)
	if err != nil || endpointSource == nil {
		return errors.Join(err, errors.New("original MCP listener evidence is missing"))
	}
	qualificationID, err := api.NewSerenaConsumerOperationID(start)
	if err != nil || qualificationID == "" {
		return errors.Join(err, errors.New("MCP qualification operation is missing"))
	}
	binding = daemon.MCPHTTPQualificationBinding{
		OperationID:           confirmed.OperationID,
		QualificationID:       qualificationID,
		RequestIdentitySHA256: confirmed.PackageRequestIdentitySHA256,
		GenerationID:          confirmed.GenerationID,
		SourceSHA256:          confirmed.SourceSHA256,
		HostStartSHA256:       startSHA,
		EndpointSHA256:        preparedQualificationSHA([]byte(endpoint)),
		EndpointSource:        endpointSource,
	}
	relay = &daemon.HTTPToStdioRelay{URL: endpoint}
	protocol, err = relay.QualifyMCPObserved(start, binding)
	if err != nil || protocol == nil {
		return errors.Join(err, errors.New("original MCP qualification was not observed"))
	}
	return nil
}

func prepareHeadlessSerenaProfile(dir string) error {
	// The real workspace server reads its own user profile, unlike the
	// unpublished package probe. Never open a dashboard or a viewer process
	// in the interactive desktop during this headless qualification.
	home, err := os.UserHomeDir()
	if err != nil || home != filepath.Join(dir, "home") {
		return errors.Join(err, errors.New("isolated workspace consumer home required"))
	}
	profile := filepath.Join(home, ".serena")
	if err = os.Mkdir(profile, 0700); err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(profile, "serena_config.yml"), []byte("projects: []\nweb_dashboard: false\ngui_log_window: false\n"), 0600); err != nil {
		return err
	}
	return nil
}
