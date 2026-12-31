// internal/gui/frontend/src/screens/Catalog.test.tsx
//
// Catalog screen (v1 GUI MCP Store): browse supported/shipped MCP
// servers and install any with one click. Mirrors the Servers.test.tsx
// fetch-router idiom — declarative route → response mapping so tests
// describe the wire surface without brittle mockResolvedValueOnce order.
import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { render, waitFor, cleanup, fireEvent, screen } from "@testing-library/preact";
import { CatalogScreen } from "./Catalog";
import type { DaemonStatus } from "../types";
import { withInstallAttempts } from "../../testdata/install-attempts";

function jsonResponse(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

// 204 No Content — the /api/install success shape (no JSON body).
function noContentResponse(): Response {
  return new Response(null, { status: 204 });
}

// fetchRouter dispatches each fetch call to the matching response based
// on the request URL prefix (same helper shape as Servers.test.tsx).
function fetchRouter(routes: Record<string, (init?: RequestInit) => Response | Promise<Response>>) {
  return withInstallAttempts(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input.toString();
    for (const prefix of Object.keys(routes)) {
      if (url.startsWith(prefix)) {
        return routes[prefix](init);
      }
    }
    throw new Error(`unexpected fetch: ${url}`);
  });
}

const runningMemory: DaemonStatus = {
  server: "memory",
  daemon: "default",
  port: 9123,
  state: "Running",
};

// Catalog entry builder — the GET /api/catalog row shape ({name,
// description, kind}). Defaults keep each test terse; override per case.
function entry(name: string, description = `desc for ${name}`, kind = "global") {
  return { name, description, kind };
}

// Marketplace entry builder — the GET /api/marketplace row shape
// ({id, name, summary, categories, homepage, transport}). The Store
// install view renders these in the Marketplace section below the
// shipped-server store. `transport` ("stdio" | "http") drives the
// two-tier install affordance (stdio → hub only; http → hub + direct).
function mpEntry(
  id: string,
  name = id,
  summary = `summary for ${id}`,
  categories: string[] = [],
  homepage = "",
  transport = "stdio",
) {
  return { id, name, summary, categories, homepage, transport };
}

// Default empty-marketplace route so the shipped-server tests that don't
// care about the marketplace section don't trip fetchRouter's
// "unexpected fetch" guard on the component's /api/marketplace load.
const emptyMarketplace = () => jsonResponse(200, { entries: [] });

// Default /api/client-capabilities route — the backend capability map the
// Catalog fetches to derive the direct-install client choices. The
// direct-install multiselect now derives from `direct_installable`
// (= !IsRelayStdio) — the real "AddEntry accepts a URL-only entry" predicate —
// NOT remote_http_capable. The 6 URL-native clients are direct_installable
// (they are not relay-stdio); a relay-stdio adapter is direct_installable:false.
// Direct-install tests use this so the multiselect renders exactly the
// URL-native clients.
const urlNativeCapabilities = () =>
  jsonResponse(200, {
    "claude-code": { scannable: true, direct_installable: true, remote_http_capable: true },
    "codex-cli": { scannable: true, direct_installable: true, remote_http_capable: true },
    cursor: { scannable: true, direct_installable: true, remote_http_capable: true },
    "gemini-cli": { scannable: true, direct_installable: true, remote_http_capable: true },
    "qwen-cli": { scannable: true, direct_installable: true, remote_http_capable: true },
    vscode: { scannable: true, direct_installable: true, remote_http_capable: true },
    // a relay-stdio client: NOT URL-native → not offered for direct install.
    aider: { scannable: false, direct_installable: false, remote_http_capable: false },
  });

// A "ready" GET /api/server/readiness body — no requirements, ready=true. The
// install gate (epic area 2) opens on Install click and fetches this BEFORE the
// POST. Shipped-server install tests that don't care about readiness use this so
// the gate's Confirm button is immediately enabled.
function readyReadiness(server: string) {
  return jsonResponse(200, { server, ready: true, requirements: [] });
}

describe("CatalogScreen", () => {
  beforeEach(() => {
    cleanup();
    vi.restoreAllMocks();
    window.location.hash = "#/catalog";
  });
  afterEach(() => {
    cleanup();
  });

  it("renders the server list + descriptions from /api/catalog + /api/status", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () =>
          jsonResponse(200, {
            catalog: [
              entry("serena", "Semantic code toolkit — LSP-backed symbol search."),
              entry("memory", "Persistent knowledge-graph memory across sessions."),
              entry("time"),
            ],
          }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-cards")).toBeTruthy();
    });
    expect(screen.queryByTestId("catalog-card-serena")).toBeTruthy();
    expect(screen.queryByTestId("catalog-card-memory")).toBeTruthy();
    expect(screen.queryByTestId("catalog-card-time")).toBeTruthy();
    // The description now lives in an on-demand InfoTip (ⓘ) next to the
    // card title — its prose is carried on the trigger's `title` attribute
    // (and revealed in the popover on click), not as inline body text. The
    // data-testid is preserved on the trigger so coverage stays anchored.
    expect(screen.getByTestId("catalog-desc-serena").getAttribute("title")).toContain(
      "Semantic code toolkit",
    );
    expect(screen.getByTestId("catalog-desc-memory").getAttribute("title")).toContain(
      "Persistent knowledge-graph memory",
    );
    // The prose is NOT dumped inline under the title anymore (compact card).
    expect(screen.getByTestId("catalog-desc-serena").textContent).not.toContain(
      "Semantic code toolkit",
    );
  });

  it("shows an installed badge for a server in /api/status and an Install button for one that isn't", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () =>
          jsonResponse(200, { catalog: [entry("memory"), entry("time")] }),
        // memory is running; time is not installed.
        "/api/status": () => jsonResponse(200, [runningMemory]),
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-installed-memory")).toBeTruthy();
    });
    // memory → installed badge, no Install button.
    expect(screen.getByTestId("catalog-installed-memory").textContent).toBe("installed");
    expect(screen.queryByTestId("catalog-install-memory")).toBeNull();
    // time → Install button, no installed badge.
    const installBtn = screen.getByTestId("catalog-install-time") as HTMLButtonElement;
    expect(installBtn.textContent).toBe("Install");
    expect(installBtn.disabled).toBe(false);
    expect(screen.queryByTestId("catalog-installed-time")).toBeNull();
  });

  it("clicking Install POSTs a keyed attempt and reflects success", async () => {
    let statusCallCount = 0;
    const installCalls: unknown[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("time")] }),
        "/api/status": () => {
          statusCallCount += 1;
          // First load: time absent. After install: time running so the
          // refresh resolves it into the installed set authoritatively.
          return statusCallCount === 1
            ? jsonResponse(200, [] as DaemonStatus[])
            : jsonResponse(200, [
                { server: "time", daemon: "default", port: 9131, state: "Running" } as DaemonStatus,
              ]);
        },
        // Install gate opens on click and fetches readiness BEFORE the POST.
        "/api/server/readiness": () => readyReadiness("time"),
        "/api/install": (init) => {
          installCalls.push(JSON.parse(String(init?.body)));
          return noContentResponse();
        },
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    const fetchSpy = globalThis.fetch as unknown as ReturnType<typeof vi.fn>;

    render(<CatalogScreen />);
    // Click Install → opens the readiness gate (does NOT POST yet).
    const installBtn = await screen.findByTestId("catalog-install-time");
    fireEvent.click(installBtn);
    // Confirm inside the gate runs the actual POST /api/install.
    const confirmBtn = await screen.findByTestId("catalog-install-confirm-time");
    await waitFor(() => expect((confirmBtn as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(confirmBtn);

    // The installed badge appears once the POST returns 204.
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-installed-time")).toBeTruthy();
    });

    // The POST binds the server name and the observed generation in its body.
    const calls = fetchSpy.mock.calls.map((c) =>
      typeof c[0] === "string" ? c[0] : c[0]?.toString(),
    );
    expect(calls).toContain("/api/install");
    expect(calls).toContain("/api/install/attempt/ack");
    expect(installCalls).toEqual([{ name: "time", attempt: { generation: "0", key: expect.stringMatching(/^[a-f0-9]{32}$/) } }]);
  });

  it("treats a 200 {warning} install as success and surfaces the warning (bot PR #494 P2)", async () => {
    let statusCallCount = 0;
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("time")] }),
        "/api/status": () => {
          statusCallCount += 1;
          return statusCallCount === 1
            ? jsonResponse(200, [] as DaemonStatus[])
            : jsonResponse(200, [
                { server: "time", daemon: "default", port: 9131, state: "Running" } as DaemonStatus,
              ]);
        },
        "/api/server/readiness": () => readyReadiness("time"),
        // The shipped manifest installed, but a shadowing disk copy was ignored:
        // 200 + a warning body instead of 204. Must NOT fall to the error path.
        "/api/install": () =>
          jsonResponse(200, {
            warning: `disk manifest for shipped server "time" is ignored; rename your copy to customize`,
          }),
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    const installBtn = await screen.findByTestId("catalog-install-time");
    fireEvent.click(installBtn);
    const confirmBtn = await screen.findByTestId("catalog-install-confirm-time");
    await waitFor(() => expect((confirmBtn as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(confirmBtn);

    // Installed badge appears (200 is success) AND the warning is surfaced;
    // no bogus "OK" error row.
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-installed-time")).toBeTruthy();
    });
    expect(screen.queryByTestId("catalog-error-time")).toBeNull();
    const warn = await screen.findByTestId("catalog-install-warning-time");
    expect(warn.textContent).toContain("is ignored");
  });

  it("shows an inline error and keeps the Install button when /api/install fails", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("time")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/server/readiness": () => readyReadiness("time"),
        "/api/install": () =>
          jsonResponse(500, { error: "supervisor unavailable", code: "INSTALL_FAILED" }),
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    const installBtn = (await screen.findByTestId("catalog-install-time")) as HTMLButtonElement;
    fireEvent.click(installBtn);
    // Confirm inside the gate runs the POST that fails.
    const confirmBtn = await screen.findByTestId("catalog-install-confirm-time");
    await waitFor(() => expect((confirmBtn as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(confirmBtn);

    await waitFor(() => {
      expect(screen.queryByTestId("catalog-error-time")).toBeTruthy();
    });
    expect(screen.getByTestId("catalog-error-time").textContent).toContain(
      "supervisor unavailable",
    );
    // Row did not crash: the Install button is still present and re-enabled.
    const retryBtn = screen.getByTestId("catalog-install-time") as HTMLButtonElement;
    expect(retryBtn.textContent).toBe("Install");
    expect(retryBtn.disabled).toBe(false);
  });

  // ── SEAM-C: pre-install readiness gate (epic install-and-it-works, area 2) ──

  it("opens the readiness gate on Install click (does NOT POST /api/install yet)", async () => {
    const installCalls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("time")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/server/readiness": () => readyReadiness("time"),
        "/api/install": () => {
          installCalls.push("POST");
          return noContentResponse();
        },
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    fireEvent.click(await screen.findByTestId("catalog-install-time"));

    // The gate (with its readiness panel + Confirm/Cancel) renders…
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-readiness-gate-time")).toBeTruthy();
    });
    expect(screen.queryByTestId("catalog-install-confirm-time")).toBeTruthy();
    // …and NO install POST has fired yet (only the readiness GET).
    expect(installCalls).toEqual([]);
  });


  it("keeps Confirm install disabled until readiness completes", async () => {
    let resolveReadiness!: (response: Response) => void;
    const readinessPending = new Promise<Response>((resolve) => {
      resolveReadiness = resolve;
    });
    const installCalls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("time")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/server/readiness": () => readinessPending,
        "/api/install": () => {
          installCalls.push("POST");
          return noContentResponse();
        },
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    fireEvent.click(await screen.findByTestId("catalog-install-time"));

    const confirm = (await screen.findByTestId(
      "catalog-install-confirm-time",
    )) as HTMLButtonElement;
    expect(confirm.disabled).toBe(true);
    fireEvent.click(confirm);
    expect(installCalls).toEqual([]);

    resolveReadiness(readyReadiness("time"));
    await waitFor(() => expect(confirm.disabled).toBe(false));
  });

  it("disables Confirm install while a blocker is present (honest UX)", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("gdb-mcp")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/server/readiness": () =>
          jsonResponse(200, {
            server: "gdb-mcp",
            ready: false,
            requirements: [
              { name: "binary: gdb", ok: false, optional: false, reason: "not found", fix: "Install gdb" },
            ],
          }),
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    fireEvent.click(await screen.findByTestId("catalog-install-gdb-mcp"));

    const confirm = (await screen.findByTestId(
      "catalog-install-confirm-gdb-mcp",
    )) as HTMLButtonElement;
    // Blocker present → Confirm disabled, blocker count + guided Fix shown.
    await waitFor(() => expect(confirm.disabled).toBe(true));
    await waitFor(() => expect(confirm.textContent).toContain("blocker"));
    expect(screen.getByText("Install gdb")).toBeTruthy();
  });

  it("renders the Set-secret + Open-Secrets affordance for an unset optional secret and enables Install", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("wolfram")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/server/readiness": () =>
          jsonResponse(200, {
            server: "wolfram",
            // Optional secret unset → ready stays true (advisory, non-blocking).
            ready: true,
            requirements: [
              { name: "secret: WOLFRAM_APP_ID", ok: false, optional: true, reason: "not set", fix: "Enter it" },
            ],
          }),
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    fireEvent.click(await screen.findByTestId("catalog-install-wolfram"));

    // The "Set <key>" button + the "Open Secrets" deep-link both render.
    const setBtn = await screen.findByTestId("catalog-secret-set-WOLFRAM_APP_ID");
    expect(setBtn).toBeTruthy();
    const openLink = screen.getByTestId(
      "catalog-secret-open-secrets-WOLFRAM_APP_ID",
    ) as HTMLAnchorElement;
    expect(openLink.getAttribute("href")).toBe("#/secrets?key=WOLFRAM_APP_ID");
    // The inline password input (AddServer model) is NOT used in the Catalog flow.
    expect(screen.queryByTestId("readiness-secret-input-WOLFRAM_APP_ID")).toBeNull();
    // An optional unset secret is advisory → Confirm install is ENABLED.
    const confirm = screen.getByTestId("catalog-install-confirm-wolfram") as HTMLButtonElement;
    expect(confirm.disabled).toBe(false);
    expect(confirm.textContent).toBe("Install");
  });

  it("opens AddSecretModal pre-filled when Set <key> is clicked and re-checks readiness on save", async () => {
    let readinessCalls = 0;
    let secretAdded = false;
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("wolfram")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/server/readiness": () => {
          readinessCalls += 1;
          // After the secret is added, the second readiness fetch reports it set.
          return jsonResponse(200, {
            server: "wolfram",
            ready: true,
            requirements: [
              {
                name: "secret: WOLFRAM_APP_ID",
                ok: secretAdded,
                optional: true,
                reason: secretAdded ? undefined : "not set",
              },
            ],
          });
        },
        // AddSecretModal POSTs here (201 = created). Reuse — no new handler.
        "/api/secrets": (init) => {
          if ((init?.method ?? "GET") === "POST") {
            secretAdded = true;
            return new Response("{}", { status: 201, headers: { "Content-Type": "application/json" } });
          }
          return jsonResponse(200, { vault_state: "ok", secrets: [], manifest_errors: [] });
        },
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    fireEvent.click(await screen.findByTestId("catalog-install-wolfram"));

    fireEvent.click(await screen.findByTestId("catalog-secret-set-WOLFRAM_APP_ID"));
    // AddSecretModal opens pre-filled with the key (name input disabled + valued).
    // The modal remounts keyed on the chosen key, so the prefill lands async.
    await waitFor(() => {
      const m = screen.getByTestId("add-secret-modal") as HTMLDialogElement;
      const ni = m.querySelector('input[type="text"]') as HTMLInputElement;
      expect(ni.value).toBe("WOLFRAM_APP_ID");
      expect(ni.disabled).toBe(true);
    });

    const beforeSaveCalls = readinessCalls;
    const modal = screen.getByTestId("add-secret-modal");
    const valueInput = modal.querySelector('input[type="password"]') as HTMLInputElement;
    fireEvent.input(valueInput, { target: { value: "the-app-id" } });
    fireEvent.submit(modal.querySelector("form")!);

    // After save the gate re-fetches readiness (so the row flips to satisfied).
    await waitFor(() => expect(readinessCalls).toBeGreaterThan(beforeSaveCalls));
  });

  it("Cancel closes the readiness gate without installing", async () => {
    const installCalls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("time")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/server/readiness": () => readyReadiness("time"),
        "/api/install": () => {
          installCalls.push("POST");
          return noContentResponse();
        },
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    fireEvent.click(await screen.findByTestId("catalog-install-time"));
    fireEvent.click(await screen.findByTestId("catalog-install-cancel-time"));

    await waitFor(() => {
      expect(screen.queryByTestId("catalog-readiness-gate-time")).toBeNull();
    });
    // The plain Install button is back; no POST fired.
    expect(screen.queryByTestId("catalog-install-time")).toBeTruthy();
    expect(installCalls).toEqual([]);
  });

  it("renders the empty-state when /api/catalog returns an empty list", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-empty")).toBeTruthy();
    });
    expect(screen.getByTestId("catalog-empty").textContent).toContain(
      "No supported servers found",
    );
    // No card grid in the empty state.
    expect(screen.queryByTestId("catalog-cards")).toBeNull();
  });

  it("renders an error banner when /api/catalog fails", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () =>
          jsonResponse(500, { error: "internal error listing catalog", code: "CATALOG_LIST_FAILED" }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    const banner = await screen.findByTestId("catalog-error");
    expect(banner.textContent).toContain("internal error listing catalog");
  });

  // ---- §10 v2b: search/filter ----

  it("filters the shipped-server cards by name + description as the operator types", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () =>
          jsonResponse(200, {
            catalog: [
              entry("serena", "Semantic code toolkit — LSP-backed symbol search."),
              entry("memory", "Persistent knowledge-graph memory across sessions."),
              entry("time", "Clock and timezone helpers."),
            ],
          }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    const search = (await screen.findByTestId("catalog-search")) as HTMLInputElement;

    // Match by name substring → only serena remains.
    fireEvent.input(search, { target: { value: "seren" } });
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-card-memory")).toBeNull();
    });
    expect(screen.queryByTestId("catalog-card-serena")).toBeTruthy();
    expect(screen.queryByTestId("catalog-card-time")).toBeNull();

    // Match by description substring (case-insensitive) → only memory.
    fireEvent.input(search, { target: { value: "KNOWLEDGE-GRAPH" } });
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-card-memory")).toBeTruthy();
    });
    expect(screen.queryByTestId("catalog-card-serena")).toBeNull();

    // No matches → the no-matches empty state, no card grid.
    fireEvent.input(search, { target: { value: "zzz-nope" } });
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-no-matches")).toBeTruthy();
    });
    expect(screen.queryByTestId("catalog-cards")).toBeNull();

    // Clearing the query restores every card.
    fireEvent.input(search, { target: { value: "" } });
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-card-time")).toBeTruthy();
    });
    expect(screen.queryByTestId("catalog-card-serena")).toBeTruthy();
    expect(screen.queryByTestId("catalog-card-memory")).toBeTruthy();
  });

  // ---- §10 v2b: uninstall-from-card ----

  it("uninstalls an installed server via DELETE /api/install/:server after confirm", async () => {
    let statusCallCount = 0;
    const deleteCalls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => {
          statusCallCount += 1;
          // First load: memory running (installed). After uninstall: gone.
          return statusCallCount === 1
            ? jsonResponse(200, [runningMemory])
            : jsonResponse(200, [] as DaemonStatus[]);
        },
        // DELETE /api/install/memory returns 200 with the uninstall report.
        "/api/install/": (init) => {
          deleteCalls.push(init?.method ?? "");
          return jsonResponse(200, {
            uninstall_results: {
              server: "memory",
              tasks_deleted: ["\\mcp-local-hub-memory-default"],
              task_delete_warns: [],
              clients_updated: [],
              client_warns: [],
            },
          });
        },
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );
    const fetchSpy = globalThis.fetch as unknown as ReturnType<typeof vi.fn>;

    render(<CatalogScreen />);
    // memory starts installed → Uninstall affordance present.
    const uninstallBtn = await screen.findByTestId("catalog-uninstall-memory");
    fireEvent.click(uninstallBtn);

    // Confirm gate appears; click it to issue the DELETE.
    const confirmBtn = await screen.findByTestId("catalog-uninstall-confirm-memory");
    fireEvent.click(confirmBtn);

    // After the DELETE + status refresh, memory is no longer installed →
    // the Install button reappears (and the installed badge is gone).
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-install-memory")).toBeTruthy();
    });
    expect(screen.queryByTestId("catalog-installed-memory")).toBeNull();

    // The DELETE carried the server name on the path.
    const calls = fetchSpy.mock.calls.map((c) =>
      typeof c[0] === "string" ? c[0] : c[0]?.toString(),
    );
    expect(calls).toContain("/api/install/memory");
    expect(deleteCalls).toEqual(["DELETE"]);
  });

  it("cancelling the uninstall confirm leaves the server installed and fires no DELETE", async () => {
    const deleteCalls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [runningMemory]),
        "/api/install/": (init) => {
          deleteCalls.push(init?.method ?? "");
          return jsonResponse(200, { uninstall_results: {} });
        },
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    const uninstallBtn = await screen.findByTestId("catalog-uninstall-memory");
    fireEvent.click(uninstallBtn);
    const cancelBtn = await screen.findByTestId("catalog-uninstall-cancel-memory");
    fireEvent.click(cancelBtn);

    // Back to the plain Uninstall affordance; still installed; no DELETE.
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-uninstall-memory")).toBeTruthy();
    });
    expect(screen.queryByTestId("catalog-installed-memory")).toBeTruthy();
    expect(deleteCalls).toEqual([]);
  });

  it("shows an inline error and keeps the row when the uninstall DELETE fails", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [runningMemory]),
        "/api/install/": () =>
          jsonResponse(500, { error: "load manifest memory: not found", code: "UNINSTALL_FAILED" }),
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    fireEvent.click(await screen.findByTestId("catalog-uninstall-memory"));
    fireEvent.click(await screen.findByTestId("catalog-uninstall-confirm-memory"));

    await waitFor(() => {
      expect(screen.queryByTestId("catalog-uninstall-error-memory")).toBeTruthy();
    });
    expect(screen.getByTestId("catalog-uninstall-error-memory").textContent).toContain(
      "load manifest memory: not found",
    );
    // Row survives: still installed, Uninstall affordance still present.
    expect(screen.queryByTestId("catalog-installed-memory")).toBeTruthy();
    expect(screen.queryByTestId("catalog-uninstall-memory")).toBeTruthy();
  });

  // ---- §B #1 Store: marketplace one-click install ----

  it("renders the marketplace section with one-click install entries from /api/marketplace", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace": () =>
          jsonResponse(200, {
            entries: [
              mpEntry(
                "filesystem",
                "Filesystem",
                "Read/write files within allowed roots.",
                ["files", "core"],
                "https://example.com/fs",
                "stdio",
              ),
              mpEntry("git", "Git", "Git repository tooling."),
            ],
          }),
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-cards")).toBeTruthy();
    });
    // Summary now lives in an on-demand InfoTip (ⓘ) next to the entry name —
    // its prose is on the trigger's `title` attribute, not inline body text.
    // The one-click "Add to hub" action replaces the old read-only
    // Generate-CLI hint.
    expect(
      screen.getByTestId("catalog-marketplace-summary-filesystem").getAttribute("title"),
    ).toContain("Read/write files within allowed roots.");
    expect(screen.getByTestId("catalog-marketplace-hub-filesystem").textContent).toContain(
      "Add to hub",
    );
    // Homepage link carries the safe external-link attrs.
    const homepage = screen.getByTestId(
      "catalog-marketplace-homepage-filesystem",
    ) as HTMLAnchorElement;
    expect(homepage.getAttribute("href")).toBe("https://example.com/fs");
    expect(homepage.getAttribute("rel")).toBe("noopener noreferrer");
    expect(homepage.getAttribute("target")).toBe("_blank");
    // A second entry renders too.
    expect(screen.queryByTestId("catalog-marketplace-card-git")).toBeTruthy();
  });

  it("a marketplace entry already running per /api/status shows Installed, no install affordance", async () => {
    // `fetch` is a shipped hub daemon AND a marketplace catalog entry. When
    // /api/status reports it running, the marketplace card must render an
    // "Installed" badge instead of an install button — otherwise clicking
    // install hits NAME_CONFLICT and absurdly offers to install "fetch-2".
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        // fetch is running; not-installed is not.
        "/api/status": () =>
          jsonResponse(200, [
            { server: "fetch", daemon: "default", port: 9131, state: "Running" } as DaemonStatus,
          ]),
        "/api/marketplace": () =>
          jsonResponse(200, {
            entries: [
              mpEntry("fetch", "Fetch", "Fetch a URL and convert to markdown.", [], "", "stdio"),
              mpEntry("not-installed", "Not Installed", "Some other server.", [], "", "stdio"),
            ],
          }),
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-cards")).toBeTruthy();
    });
    // fetch → Installed badge, NO install affordance (no "Add to hub" button,
    // no direct toggle).
    expect(screen.getByTestId("catalog-marketplace-installed-badge-fetch").textContent).toBe(
      "installed",
    );
    expect(screen.queryByTestId("catalog-marketplace-hub-fetch")).toBeNull();
    expect(screen.queryByTestId("catalog-marketplace-install-fetch")).toBeNull();
    expect(screen.queryByTestId("catalog-marketplace-direct-toggle-fetch")).toBeNull();
    // not-installed → install affordance present, NO Installed badge.
    expect(screen.queryByTestId("catalog-marketplace-installed-badge-not-installed")).toBeNull();
    expect(screen.getByTestId("catalog-marketplace-hub-not-installed").textContent).toContain(
      "Add to hub",
    );
  });

  it("a stdio entry shows HUB-ONLY (no Install-directly toggle)", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace": () =>
          jsonResponse(200, { entries: [mpEntry("git", "Git", "x", [], "", "stdio")] }),
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-hub-git")).toBeTruthy();
    });
    // Hub action present; direct-mode toggle ABSENT for a stdio entry (the
    // two-tier rule — stdio installs only via the shared hub daemon).
    expect(screen.getByTestId("catalog-marketplace-hub-git").textContent).toContain("Add to hub");
    expect(screen.queryByTestId("catalog-marketplace-direct-toggle-git")).toBeNull();
  });

  it("an http entry shows BOTH hub + direct modes", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace": () =>
          jsonResponse(200, { entries: [mpEntry("remote", "Remote", "x", [], "", "http")] }),
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-hub-remote")).toBeTruthy();
    });
    // Both modes are offered for an http entry.
    expect(screen.queryByTestId("catalog-marketplace-hub-remote")).toBeTruthy();
    expect(screen.queryByTestId("catalog-marketplace-direct-toggle-remote")).toBeTruthy();
    // The client multiselect is collapsed until the toggle is clicked.
    expect(screen.queryByTestId("catalog-marketplace-direct-panel-remote")).toBeNull();
  });

  it("direct toggle aria-controls only references the panel when expanded (no dangling ref)", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace": () =>
          jsonResponse(200, { entries: [mpEntry("remote", "Remote", "x", [], "", "http")] }),
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    const toggle = await screen.findByTestId("catalog-marketplace-direct-toggle-remote");
    // Collapsed: aria-expanded=false AND no aria-controls (the panel is not in the
    // DOM, so a static aria-controls would dangle — review fix).
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(toggle.getAttribute("aria-controls")).toBeNull();
    // Expanded: aria-expanded=true AND aria-controls resolves to the rendered panel.
    fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    const panelId = toggle.getAttribute("aria-controls");
    expect(panelId).toBe("catalog-marketplace-direct-panel-remote");
    expect(document.getElementById(panelId!)).toBeTruthy();
  });

  it("hub install POSTs {id, mode:'hub'} and reflects the 201 success", async () => {
    const bodies: unknown[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace/install": (init) => {
          bodies.push(JSON.parse(String(init?.body)));
          return jsonResponse(201, { name: "git", port: 9201, mode: "hub" });
        },
        "/api/marketplace": () =>
          jsonResponse(200, { entries: [mpEntry("git", "Git", "x", [], "", "stdio")] }),
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    const hubBtn = await screen.findByTestId("catalog-marketplace-hub-git");
    fireEvent.click(hubBtn);

    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-installed-git")).toBeTruthy();
    });
    expect(screen.getByTestId("catalog-marketplace-installed-git").textContent).toContain("git");
    expect(screen.getByTestId("catalog-marketplace-installed-git").textContent).toContain("9201");
    // The POST body carried the id + hub mode.
    expect(bodies[0]).toMatchObject({ id: "git", mode: "hub" });
  });

  it("hub install renders the 201 body's warnings as a non-error notice", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace/install": () =>
          jsonResponse(201, {
            name: "filesystem",
            port: 9301,
            mode: "hub",
            warnings: [
              "kind:global server: ${workspaceFolder} was frozen to the current working directory",
            ],
          }),
        "/api/marketplace": () =>
          jsonResponse(200, {
            entries: [mpEntry("filesystem", "Filesystem", "x", [], "", "stdio")],
          }),
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    fireEvent.click(await screen.findByTestId("catalog-marketplace-hub-filesystem"));

    // The install succeeded AND the operator-facing warning is rendered as a
    // distinct notice block (not folded into the success line, not a danger error).
    const notice = await screen.findByTestId(
      "catalog-marketplace-install-warnings-filesystem",
    );
    expect(notice.textContent).toContain("${workspaceFolder} was frozen");
    // Still shows the success line in the same installed region.
    expect(
      screen.getByTestId("catalog-marketplace-installed-filesystem").textContent,
    ).toContain("filesystem");
  });

  it("hub install with no warnings renders no warning notice", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace/install": () =>
          jsonResponse(201, { name: "git", port: 9201, mode: "hub" }),
        "/api/marketplace": () =>
          jsonResponse(200, { entries: [mpEntry("git", "Git", "x", [], "", "stdio")] }),
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    fireEvent.click(await screen.findByTestId("catalog-marketplace-hub-git"));

    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-installed-git")).toBeTruthy();
    });
    // No `warnings` in the 201 body (and the absent field defaults to []) → no notice.
    expect(
      screen.queryByTestId("catalog-marketplace-install-warnings-git"),
    ).toBeNull();
  });

  it("hub install 409 NAME_CONFLICT offers a one-click suggested-name retry", async () => {
    const bodies: unknown[] = [];
    let installCall = 0;
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace/install": (init) => {
          bodies.push(JSON.parse(String(init?.body)));
          installCall += 1;
          // First attempt: name conflict. Retry under the suggested name: 201.
          return installCall === 1
            ? jsonResponse(409, { error_code: "NAME_CONFLICT", suggested_name: "git-2" })
            : jsonResponse(201, { name: "git-2", port: 9202, mode: "hub" });
        },
        "/api/marketplace": () =>
          jsonResponse(200, { entries: [mpEntry("git", "Git", "x", [], "", "stdio")] }),
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    fireEvent.click(await screen.findByTestId("catalog-marketplace-hub-git"));

    // The conflict surfaces the suggested name + a one-click retry button.
    const retry = await screen.findByTestId("catalog-marketplace-conflict-retry-git");
    expect(retry.textContent).toContain("git-2");
    fireEvent.click(retry);

    // Retry under the suggested name succeeds.
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-installed-git")).toBeTruthy();
    });
    expect(screen.getByTestId("catalog-marketplace-installed-git").textContent).toContain("git-2");
    // Second POST carried name=git-2 (the suggested-name retry shape).
    expect(bodies[1]).toMatchObject({ id: "git", mode: "hub", name: "git-2" });
  });

  it.each([
    [409, "install", "Install pending", undefined],
    [500, "install", "Install pending", undefined],
    [500, "manifest_release", "Manifest cleanup or lock release failed", undefined],
    [500, "install", "Configuration applied", "committed_unverified"],
  ] as const)("preserves a created manifest after %s at %s", async (status, stage, label, commitState) => {
    let calls = 0;
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace/install": () => {
          calls++;
          return calls === 1
            ? jsonResponse(409, { error_code: "NAME_CONFLICT", suggested_name: "git-2" })
            : jsonResponse(status, {
                code: "MANIFEST_CREATED_INSTALL_PENDING",
                name: "git-2",
                stage,
                retryable: false,
                commit_state: commitState,
                error: "Operation interrupted",
              });
        },
        "/api/marketplace": () =>
          jsonResponse(200, { entries: [mpEntry("git", "Git", "x", [], "", "stdio")] }),
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    fireEvent.click(await screen.findByTestId("catalog-marketplace-hub-git"));
    fireEvent.click(await screen.findByTestId("catalog-marketplace-conflict-retry-git"));
    const link = await screen.findByRole("link", {
      name: commitState ? "Review server status" : "Servers",
    });
    expect(link.getAttribute("href")).toBe("#/servers");
    expect(link.parentElement?.textContent).toContain("git-2");
    expect(link.parentElement?.textContent).toContain(label);
    expect(link.parentElement?.textContent).toContain("Operation interrupted");
    expect(link.parentElement?.textContent?.includes("To finish installation")).toBe(!commitState);
    expect(screen.queryByTestId("catalog-marketplace-hub-git")).toBeNull();
    expect(screen.queryByTestId("catalog-marketplace-conflict-retry-git")).toBeNull();
    expect(screen.queryByTestId("catalog-marketplace-installed-git")).toBeNull();
    expect(calls).toBe(2);
  });

  it.each(["connection loss", "unrecognized 500"])("reviews the renamed target after reload and %s", async (failure) => {
    const writes: unknown[] = [];
    const reads: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/manifest/get?name=git-2": () => {
          reads.push("git-2");
          return jsonResponse(200, { yaml: "name: git-2", hash: "disk-version" });
        },
        "/api/marketplace/install": (init) => {
          writes.push(JSON.parse(String(init?.body)));
          if (writes.length === 1) {
            return jsonResponse(409, { error_code: "NAME_CONFLICT", suggested_name: "git-2" });
          }
          if (failure === "connection loss") throw new TypeError("connection reset");
          return jsonResponse(500, { code: "UNKNOWN_ERROR" });
        },
        "/api/marketplace": () =>
          jsonResponse(200, { entries: [mpEntry("git", "Git", "x", [], "", "stdio")] }),
      }) as unknown as typeof fetch,
    );
    const view = render(<CatalogScreen />);
    fireEvent.click(await screen.findByTestId("catalog-marketplace-hub-git"));
    fireEvent.click(await screen.findByTestId("catalog-marketplace-conflict-retry-git"));
    await screen.findByText(/Creation could not be confirmed/);
    view.unmount();

    render(<CatalogScreen />);
    const check = await screen.findByRole("button", { name: "Check manifest" });
    expect(screen.queryByTestId("catalog-marketplace-hub-git")).toBeNull();
    fireEvent.click(check);
    const link = await screen.findByRole("link", { name: "Open existing manifest" });
    expect(link.getAttribute("href")).toBe("#/edit-server?name=git-2");
    expect(reads).toEqual(["git-2"]);
    expect(writes).toEqual([{ id: "git", mode: "hub" }, { id: "git", mode: "hub", name: "git-2" }]);
  });

  it("direct mode: client multiselect + POST {mode:'direct', clients:[…]} shape", async () => {
    const bodies: unknown[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace/install": (init) => {
          bodies.push(JSON.parse(String(init?.body)));
          return jsonResponse(200, {
            clients_updated: ["claude-code", "cursor"],
            clients_failed: [],
            mode: "direct",
          });
        },
        "/api/marketplace": () =>
          jsonResponse(200, { entries: [mpEntry("remote", "Remote", "x", [], "", "http")] }),
        "/api/client-capabilities": urlNativeCapabilities,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    // Open the direct-mode panel.
    fireEvent.click(await screen.findByTestId("catalog-marketplace-direct-toggle-remote"));
    const panel = await screen.findByTestId("catalog-marketplace-direct-panel-remote");
    expect(panel).toBeTruthy();

    // The Install button is disabled until at least one client is picked.
    const installBtn = screen.getByTestId(
      "catalog-marketplace-direct-install-remote",
    ) as HTMLButtonElement;
    expect(installBtn.disabled).toBe(true);

    // Pick two clients, then install.
    fireEvent.click(screen.getByTestId("catalog-marketplace-client-remote-claude-code"));
    fireEvent.click(screen.getByTestId("catalog-marketplace-client-remote-cursor"));
    await waitFor(() => {
      expect((screen.getByTestId("catalog-marketplace-direct-install-remote") as HTMLButtonElement).disabled).toBe(false);
    });
    fireEvent.click(screen.getByTestId("catalog-marketplace-direct-install-remote"));

    // The result lists the updated clients.
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-direct-result-remote")).toBeTruthy();
    });
    expect(screen.getByTestId("catalog-marketplace-direct-updated-remote").textContent).toContain(
      "claude-code",
    );
    // The POST carried mode:direct + the selected client list.
    expect(bodies[0]).toMatchObject({ id: "remote", mode: "direct" });
    const sent = bodies[0] as { clients?: string[] };
    expect(sent.clients).toEqual(expect.arrayContaining(["claude-code", "cursor"]));
  });

  it("direct mode 207 partial renders both updated + failed clients", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace/install": () =>
          jsonResponse(207, {
            clients_updated: ["claude-code"],
            clients_failed: [{ client: "vscode", error: "config file is a symlink" }],
            mode: "direct",
          }),
        "/api/marketplace": () =>
          jsonResponse(200, { entries: [mpEntry("remote", "Remote", "x", [], "", "http")] }),
        "/api/client-capabilities": urlNativeCapabilities,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    fireEvent.click(await screen.findByTestId("catalog-marketplace-direct-toggle-remote"));
    fireEvent.click(await screen.findByTestId("catalog-marketplace-client-remote-claude-code"));
    fireEvent.click(screen.getByTestId("catalog-marketplace-direct-install-remote"));

    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-direct-failed-remote")).toBeTruthy();
    });
    expect(screen.getByTestId("catalog-marketplace-direct-updated-remote").textContent).toContain(
      "claude-code",
    );
    expect(screen.getByTestId("catalog-marketplace-direct-failed-remote").textContent).toContain(
      "vscode",
    );
    expect(screen.getByTestId("catalog-marketplace-direct-failed-remote").textContent).toContain(
      "config file is a symlink",
    );
  });

  it("direct multiselect offers ONLY URL-native clients, never a relay-stdio client (Finding 2)", async () => {
    // Regression guard: pre-fix the direct multiselect rendered all ~46
    // clients including relay-stdio adapters (aider/zencoder/pi/pochi) whose
    // AddEntry rejects a URL-only entry, so a direct install into them
    // deterministically failed. The list now derives from the backend
    // /api/client-capabilities direct_installable set (= !IsRelayStdio).
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace": () =>
          jsonResponse(200, { entries: [mpEntry("remote", "Remote", "x", [], "", "http")] }),
        "/api/client-capabilities": urlNativeCapabilities,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    fireEvent.click(await screen.findByTestId("catalog-marketplace-direct-toggle-remote"));
    await screen.findByTestId("catalog-marketplace-direct-panel-remote");

    // Every URL-native client renders a checkbox.
    for (const c of ["claude-code", "codex-cli", "cursor", "gemini-cli", "qwen-cli", "vscode"]) {
      expect(screen.queryByTestId(`catalog-marketplace-client-remote-${c}`)).toBeTruthy();
    }
    // A relay-stdio client is NOT offered (would reject a URL-only install).
    expect(screen.queryByTestId("catalog-marketplace-client-remote-aider")).toBeNull();
    expect(screen.queryByTestId("catalog-marketplace-client-remote-zencoder")).toBeNull();
    expect(screen.queryByTestId("catalog-marketplace-client-remote-pi")).toBeNull();
  });

  it("surfaces an inline error when the install POST fails (e.g. 502 catalog unavailable)", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace/install": () =>
          jsonResponse(502, { error: "marketplace catalog unavailable", code: "CATALOG_UNAVAILABLE" }),
        "/api/marketplace": () =>
          jsonResponse(200, { entries: [mpEntry("git", "Git", "x", [], "", "stdio")] }),
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    fireEvent.click(await screen.findByTestId("catalog-marketplace-hub-git"));

    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-error-git")).toBeTruthy();
    });
    expect(screen.getByTestId("catalog-marketplace-error-git").textContent).toContain(
      "marketplace catalog unavailable",
    );
    // The row survives: the hub button is present + re-enabled for a retry.
    const hubBtn = screen.getByTestId("catalog-marketplace-hub-git") as HTMLButtonElement;
    expect(hubBtn.disabled).toBe(false);
  });

  it("does NOT render a homepage link when the marketplace homepage is not http(s) (untrusted-registry XSS guard)", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace": () =>
          jsonResponse(200, {
            entries: [mpEntry("evil", "Evil", "x", [], "javascript:alert(1)")],
          }),
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-card-evil")).toBeTruthy();
    });
    // The hostile non-http(s) homepage must NOT produce a rendered link.
    expect(screen.queryByTestId("catalog-marketplace-homepage-evil")).toBeNull();
  });

  it("renders the marketplace empty notice when /api/marketplace is empty", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-empty")).toBeTruthy();
    });
    expect(screen.queryByTestId("catalog-marketplace-cards")).toBeNull();
  });

  // ---- §B: marketplace force-refresh button ----

  it("renders a Refresh button in the marketplace section", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    const refreshBtn = (await screen.findByTestId(
      "catalog-marketplace-refresh",
    )) as HTMLButtonElement;
    expect(refreshBtn.textContent).toBe("Refresh");
    expect(refreshBtn.disabled).toBe(false);
  });

  it("clicking Refresh POSTs /api/marketplace/refresh and re-renders the returned entries", async () => {
    // The router-prefix order matters: "/api/marketplace/refresh" must be a
    // distinct key from "/api/marketplace" — fetchRouter matches the first
    // prefix key in insertion order, so the refresh key precedes the GET key.
    let marketplaceGetCount = 0;
    const refreshCalls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace/refresh": (init) => {
          refreshCalls.push(init?.method ?? "");
          // The force-refresh returns a NEW entry not present in the initial
          // GET, proving the section re-rendered from the refresh body.
          return jsonResponse(200, {
            entries: [mpEntry("git", "Git", "Git tooling.", [], "", "stdio")],
          });
        },
        "/api/marketplace": () => {
          marketplaceGetCount += 1;
          // Initial mount load: only `filesystem` is in the cache.
          return jsonResponse(200, {
            entries: [mpEntry("filesystem", "Filesystem", "Files.", [], "", "stdio")],
          });
        },
      }) as unknown as typeof fetch,
    );
    const fetchSpy = globalThis.fetch as unknown as ReturnType<typeof vi.fn>;

    render(<CatalogScreen />);
    // Initial state: only the cached `filesystem` entry.
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-card-filesystem")).toBeTruthy();
    });
    expect(screen.queryByTestId("catalog-marketplace-card-git")).toBeNull();

    fireEvent.click(await screen.findByTestId("catalog-marketplace-refresh"));

    // After the refresh, the section shows the NEW `git` entry and the old
    // `filesystem` entry is gone (the refresh body wholly replaces the list).
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-card-git")).toBeTruthy();
    });
    expect(screen.queryByTestId("catalog-marketplace-card-filesystem")).toBeNull();

    // The button issued exactly one POST to the refresh route; the cached GET
    // was NOT re-fetched (the refresh body is authoritative, no extra GET).
    expect(refreshCalls).toEqual(["POST"]);
    expect(marketplaceGetCount).toBe(1);
    const calls = fetchSpy.mock.calls.map((c) =>
      typeof c[0] === "string" ? c[0] : c[0]?.toString(),
    );
    expect(calls).toContain("/api/marketplace/refresh");
  });

  it("shows an inline error and keeps the Refresh button when /api/marketplace/refresh 500s", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace/refresh": () =>
          jsonResponse(500, {
            error: "marketplace refresh failed",
            code: "MARKETPLACE_REFRESH_FAILED",
          }),
        "/api/marketplace": () =>
          jsonResponse(200, {
            entries: [mpEntry("filesystem", "Filesystem", "Files.", [], "", "stdio")],
          }),
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    fireEvent.click(await screen.findByTestId("catalog-marketplace-refresh"));

    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-refresh-error")).toBeTruthy();
    });
    expect(screen.getByTestId("catalog-marketplace-refresh-error").textContent).toContain(
      "marketplace refresh failed",
    );
    // The section survives: the original cached entry stays and the Refresh
    // button is re-enabled for a retry.
    expect(screen.queryByTestId("catalog-marketplace-card-filesystem")).toBeTruthy();
    const retryBtn = screen.getByTestId("catalog-marketplace-refresh") as HTMLButtonElement;
    expect(retryBtn.textContent).toBe("Refresh");
    expect(retryBtn.disabled).toBe(false);
  });

  it("Refresh carries readme_url + manual_install through for a docs-only row (DTO round-trip)", async () => {
    // bot #446 P2: the refresh normalizer (refreshMarketplace) previously dropped
    // readme_url + manual_install, so a refreshed docs-only row rendered just the
    // badge — no Readme link, no setup steps. The refresh body here returns a FULL
    // docs-only row; after Refresh the Readme link + setup steps MUST render.
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace/refresh": () =>
          jsonResponse(200, {
            entries: [],
            // S4: docs-only rows arrive in the SEPARATE docs_only[] array.
            docs_only: [
              {
                id: "cubase",
                name: "cubase (docs-only)",
                summary: "summary for cubase",
                categories: ["music", "daw"],
                homepage: "https://github.com/example/cubase",
                readme_url: "https://raw.githubusercontent.com/example/cubase/main/README.md",
                manual_install: "git clone https://github.com/example/cubase and follow the README.",
              },
            ],
          }),
        // Initial mount load: empty marketplace so only the refresh body provides
        // the docs-only row (proves the refresh DTO, not the initial-load).
        "/api/marketplace": () => jsonResponse(200, { entries: [], docs_only: [] }),
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    // Initial state: empty marketplace (no docs-only card yet).
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-empty")).toBeTruthy();
    });

    fireEvent.click(await screen.findByTestId("catalog-marketplace-refresh"));

    // After refresh the docs-only row renders WITH the readme link + setup steps —
    // proving the refresh normalizer carried both fields through.
    const readme = (await screen.findByTestId(
      "catalog-marketplace-docs-only-readme-cubase",
    )) as HTMLAnchorElement;
    expect(readme.getAttribute("href")).toBe(
      "https://raw.githubusercontent.com/example/cubase/main/README.md",
    );
    expect(screen.getByTestId("catalog-marketplace-docs-only-steps-cubase").textContent).toContain(
      "git clone https://github.com/example/cubase",
    );
    // And still NO install affordance (docs-only is install-inert).
    expect(screen.queryByTestId("catalog-marketplace-hub-cubase")).toBeNull();
  });

  // --- D-3 tri-state browse probe_state render branches (CHANGE A-frontend) ----
  //
  // The backend emits probe_state ∈ {ready, inert-blocked, inert-unknown}. The
  // Catalog renders ONE of two surfaces from it:
  //   ready          → install affordance (no extra tooltip)
  //   inert-unknown  → install affordance + a "clicking install verifies it"
  //                    tooltip on the hub button (the files[]/path-shaped probe
  //                    the browse path deferred; the real probe runs at install)
  //   inert-blocked  → greyed "probe to enable" badge, NO install affordance
  //
  // mpProbe builds a marketplace row carrying availability + probe_state. The
  // backend always emits probe_state (not omitempty), so the wire row carries it.
  function mpProbe(id: string, availability: string, probe_state: string) {
    return {
      id,
      name: id,
      summary: `summary for ${id}`,
      categories: [] as string[],
      homepage: "",
      transport: "stdio",
      availability,
      probe_state,
    };
  }

  function renderWithMarketplace(rows: unknown[]) {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/client-capabilities": urlNativeCapabilities,
        "/api/marketplace": () => jsonResponse(200, { entries: rows, docs_only: [] }),
      }) as unknown as typeof fetch,
    );
    render(<CatalogScreen />);
  }

  // renderWithDocsOnly is the S4 counterpart: it serves the rows in the SEPARATE
  // docs_only[] array (entries empty), exercising the docs-only pointer render path.
  function renderWithDocsOnly(docsRows: unknown[]) {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/client-capabilities": urlNativeCapabilities,
        "/api/marketplace": () => jsonResponse(200, { entries: [], docs_only: docsRows }),
      }) as unknown as typeof fetch,
    );
    render(<CatalogScreen />);
  }

  it("probe_state=ready renders the install affordance (no inert-unknown tooltip)", async () => {
    renderWithMarketplace([mpProbe("readyrow", "watch", "ready")]);
    const hub = await screen.findByTestId("catalog-marketplace-hub-readyrow");
    expect(hub.textContent).toContain("Add to hub");
    // The install block is present; the probe-to-enable badge is absent.
    expect(screen.queryByTestId("catalog-marketplace-install-readyrow")).toBeTruthy();
    expect(screen.queryByTestId("catalog-marketplace-probe-to-enable-readyrow")).toBeNull();
    // A pure "ready" row carries NO inert-unknown verify tooltip.
    expect(hub.getAttribute("title")).toBeNull();
  });

  it("probe_state=inert-unknown renders install + the verify-on-install tooltip", async () => {
    renderWithMarketplace([mpProbe("unknownrow", "disabled-until-probe", "inert-unknown")]);
    const hub = await screen.findByTestId("catalog-marketplace-hub-unknownrow");
    // Install IS offered (the browse path deferred the file/path probe; the real
    // probe runs at install) — NOT greyed.
    expect(screen.queryByTestId("catalog-marketplace-install-unknownrow")).toBeTruthy();
    expect(screen.queryByTestId("catalog-marketplace-probe-to-enable-unknownrow")).toBeNull();
    // The hub button carries the explanatory tooltip.
    expect(hub.getAttribute("title")).toContain(
      "host app not auto-detected; clicking install verifies it",
    );
  });

  it("probe_state=inert-blocked renders the greyed 'probe to enable' badge, no install", async () => {
    renderWithMarketplace([mpProbe("blockedrow", "watch", "inert-blocked")]);
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-probe-to-enable-blockedrow")).toBeTruthy();
    });
    // No install affordance for a provably-blocked row.
    expect(screen.queryByTestId("catalog-marketplace-install-blockedrow")).toBeNull();
    expect(screen.queryByTestId("catalog-marketplace-hub-blockedrow")).toBeNull();
  });

  it("legacy backend without probe_state falls back to probe_passes (fail-closed)", async () => {
    // An older backend that omits probe_state but emits the deprecated bool: a
    // watch row with probe_passes=false is greyed (legacyProbeState → inert-blocked);
    // probe_passes=true is installable (→ ready).
    renderWithMarketplace([
      {
        id: "legacyblocked",
        name: "legacyblocked",
        summary: "x",
        categories: [],
        homepage: "",
        transport: "stdio",
        availability: "watch",
        probe_passes: false,
      },
      {
        id: "legacyready",
        name: "legacyready",
        summary: "x",
        categories: [],
        homepage: "",
        transport: "stdio",
        availability: "watch",
        probe_passes: true,
      },
    ]);
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-marketplace-probe-to-enable-legacyblocked")).toBeTruthy();
    });
    expect(screen.queryByTestId("catalog-marketplace-install-legacyblocked")).toBeNull();
    expect(screen.queryByTestId("catalog-marketplace-install-legacyready")).toBeTruthy();
  });

  // --- S4: docs_only[] manual-install POINTER rows (separate top-level array) ---
  //
  // A docs-only row is a server the hub never installs (immature, git-clone-only,
  // macOS-only, or a LAN-bind risk). It arrives in the SEPARATE docs_only[] array
  // (NOT entries[]) — bot #446 P1 — and the Catalog renders a distinct "DOCS-ONLY"
  // badge + readme link + a "view setup" block carrying the manual_install steps,
  // and NO install affordance at all (no Add-to-hub, no Install-directly, no
  // probe-to-enable badge). The row has NO transport/probe fields.
  function mpDocsOnly(id: string) {
    return {
      id,
      name: `${id} (docs-only)`,
      summary: `summary for ${id}`,
      categories: ["music", "daw"],
      homepage: `https://github.com/example/${id}`,
      readme_url: `https://raw.githubusercontent.com/example/${id}/main/README.md`,
      manual_install: `git clone https://github.com/example/${id} and follow the README.`,
    };
  }

  it("docs-only row renders the manual-install pointer and NO install affordance", async () => {
    renderWithDocsOnly([mpDocsOnly("cubase")]);
    // The docs-only pointer card + badge render.
    const block = await screen.findByTestId("catalog-marketplace-docs-only-cubase");
    expect(block).toBeTruthy();
    expect(screen.getByTestId("catalog-marketplace-docs-only-badge-cubase").textContent).toContain(
      "DOCS-ONLY",
    );
    // Readme link carries the safe external-link attrs.
    const readme = screen.getByTestId(
      "catalog-marketplace-docs-only-readme-cubase",
    ) as HTMLAnchorElement;
    expect(readme.getAttribute("href")).toBe(
      "https://raw.githubusercontent.com/example/cubase/main/README.md",
    );
    expect(readme.getAttribute("rel")).toBe("noopener noreferrer");
    expect(readme.getAttribute("target")).toBe("_blank");
    // The manual_install steps render in the setup block.
    expect(screen.getByTestId("catalog-marketplace-docs-only-steps-cubase").textContent).toContain(
      "git clone https://github.com/example/cubase",
    );
    // NO install affordance of ANY kind for a docs-only row.
    expect(screen.queryByTestId("catalog-marketplace-install-cubase")).toBeNull();
    expect(screen.queryByTestId("catalog-marketplace-hub-cubase")).toBeNull();
    expect(screen.queryByTestId("catalog-marketplace-direct-toggle-cubase")).toBeNull();
    expect(screen.queryByTestId("catalog-marketplace-probe-to-enable-cubase")).toBeNull();
  });

  it("docs-only row still groups under its theme section alongside entries", async () => {
    // categories ["music","daw"] fold into the "Music & Audio" theme — a docs-only
    // pointer is a normal render-grouping citizen (PR #443), it just suppresses
    // install. Serve it in docs_only[] AND an installable entry under the same theme
    // to prove they co-group.
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () => jsonResponse(200, { catalog: [entry("memory")] }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/client-capabilities": urlNativeCapabilities,
        "/api/marketplace": () =>
          jsonResponse(200, {
            entries: [mpEntry("ableton", "Ableton", "x", ["music", "daw"], "", "stdio")],
            docs_only: [mpDocsOnly("logicpro")],
          }),
      }) as unknown as typeof fetch,
    );
    render(<CatalogScreen />);
    await screen.findByTestId("catalog-marketplace-docs-only-logicpro");
    expect(screen.queryByTestId("catalog-theme-section-Music & Audio")).toBeTruthy();
    // The docs-only pointer card and the installable entry card both render under
    // the same Music & Audio theme.
    expect(screen.getByTestId("catalog-marketplace-docs-only-logicpro")).toBeTruthy();
    expect(screen.getByTestId("catalog-marketplace-card-ableton")).toBeTruthy();
  });

  // A workspace-scoped catalog entry (mcp-language-server) can't be installed
  // via POST /api/install — the backend rejects it (refuseWorkspaceScopedInstall).
  // The Catalog must NOT offer a plain Install (which would always fail); it
  // routes to the Servers LSP register flow instead.
  it("routes a workspace-scoped server to the LSP register flow, not POST /api/install", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(
      fetchRouter({
        "/api/catalog": () =>
          jsonResponse(200, {
            catalog: [
              entry("memory"),
              entry(
                "mcp-language-server",
                "Language-server proxies per workspace",
                "workspace-scoped",
              ),
            ],
          }),
        "/api/status": () => jsonResponse(200, [] as DaemonStatus[]),
        "/api/marketplace": emptyMarketplace,
      }) as unknown as typeof fetch,
    );

    render(<CatalogScreen />);
    await waitFor(() => {
      expect(screen.queryByTestId("catalog-card-mcp-language-server")).toBeTruthy();
    });
    // No plain Install button for the workspace-scoped row (it would fail).
    expect(screen.queryByTestId("catalog-install-mcp-language-server")).toBeNull();
    // Instead, a "Set up LSP" affordance that links to the Servers screen.
    const setup = screen.getByTestId("catalog-setup-lsp-mcp-language-server");
    expect(setup.getAttribute("href")).toBe("#/servers");
    expect(setup.textContent).toContain("Set up LSP");
    // A non-workspace-scoped row still offers the normal Install affordance.
    expect(screen.getByTestId("catalog-install-memory")).toBeTruthy();
    expect(screen.queryByTestId("catalog-setup-lsp-memory")).toBeNull();
  });
});
