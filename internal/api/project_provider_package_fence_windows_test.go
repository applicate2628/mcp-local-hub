//go:build windows

package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type projectProviderFenceTestContext struct {
	context.Context
	beforeErr func()
}

func (c *projectProviderFenceTestContext) Err() error {
	c.beforeErr()
	return c.Context.Err()
}

func TestTrailProjectProviderCloseWinsDuringIssuanceOffline(t *testing.T) {
	root, executable := makeTrailPackageFixture(t)
	integrity := writeTrailFirstInstallFixture(t, root)
	pkg := filepath.Join(root, "node_modules", "@trailhq", "trail-code")
	if err := os.MkdirAll(pkg, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "package.json"), []byte(`{"name":"@trailhq/trail-code","version":"1.2.3","bin":{"trail":"cli.js"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, "cli.js"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}

	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("fixture requires the parent test deadline")
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	a := NewAPI()
	custody := &a.stdioBridgeAdmissions
	var calls atomic.Int32
	a.projectProviderPackageComposition = &projectProviderPackageComposition{
		catalogClient: &http.Client{Transport: healthProbeRoundTripper(func(req *http.Request) (*http.Response, error) {
			const catalog = `{"schema_version":"3","entries":[` + trailPackageTestRow + `]}`
			return &http.Response{
				StatusCode: http.StatusOK, Request: req, Header: make(http.Header),
				Body: io.NopCloser(strings.NewReader(catalog)),
			}, nil
		})},
		releaseClient: trailFixtureReleaseClient(integrity, func() string { return "1.2.3" }),
		executable:    executable,
		workingDir:    root,
		prepareRun: func(ctx context.Context, run *globalProjectProviderRun) error {
			calls.Add(1)
			if err := run.openCaptureRoot(ctx, root); err != nil {
				return err
			}
			return run.createFiles(ctx, root)
		},
	}

	var closing atomic.Bool
	closeResult := make(chan error, 1)
	invocation := &projectProviderFenceTestContext{Context: ctx, beforeErr: func() {
		if calls.Load() != 5 {
			return
		}
		custody.mu.Lock()
		settled := len(custody.entries) == 0
		custody.mu.Unlock()
		// Pause verification on the original caller context after every command
		// and original settlement, while issuance can still be refused.
		if settled && closing.CompareAndSwap(false, true) {
			closeResult <- a.CloseOwnedOperations(ctx)
		}
	}}
	selection, err := a.selectTrailPackageForPreparation(invocation)
	if err != nil {
		t.Fatal(err)
	}
	result, observation, err := a.prepareSelectedTrailPackageObserved(invocation, selection)
	select {
	case closeErr := <-closeResult:
		if closeErr != nil {
			t.Fatalf("close could not receive original custody: %v", closeErr)
		}
	default:
		t.Fatal("close did not enter the post-settlement issuance window")
	}
	if !errors.Is(err, errProjectProviderPackageAdmissionClosed) ||
		observation != nil || result.ReadbackVerified || result.VersionState != "unknown" ||
		result.State != "preparation-failed" || !result.SettlementComplete || result.CleanupPending {
		t.Fatalf("terminal admission: result=%+v issued=%t error=%v", result, observation != nil, err)
	}
	if errors.Is(err, context.Canceled) || ctx.Err() != nil {
		t.Fatalf("caller context must remain usable during terminal admission: caller=%v, result=%v", ctx.Err(), err)
	}
}

type projectProviderFenceTestSettler func(context.Context) (bool, error)

func (f projectProviderFenceTestSettler) settleOriginal(ctx context.Context) (bool, error) {
	return f(ctx)
}

func TestTrailProjectProviderPendingReceiptOmitsUnsettledOutput(t *testing.T) {
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("fixture requires the parent test deadline")
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	const body = `{"schema_version":"3","entries":[` + trailPackageTestRow + `]}`
	catalog, err := ParseMarketplaceCatalog([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	entry, err := selectProjectProviderPackage(catalog, trailProjectProviderEntryID)
	if err != nil {
		t.Fatal(err)
	}
	a := NewAPI()
	workCtx, cancelWork := context.WithCancel(ctx)
	defer cancelWork()
	first, second := new(globalProjectProviderRun), new(globalProjectProviderRun)
	runtime := &windowsGlobalProjectProviderRuntime{runs: []*globalProjectProviderRun{first, second}}

	settling := make(chan struct{})
	resume, release := context.WithCancel(ctx)
	defer release()
	firstOutput := errors.New("first original stream diagnostic")
	secondOutput := errors.New("second original stream diagnostic")
	op := &projectProviderPackageOperation{
		api: a, ctx: workCtx, cancel: cancelWork, intent: projectProviderPrepareMissing, entry: entry,
		request: ProjectProviderPackageRequest{EntryID: entry.ID}, key: projectProviderPackageKey(entry.Package.Name),
		settler: projectProviderFenceTestSettler(func(ctx context.Context) (bool, error) {
			first.outputErr = firstOutput
			close(settling)
			// This write and the waiting producer have no synchronization until
			// the shared custody owner removes the entry after complete settlement.
			second.outputErr = secondOutput
			select {
			case <-resume.Done():
				return true, nil
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}),
	}
	op.self = op
	runtime.operation = op
	reservation, err := a.reserveProjectProviderPackage(workCtx, op)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.finishProjectProviderPackage(reservation, nil); err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() { closed <- a.CloseOwnedOperations(ctx) }()
	select {
	case <-settling:
	case closeErr := <-closed:
		t.Fatalf("close returned without taking original settlement: %v", closeErr)
	case <-ctx.Done():
		t.Fatal("close did not enter original settlement")
	}
	expired, cancelExpired := context.WithDeadline(ctx, time.Time{})
	defer cancelExpired()
	retained, pendingErr := a.receiveProjectProviderPackageSettlement(expired, reservation, runtime)
	var original *projectProviderPackageUnsettledError
	if !retained || !errors.Is(pendingErr, context.DeadlineExceeded) ||
		!errors.As(pendingErr, &original) || original.op != op ||
		errors.Is(pendingErr, firstOutput) || errors.Is(pendingErr, secondOutput) {
		t.Errorf("pending receipt: retained=%t error=%v", retained, pendingErr)
	}
	release()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("close failed to complete the original settlement: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("close left the original settlement pending")
	}

	retained, settledErr := a.receiveProjectProviderPackageSettlement(ctx, reservation, runtime)
	if retained || !errors.Is(settledErr, firstOutput) || !errors.Is(settledErr, secondOutput) {
		t.Fatalf("settled receipt: retained=%t error=%v", retained, settledErr)
	}
}
