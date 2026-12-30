export const INITIAL_ATTEMPT = { generation: "0", status: "free", reviewable: false };
export const CREATE_HASH = "a".repeat(64);
export const EDIT_HASH = "b".repeat(64);
export const RECEIPT_TOKEN = "d".repeat(32);

export function withInstallAttempts(fetchOther: typeof fetch): typeof fetch {
  const attempts = new Map<string, Record<string, unknown>>();
  let reservations = 0;
  return async (input, init) => {
    const url = new URL(String(input), "http://fixture.invalid");
    if (url.pathname === "/api/install/attempt") {
      return Response.json(attempts.get(url.searchParams.get("name") ?? "") ?? INITIAL_ATTEMPT);
    }
    if (url.pathname === "/api/install/attempt/ack") {
      const { name, generation, key, manifest_hash, status, result, token, review } = JSON.parse(String(init?.body));
      const state = attempts.get(name);
      if (!state || state.generation !== generation || state.key !== key || state.manifest_hash !== manifest_hash ||
          state.status !== status || state.result !== result || !(token === RECEIPT_TOKEN || review === true)) {
        return Response.json({ code: "INSTALL_ATTEMPT_STALE" }, { status: 409 });
      }
      const free = { ...state, status: "free", reviewable: false };
      attempts.set(name, free);
      return Response.json(free);
    }
    const response = await fetchOther(input, init);
    if (url.pathname !== "/api/install" || init?.method !== "POST") return response;
    const { name, expected_hash, attempt } = JSON.parse(String(init.body));
    const current = attempts.get(name) ?? INITIAL_ATTEMPT;
    if (current.status !== "free" || current.generation !== attempt.generation) {
      throw new Error("Unexpected Install admission in fixture");
    }
    const generation = (++reservations).toString(16).padStart(32, "0");
    const identity = { generation, key: attempt.key, manifest_hash: expected_hash ?? CREATE_HASH };
    if (!response.ok) {
      const error = await response.clone().json();
      if (error.commit_state === "committed_unverified") {
        attempts.set(name, { ...identity, status: "committed_unverified", result: "committed_unverified", reviewable: true });
      }
      return response;
    }
    const bound = { ...identity, status: "awaiting_ack", result: "verified" };
    attempts.set(name, { ...bound, reviewable: true });
    const headers = new Headers(response.headers);
    headers.set("X-MCPHub-Install-Receipt", JSON.stringify({ ...bound, token: RECEIPT_TOKEN }));
    return new Response(response.body, { status: response.status, headers });
  };
}
