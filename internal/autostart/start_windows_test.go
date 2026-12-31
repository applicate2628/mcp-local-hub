//go:build windows

package autostart

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mcp-local-hub/internal/scheduler"
)

type guardedStartScheduler struct {
	fakeScheduler
	calls  []scheduler.OwnedRunRequest
	runErr error
}

func (s *guardedStartScheduler) RunOwned(_ context.Context, request scheduler.OwnedRunRequest) error {
	s.calls = append(s.calls, request)
	return s.runErr
}

func TestRequestOwnerForExpectedOptionsOptIn(t *testing.T) {
	product := filepath.Join(t.TempDir(), "mcphub.exe")
	if err := os.WriteFile(product, []byte("synthetic product"), 0600); err != nil {
		t.Fatal(err)
	}
	old := schedulerFactoryFn
	t.Cleanup(func() { schedulerFactoryFn = old })
	s := &guardedStartScheduler{}
	schedulerFactoryFn = func() (scheduler.Scheduler, error) { return s, nil }

	ctx := context.Background()
	opts := Options{OwnerMode: OwnerModeGUI, StrictMode: true}
	if err := RequestOwnerForExpectedOptions(ctx, product, opts); err != nil {
		t.Fatal(err)
	}
	s.runErr = scheduler.ErrTaskAlreadyStarting
	if err := RequestOwnerForExpectedOptions(ctx, product, opts, OwnerStartUnlessActive); !errors.Is(err, ErrOwnerAlreadyStarting) {
		t.Fatalf("already-starting receipt=%v", err)
	}
	if len(s.calls) != 2 || s.calls[0].StartUnlessActive || !s.calls[1].StartUnlessActive {
		t.Fatalf("requests=%+v", s.calls)
	}
	request := s.calls[1]
	if request.Name != WindowsTaskName || request.ExpectedCommand != product || request.ExpectedRole != "gui" ||
		request.ExpectedOwner == "" || request.ExpectedStrictMode == nil || !*request.ExpectedStrictMode {
		t.Fatalf("guarded request=%+v", request)
	}
	if err := RequestOwnerForExpectedOptions(ctx, product, opts, OwnerStartRequestOption(0)); err == nil || len(s.calls) != 2 {
		t.Fatalf("unsupported request option should fail before reaching the scheduler; error=%v calls=%d", err, len(s.calls))
	}
}

func TestStartOwnerForExpectedProductAdmission(t *testing.T) {
	product := filepath.Join(t.TempDir(), "mcphub.exe")
	if err := os.WriteFile(product, []byte("synthetic product"), 0600); err != nil {
		t.Fatal(err)
	}
	old := schedulerFactoryFn
	t.Cleanup(func() { schedulerFactoryFn = old })
	s := &guardedStartScheduler{}
	schedulerFactoryFn = func() (scheduler.Scheduler, error) { return s, nil }
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		product string
	}{
		{"nil-context", nil, product}, {"canceled", canceled, product},
		{"empty", context.Background(), ""}, {"relative", context.Background(), "mcphub.exe"},
		{"missing", context.Background(), filepath.Join(t.TempDir(), "missing.exe")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := StartOwnerForExpectedProduct(tc.ctx, tc.product); err == nil {
				t.Fatal("unsafe admission succeeded")
			}
			if len(s.calls) != 0 {
				t.Fatal("guarded native run entered")
			}
		})
	}
	schedulerFactoryFn = func() (scheduler.Scheduler, error) { return &fakeScheduler{}, nil }
	if err := StartOwnerForExpectedProduct(context.Background(), product); err == nil {
		t.Fatal("unsupported capability succeeded")
	}
	schedulerFactoryFn = func() (scheduler.Scheduler, error) { return s, nil }
	if err := StartOwnerForExpectedProduct(context.Background(), product); err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != 1 || s.calls[0].Name != WindowsTaskName || s.calls[0].ExpectedCommand != product || s.calls[0].ExpectedRole != "gui" || s.calls[0].ExpectedOwner == "" {
		t.Fatalf("request=%+v", s.calls)
	}
}
