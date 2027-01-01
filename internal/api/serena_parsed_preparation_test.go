package api

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPrepareSerenaParsedInstallRefusesAlreadyAcquiredScope(t *testing.T) {
	root := daemonIntentTestHelper(t)
	lock, err := AcquireSupervisorLockQuiet(filepath.Join(root, "supervisor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lock.Release)
	for name, change := range map[string]func(*InstallParsedManifestOpts){
		"quiet lock": func(opts *InstallParsedManifestOpts) { opts.SupervisorLockBypass = lock.AllowSpecBearingWriteBypass() },
		"binding":    func(opts *InstallParsedManifestOpts) { opts.SerenaPreparedBinding = &PreparedSerenaRuntimeBinding{} },
		"invocation": func(opts *InstallParsedManifestOpts) {
			opts.SerenaPreparedInvocation = &PreparedSerenaConsumerInvocation{}
		},
		"dry run": func(opts *InstallParsedManifestOpts) { opts.DryRun = true },
	} {
		t.Run(name, func(t *testing.T) {
			opts := InstallParsedManifestOpts{ManifestHash: testExactManifestHash, Workspaces: []WorkspaceEntry{{WorkspacePath: root, Port: 9401}}}
			change(&opts)
			prepared, err := NewAPI().PrepareSerenaParsedInstall(context.Background(), serenaTemplateManifest(), opts)
			if prepared != nil || err == nil || !strings.Contains(err.Error(), "SERENA_PARSED_PREPARATION_REQUIRES_UNLOCKED_CALLER") {
				t.Fatalf("preacquired scope reached preparation: prepared=%v err=%v", prepared, err)
			}
		})
	}
}

func TestPreparedSerenaParsedInstallRejectsUnissuedOwner(t *testing.T) {
	prepared := &PreparedSerenaParsedInstall{
		api: NewAPI(), owner: &PreparedSerenaRuntimeOwner{}, manifest: serenaTemplateManifest(),
		request: PreparedSerenaRequest{WorkDeadline: time.Now().Add(time.Minute)},
	}
	runErr, cleanupErr := prepared.WithConsumerInvocation(context.Background(), []WorkspaceEntry{{WorkspacePath: t.TempDir(), Port: 9401}}, InstallParsedManifestBypass{}, func(context.Context, *PreparedSerenaConsumerInvocation) error {
		t.Fatal("data-only owner reached the consumer callback")
		return nil
	})
	if runErr == nil || cleanupErr != nil || !strings.Contains(runErr.Error(), "SERENA_PARSED_PREPARATION_OWNER_DRIFT") {
		t.Fatalf("unissued owner was accepted: run=%v cleanup=%v", runErr, cleanupErr)
	}
}

func TestSerenaMaintenanceAppendPreservesIntentAndRefusesConflicts(t *testing.T) {
	digest := strings.Repeat("a", 64)
	binding := &PreparedSerenaRuntimeBinding{
		Schema: PreparedSerenaBindingSchema, GenerationID: "fixture-generation",
		RequestIdentitySHA256: digest, RecordSHA256: digest, SourceSHA256: digest,
		InterpreterSHA256: digest, EntrypointSHA256: digest, ResolutionSHA256: digest,
	}
	first, second := t.TempDir(), t.TempDir()
	selection := []SupervisorDaemon{
		{TaskName: SerenaTaskNameForWorkspace(first), Server: SerenaServerName, Command: "mcphub", Workspace: first, Port: 9150, RuntimeSpec: &DaemonRuntimeSpec{
			SpecVersion: SerenaPreparedRuntimeSpecVersion, PreparedRuntime: binding, ExternalPort: 9150, UpstreamPort: 19150,
		}},
		{TaskName: SerenaTaskNameForWorkspace(second), Server: SerenaServerName, Command: "mcphub", Workspace: second, Port: 9151, RuntimeSpec: &DaemonRuntimeSpec{
			SpecVersion: SerenaPreparedRuntimeSpecVersion, PreparedRuntime: binding, ExternalPort: 9151, UpstreamPort: 19151,
		}},
	}
	sibling := SupervisorDaemon{TaskName: "mcp-local-hub-sample-main", Server: "sample", Daemon: "main", Command: "mcphub", Port: 9133}
	prior := &SupervisorIntentFile{
		Version: 1, OwnerMode: OwnerModeSupervise, StrictMode: true,
		Daemons:              []SupervisorDaemon{sibling},
		Stops:                map[string]DaemonIntent{sibling.TaskName: {}, selection[0].TaskName: {}},
		LegacyStopWatermarks: map[string]DaemonIntent{selection[0].TaskName: {}},
	}
	firstIntent, _, err := projectSerenaMaintenanceAppend(prior, selection[:1])
	if err != nil {
		t.Fatal(err)
	}
	mixed, ports, err := projectSerenaMaintenanceAppend(firstIntent, selection)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(mixed.Daemons, append([]SupervisorDaemon{sibling}, selection...)) ||
		!reflect.DeepEqual(ports, []int{9151, 19151}) || !reflect.DeepEqual(mixed.Stops, prior.Stops) ||
		!reflect.DeepEqual(mixed.LegacyStopWatermarks, prior.LegacyStopWatermarks) || mixed.OwnerMode != prior.OwnerMode ||
		!mixed.StrictMode || mixed.Version != 2 {
		t.Fatalf("mixed selection changed the original payload or the addition set: %+v, ports=%v", mixed, ports)
	}
	if desired, ports, err := projectSerenaMaintenanceAppend(mixed, selection); err != nil || desired != nil || ports != nil {
		t.Fatalf("exact retry was not a no-op: intent=%v ports=%v err=%v", desired, ports, err)
	}
	for _, change := range []struct {
		name string
		edit func(*SupervisorIntentFile)
	}{
		{"stale target", func(d *SupervisorIntentFile) { d.Daemons[1].Port++ }},
		{"workspace alias", func(d *SupervisorIntentFile) { d.Daemons[1].TaskName = "alias" }},
		{"retained port collision", func(d *SupervisorIntentFile) { d.Daemons[0].Port = 19151 }},
	} {
		t.Run(change.name, func(t *testing.T) {
			conflict := cloneSupervisorIntentFile(firstIntent)
			change.edit(conflict)
			if desired, ports, err := projectSerenaMaintenanceAppend(conflict, selection); err == nil || desired != nil || ports != nil {
				t.Fatalf("conflicting projection accepted: desired=%v ports=%v err=%v", desired, ports, err)
			}
		})
	}
}

func TestSerenaMaintenanceEnvironmentSetRequiresEveryExactSource(t *testing.T) {
	epoch, manifest := "source-epoch", "current-manifest"
	first := &SerenaConsumerEnvironmentObservation{binding: &serenaConsumerSourceBinding{
		task: "serena-one", rawManifestSHA: manifest, epoch: epoch,
	}}
	second := &SerenaConsumerEnvironmentObservation{binding: &serenaConsumerSourceBinding{
		task: "serena-two", rawManifestSHA: manifest, epoch: epoch,
	}}
	input := []*SerenaConsumerEnvironmentObservation{first, second}
	request := PreparedSerenaConsumerInvocationRequest{
		ExpectedDescriptors:     []SupervisorDaemon{{TaskName: "serena-one", ManifestHash: manifest}, {TaskName: "serena-two", ManifestHash: manifest}},
		maintenanceEnvironments: newSerenaMaintenanceEnvironmentSet(input),
	}
	input[1] = first
	if err := validateSerenaMaintenanceEnvironments(request, epoch); err != nil {
		t.Fatalf("set did not retain its original observations: %v", err)
	}

	for _, change := range []struct {
		name string
		edit func(*PreparedSerenaConsumerInvocationRequest)
	}{
		{"missing second source", func(r *PreparedSerenaConsumerInvocationRequest) {
			r.maintenanceEnvironments = newSerenaMaintenanceEnvironmentSet([]*SerenaConsumerEnvironmentObservation{first})
		}},
		{"duplicate canonical task", func(r *PreparedSerenaConsumerInvocationRequest) {
			r.ExpectedDescriptors[1].TaskName = canonicalIntentTaskKey(r.ExpectedDescriptors[0].TaskName)
			alias := &SerenaConsumerEnvironmentObservation{binding: &serenaConsumerSourceBinding{
				task: r.ExpectedDescriptors[1].TaskName, rawManifestSHA: manifest, epoch: epoch,
			}}
			r.maintenanceEnvironments = newSerenaMaintenanceEnvironmentSet([]*SerenaConsumerEnvironmentObservation{first, alias})
		}},
		{"divergent second manifest", func(r *PreparedSerenaConsumerInvocationRequest) {
			changed := &SerenaConsumerEnvironmentObservation{binding: &serenaConsumerSourceBinding{
				task: second.binding.task, rawManifestSHA: "foreign-manifest", epoch: epoch,
			}}
			r.maintenanceEnvironments = newSerenaMaintenanceEnvironmentSet([]*SerenaConsumerEnvironmentObservation{first, changed})
		}},
		{"conflicting single source", func(r *PreparedSerenaConsumerInvocationRequest) { r.Environment = first }},
		{"conflicting preparation", func(r *PreparedSerenaConsumerInvocationRequest) { r.preparation = &serenaPreparationContext{} }},
	} {
		t.Run(change.name, func(t *testing.T) {
			copy := request
			copy.ExpectedDescriptors = append([]SupervisorDaemon(nil), request.ExpectedDescriptors...)
			change.edit(&copy)
			if err := validateSerenaMaintenanceEnvironments(copy, epoch); err == nil {
				t.Fatal("conflicting observation set passed the identity gate")
			}
		})
	}

	owner := &PreparedSerenaRuntimeOwner{}
	sha, err := consumerInvocationRequestSHA(request)
	if err != nil {
		t.Fatal(err)
	}
	scope := &PreparedSerenaConsumerInvocation{owner: owner, request: request, requestSHA: sha, deadline: time.Now().Add(time.Minute)}
	substitute := request
	substitute.maintenanceEnvironments = newSerenaMaintenanceEnvironmentSet([]*SerenaConsumerEnvironmentObservation{first, second})
	if err := scope.beginCall(context.Background(), owner, substitute); err == nil || !strings.Contains(err.Error(), "REQUEST_DRIFT") {
		t.Fatalf("a substitute source-set handle was accepted: %v", err)
	}
}

func TestSerenaMaintenancePriorRefusesLegacyNormalization(t *testing.T) {
	for _, fixture := range []struct {
		raw       string
		unchanged bool
	}{
		{raw: "{\"version\":1,\"daemons\":[]}", unchanged: true},
		{raw: "{\"version\":1,\"daemons\":[],\"unknown_field\":true}"},
		{raw: "{\"version\":1,\"daemons\":[{\"task_name\":\"watchdog-once\",\"args\":[\"watchdog\",\"--once\"]}]}"},
	} {
		raw := []byte(fixture.raw)
		decoded, _, err := decodeSupervisorIntentFile("fixture", raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := validateSerenaMaintenancePrior(raw, decoded); (err == nil) != fixture.unchanged {
			t.Fatalf("prior=%s unchanged=%t err=%v", raw, fixture.unchanged, err)
		}
	}
}
