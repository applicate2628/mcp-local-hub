//go:build windows

package cli

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/autostart"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/scheduler"
)

func TestWindowsAutostartCanonicalOwnerIgnoresCallerExecutable(t *testing.T) {
	canonical := `C:\\synthetic\\.local\\bin\\mcphub.exe`
	for _, tc := range []struct {
		name       string
		opts       autostart.Options
		resolveErr error
		wantErr    bool
	}{
		{name: "default_enable", opts: autostart.Options{}},
		{name: "explicit_override", opts: autostart.Options{MCPHubPath: `D:\\portable\\mcphub.exe`}},
		{name: "missing_canonical", resolveErr: errors.New("missing canonical"), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fb := &fakeBackend{statusReturn: autostart.StateEnabledStopped}
			backend := newCanonicalAutostartBackend(fb, func() (string, error) { return canonical, tc.resolveErr })
			err := backend.Enable(tc.opts)
			if tc.wantErr {
				if err == nil || len(fb.enableCalls) != 0 {
					t.Fatalf("error=%v calls=%v", err, fb.enableCalls)
				}
				return
			}
			if err != nil || len(fb.enableCalls) != 1 {
				t.Fatalf("enable error=%v calls=%v", err, fb.enableCalls)
			}
			want := canonical
			if tc.opts.MCPHubPath != "" {
				want = tc.opts.MCPHubPath
			}
			if fb.enableCalls[0].MCPHubPath != want {
				t.Fatalf("path=%q want=%q", fb.enableCalls[0].MCPHubPath, want)
			}
			if _, err := backend.Status(tc.opts); err != nil {
				t.Fatal(err)
			}
			if _, err := backend.StatusSnapshot(tc.opts); err != nil {
				t.Fatal(err)
			}
		})
	}

	fb := &fakeBackend{}
	resolverCalls := 0
	backend := newCanonicalAutostartBackend(fb, func() (string, error) { resolverCalls++; return canonical, nil })
	if err := backend.Disable(); err != nil || resolverCalls != 0 || fb.disableCalls != 1 {
		t.Fatalf("disable err=%v resolver=%d calls=%d", err, resolverCalls, fb.disableCalls)
	}

	failingFake := &fakeBackend{}
	failing := newCanonicalAutostartBackend(failingFake, func() (string, error) { return "", errors.New("missing") })
	if _, err := failing.Status(autostart.Options{}); err == nil {
		t.Fatal("Status accepted missing canonical")
	}
	if len(failingFake.statusCalls) != 0 {
		t.Fatalf("Status resolver failure reached backend: %v", failingFake.statusCalls)
	}
	if _, err := failing.StatusSnapshot(autostart.Options{}); err == nil {
		t.Fatal("StatusSnapshot accepted missing canonical")
	}
	if len(failingFake.statusCalls) != 0 {
		t.Fatalf("StatusSnapshot resolver failure reached backend: %v", failingFake.statusCalls)
	}
}

func TestDefaultStrictModeDepsUsesAutostartFactory(t *testing.T) {
	stateDir := t.TempDir()
	t.Cleanup(api.SetDaemonStateRootForTest(stateDir))
	fb := &fakeBackend{}
	prev := autostartBackendFactoryFn
	calls := 0
	autostartBackendFactoryFn = func() (autostart.Backend, error) { calls++; return fb, nil }
	t.Cleanup(func() { autostartBackendFactoryFn = prev })
	deps, err := defaultStrictModeDeps()
	if err != nil || calls != 1 || deps.AutostartBackend != fb {
		t.Fatalf("deps=%+v err=%v calls=%d", deps, err, calls)
	}
}

// These cases exercise the CLI decision and resource receiving with controlled
// dispatch/query outcomes. The separate installed-original case uses the real
// DispatchSetV2; this table does not claim a native Task or handle observation.
type guiTaskDispatchForTest struct {
	events                 *[]string
	product                string
	snapshotErr, verifyErr error
	closeErr               error
	onVerify, onClose      func()
}

func (d *guiTaskDispatchForTest) DispatchSnapshot() (binaryadmission.WindowsCanonicalEntryDispatchSnapshotV2, error) {
	*d.events = append(*d.events, "snapshot")
	var snapshot binaryadmission.WindowsCanonicalEntryDispatchSnapshotV2
	snapshot.Product.Path = d.product
	return snapshot, d.snapshotErr
}
func (d *guiTaskDispatchForTest) VerifyUnchanged() error {
	*d.events = append(*d.events, "unchanged")
	if d.onVerify != nil {
		d.onVerify()
	}
	return d.verifyErr
}
func (d *guiTaskDispatchForTest) Close() error {
	*d.events = append(*d.events, "close")
	if d.onClose != nil {
		d.onClose()
	}
	return d.closeErr
}

func TestEnsureAliveGUIOwnerTaskQualifiedIncumbent(t *testing.T) {
	mismatch := autostart.NewObservedTaskReplacementRefusal(autostart.WindowsTaskName, []byte("controlled Product Task"), nil)
	queryErr := errors.New("controlled full Task observation failure")
	bindingErr := errors.New("controlled immutable binding error")
	acquireErr := errors.New("controlled dispatch acquisition failure")
	snapshotErr := errors.New("controlled dispatch snapshot failure")
	changedErr := errors.New("controlled retained original changed")
	closeErr := errors.New("controlled retained original close failure")
	full := []string{"canonical", "acquire", "snapshot", "product", "unchanged", "close"}
	for _, tc := range []struct {
		name                            string
		canonicalErr, bindingErr        error
		acquireErr, snapshotErr         error
		productErr, verifyErr, closeErr error
		noOwner, emptyProduct           bool
		cancelAt                        string
		wantErr                         bool
		causes                          []error
		want                            []string
	}{
		{name: "canonical", want: []string{"canonical"}},
		{name: "canonical_does_not_request_product_binding", bindingErr: bindingErr, want: []string{"canonical"}},
		{name: "cancelled_entry", cancelAt: "entry", wantErr: true, causes: []error{context.Canceled}},
		{name: "cancelled_canonical_success", cancelAt: "canonical", wantErr: true, causes: []error{context.Canceled}, want: []string{"canonical"}},
		{name: "cancelled_canonical_mismatch", canonicalErr: mismatch, cancelAt: "canonical", wantErr: true, causes: []error{context.Canceled}, want: []string{"canonical"}},
		{name: "absent", canonicalErr: scheduler.ErrTaskNotFound, wantErr: true, want: []string{"canonical"}},
		{name: "observation_failure", canonicalErr: queryErr, wantErr: true, want: []string{"canonical"}},
		{name: "untyped_refusal", canonicalErr: scheduler.ErrTaskReplacementUnowned, wantErr: true, want: []string{"canonical"}},
		{name: "typed_observation_or_disabled_refusal", canonicalErr: autostart.NewObservedTaskReplacementRefusal(autostart.WindowsTaskName, nil, queryErr), wantErr: true, causes: []error{queryErr}, want: []string{"canonical"}},
		{name: "other_task_refusal", canonicalErr: autostart.NewObservedTaskReplacementRefusal("\\foreign", nil, nil), wantErr: true, want: []string{"canonical"}},
		{name: "qualified_product", canonicalErr: mismatch, want: full},
		{name: "invalid_binding", canonicalErr: mismatch, bindingErr: bindingErr, wantErr: true, causes: []error{bindingErr}, want: []string{"canonical"}},
		{name: "failed_acquisition_without_owner", canonicalErr: mismatch, acquireErr: acquireErr, noOwner: true, wantErr: true, causes: []error{acquireErr}, want: []string{"canonical", "acquire"}},
		{name: "failed_partial_acquisition", canonicalErr: mismatch, acquireErr: acquireErr, wantErr: true, causes: []error{acquireErr}, want: []string{"canonical", "acquire", "close"}},
		{name: "failed_partial_acquisition_and_close", canonicalErr: mismatch, acquireErr: acquireErr, closeErr: closeErr, wantErr: true, causes: []error{acquireErr, closeErr}, want: []string{"canonical", "acquire", "close"}},
		{name: "nil_owner_is_not_success", canonicalErr: mismatch, noOwner: true, wantErr: true, want: []string{"canonical", "acquire"}},
		{name: "cancelled_acquisition", canonicalErr: mismatch, cancelAt: "acquire", wantErr: true, causes: []error{context.Canceled}, want: []string{"canonical", "acquire", "close"}},
		{name: "snapshot_failure", canonicalErr: mismatch, snapshotErr: snapshotErr, wantErr: true, causes: []error{snapshotErr}, want: []string{"canonical", "acquire", "snapshot", "close"}},
		{name: "empty_product_is_not_caller_executable", canonicalErr: mismatch, emptyProduct: true, wantErr: true, want: []string{"canonical", "acquire", "snapshot", "close"}},
		{name: "product_full_spec_mismatch", canonicalErr: mismatch, productErr: scheduler.ErrTaskReplacementUnowned, wantErr: true, want: []string{"canonical", "acquire", "snapshot", "product", "close"}},
		{name: "product_observation_and_close_failure", canonicalErr: mismatch, productErr: queryErr, closeErr: closeErr, wantErr: true, causes: []error{queryErr, closeErr}, want: []string{"canonical", "acquire", "snapshot", "product", "close"}},
		{name: "changed_original", canonicalErr: mismatch, verifyErr: changedErr, wantErr: true, causes: []error{changedErr}, want: full},
		{name: "cancelled_product_observation", canonicalErr: mismatch, cancelAt: "product", wantErr: true, causes: []error{context.Canceled}, want: []string{"canonical", "acquire", "snapshot", "product", "close"}},
		{name: "cancelled_final_verification", canonicalErr: mismatch, cancelAt: "unchanged", wantErr: true, causes: []error{context.Canceled}, want: full},
		{name: "cancelled_close", canonicalErr: mismatch, cancelAt: "close", wantErr: true, causes: []error{context.Canceled}, want: full},
		{name: "close_failure_suppresses_positive", canonicalErr: mismatch, closeErr: closeErr, wantErr: true, causes: []error{closeErr}, want: full},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("USERPROFILE", t.TempDir())
			t.Cleanup(api.SetTestCanonicalMcphubPath(""))
			launcher, err := api.LocalInstallMcphubPath()
			if err != nil {
				t.Fatal(err)
			}
			binding, err := binaryadmission.NewWindowsCanonicalEntryBuildBindingV1(strings.Repeat("a", 32), strings.Repeat("b", 64), binaryadmission.WindowsCanonicalEntryReverseProjectionV1)
			if err != nil {
				t.Fatal(err)
			}
			input := windowsCanonicalEntryCommandInput{binding: binding, bindingErr: tc.bindingErr}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelAt == "entry" {
				cancel()
			}
			var events []string
			dispatch := &guiTaskDispatchForTest{events: &events, product: launcher + ".qualified-product", snapshotErr: tc.snapshotErr, verifyErr: tc.verifyErr, closeErr: tc.closeErr}
			if tc.emptyProduct {
				dispatch.product = ""
			}
			if tc.cancelAt == "unchanged" {
				dispatch.onVerify = cancel
			}
			if tc.cancelAt == "close" {
				dispatch.onClose = cancel
			}
			previousQuery, previousAcquire := ensureAliveGUIAutostartObserveFn, ensureAliveGUIInstalledDispatchAcquireFn
			t.Cleanup(func() {
				ensureAliveGUIAutostartObserveFn = previousQuery
				ensureAliveGUIInstalledDispatchAcquireFn = previousAcquire
			})
			ensureAliveGUIAutostartObserveFn = func(opts autostart.Options) error {
				if opts.OwnerMode != autostart.OwnerModeGUI || !opts.StrictMode {
					t.Fatalf("readonly comparator lost GUI/strict policy: %+v", opts)
				}
				if opts.MCPHubPath == launcher {
					events = append(events, "canonical")
					if tc.cancelAt == "canonical" {
						cancel()
					}
					return tc.canonicalErr
				}
				if opts.MCPHubPath != dispatch.product {
					t.Fatalf("query used unqualified path %q", opts.MCPHubPath)
				}
				events = append(events, "product")
				if tc.cancelAt == "product" {
					cancel()
				}
				return tc.productErr
			}
			ensureAliveGUIInstalledDispatchAcquireFn = func(gotCtx context.Context, gotLauncher string, gotBinding binaryadmission.WindowsCanonicalEntryBuildBindingV1) (ensureAliveGUIInstalledDispatch, error) {
				events = append(events, "acquire")
				if gotCtx != ctx || gotLauncher != launcher || gotBinding != binding {
					t.Fatal("acquisition lost the original context/namespace/immutable binding")
				}
				if tc.cancelAt == "acquire" {
					cancel()
				}
				if tc.noOwner {
					return nil, tc.acquireErr
				}
				return dispatch, tc.acquireErr
			}
			err = verifyEnsureAliveGUIOwnerTask(ctx, input, autostart.Options{OwnerMode: autostart.OwnerModeGUI, StrictMode: true})
			if (err != nil) != tc.wantErr {
				t.Fatalf("result=%v wantErr=%t", err, tc.wantErr)
			}
			if tc.wantErr && tc.canonicalErr != nil && !errors.Is(err, tc.canonicalErr) {
				t.Fatalf("primary canonical refusal was lost: %v", err)
			}
			for _, cause := range tc.causes {
				if !errors.Is(err, cause) {
					t.Fatalf("missing cause %v in %v", cause, err)
				}
			}
			if !reflect.DeepEqual(events, tc.want) {
				t.Fatalf("controlled original-owner trace=%v, want %v; result=%v", events, tc.want, err)
			}
		})
	}
}
