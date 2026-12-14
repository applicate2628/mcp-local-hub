//go:build windows

package api

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/process"
)

// The fixture withholds protocol evidence. Every native command, socket, tree
// and close observation below belongs to its original Windows owner.
type acquisitionQualificationFixture struct {
	mode       string
	request    PreparedSerenaQualificationRequest
	invocation preparedSerenaInvocation
	command    preparedSerenaCommandResult
	issued     *PreparedSerenaQualificationObservation
	hostInputs PreparedSerenaQualificationHostInputs
	ownedRoot  string
}

func (f *acquisitionQualificationFixture) QualifyUnpublished(ctx context.Context, r PreparedSerenaQualificationRequest) (*PreparedSerenaQualificationObservation, error) {
	if err := ValidateUnpublishedSerenaQualificationRequest(ctx, r); err != nil {
		return nil, err
	}
	if f.mode == "foreign-resource" {
		// Issue a second real resource for the same path, logical request and ID
		// after the first socket/tree closed. Only the second owner changes.
		if _, err := r.Resources.CloseUnstartedObserved(ctx); err != nil {
			return nil, err
		}
		other, err := AcquireUnpublishedSerenaQualificationResources(ctx, r.Request, r.Installation, r.QualificationID)
		if err != nil {
			if other != nil {
				_, closeErr := other.CloseUnstartedObserved(ctx)
				err = errors.Join(err, closeErr)
			}
			return nil, err
		}
		r.Resources = other
	}
	f.request = r
	var err error
	switch f.mode {
	case "owned-home":
		if _, err = r.Resources.ReleaseReservationObserved(ctx); err != nil {
			return nil, err
		}
		f.hostInputs, err = r.Resources.HostInputs(ctx, r)
		if err != nil {
			return nil, err
		}
		f.ownedRoot, err = r.Resources.tree.WorkingDirectory(ctx)
		if err != nil {
			return nil, err
		}
		fallthrough
	case "no-child", "foreign-resource":
		f.issued, err = ReceiveUnpublishedSerenaNoChildQualification(ctx, r, f)
	default:
		if _, err = r.Resources.ReleaseReservationObserved(ctx); err != nil {
			return nil, err
		}
		if err = r.Resources.BeginOriginalHostFactory(ctx, r); err != nil {
			return nil, err
		}
		f.command, err = runPreparedSerenaInvocation(ctx, f.invocation)
		if err != nil {
			return nil, err
		}
		f.issued, err = ReceiveUnpublishedSerenaQualification(ctx, r, f)
	}
	return f.issued, err
}

func (f *acquisitionQualificationFixture) ValidateNoNativeFactoryRelease(ctx context.Context, r PreparedSerenaQualificationRequest) error {
	if r.Resources != f.request.Resources || !(&qualificationUnstartedNativeEvidence{r.Resources}).Complete() {
		return errors.New("fixture factory ownership changed")
	}
	return ctx.Err()
}

func (f *acquisitionQualificationFixture) ValidateOriginalQualification(ctx context.Context, r PreparedSerenaQualificationRequest) error {
	if r.Resources != f.request.Resources || !f.command.Closure.complete(r.Request.OperationID) {
		return errors.New("missing original command settlement")
	}
	return ctx.Err()
}

func (f *acquisitionQualificationFixture) NativeSettlement() *process.ContainedProcessSettlement {
	return f.command.Receipt.NativeSettlement
}
func (f *acquisitionQualificationFixture) OriginalIO() PreparedSerenaQualificationIOEvidence {
	return f
}
func (f *acquisitionQualificationFixture) ValidateOriginalQualificationIO(ctx context.Context, r PreparedSerenaQualificationRequest) error {
	if !f.command.Receipt.IOSettlement.Complete() {
		return errors.New("fixture streams unsettled")
	}
	return f.ValidateOriginalQualification(ctx, r)
}
func (f *acquisitionQualificationFixture) ReceiptSHA256() string {
	return f.command.Closure.ReceiptSHA256
}
func (f *acquisitionQualificationFixture) ProtocolEvidence() PreparedSerenaProtocolEvidence {
	return nil
}
func (f *acquisitionQualificationFixture) TerminationObservation() PreparedSerenaQualificationTerminationV1 {
	r := &f.command.Receipt
	v := PreparedSerenaQualificationTerminationV1{Disposition: "refused", NativeExitDefined: r.RootWaitKnown, NativeExitError: r.RootExitError}
	if r.RootWaitKnown {
		v.NativeExitCode = &r.RootExitCode
	}
	return v
}

func TestSerenaAcquisitionRetainsOnlyItsOriginalQualification(t *testing.T) {
	for _, mode := range []string{"no-child", "no-protocol", "foreign-resource", "owned-home"} {
		t.Run(mode, func(t *testing.T) {
			r := preparedRequest()
			r.Namespace = apitest.ShortHardenedTempDir(t)
			t.Cleanup(SetDaemonStateRootForTest(r.Namespace))
			r.WorkLimit, r.CleanupLimit = 30*time.Second, 10*time.Second
			r.WorkDeadline = time.Now().Add(r.WorkLimit)
			r.AbsoluteCleanupDeadline = r.WorkDeadline.Add(r.CleanupLimit)
			ctx, cancel := context.WithDeadline(t.Context(), r.WorkDeadline)
			defer cancel()
			key, err := r.Identity()
			if err != nil {
				t.Fatal(err)
			}
			fixture := &acquisitionQualificationFixture{mode: mode}
			platform := &integrationCloseOnlyPlatform{}
			namespace := &IntegrationStateNamespaceObservation{platform: platform}
			effects := &preparedSerenaRuntimeEffects{integrationNamespace: namespace}
			owner := &PreparedSerenaRuntimeOwner{effects: effects}
			namespace.receivePreparationConstructor(namespace.retainPreparationOwner(owner), false)
			acq := &effects.acquisition
			acq.inputs = SerenaPreparationInputs{Request: r, Environment: os.Environ(), EnvironmentProjectionSHA256: r.BuildEnvironmentSHA256}
			acq.qualifier = fixture
			roots, err := acq.acquireRoots(ctx, r, key)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := acq.closeOriginalRoots(); err != nil {
					t.Error(err)
				}
			})
			_, commandBytes, err := qualifyPreparedSerenaFile(ctx, os.Getenv("COMSPEC"), 64<<20)
			if err != nil {
				t.Fatal(err)
			}
			entry := filepath.Join(roots.Generation.Path, "command.exe")
			if err = os.WriteFile(entry, commandBytes, 0600); err != nil {
				t.Fatal(err)
			}
			executable, _, err := acq.generation.qualifyFile(ctx, entry, 64<<20)
			if err != nil {
				t.Fatal(err)
			}
			fixture.invocation = preparedSerenaInvocation{OperationID: r.OperationID, Executable: executable, generation: acq.generation, Args: []string{"/d", "/c", "exit", "0"}, Environment: acq.inputs.Environment, WorkingDir: roots.Generation.Path, PolicySHA256: r.PolicySHA256, CleanupLimit: r.CleanupLimit, AbsoluteCleanupDeadline: r.AbsoluteCleanupDeadline, StdoutLimit: 4096, StderrLimit: 4096}
			install, err := runPreparedSerenaInvocation(ctx, fixture.invocation)
			if err != nil || !install.Closure.complete(r.OperationID) || install.Closure.RootExitCode != 0 {
				t.Fatal("original installation fixture", err)
			}
			inventory, err := acq.generation.Inventory(ctx)
			if err != nil {
				t.Fatal(err)
			}
			installed := PreparedSerenaInstallation{Closure: install.Closure, Entrypoint: executable, InventorySHA256: inventory.SHA256, SourceSHA256: executable.SHA256}
			if mode == "owned-home" {
				ambient := filepath.Join(r.Namespace, "unused-ambient-home")
				acq.inputs.Environment = append(acq.inputs.Environment,
					"hOmE="+ambient, "HomE="+ambient, "UserProfile="+ambient, "USERprofile="+ambient)
			}
			before := slices.Clone(acq.inputs.Environment)
			qualified, err := effects.Qualify(ctx, r, roots, installed)
			if mode == "owned-home" {
				if !slices.Equal(acq.inputs.Environment, before) || fixture.ownedRoot == "" || fixture.hostInputs.WorkingDirectory != fixture.ownedRoot {
					t.Fatal("owned host environment or its source changed", err)
				}
				for _, key := range []string{"HOME", "USERPROFILE", "SERENA_HOME", "TMP", "TEMP"} {
					count := 0
					for _, entry := range fixture.hostInputs.Environment {
						name, value, found := strings.Cut(entry, "=")
						if found && strings.EqualFold(name, key) {
							count++
							if value != fixture.ownedRoot {
								t.Errorf("%s did not select the original qualification root", key)
							}
						}
					}
					if count != 1 {
						t.Errorf("got %d settings for %s, want one", count, key)
					}
				}
			}
			if err == nil || fixture.issued == nil || qualified.RuntimeProtocolQualified || qualified.ReceiptSHA256 != "" || qualified.FinalEnvironmentInventorySHA256 != "" {
				t.Fatal("failed acquisition became ready or lost its original return", err)
			}
			cause := "SERENA_UNPUBLISHED_NO_CHILD_REFUSED"
			if mode == "no-protocol" {
				cause = "SERENA_UNPUBLISHED_PROTOCOL_MISSING"
			}
			if fixture.issued.Validate(ctx, fixture.request) == nil || !strings.Contains(err.Error(), cause) || !strings.Contains(err.Error(), "SERENA_UNPUBLISHED_OBSERVATION_INCOMPLETE") {
				t.Fatal("protocol or unstarted refusal lost", err)
			}
			if _, err = effects.FinishPreparation(ctx, r, nil); err != nil {
				t.Fatal("original local close", err)
			}
			if mode == "foreign-resource" {
				if qualified.observation != nil || qualified.Closure.complete(r.OperationID) {
					t.Fatal("other resource with identical request supplied observation or cleanup authority")
				}
			} else if qualified.observation != fixture.issued {
				t.Fatal("original qualification return was discarded")
			}
			// Missing and unsettled proofs grant no close. Restore the exact
			// original evidence before checking the corresponding positive case.
			effects.qualification.observation = nil
			if proof, err := namespace.CloseObserved(); err == nil || proof != nil || platform.calls != 0 {
				t.Fatal("missing evidence closed the namespace")
			}
			if mode == "foreign-resource" {
				return
			}
			unsettled := *fixture.issued
			unsettled.resourceClose = nil
			effects.qualification.observation = &unsettled
			if proof, err := namespace.CloseObserved(); err == nil || proof != nil || platform.calls != 0 {
				t.Fatal("unsettled resource closed the namespace")
			}
			effects.qualification = qualified
			proof, err := namespace.CloseObserved()
			if err != nil || proof.Validate(namespace) != nil || platform.calls != 1 {
				t.Fatal("settled failed qualification did not permit original namespace close", err)
			}
		})
	}
}
