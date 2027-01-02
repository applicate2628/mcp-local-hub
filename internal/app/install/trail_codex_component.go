package install

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"mcp-local-hub/internal/process"
)

const TrailCodexHooksComponent = "trail-codex-hooks"

var (
	ErrTrailCodexHookUnverified         = errors.New("Trail Codex hook files or repair settlement unverified")
	ErrTrailCodexHookTrustPending       = errors.New("Trail Codex hook files prepared, native trust pending")
	ErrTrailCodexHookDispatchUnverified = errors.New("Trail Codex hook dispatch unverified")
)

// TrailCodexHookScope binds the recorded registration, package and repair inputs.
type TrailCodexHookScope struct {
	Home          string `json:"home"`
	TrailHome     string `json:"trailHome"`
	PackageRoot   string `json:"packageRoot"`
	HooksPath     string `json:"hooksPath"`
	HooksRealPath string `json:"hooksRealPath"`
	ShimPath      string `json:"shimPath"`
	HintPath      string `json:"hintPath"`
	PriorDist     string `json:"priorDist"`
}

// TrailCodexHookAdmission is supplied by the host that qualified official Node
// and the package. WithAdmission revalidates the pins and registered preimages
// and confirms that earlier effects are settled before invoking its callback
// synchronously once. Unknown or pending effects refuse admission. The host
// preserves the admitted snapshot through callback completion and revalidates
// the untouched assets before returning. Apply requires exclusive ownership
// of affected writers through settlement.
type TrailCodexHookAdmission struct {
	Installation   string
	Release        ProviderUpdateRelease
	ProjectRoot    string // Canonical root for native trust and dispatch observation.
	NodeExecutable string
	Scope          TrailCodexHookScope
	WithAdmission  func(ctx context.Context, apply bool, run func(context.Context) error) error
	// ObserveDispatch reads current native evidence inside that same snapshot.
	ObserveDispatch func(context.Context) (TrailCodexHookDispatchEvidence, error)
}

// TrailCodexHookDispatchEvidence comes from independent native trust and actual
// dispatch observations for the exact registration, release and project.
type TrailCodexHookDispatchEvidence struct {
	Installation string
	Release      ProviderUpdateRelease
	ProjectRoot  string
	Scope        TrailCodexHookScope
	Trusted      bool
	Dispatched   bool
}

// WithTrailCodexHooks binds the component used by both SettleProviderComponents
// and UpdateProvider.
func WithTrailCodexHooks(owner ProviderUpdateOwner, admission TrailCodexHookAdmission) (ProviderUpdateOwner, error) {
	if owner.RequiredComponents == nil || admission.WithAdmission == nil || admission.ObserveDispatch == nil ||
		!providerUpdateIdentity(admission.Installation) || !providerUpdateIdentity(admission.Release.Source) ||
		!providerUpdateIdentity(admission.Release.Version) {
		return ProviderUpdateOwner{}, ErrProviderUpdateEvidence
	}
	scope := admission.Scope
	for _, path := range []string{admission.ProjectRoot, admission.NodeExecutable, scope.Home, scope.TrailHome, scope.PackageRoot,
		scope.HooksPath, scope.HooksRealPath, scope.ShimPath, scope.HintPath, scope.PriorDist} {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsRune(path, 0) {
			return ProviderUpdateOwner{}, ErrProviderUpdateEvidence
		}
	}
	if owner.componentProjectRoot != "" && owner.componentProjectRoot != admission.ProjectRoot {
		return ProviderUpdateOwner{}, ErrProviderUpdateStale
	}
	owner.componentProjectRoot = admission.ProjectRoot
	owner.RequiredComponents = slices.Clone(owner.RequiredComponents)
	if !slices.Contains(owner.RequiredComponents, TrailCodexHooksComponent) {
		owner.RequiredComponents = append(owner.RequiredComponents, TrailCodexHooksComponent)
	}
	verifyOther, prepareOther := owner.VerifyComponent, owner.PrepareComponent
	owner.VerifyComponent = func(ctx context.Context, installation string, release ProviderUpdateRelease, component string) (ProviderUpdateComponentState, error) {
		if component != TrailCodexHooksComponent {
			if verifyOther == nil {
				return ProviderUpdateComponentUnverified, ErrProviderUpdateEvidence
			}
			return verifyOther(ctx, installation, release, component)
		}
		if installation != admission.Installation || release != admission.Release {
			return ProviderUpdateComponentUnverified, ErrProviderUpdateStale
		}
		return admission.verify(ctx)
	}
	owner.PrepareComponent = func(ctx context.Context, installation string, release ProviderUpdateRelease, component string) error {
		if component != TrailCodexHooksComponent {
			if prepareOther == nil {
				return ErrProviderUpdateEvidence
			}
			return prepareOther(ctx, installation, release, component)
		}
		if installation != admission.Installation || release != admission.Release {
			return ErrProviderUpdateStale
		}
		return admission.reconcile(ctx, true, nil)
	}
	return owner, nil
}

func (a TrailCodexHookAdmission) verify(ctx context.Context) (ProviderUpdateComponentState, error) {
	state := ProviderUpdateComponentUnverified
	err := a.reconcile(ctx, false, func(guardCtx context.Context, result trailCodexHookResult) error {
		if result.State == "missing" {
			state = ProviderUpdateComponentMissing
			return nil
		}
		proof, err := a.ObserveDispatch(guardCtx)
		if err != nil {
			return errors.Join(ErrTrailCodexHookDispatchUnverified, err)
		}
		if proof.Installation != a.Installation || proof.Release != a.Release || proof.ProjectRoot != a.ProjectRoot || proof.Scope != a.Scope {
			return ErrTrailCodexHookDispatchUnverified
		}
		if !proof.Trusted {
			return ErrTrailCodexHookTrustPending
		}
		if !proof.Dispatched {
			return ErrTrailCodexHookDispatchUnverified
		}
		state = ProviderUpdateComponentVerified
		return nil
	})
	if err != nil {
		return ProviderUpdateComponentUnverified, err
	}
	return state, nil
}

func (a TrailCodexHookAdmission) reconcile(ctx context.Context, apply bool, observe func(context.Context, trailCodexHookResult) error) error {
	if ctx == nil {
		return ErrProviderUpdateEvidence
	}
	deadline, bounded := ctx.Deadline()
	if !bounded {
		return ErrProviderUpdateEvidence
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var callbackErr error
	var calls int
	admissionErr := a.WithAdmission(ctx, apply, func(guardCtx context.Context) (err error) {
		calls++
		if calls != 1 {
			return ErrProviderUpdateEvidence
		}
		defer func() { callbackErr = err }()
		if guardCtx == nil {
			return ErrProviderUpdateEvidence
		}
		guardDeadline, bounded := guardCtx.Deadline()
		if !bounded || guardDeadline.After(deadline) {
			return ErrProviderUpdateEvidence
		}
		if err := errors.Join(ctx.Err(), guardCtx.Err()); err != nil {
			return err
		}
		result, err := a.runReconciler(guardCtx, guardDeadline, apply)
		if err != nil {
			return err
		}
		if !result.confirmed(apply) {
			return ErrTrailCodexHookUnverified
		}
		if err := errors.Join(ctx.Err(), guardCtx.Err()); err != nil {
			return err
		}
		if observe != nil {
			return errors.Join(observe(guardCtx, result), guardCtx.Err())
		}
		return guardCtx.Err()
	})
	if callbackErr != nil && !errors.Is(admissionErr, callbackErr) {
		admissionErr = errors.Join(admissionErr, callbackErr)
	}
	if ctxErr := ctx.Err(); ctxErr != nil && !errors.Is(admissionErr, ctxErr) {
		admissionErr = errors.Join(admissionErr, ctxErr)
	}
	if admissionErr != nil {
		return admissionErr
	}
	if calls != 1 {
		return ErrTrailCodexHookUnverified
	}
	return nil
}

//go:embed trail_codex_hooks.mjs
var trailCodexHookModule []byte

const trailCodexHookInputEnv = "MCPHUB_TRAIL_CODEX_COMPONENT_INPUT"

// The contained executor connects stdin to null. Only this fixed launcher goes
// on the command line. It removes its private environment input before import.
const trailCodexHookLauncher = `
const { module, input } = JSON.parse(process.env.` + trailCodexHookInputEnv + `);
delete process.env.` + trailCodexHookInputEnv + `;
const { reconcileTrailCodexHooks } = await import("data:text/javascript;base64," + module);
const { state, reason, hint, shim, settlement } = await reconcileTrailCodexHooks(input);
process.stdout.write(JSON.stringify({ state, reason, hint, shim, settlement }));`

type trailCodexHookInput struct {
	TrailCodexHookScope
	Apply     bool   `json:"apply"`
	Exclusive bool   `json:"exclusive"`
	Version   string `json:"version"`
}

type trailCodexHookResult struct {
	State      string `json:"state"`
	Reason     string `json:"reason"`
	Hint       string `json:"hint"`
	Shim       string `json:"shim"`
	Settlement string `json:"settlement"`
}

func (r trailCodexHookResult) confirmed(apply bool) bool {
	if r.Settlement != "settled" {
		return false
	}
	unchanged := r.Hint == "unchanged" && r.Shim == "unchanged"
	switch r.State {
	case "missing":
		return !apply && unchanged && r.Reason == "shim-absent"
	case "prepared":
		if r.Reason == "current" {
			return unchanged
		}
		return apply && r.Reason == "reconciled" && r.Shim == "published" &&
			(r.Hint == "unchanged" || r.Hint == "updated")
	}
	return false
}

func (a TrailCodexHookAdmission) runReconciler(ctx context.Context, deadline time.Time, apply bool) (trailCodexHookResult, error) {
	var result trailCodexHookResult
	envelope, err := json.Marshal(struct {
		Module []byte              `json:"module"`
		Input  trailCodexHookInput `json:"input"`
	}{
		Module: trailCodexHookModule,
		Input: trailCodexHookInput{
			TrailCodexHookScope: a.Scope, Apply: apply, Exclusive: apply, Version: a.Release.Version,
		},
	})
	if err != nil {
		return result, ErrTrailCodexHookUnverified
	}
	cmd := &exec.Cmd{
		Path: a.NodeExecutable,
		Args: []string{a.NodeExecutable, "--input-type=module", "--eval", trailCodexHookLauncher},
		Env:  []string{trailCodexHookInputEnv + "=" + string(envelope)},
		Dir:  a.Scope.PackageRoot,
	}
	remaining := time.Until(deadline).Truncate(time.Millisecond)
	if remaining <= 0 {
		return result, context.DeadlineExceeded
	}
	// The output schema contains five short categorical strings. The process
	// owner bounds both streams and discards stderr.
	stdout := make(chan []byte, 1)
	receipt, err := process.RunContainedStreamObserved(ctx, cmd, process.ContainedStreamOptions{
		CleanupTimeout:          remaining,
		AbsoluteCleanupDeadline: deadline,
		StdoutByteLimit:         2048,
		StderrByteLimit:         8192,
		Stderr:                  io.Discard,
	}, func(reader io.Reader) error {
		body, readErr := io.ReadAll(reader)
		if readErr == nil {
			stdout <- body
		}
		return readErr
	})
	if err != nil || !receipt.RootWaitKnown || receipt.RootExitCode != 0 ||
		!receipt.NativeSettlement.Complete() || !receipt.IOSettlement.Complete() {
		return result, errors.Join(ErrTrailCodexHookUnverified, err)
	}
	select {
	case body := <-stdout:
		if err := json.Unmarshal(body, &result); err != nil {
			return trailCodexHookResult{}, ErrTrailCodexHookUnverified
		}
		canonical, err := json.Marshal(result)
		if err != nil || !bytes.Equal(body, canonical) {
			return trailCodexHookResult{}, ErrTrailCodexHookUnverified
		}
		return result, ctx.Err()
	default:
		return result, ErrTrailCodexHookUnverified
	}
}
