package api

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"mcp-local-hub/internal/secrets"
)

// SecretsEnvelope is the GET /api/secrets response body. See memo §5.2.
type SecretsEnvelope struct {
	VaultState     string          `json:"vault_state"`
	Secrets        []SecretRow     `json:"secrets"`
	ManifestErrors []ManifestError `json:"manifest_errors"`
	// Remediation is the single-owner actionable fix text for
	// VaultState == "access_denied" (vaultAccessDeniedFix's output, deep-review
	// P3). Empty for every other vault state. The GUI renders this verbatim
	// instead of re-authoring its own copy — see AccessDeniedView in
	// internal/gui/frontend/src/screens/Secrets.tsx.
	Remediation string `json:"remediation,omitempty"`
}

// SecretRow is one row in the registry. State distinguishes:
//   - "present"             — key exists in vault (vault_state == "ok")
//   - "referenced_missing"  — manifest references key, vault doesn't (vault_state == "ok")
//   - "referenced_unverified" — manifest references key, vault not readable
type SecretRow struct {
	Name   string     `json:"name"`
	State  string     `json:"state"`
	UsedBy []UsageRef `json:"used_by"`
}

// SecretsInitResult is the body of POST /api/secrets/init. VaultState
// is omitempty so case 2c (cleanup-failed 500) can omit it — the vault
// state is undefined when manual cleanup is required (memo §5.1).
type SecretsInitResult struct {
	VaultState    string `json:"vault_state,omitempty"`
	CleanupStatus string `json:"cleanup_status,omitempty"`
	Error         string `json:"error,omitempty"`
	Code          string `json:"code,omitempty"`
	OrphanPath    string `json:"orphan_path,omitempty"`
}

// SecretsRotateResult is the body of PUT /api/secrets/:key.
type SecretsRotateResult struct {
	VaultUpdated   bool            `json:"vault_updated"`
	RestartResults []RestartResult `json:"restart_results"`
}

// SecretsDeleteError is returned by SecretsDelete when the no-confirm
// path is blocked by refs or scan errors (memo §5.5). The handler
// serializes UsedBy / ManifestErrors into the 409 body.
type SecretsDeleteError struct {
	Code           string          `json:"code"`
	Message        string          `json:"message"`
	UsedBy         []UsageRef      `json:"used_by,omitempty"`
	ManifestErrors []ManifestError `json:"manifest_errors,omitempty"`
}

func (e *SecretsDeleteError) Error() string { return e.Message }

// SecretsInitFailed is the typed error SecretsInit returns when
// InitVault failed mid-way and the wrapper attempted cleanup.
// Promoted to exported up front (plan-R2 P1) so Task 1 tests compile;
// fields are populated per memo §5.1 case 2b/2c.
type SecretsInitFailed struct {
	CleanupStatus     string // "ok" | "failed"
	OrphanPath        string // populated only on cleanup-failed
	Cause             error
	cleanupTargets    *secretsInitCleanupTargets
	recoveryReference PublicRecoveryReference
}

type secretsInitRemovalOutcome string

const (
	secretsInitRemoved      secretsInitRemovalOutcome = "removed"
	secretsInitAbsent       secretsInitRemovalOutcome = "absent"
	secretsInitRemoveFailed secretsInitRemovalOutcome = "remove_failed"
)

type secretsInitTargetOutcome struct {
	Path        string
	Outcome     secretsInitRemovalOutcome
	RemoveError error
}

type secretsInitCleanupTargets struct {
	Vault secretsInitTargetOutcome
	Key   secretsInitTargetOutcome
}

func secretsInitRemoveTarget(path string, remove func(string) error) secretsInitTargetOutcome {
	rmErr := remove(path)
	outcome := secretsInitRemoved
	if rmErr != nil {
		outcome = secretsInitRemoveFailed
		if os.IsNotExist(rmErr) {
			outcome = secretsInitAbsent
		}
	}
	return secretsInitTargetOutcome{Path: path, Outcome: outcome, RemoveError: rmErr}
}

func (targets *secretsInitCleanupTargets) legacyProjection() (status, orphanPath string, projectable bool) {
	if targets == nil {
		return "", "", false
	}
	for _, target := range [...]secretsInitTargetOutcome{targets.Vault, targets.Key} {
		if target.Path == "" {
			return "", "", false
		}
		switch target.Outcome {
		case secretsInitRemoved, secretsInitAbsent, secretsInitRemoveFailed:
		default:
			return "", "", false
		}
	}
	if targets.Vault.Outcome == secretsInitRemoveFailed {
		return "failed", targets.Vault.Path, true
	}
	if targets.Key.Outcome == secretsInitRemoveFailed {
		return "failed", targets.Key.Path, true
	}
	return "ok", "", true
}

func (e *SecretsInitFailed) Error() string { return e.Cause.Error() }

// Unwrap participates in errors.Is/errors.As chains so callers can
// inspect the underlying InitVault failure (disk full, permission, etc.)
// without parsing Error() strings.
func (e *SecretsInitFailed) Unwrap() error { return e.Cause }

func (e *SecretsInitFailed) RecoveryReference() PublicRecoveryReference {
	if e.recoveryReference.Status == "" {
		return PublicRecoveryReference{Status: "unavailable"}
	}
	return e.recoveryReference
}

// initVaultFn is the function the wrapper calls to perform the
// underlying init. Tests override this to inject failures and verify
// cleanup behavior (memo R7). Codex plan-R3 P1: declared with the
// exported type so Step 1.C.5's SecretsInit body compiles.
var initVaultFn = secrets.InitVault

// vaultMutex serializes all vault mutations (init / Set / Rotate /
// Restart / Delete) so concurrent calls cannot interleave the
// underlying OpenVault → mutate → save sequence and corrupt the
// vault file (Codex PR #18 P1 round 2 + consult).
//
// Note: this is a process-local lock. Cross-process races (CLI +
// GUI simultaneously) are still possible — that's the documented
// LWW limitation in work-items/bugs/a3a-vault-concurrent-edit-lww.md
// and an OS-level advisory file lock is a separate effort.
var vaultMutex sync.Mutex

// SecretsInit implements the D2 four-case classifier (memo §5.1):
//
//	case 1 → 200 ok, no-op
//	case 2a → 200 ok, fresh init
//	case 2b → returns SecretsInitFailed{CleanupStatus:"ok"}, handler maps to 200
//	case 2c → returns SecretsInitFailed{CleanupStatus:"failed"}, handler maps to 500
//	cases 3/4 → returns 409-style typed errors via wrapper return value
func (a *API) SecretsInit() (SecretsInitResult, error) {
	return a.secretsInitWithRemove(os.Remove)
}

func (a *API) secretsInitWithRemove(remove func(string) error) (SecretsInitResult, error) {
	return a.secretsInitWithRecovery(remove, newSecretsInitRecoveryOwner)
}

func (a *API) secretsInitWithRecovery(remove func(string) error, ownerFactory func() (*secretsInitRecoveryOwner, error)) (SecretsInitResult, error) {
	if remove == nil {
		return SecretsInitResult{}, errors.New("secrets init: removal dependency is required")
	}
	if ownerFactory == nil {
		return SecretsInitResult{}, errors.New("secrets init: recovery dependency is required")
	}
	vaultMutex.Lock()
	defer vaultMutex.Unlock()

	keyPath := secrets.DefaultKeyPath()
	vaultPath := secrets.DefaultVaultPath()
	cwd, err := os.Getwd()
	if err != nil {
		return SecretsInitResult{}, err
	}
	capture, err := captureSecretsInitRecoveryTargets(keyPath, vaultPath, cwd)
	if err != nil {
		return SecretsInitResult{}, err
	}
	keyPath, vaultPath = capture.key.AbsolutePath, capture.vault.AbsolutePath

	// Cross-process serialization: hold the vault flock for the whole
	// classify → init → cleanup sequence so a concurrent CLI `secrets init`
	// or `secrets set` cannot interleave with the create/refuse decision
	// (vaultMutex only guards in-process callers). See secrets.WithVaultLock.
	var result SecretsInitResult
	lockErr := secrets.WithVaultLock(vaultPath, func() error {
		// Case 1: vault already opens cleanly → idempotent no-op.
		if v, err := secrets.OpenVault(keyPath, vaultPath); err == nil {
			// secrets.Vault holds no OS resources beyond its in-memory map; no Close needed.
			_ = v
			result = SecretsInitResult{VaultState: "ok"}
			return nil
		}

		keyExists := fileExists(keyPath)
		vaultExists := fileExists(vaultPath)

		// Cases 3 and 4: pre-existing files we did not create. Refuse.
		if keyExists || vaultExists {
			return &SecretsInitBlocked{
				KeyExists:   keyExists,
				VaultExists: vaultExists,
			}
		}

		owner, err := ownerFactory()
		if err != nil {
			return recoveryPersistenceFailure(err, nil, PublicRecoveryReference{})
		}
		reservation, err := owner.Reserve(capture)
		if err != nil {
			return recoveryPersistenceFailure(err, nil, PublicRecoveryReference{})
		}

		// Case 2: both missing. Ensure parent dir exists (Codex memo-R8 P1:
		// secrets.InitVault does not MkdirAll itself; CLI does it explicitly).
		if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
			return fmt.Errorf("create vault dir: %w", err)
		}

		if err := initVaultFn(keyPath, vaultPath); err != nil {
			// Codex PR #18 P1 race fix: if initVaultFn refused because the
			// target files already exist, a concurrent request just created
			// them — we did NOT, and must NOT clean them up. Route to
			// SECRETS_INIT_BLOCKED (cases 3/4 path) instead.
			if initVaultRefused(err) {
				ref, persistenceErr := owner.Complete(reservation, "init_refused", nil)
				if persistenceErr != nil {
					return recoveryPersistenceFailure(persistenceErr, err, ref)
				}
				return &SecretsInitBlocked{
					KeyExists:   fileExists(keyPath),
					VaultExists: fileExists(vaultPath),
				}
			}
			// Genuine partial init we own. Clean up whatever InitVault may
			// have created. Order: vault first (because the key file alone
			// is benign; an orphan vault is the harder-to-explain artifact).
			cleanupTargets := &secretsInitCleanupTargets{
				Vault: secretsInitRemoveTarget(vaultPath, remove),
				Key:   secretsInitRemoveTarget(keyPath, remove),
			}
			// Both resolved filenames and terminal outcomes come from these actual calls.
			cleanupStatus, orphanPath, _ := cleanupTargets.legacyProjection()
			failed := &SecretsInitFailed{
				CleanupStatus:  cleanupStatus,
				OrphanPath:     orphanPath,
				Cause:          err,
				cleanupTargets: cleanupTargets,
			}
			ref, persistenceErr := owner.Complete(reservation, "init_failed", cleanupTargets)
			failed.recoveryReference = ref
			if persistenceErr != nil {
				return recoveryPersistenceFailure(persistenceErr, failed, ref)
			}
			return failed
		}
		ref, persistenceErr := owner.retire(reservation)
		if persistenceErr != nil {
			if isAppliedLockReleaseUnconfirmed(persistenceErr) {
				result = SecretsInitResult{VaultState: "ok"}
			}
			return recoveryPersistenceFailure(persistenceErr, nil, ref)
		}
		result = SecretsInitResult{VaultState: "ok"}
		return nil
	})
	if lockErr != nil && !isAppliedLockReleaseUnconfirmed(lockErr) {
		return SecretsInitResult{}, lockErr
	}
	return result, lockErr
}

// SecretsInitBlocked is the typed error for D2 cases 3 and 4 (pre-existing
// orphan or unreadable vault). Handler maps to 409 + SECRETS_INIT_BLOCKED.
type SecretsInitBlocked struct {
	KeyExists   bool
	VaultExists bool
}

func (e *SecretsInitBlocked) Error() string {
	switch {
	case e.KeyExists && e.VaultExists:
		return "vault and key files exist but cannot be opened"
	case e.KeyExists:
		return "orphan key file exists; vault file missing"
	case e.VaultExists:
		return "orphan vault file exists; key file missing"
	default:
		return "init blocked"
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// initVaultRefused returns true if the underlying secrets.InitVault
// refused because one of its target files already exists. The error
// strings come from internal/secrets/vault.go:28-33. Used to
// distinguish "concurrent request created these files" from
// "we created them and vault.save() failed mid-write" — only the
// latter justifies cleanup.
func initVaultRefused(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "identity file already exists") ||
		strings.Contains(msg, "vault file already exists")
}

// SecretsSet writes a key/value pair to the vault. Wrapper for vault.Set.
// Validates name regex and non-empty value (memo §5.3). Returns typed
// errors the handler maps to 400/409. The settable-key-name shape is owned by
// secrets.ValidateSettableKeyName (the lowest layer, shared with the config
// required_secrets gate); the `init` reserved-name + empty-value rejects below
// are SecretsSet policy and stay here (memo §5.3 Codex memo-R8 P1: the repo
// ships lowercase keys like `secret:wolfram_app_id` / `secret:unpaywall_email`).
func (a *API) SecretsSet(name, value string) error {
	if err := secrets.ValidateSettableKeyName(name); err != nil {
		return &SecretsOpError{Code: "SECRETS_INVALID_NAME", Msg: err.Error()}
	}
	// Codex PR #18 P2: "init" collides with the /api/secrets/init route
	// (vault initialization). A secret with this name would be reachable
	// via POST but PUT/DELETE /api/secrets/init route to the init handler
	// instead, leaving the secret unmanageable. Reject at creation time.
	if name == "init" {
		return &SecretsOpError{Code: "SECRETS_INVALID_NAME", Msg: `name "init" is reserved (collides with /api/secrets/init route); choose a different name`}
	}
	if value == "" {
		return &SecretsOpError{Code: "SECRETS_EMPTY_VALUE", Msg: "value must not be empty"}
	}
	vaultMutex.Lock()
	// Flock the OpenVault → Get → Set(save) RMW so a concurrent CLI/other-
	// process vault write cannot lose this update (vaultMutex is in-process
	// only). Tight critical section — no interactive work inside.
	err := secrets.WithVaultLock(secrets.DefaultVaultPath(), func() error {
		v, err := secrets.OpenVault(secrets.DefaultKeyPath(), secrets.DefaultVaultPath())
		if err != nil {
			return &SecretsOpError{Code: "SECRETS_VAULT_NOT_INITIALIZED", Msg: err.Error()}
		}
		if _, getErr := v.Get(name); getErr == nil {
			return &SecretsOpError{Code: "SECRETS_KEY_EXISTS", Msg: fmt.Sprintf("secret %q already exists; use Rotate to update", name)}
		}
		if err := v.Set(name, value); err != nil {
			return &SecretsOpError{Code: "SECRETS_SET_FAILED", Msg: err.Error()}
		}
		return nil
	})
	// bot r7 finding 3: release the in-process vaultMutex BEFORE the audit emit.
	// The vault write is already committed; the emit needs only the key name,
	// not the mutex. LogHubMcpEvent takes a BLOCKING flock on hub-mcp.log.lock,
	// so emitting while vaultMutex is held would couple the two locks
	// (contention/deadlock risk). Explicit Unlock (not defer) so the emit runs
	// strictly after the critical section.
	vaultMutex.Unlock()
	// P2.4 audit trail (finding 1): the GUI Add-Secret path (POST /api/secrets)
	// previously committed credential material with NO audit record. Emit ONLY
	// after the committed write (err == nil) — a rejected create
	// (SECRETS_KEY_EXISTS, vault-not-initialized, set-failed) returns non-nil
	// and leaves no misleading record. Reuses the SHARED secret-rotated event
	// (the one credential-set event name across API + CLI); `created:true`
	// records that this was a fresh create, not an overwrite. `value` is never
	// passed in.
	if err == nil {
		emitSecretAuditEvent("secret-rotated", []string{name}, map[string]any{"source": "api", "created": true})
	}
	return err
}

// SecretsOpError is the typed error returned by every coded Secrets API
// wrapper (Set, Rotate, Restart, Delete) — Code maps to HTTP status per
// memo §5.7.
type SecretsOpError struct {
	Code string
	Msg  string
}

func (e *SecretsOpError) Error() string { return e.Msg }

// SecretsListWithUsage builds the registry envelope (memo §5.2).
func (a *API) SecretsListWithUsage() (SecretsEnvelope, error) {
	usage, manifestErrs, err := ScanManifestEnv()
	if err != nil {
		return SecretsEnvelope{}, fmt.Errorf("scan manifests: %w", err)
	}
	if manifestErrs == nil {
		manifestErrs = []ManifestError{}
	}

	keyPath := secrets.DefaultKeyPath()
	vaultPath := secrets.DefaultVaultPath()

	vaultMutex.Lock()
	defer vaultMutex.Unlock()
	state, keys, accessErr := classifyVault(keyPath, vaultPath)

	rows := buildSecretRows(state, keys, usage)
	envelope := SecretsEnvelope{
		VaultState:     state,
		Secrets:        rows,
		ManifestErrors: manifestErrs,
	}
	if state == "access_denied" {
		// Single-owner remediation text (deep-review P3): the backend is the
		// sole author of the actionable access-denied guidance; the GUI
		// renders this string verbatim instead of re-authoring its own copy.
		envelope.Remediation = vaultAccessDeniedFix(accessErr)
	}
	return envelope, nil
}

// classifyVault maps OpenVault outcomes to the five-state vault model
// (memo §5.2 + access_denied, P2.1). Returns (state, keys, accessErr); keys
// is non-nil only when state == "ok". accessErr is the underlying OpenVault
// error when state == "access_denied" (nil otherwise) so the caller can
// build the single-owner remediation text via vaultAccessDeniedFix without
// re-deriving or re-classifying the error itself.
//
// Codex plan-R1 P3: capture the first OpenVault error and re-use it
// instead of calling OpenVault twice (the second call is redundant).
func classifyVault(keyPath, vaultPath string) (string, []string, error) {
	v, err := secrets.OpenVault(keyPath, vaultPath)
	if err == nil {
		return "ok", v.List(), nil
	}
	keyExists := fileExists(keyPath)
	vaultExists := fileExists(vaultPath)
	if !keyExists || !vaultExists {
		return "missing", nil, nil
	}
	state := classifyVaultOpenError(err)
	if state == "access_denied" {
		return state, nil, err
	}
	return state, nil, nil
}

// classifyVaultOpenError maps a non-nil OpenVault error (with the vault +
// key files both present) to a vault state. Split out from classifyVault
// so the discriminator is unit-testable without constructing a broadened
// DACL on disk (which is platform-specific and awkward in a test).
//
// P2.1: a broadened DACL on .age-key / secrets.age that the fail-closed
// read-hardening refuses produces "file <path> not single-user safe: ..."
// wrapping the typed *DACLAllowlistViolation / ErrDaclOutsideAllowlist
// (internal/api/hub_mcp_state_read_inode_windows.go). That is a remediable
// permission refusal (one-command icacls / chmod fix — see the CLAUDE.md
// "secret daemons exit 1 on a sandbox-broadened %LOCALAPPDATA%" runbook),
// NOT vault corruption. It MUST classify as "access_denied" so the GUI
// steers the operator to the DACL fix instead of destroying the vault.
// This branch is checked FIRST because the read-hardening sits in front of
// the parse/decrypt stages, so a DACL refusal never reaches them.
func classifyVaultOpenError(err error) string {
	if isVaultAccessDenied(err) {
		return "access_denied"
	}
	// Files exist + readable but OpenVault still failed: distinguish
	// corrupt (key parse error or post-decrypt JSON garbage) from
	// decrypt_failed (key fine, age decrypt rejected the cipher) by
	// inspecting the captured error string. Brittle but acceptable for
	// the GET path.
	msg := err.Error()
	switch {
	case containsAny(msg, "age decrypt"):
		return "decrypt_failed"
	case containsAny(msg, "parse identity", "no identity", "not X25519"):
		return "corrupt"
	case containsAny(msg, "unmarshal vault"):
		return "corrupt"
	default:
		return "corrupt"
	}
}

// isVaultAccessDenied reports whether err is the fail-closed read-hardening
// access refusal (a remediable permission/ownership problem) rather than vault
// corruption. The TYPED error chain is primary (the canonical discriminator
// the daemon-launch path uses at internal/cli/daemon.go): DACL-broadening
// (*DACLAllowlistViolation / ErrDaclOutsideAllowlist), wrong owner
// (ErrWrongOwner), or too-loose POSIX mode (ErrTooLoose).
//
// The substring fallback covers ONLY the relax-lane branches that re-wrap a
// NON-typed cause (e.g. the WRITE/DAC verifier error at
// hub_mcp_state_read_inode_windows.go:198) but still carry the exact
// fail-closed sentinel phrase "not single-user safe". bot r7 finding 1: the
// fallback matches ONLY that precise phrase — NOT the bare token "DACL", which
// can legitimately appear inside a file PATH (e.g. a profile or CWD named
// "DACL-test") and would otherwise misclassify a CORRUPT-identity error as
// access_denied. The sentinel phrase "not single-user safe" is the read
// hardening's own constructed wording and never appears in a path.
func isVaultAccessDenied(err error) bool {
	var daclViolation *DACLAllowlistViolation
	if errors.As(err, &daclViolation) ||
		errors.Is(err, ErrDaclOutsideAllowlist) ||
		errors.Is(err, ErrWrongOwner) ||
		errors.Is(err, ErrTooLoose) {
		return true
	}
	return strings.Contains(err.Error(), "not single-user safe")
}

// vaultAccessDeniedFix is the SINGLE OWNER of the access-denied remediation
// wording shared by readiness + admission. It steers the operator to a
// permission/ownership repair (never deletion) and branches on the SPECIFIC
// fail-closed condition in err:
//
//   - wrong OWNER (ErrWrongOwner): a swap-attack / wrong-profile-root signal —
//     the file's OWNER SID/uid is not the current user. The fix is to RESTORE
//     correct ownership (or move the vault back under the right profile), NOT
//     to tighten DACL breadth (which would not change the owner). bot r7
//     finding 2: do not give DACL-breadth/repair-state-dacl guidance here.
//   - DACL-broadening / too-loose mode (default): permissions are too broad —
//     tighten files (chmod 600) AND the parent directory (chmod 700) to
//     owner-only. repair-state-dacl is FILE-only, so it is never offered as a
//     substitute for the directory step, and ONLY when the active vault is at
//     the canonical app-data location (for a legacy beside-the-executable / CWD
//     vault repair-state-dacl may be ineffective — bot r4 finding 3).
//
// Strict mode (MCPHUB_REQUIRE_SINGLE_USER_HOME) is deliberately NOT mentioned:
// it makes a broadened read a HARDER refusal, so it is the opposite of a fix
// (bot r4 finding 1).
func vaultAccessDeniedFix(err error) string {
	const runbook = " See the \"secret daemons exit 1 on a sandbox-broadened %LOCALAPPDATA%\" runbook."
	if errors.Is(err, ErrWrongOwner) {
		// Wrong-owner is an ownership problem, not a permission-breadth one.
		return "The vault file's OWNER is not your account (a wrong-profile-root or swap signal), so mcphub refused to read it. Restore correct ownership — Windows: icacls <file> /setowner <you> (or take ownership via takeown /F <file>); Linux/macOS: chown <you> <file> — or move the vault back under your own profile. This is NOT a permission-breadth issue; do not delete the vault." + runbook
	}
	// DACL-broadening / too-loose: tighten files (600) AND the parent dir (700)
	// to owner-only. repair-state-dacl is FILE-only.
	const base = "Tighten the vault files .age-key + secrets.age to owner-only (Windows: icacls; Linux/macOS: chmod 600) and their parent directory too (Windows: icacls <dir> /inheritance:r /grant:r ...; Linux/macOS: chmod 700 <dir>)."
	if secrets.VaultAtCanonicalLocation() {
		// Canonical vault: repair-state-dacl can repair the FILE (not the dir).
		return base + " To repair just the vault FILE permissions you may also run `mcphub repair-state-dacl --path <file>` (it repairs a state file, not a directory)." + runbook
	}
	// Legacy non-canonical vault location: omit repair-state-dacl entirely.
	return base + runbook
}

func containsAny(haystack string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}

// buildSecretRows merges vault keys with manifest usage into the row
// slice. Sorted alphabetically by name.
func buildSecretRows(vaultState string, keys []string, usage map[string][]UsageRef) []SecretRow {
	keySet := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		keySet[k] = struct{}{}
	}

	var rows []SecretRow
	switch vaultState {
	case "ok":
		for _, k := range keys {
			rows = append(rows, SecretRow{Name: k, State: "present", UsedBy: nonNilUsage(usage[k])})
		}
		for k, refs := range usage {
			if _, ok := keySet[k]; ok {
				continue
			}
			rows = append(rows, SecretRow{Name: k, State: "referenced_missing", UsedBy: refs})
		}
	default:
		// Vault unavailable; only manifest-only rows, all unverified.
		for k, refs := range usage {
			rows = append(rows, SecretRow{Name: k, State: "referenced_unverified", UsedBy: refs})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	return rows
}

func nonNilUsage(in []UsageRef) []UsageRef {
	if in == nil {
		return []UsageRef{}
	}
	return in
}

// SecretsRotate writes value into the vault and optionally restarts the
// affected running daemons. Returns SecretsRotateResult; if restart was
// requested and orchestration crashed mid-loop, returns
// (partial-result, err) so the handler can map to 500 + RESTART_FAILED
// while still surfacing vault_updated:true.
func (a *API) SecretsRotate(name, value string, restart bool) (SecretsRotateResult, error) {
	if err := secrets.ValidateSettableKeyName(name); err != nil {
		return SecretsRotateResult{}, &SecretsOpError{Code: "SECRETS_INVALID_NAME", Msg: err.Error()}
	}
	// Codex PR #18 P2: belt-and-suspenders guard (mirrors SecretsSet).
	// In practice SecretsSet already rejects "init" at creation time, so
	// the vault should never contain this key. But if data was written via
	// a direct vault.Set bypass, this stops the rotate path too.
	if name == "init" {
		return SecretsRotateResult{}, &SecretsOpError{Code: "SECRETS_INVALID_NAME", Msg: `name "init" is reserved`}
	}
	if value == "" {
		return SecretsRotateResult{}, &SecretsOpError{Code: "SECRETS_EMPTY_VALUE", Msg: "value must not be empty"}
	}

	// Vault write phase — serialized. Both locks released BEFORE the restart
	// phase so a long restart loop does not block concurrent vault ops. The
	// flock (cross-process) is acquired inside vaultMutex (in-process) and
	// released by WithVaultLock's defer when the closure returns; the manual
	// vaultMutex.Unlock keeps the pre-existing "release before restart"
	// contract for the in-process lock.
	vaultMutex.Lock()
	if writeErr := secrets.WithVaultLock(secrets.DefaultVaultPath(), func() error {
		v, err := secrets.OpenVault(secrets.DefaultKeyPath(), secrets.DefaultVaultPath())
		if err != nil {
			return &SecretsOpError{Code: "SECRETS_VAULT_NOT_INITIALIZED", Msg: err.Error()}
		}
		if _, getErr := v.Get(name); getErr != nil {
			return &SecretsOpError{Code: "SECRETS_KEY_NOT_FOUND", Msg: getErr.Error()}
		}
		if err := v.Set(name, value); err != nil {
			return &SecretsOpError{Code: "SECRETS_SET_FAILED", Msg: err.Error()}
		}
		return nil
	}); writeErr != nil {
		vaultMutex.Unlock()
		return SecretsRotateResult{}, writeErr
	}
	vaultMutex.Unlock()
	// Vault is committed. Restart phase is external orchestration that
	// does not touch the vault, so neither lock is held here.

	// P2.1/P2.4 audit trail: a credential rotation is the most
	// security-sensitive operator action in the system, so record it in
	// the hub-mcp event log (the same owner used for other security-
	// relevant mutating actions, e.g. client-write-unhardened-fallback).
	// This emit is reached ONLY after the vault write committed above, so a
	// failed/aborted rotate (early return at the writeErr branch) never
	// emits a misleading "rotated" record. Body carries the key NAME, the
	// actor, and whether a restart was requested — NEVER the secret value
	// (`value` is not referenced here, and LogHubMcpEvent additionally runs
	// RedactToken over the rendered line as defense-in-depth).
	emitSecretAuditEvent("secret-rotated", []string{name}, map[string]any{"restart_requested": restart})

	res := SecretsRotateResult{VaultUpdated: true, RestartResults: []RestartResult{}}
	if !restart {
		return res, nil
	}
	results, err := a.restartServersForKey(name)
	res.RestartResults = results
	return res, err
}

// auditEmitProbeFn is a test-only hook fired at the START of every audit emit.
// Production leaves it nil. Tests install it (via setAuditEmitProbeForTest) to
// assert the lock posture at emit time — e.g. that vaultMutex is NOT held when
// the API paths emit (bot r7 finding 3). nil in production = zero overhead.
var auditEmitProbeFn func(event string)

func setAuditEmitProbeForTest(fn func(event string)) func() {
	orig := auditEmitProbeFn
	auditEmitProbeFn = fn
	return func() { auditEmitProbeFn = orig }
}

// emitSecretAuditEvent records a successful credential-material mutation to
// the hub-mcp event log. It logs only key NAMES, the OS actor, and a count
// — never the secret value or any decrypted material. Best-effort: a log
// failure must not fail the (already-committed) vault operation.
//
// bot r7 finding 3 contract: callers MUST NOT hold vaultMutex (or a
// WithVaultLock flock) when invoking this — LogHubMcpEvent takes a BLOCKING
// flock on hub-mcp.log.lock, and coupling that with the vault lock is a
// contention/deadlock hazard.
func emitSecretAuditEvent(event string, keys []string, extra map[string]any) {
	if auditEmitProbeFn != nil {
		auditEmitProbeFn(event)
	}
	fields := map[string]any{
		"keys":       keys,
		"key_count":  len(keys),
		"actor_user": currentOSUser(),
	}
	for k, v := range extra {
		fields[k] = v
	}
	// severity warn: a credential mutation is an operator-significant
	// security event, matching the warn level the client-write-hardening
	// and supervisor-state-relax security events use.
	_ = LogHubMcpEvent("warn", event, fields)
}

// EmitSecretRotatedAudit / EmitSecretDeletedAudit are the SHARED audit-owner
// entry points for credential-material mutations performed OUTSIDE the API
// layer (the CLI `mcphub secrets set` / `secrets delete` commands write the
// vault directly via secrets.WithVaultLock, bypassing SecretsRotate /
// SecretsDelete). They delegate to the same unexported emitSecretAuditEvent,
// so the event name ("secret-rotated" / "secret-deleted") and the value-free
// body shape (key NAME + actor + count, NEVER the secret value) stay
// single-owned here and cannot drift between API and CLI. Call ONLY after a
// committed vault write. Note `secrets set` (create OR overwrite) maps to
// "secret-rotated" to match the API: SecretsRotate is the only credential-set
// path that audits today, and a CLI `set` is operationally a rotation of the
// stored material for that key — using one event keeps the audit stream
// consistent across both surfaces.
func EmitSecretRotatedAudit(key string, extra map[string]any) {
	emitSecretAuditEvent("secret-rotated", []string{key}, extra)
}

func EmitSecretDeletedAudit(key string, extra map[string]any) {
	emitSecretAuditEvent("secret-deleted", []string{key}, extra)
}

// SecretsRestart runs the restart phase only — used by POST /api/secrets/:key/restart.
// Does NOT modify the vault.
func (a *API) SecretsRestart(name string) ([]RestartResult, error) {
	// Vault verification phase — serialized with the rest of vault ops
	// so a concurrent rotate/delete cannot trick us into reading a
	// transient partial os.WriteFile output and returning
	// SECRETS_VAULT_NOT_INITIALIZED falsely (Codex PR #18 P2). The
	// restart orchestration runs AFTER the unlock since it doesn't
	// touch the vault (same pattern as SecretsRotate).
	vaultMutex.Lock()
	v, err := secrets.OpenVault(secrets.DefaultKeyPath(), secrets.DefaultVaultPath())
	if err != nil {
		vaultMutex.Unlock()
		return nil, &SecretsOpError{Code: "SECRETS_VAULT_NOT_INITIALIZED", Msg: err.Error()}
	}
	if _, getErr := v.Get(name); getErr != nil {
		vaultMutex.Unlock()
		return nil, &SecretsOpError{Code: "SECRETS_KEY_NOT_FOUND", Msg: getErr.Error()}
	}
	vaultMutex.Unlock()
	return a.restartServersForKey(name)
}

// restartServersForKey iterates manifests, finds (server, daemon) pairs
// whose env references the key AND whose daemon status is "Running",
// and calls api.Restart(server, daemonName) per-daemon (memo §D9).
// Returns accumulated []RestartResult plus a non-nil error on the first
// orchestration failure (per-task failures are non-fatal).
//
// Codex plan-R2 P2: returns []RestartResult{} (empty slice, not nil)
// even on early errors so callers and the handler can serialize a
// well-formed JSON array per the memo wire contract.
func (a *API) restartServersForKey(key string) ([]RestartResult, error) {
	results := []RestartResult{}
	usage, _, err := ScanManifestEnv()
	if err != nil {
		return results, fmt.Errorf("scan manifests: %w", err)
	}
	refs := usage[key]
	if len(refs) == 0 {
		return results, nil
	}
	statuses, err := a.Status()
	if err != nil {
		return results, fmt.Errorf("read daemon status: %w", err)
	}
	runningByServer := make(map[string]map[string]bool) // server → daemon → running?
	for _, st := range statuses {
		if st.Server == "" || st.Daemon == "" {
			continue
		}
		if runningByServer[st.Server] == nil {
			runningByServer[st.Server] = map[string]bool{}
		}
		runningByServer[st.Server][st.Daemon] = (st.State == "Running") // Codex plan-R1 P1: capital R per types.go:21
	}

	// Determine the affected (server, daemon) set. Each manifest may
	// have multiple daemons; we must restart all running daemons of
	// each affected server because the env is shared across the
	// server's daemons in the current schema.
	//
	// Codex plan-R2 P2: de-duplicate on (server, daemon) so a single
	// secret referenced via multiple env vars in one manifest does
	// NOT trigger duplicate restarts.
	type sd struct{ server, daemon string }
	seen := map[sd]bool{}
	for _, ref := range refs {
		daemons := runningByServer[ref.Server]
		for daemon, running := range daemons {
			if !running {
				continue
			}
			pair := sd{ref.Server, daemon}
			if seen[pair] {
				continue
			}
			seen[pair] = true
			subres, restartErr := a.Restart(ref.Server, daemon)
			results = append(results, subres...)
			if restartErr != nil {
				return results, fmt.Errorf("restart %s/%s: %w", ref.Server, daemon, restartErr)
			}
		}
	}
	return results, nil
}

// SecretsDelete enforces the D5 escalation guard. With confirm=false,
// returns *SecretsDeleteError when refs exist or scan was incomplete;
// returns nil on successful delete. With confirm=true, bypasses both
// guards.
func (a *API) SecretsDelete(name string, confirm bool) error {
	vaultMutex.Lock()
	// Flock the OpenVault → Get → [scan] → Delete(save) RMW so a concurrent
	// CLI/other-process vault write cannot lose this delete. The manifest
	// scan in the no-confirm branch is bounded filesystem I/O (not vault
	// I/O) and non-interactive, so holding the flock across it matches the
	// pre-existing vaultMutex critical section.
	err := secrets.WithVaultLock(secrets.DefaultVaultPath(), func() error {
		v, err := secrets.OpenVault(secrets.DefaultKeyPath(), secrets.DefaultVaultPath())
		if err != nil {
			return &SecretsOpError{Code: "SECRETS_VAULT_NOT_INITIALIZED", Msg: err.Error()}
		}
		if _, getErr := v.Get(name); getErr != nil {
			return &SecretsOpError{Code: "SECRETS_KEY_NOT_FOUND", Msg: getErr.Error()}
		}
		if !confirm {
			usage, manifestErrs, scanErr := ScanManifestEnv()
			if scanErr != nil {
				// Surface scan failure as an OpError so the handler can map it to
				// a meaningful code instead of falling into the generic delete-
				// failed catch-all (Codex Task-3 quality review).
				return &SecretsOpError{Code: "SECRETS_LIST_FAILED", Msg: scanErr.Error()}
			}
			// Precedence per §5.5: scan-incomplete BEFORE refs.
			if len(manifestErrs) > 0 {
				return &SecretsDeleteError{
					Code:           "SECRETS_USAGE_SCAN_INCOMPLETE",
					Message:        fmt.Sprintf("manifest scan returned %d error(s); cannot verify refs", len(manifestErrs)),
					ManifestErrors: manifestErrs,
				}
			}
			if refs := usage[name]; len(refs) > 0 {
				return &SecretsDeleteError{
					Code:    "SECRETS_HAS_REFS",
					Message: fmt.Sprintf("secret %q is referenced by %d manifest(s)", name, len(refs)),
					UsedBy:  refs,
				}
			}
		}
		if err := v.Delete(name); err != nil {
			return &SecretsOpError{Code: "SECRETS_DELETE_FAILED", Msg: err.Error()}
		}
		return nil
	})
	// bot r7 finding 3: release vaultMutex BEFORE the audit emit. The delete is
	// committed; the emit (which takes a BLOCKING flock on hub-mcp.log.lock)
	// needs only the key name, not the mutex — so do not hold both locks at
	// once. Explicit Unlock (not defer) so the emit runs after the critical
	// section.
	vaultMutex.Unlock()
	// P2.4 audit trail: emit ONLY when the delete actually committed
	// (err == nil). A refused delete (key-not-found, has-refs,
	// scan-incomplete, vault-not-initialized) returns non-nil and leaves
	// no misleading "deleted" record. Logs only the key NAME + actor,
	// never any secret value.
	if err == nil {
		emitSecretAuditEvent("secret-deleted", []string{name}, map[string]any{"confirm": confirm})
	}
	return err
}
