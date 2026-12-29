import type {
  DeAdoptEligible,
  DeAdoptPlan,
  DeAdoptReport,
  ScanResult,
} from "./types";
export type { DeAdoptEligible, DeAdoptPlan, DeAdoptReport } from "./types";
import type { CleanupOrphansResponse } from "./lib/settings-api";

// fetchOrThrow is the shared API wrapper mirroring the legacy fetchOrThrow
// from servers.js. Backend handlers surface errors via the {error, code}
// JSON envelope (writeAPIError in the Go side) — not the success shape the
// UI expects. Without the response-shape guard, callers that iterate the
// parsed body would treat the truthy envelope object as iterable and throw
// inside render logic, leaving the screen blank. Require resp.ok AND the
// declared top-level shape before trusting the payload.
export async function fetchOrThrow<T>(
  path: string,
  expect: "array" | "object",
  init?: RequestInit,
): Promise<T> {
  const resp = await fetch(path, init);
  let data: unknown = null;
  try {
    data = await resp.json();
  } catch {
    // Non-JSON body left as null; handled below.
  }
  if (!resp.ok) {
    const msg = (data as { error?: string } | null)?.error ?? resp.statusText ?? "unknown";
    throw new Error(`${path}: ${msg}`);
  }
  if (expect === "array" && !Array.isArray(data)) {
    throw new Error(`${path}: expected array, got ${typeof data}`);
  }
  if (
    expect === "object" &&
    (data === null || typeof data !== "object" || Array.isArray(data))
  ) {
    throw new Error(
      `${path}: expected object, got ${Array.isArray(data) ? "array" : typeof data}`,
    );
  }
  return data as T;
}

// HubHealth is the honest state of the gate-ON hub-aggregate listener
// (Phase-0 item 1). `degraded` means the Dashboard should show a health banner;
// `needs-reconcile` is degraded but still serving on its new address.
export interface HubHealth {
  state: "healthy" | "recovering" | "needs-reconcile" | "down";
  operator_action?: string;
  degraded: boolean;
}

export async function getHubHealth(): Promise<HubHealth> {
  return fetchOrThrow<HubHealth>("/api/hub/health", "object");
}

export interface APIError extends Error {
  code?: string;
  status: number;
  body: unknown;
}

export interface ClientEntryRemovalResult {
  operation: "remove-client-entry";
  server: string;
  client: string;
  outcome: "removed" | "absent" | "refused" | "failed" | "applied-unverified" | "rollback-conflict";
  effective_absent: boolean;
  code: string;
  receipt?: { version: 1; before_token: string; after_token: string; source_count: number };
}

export class ClientEntryRemovalError extends Error {
  constructor(message: string, readonly code: string, readonly status: number, readonly outcome?: string) {
    super(message);
    this.name = "ClientEntryRemovalError";
  }
}

export async function removeClientEntry(server: string, client: string, sourceToken: string): Promise<ClientEntryRemovalResult> {
  if (!server.trim() || !client.trim() || !sourceToken.trim()) {
    throw new ClientEntryRemovalError("Removal selection is incomplete. Refresh and select the entry again.", "REMOVAL_SELECTION_INVALID", 0);
  }
  const resp = await fetch("/api/client-entry/remove", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ apply: true, server, client, source_token: sourceToken }),
  });
  let body: unknown;
  try {
    body = await resp.json();
  } catch {
    throw new ClientEntryRemovalError(`Removal outcome was not confirmed (HTTP ${resp.status}). Refresh before retrying.`, "REMOVAL_RESPONSE_UNVERIFIED", resp.status);
  }
  const row = body !== null && typeof body === "object" && !Array.isArray(body)
    ? body as Record<string, unknown> : null;
  if (row?.operation !== "remove-client-entry" || row.server !== server || row.client !== client) {
    const code = typeof row?.code === "string" ? row.code : "REMOVAL_RESPONSE_UNVERIFIED";
    const detail = typeof row?.error === "string" ? row.error : "response did not confirm the selected entry";
    throw new ClientEntryRemovalError(`HTTP ${resp.status}: ${detail}. Refresh before retrying.`, code, resp.status);
  }
  const receipt = row.receipt !== null && typeof row.receipt === "object" && !Array.isArray(row.receipt)
    ? row.receipt as Record<string, unknown> : null;
  if (resp.status === 200 && (row.outcome === "removed" || row.outcome === "absent") &&
    row.effective_absent === true && row.code === "REMOVAL_SETTLED" && receipt?.version === 1 &&
    receipt.before_token === sourceToken && typeof receipt.after_token === "string" && receipt.after_token.trim().length > 0 &&
    Number.isSafeInteger(receipt.source_count) && (receipt.source_count as number) > 0) {
    return row as unknown as ClientEntryRemovalResult;
  }
  if (resp.status === 200) {
    throw new ClientEntryRemovalError("Removal outcome was not confirmed: invalid settled row or receipt. Refresh before retrying.", "REMOVAL_RESPONSE_UNVERIFIED", resp.status);
  }
  const code = typeof row.code === "string" ? row.code : "REMOVAL_RESPONSE_UNVERIFIED";
  const outcome = typeof row.outcome === "string" ? row.outcome : "unverified";
  throw new ClientEntryRemovalError(`${outcome} [${code}] (HTTP ${resp.status}). Refresh before retrying.`, code, resp.status, outcome);
}

function makeAPIError(status: number, code: string | undefined, message: string, body: unknown): APIError {
  const err = new Error(message) as APIError;
  err.code = code;
  err.status = status;
  err.body = body;
  return err;
}

// postDismiss sends the Migration screen's Unknown-group Dismiss action
// to the hub. Backend persistence lives in Task 2; GET /api/dismissed
// in Task 3. This
// is a thin wrapper so the screen code does not repeat fetch plumbing.
// Throws on non-204 responses with a descriptive message including the
// backend-provided error field when present.
export async function postDismiss(server: string): Promise<void> {
  const resp = await fetch("/api/dismiss", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ server }),
  });
  if (resp.status === 204) return;
  let body: { error?: string } | null = null;
  try {
    body = (await resp.json()) as { error?: string };
  } catch {
    // Non-JSON error body; fall through.
  }
  throw new Error(`/api/dismiss: ${body?.error ?? resp.statusText}`);
}

export async function deleteDismiss(server: string): Promise<void> {
  const resp = await fetch("/api/dismiss", {
    method: "DELETE",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ server }),
  });
  if (resp.status === 204) return;
  let body: { error?: string } | null = null;
  try {
    body = (await resp.json()) as { error?: string };
  } catch {
    // Non-JSON error body; fall through.
  }
  throw new Error(`/api/dismiss: ${body?.error ?? resp.statusText}`);
}

export interface AdoptRequest {
  entry: string;
  client: string;
  project_source_root?: string;
  project_source_preimage_token?: string;
  clients?: string[];
  name?: string;
  port?: number;
  symlink_consent?: AdoptSymlinkTarget[];
}

export interface AdoptSymlinkTarget {
  client: string;
  resolved_path: string;
}

export interface AdoptSignatureMismatch {
  Client: string;
  Reason: string;
}

export interface AdoptDisabledSameName {
  Client: string;
}

export interface AdoptPlan {
  EntryName: string;
  SourceClient: string;
  ManifestName: string;
  Port: number;
  AdoptClients: string[];
  AlsoPresent: string[];
  SignatureMismatches: AdoptSignatureMismatch[];
  DisabledSameName: AdoptDisabledSameName[];
  SecretRoutedKeys: string[];
  ManifestYAML: string;
  symlink_targets: AdoptSymlinkTarget[];
  project_source_preimage_token?: string;
}

export interface AdoptResult {
  name: string;
  port: number;
  adopt_clients?: string[];
  symlink_targets?: AdoptSymlinkTarget[];
}

export async function postAdoptPlan(req: AdoptRequest): Promise<AdoptPlan> {
  const plan = await postJSONObject<AdoptPlan>("/api/adopt/plan", req);
  return normalizeAdoptPlan(plan);
}

export async function postAdopt(req: AdoptRequest): Promise<AdoptResult> {
  return postJSONObject<AdoptResult>("/api/adopt", req);
}

export async function getDeAdoptEligible(
  server: string,
  signal?: AbortSignal,
): Promise<DeAdoptEligible> {
  const eligibility = await fetchOrThrow<DeAdoptEligible>(
    `/api/deadopt/eligible?server=${encodeURIComponent(server)}`,
    "object",
    { signal },
  );
  return {
    ...eligibility,
    gate_on_clients: eligibility.gate_on_clients ?? [],
  };
}

export async function getDeAdoptRecoverable(): Promise<string[]> {
  return fetchOrThrow<string[]>("/api/deadopt/recoverable", "array");
}

export async function postDeAdoptPlan(server: string): Promise<DeAdoptPlan> {
  const plan = await postJSONObject<DeAdoptPlan>("/api/deadopt/plan", { server });
  return {
    ...plan,
    AdoptClients: plan.AdoptClients ?? [],
    Clients: plan.Clients ?? [],
    Eligibility: {
      ...plan.Eligibility,
      GateOnClients: plan.Eligibility?.GateOnClients ?? [],
    },
  };
}

export async function postDeAdopt(
  server: string,
  acceptConflictClients: string[] = [],
): Promise<DeAdoptReport> {
  const report = await postJSONObject<DeAdoptReport>("/api/deadopt", {
    server,
    accept_conflict_clients: acceptConflictClients,
  });
  return {
    restored: report.restored ?? [],
    accepted: report.accepted ?? [],
    failed: report.failed ?? [],
  };
}

async function requestJSONObject<T>(path: string, init?: RequestInit): Promise<T> {
  const resp = await fetch(path, init);
  const data = await resp.json().catch(() => null);
  if (!resp.ok) {
    const envelope = data as { error?: string; code?: string } | null;
    const msg = envelope?.error ?? resp.statusText ?? "unknown";
    throw makeAPIError(resp.status, envelope?.code, `${path}: ${msg}`, data);
  }
  if (data === null || typeof data !== "object" || Array.isArray(data)) {
    throw new Error(`${path}: expected object, got ${Array.isArray(data) ? "array" : typeof data}`);
  }
  return data as T;
}

async function postJSONObject<T>(path: string, body: unknown): Promise<T> {
  return requestJSONObject<T>(path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

function normalizeAdoptPlan(plan: AdoptPlan): AdoptPlan {
  return {
    ...plan,
    AdoptClients: plan.AdoptClients ?? [],
    AlsoPresent: plan.AlsoPresent ?? [],
    SignatureMismatches: plan.SignatureMismatches ?? [],
    DisabledSameName: plan.DisabledSameName ?? [],
    SecretRoutedKeys: plan.SecretRoutedKeys ?? [],
    symlink_targets: plan.symlink_targets ?? [],
  };
}

// ManifestMutationResult carries the R4-2 (bot R4) restart signal a manifest
// create / edit returns. restartRequired is true when the durable manifest
// write committed but the live gate-ON hub's in-place republish failed, so
// /clients + /g are serving a stale snapshot until the operator restarts the
// hub. hubLive reports whether the gate-ON hub listener was live at mutation
// time so the caller can word the restart banner precisely. Both false on a
// gate-OFF host (nothing to refresh; the next bind re-reads manifests fresh).
export interface ManifestMutationResult {
  restartRequired: boolean;
  hubLive: boolean;
}

// ManifestCreateCommittedError means the manifest exists, but cleanup or lock
// release has not been confirmed. Callers must not repeat creation.
export class ManifestCreateCommittedError extends Error {
  constructor(message: string, readonly hash?: string) {
    super(message);
    this.name = "ManifestCreateCommittedError";
  }
}

export class ManifestCreateOutcomeUnknownError extends Error {
  constructor(cause?: unknown) {
    super("Creation could not be confirmed. Check whether the manifest exists before trying again.", { cause });
    this.name = "ManifestCreateOutcomeUnknownError";
  }
}

// Create owns the hash of the bytes it wrote. Older responses can lack a
// hash and require explicit recovery before a follow-up mutation.
export async function postManifestCreate(
  name: string,
  yaml: string,
): Promise<ManifestMutationResult & { hash?: string }> {
  let resp: Response;
  try {
    resp = await fetch("/api/manifest/create", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ name, yaml }),
    });
  } catch (err) {
    throw new ManifestCreateOutcomeUnknownError(err);
  }
  if (resp.ok) {
    // Tolerate a missing/empty body (older 204 backend or empty 200) by
    // defaulting both flags to false — a gate-OFF host's shape.
    const payload = (await resp.json().catch(() => null)) as {
      hash?: string;
      restart_required?: boolean;
      hub_live?: boolean;
    } | null;
    return {
      hash: typeof payload?.hash === "string" && payload.hash.trim() ? payload.hash : undefined,
      restartRequired: payload?.restart_required ?? false,
      hubLive: payload?.hub_live ?? false,
    };
  }
  type CreateFailure = { code?: string; error?: string; retryable?: boolean; hash?: string };
  let body: CreateFailure | null = null;
  try {
    body = (await resp.json()) as CreateFailure;
  } catch (err) {
    // Both a failed create and a committed create with unconfirmed cleanup
    // can return 500. A lost error body cannot distinguish these outcomes.
    if (resp.status >= 500) throw new ManifestCreateOutcomeUnknownError(err);
  }
  if (body?.code === "MANIFEST_CREATED_RELEASE_UNCONFIRMED" && body.retryable === false) {
    throw new ManifestCreateCommittedError(
      body.error || `Manifest "${name}" was created, but cleanup or lock release is unconfirmed.`,
      typeof body.hash === "string" && body.hash.trim() ? body.hash : undefined,
    );
  }
  if (resp.status >= 500 && body?.code !== "MANIFEST_CREATE_FAILED") {
    throw new ManifestCreateOutcomeUnknownError(new Error(body?.error ?? resp.statusText));
  }
  throw new Error(`/api/manifest/create: ${body?.error ?? resp.statusText}`);
}

// postManifestValidate returns the list of structural warnings produced by
// api.ManifestValidate. Empty array == valid. Throws on transport/HTTP error
// (not on validation warnings — those are normal return values).
export async function postManifestValidate(yaml: string): Promise<string[]> {
  const resp = await fetch("/api/manifest/validate", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ yaml }),
  });
  if (!resp.ok) {
    let body: { error?: string } | null = null;
    try {
      body = (await resp.json()) as { error?: string };
    } catch {
      // Non-JSON error body; fall through.
    }
    throw new Error(`/api/manifest/validate: ${body?.error ?? resp.statusText}`);
  }
  const payload = (await resp.json()) as { warnings?: string[] };
  return payload.warnings ?? [];
}

// ReadinessRequirement mirrors api.ReadinessRequirement (lowercase JSON tags).
// `optional` marks an ADVISORY requirement (a not-yet-set `secret:` ref) that
// does NOT block readiness; the GUI renders these as inline "set to enable"
// prompt fields at install rather than blockers.
export interface ReadinessRequirement {
  name: string;
  ok: boolean;
  optional?: boolean;
  reason?: string;
  fix?: string;
}

export interface ReadinessReport {
  server: string;
  ready: boolean;
  requirements: ReadinessRequirement[];
}

// getServerReadiness fetches the install-readiness report for a SAVED server by
// name (epic install-and-it-works, area 1). Each requirement carries a guided
// Fix so the GUI renders an actionable panel instead of a cryptic later
// HTTP-502 at the client.
export async function getServerReadiness(server: string): Promise<ReadinessReport> {
  return fetchOrThrow<ReadinessReport>(
    `/api/server/readiness?server=${encodeURIComponent(server)}`,
    "object",
  );
}

// checkDraftReadiness checks the readiness of a DRAFT manifest the Add/Edit-
// server screen is composing, BEFORE it is saved — so the panel updates live as
// the operator fills the form (incl. which `secret:` refs are still unset).
export async function checkDraftReadiness(
  yaml: string,
  opts: { mode?: "create" | "edit"; editName?: string } = {},
): Promise<ReadinessReport> {
  const body: { yaml: string; mode?: "create" | "edit"; edit_name?: string } = { yaml };
  if (opts.mode) body.mode = opts.mode;
  if (opts.editName) body.edit_name = opts.editName;
  return fetchOrThrow<ReadinessReport>("/api/server/readiness", "object", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

// getExtractManifest fetches the prefill YAML that populates AddServer's
// form when the user arrives via the A1 Migration Create-manifest button.
// Returns the raw YAML string. Throws on non-2xx with the backend error.
export async function getExtractManifest(client: string, server: string): Promise<string> {
  const url = `/api/extract-manifest?client=${encodeURIComponent(client)}&server=${encodeURIComponent(server)}`;
  const resp = await fetch(url);
  if (!resp.ok) {
    let body: { error?: string } | null = null;
    try {
      body = (await resp.json()) as { error?: string };
    } catch {
      // Non-JSON error body; fall through.
    }
    throw new Error(`/api/extract-manifest: ${body?.error ?? resp.statusText}`);
  }
  const payload = (await resp.json()) as { yaml?: string };
  return payload.yaml ?? "";
}

// CatalogManifestNotFoundError marks the 404 (membership-gate miss) branch
// of getCatalogManifest so the D2 cold re-enable Re-add flow can distinguish
// an HONEST no-match (the server is not in the embedded catalog) from a READ
// FAILURE (the lookup threw / 500'd). The two degrade to the same secret-safe
// blank seed but carry different honest copy: a read-failure must NOT claim
// "isn't in the catalog".
export class CatalogManifestNotFoundError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "CatalogManifestNotFoundError";
  }
}

// getCatalogManifest fetches the EMBED-ONLY manifest YAML for a shipped
// server from GET /api/catalog/manifest?name=. This is the single,
// secret-safe source the D2 cold re-enable Re-add flow uses: the shipped
// manifest's env carries `secret:`/`${env:}` placeholders, never a resolved
// literal. It is DISTINCT from getManifest (GET /api/manifest/get, the
// disk-only edit contract) precisely so the prefill can never echo a
// hand-planted disk manifest carrying a literal secret — the backend's
// membership gate excludes any disk-only name BEFORE the loader.
//
// Resolves to { yaml } on 200. Rejects with CatalogManifestNotFoundError on
// 404 (the name is not in the embedded catalog → the caller seeds name-only
// with the "isn't in the catalog" copy). Throws a plain Error on any other
// non-2xx (the caller degrades to the read-failure copy — membership unknown).
export async function getCatalogManifest(name: string): Promise<{ yaml: string }> {
  const resp = await fetch(`/api/catalog/manifest?name=${encodeURIComponent(name)}`);
  if (resp.status === 404) {
    throw new CatalogManifestNotFoundError(`/api/catalog/manifest: ${name} is not in the catalog`);
  }
  if (!resp.ok) {
    let body: { error?: string } | null = null;
    try {
      body = (await resp.json()) as { error?: string };
    } catch {
      // Non-JSON error body; fall through.
    }
    throw new Error(`/api/catalog/manifest: ${body?.error ?? resp.statusText}`);
  }
  const payload = (await resp.json()) as { yaml?: string };
  return { yaml: payload.yaml ?? "" };
}

// postInitClientConfig drives the Servers matrix "Initialize <client>"
// affordance (v0.4.5). Posts a JSON body naming the client adapter
// whose empty stub should be seeded. Resolves to the structured
// {client, path, created} record on success; rejects with an
// `InitClientConfigError` carrying the backend's structured
// {error, code, status} envelope on failure so the matrix banner
// can render the operational code (PARENT_MISSING / UNKNOWN_CLIENT
// / INIT_FAILED) alongside the human-readable message.
//
// The caller (ServersScreen) should refresh /api/scan after a
// successful resolve so the now-present file flips
// client_config_presence to "ok" and the matrix column becomes
// active without a manual reload.
export interface InitClientConfigResult {
  client: string;
  path: string;
  created: boolean;
}

// InitClientConfigError preserves the backend's `code` field and the
// HTTP status so the operator-visible banner can surface the
// operational error code. Deep-sec Lane B (PR #208) follow-up: a
// plain Error swallowed `code`, leaving the banner with only the
// free-form `error` string — operators reading docs that reference
// `PARENT_MISSING` / `INIT_FAILED` had no way to map a banner back
// to those codes.
export class InitClientConfigError extends Error {
  readonly code: string;
  readonly status: number;
  constructor(message: string, code: string, status: number) {
    super(message);
    this.name = "InitClientConfigError";
    this.code = code;
    this.status = status;
  }
}

export async function postInitClientConfig(client: string): Promise<InitClientConfigResult> {
  const resp = await fetch("/api/init-client-config", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ client }),
  });
  if (resp.ok) {
    return (await resp.json()) as InitClientConfigResult;
  }
  let body: { error?: string; code?: string } | null = null;
  try {
    body = (await resp.json()) as { error?: string; code?: string };
  } catch {
    // Non-JSON error body; fall through.
  }
  const message = body?.error ?? resp.statusText ?? "unknown";
  const code = body?.code ?? `HTTP_${resp.status}`;
  throw new InitClientConfigError(
    `/api/init-client-config [${code}]: ${message}`,
    code,
    resp.status,
  );
}

export interface LspRouterClientStatus {
  client: string;
  config_path: string;
  disabled: boolean;
  existing_entries?: string[];
  missing_entries?: string[];
}

interface LspRouterStatusResponse {
  clients?: LspRouterClientStatus[];
}

export async function listLspRouterClientStatuses(): Promise<LspRouterClientStatus[]> {
  const body = await fetchOrThrow<LspRouterStatusResponse>("/api/lsp-router/status", "object");
  return Array.isArray(body.clients) ? body.clients : [];
}

// ───────────────────────────────────────────────────────────────────
// A3 PR-2 — guided symlink-consent write. POST /api/resolve-symlink-and-write
// drives the Servers matrix "Resolve symlink → write to real target"
// affordance on a `config-error-symlink` cell. Two phases gated by `confirm`:
//   - resolveClientSymlink (confirm=false): resolve + pin the real target,
//     returns {resolvedTarget, pinnedRealPath, contentHash} for the modal.
//   - writeClientSymlink (confirm=true): carries the pinned path + hash back,
//     performs the consent write through the PR-1 entry. The pin the operator
//     SAW is re-verified server-side (a swap is caught), so the round-trip is
//     safe across the modal.
// On a non-symlink / strict-mode / repoint / drift the backend returns a typed
// {error, code} envelope (NOT_SYMLINK / WRITE_REFUSED / SYMLINK_REPOINTED /
// CONFIG_CHANGED), surfaced via SymlinkWriteError.code.
// ───────────────────────────────────────────────────────────────────

export interface ResolveSymlinkResult {
  client: string;
  original_path: string;
  resolved_target: string;
  pinned_real_path: string;
  content_hash: string;
  is_symlink: boolean;
}

export interface WriteSymlinkResult {
  client: string;
  original_path: string;
  written_path: string;
  written: boolean;
}

export class SymlinkWriteError extends Error {
  readonly code: string;
  readonly status: number;
  constructor(message: string, code: string, status: number) {
    super(message);
    this.name = "SymlinkWriteError";
    this.code = code;
    this.status = status;
  }
}

async function postResolveSymlink<T>(body: Record<string, unknown>): Promise<T> {
  const resp = await fetch("/api/resolve-symlink-and-write", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  if (resp.ok) {
    return (await resp.json()) as T;
  }
  let parsed: { error?: string; code?: string } | null = null;
  try {
    parsed = (await resp.json()) as { error?: string; code?: string };
  } catch {
    // Non-JSON error body; fall through.
  }
  const code = parsed?.code ?? `HTTP_${resp.status}`;
  const message = resp.status === 500 && code === "WRITE_REFUSED"
    ? "The symlink action was refused. Check the local Hub log for the exact cause; if strict mode is active, check the target directory permissions. Correct the cause, then retry this action."
    : parsed?.error ?? resp.statusText ?? "unknown";
  throw new SymlinkWriteError(
    `/api/resolve-symlink-and-write [${code}]: ${message}`,
    code,
    resp.status,
  );
}

// resolveClientSymlink runs the RESOLVE phase: it does NOT write. The returned
// pinned_real_path + content_hash must be echoed back into writeClientSymlink
// on operator confirm.
export async function resolveClientSymlink(client: string): Promise<ResolveSymlinkResult> {
  return postResolveSymlink<ResolveSymlinkResult>({ client, confirm: false });
}

// writeClientSymlink runs the WRITE phase with the pinned path + hash the
// operator confirmed. The server re-verifies the pin before writing.
export async function writeClientSymlink(
  client: string,
  pinnedRealPath: string,
  contentHash: string,
): Promise<WriteSymlinkResult> {
  return postResolveSymlink<WriteSymlinkResult>({
    client,
    confirm: true,
    pinned_real_path: pinnedRealPath,
    content_hash: contentHash,
  });
}

// ───────────────────────────────────────────────────────────────────
// Servers-matrix revamp (Task 4.3) — daemon env overlay + discovery
// refresh + respawn + workspace list. Thin wrappers around the v0.5.x
// /api/daemon/env, /api/discovery/refresh, /api/daemon/respawn, and
// /api/workspaces handlers landed in Task 4.2.
//
// Error-shape policy: every backend writes {error, code, status?} on
// non-2xx via writeAPIError (internal/gui/server.go) — we surface the
// `code` so callers can branch on QUARANTINED, UNKNOWN_TASK, etc.
// without grepping the human-readable error string.
// ───────────────────────────────────────────────────────────────────

// DaemonRespawnError preserves the backend's `code` field and the HTTP
// status so the EnvDrawer can distinguish QUARANTINED (409 — show
// "force?" affordance) from UNKNOWN_TASK (400 — no retry path) from
// SUPERVISOR_UNAVAILABLE (503 — transient, retry later) without
// reading the error string.
export class DaemonRespawnError extends Error {
  readonly code: string;
  readonly status: number;
  constructor(message: string, code: string, status: number) {
    super(message);
    this.name = "DaemonRespawnError";
    this.code = code;
    this.status = status;
  }
}

// applyDaemonEnv posts {task_name, env} to /api/daemon/env which writes
// a `source: operator` row into daemon-env-overrides.yaml. Does NOT
// trigger a respawn — the operator clicks Restart separately so they
// can review the merged-effective env first (per spec §"Apply env edit
// from GUI").
//
// Throws Error on non-2xx; the message embeds the backend's code so
// the EnvDrawer can show INVALID_KEY / INVALID_VALUE / UNKNOWN_TASK
// distinctly. Validation echoes the backend regex
// `^[A-Za-z_][A-Za-z0-9_]*$` — keys with hyphens, leading digits, or
// control chars must be rejected client-side before they hit the wire.
export interface ApplyDaemonEnvResult {
  task_name: string;
  changed_keys: string[];
}

export interface DaemonEnvRow {
  task_name: string;
  server: string;
  daemon: string;
  workspace?: string;
  port?: number;
  source?: string;
  env: Record<string, string>;
}

export interface DaemonEnvListResponse {
  daemons: DaemonEnvRow[];
}

export async function listDaemonEnv(taskName?: string): Promise<DaemonEnvListResponse> {
  const suffix = taskName ? `?task_name=${encodeURIComponent(taskName)}` : "";
  return fetchOrThrow<DaemonEnvListResponse>(`/api/daemon/env${suffix}`, "object");
}

export async function applyDaemonEnv(
  taskName: string,
  env: Record<string, string>,
): Promise<ApplyDaemonEnvResult> {
  const resp = await fetch("/api/daemon/env", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ task_name: taskName, env }),
  });
  if (resp.ok) {
    return (await resp.json()) as ApplyDaemonEnvResult;
  }
  let body: { error?: string; code?: string } | null = null;
  try {
    body = (await resp.json()) as { error?: string; code?: string };
  } catch {
    // Non-JSON error body; fall through.
  }
  const message = body?.error ?? resp.statusText ?? "unknown";
  const code = body?.code ?? `HTTP_${resp.status}`;
  throw new Error(`/api/daemon/env [${code}]: ${message}`);
}

// refreshDiscovery posts an empty body to /api/discovery/refresh which
// re-runs binary_discovery against every installed manifest and
// overwrites non-operator overlay rows (source:auto-discovery rows are
// replaced; source:operator rows are preserved per the
// daemon-env-overlay-skipped-operator-override event).
export interface RefreshDiscoveryResult {
  manifest_count: number;
}

export async function refreshDiscovery(): Promise<RefreshDiscoveryResult> {
  const resp = await fetch("/api/discovery/refresh", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: "{}",
  });
  if (resp.ok) {
    return (await resp.json()) as RefreshDiscoveryResult;
  }
  let body: { error?: string; code?: string } | null = null;
  try {
    body = (await resp.json()) as { error?: string; code?: string };
  } catch {
    // Non-JSON error body; fall through.
  }
  const message = body?.error ?? resp.statusText ?? "unknown";
  const code = body?.code ?? `HTTP_${resp.status}`;
  throw new Error(`/api/discovery/refresh [${code}]: ${message}`);
}

// respawnDaemon posts {task_name, force} to /api/daemon/respawn which
// dials the supervisor IPC `respawn` verb. The supervisor performs a
// graceful 5 s shutdown → force-kill on timeout → spawn-with-overlay
// pipeline. Returns the new spawn state on success.
//
// HTTP-status → DaemonRespawnError.code mapping (Task 4.2 daemon_env.go):
//   400 UNKNOWN_TASK | INVALID_ARGS    — typo / stale UI state
//   409 QUARANTINED                    — supervisor refused; user must
//                                        send force=true to override
//   503 RESPAWN_NOT_READY |            — supervisor not yet listening;
//       SUPERVISOR_UNAVAILABLE           transient, retry after a few s
//   500 RESPAWN_FAILED | IPC_FAILED    — supervisor saw the request but
//                                        spawn returned an error
export interface RespawnDaemonResult {
  task_name: string;
  force: boolean;
  state: string;
}

export async function respawnDaemon(
  taskName: string,
  force: boolean = false,
): Promise<RespawnDaemonResult> {
  const resp = await fetch("/api/daemon/respawn", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ task_name: taskName, force }),
  });
  if (resp.ok) {
    return (await resp.json()) as RespawnDaemonResult;
  }
  let body: { error?: string; code?: string } | null = null;
  try {
    body = (await resp.json()) as { error?: string; code?: string };
  } catch {
    // Non-JSON error body; fall through.
  }
  const message = body?.error ?? resp.statusText ?? "unknown";
  const code = body?.code ?? `HTTP_${resp.status}`;
  throw new DaemonRespawnError(
    `/api/daemon/respawn [${code}]: ${message}`,
    code,
    resp.status,
  );
}

export const DAEMON_RECOVER_ERROR_CODES = [
  "INVALID_ARGS",
  "RECOVER_CONFIRMATION_REQUIRED",
  "RECOVER_UNKNOWN_TASK",
  "RECOVER_REFUSED_PORT_OWNER",
  "RECOVER_RESPAWN_FAILED",
  "RECOVER_SUPERVISOR_UNAVAILABLE",
  "RECOVER_REQUEST_CANCELED",
  "RECOVER_BOUNDARY_PROBE_TIMEOUT",
  "RECOVER_RESPAWN_BUDGET_INSUFFICIENT",
  "RECOVER_STATE_READ_FAILED",
  // Termination WAS committed and the respawn was attempted; only the audit
  // record or its durable handoff could not be preserved. Never present it as a
  // retryable failure — the destructive step already ran.
  "RECOVER_AUDIT_DURABILITY_FAILED",
  "RECOVER_UNCLASSIFIED_FAILURE",
  "AUDIT_LOCK_ADAPTER_INIT_FAILED",
  "RECOVER_CORRELATION_INVALID",
  "RECOVER_BASELINE_STALE",
  "RECOVER_ATTEMPT_CONFLICT",
  "RECOVER_OCCURRENCE_CONSUMED",
  "RECOVER_OCCURRENCE_CAPACITY_EXCEEDED",
  "RECOVER_RECEIPT_IN_FLIGHT",
  "RECOVER_OUTCOME_UNCERTAIN",
  "RECOVER_ACK_PRECONDITION_REQUIRED",
  "RECOVER_ACK_PHYSICAL_STATE_CHANGED",
  "RECOVERY_OCCURRENCE_STORE_LOCK_STRANDED",
] as const;

export type DaemonRecoverErrorCode = (typeof DAEMON_RECOVER_ERROR_CODES)[number];

// isDaemonRecoverErrorCode narrows an APIError's optional `code` (typed `string
// | undefined` on the shared APIError) to the recover-route enum, so a consumer
// can switch over it with a compile-time exhaustiveness guard. It lives here,
// beside DAEMON_RECOVER_ERROR_CODES, so the list has exactly one owner: a code
// added to the array is automatically recognized by every consumer.
export function isDaemonRecoverErrorCode(code: string | undefined): code is DaemonRecoverErrorCode {
  return code !== undefined && (DAEMON_RECOVER_ERROR_CODES as readonly string[]).includes(code);
}

export const AUDIT_LOCK_RECEIPT_STATUSES = [
  "in_flight",
  "committed_success",
  "committed_error",
  "not_committed",
  "uncertain",
  "consumed",
] as const;

export const AUDIT_LOCK_AUTHORIZATIONS = ["none", "current_truth", "uncertain"] as const;

export const AUDIT_LOCK_TERMINATION_STATES = ["committed", "not_committed", "unknown"] as const;

export const PORT_OWNER_CHECKS = [
  "reaped",
  "already_exited",
  "termination_unconfirmed",
  "unbound",
  "tracked_child",
  "port_unresolvable",
  "probe_unavailable",
] as const;

export const PORT_WAIT_OUTCOMES = ["not_required", "released", "still_bound", "probe_unavailable"] as const;

export const AUDIT_HANDOFFS = ["not_required", "durable", "release_pending", "release_unconfirmed"] as const;

function isWireValue<T extends string>(values: readonly T[], value: string | undefined): value is T {
  return value !== undefined && (values as readonly string[]).includes(value);
}

export function isAuditLockReceiptStatus(value: string | undefined): value is AuditLockReceiptStatus {
  return isWireValue(AUDIT_LOCK_RECEIPT_STATUSES, value);
}

export function isAuditLockAuthorization(value: string | undefined): value is AuditLockAuthorization {
  return isWireValue(AUDIT_LOCK_AUTHORIZATIONS, value);
}

export function isAuditLockTerminationState(value: string | undefined): value is AuditLockTerminationState {
  return isWireValue(AUDIT_LOCK_TERMINATION_STATES, value);
}

export function isPortOwnerCheck(value: string | undefined): value is PortOwnerCheck {
  return isWireValue(PORT_OWNER_CHECKS, value);
}

export function isPortWaitOutcome(value: string | undefined): value is PortWaitOutcome {
  return isWireValue(PORT_WAIT_OUTCOMES, value);
}

export function isAuditHandoff(value: string | undefined): value is AuditHandoff {
  return isWireValue(AUDIT_HANDOFFS, value);
}

export interface DaemonRecoverCorrelation {
  attempt_id: string;
  occurrence_id: string;
  server_instance: string;
}

export type AuditLockState = "released" | "outstanding" | "stranded";
export type AuditLockReceiptStatus = (typeof AUDIT_LOCK_RECEIPT_STATUSES)[number];
export type AuditLockAuthorization = (typeof AUDIT_LOCK_AUTHORIZATIONS)[number];
export type AuditLockTerminationState = (typeof AUDIT_LOCK_TERMINATION_STATES)[number];
export type PortOwnerCheck = (typeof PORT_OWNER_CHECKS)[number];
export type PortWaitOutcome = (typeof PORT_WAIT_OUTCOMES)[number];
export type AuditHandoff = (typeof AUDIT_HANDOFFS)[number];

export interface AuditLockReceipt {
  attempt_id: string;
  occurrence_id: string;
  server_instance: string;
  task_name: string;
  status: AuditLockReceiptStatus;
  lock_authorization: AuditLockAuthorization;
  termination_commit_state: AuditLockTerminationState;
}

export interface AuditLockSnapshot {
  scope: "supervisor_events_log";
  server_instance: string;
  revision: number;
  state: AuditLockState;
  recovery_receipt: AuditLockReceipt | null;
  recovery_receipts: AuditLockReceipt[];
}

export interface AuditLockExpectedPhysical {
  server_instance: string;
  revision: number;
  state: "released";
}

export interface DaemonRecoverResponse {
  task_name: string;
  state: "respawn_accepted";
  reaped: boolean;
  port_owner_check: PortOwnerCheck;
  port_wait_outcome: PortWaitOutcome;
  // Warning field on a SUCCESS response: the audit row is durable, but the GUI
  // process may still hold the supervisor-events.log cross-process lock, which
  // blocks the supervisor and the install CLI. The recovery succeeded; surface
  // it as a warning, never as a retry.
  //
  // The two non-durable values have OPPOSITE remedies and must not be treated
  // alike:
  //   "release_pending"     — a background writer in the GUI still holds the
  //                           lock. TRANSIENT: it clears when that write
  //                           finishes, and it is the normal state of any
  //                           in-flight bounded emit. Remedy: wait.
  //   "release_unconfirmed" — releasing the lock FAILED. PERMANENT for this
  //                           process's lifetime. Remedy: restart mcphub.
  //   "not_required"        — no audit was staged, so the lock owner was never
  //                           read. Carries NO information about the lock and
  //                           must not clear a prior warning.
  audit_handoff: AuditHandoff;
  termination_committed: boolean;
  audit_lock: AuditLockSnapshot;
}

export interface DaemonRecoverInFlightResponse {
  state: "recovery_in_flight";
  audit_lock: AuditLockSnapshot;
}

export type DaemonRecoverResult =
  | DaemonRecoverResponse
  | DaemonRecoverInFlightResponse;

function newCanonicalUUIDv4(): string {
  const browserCrypto = globalThis.crypto;
  if (typeof browserCrypto?.randomUUID === "function") {
    return browserCrypto.randomUUID().toLowerCase();
  }
  if (typeof browserCrypto?.getRandomValues !== "function") {
    throw new Error("Web Crypto is unavailable; recovery was not started.");
  }
  const bytes = new Uint8Array(16);
  browserCrypto.getRandomValues(bytes);
  bytes[6] = (bytes[6]! & 0x0f) | 0x40;
  bytes[8] = (bytes[8]! & 0x3f) | 0x80;
  const hex = Array.from(bytes, (value) => value.toString(16).padStart(2, "0")).join("");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

export function newDaemonRecoverCorrelation(serverInstance: string): DaemonRecoverCorrelation {
  return {
    attempt_id: newCanonicalUUIDv4(),
    occurrence_id: newCanonicalUUIDv4(),
    server_instance: serverInstance,
  };
}

// A correlation is created once by the visible Dashboard action and retained by
// that caller. This helper never retries the destructive POST.
export async function postDaemonRecover(
  taskName: string,
  correlation: DaemonRecoverCorrelation,
): Promise<DaemonRecoverResult> {
  const result = await postJSONObject<DaemonRecoverResult>("/api/daemon/recover", {
    task_name: taskName,
    confirm: true,
    audit_lock_attempt: correlation,
  });
  if (result.state === "recovery_in_flight") return result;
  if (!isPortOwnerCheck(result.port_owner_check)) {
    throw new Error("invalid daemon recovery port_owner_check");
  }
  if (!isPortWaitOutcome(result.port_wait_outcome)) {
    throw new Error("invalid daemon recovery port_wait_outcome");
  }
  if (!isAuditHandoff(result.audit_handoff)) {
    throw new Error("invalid daemon recovery audit_handoff");
  }
  return result;
}

export async function getDaemonRecoverAuditLockState(
  correlation?: DaemonRecoverCorrelation,
  signal?: AbortSignal,
): Promise<AuditLockSnapshot> {
  let path = "/api/daemon/recover/audit-lock-state";
  if (correlation) {
    const query = new URLSearchParams({
      attempt_id: correlation.attempt_id,
      occurrence_id: correlation.occurrence_id,
      server_instance: correlation.server_instance,
    });
    path += `?${query.toString()}`;
  }
  return requestJSONObject<AuditLockSnapshot>(path, { signal });
}

export async function acknowledgeDaemonRecoverReceipt(
  correlation: DaemonRecoverCorrelation,
  expectedPhysical?: AuditLockExpectedPhysical,
): Promise<void> {
  const path = "/api/daemon/recover/audit-lock-receipt";
  const resp = await fetch(path, {
    method: "DELETE",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      ...correlation,
      acknowledge: true,
      ...(expectedPhysical ? { expected_physical: expectedPhysical } : {}),
    }),
  });
  if (resp.status === 204) return;
  const data = await resp.json().catch(() => null);
  const envelope = data as { error?: string; code?: string } | null;
  const message = envelope?.error ?? resp.statusText ?? "unknown";
  throw makeAPIError(resp.status, envelope?.code, `${path}: ${message}`, data);
}

// WorkspacePair mirrors the deduplicated (key, path) entries from the
// /api/workspaces top-level `workspaces` array. The selector renders
// these directly; the matrix uses them to scope LSP rows.
export interface WorkspacePair {
  workspace_key: string;
  workspace_path: string;
}

// WorkspaceEntryDTO mirrors one (key, language) tuple from the registry.
// Carries the LSP task_name so the Servers screen can match a registered
// LSP to the row it should populate (vs the always-rendered placeholder).
export interface WorkspaceEntryDTO {
  workspace_key: string;
  workspace_path: string;
  language: string;
  backend: string;
  port: number;
  task_name: string;
  client_entries?: Record<string, string>;
  lifecycle?: string;
  last_error?: string;
}

export interface WorkspacesResponse {
  workspaces: WorkspacePair[];
  entries: WorkspaceEntryDTO[];
}

export async function listWorkspaces(): Promise<WorkspacesResponse> {
  return fetchOrThrow<WorkspacesResponse>("/api/workspaces", "object");
}

export interface LspRegisterResponse {
  workspace: string;
  workspace_key: string;
  entries: WorkspaceEntryDTO[];
  warnings?: string[];
  results?: Array<{
    language: string;
    status: "ok" | "error";
    error?: string;
  }>;
  error?: string;
  code?: string;
}

export async function postLspRegister(
  workspacePath: string,
  language: string,
): Promise<LspRegisterResponse> {
  return fetchOrThrow<LspRegisterResponse>("/api/lsp/register", "object", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ workspace_path: workspacePath, language }),
  });
}

// ───────────────────────────────────────────────────────────────────
// Dashboard recovery actions (PR #222 ops UX gap)
// ───────────────────────────────────────────────────────────────────

// CleanupOrphansResult is the wire shape of POST /api/cleanup/orphans
// (gui.cleanupResponse). It is the SAME envelope as
// lib/settings-api.ts's CleanupOrphansResponse — both fetch wrappers
// (api.ts::cleanupOrphans() here, settings-api.ts::cleanupOrphans(apply)
// there) parse the identical `{orphans, killed, skipped}` body — so this
// is a single-owner re-export of that type rather than a second mirror
// that could drift (deep-review r2 P4 Fable-5). The import direction is
// safe: settings-api.ts imports only from ./settings-types, never from
// ./api, so no circular import. `orphans` therefore carries the
// OrphanProcess mirror of the Go producer api.OrphanProcess
// (internal/api/cleanup.go): wire fields `server`/`cmdline_display`/
// `age_sec` (`Cmdline` is `json:"-"`), NOT the old divergent inline
// `name`/`cmdline`/`matched_server`/`age_seconds` shape.
export type CleanupOrphansResult = CleanupOrphansResponse;

// cleanupOrphans posts to /api/cleanup/orphans with `apply: true`
// (kill mode). Returns the per-process kill outcome list so the UI
// can surface "killed N orphans" feedback.
export async function cleanupOrphans(): Promise<CleanupOrphansResult> {
  const resp = await fetch("/api/cleanup/orphans", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ apply: true }),
  });
  if (!resp.ok) {
    let body: { error?: string; code?: string } | null = null;
    try {
      body = (await resp.json()) as { error?: string; code?: string };
    } catch {
      // non-JSON
    }
    const msg = body?.error ?? resp.statusText ?? "unknown";
    const code = body?.code ?? `HTTP_${resp.status}`;
    throw new Error(`/api/cleanup/orphans [${code}]: ${msg}`);
  }
  return (await resp.json()) as CleanupOrphansResult;
}

export type SupervisorRestartOutcome = "restarted" | "pending" | "refused" | "failed";

export interface SupervisorRestartGeneration {
  pid: number;
  started_at: string;
}

// SupervisorRestartResult mirrors the actual additive gui supervisor restart
// DTO. Optional completion fields keep older responses representable; the
// shared projection below treats those responses as unconfirmed.
export interface SupervisorRestartResult {
  killed_pid: number;
  killed: boolean;
  spawned_pid: number;
  spawned: boolean;
  per_step_error?: Record<string, string>;
  outcome?: SupervisorRestartOutcome;
  ready?: boolean;
  original_generation?: SupervisorRestartGeneration;
  selected_generation?: SupervisorRestartGeneration;
  original_settled?: boolean;
  phase?: string;
  transfer_committed?: boolean;
  transferred?: boolean;
  original_child_disposition?: string;
  namespace_disposition?: string;
  code?: string;
}

export interface SupervisorRestartFeedback {
  kind: "ok" | "error";
  text: string;
}

// This is the one presentation projection used by both restart screens. The
// backend owns native completion qualification; the UI trusts only its known
// positive outcome with explicit readiness and no acquired safe failures.
export function projectSupervisorRestartFeedback(
  result: SupervisorRestartResult,
): SupervisorRestartFeedback {
  const stepErrors = Object.entries(result.per_step_error ?? {}).filter(
    ([, message]) => message.trim().length > 0,
  );
  const code = result.code || null;
  const confirmed = result.outcome === "restarted"
    && result.ready === true
    && code === null
    && stepErrors.length === 0;

  const outcomeLabel = result.outcome === "pending"
    ? "Supervisor restart is pending."
    : result.outcome === "refused"
      ? "Supervisor restart was refused."
      : result.outcome === "failed"
        ? "Supervisor restart failed."
        : result.outcome === "restarted"
          ? confirmed
            ? "Supervisor restart confirmed."
            : "Supervisor restart could not be confirmed."
          : "Supervisor restart outcome is unconfirmed.";

  const effects: string[] = [];
  if (result.killed) effects.push(`killed PID ${result.killed_pid}`);
  if (result.spawned) effects.push(`spawned PID ${result.spawned_pid}`);
  if (effects.length === 0) effects.push("no process effect reported");
  const details = [
    code ? `Code: ${code}` : null,
    ...stepErrors.map(([step, message]) => `${step}: ${message}`),
  ].filter((detail): detail is string => detail !== null);
  return {
    kind: confirmed ? "ok" : "error",
    text: [outcomeLabel, effects.join(", "), ...details].join(" "),
  };
}

// restartSupervisor posts to /api/supervisor/restart and preserves the
// producer's lifecycle facts. Older responses without outcome/readiness
// remain representable but are shown as unconfirmed by the shared projection.
export async function restartSupervisor(): Promise<SupervisorRestartResult> {
  const resp = await fetch("/api/supervisor/restart", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
  });
  if (!resp.ok) {
    let body: { code?: string } | null = null;
    try {
      body = (await resp.json()) as { code?: string };
    } catch {
      // non-JSON
    }
    const code = typeof body?.code === "string" ? body.code : `HTTP_${resp.status}`;
    throw new Error(`/api/supervisor/restart [${code}]: HTTP ${resp.status}`);
  }
  let result: unknown;
  try {
    result = await resp.json();
  } catch (cause) {
    const error = new Error("/api/supervisor/restart [INVALID_JSON]: response was not valid JSON");
    (error as Error & { cause?: unknown }).cause = cause;
    throw error;
  }
  if (result === null || typeof result !== "object" || Array.isArray(result)) {
    throw new Error("/api/supervisor/restart [INVALID_RESPONSE]: expected a JSON object");
  }
  return result as SupervisorRestartResult;
}

// GuiRestartResult mirrors gui.guiSelfRestartResponse: the outcome of
// the GUI self-restart handoff. `restarting: true` means the replacement
// `mcphub gui` child was spawned and the current process is about to exit
// to hand off the single-instance lock. Same-port restarts reconnect natively;
// port changes are observed separately through gui-restart-progress.
// `spawned: false` + `spawn_error` means the child did NOT launch and the
// current GUI keeps running, so the operator sees the error rather than
// losing the GUI.
export interface GuiRestartResult {
  spawned: boolean;
  spawned_pid: number;
  spawn_error?: string;
  restarting: boolean;
  handoff_id?: string;
  generation?: string;
  phase?: "in-progress";
  old_port?: number;
  target_port?: number;
}

export type GuiRestartProgressPhase = "in-progress" | "reserved" | "committed" | "interrupted";

export type GuiRestartDegradeReasonCode =
  | "gui-restart-interrupted-free-flock"
  | "gui-restart-interrupted-marker-write-failed"
  | "gui-restart-live-holder-wedged";

export type GuiRestartOperatorAction = "mcphub gui" | "mcphub gui --force --kill";

export interface GuiRestartProgress {
  handoff_id?: string;
  generation?: string;
  phase: GuiRestartProgressPhase;
  old_port?: number;
  new_port?: number;
  target_port?: number;
  same_port?: boolean;
  reason_code?: GuiRestartDegradeReasonCode;
  operator_action?: GuiRestartOperatorAction;
}

export interface GuiRestartNavigation {
  currentPort: number;
  assign: (target: string) => void;
  waitUntilReady?: (target: string, signal?: AbortSignal) => Promise<boolean>;
  signal?: AbortSignal;
}

const guiRestartReadinessAttempts = 20;
const guiRestartReadinessAttemptTimeoutMs = 500;
const guiRestartReadinessRetryDelayMs = 250;

function loadGuiRestartReadinessImage(src: string, signal?: AbortSignal): Promise<boolean> {
  return new Promise((resolve) => {
    if (signal?.aborted || typeof Image === "undefined") {
      resolve(false);
      return;
    }

    const image = new Image();
    let settled = false;
    let timeout: ReturnType<typeof setTimeout> | undefined;

    const finish = (ready: boolean): void => {
      if (settled) return;
      settled = true;
      if (timeout !== undefined) clearTimeout(timeout);
      signal?.removeEventListener("abort", onAbort);
      image.onload = null;
      image.onerror = null;
      if (!ready) {
        try {
          image.src = "data:,";
        } catch {
          // The probe is already settled; a browser-specific cancellation
          // failure must not escape the best-effort readiness path.
        }
      }
      resolve(ready);
    };
    const onAbort = (): void => finish(false);

    image.onload = () => finish(true);
    image.onerror = () => finish(false);
    signal?.addEventListener("abort", onAbort, { once: true });
    timeout = setTimeout(() => finish(false), guiRestartReadinessAttemptTimeoutMs);
    try {
      image.src = src;
    } catch {
      finish(false);
    }
  });
}

function waitForGuiRestartRetry(signal?: AbortSignal): Promise<boolean> {
  if (signal?.aborted) return Promise.resolve(false);
  return new Promise((resolve) => {
    const timeout = setTimeout(() => {
      signal?.removeEventListener("abort", onAbort);
      resolve(true);
    }, guiRestartReadinessRetryDelayMs);
    const onAbort = (): void => {
      clearTimeout(timeout);
      signal?.removeEventListener("abort", onAbort);
      resolve(false);
    };
    signal?.addEventListener("abort", onAbort, { once: true });
  });
}

async function waitUntilGuiRestartReady(target: string, signal?: AbortSignal): Promise<boolean> {
  try {
    const favicon = new URL("/favicon.ico", target);
    const pollID = Date.now();
    for (let attempt = 0; attempt < guiRestartReadinessAttempts; attempt += 1) {
      if (signal?.aborted) return false;
      favicon.searchParams.set("gui-restart-ready", `${pollID}-${attempt}`);
      if (await loadGuiRestartReadinessImage(favicon.href, signal)) return true;
      if (
        attempt + 1 < guiRestartReadinessAttempts &&
        !(await waitForGuiRestartRetry(signal))
      ) {
        return false;
      }
    }
  } catch {
    // Readiness is best-effort; malformed targets and browser image failures
    // leave the still-live old-port page in place.
  }
  return false;
}

export const GUI_RESTART_INTERRUPTED_MESSAGE = "GUI restart interrupted; run `mcphub gui`.";
export const GUI_RESTART_LIVE_HOLDER_MESSAGE =
  "GUI restart interrupted: a GUI process still holds the single-instance lock; run `mcphub gui --force --kill`.";

const guiRestartProgressPhases = new Set<GuiRestartProgressPhase>([
  "in-progress",
  "reserved",
  "committed",
  "interrupted",
]);
const guiRestartDegradeReasonCodes = new Set<GuiRestartDegradeReasonCode>([
  "gui-restart-interrupted-free-flock",
  "gui-restart-interrupted-marker-write-failed",
  "gui-restart-live-holder-wedged",
]);
const guiRestartOperatorActions = new Set<GuiRestartOperatorAction>([
  "mcphub gui",
  "mcphub gui --force --kill",
]);

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function validPort(value: unknown): number | undefined {
  return typeof value === "number" && Number.isInteger(value) && value >= 1 && value <= 65535
    ? value
    : undefined;
}

function parseGuiRestartProgressEvent(event: MessageEvent): GuiRestartProgress | null {
  let value: unknown;
  try {
    value = JSON.parse(String(event.data));
  } catch {
    return null;
  }
  if (!isRecord(value) || typeof value.phase !== "string" || !guiRestartProgressPhases.has(value.phase as GuiRestartProgressPhase)) {
    return null;
  }

  const progress: GuiRestartProgress = { phase: value.phase as GuiRestartProgressPhase };
  if (typeof value.handoff_id === "string") progress.handoff_id = value.handoff_id;
  if (typeof value.generation === "string") progress.generation = value.generation;
  const oldPort = validPort(value.old_port);
  const newPort = validPort(value.new_port);
  const targetPort = validPort(value.target_port);
  if (oldPort !== undefined) progress.old_port = oldPort;
  if (newPort !== undefined) progress.new_port = newPort;
  if (targetPort !== undefined) progress.target_port = targetPort;
  if (typeof value.same_port === "boolean") progress.same_port = value.same_port;
  if (typeof value.reason_code === "string" && guiRestartDegradeReasonCodes.has(value.reason_code as GuiRestartDegradeReasonCode)) {
    progress.reason_code = value.reason_code as GuiRestartDegradeReasonCode;
  }
  if (typeof value.operator_action === "string" && guiRestartOperatorActions.has(value.operator_action as GuiRestartOperatorAction)) {
    progress.operator_action = value.operator_action as GuiRestartOperatorAction;
  }
  return progress;
}

function currentGuiPort(): number {
  const explicit = Number(window.location.port);
  if (Number.isInteger(explicit) && explicit >= 1 && explicit <= 65535) return explicit;
  return window.location.protocol === "https:" ? 443 : 80;
}

// consumeGuiRestartProgressEvent is the single browser-side owner of restart
// progress parsing and port-change navigation. Navigation is deliberately
// best-effort: a matching reserved/new_port event on the still-alive old-port
// stream starts a bounded favicon poll. Standby serves no favicon, so navigation
// waits for the activated full GUI without inferring that the child committed.
export function consumeGuiRestartProgressEvent(
  event: MessageEvent,
  navigation: GuiRestartNavigation = {
    currentPort: currentGuiPort(),
    assign: (target) => window.location.assign(target),
    waitUntilReady: waitUntilGuiRestartReady,
  },
): GuiRestartProgress | null {
  const progress = parseGuiRestartProgressEvent(event);
  if (progress === null || progress.phase !== "reserved") return progress;

  const targetPort = progress.new_port ?? progress.target_port;
  if (
    progress.old_port === undefined ||
    targetPort === undefined ||
    progress.same_port === true ||
    progress.old_port !== navigation.currentPort ||
    targetPort === progress.old_port
  ) {
    return progress;
  }

  const target = `http://127.0.0.1:${targetPort}/`;
  const waitUntilReady = navigation.waitUntilReady ?? waitUntilGuiRestartReady;
  void (async () => {
    try {
      if (!(await waitUntilReady(target, navigation.signal)) || navigation.signal?.aborted) return;
      navigation.assign(target);
    } catch {
      // The old-port grace stream and readiness probe are opportunistic. Keep
      // the progress UI alive when probing exhausts or navigation is blocked.
    }
  })();
  return progress;
}

// guiRestartDegradeMessage returns only literals selected by registered
// reason/action enum pairs. Persisted or otherwise arbitrary command text is
// never rendered into the GUI.
export function guiRestartDegradeMessage(progress: GuiRestartProgress): string | null {
  if (
    (progress.reason_code === "gui-restart-interrupted-free-flock" ||
      progress.reason_code === "gui-restart-interrupted-marker-write-failed") &&
    progress.operator_action === "mcphub gui"
  ) {
    return GUI_RESTART_INTERRUPTED_MESSAGE;
  }
  if (
    progress.reason_code === "gui-restart-live-holder-wedged" &&
    progress.operator_action === "mcphub gui --force --kill"
  ) {
    return GUI_RESTART_LIVE_HOLDER_MESSAGE;
  }
  return null;
}

// restartGui posts to /api/gui/restart. On success the backend spawns a
// replacement GUI process and then exits the current one to release the
// single-instance lock, so the HTTP response may be the LAST byte this
// listener sends before the connection drops — callers must treat a
// post-200 fetch/network error as the expected handoff, not a failure.
export async function restartGui(): Promise<GuiRestartResult> {
  const resp = await fetch("/api/gui/restart", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
  });
  if (!resp.ok) {
    let body: { error?: string; code?: string } | null = null;
    try {
      body = (await resp.json()) as { error?: string; code?: string };
    } catch {
      // non-JSON
    }
    const msg = body?.error ?? resp.statusText ?? "unknown";
    const code = body?.code ?? `HTTP_${resp.status}`;
    throw new Error(`/api/gui/restart [${code}]: ${msg}`);
  }
  return (await resp.json()) as GuiRestartResult;
}

// ManifestHashMismatchError marks the stale-file-detection branch so
// the AddServer edit flow can show the [Reload]/[Force Save] banner
// instead of a generic error toast.
export class ManifestHashMismatchError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "ManifestHashMismatchError";
  }
}

// getManifestView reads the server specification for a read-only preview.
export async function getManifestView(name: string): Promise<{ yaml: string }> {
  const path = `/api/manifest/view?name=${encodeURIComponent(name)}`;
  const payload = await fetchOrThrow<{ yaml?: unknown }>(path, "object");
  if (typeof payload.yaml !== "string") {
    throw new Error(`${path}: expected string yaml`);
  }
  return { yaml: payload.yaml };
}

// getManifest reads the named manifest from disk and returns the YAML
// together with the SHA-256 content hash. The hash is stored in form
// state at Load and passed back to postManifestEdit as expected_hash.
export async function getManifest(name: string): Promise<{ yaml: string; hash: string }> {
  const resp = await fetch(`/api/manifest/get?name=${encodeURIComponent(name)}`);
  if (!resp.ok) {
    let body: { error?: string; code?: string } | null = null;
    try {
      body = (await resp.json()) as { error?: string; code?: string };
    } catch {
      // Non-JSON error body; fall through.
    }
    throw makeAPIError(
      resp.status, body?.code, `/api/manifest/get: ${body?.error ?? resp.statusText}`, body ?? {},
    );
  }
  const payload = (await resp.json()) as { yaml?: string; hash?: string };
  return { yaml: payload.yaml ?? "", hash: payload.hash ?? "" };
}

// postManifestEdit overwrites an existing manifest. expectedHash is the
// hash returned by getManifest at Load time; the backend rejects the
// write with 409 if the on-disk hash has since changed (external edit).
// Pass expectedHash === "" to skip the concurrency check (Force Save
// re-read path).
//
// Appendix P1-3 override: returns the new hash from the 200 response so
// runSave can refresh loadedHash atomically without a separate GET
// round-trip. Rejects 200 responses missing a non-empty hash (R3 safety:
// an empty hash would silently downgrade the next save's
// optimistic-concurrency check).
export async function postManifestEdit(
  name: string,
  yaml: string,
  expectedHash: string,
): Promise<{ hash: string } & ManifestMutationResult> {
  const resp = await fetch("/api/manifest/edit", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ name, yaml, expected_hash: expectedHash }),
  });
  if (resp.ok) {
    const payload = (await resp.json()) as {
      hash?: string;
      restart_required?: boolean;
      hub_live?: boolean;
    };
    // R3 correction: reject malformed success (empty/missing hash).
    // An empty returned hash would become loadedHash, and the next
    // edit call would send expected_hash="" — which the backend treats
    // as "skip optimistic concurrency". That silently drops stale
    // detection. Reject 200 without a non-empty hash.
    if (!payload.hash) {
      throw new Error("/api/manifest/edit: success response missing hash field");
    }
    // R4-2: also carry the restart signal so a gate-ON in-place republish
    // failure surfaces a "restart hub to apply" banner.
    return {
      hash: payload.hash,
      restartRequired: payload.restart_required ?? false,
      hubLive: payload.hub_live ?? false,
    };
  }
  let body: { error?: string; code?: string } | null = null;
  try {
    body = (await resp.json()) as { error?: string; code?: string };
  } catch {
    // Non-JSON error body; fall through.
  }
  if (resp.status === 409 && body?.code === "MANIFEST_HASH_MISMATCH") {
    throw new ManifestHashMismatchError(body.error ?? "hash mismatch");
  }
  const msg = body?.error ?? resp.statusText ?? `HTTP ${resp.status}`;
  const codeTag = body?.code ? ` [${body.code}]` : "";
  throw makeAPIError(resp.status, body?.code, `/api/manifest/edit${codeTag}: ${msg}`, body ?? {});
}

// ───────────────────────────────────────────────────────────────────
// LSP trusted roots (Settings → Trusted Roots, PR #272 follow-up)
//
// Thin wrappers around /api/lsp/trusted-roots (GET/POST/DELETE). The
// store is the authorization boundary the GUI LSP router consults
// before first-touch auto-register; this lets the operator view / add /
// remove operator-config roots in the GUI instead of hand-editing
// <state-dir>/lsp-trusted-roots.json. Every method returns the fresh
// list so the caller can re-render without a follow-up GET.
// ───────────────────────────────────────────────────────────────────

export interface TrustedRootsResponse {
  roots: string[];
  path: string;
}

// normalizeTrustedRoots guarantees a non-null `roots` array and a string
// `path` regardless of what the wire carried. The production backend
// always sends both, but a defensive normalize keeps the UI from
// crashing on an older/partial body (consistent with fetchOrThrow's
// shape-guard philosophy).
function normalizeTrustedRoots(raw: Partial<TrustedRootsResponse>): TrustedRootsResponse {
  return {
    roots: Array.isArray(raw.roots) ? raw.roots : [],
    path: typeof raw.path === "string" ? raw.path : "",
  };
}

// getTrustedRoots reads the current operator-config trusted roots. An
// absent store yields an empty `roots` array (the backend maps a missing
// file to empty), so the empty-state render is the normal first-run path.
export async function getTrustedRoots(): Promise<TrustedRootsResponse> {
  return normalizeTrustedRoots(
    await fetchOrThrow<Partial<TrustedRootsResponse>>("/api/lsp/trusted-roots", "object"),
  );
}

// addTrustedRoot blesses `root` as a trusted root (POST). The backend
// rejects empty / relative paths with 400; the message embeds the
// backend code (LSP_TRUSTED_ROOTS_NOT_ABSOLUTE / _INVALID) so the
// caller can surface a precise validation error. Resolves to the
// refreshed list on success.
export async function addTrustedRoot(root: string): Promise<TrustedRootsResponse> {
  return normalizeTrustedRoots(
    await fetchOrThrow<Partial<TrustedRootsResponse>>("/api/lsp/trusted-roots", "object", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ root }),
    }),
  );
}

// removeTrustedRoot un-trusts `root` (DELETE). Removing an absent root
// is an idempotent no-op success server-side. Resolves to the refreshed
// list on success.
export async function removeTrustedRoot(root: string): Promise<TrustedRootsResponse> {
  return normalizeTrustedRoots(
    await fetchOrThrow<Partial<TrustedRootsResponse>>("/api/lsp/trusted-roots", "object", {
      method: "DELETE",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ root }),
    }),
  );
}

// ───────────────────────────────────────────────────────────────────
// Default-install client set override (Settings → Clients panel)
//
// Thin wrappers around /api/client-install-prefs (GET/POST). The override
// lets the operator pick which clients are in the default-install set (the
// compile-time {claude-code, codex-cli} set plus opt-ins) without
// CLI flags; the chosen set is persisted to gui-preferences.yaml and becomes
// the effective default for installs that do not name an explicit --clients
// target. Both methods return the fresh snapshot so the caller re-renders
// without a follow-up GET.
// ───────────────────────────────────────────────────────────────────

export interface ClientInstallPrefRow {
  name: string;
  // True when the compile-time registry marks this client default-install
  // (the canonical {claude-code, codex-cli} set; cursor is opt-in).
  compile_default: boolean;
  // True when this client is in the currently-effective default-install set.
  selected: boolean;
}

export interface ClientInstallPrefsResponse {
  clients: ClientInstallPrefRow[];
  // True when an explicit operator override is persisted (vs. the
  // compile-time default-set fallback).
  override_active: boolean;
}

// normalizeClientInstallPrefs guarantees a non-null `clients` array and a
// boolean `override_active` regardless of what the wire carried — defensive
// against an older/partial backend body (consistent with
// normalizeTrustedRoots' philosophy).
function normalizeClientInstallPrefs(
  raw: Partial<ClientInstallPrefsResponse>,
): ClientInstallPrefsResponse {
  return {
    clients: Array.isArray(raw.clients)
      ? raw.clients.map((c) => ({
          name: typeof c?.name === "string" ? c.name : "",
          compile_default: c?.compile_default === true,
          selected: c?.selected === true,
        }))
      : [],
    override_active: raw.override_active === true,
  };
}

// getClientInstallPrefs reads the current default-install client set. An
// absent gui-preferences.yaml yields the compile-time default set
// ({claude-code, codex-cli}) selected with override_active=false — the normal
// first-run path.
export async function getClientInstallPrefs(): Promise<ClientInstallPrefsResponse> {
  return normalizeClientInstallPrefs(
    await fetchOrThrow<Partial<ClientInstallPrefsResponse>>("/api/client-install-prefs", "object"),
  );
}

// setClientInstallPrefs persists `clients` as the default-install set (POST).
// The backend rejects an empty set or an unknown client name with 400; the
// message embeds the backend code (CLIENT_INSTALL_PREFS_INVALID) so the
// caller can surface a precise validation error. Resolves to the refreshed
// snapshot on success.
export async function setClientInstallPrefs(
  clients: string[],
): Promise<ClientInstallPrefsResponse> {
  return normalizeClientInstallPrefs(
    await fetchOrThrow<Partial<ClientInstallPrefsResponse>>("/api/client-install-prefs", "object", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ clients }),
    }),
  );
}

// Path validation for the Settings "Browse…" affordance (TypePath fields
// such as appearance.default_home once it is wired).
//
// The GUI is a browser UI served by a headless HTTP server; the actual UI
// is a separate Chrome --app window. A native OS folder dialog spawned
// from the server process surfaces unreliably (no parent-window
// relationship to the browser, would block a request goroutine), so the
// Browse affordance is a plain path text field with live exists/is-dir
// feedback driven by GET /api/path/validate. This wrapper hits that
// read-only endpoint. A non-existent path is a NORMAL result
// (exists:false), not a thrown error — the operator is mid-typing.
// ───────────────────────────────────────────────────────────────────

export interface PathValidateResult {
  path: string;
  exists: boolean;
  is_dir: boolean;
  // Set only when the path could not be checked for a reason OTHER than
  // "does not exist" (e.g. permission denied). A plain not-found leaves
  // this empty.
  error?: string;
}

// validatePath GETs /api/path/validate?path=<p>. Resolves to the
// {exists, is_dir} record for any syntactically-valid path (including
// non-existent ones). Rejects (throws) only on a transport/HTTP error
// such as 400 PATH_REQUIRED / PATH_INVALID (empty or control-char path)
// — the caller should debounce input so these are rare — surfacing the
// backend {error, code} envelope.
export async function validatePath(path: string): Promise<PathValidateResult> {
  const resp = await fetch(`/api/path/validate?path=${encodeURIComponent(path)}`);
  if (!resp.ok) {
    let body: { error?: string; code?: string } | null = null;
    try {
      body = (await resp.json()) as { error?: string; code?: string };
    } catch {
      // Non-JSON error body; fall through.
    }
    const msg = body?.error ?? resp.statusText ?? "unknown";
    const code = body?.code ?? `HTTP_${resp.status}`;
    throw new Error(`/api/path/validate [${code}]: ${msg}`);
  }
  const body = (await resp.json()) as Partial<PathValidateResult>;
  return {
    path: typeof body.path === "string" ? body.path : path,
    exists: body.exists === true,
    is_dir: body.is_dir === true,
    error: typeof body.error === "string" ? body.error : undefined,
  };
}

// ───────────────────────────────────────────────────────────────────
// Marketplace one-click install (roadmap §B #1, frontend slice S3)
//
// POST /api/marketplace/install drives the Store "one-click install" UI.
// It is intentionally a hand-rolled fetch (not fetchOrThrow) because the
// success and conflict shapes differ across HTTP statuses the UI must
// branch on, and fetchOrThrow's single-shape guard would collapse them:
//
//   mode "hub":    201 { name, port, mode } on success;
//                  409 { error_code:"NAME_CONFLICT", suggested_name } on a
//                      name collision (the UI offers a one-click retry under
//                      suggested_name).
//   mode "direct": 200 { clients_updated, clients_failed:[], mode } all-ok;
//                  207 { clients_updated, clients_failed:[{client,error}],
//                      mode } partial (some client writes failed).
//
// The handler is requireSameOrigin-guarded like the other mutating /api/*
// routes; the fetch below is same-origin (relative path, default credentials)
// so it satisfies the guard exactly as the other POST helpers do.
// ───────────────────────────────────────────────────────────────────

// MarketplaceInstallMode is the two-tier install lane. "hub" registers a
// shared hub daemon every client routes to (the process-tail-compression
// path, valid for every transport). "direct" writes the remote URL straight
// into the chosen client configs with no hub daemon — http transport only.
export type MarketplaceInstallMode = "hub" | "direct";

// MarketplaceInstallRequest is the POST body. name/port are optional hub-mode
// overrides (name carries the suggested-name retry); clients is the required
// direct-mode target list.
export interface MarketplaceInstallRequest {
  id: string;
  mode: MarketplaceInstallMode;
  name?: string;
  port?: number;
  clients?: string[];
}

// The discriminated result the UI branches on. `kind` distinguishes the
// terminal outcomes the handler can return so the screen never has to re-read
// HTTP status codes:
//
//   "hub-installed"  → 201: hub daemon created (name + resolved port).
//   "name-conflict"  → 409: a server with this name exists; suggested_name is
//                      the "-2" variant the UI offers as a one-click retry.
//   "probe-pending"  → 412 (code AVAILABILITY_PROBE_PENDING): the D-3 host-probe
//                      precondition is unmet (the server's host app/tool isn't
//                      detected on this machine yet). A DISTINCT status from the
//                      409 name-conflict so the UI never misroutes it to the
//                      name-conflict retry; it carries the backend's human reason.
//   "required-secret-missing" → 412 (code REQUIRED_SECRET_MISSING): the install
//                      gate refused because a REQUIRED vault secret is unset (or
//                      present-but-empty). The SAME 412 status as probe-pending,
//                      so we branch on the `code` field — NOT the HTTP status —
//                      to tell the two apart; otherwise a required-secret refusal
//                      would render the misleading "host app not detected" message
//                      (codex finding 1). The actionable fix is to set the secret
//                      on the Secrets screen, not to install a host app.
//   "direct"         → 200/207: per-client updated / failed split. `partial`
//                      is true on 207 (some client writes failed).
export type PendingManifest = {
  name: string;
  stage: "manifest_release" | "install";
  reason: string;
  commitState?: "committed_unverified";
};

export type MarketplaceInstallResult =
  | ({ kind: "install-pending" } & PendingManifest)
  | { kind: "hub-installed"; name: string; port: number; warnings: string[] }
  | { kind: "name-conflict"; suggestedName: string }
  | { kind: "probe-pending"; reason: string }
  | { kind: "required-secret-missing"; reason: string }
  | {
      kind: "direct";
      partial: boolean;
      clientsUpdated: string[];
      clientsFailed: Array<{ client: string; error: string }>;
    };

// installMarketplaceEntry POSTs the install request and resolves to the
// discriminated result above. It rejects (throws Error) only on a genuine
// transport/HTTP failure that is NOT one of the modelled success/conflict
// shapes — e.g. 400 BAD_ENTRY, 404 ENTRY_NOT_FOUND, 502 CATALOG_UNAVAILABLE,
// 500 INSTALL_FAILED — surfacing the backend's {error, code} envelope so the
// row can render an inline error. The 409 NAME_CONFLICT is modelled as a
// RESULT (not a throw) because it is an expected, recoverable branch.
export async function installMarketplaceEntry(
  req: MarketplaceInstallRequest,
): Promise<MarketplaceInstallResult> {
  let resp: Response;
  try {
    resp = await fetch("/api/marketplace/install", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(req),
    });
  } catch (err) {
    if (req.mode === "hub") throw new ManifestCreateOutcomeUnknownError(err);
    throw err;
  }

  // Publication can succeed before lock release or installation fails. Check
  // the committed result before offering a name change or a fresh create.
  if (resp.status === 409 || resp.status >= 500) {
    type FailureBody = {
      name?: string;
      stage?: string;
      error_code?: string;
      suggested_name?: string;
      error?: string;
      code?: string;
      retryable?: boolean;
      commit_state?: string;
    };
    let body: FailureBody | null = null;
    try {
      body = (await resp.json()) as FailureBody;
    } catch {
      // Non-JSON error body; use the status-specific fallback.
    }
    if (
      req.mode === "hub" &&
      body?.code === "MANIFEST_CREATED_INSTALL_PENDING" &&
      body.retryable === false &&
      typeof body.name === "string" && body.name.trim() &&
      (body.stage === "manifest_release" || body.stage === "install") &&
      typeof body.error === "string"
    ) {
      const pending: MarketplaceInstallResult = {
        kind: "install-pending", name: body.name, stage: body.stage, reason: body.error,
      };
      if (body.stage === "install" && body.commit_state === "committed_unverified") {
        pending.commitState = body.commit_state;
      }
      return pending;
    }
    if (resp.status === 409 && body?.error_code === "NAME_CONFLICT" && body.suggested_name) {
      return { kind: "name-conflict", suggestedName: body.suggested_name };
    }
    if (
      req.mode === "hub" && resp.status >= 500 &&
      body?.code !== "INSTALL_FAILED" && body?.code !== "CATALOG_UNAVAILABLE"
    ) {
      throw new ManifestCreateOutcomeUnknownError(new Error(body?.error ?? resp.statusText));
    }
    const msg = body?.error ?? (resp.status === 409
      ? "conflict response did not include a supported recovery action"
      : resp.statusText ?? "install failed");
    const code = body?.code ?? (resp.status === 409 ? body?.error_code : undefined) ?? `HTTP_${resp.status}`;
    throw new Error(`/api/marketplace/install [${code}]: ${msg}`);
  }

  // 412 Precondition Failed covers TWO distinct gates, disambiguated by the
  // `code` field (NOT the HTTP status — both are 412):
  //
  //   AVAILABILITY_PROBE_PENDING — the D-3 host-probe precondition is unmet (the
  //     server's host app/tool isn't detected on this machine yet).
  //   REQUIRED_SECRET_MISSING — the install gate refused because a REQUIRED vault
  //     secret is unset or present-but-empty; the fix is to SET the secret, not to
  //     install a host app (codex finding 1 — a status-only branch would render
  //     the misleading "host app not detected" message for the required-secret
  //     case, which is the Suno row's main failure mode).
  //
  // Each is surfaced as its OWN recoverable result kind carrying the backend's
  // human-readable reason (which names the key + the actionable fix for the
  // secret case) for an inline message. An unrecognized 412 code falls back to
  // the probe-pending message (conservative: it never throws a modelled gate).
  if (resp.status === 412) {
    let body: { error?: string; code?: string } | null = null;
    try {
      body = (await resp.json()) as { error?: string; code?: string };
    } catch {
      // Non-JSON 412 body; fall through to a generic reason.
    }
    if (body?.code === "REQUIRED_SECRET_MISSING") {
      return {
        kind: "required-secret-missing",
        reason:
          body?.error ??
          "a required secret is not set — set it on the Secrets screen, then retry",
      };
    }
    return {
      kind: "probe-pending",
      reason:
        body?.error ??
        "this server's host app or tool isn't detected on this machine yet",
    };
  }

  if (!resp.ok) {
    let body: { error?: string; code?: string } | null = null;
    try {
      body = (await resp.json()) as { error?: string; code?: string };
    } catch {
      // Non-JSON error body; fall through.
    }
    const msg = body?.error ?? resp.statusText ?? "install failed";
    const code = body?.code ?? `HTTP_${resp.status}`;
    throw new Error(`/api/marketplace/install [${code}]: ${msg}`);
  }

  if (req.mode === "hub") {
    // 201 hub success: { name, port, mode, warnings }. `warnings` carries
    // operator-facing notices from GenerateDraftManifest (notably the
    // kind:global ${workspaceFolder} freeze-to-CWD footgun) that the one-click
    // install operator must still see.
    const body = (await resp.json().catch((err: unknown) => {
      throw new ManifestCreateOutcomeUnknownError(err);
    })) as { name?: string; port?: number; warnings?: string[] } | null;
    if (!body) throw new ManifestCreateOutcomeUnknownError();
    return {
      kind: "hub-installed",
      name: body.name ?? req.name ?? req.id,
      port: typeof body.port === "number" ? body.port : 0,
      warnings: Array.isArray(body.warnings) ? body.warnings : [],
    };
  }

  // Direct mode: 200 all-ok or 207 partial. Either way the body carries the
  // per-client split; 207 is the only signal of partial failure.
  const body = (await resp.json()) as {
    clients_updated?: string[];
    clients_failed?: Array<{ client: string; error: string }>;
  };
  return {
    kind: "direct",
    partial: resp.status === 207,
    clientsUpdated: Array.isArray(body.clients_updated) ? body.clients_updated : [],
    clientsFailed: Array.isArray(body.clients_failed) ? body.clients_failed : [],
  };
}

// ───────────────────────────────────────────────────────────────────
// Marketplace force-refresh (roadmap §B — Catalog "Refresh" button)
//
// POST /api/marketplace/refresh forces an unconditional re-fetch of the
// curated registry (bypassing the 24h TTL + ETag, rewriting the cache) —
// the SAME force-refresh the CLI `mcphub marketplace refresh` runs — and
// returns the refreshed entries in the SAME body shape as GET
// /api/marketplace ({ "entries": [{id, name, summary, …, transport}] }).
//
// Unlike the best-effort GET (which the backend degrades to an empty array
// on a fetch miss), the refresh route is an EXPLICIT operator-triggered
// re-fetch: the backend surfaces a refresh failure as 500
// {error, code:"MARKETPLACE_REFRESH_FAILED"} so the operator knows the cache
// was NOT updated. We therefore throw on non-2xx (surfacing the envelope)
// rather than silently returning an empty list.
//
// The shape mirrors internal/gui/marketplace.go marketplaceEntry. `transport`
// is normalized to a string so an older backend that omits it (or a partial
// body) reads as "" and the caller falls back to the safe HUB-ONLY affordance,
// matching the GET-path normalization in Catalog.tsx. The D-3 availability +
// probe_passes fields are carried through identically to the initial-load path
// so a refreshed watch / disabled-until-probe row keeps its inert-gating (Catalog
// keys its install-button suppression on them).
// ───────────────────────────────────────────────────────────────────

export interface MarketplaceCatalogEntry {
  id: string;
  name: string;
  summary: string;
  categories: string[];
  homepage: string;
  transport: string;
  // Availability (D-3, Tier-0): "" | "ready" | "watch" | "disabled-until-probe".
  // Optional; an older backend that omits it reads as "" (ready).
  availability?: string;
  // ProbeState (D-3, Tier-0 — mirror-gate): the TRI-STATE browse-time host-probe
  // verdict — "ready" | "inert-blocked" | "inert-unknown". Optional; an older
  // backend that omits it reads as undefined and Catalog falls back to the
  // deprecated probe_passes alias. New authority.
  probe_state?: string;
  // ProbePasses (DEPRECATED alias of probe_state): the bool host-probe verdict
  // (true iff probe_state == "ready"). Optional; kept for one release so an older
  // backend / un-regenerated bundle degrades fail-closed (undefined → grey).
  probe_passes?: boolean;
}

// MarketplaceDocsOnlyCatalogEntry mirrors the backend marketplaceDocsOnlyEntry —
// ONE S4 manual-install POINTER row from the catalog's SEPARATE top-level
// docs_only[] array (bot #446 P1). It carries the pointer payload (id/name/summary/
// categories/homepage + raw README link + verbatim manual_install steps) and NO
// transport/probe/install fields. The refresh normalizer MUST carry readme_url +
// manual_install through so a refreshed docs-only row keeps its Readme link + "view
// setup" block (dropping them was the refresh-DTO gap, bot #446 P2).
export interface MarketplaceDocsOnlyCatalogEntry {
  id: string;
  name: string;
  summary: string;
  categories: string[];
  homepage: string;
  readme_url?: string;
  manual_install?: string;
}

// MarketplaceRefreshResult is the force-refresh return shape: BOTH the installable
// entries[] and the separate docs_only[] pointer rows (S4), matching the GET browse
// body, so the Catalog re-renders both after a Refresh.
export interface MarketplaceRefreshResult {
  entries: MarketplaceCatalogEntry[];
  docsOnly: MarketplaceDocsOnlyCatalogEntry[];
}

export async function refreshMarketplace(): Promise<MarketplaceRefreshResult> {
  const resp = await fetch("/api/marketplace/refresh", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
  });
  if (!resp.ok) {
    let body: { error?: string; code?: string } | null = null;
    try {
      body = (await resp.json()) as { error?: string; code?: string };
    } catch {
      // Non-JSON error body; fall through.
    }
    const msg = body?.error ?? resp.statusText ?? "refresh failed";
    const code = body?.code ?? `HTTP_${resp.status}`;
    throw new Error(`/api/marketplace/refresh [${code}]: ${msg}`);
  }
  const body = (await resp.json()) as {
    entries?: Array<Partial<MarketplaceCatalogEntry>>;
    docs_only?: Array<Partial<MarketplaceDocsOnlyCatalogEntry>>;
  };
  const rows = Array.isArray(body.entries) ? body.entries : [];
  const entries: MarketplaceCatalogEntry[] = rows.map((e) => ({
    id: typeof e.id === "string" ? e.id : "",
    name: typeof e.name === "string" ? e.name : "",
    summary: typeof e.summary === "string" ? e.summary : "",
    categories: Array.isArray(e.categories) ? e.categories : [],
    homepage: typeof e.homepage === "string" ? e.homepage : "",
    transport: typeof e.transport === "string" ? e.transport : "",
    // Carry the D-3 fields through so a refreshed inert row keeps its gating —
    // dropping them here was the all-consumers-sweep gap (a SECOND DTO consumer
    // beyond the initial load). Normalize availability to a string; carry
    // probe_state when it is a string (the new tri-state authority) and preserve
    // the deprecated probe_passes alias when it is a real boolean (undefined →
    // fail-closed grey).
    availability: typeof e.availability === "string" ? e.availability : "",
    ...(typeof e.probe_state === "string" ? { probe_state: e.probe_state } : {}),
    ...(typeof e.probe_passes === "boolean" ? { probe_passes: e.probe_passes } : {}),
  }));
  // S4 docs_only pointer rows — carry readme_url + manual_install through so a
  // refreshed docs-only row keeps its Readme link + "View setup steps" block
  // (dropping them was the refresh-DTO gap, bot #446 P2). A pre-S4 backend omits
  // docs_only entirely → empty array.
  const docsRows = Array.isArray(body.docs_only) ? body.docs_only : [];
  const docsOnly: MarketplaceDocsOnlyCatalogEntry[] = docsRows.map((d) => ({
    id: typeof d.id === "string" ? d.id : "",
    name: typeof d.name === "string" ? d.name : "",
    summary: typeof d.summary === "string" ? d.summary : "",
    categories: Array.isArray(d.categories) ? d.categories : [],
    homepage: typeof d.homepage === "string" ? d.homepage : "",
    ...(typeof d.readme_url === "string" ? { readme_url: d.readme_url } : {}),
    ...(typeof d.manual_install === "string" ? { manual_install: d.manual_install } : {}),
  }));
  return { entries, docsOnly };
}

// ───────────────────────────────────────────────────────────────────
// Groups / namespaces (Groups screen, groups Phase 5b-2)
//
// A group is a NAMED subset of MCP servers exposed at /g/<group>/mcp with
// optional per-server hidden tools — the tool-context-bloat fix (decision
// work-items/decisions/2026-06-18-groups-namespaces-tool-visibility.md).
// Thin wrappers around /api/groups (GET list + POST upsert + DELETE), the
// thin HTTP wrapper over the api data layer (internal/gui/groups.go).
//
// Error-shape policy: the POST/DELETE handlers surface validation errors
// via the {error, code} envelope (GROUPS_INVALID_NAME / _UNKNOWN_SERVER /
// _HIDDEN_NONMEMBER / _INVALID_JSON / _NAME_REQUIRED / _NOT_FOUND). We
// preserve `code` on a typed GroupsApiError (mirroring InitClientConfigError)
// so the Groups screen can map a 400 to a precise inline field error rather
// than grepping the human-readable string.
// ───────────────────────────────────────────────────────────────────

// GroupDTO mirrors groupDTO in internal/gui/groups.go. Servers is always a
// non-nil array on the wire; tools_hidden is omitted by the backend when
// empty (omitempty) — we normalize it to {} so callers never branch on
// undefined.
export interface GroupDTO {
  name: string;
  description?: string;
  servers: string[];
  tools_hidden?: Record<string, string[]>;
  // connection is populated only on the GET list path (B4). It carries the
  // copy-pasteable /g/<group>/mcp connection triple when the gate-ON hub is
  // live, else a not-available placeholder with a hint.
  connection?: GroupConnectionDTO;
  // project_path is the group's per-project binding (P3c, design §10.1): the
  // canonical project key the group is bound to, or "" / undefined when the
  // group is UNBOUND / GLOBAL (visible in every project lens). The backend
  // emits it with omitempty so a global group keeps the compact wire shape; the
  // per-project lens uses it ONLY to label "bound to this project" vs "global
  // (all projects)". The backend /api/projects filter is the single owner of
  // the visibility predicate — this field is never re-derived into a
  // client-side filter.
  project_path?: string;
}

// GroupConnectionDTO mirrors groupConnectionDTO in internal/gui/groups.go. When
// available is true the url + token + instance_id are the values a client uses
// (the URL plus X-Mcphub-Hub-Token and X-Mcphub-Instance-Id headers). When
// false, the hub is gate-OFF / not bound and hint explains how to bring it up —
// the backend deliberately omits url/token in that case so the GUI never shows
// a dead URL with a live token. localhost same-origin only.
export interface GroupConnectionDTO {
  available: boolean;
  url?: string;
  instance_id?: string;
  token?: string;
  hint?: string;
}

// GroupsListResponse mirrors groupsListResponse — the GET /api/groups body.
// Both arrays are always non-nil (the backend guarantees it); the normalize
// helper defends against an older/partial body anyway.
export interface GroupsListResponse {
  groups: GroupDTO[];
  available_servers: string[];
}

// GroupMutationResponse mirrors groupMutationResponse — the POST/DELETE body.
// restart_required is true when the write persisted but the live hub could
// NOT be re-published in-place (gate-OFF or hub not live); the screen shows a
// "restart the hub to apply" notice in that case. hub_live reports whether
// the gate-ON hub listener was live at mutation time so the banner can be
// worded precisely.
export interface GroupMutationResponse {
  group?: GroupDTO;
  restart_required: boolean;
  hub_live: boolean;
}

// SaveGroupBody is the POST /api/groups upsert body shape.
export interface SaveGroupBody {
  name: string;
  description?: string;
  servers: string[];
  tools_hidden?: Record<string, string[]>;
}

// GroupsApiError preserves the backend's `code` field and the HTTP status so
// the Groups screen can surface the operational error code (and map it to the
// offending field) without parsing the free-form `error` string.
export class GroupsApiError extends Error {
  readonly code: string;
  readonly status: number;
  constructor(message: string, code: string, status: number) {
    super(message);
    this.name = "GroupsApiError";
    this.code = code;
    this.status = status;
  }
}

// normalizeGroup guarantees a non-null `servers` array and a normalized
// `tools_hidden` map regardless of what the wire carried — defensive against
// an older/partial backend body (consistent with normalizeTrustedRoots).
function normalizeGroup(raw: Partial<GroupDTO>): GroupDTO {
  const hidden: Record<string, string[]> = {};
  if (raw.tools_hidden && typeof raw.tools_hidden === "object") {
    for (const [srv, tools] of Object.entries(raw.tools_hidden)) {
      hidden[srv] = Array.isArray(tools) ? tools.filter((t) => typeof t === "string") : [];
    }
  }
  const out: GroupDTO = {
    name: typeof raw.name === "string" ? raw.name : "",
    description: typeof raw.description === "string" ? raw.description : "",
    servers: Array.isArray(raw.servers) ? raw.servers.filter((s) => typeof s === "string") : [],
    tools_hidden: hidden,
    // project_path (P3c) — "" / undefined ⇒ global; carried through verbatim so
    // the project lens can label bound-vs-global. Defended against a non-string
    // body shape (older/partial backend).
    project_path: typeof raw.project_path === "string" ? raw.project_path : "",
  };
  // connection (B4) is present only on the GET list path. Carry it through
  // defensively (the backend omits url/token unless available is true).
  if (raw.connection && typeof raw.connection === "object") {
    const c = raw.connection;
    out.connection = {
      available: c.available === true,
      url: typeof c.url === "string" ? c.url : undefined,
      instance_id: typeof c.instance_id === "string" ? c.instance_id : undefined,
      token: typeof c.token === "string" ? c.token : undefined,
      hint: typeof c.hint === "string" ? c.hint : undefined,
    };
  }
  return out;
}

// getGroups reads every group from groups.yaml plus the available server
// names a picker offers. An absent groups.yaml yields an empty `groups`
// array — the normal first-run path.
export async function getGroups(): Promise<GroupsListResponse> {
  const raw = await fetchOrThrow<Partial<GroupsListResponse>>("/api/groups", "object");
  return {
    groups: Array.isArray(raw.groups) ? raw.groups.map(normalizeGroup) : [],
    available_servers: Array.isArray(raw.available_servers)
      ? raw.available_servers.filter((s) => typeof s === "string")
      : [],
  };
}

// readMutationError pulls the {error, code} envelope off a non-2xx response
// and throws a GroupsApiError carrying the operational code. Shared by
// saveGroup + deleteGroup so both surface the same typed error.
async function readMutationError(path: string, resp: Response): Promise<never> {
  let body: { error?: string; code?: string } | null = null;
  try {
    body = (await resp.json()) as { error?: string; code?: string };
  } catch {
    // Non-JSON error body; fall through.
  }
  const msg = body?.error ?? resp.statusText ?? "unknown";
  const code = body?.code ?? `HTTP_${resp.status}`;
  throw new GroupsApiError(`${path} [${code}]: ${msg}`, code, resp.status);
}

// saveGroup create-or-updates ONE group (POST). The backend rejects an
// invalid name (GROUPS_INVALID_NAME), an unknown server (GROUPS_UNKNOWN_SERVER),
// or a tools_hidden key naming a non-member server (GROUPS_HIDDEN_NONMEMBER)
// with 400; the thrown GroupsApiError carries the code so the screen can map
// it to the offending field. Resolves to the mutation response (the updated
// group + restart_required/hub_live) on success.
export async function saveGroup(body: SaveGroupBody): Promise<GroupMutationResponse> {
  const resp = await fetch("/api/groups", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  if (!resp.ok) {
    return readMutationError("/api/groups", resp);
  }
  const raw = (await resp.json()) as Partial<GroupMutationResponse>;
  return {
    group: raw.group ? normalizeGroup(raw.group) : undefined,
    restart_required: raw.restart_required === true,
    hub_live: raw.hub_live === true,
  };
}

// deleteGroup removes one group by name (DELETE). The backend rejects an
// empty name with 400 GROUPS_NAME_REQUIRED and an absent group with 404
// GROUPS_NOT_FOUND; both surface as a GroupsApiError carrying the code.
// Resolves to the mutation response (restart_required/hub_live; group absent)
// on success.
export async function deleteGroup(name: string): Promise<GroupMutationResponse> {
  const resp = await fetch(`/api/groups?name=${encodeURIComponent(name)}`, {
    method: "DELETE",
    headers: { "Content-Type": "application/json" },
  });
  if (!resp.ok) {
    return readMutationError("/api/groups", resp);
  }
  const raw = (await resp.json()) as Partial<GroupMutationResponse>;
  return {
    group: raw.group ? normalizeGroup(raw.group) : undefined,
    restart_required: raw.restart_required === true,
    hub_live: raw.hub_live === true,
  };
}

// ───────────────────────────────────────────────────────────────────
// Per-project-GUI Phase 3b — the Projects detail-lens aggregate + toggle.
//
// GET /api/projects   composes A (workspace LSP) + B (project scan, incl. both
//                     claude scopes) + C (groups) into ONE DTO per canonical
//                     project key — the SINGLE data source the P3b detail lens
//                     reads (mirrors internal/gui/projects_aggregate.go).
// POST /api/projects/toggle  is the IMMEDIATE per-row toggle (no matrix/Apply):
//                     enable/disable ONE server in ONE substrate. The write
//                     owner is dispatched server-side by clients.ProjectToggleOwner
//                     from {client, scope}; the frontend's ONLY scope logic is the
//                     documented per-substrate rule in Projects.tsx (NEVER branch
//                     on a client name to pick a write owner — design decision 5).
//                     The response READS BACK the persisted state, so callers
//                     reconcile to response.enabled, not the requested intent.
// ───────────────────────────────────────────────────────────────────

// ProjectAggregateDTO mirrors gui.projectAggregateDTO. `scan` is nil when the
// project root could not be resolved/scanned; `scan_error` then carries a stable
// code so the row still renders (PROJECT_ROOT_INVALID / PROJECT_SCAN_FAILED).
export interface ProjectAggregateDTO {
  key: string;
  workspace_path: string;
  entries: WorkspaceEntryDTO[];
  scan?: ScanResult;
  scan_error?: string;
  // groups is THIS project's binding-filtered group set (P3c, design §10.1):
  // every group bound to this project plus every unbound/global group. The
  // backend (groupVisibleInProject) is the single owner of the filter; the
  // detail lens reads this list directly. Always a non-nil array.
  groups: GroupDTO[];
}

// ProjectsAggregateResponse mirrors gui.projectsAggregateResponse. Groups are
// returned once at the top (project-unbound in P3a/P3b; binding is P3c).
export interface ProjectsAggregateResponse {
  projects: ProjectAggregateDTO[];
  groups: GroupDTO[];
  groups_error?: string;
}

// normalizeProjectsAggregate defends against an older/partial body (consistent
// with normalizeGroup): guarantees non-null arrays and normalizes each group.
function normalizeProjectsAggregate(
  raw: Partial<ProjectsAggregateResponse>,
): ProjectsAggregateResponse {
  return {
    projects: Array.isArray(raw.projects)
      ? raw.projects.map((p) => ({
          key: typeof p?.key === "string" ? p.key : "",
          workspace_path: typeof p?.workspace_path === "string" ? p.workspace_path : "",
          entries: Array.isArray(p?.entries) ? p.entries : [],
          scan: p?.scan,
          scan_error: typeof p?.scan_error === "string" ? p.scan_error : undefined,
          // P3c per-project binding-filtered groups; normalized like the
          // top-level set, defended against an older/partial body (missing field
          // ⇒ empty array).
          groups: Array.isArray(p?.groups) ? p.groups.map(normalizeGroup) : [],
        }))
      : [],
    groups: Array.isArray(raw.groups) ? raw.groups.map(normalizeGroup) : [],
    groups_error: typeof raw.groups_error === "string" ? raw.groups_error : undefined,
  };
}

// getProjectsAggregate reads the single A+B+C aggregate. An absent registry /
// groups.yaml yields empty arrays — the normal first-run path.
export async function getProjectsAggregate(): Promise<ProjectsAggregateResponse> {
  return normalizeProjectsAggregate(
    await fetchOrThrow<Partial<ProjectsAggregateResponse>>("/api/projects", "object"),
  );
}

// ProjectToggleScope mirrors clients.ProjectToggleScope — the per-project
// substrate a toggle targets. The frontend selects the scope per the documented
// single-owner rule (Projects.tsx `scopeForToggle`); the backend ProjectToggleOwner
// dispatches the write owner from (client, scope).
export type ProjectToggleScope =
  | "workspace-lsp"
  | "project-object-member"
  | "claude-local-membership"
  | "group-servers";

// ProjectToggleRequest mirrors gui.projectToggleRequest.
//   - root:   the project root (required for workspace-lsp + object-member +
//             claude-local-membership; ignored for group-servers).
//   - client: the client id (cursor / vscode / claude-code) for object-member;
//             ignored for workspace + group.
//   - scope:  the substrate disambiguator (claude-code has TWO project substrates).
//   - server: the server name to toggle.
//   - enable: true = approve/add/register; false = remove/unregister.
//   - group:  the group name for group-servers.
//   - value:  the object-member value to SET on an object-member ENABLE (the
//             config shape for this client). REQUIRED by the backend on an
//             object-member enable (PROJECT_TOGGLE_INVALID otherwise). The Projects
//             screen NEVER sends it: an object-member (cursor / vscode) re-enable is
//             always COLD — it routes to Add-server / Catalog (CORE RULING / D2),
//             never a value-bearing enable POST. (The warm value-replay path was
//             removed in P3b r2: the aggregate NILs every raw blob — strip-Raw
//             security posture — so no held value could ever exist. FIX 2.) The
//             field stays on the wire type because the backend object-member enable
//             contract still accepts it for a future value-bearing caller.
//   - languages: narrows a workspace register/unregister to specific LSP
//             languages; empty = all.
export interface ProjectToggleRequest {
  root?: string;
  client?: string;
  scope: ProjectToggleScope;
  server: string;
  enable: boolean;
  group?: string;
  value?: Record<string, unknown>;
  languages?: string[];
}

// ProjectToggleResult mirrors gui.projectToggleResponse — the read-back result.
// `enabled` is the server's NEW persisted state in the substrate (NOT the
// requested intent — callers reconcile to this). `warnings` carries best-effort
// backend warnings (e.g. a Model-A register scheduler warning, or a group
// republish-stale notice) the row surfaces quietly without failing the toggle.
export interface ProjectToggleResult {
  scope: ProjectToggleScope;
  server: string;
  enabled: boolean;
  warnings?: string[];
}

// ProjectToggleError preserves the backend's stable `code` (and HTTP status) so
// the row can map a failure to its plain-copy message (§3.1 code→copy map) — the
// raw code lives only in a tooltip, never on the visible row. Stable codes:
//   400 PROJECT_TOGGLE_INVALID        — a required field was missing.
//   400 PROJECT_TOGGLE_UNSUPPORTED    — no project-local config here for this client.
//   400 PROJECT_ROOT_INVALID          — the project's root could not be read.
//   400 PROJECT_TOGGLE_UNKNOWN_SERVER — not a known routable server.
//   404 PROJECT_TOGGLE_GROUP_NOT_FOUND— that group no longer exists.
//   500 PROJECT_TOGGLE_FAILED         — the change couldn't be saved.
export class ProjectToggleError extends Error {
  readonly code: string;
  readonly status: number;
  constructor(message: string, code: string, status: number) {
    super(message);
    this.name = "ProjectToggleError";
    this.code = code;
    this.status = status;
  }
}

// toggleProjectServer POSTs the per-row toggle and resolves to the read-back
// result on success. It rejects with a ProjectToggleError carrying the stable
// code on any non-2xx so the row can pick the plain-copy + retry/no-retry
// behavior from the §3.1 map without parsing the human-readable string.
export async function toggleProjectServer(
  req: ProjectToggleRequest,
): Promise<ProjectToggleResult> {
  const resp = await fetch("/api/projects/toggle", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(req),
  });
  if (resp.ok) {
    const raw = (await resp.json()) as Partial<ProjectToggleResult>;
    return {
      scope: (raw.scope ?? req.scope) as ProjectToggleScope,
      server: typeof raw.server === "string" ? raw.server : req.server,
      enabled: raw.enabled === true,
      warnings: Array.isArray(raw.warnings)
        ? raw.warnings.filter((wn) => typeof wn === "string")
        : undefined,
    };
  }
  let body: { error?: string; code?: string } | null = null;
  try {
    body = (await resp.json()) as { error?: string; code?: string };
  } catch {
    // Non-JSON error body; fall through.
  }
  const msg = body?.error ?? resp.statusText ?? "toggle failed";
  const code = body?.code ?? `HTTP_${resp.status}`;
  throw new ProjectToggleError(
    `/api/projects/toggle [${code}]: ${msg}`,
    code,
    resp.status,
  );
}

// ───────────────────────────────────────────────────────────────────
// Group↔project binding (per-project-GUI P3c, design §10.1)
//
// POST /api/projects/group-binding {group, project_path} binds ONE group to ONE
// project (empty project_path = UNBIND → global, visible in every project lens).
// The backend validates + normalizes project_path to the canonical project key
// (it is NOT required to exist) and persists via the atomic ReadModifyWriteGroups
// owner. project_path is DATA-ONLY — it never changes the /g/<name>/mcp route or
// the "g:<name>" scope key — so no hub republish is needed for a bind/unbind.
// ───────────────────────────────────────────────────────────────────

// ProjectGroupBindingResult mirrors gui.projectGroupBindingResponse — the
// persisted binding echoed back so the row reflects the result, not the request
// intent. project_path is "" when the group is global (unbound).
export interface ProjectGroupBindingResult {
  group: string;
  project_path: string;
}

// ProjectGroupBindingError preserves the backend's stable `code` + HTTP status so
// the row can map a failure to plain copy without parsing the message. Codes:
//   400 PROJECT_GROUP_BINDING_INVALID    — group missing / project_path bad shape.
//   404 PROJECT_GROUP_BINDING_NOT_FOUND  — that group no longer exists.
//   500 PROJECT_GROUP_BINDING_FAILED     — the change couldn't be saved.
export class ProjectGroupBindingError extends Error {
  readonly code: string;
  readonly status: number;
  constructor(message: string, code: string, status: number) {
    super(message);
    this.name = "ProjectGroupBindingError";
    this.code = code;
    this.status = status;
  }
}

// bindGroupToProject binds `group` to `projectPath` (a project key/path). Pass an
// EMPTY projectPath to UNBIND (make the group global). Resolves to the persisted
// binding on success; rejects with a ProjectGroupBindingError carrying the stable
// code on any non-2xx.
export async function bindGroupToProject(
  group: string,
  projectPath: string,
): Promise<ProjectGroupBindingResult> {
  const resp = await fetch("/api/projects/group-binding", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ group, project_path: projectPath }),
  });
  if (resp.ok) {
    const raw = (await resp.json()) as Partial<ProjectGroupBindingResult>;
    return {
      group: typeof raw.group === "string" ? raw.group : group,
      project_path: typeof raw.project_path === "string" ? raw.project_path : "",
    };
  }
  let body: { error?: string; code?: string } | null = null;
  try {
    body = (await resp.json()) as { error?: string; code?: string };
  } catch {
    // Non-JSON error body; fall through.
  }
  const msg = body?.error ?? resp.statusText ?? "binding failed";
  const code = body?.code ?? `HTTP_${resp.status}`;
  throw new ProjectGroupBindingError(
    `/api/projects/group-binding [${code}]: ${msg}`,
    code,
    resp.status,
  );
}
