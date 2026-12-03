//go:build windows

package process

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

const productDispatchFixture = "product-dispatch-fixture"

func TestProductDispatchCreatorChild(t *testing.T) {
	if len(os.Args) < 2 || os.Args[len(os.Args)-1] != productDispatchFixture {
		return
	}
	writer, err := TakeInheritedProductDispatchWriter()
	if err != nil || writer == nil {
		os.Exit(21)
	}
	if _, ok := os.LookupEnv(ProductDispatchHandleEnv); ok {
		os.Exit(22)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := SendProductDispatchFrame(ctx, writer, ContainedRootIdentity{
		Known: true, PID: 42, NativeBirthFILETIME: 94,
	}); err != nil {
		os.Exit(23)
	}
	os.Exit(0)
}

func TestProductDispatchCreatorUsesPrivateWriterAfterAdmission(t *testing.T) {
	image, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, allow := range []bool{true, false} {
		name := "admitted"
		if !allow {
			name = "refused"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			defer writer.Close()
			job, err := NewJob(JobOptions{KillOnClose: true})
			if err != nil {
				t.Fatal(err)
			}
			var retained *ProvisionalProcess
			var settled bool
			defer func() {
				if retained == nil {
					_ = job.Close()
				} else if !settled {
					cleanupCtx, done := context.WithTimeout(context.Background(), 4*time.Second)
					defer done()
					_, _ = retained.TerminateCreatorAndWait(cleanupCtx)
				}
			}()
			cmd := exec.Command(image, "-test.run=^TestProductDispatchCreatorChild$", "--", productDispatchFixture)
			cmd.Env = append(cmd.Environ(), ProductDispatchHandleEnv+"=invalid-ambient-value")
			refusal := errors.New("synthetic Launcher image refusal")
			checked := false
			owner, startErr := StartProvisionalWithProductDispatch(ctx, job, cmd, writer,
				func(_ context.Context, handle uintptr) error {
					checked = true
					if retained == nil || handle == 0 {
						return errors.New("fixture did not receive its retained original handle")
					}
					var birth, exit, kernel, user windows.Filetime
					if err := windows.GetProcessTimes(windows.Handle(handle), &birth, &exit, &kernel, &user); err != nil {
						return err
					}
					if birth.HighDateTime == 0 && birth.LowDateTime == 0 {
						return errors.New("fixture handle had no native identity")
					}
					if !allow {
						return refusal
					}
					return nil
				},
				func(value *ProvisionalProcess) error {
					retained = value
					return nil
				})
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			if !checked || owner == nil || owner != retained {
				t.Fatalf("original owner not retained through admission: %v", startErr)
			}
			if !allow {
				if !errors.Is(startErr, refusal) {
					t.Fatalf("original admission refusal lost: %v", startErr)
				}
				if identity, err := ReceiveProductDispatchFrame(ctx, reader); err == nil || identity != (ProductDispatchIdentity{}) {
					t.Fatalf("refused child executed: %+v, %v", identity, err)
				}
				if proof, err := owner.WaitCreatorClosure(ctx); err == nil && proof != nil {
					settled = true
				}
				return
			}
			if startErr != nil {
				t.Fatal(startErr)
			}
			identity, err := ReceiveProductDispatchFrame(ctx, reader)
			if err != nil || identity.PID != 42 || identity.NativeBirthFILETIME != 94 {
				t.Fatalf("private writer was unavailable to the admitted fixture: %+v, %v", identity, err)
			}
			root, err := owner.WaitCreatorRoot()
			if err != nil || root.ExitCode != 0 {
				t.Fatalf("fixture root did not exit normally: %+v, %v", root, err)
			}
			proof, err := owner.CompleteCreatorAfterExit(ctx, true)
			if err != nil || proof == nil || proof.Closure() == nil {
				t.Fatalf("fixture original resources not settled: %+v, %v", proof, err)
			}
			settled = true
		})
	}
}
