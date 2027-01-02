package install

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/clients"
)

var (
	errConnectedCodexHooksAbsent    = fmt.Errorf("%w: shared native registration absent", ErrTrailCodexHookUnverified)
	errConnectedCodexHooksDisabled  = fmt.Errorf("%w: shared native registration disabled", ErrTrailCodexHookUnverified)
	errConnectedCodexHookShimAbsent = fmt.Errorf("%w: installed shared shim absent", ErrTrailCodexHookUnverified)
)

// verifyConnectedCodexHooks proves the shared Trail hook files are current and
// Codex lists their exact registrations as enabled and trusted for root.
func verifyConnectedCodexHooks(ctx context.Context, root string, pin ProviderUpdatePackage, connected *api.ConnectedTrailPackage) error {
	if ctx == nil || connected == nil {
		return ErrProviderUpdateEvidence
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline, bounded := ctx.Deadline()
	if !bounded || !pin.Qualified || !pin.Settled || !trailProjectAbsolute(connected.Installation) ||
		!trailProjectAbsolute(connected.NodeExecutable) || !trailProjectAbsolute(connected.TrailHome) ||
		!providerUpdateIdentity(connected.Version) {
		return ErrProviderUpdateEvidence
	}
	release := ProviderUpdateRelease{Source: connected.Installation, Version: connected.Version}
	if pin.Installation != connected.Installation || pin.Current != release || pin.Target != release {
		return ErrProviderUpdateStale
	}
	canonical, err := api.CanonicalWorkspacePath(root)
	if err != nil || canonical != root {
		return errors.Join(ErrProviderUpdateStale, err)
	}
	home := filepath.Dir(connected.TrailHome)
	codexHome := filepath.Join(home, ".codex")
	selectedHome := os.Getenv("CODEX_HOME")
	if selectedHome != "" && (!filepath.IsAbs(selectedHome) || clients.CanonicalProjectKey(selectedHome) != clients.CanonicalProjectKey(codexHome)) {
		return fmt.Errorf("%w: Codex selected another profile for these shared hooks", ErrTrailCodexHookUnverified)
	}
	hooks := filepath.Join(codexHome, "hooks.json")
	shim := filepath.Join(codexHome, "hooks", "graft", "graft-hooks.cjs")
	var trustPending bool
	err = connected.WithInputsHeld(ctx, func(ctx context.Context) error {
		before, err := observeConnectedCodexRegistration(hooks)
		if err != nil {
			return err
		}
		rows, err := clients.ReadCodexProjectHooks(ctx, root)
		if err != nil {
			return errors.Join(ErrTrailCodexHookUnverified, err)
		}
		nativeErr := checkConnectedCodexHookRows(rows, hooks, shim)
		// Verify the installed shim for states that could be corrected by the
		// user's trust review alone. Keep absent or disabled registrations distinct.
		if nativeErr != nil && !errors.Is(nativeErr, ErrTrailCodexHookTrustPending) {
			return nativeErr
		}
		admission := TrailCodexHookAdmission{Release: release, NodeExecutable: connected.NodeExecutable, Scope: TrailCodexHookScope{
			Home: home, TrailHome: connected.TrailHome, PackageRoot: connected.Installation,
			HooksPath: hooks, HooksRealPath: before.referent, ShimPath: shim,
			HintPath:  filepath.Join(connected.TrailHome, "install.json"),
			PriorDist: filepath.Join(connected.Installation, "dist", "claude"),
		}}
		checked, err := admission.runReconciler(ctx, deadline, false)
		if err != nil {
			return err
		}
		if !checked.confirmed(false) {
			return fmt.Errorf("%w: shared files: %s", ErrTrailCodexHookUnverified, checked.Reason)
		}
		if checked.State == "missing" {
			return errConnectedCodexHookShimAbsent
		}
		after, err := observeConnectedCodexRegistration(hooks)
		if err != nil || !before.same(after) {
			return fmt.Errorf("%w: shared registration changed during verification", ErrTrailCodexHookUnverified)
		}
		trustPending = errors.Is(nativeErr, ErrTrailCodexHookTrustPending)
		return ctx.Err()
	})
	if err := errors.Join(err, ctx.Err()); err != nil {
		return err
	}
	if trustPending {
		return ErrTrailCodexHookTrustPending
	}
	return nil
}

type connectedCodexRegistration struct {
	referent    string
	observation clients.CodexHomeFileObservation
}

func observeConnectedCodexRegistration(path string) (connectedCodexRegistration, error) {
	observation, err := clients.ObserveCodexHomeFile(path)
	if errors.Is(err, fs.ErrNotExist) && !errors.Is(err, clients.ErrProjectClientPlanStale) {
		return connectedCodexRegistration{}, errConnectedCodexHooksAbsent
	}
	if err != nil {
		return connectedCodexRegistration{}, ErrTrailCodexHookUnverified
	}
	referent := path
	if observation.IsSymlink() {
		// The OS resolver supports native Windows junction and substituted-drive spellings.
		resolved, _, linked := api.ResolveClientConfigSymlink(path)
		if !linked || !trailProjectAbsolute(resolved) {
			return connectedCodexRegistration{}, ErrTrailCodexHookUnverified
		}
		referent = resolved
	}
	matches, err := observation.MatchesReferent(referent)
	if err != nil || !matches {
		return connectedCodexRegistration{}, ErrTrailCodexHookUnverified
	}
	return connectedCodexRegistration{referent: referent, observation: observation}, nil
}

func (before connectedCodexRegistration) same(after connectedCodexRegistration) bool {
	return before.referent == after.referent && before.observation.Same(after.observation)
}

func checkConnectedCodexHookRows(rows []clients.CodexProjectHook, hooks, shim string) error {
	// Codex's native event names are lower camel case; the package reconciler
	// independently checks the corresponding official hooks.json definitions.
	registrations := [...]struct {
		event, matcher, argument string
	}{
		{"preToolUse", "Bash", "pre-bash"},
		{"postToolUse", "apply_patch|Write|Edit|MultiEdit", "post-edit"},
		{"postToolUse", "Bash", "codex-post-bash"},
		{"sessionStart", "startup|resume|clear|compact", "session-start"},
		{"userPromptSubmit", "", "prompt"},
		{"stop", "", "stop"},
	}
	var seen [len(registrations)]bool
	var disabled, trustPending bool
	nativeShim := strings.ReplaceAll(shim, `\`, "/")
	sourceKey := clients.CanonicalProjectKey(hooks)
	for _, row := range rows {
		name := strings.ToLower(row.Command)
		if !strings.Contains(name, "graft-hooks.cjs") && !strings.Contains(name, "trail-hooks.cjs") {
			continue
		}
		// The package's own registration check treats Windows and forward
		// slashes as equivalent in this command spelling.
		command := strings.ReplaceAll(row.Command, `\`, "/")
		if row.Source != "user" || !filepath.IsAbs(row.SourcePath) || clients.CanonicalProjectKey(row.SourcePath) != sourceKey {
			if strings.Contains(command, `"`+nativeShim+`"`) {
				return fmt.Errorf("%w: shared command reported at a different native source", ErrTrailCodexHookUnverified)
			}
			continue
		}
		index := -1
		for i, spec := range registrations {
			expected := `node "` + nativeShim + `" ` + spec.argument + ` || exit 0`
			if row.EventName == spec.event && row.Matcher == spec.matcher && command == expected {
				index = i
				break
			}
		}
		if index < 0 || seen[index] || row.HandlerType != "command" {
			return fmt.Errorf("%w: unexpected or duplicate shared native registration", ErrTrailCodexHookUnverified)
		}
		seen[index] = true
		if !row.Enabled {
			disabled = true
			continue
		}
		digest, hasAlgorithm := strings.CutPrefix(row.CurrentHash, "sha256:")
		if !hasAlgorithm || len(digest) != 64 {
			return fmt.Errorf("%w: native registration hash unavailable", ErrTrailCodexHookUnverified)
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return fmt.Errorf("%w: invalid native registration hash", ErrTrailCodexHookUnverified)
		}
		switch row.TrustStatus {
		case "trusted":
		case "untrusted", "modified":
			trustPending = true
		default:
			return fmt.Errorf("%w: unexpected native trust status", ErrTrailCodexHookUnverified)
		}
	}
	switch {
	case slices.Contains(seen[:], false):
		return errConnectedCodexHooksAbsent
	case disabled:
		return errConnectedCodexHooksDisabled
	case trustPending:
		return ErrTrailCodexHookTrustPending
	default:
		return nil
	}
}
