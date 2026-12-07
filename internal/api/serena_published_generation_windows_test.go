//go:build windows

package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestSerenaPublishedGenerationRequiresItsNamespace(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	record := syntheticPreparedRecord(preparedRequest())
	limits := DefaultSerenaTreeLimits()
	foreign := &IntegrationStateNamespaceObservation{}
	read, err := acquireSerenaPublishedGenerationObserved(ctx, record, limits, foreign)
	if read != nil || err == nil || err.Error() != "INTEGRATION_STATE_OPERATION_NAMESPACE_MISMATCH" {
		t.Fatal("foreign namespace reached generation acquisition", read, err)
	}
	detached := context.WithValue(ctx, integrationStateOperationKey{}, &integrationStateOperation{})
	read, err = AcquireSerenaPublishedGenerationObserved(detached, record, limits)
	if read != nil || err == nil || err.Error() != "INTEGRATION_STATE_OPERATION_UNQUALIFIED" {
		t.Fatal("public entry accepted a detached integration operation", read, err)
	}
}

// Exercise the local close receiver using the production Windows read-only tree
// handles. The namespace fixture can receive closes only. The migration child
// separately supplies its original qualified publisher and private namespace.
func TestSerenaPublishedGenerationReceivesOriginalLocalClose(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	deadline, _ := ctx.Deadline()
	request := SerenaOwnedTreeRequest{Namespace: hardenedTempDir(t), PackageIdentitySHA256: preparedSerenaHash([]byte(t.Name())), OperationID: "publication", GenerationID: "generation", Kind: "generation", Limits: DefaultSerenaTreeLimits()}
	t.Cleanup(SetDaemonStateRootForTest(request.Namespace))
	original, err := AcquireSerenaOwnedTree(ctx, request)
	if original != nil {
		closed, closeErr := original.Close()
		if closeErr != nil || !closed.Closed {
			t.Fatal("close original generation", closeErr)
		}
	}
	if err != nil || original == nil {
		t.Fatal("acquire original generation", err)
	}
	for _, mode := range []string{"closed", "missing-generation", "missing-parent", "protected-close"} {
		t.Run(mode, func(t *testing.T) {
			q := request
			switch mode {
			case "missing-generation":
				q.GenerationID = "absent"
			case "missing-parent":
				q.PackageIdentitySHA256 = preparedSerenaHash([]byte("missing"))
			}
			platform, acquireErr := acquireSerenaPublishedGenerationPlatform(ctx, q)
			receiver := &integrationCloseOnlyPlatform{}
			namespace := &IntegrationStateNamespaceObservation{platform: receiver}
			read := &SerenaPublishedGenerationObservation{platform: platform, primary: acquireErr, deadline: deadline, integration: namespace}
			t.Cleanup(func() {
				if read.closed == nil {
					proof, closeErr := read.CloseObserved()
					if err := errors.Join(closeErr, proof.Validate(read)); err != nil {
						t.Error("close original read after fixture setup stopped", err)
					}
				}
			})
			if mode == "protected-close" {
				tree, ok := platform.(*windowsSerenaOwnedTree)
				if !ok || acquireErr != nil || tree.root == nil {
					t.Fatal("acquire native read-only root", acquireErr)
				}
				const protectFromClose = 2
				handle := tree.root.handle
				if err := windows.SetHandleInformation(handle, protectFromClose, protectFromClose); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := windows.SetHandleInformation(handle, protectFromClose, 0); err != nil {
						t.Error(err)
					} else if err := windows.CloseHandle(handle); err != nil {
						t.Error(err)
					}
				}()
			}
			closeErr := read.closeAfterRecordValidation()
			pending := mode == "missing-parent" || mode == "protected-close"
			partial := mode == "missing-generation" || mode == "missing-parent"
			if (acquireErr != nil) != partial || (closeErr != nil) != pending {
				t.Fatalf("native acquisition %v, original close %v", acquireErr, closeErr)
			}
			proof, err := namespace.CloseObserved()
			if pending {
				if len(namespace.unsettledPublishedReads) != 1 || namespace.unsettledPublishedReads[0] != read || proof != nil || err == nil || receiver.calls != 0 {
					t.Fatal("unsettled original allowed namespace closure", proof, err)
				}
				if mode == "protected-close" {
					native := platform.(*windowsSerenaOwnedTree).root.close
					if !native.Attempted || native.Closed || native.Error == nil || !errors.Is(closeErr, native.Error) {
						t.Fatal("missing original protected handle close failure", native, closeErr)
					}
				}
				if repeat, err := namespace.CloseObserved(); repeat != nil || err == nil || receiver.calls != 0 {
					t.Fatal("namespace close substituted the unsettled original", repeat, err)
				}
			} else if len(namespace.unsettledPublishedReads) != 0 || err != nil || proof.Validate(namespace) != nil || receiver.calls != 1 {
				t.Fatal("settled original blocked namespace closure", proof, err)
			}
		})
	}
}
