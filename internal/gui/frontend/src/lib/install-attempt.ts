// Mirrors the attempt state and receipt returned by internal/api/install_attempt.go.
export type InstallResult = "pre_effect" | "unknown" | "committed_unverified" | "verified";

type AttemptIdentity = {
  generation: string;
  key: string;
  manifest_hash: string;
};

type AwaitingAck = AttemptIdentity & { status: "awaiting_ack"; result: "verified" };

export type ProtectedInstallAttempt =
  | (AwaitingAck & { reviewable: true })
  | (AttemptIdentity & { status: "unknown"; result: "unknown"; reviewable: boolean })
  | (AttemptIdentity & { status: "committed_unverified"; result: "committed_unverified"; reviewable: boolean });

export type InstallAttemptState = ProtectedInstallAttempt | (
  { status: "free"; reviewable: false } & (
    | { generation: "0"; key?: undefined; manifest_hash?: undefined; result?: undefined }
    | (AttemptIdentity & { result: InstallResult })
  )
);

type InstallReceipt = AwaitingAck & { token: string };
type InstallAck = InstallReceipt | (Omit<ProtectedInstallAttempt, "reviewable"> & { review: true });

type DispatchResult =
  | { kind: "verified"; warning: string; receipt: InstallReceipt }
  | { kind: "refused"; code: string; message: string }
  | { kind: "uncertain" };

const attemptPath = "/api/install/attempt";
const attemptID = /^[0-9a-f]{32}$/;
const manifestHash = /^[0-9a-f]{64}$/;

function readIdentity(value: Record<string, unknown>): AttemptIdentity | null {
  const { generation, key, manifest_hash } = value;
  if (typeof generation !== "string" || !attemptID.test(generation) ||
      typeof key !== "string" || !attemptID.test(key) ||
      typeof manifest_hash !== "string" || !manifestHash.test(manifest_hash)) return null;
  return { generation, key, manifest_hash };
}

export function parseInstallAttemptState(value: unknown): InstallAttemptState | null {
  if (typeof value !== "object" || value === null) return null;
  const object = value as Record<string, unknown>;
  const { generation, key, manifest_hash, status, result, reviewable } = object;
  if ("token" in object || typeof reviewable !== "boolean") return null;
  if (generation === "0" && status === "free" && !reviewable &&
      key === undefined && manifest_hash === undefined && result === undefined) {
    return { generation, status, reviewable };
  }
  const identity = readIdentity(object);
  if (!identity) return null;
  if (status === "free" && !reviewable && (
    result === "pre_effect" || result === "unknown" || result === "committed_unverified" || result === "verified"
  )) return { ...identity, status, result, reviewable };
  if (status === "awaiting_ack" && result === "verified" && reviewable) {
    return { ...identity, status, result, reviewable };
  }
  if (status === "unknown" && result === "unknown") return { ...identity, status, result, reviewable };
  if (status === "committed_unverified" && result === "committed_unverified") {
    return { ...identity, status, result, reviewable };
  }
  return null;
}

export async function readInstallAttempt(name: string): Promise<InstallAttemptState> {
  const response = await fetch(`${attemptPath}?name=${encodeURIComponent(name)}`, { cache: "no-store" });
  if (!response.ok) throw new Error("Installation status is unavailable.");
  const state = parseInstallAttemptState(await response.json());
  if (!state) throw new Error("Installation status is unavailable.");
  return state;
}

export function newInstallAttemptKey(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, "0")).join("");
}

export async function dispatchInstallAttempt(
  name: string,
  expectedHash: string | undefined,
  attempt: { generation: string; key: string },
): Promise<DispatchResult> {
  try {
    const response = await fetch("/api/install", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ name, expected_hash: expectedHash, attempt }),
    });
    if (!response.ok) {
      const error = await response.json();
      if (!error || typeof error.code !== "string" || error.retryable === false ||
          error.commit_state === "committed_unverified") return { kind: "uncertain" };
      return { kind: "refused", code: error.code, message: typeof error.error === "string" ? error.error : "Install failed." };
    }
    if (response.status !== 204 && response.status !== 200) return { kind: "uncertain" };
    const header = response.headers.get("X-MCPHub-Install-Receipt");
    if (!header) return { kind: "uncertain" };
    const raw = JSON.parse(header) as Record<string, unknown> | null;
    if (!raw || raw.status !== "awaiting_ack" || raw.result !== "verified" ||
        typeof raw.token !== "string" || !attemptID.test(raw.token)) return { kind: "uncertain" };
    const identity = readIdentity(raw);
    if (!identity || identity.key !== attempt.key || identity.generation === attempt.generation ||
        (expectedHash !== undefined && identity.manifest_hash !== expectedHash)) return { kind: "uncertain" };
    let warning = "";
    if (response.status === 200) {
      const body = await response.json();
      if (typeof body?.warning !== "string" || !body.warning.trim()) return { kind: "uncertain" };
      warning = body.warning.trim();
    }
    return { kind: "verified", warning, receipt: { ...identity, status: raw.status, result: raw.result, token: raw.token } };
  } catch {
    // A transport or decoding failure cannot establish an Install outcome.
    return { kind: "uncertain" };
  }
}

export async function acknowledgeInstallAttempt(name: string, ack: InstallAck): Promise<InstallAttemptState> {
  const response = await fetch(`${attemptPath}/ack`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ name, ...ack }),
  });
  if (response.ok) {
    const state = parseInstallAttemptState(await response.json());
    if (state?.status === "free" && state.generation === ack.generation && state.key === ack.key &&
        state.manifest_hash === ack.manifest_hash && state.result === ack.result) return state;
  }
  throw new Error("Acknowledgment could not be confirmed.");
}
