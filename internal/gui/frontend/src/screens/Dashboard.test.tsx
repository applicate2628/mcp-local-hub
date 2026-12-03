import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { render, waitFor, cleanup, fireEvent, act } from "@testing-library/preact";
import { DashboardScreen, formatUptime, formatBytes, nextAuditLockView } from "./Dashboard";
import type { AuditLockSnapshot, DaemonRecoverCorrelation } from "../api";
import type { DaemonStatus, ScanEntry } from "../types";

// happy-dom does not ship EventSource. Dashboard's bulk-action UI state
// is SSE-driven (PR #38: unified pipeline — backend publishes
// bulk-action events, frontend mirrors them). The stub captures
// listeners so tests can dispatch synthetic events that drive the same
// state transitions a real backend would.
type StubListener = (ev: MessageEvent) => void;
type StubLifecycleListener = ((ev: Event) => void) | null;
const stubInstances = new Set<StubEventSource>();
class StubEventSource {
  url: string;
  listeners = new Map<string, Set<StubListener>>();
  onopen: StubLifecycleListener = null;
  onerror: StubLifecycleListener = null;
  constructor(url: string) {
    this.url = url;
    stubInstances.add(this);
  }
  addEventListener(name: string, handler: StubListener): void {
    let bucket = this.listeners.get(name);
    if (!bucket) {
      bucket = new Set();
      this.listeners.set(name, bucket);
    }
    bucket.add(handler);
  }
  removeEventListener(name: string, handler: StubListener): void {
    this.listeners.get(name)?.delete(handler);
  }
  close(): void {
    stubInstances.delete(this);
  }
  triggerOpen(): void {
    this.onopen?.(new Event("open"));
  }
  triggerError(): void {
    this.onerror?.(new Event("error"));
  }
}
(globalThis as unknown as { EventSource: typeof StubEventSource }).EventSource = StubEventSource;

// dispatchSse fires a synthetic SSE event into every live
// StubEventSource. Used by bulk-action tests to drive UI state the
// way a real backend would.
function dispatchSse(eventName: string, data: unknown) {
  const ev = new MessageEvent(eventName, { data: JSON.stringify(data) });
  for (const inst of stubInstances) {
    inst.listeners.get(eventName)?.forEach((h) => h(ev));
  }
}

function activeStubEventSource(): StubEventSource {
  const [source] = stubInstances;
  if (!source) throw new Error("no active StubEventSource");
  return source;
}

const runningRow: DaemonStatus = {
  server: "memory",
  daemon: "default",
  port: 9123,
  pid: 12345,
  state: "Running",
};

const stoppedRow: DaemonStatus = {
  server: "gdb",
  daemon: "default",
  port: 9129,
  state: "Stopped",
};

function statusResponse(rows: DaemonStatus[]): Response {
  return new Response(JSON.stringify(rows), {
    status: 200,
    headers: { "Content-Type": "application/json" },
  });
}

function jsonResponse(status: number, body: unknown): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function scanResponse(entries: ScanEntry[]): Response {
  return jsonResponse(200, {
    at: "2026-07-09T00:00:00Z",
    entries,
  });
}

describe("DashboardScreen — supervisor Restart confirmation", () => {
  beforeEach(() => {
    cleanup();
    vi.restoreAllMocks();
    vi.useFakeTimers();
    HTMLDialogElement.prototype.showModal = function () { this.open = true; };
    HTMLDialogElement.prototype.close = function () { this.open = false; };
  });
  afterEach(() => {
    vi.useRealTimers();
    cleanup();
  });

  it("normal recovery: first click and Cancel send no POST; Confirm sends one and retains busy/result/reload", async () => {
    let statusCalls = 0;
    let resolveRestart!: (response: Response) => void;
    const restartResponse = new Promise<Response>((resolve) => { resolveRestart = resolve; });
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") {
        statusCalls++;
        return Promise.resolve(statusResponse([runningRow]));
      }
      if (url === "/api/supervisor/restart") return restartResponse;
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });
    const restartPosts = () => fetchSpy.mock.calls.filter(([input]) => String(input) === "/api/supervisor/restart");
    const view = render(<DashboardScreen />);
    fireEvent.click(await view.findByTestId("recovery-toggle"));
    const restartButton = view.getByRole("button", { name: "Restart supervisor" }) as HTMLButtonElement;

    fireEvent.click(restartButton);
    expect((view.getByTestId("recovery-restart-confirm") as HTMLDialogElement).open).toBe(true);
    expect(restartPosts()).toHaveLength(0);

    fireEvent.click(view.getByTestId("recovery-restart-confirm-cancel"));
    expect(view.queryByTestId("recovery-restart-confirm")).toBeNull();
    expect(restartPosts()).toHaveLength(0);

    fireEvent.click(restartButton);
    fireEvent.click(view.getByTestId("recovery-restart-confirm-confirm"));
    await waitFor(() => expect(restartPosts()).toHaveLength(1));
    expect(fetchSpy).toHaveBeenCalledWith("/api/supervisor/restart", expect.objectContaining({ method: "POST" }));
    expect(view.queryByTestId("recovery-restart-confirm")).toBeNull();
    expect(restartButton.disabled).toBe(true);
    expect((view.getByTestId("recovery-cleanup") as HTMLButtonElement).disabled).toBe(true);

    await act(async () => {
      resolveRestart(jsonResponse(200, {
        killed: true, killed_pid: 42, spawned: true, spawned_pid: 43,
        outcome: "restarted",
        ready: true,
        selected_generation: { pid: 43, started_at: "2026-01-01T00:01:00Z" },
        original_settled: true,
        phase: "complete",
        transfer_committed: false,
        transferred: false,
        original_child_disposition: "retained",
        namespace_disposition: "occupied",
      }));
      await vi.advanceTimersByTimeAsync(0);
    });
    const restartMessage = (await view.findByTestId("recovery-msg")).textContent ?? "";
    expect(restartMessage).toContain("Supervisor restart confirmed.");
    expect(restartMessage).toContain("killed PID 42, spawned PID 43");
    expect(restartButton.disabled).toBe(false);
    expect(statusCalls).toBe(2);
  });

  it("error recovery: first click and Cancel send no POST; Confirm sends one and retains error feedback", async () => {
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") {
        return Promise.resolve(jsonResponse(500, {
          error: "supervisor unreachable — restart the hub", code: "STATUS_FAILED",
        }));
      }
      if (url === "/api/supervisor/restart") {
        return Promise.resolve(jsonResponse(500, { error: "restart denied", code: "RESTART_FAILED" }));
      }
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });
    const restartPosts = () => fetchSpy.mock.calls.filter(([input]) => String(input) === "/api/supervisor/restart");
    const view = render(<DashboardScreen />);
    await vi.advanceTimersByTimeAsync(30_000);
    await vi.advanceTimersByTimeAsync(30_000);
    await vi.advanceTimersByTimeAsync(30_000);
    await view.findByTestId("dashboard-error");
    const restartButton = view.getByRole("button", { name: "Restart supervisor" }) as HTMLButtonElement;

    fireEvent.click(restartButton);
    expect((view.getByTestId("recovery-restart-confirm") as HTMLDialogElement).open).toBe(true);
    expect(restartPosts()).toHaveLength(0);
    fireEvent.click(view.getByTestId("recovery-restart-confirm-cancel"));
    expect(view.queryByTestId("recovery-restart-confirm")).toBeNull();
    expect(restartPosts()).toHaveLength(0);

    fireEvent.click(restartButton);
    fireEvent.click(view.getByTestId("recovery-restart-confirm-confirm"));
    await waitFor(() => expect(restartPosts()).toHaveLength(1));
    expect(fetchSpy).toHaveBeenCalledWith("/api/supervisor/restart", expect.objectContaining({ method: "POST" }));
    await view.findByTestId("recovery-msg");
    expect(view.getByTestId("recovery-msg").textContent).toContain("/api/supervisor/restart [RESTART_FAILED]: HTTP 500");
  });

  it("keeps a created but failed restart with safe step errors non-green", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (url === "/api/supervisor/restart") {
        return Promise.resolve(jsonResponse(200, {
          killed_pid: 42,
          killed: true,
          spawned_pid: 43,
          spawned: true,
          outcome: "failed",
          ready: true,
          selected_generation: { pid: 43, started_at: "2026-01-01T00:01:00Z" },
          original_settled: false,
          phase: "settlement",
          original_child_disposition: "pending",
          namespace_disposition: "occupied",
          code: "RESTART_FAILED",
          per_step_error: { settlement: "restart step incomplete" },
        }));
      }
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });
    const view = render(<DashboardScreen />);
    fireEvent.click(await view.findByTestId("recovery-toggle"));
    fireEvent.click(view.getByRole("button", { name: "Restart supervisor" }));
    fireEvent.click(view.getByTestId("recovery-restart-confirm-confirm"));

    const message = await view.findByRole("alert");
    expect(message.textContent).toContain("Supervisor restart failed.");
    expect(message.textContent).toContain("spawned PID 43");
    expect(message.textContent).toContain("settlement: restart step incomplete");
  });
});

describe("DashboardScreen — Stop button", () => {
  beforeEach(() => {
    cleanup();
    vi.restoreAllMocks();
    vi.useFakeTimers();
    HTMLDialogElement.prototype.showModal = function () { this.open = true; };
    HTMLDialogElement.prototype.close = function () { this.open = false; };
  });
  afterEach(() => {
    vi.useRealTimers();
    cleanup();
  });

  // Bulk action buttons (Run all + Stop all) live in the dashboard
  // header — index 0 and 1. Per-card Restart and Stop start at index 2.
  // Total button count = 2 (header) + 2 × cards.
  it("renders Stop button alongside Restart for a Running daemon", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([runningRow]));
    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4); // 2 bulk + 2 per-card
    });
    const buttons = await findAllByRole("button");
    expect(buttons[2]?.textContent).toBe("Restart");
    expect(buttons[3]?.textContent).toBe("Stop");
  });

  it("disables Stop when daemon state is Stopped (nothing to stop)", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([stoppedRow]));
    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4);
    });
    const buttons = await findAllByRole("button");
    const stopBtn = buttons[3] as HTMLButtonElement;
    expect(stopBtn.textContent).toBe("Stop");
    expect(stopBtn.disabled).toBe(true);
  });

  it("posts to /api/servers/<name>/stop on click and flashes Stopped", async () => {
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockImplementation((input: Request | string | URL) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
        if (url === "/api/servers/memory/stop?daemon=default") {
          return Promise.resolve(jsonResponse(200, { stop_results: [] }));
        }
        return Promise.reject(new Error(`unexpected fetch: ${url}`));
      });
    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4);
    });
    const buttons = await findAllByRole("button");
    const stopBtn = buttons[3] as HTMLButtonElement;

    fireEvent.click(stopBtn);

    await waitFor(() => {
      expect(stopBtn.textContent).toBe("Stopped");
    });
    expect(fetchSpy).toHaveBeenCalledWith(
      "/api/servers/memory/stop?daemon=default",
      expect.objectContaining({ method: "POST" }),
    );
  });

  it("flashes Failed on /stop 500", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (url === "/api/servers/memory/stop?daemon=default") {
        return Promise.resolve(
          jsonResponse(500, { stop_results: [], error: "scheduler unavailable", code: "STOP_FAILED" }),
        );
      }
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });
    // Suppress expected console.error from the failing path.
    vi.spyOn(console, "error").mockImplementation(() => {});

    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4);
    });
    const buttons = await findAllByRole("button");
    const stopBtn = buttons[3] as HTMLButtonElement;

    fireEvent.click(stopBtn);

    await waitFor(() => {
      expect(stopBtn.textContent).toBe("Failed");
    });
  });

  // Multi-daemon regression: serena ships claude (9121) + codex (9122).
  // Clicking Restart on the codex card MUST NOT restart claude. The bug
  // was that the request fired POST /api/servers/serena/restart with no
  // daemon filter — backend interpreted that as "all daemons" and
  // restarted both. Frontend must include ?daemon=<daemon-name> in the
  // URL so the backend can narrow the restart to the clicked card only.
  it.each([
    { rows: [], label: "No restart results" },
    { rows: [{ task_name: "mcp-local-hub-serena-codex", error: "" }], label: "Restart not verified" },
    { rows: [{ task_name: "mcp-local-hub-serena-codex", error: "", start_requested: true }], label: "Start request submitted" },
  ])("multi-daemon: Restart on codex card sends ?daemon=codex, displays $label", async ({ rows, label }) => {
    const serenaClaude: DaemonStatus = {
      server: "serena",
      daemon: "claude",
      port: 9121,
      pid: 1001,
      state: "Running",
    };
    const serenaCodex: DaemonStatus = {
      server: "serena",
      daemon: "codex",
      port: 9122,
      pid: 1002,
      state: "Running",
    };
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockImplementation((input: Request | string | URL) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") {
          return Promise.resolve(statusResponse([serenaClaude, serenaCodex]));
        }
        if (url === "/api/servers/serena/restart?daemon=codex") {
          return Promise.resolve(
            jsonResponse(200, { restart_results: rows }),
          );
        }
        return Promise.reject(new Error(`unexpected fetch: ${url}`));
      });

    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(6); // 2 bulk header + 2 cards × (Restart + Stop)
    });
    const buttons = await findAllByRole("button");
    // Indexes: [0] Run all, [1] Stop all (header).
    // Cards sort by keyFor(): "serena/claude" < "serena/codex". Per-card
    // buttons render Restart-then-Stop in document order.
    // [2] claude Restart, [3] claude Stop, [4] codex Restart, [5] codex Stop.
    const codexRestartBtn = buttons[4] as HTMLButtonElement;

    fireEvent.click(codexRestartBtn);
    await waitFor(() => expect(codexRestartBtn.textContent).toBe(label));

    // The request MUST carry ?daemon=codex. A bare /restart would (per
    // backend api.Restart with empty daemonFilter) restart claude too —
    // the regression we're guarding against.
    const calls = fetchSpy.mock.calls.map((c) => (typeof c[0] === "string" ? c[0] : c[0]?.toString()));
    expect(calls).toContain("/api/servers/serena/restart?daemon=codex");
    expect(calls).not.toContain("/api/servers/serena/restart");
  });

  it("renders Run all and Stop all bulk buttons in dashboard header", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([runningRow]));
    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      // 2 bulk (Run all + Stop all) + 2 per-card (Restart + Stop) = 4
      expect(buttons.length).toBe(4);
    });
    const buttons = await findAllByRole("button");
    expect(buttons[0]?.textContent).toBe("Run all");
    expect(buttons[1]?.textContent).toBe("Stop all");
  });

  // PR #38 unified pipeline: bulk-action UI state is driven by SSE
  // events, not local onClick. Click → POST /api/restart-all →
  // backend publishes "started" → frontend animates. The test
  // simulates the SSE round-trip with dispatchSse so the assertion
  // mirrors how a real backend drives the UI.
  it("Run all posts to /api/restart-all and does not infer a start from SSE completion", async () => {
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockImplementation((input: Request | string | URL) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
        if (url === "/api/restart-all") {
          return Promise.resolve(jsonResponse(200, { restart_results: [] }));
        }
        return Promise.reject(new Error(`unexpected fetch: ${url}`));
      });
    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4);
    });
    const buttons = await findAllByRole("button");
    const runAllBtn = buttons[0] as HTMLButtonElement;

    fireEvent.click(runAllBtn);
    expect(fetchSpy).toHaveBeenCalledWith(
      "/api/restart-all",
      expect.objectContaining({ method: "POST" }),
    );

    // Backend would publish these — synthesize the round-trip.
    dispatchSse("bulk-action", { phase: "started", action: "restart" });
    await waitFor(() => expect(runAllBtn.textContent).toBe("Starting…"));

    dispatchSse("bulk-action", { phase: "completed", action: "restart" });
    await waitFor(() => expect(runAllBtn.textContent).toBe("No restart results"));
  });

  it("Stop all requires confirmation before one POST and then follows the existing SSE flow", async () => {
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockImplementation((input: Request | string | URL) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
        if (url === "/api/stop-all") {
          return Promise.resolve(jsonResponse(200, { stop_results: [] }));
        }
        return Promise.reject(new Error(`unexpected fetch: ${url}`));
      });
    const { findAllByRole, getByTestId, queryByTestId } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4);
    });
    const buttons = await findAllByRole("button");
    const runAllBtn = buttons[0] as HTMLButtonElement;
    const stopAllBtn = buttons[1] as HTMLButtonElement;

    fireEvent.click(stopAllBtn);
    expect((getByTestId("dashboard-stop-all-confirm") as HTMLDialogElement).open).toBe(true);
    expect(fetchSpy.mock.calls.filter(([input]) => String(input) === "/api/stop-all")).toHaveLength(0);

    fireEvent.click(getByTestId("dashboard-stop-all-confirm-cancel"));
    expect(queryByTestId("dashboard-stop-all-confirm")).toBeNull();
    expect(fetchSpy.mock.calls.filter(([input]) => String(input) === "/api/stop-all")).toHaveLength(0);

    fireEvent.click(stopAllBtn);
    fireEvent.click(getByTestId("dashboard-stop-all-confirm-confirm"));
    await waitFor(() => {
      expect(fetchSpy.mock.calls.filter(([input]) => String(input) === "/api/stop-all")).toHaveLength(1);
    });
    expect(fetchSpy).toHaveBeenCalledWith(
      "/api/stop-all",
      expect.objectContaining({ method: "POST" }),
    );
    expect(queryByTestId("dashboard-stop-all-confirm")).toBeNull();
    await waitFor(() => {
      expect(runAllBtn.disabled).toBe(true);
      expect(stopAllBtn.disabled).toBe(true);
    });

    dispatchSse("bulk-action", { phase: "started", action: "stop" });
    await waitFor(() => expect(stopAllBtn.textContent).toBe("Stopping…"));

    dispatchSse("bulk-action", { phase: "completed", action: "stop" });
    await waitFor(() => expect(stopAllBtn.textContent).toBe("Stopped"));
  });

  // Tray-triggered fan-out goes through the SAME pipeline: tray POSTs
  // /api/restart-all → backend publishes "started" → any open Dashboard
  // animates. This guards the unified-pipeline contract: an SSE event
  // alone (no local fetch) should drive the UI.
  it("tray-triggered: bulk-action SSE alone animates the buttons (no local fetch needed)", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([runningRow]));
    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4);
    });
    const buttons = await findAllByRole("button");
    const runAllBtn = buttons[0] as HTMLButtonElement;
    const stopAllBtn = buttons[1] as HTMLButtonElement;

    // Simulate a tray click somewhere else → backend published.
    dispatchSse("bulk-action", { phase: "started", action: "restart" });
    await waitFor(() => expect(runAllBtn.textContent).toBe("Starting…"));
    // Lock applies — Stop all must also be disabled.
    expect(stopAllBtn.disabled).toBe(true);

    dispatchSse("bulk-action", { phase: "completed", action: "restart" });
    await waitFor(() => expect(runAllBtn.textContent).toBe("No restart results"));
    expect(stopAllBtn.disabled).toBe(false);
  });

  it("disables Run all and Stop all when no daemons are listed", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([]));
    const { findAllByRole } = render(<DashboardScreen />);
    // With empty list there are no Cards, only the 2 bulk header buttons.
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(2);
    });
    const buttons = await findAllByRole("button");
    expect((buttons[0] as HTMLButtonElement).disabled).toBe(true);
    expect((buttons[1] as HTMLButtonElement).disabled).toBe(true);
  });

  it("polls /api/status every 30 seconds so supervisor-backed rows refresh without SSE deltas", async () => {
    let statusCalls = 0;
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") {
        statusCalls++;
        return Promise.resolve(statusResponse(statusCalls === 1 ? [runningRow] : [runningRow, stoppedRow]));
      }
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });
    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4);
    });

    await vi.advanceTimersByTimeAsync(30_000);

    expect(statusCalls).toBe(2);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(6);
    });
  });

  // Codex bot PR #36 P2: bulk actions are global; clicking Stop all
  // while Run all is in flight (or vice versa) would race
  // /api/restart-all with /api/stop-all against every daemon and the
  // final state would depend on request timing rather than user intent.
  // BulkActionsRow holds a shared in-flight lock so the second click
  // is a no-op until the first completes.
  // Codex bot PR #38 P2: rejected fetch (network down, connection
  // refused, DNS failure) means backend never receives request → no
  // SSE arrives → button stays idle without this fallback.
  it("local fallback: rejected fetch sets bulk outcome to Failed when no SSE arrives", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (url === "/api/restart-all") return Promise.reject(new Error("net::ERR_CONNECTION_REFUSED"));
      return Promise.reject(new Error(`unexpected: ${url}`));
    });
    vi.spyOn(console, "error").mockImplementation(() => {});

    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4);
    });
    const buttons = await findAllByRole("button");
    const runAllBtn = buttons[0] as HTMLButtonElement;

    fireEvent.click(runAllBtn);
    // No SSE event will ever arrive — only the local catch fallback
    // can set the button to Failed.
    await waitFor(() => expect(runAllBtn.textContent).toBe("Failed"));
  });

  it.each(["restart", "stop"] as const)(
    "bulk ownership: late 207 from the previous restart does not unlock a new %s",
    async (nextAction) => {
      let resolveA!: (response: Response) => void;
      let resolveB!: (response: Response) => void;
      const a = new Promise<Response>((resolve) => { resolveA = resolve; });
      const b = new Promise<Response>((resolve) => { resolveB = resolve; });
      let posts = 0;
      vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
        const url = String(input);
        if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
        if (url === "/api/restart-all" || url === "/api/stop-all") return ++posts === 1 ? a : b;
        return Promise.reject(new Error("unexpected: " + url));
      });
      const report = vi.spyOn(console, "error").mockImplementation(() => {});
      const { findAllByRole, getByTestId } = render(<DashboardScreen />);
      await waitFor(async () => expect((await findAllByRole("button")).length).toBe(4));
      const [runAllBtn, stopAllBtn] = await findAllByRole("button") as HTMLButtonElement[];

      fireEvent.click(runAllBtn);
      await waitFor(() => expect(posts).toBe(1));
      dispatchSse("bulk-action", { phase: "error", action: "restart" });
      await waitFor(() => expect(runAllBtn.disabled).toBe(false));

      if (nextAction === "restart") {
        fireEvent.click(runAllBtn);
      } else {
        fireEvent.click(stopAllBtn);
        fireEvent.click(getByTestId("dashboard-stop-all-confirm-confirm"));
      }
      await waitFor(() => {
        expect(posts).toBe(2);
        expect(runAllBtn.disabled).toBe(true);
        expect(stopAllBtn.disabled).toBe(true);
      });
      await act(async () => {
        resolveA({ status: 207, ok: true, json: async () => ({
          restart_results: [{ task_name: "fixture", error: "earlier action failed" }],
        }) } as Response);
        for (let tick = 0; tick < 8; tick++) await Promise.resolve();
      });
      expect(report).toHaveBeenCalledWith(expect.stringContaining("partial restart-all failure"));
      expect(runAllBtn.disabled).toBe(true);
      expect(stopAllBtn.disabled).toBe(true);
      expect(nextAction === "restart" ? runAllBtn.textContent : stopAllBtn.textContent)
        .toBe(nextAction === "restart" ? "Starting…" : "Stopping…");

      dispatchSse("bulk-action", { phase: "completed", action: nextAction });
      await waitFor(() => expect(stopAllBtn.disabled).toBe(false));
      await act(async () => {
        resolveB({ status: 200, ok: true, json: async () => ({}) } as Response);
        await b;
      });
    },
  );

  it("bulk SSE identity: a same-action peer cannot settle an optimistic local action", async () => {
    let requestID = "";
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL, init?: RequestInit) => {
      const url = String(input);
      if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (url === "/api/restart-all") {
        requestID = new Headers(init?.headers).get("X-MCPHub-Bulk-Request") ?? "";
        return Promise.resolve({ status: 200, ok: true, json: async () => ({}) } as Response);
      }
      return Promise.reject(new Error("unexpected: " + url));
    });
    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => expect((await findAllByRole("button")).length).toBe(4));
    const [runAllBtn, stopAllBtn] = await findAllByRole("button") as HTMLButtonElement[];
    fireEvent.click(runAllBtn);
    await waitFor(() => expect(runAllBtn.disabled).toBe(true));
    // A partial correlated envelope is not a legacy event.
    await act(async () => dispatchSse("bulk-action", {
      phase: "error", action: "restart", request_id: requestID,
    }));
    expect(runAllBtn.disabled).toBe(true);
    const peer = "BBBBBBBBBBBBBBBBBBBBBBBBBB";
    await act(async () => {
      dispatchSse("bulk-action", { phase: "started", action: "restart", operation_id: peer });
      dispatchSse("bulk-action", { phase: "error", action: "restart", operation_id: peer });
    });
    expect(runAllBtn.disabled).toBe(true);
    expect(stopAllBtn.disabled).toBe(true);
    expect(runAllBtn.textContent).toBe("Starting…");

    expect(requestID).toMatch(/^[0-9a-f]{8}-/);
    const local = { action: "restart", operation_id: "AAAAAAAAAAAAAAAAAAAAAAAAAA", request_id: requestID };
    // An older/no-ID event on the observed modern stream cannot settle.
    await act(async () => dispatchSse("bulk-action", { phase: "error", action: "restart" }));
    expect(runAllBtn.disabled).toBe(true);
    // The matching terminal still works when the SSE started event was lost.
    dispatchSse("bulk-action", { ...local, phase: "completed" });
    await waitFor(() => expect(runAllBtn.textContent).toBe("No restart results"));
    expect(stopAllBtn.disabled).toBe(false);

    fireEvent.click(runAllBtn);
    await waitFor(() => expect(runAllBtn.disabled).toBe(true));
    const next = { action: "restart", operation_id: "CCCCCCCCCCCCCCCCCCCCCCCCCC", request_id: requestID };
    await act(async () => dispatchSse("bulk-action", { ...next, phase: "started" }));
    await act(async () => dispatchSse("bulk-action", {
      ...next, operation_id: peer, phase: "error",
    }));
    expect(runAllBtn.disabled).toBe(true);
    dispatchSse("bulk-action", { ...next, phase: "completed" });
    await waitFor(() => expect(stopAllBtn.disabled).toBe(false));
  });

  it("bulk SSE identity: external actions wait for their own server operation", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([runningRow]));
    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => expect((await findAllByRole("button")).length).toBe(4));
    const [runAllBtn, stopAllBtn] = await findAllByRole("button") as HTMLButtonElement[];
    const first = { action: "restart", operation_id: "AAAAAAAAAAAAAAAAAAAAAAAAAA" };
    dispatchSse("bulk-action", { ...first, phase: "started" });
    await waitFor(() => expect(runAllBtn.disabled).toBe(true));
    await act(async () => {
      dispatchSse("bulk-action", {
        phase: "error", action: "restart", operation_id: "BBBBBBBBBBBBBBBBBBBBBBBBBB",
      });
    });
    expect(runAllBtn.disabled).toBe(true);
    expect(stopAllBtn.disabled).toBe(true);
    expect(runAllBtn.textContent).toBe("Starting…");
    dispatchSse("bulk-action", { ...first, phase: "completed" });
    await waitFor(() => expect(runAllBtn.textContent).toBe("No restart results"));
  });

  it.each(["transport lost", "wrong report", "own report"] as const)(
    "bulk SSE identity: only a terminal reply for admitted action can settle %s", async (mode) => {
    let requestID = "";
    let rejectRequest!: (reason: Error) => void;
    let resolveRequest!: (response: Response) => void;
    const pending = new Promise<Response>((resolve, reject) => {
      resolveRequest = resolve;
      rejectRequest = reject;
    });
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL, init?: RequestInit) => {
      if (String(input) === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (String(input) === "/api/restart-all") {
        requestID = new Headers(init?.headers).get("X-MCPHub-Bulk-Request") ?? "";
        return pending;
      }
      return Promise.reject(new Error("unexpected: " + input));
    });
    const report = vi.spyOn(console, "error").mockImplementation(() => {});
    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => expect((await findAllByRole("button")).length).toBe(4));
    const [runAllBtn, stopAllBtn] = await findAllByRole("button") as HTMLButtonElement[];
    fireEvent.click(runAllBtn);
    await waitFor(() => expect(runAllBtn.disabled).toBe(true));
    const correlation = { action: "restart", operation_id: "AAAAAAAAAAAAAAAAAAAAAAAAAA", request_id: requestID };
    await act(async () => dispatchSse("bulk-action", { ...correlation, phase: "started" }));
    await act(async () => {
      if (mode === "transport lost") {
        rejectRequest(new Error("response lost"));
      } else {
        resolveRequest({ status: 207, ok: true, json: async () => ({
          operation_id: mode === "own report" ? correlation.operation_id : "BBBBBBBBBBBBBBBBBBBBBBBBBB",
          request_id: correlation.request_id,
          restart_results: [{ task_name: "fixture", error: "not ready" }],
        }) } as Response);
      }
      for (let tick = 0; tick < 8; tick++) await Promise.resolve();
    });
    expect(report).toHaveBeenCalledWith(expect.stringContaining(
      mode === "transport lost" ? "response lost" : "partial restart-all failure",
    ));
    if (mode === "own report") {
      expect(runAllBtn.textContent).toBe("Failed");
      expect(stopAllBtn.disabled).toBe(false);
      return;
    }
    expect(runAllBtn.disabled).toBe(true);
    expect(stopAllBtn.disabled).toBe(true);
    dispatchSse("bulk-action", { ...correlation, phase: "error" });
    await waitFor(() => expect(runAllBtn.textContent).toBe("Failed"));
    expect(stopAllBtn.disabled).toBe(false);
  });

  // Codex bot PR #38 P1 (round 2): backpressure-dropped SSE event
  // recovery. The implementation is a 5min safety-net useEffect in
  // DashboardScreen. End-to-end verification is brittle in vitest +
  // happy-dom (fake-timer + Preact-microtask interplay), so the
  // contract is enforced by code review of the useEffect block.
  // The other bulk-action tests guard the normal SSE-driven path.

  // Codex bot PR #38 P1 (round 3): re-entrant double-click guard.
  // props.inflight only flips after SSE "started" round-trip; two
  // rapid clicks before that fire two POSTs and reintroduce
  // overlapping fan-outs. Optimistic-set on click closes the window:
  // the second click sees bulkInflight!==null and is gated.
  // Per-card buttons must cascade with bulk-action state. Run all
  // is by definition "click each per-card Restart" so every card's
  // Restart button must show "Restarting…" + disabled while the
  // bulk operation is in flight. Without this the Dashboard
  // showed bulk header animation but per-card buttons looked
  // idle/clickable, which lies about the state.
  it("bulk cascade: Run all puts every Card's Restart button into Restarting…", async () => {
    const serenaClaude: DaemonStatus = {
      server: "serena",
      daemon: "claude",
      port: 9121,
      pid: 1,
      state: "Running",
    };
    const serenaCodex: DaemonStatus = {
      server: "serena",
      daemon: "codex",
      port: 9122,
      pid: 2,
      state: "Running",
    };
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([serenaClaude, serenaCodex]));
    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      // 2 bulk header + 2 cards × (Restart + Stop) = 6
      expect(buttons.length).toBe(6);
    });
    // Indexes: [0] Run all, [1] Stop all, [2/4] Restart per card,
    // [3/5] Stop per card.
    let buttons = await findAllByRole("button");
    expect(buttons[2]?.textContent).toBe("Restart");
    expect(buttons[4]?.textContent).toBe("Restart");

    // Tray (or anyone) triggers a bulk Restart — SSE arrives.
    dispatchSse("bulk-action", { phase: "started", action: "restart" });
    await waitFor(() => {
      const btns = (Array.from(document.querySelectorAll("button"))) as HTMLButtonElement[];
      expect(btns[0].textContent).toBe("Starting…");
    });
    buttons = await findAllByRole("button");
    // Both per-card Restart buttons MUST cascade to Restarting…
    expect(buttons[2].textContent).toBe("Restarting…");
    expect(buttons[4].textContent).toBe("Restarting…");
    // ALL buttons disabled (bulk-in-flight gates everything).
    for (const b of buttons) {
      expect((b as HTMLButtonElement).disabled).toBe(true);
    }

    // Mixed results: only the header may describe the aggregate.
    dispatchSse("bulk-action", { phase: "completed", action: "restart", results: [
      { task_name: "mcp-local-hub-serena-claude", error: "", start_requested: true },
      { task_name: "mcp-local-hub-serena-codex", error: "" },
    ] });
    buttons = await findAllByRole("button");
    await waitFor(() => {
      const btns = (Array.from(document.querySelectorAll("button"))) as HTMLButtonElement[];
      expect(btns[0].textContent).toBe("Some start requests submitted");
      expect(btns[2].textContent).toBe("Restart not verified");
      expect(btns[4].textContent).toBe("Restart not verified");
    });
  });

  // Codex bot PR #39 P2 ("Let bulk outcome override stale per-card
  // flash state"): a recent local click leaves the per-card button
  // state in "done"/"error" for 1.5s. If a bulk action lands during
  // that flash window, every card MUST show the bulk outcome —
  // otherwise the card with the stale local flash diverges from
  // siblings, breaking the "all cards mirror bulk action" invariant.
  it("bulk outcome overrides stale per-card flash state", async () => {
    vi.useRealTimers();
    let resolveLocal: (r: Response) => void = () => {};
    const localStop = new Promise<Response>((resolve) => {
      resolveLocal = resolve;
    });
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (url === "/api/servers/memory/stop?daemon=default") return localStop;
      return Promise.reject(new Error(`unexpected: ${url}`));
    });

    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4);
    });
    const buttons = await findAllByRole("button");
    const cardStop = buttons[3] as HTMLButtonElement;

    // Local click on per-card Stop, resolve to "Stopped" flash.
    fireEvent.click(cardStop);
    resolveLocal(jsonResponse(200, { stop_results: [] }));
    await waitFor(() => expect(cardStop.textContent).toBe("Stopped"));

    // Tray triggers Run all DURING the 1.5s "Stopped" flash window.
    // Card's Restart button is also in stale-idle, but its Stop is
    // showing "Stopped" — when the bulk Restart completes, every
    // card's Restart MUST show the bulk outcome ("No restart results").
    dispatchSse("bulk-action", { phase: "started", action: "restart" });
    dispatchSse("bulk-action", { phase: "completed", action: "restart" });
    await waitFor(() => {
      const btns = (Array.from(document.querySelectorAll("button"))) as HTMLButtonElement[];
      expect(btns[2].textContent).toBe("No restart results"); // bulk cascade wins
    });
    // Stop button's local "Stopped" flash is unaffected (different
    // action than the bulk one).
    const cardStopAfter = (await findAllByRole("button"))[3] as HTMLButtonElement;
    expect(cardStopAfter.textContent).toBe("Stopped");
  });

  // Codex bot PR #38 P1 (commit ef0f4ea, "Correlate bulk-action
  // terminal events before unlocking UI"): concurrent triggers
  // (Dashboard + tray, or two Dashboards) can interleave SSE events.
  // Sibling operation's terminal must NOT clear the locally-tracked
  // inflight, otherwise the UI re-enables buttons mid-action.
  it("event correlation: sibling terminal does not clear locally-tracked inflight", async () => {
    vi.useRealTimers();
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([runningRow]));
    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4);
    });
    const buttons = await findAllByRole("button");
    const runAllBtn = buttons[0] as HTMLButtonElement;
    const stopAllBtn = buttons[1] as HTMLButtonElement;

    // Track restart locally (started for restart sets inflight).
    dispatchSse("bulk-action", { phase: "started", action: "restart" });
    await waitFor(() => expect(runAllBtn.textContent).toBe("Starting…"));

    // Sibling stop also fires (someone else triggered it). Started
    // for stop must NOT overwrite — first-tracked wins so terminal
    // matching stays consistent.
    dispatchSse("bulk-action", { phase: "started", action: "stop" });
    expect(runAllBtn.textContent).toBe("Starting…"); // unchanged
    expect(stopAllBtn.disabled).toBe(true);          // both disabled

    // Stop's completed arrives FIRST. Since we tracked restart,
    // this terminal must NOT unlock our UI — restart still running.
    dispatchSse("bulk-action", { phase: "completed", action: "stop" });
    expect(runAllBtn.textContent).toBe("Starting…"); // STILL starting
    expect(runAllBtn.disabled).toBe(true);

    // Restart finally completes — NOW our tracked terminal arrives.
    dispatchSse("bulk-action", { phase: "completed", action: "restart" });
    await waitFor(() => expect(runAllBtn.textContent).toBe("No restart results"));
    expect(runAllBtn.disabled).toBe(false);
    expect(stopAllBtn.disabled).toBe(false);
  });

  // Codex bot PR #38 P2 (commit ff656fe): "Report failed click even
  // when prior bulk outcome is visible". prev ?? error suppressed
  // new failures when a previous outcome was still in its 1.5s flash.
  // Fix: only preserve prev if prev.action === action (same action,
  // SSE-driven error overrides idempotently). For different actions,
  // the new error wins.
  it("local fallback: stale prior outcome does NOT mask a new failed click", async () => {
    vi.useRealTimers();
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (url === "/api/restart-all") return Promise.resolve(jsonResponse(200, { restart_results: [] }));
      if (url === "/api/stop-all") return Promise.reject(new Error("net::ERR"));
      return Promise.reject(new Error(`unexpected: ${url}`));
    });
    vi.spyOn(console, "error").mockImplementation(() => {});

    const { findAllByRole, getByTestId } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4);
    });
    let buttons = await findAllByRole("button");
    let runAllBtn = buttons[0] as HTMLButtonElement;
    let stopAllBtn = buttons[1] as HTMLButtonElement;

    // First action: Run all succeeds via SSE.
    fireEvent.click(runAllBtn);
    dispatchSse("bulk-action", { phase: "started", action: "restart" });
    dispatchSse("bulk-action", { phase: "completed", action: "restart" });
    await waitFor(() => expect(runAllBtn.textContent).toBe("No restart results"));

    // Second action: Stop all REJECTS — different action than the
    // stale outcome (which is restart=done). New error MUST win;
    // prior restart-result flash on Run all gets cleared.
    fireEvent.click(stopAllBtn);
    fireEvent.click(getByTestId("dashboard-stop-all-confirm-confirm"));
    await waitFor(() => expect(stopAllBtn.textContent).toBe("Failed"));
    // Run all button should NOT still show "No restart results" — outcome is now
    // for stop, so it falls back to idle.
    buttons = await findAllByRole("button");
    runAllBtn = buttons[0] as HTMLButtonElement;
    expect(runAllBtn.textContent).toBe("Run all");
  });

  it("re-entrant guard: rapid second click does not fire a second POST", async () => {
    vi.useRealTimers();
    let restartFireCount = 0;
    let resolveFirst: (r: Response) => void = () => {};
    const firstInFlight = new Promise<Response>((resolve) => {
      resolveFirst = resolve;
    });
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (url === "/api/restart-all") {
        restartFireCount++;
        return firstInFlight;
      }
      return Promise.reject(new Error(`unexpected: ${url}`));
    });
    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4);
    });
    const buttons = await findAllByRole("button");
    const runAllBtn = buttons[0] as HTMLButtonElement;

    // Click 1 — optimistic state flips bulkInflight immediately;
    // button becomes disabled + "Starting…" before SSE arrives.
    fireEvent.click(runAllBtn);
    await waitFor(() => expect(runAllBtn.textContent).toBe("Starting…"));
    expect(restartFireCount).toBe(1);

    // Click 2/3 — must be gated. Without the optimistic update, these
    // would fire additional /api/restart-all before SSE "started"
    // updated bulkInflight.
    fireEvent.click(runAllBtn);
    fireEvent.click(runAllBtn);
    expect(restartFireCount).toBe(1);

    // Cleanup — resolve the in-flight fetch so it doesn't leak.
    resolveFirst(jsonResponse(200, { restart_results: [] }));
  });

  // P1 verification: when backend publishes phase=error (the partial-
  // failure 207 path now does this), Run all flashes Failed not
  // Started. Drives the same SSE handler the real backend would.
  it("partial failure on /api/restart-all: SSE phase=error → button shows Failed", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([runningRow]));
    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4);
    });
    const buttons = await findAllByRole("button");
    const runAllBtn = buttons[0] as HTMLButtonElement;

    dispatchSse("bulk-action", { phase: "started", action: "restart" });
    await waitFor(() => expect(runAllBtn.textContent).toBe("Starting…"));
    dispatchSse("bulk-action", {
      phase: "error",
      action: "restart",
      results: [{ task_name: "x", error: "kill timeout" }],
    });
    await waitFor(() => expect(runAllBtn.textContent).toBe("Failed"));
  });

  it("bulk-action lock: Stop all is disabled while Run all is in flight (SSE-driven)", async () => {
    const fetchSpy = vi
      .spyOn(globalThis, "fetch")
      .mockImplementation((input: Request | string | URL) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
        if (url === "/api/restart-all") return Promise.resolve(jsonResponse(200, { restart_results: [] }));
        if (url === "/api/stop-all") return Promise.resolve(jsonResponse(200, { stop_results: [] }));
        return Promise.reject(new Error(`unexpected fetch: ${url}`));
      });
    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4);
    });
    const buttons = await findAllByRole("button");
    const runAllBtn = buttons[0] as HTMLButtonElement;
    const stopAllBtn = buttons[1] as HTMLButtonElement;

    // Simulate the start of a Run all (no completion yet).
    dispatchSse("bulk-action", { phase: "started", action: "restart" });
    await waitFor(() => expect(runAllBtn.textContent).toBe("Starting…"));

    // Stop all MUST be disabled — the lock keeps overlapping fan-outs out.
    expect(stopAllBtn.disabled).toBe(true);

    // Defensive click on Stop all must NOT smuggle a fetch through.
    fireEvent.click(stopAllBtn);
    expect(fetchSpy.mock.calls.find((c) => {
      const url = typeof c[0] === "string" ? c[0] : c[0]?.toString();
      return url === "/api/stop-all";
    })).toBeUndefined();

    // Backend completes; lock releases.
    dispatchSse("bulk-action", { phase: "completed", action: "restart" });
    await waitFor(() => expect(runAllBtn.textContent).toBe("No restart results"));
    expect(stopAllBtn.disabled).toBe(false);
  });

  it("disables Restart while Stop is in flight (mutual exclusion per card)", async () => {
    let resolveStop: (r: Response) => void = () => {};
    const stopInFlight = new Promise<Response>((resolve) => {
      resolveStop = resolve;
    });
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (url === "/api/servers/memory/stop?daemon=default") return stopInFlight;
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });

    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4); // 2 bulk + 2 per-card
    });
    const buttons = await findAllByRole("button");
    const restartBtn = buttons[2] as HTMLButtonElement;
    const stopBtn = buttons[3] as HTMLButtonElement;

    fireEvent.click(stopBtn);
    await waitFor(() => expect(stopBtn.textContent).toBe("Stopping…"));
    // Restart must be locked while Stop is in flight.
    expect(restartBtn.disabled).toBe(true);

    resolveStop(jsonResponse(200, { stop_results: [] }));
    await waitFor(() => expect(stopBtn.textContent).toBe("Stopped"));
  });
});

// v0.6 Workstream B (§3.1): when the supervisor IPC is down, the backend
// fails loud (/api/status → 500 STATUS_FAILED with the
// "supervisor unreachable — restart the hub" message) instead of falling
// back to the stale scheduler scan and painting Running daemons as
// failed/Restarting. The Dashboard must surface that as an explicit
// degraded state — the "Failed to load status" banner carrying the
// backend message, plus the "Restart supervisor" recovery affordance —
// NOT a misleading row of failed/Restarting cards.
describe("DashboardScreen — supervisor-down fail-loud (Workstream B §3.1)", () => {
  beforeEach(() => {
    cleanup();
    vi.restoreAllMocks();
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    cleanup();
  });

  it("renders the degraded banner with the supervisor-down message and NO daemon cards on /api/status 500", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") {
        // The exact envelope writeAPIError emits for the
        // api.ErrSupervisorDown degraded marker.
        return Promise.resolve(
          jsonResponse(500, {
            error: "supervisor unreachable — restart the hub",
            code: "STATUS_FAILED",
          }),
        );
      }
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });

    const { findByTestId, queryByText } = render(<DashboardScreen />);

    // Restart-grace debounce: the FIRST 500 renders the calm Loading state,
    // not the banner — the supervisor may simply be coming up. Advance past
    // the grace window (the 30s poll re-fires each tick; the grace-deadline
    // timer flips persistentlyDegraded once RESTART_GRACE_MS elapses) so the
    // PERSISTENT-down fail-loud banner takes over. The §3.1 assertion below
    // is unchanged — a persistent down MUST still surface the degraded
    // banner; we just exercise it past the grace.
    await vi.advanceTimersByTimeAsync(30_000);
    await vi.advanceTimersByTimeAsync(30_000);
    await vi.advanceTimersByTimeAsync(30_000);

    // The fail-loud banner shows the backend's degraded message verbatim
    // (fetchOrThrow prefixes the path, so the message is a substring).
    const banner = await findByTestId("dashboard-error");
    expect(banner.textContent).toContain("supervisor unreachable — restart the hub");

    // NO daemon cards — the operator must not see Running daemons painted
    // as failed/Restarting from stale scheduler data.
    expect(document.querySelectorAll(".cards .card").length).toBe(0);

    // The recovery affordance must be present and prominent so the
    // operator can act on the "restart the hub" guidance.
    expect(queryByText("Restart supervisor")).not.toBeNull();
  });

  it("initial /api/status failure shows a calm Loading state, not the alarming banner", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") {
        return Promise.resolve(
          jsonResponse(500, {
            error: "supervisor unreachable — restart the hub",
            code: "STATUS_FAILED",
          }),
        );
      }
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });

    const { findByTestId, queryByTestId } = render(<DashboardScreen />);

    // The first failure is inside the startup grace → calm Loading state,
    // NOT the degraded banner. (Flush the initial /api/status promise.)
    await vi.advanceTimersByTimeAsync(0);
    const loading = await findByTestId("dashboard-loading");
    expect(loading.textContent).toContain("Loading status…");
    expect(queryByTestId("dashboard-error")).toBeNull();
  });

  it("does NOT render the degraded banner on the happy path (no false positive)", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([runningRow]));
    const { findAllByRole, queryByTestId } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4); // 2 bulk + 2 per-card → cards rendered
    });
    // The error banner must be absent when the supervisor is up.
    expect(queryByTestId("dashboard-error")).toBeNull();
  });

  // Fix B (bug 2026-07-19): a transient supervisor restart/handoff window
  // (deploy, RestartV3 self-restart) makes /api/status fail for a few
  // seconds AFTER the dashboard has already loaded. That must NOT flash the
  // RED banner — it debounces to a calm reconnecting cue within
  // RESTART_GRACE_MS, and only turns RED once the streak passes the bound
  // (fail-loud on a genuine prolonged outage preserved).
  it("debounces the RED banner across a restart window: calm reconnecting cue within grace, RED past the bound", async () => {
    let statusFails = false;
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") {
        if (statusFails) {
          return Promise.resolve(
            jsonResponse(500, {
              error: "supervisor unreachable — restart the hub",
              code: "STATUS_FAILED",
            }),
          );
        }
        return Promise.resolve(statusResponse([runningRow]));
      }
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });

    const { findAllByRole, findByTestId, queryByTestId, queryByText } = render(
      <DashboardScreen />,
    );

    // One successful /api/status → hasEverLoaded=true, cards render, no error.
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4); // 2 bulk + 2 per-card
    });
    expect(queryByTestId("dashboard-error")).toBeNull();

    // Supervisor enters a restart/handoff window: /api/status now 500s.
    statusFails = true;

    // Advance to the next 30s poll — the first failure marks degradedSince,
    // but we are still WITHIN the grace window (elapsed 0 < RESTART_GRACE_MS).
    // A calm reconnecting cue renders, NOT the RED banner.
    await vi.advanceTimersByTimeAsync(30_000);
    expect(queryByTestId("dashboard-error")).toBeNull();
    const reconnecting = await findByTestId("dashboard-reconnecting");
    expect(reconnecting.textContent).toContain("Reconnecting");

    // Advance PAST RESTART_GRACE_MS (20s) from the first failure. At the bound
    // the grace-deadline effect fires ONE fresh /api/status recheck; the
    // supervisor is still down so it resolves 500 → a fresh failing observation
    // AT the bound flips `persistentlyDegraded` and the RED fail-loud banner
    // takes over (prolonged outage → RED preserved). The advance is wrapped in
    // `act` because RED now comes from the async recheck resolving inside the
    // effect (grace-timer → re-render → effect → recheck → setState), and act()
    // flushes that render+microtask chain under fake timers.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20_001);
    });
    const banner = await findByTestId("dashboard-error");
    expect(banner.textContent).toContain("supervisor unreachable — restart the hub");
    // The reconnecting cue is gone; the RecoveryActions affordance is present.
    expect(queryByTestId("dashboard-reconnecting")).toBeNull();
    expect(queryByText("Restart supervisor")).not.toBeNull();
  });
});

// Fix B round-2 (decision 2026-07-19-dashboard-degraded-fresh-observation-gated-red,
// `## Correction`): RED is a PURE render-time comparison of two committed
// observation timestamps (`lastFailAt - degradedSince >= bound`), never elapsed
// time and never a latched boolean. These repros lock in the two P1 concurrency
// defects the reverted round-1 boolean+recheck-confirmer shipped, plus the
// original bot-#564-P1 stale-sample false RED that the base ELAPSED gate had.
describe("DashboardScreen — fresh-observation-gated RED (Fix B round-2)", () => {
  // The exact 500 envelope api.ErrSupervisorDown surfaces.
  const supervisorDown500 = () =>
    jsonResponse(500, {
      error: "supervisor unreachable — restart the hub",
      code: "STATUS_FAILED",
    });
  const runningDelta = {
    server: "memory",
    daemon: "default",
    port: 9123,
    pid: 12345,
    state: "Running",
  };

  beforeEach(() => {
    cleanup();
    vi.restoreAllMocks();
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    cleanup();
  });

  // bot #564 P1 (the base ELAPSED gate's bug): a supervisor that RECOVERS
  // silently within grace (no daemon-state SSE delta, no interim poll) was
  // flipped RED purely on elapsed time at the bound — a false RED on a stale
  // failure sample. The timestamp gate fires ONE fresh recheck AT the bound;
  // it observes HEALTH → clears the streak → no RED. FAILS on the base elapsed
  // gate (which would show RED at the bound regardless of the fresh sample).
  it("silent recovery within grace: the bound recheck observes health → no false RED", async () => {
    let healthy = true;
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") {
        return Promise.resolve(healthy ? statusResponse([runningRow]) : supervisorDown500());
      }
      if (url === "/api/scan") return Promise.resolve(scanResponse([]));
      if (url === "/api/hub/health") {
        return Promise.resolve(jsonResponse(200, { state: "healthy", degraded: false }));
      }
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });

    const { findAllByRole, findByTestId, queryByTestId } = render(<DashboardScreen />);
    await waitFor(async () => {
      expect((await findAllByRole("button")).length).toBe(4);
    });

    // A transient blip marks the streak via the SSE poller-error (no poll needed).
    // The supervisor is ALREADY healthy again (healthy stays true) — it just
    // never emitted a clearing daemon-state delta.
    act(() => {
      dispatchSse("poller-error", { err: "supervisor unreachable — restart the hub" });
    });
    expect(queryByTestId("dashboard-error")).toBeNull();
    await findByTestId("dashboard-reconnecting");

    // Cross the grace bound (RESTART_GRACE_MS = 20_000). At the bound the recheck
    // GETs /api/status → success → clears the streak. No RED on the stale sample.
    // (A second act flush lets the async recheck's success resolution — issued
    // mid-advance from inside the grace effect — commit under fake timers.)
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20_000 + 2_000);
    });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    // The bound recheck observed HEALTH → cards render, NO RED, no reconnecting.
    await findByTestId("dashboard-card");
    expect(queryByTestId("dashboard-error")).toBeNull();
    expect(queryByTestId("dashboard-reconnecting")).toBeNull();
    expect(document.querySelectorAll(".cards .card").length).toBeGreaterThan(0);
  });

  // R1 — round-1 Defect 2 (stale recheck after recovery re-stamps RED on a new
  // age-0 streak). The corrected render gate compares the two timestamps: a
  // failing recheck that resolves AFTER an SSE recovery re-latches an AGE-0
  // streak (lastFailAt - degradedSince = 0 < bound) so it can NEVER stamp RED.
  // (On round-1 the recheck's .then set redConfirmed=true and the catch re-set
  // degradedSince → RED. FAILS on round-1's boolean gate; here dashboard-error
  // stays null.) A fresh failing observation legitimately opens a NEW grace
  // window (calm reconnecting cue), which is correct — the guard is NO RED.
  it("stale failing recheck after an SSE recovery never stamps RED (age-0 streak)", async () => {
    let statusCall = 0;
    let resolveRecheck!: (r: Response) => void;
    const deferredRecheck = new Promise<Response>((res) => {
      resolveRecheck = res;
    });
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") {
        statusCall += 1;
        if (statusCall === 1) return Promise.resolve(statusResponse([runningRow])); // mount
        if (statusCall === 2) return Promise.resolve(supervisorDown500()); // poll@30s
        return deferredRecheck; // call 3 = bound recheck, deferred/controlled
      }
      if (url === "/api/scan") return Promise.resolve(scanResponse([]));
      if (url === "/api/hub/health") {
        return Promise.resolve(jsonResponse(200, { state: "healthy", degraded: false }));
      }
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });

    const { findAllByRole, queryByTestId } = render(<DashboardScreen />);
    await waitFor(async () => {
      expect((await findAllByRole("button")).length).toBe(4);
    });

    // poll@30s → 500 → amber (within grace).
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    expect(queryByTestId("dashboard-error")).toBeNull();

    // Cross the bound → the ONE recheck is issued but stays IN-FLIGHT (deferred).
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20_001);
    });
    expect(statusCall).toBe(3); // the bound recheck was issued
    expect(queryByTestId("dashboard-error")).toBeNull(); // still no RED (recheck pending)

    // SSE Running delta → recovery: streak clears, cards render, no error.
    act(() => {
      dispatchSse("daemon-state", runningDelta);
    });
    await waitFor(() => {
      expect(document.querySelectorAll(".cards .card").length).toBeGreaterThan(0);
    });
    expect(queryByTestId("dashboard-error")).toBeNull();

    // NOW the stale recheck resolves FAILING, AFTER the recovery. It re-latches
    // an age-0 streak (degradedSince and lastFailAt are the same instant) → the
    // timestamp gate yields 0 < bound → NO false RED. (This is the Defect-2
    // guard: on round-1 the banner would go RED here.)
    await act(async () => {
      resolveRecheck(supervisorDown500());
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(queryByTestId("dashboard-error")).toBeNull();
  });

  // R2 — round-1 Defect 1 (a hung recheck was the SINGLE RED writer → RED never
  // fired). RED now has NO single writer: any resolved-failing past-bound
  // observation confirms it. Here the bound recheck HANGS forever, yet the next
  // 30s poll confirms RED. (FAILS on round-1's single-writer gate AND on the
  // base elapsed gate — see the mid-test assertion.)
  it("a hung recheck does not wedge RED: the next failing poll still confirms it", async () => {
    let statusCall = 0;
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") {
        statusCall += 1;
        if (statusCall === 1) return Promise.resolve(statusResponse([runningRow])); // mount
        if (statusCall === 3) return new Promise<Response>(() => {}); // bound recheck HANGS
        return Promise.resolve(supervisorDown500()); // every poll (2, 4, ...) fails
      }
      if (url === "/api/scan") return Promise.resolve(scanResponse([]));
      if (url === "/api/hub/health") {
        return Promise.resolve(jsonResponse(200, { state: "healthy", degraded: false }));
      }
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });

    const { findAllByRole, findByTestId, queryByTestId } = render(<DashboardScreen />);
    await waitFor(async () => {
      expect((await findAllByRole("button")).length).toBe(4);
    });

    // poll@30s → 500 → amber.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    expect(queryByTestId("dashboard-error")).toBeNull();

    // Cross the bound → the recheck is issued and HANGS. Round-1 would be wedged
    // here (its single writer never resolves). The base elapsed gate would
    // WRONGLY show RED at the bound (this assertion is what fails on the base).
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20_001);
    });
    expect(statusCall).toBe(3); // recheck issued (and hung)
    expect(queryByTestId("dashboard-error")).toBeNull(); // no RED yet — recheck hung, no fresh sample

    // The NEXT 30s poll resolves 500 — a fresh failing observation past the bound
    // (lastFailAt=~60s, degradedSince=~30s → >= bound) → RED, despite the hung
    // recheck. No single writer.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });
    const banner = await findByTestId("dashboard-error");
    expect(banner.textContent).toContain("supervisor unreachable — restart the hub");
  });

  // R2b — the REQUEST_TIMEOUT_MS abort closes the wedged-handler fail-unsafe: a
  // handler that accepts TCP but never responds makes every /api/status hang.
  // The bound recheck hangs too, but its abort turns it into a RESOLVED failing
  // observation (AbortError) past the bound → RED (with the timeout message).
  // Without the abort the banner would hang amber forever.
  it("the abort deadline confirms RED when the recheck hangs (wedged-handler fail-safe)", async () => {
    let firstStatus = true;
    vi.spyOn(globalThis, "fetch").mockImplementation(
      (input: Request | string | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") {
          if (firstStatus) {
            firstStatus = false;
            return Promise.resolve(statusResponse([runningRow])); // mount success
          }
          // Wedged handler: hang until the client abort fires.
          return new Promise<Response>((_, reject) => {
            init?.signal?.addEventListener("abort", () => {
              reject(new DOMException("aborted", "AbortError"));
            });
          });
        }
        if (url === "/api/scan") return Promise.resolve(scanResponse([]));
        if (url === "/api/hub/health") {
          return Promise.resolve(jsonResponse(200, { state: "healthy", degraded: false }));
        }
        return Promise.reject(new Error(`unexpected fetch: ${url}`));
      },
    );

    const { findAllByRole, findByTestId, queryByTestId } = render(<DashboardScreen />);
    await waitFor(async () => {
      expect((await findAllByRole("button")).length).toBe(4);
    });

    // Mark the streak via SSE (immediate, no hang).
    act(() => {
      dispatchSse("poller-error", { err: "supervisor unreachable — restart the hub" });
    });
    await findByTestId("dashboard-reconnecting");

    // Cross the bound (RESTART_GRACE_MS = 20_000) → the recheck fires and HANGS
    // (not yet aborted).
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20_000 + 200);
    });
    expect(queryByTestId("dashboard-error")).toBeNull(); // still amber — abort pending

    // Cross the abort deadline (REQUEST_TIMEOUT_MS = 8_000) → the recheck aborts
    // → AbortError → a resolved failing observation past the bound → RED with the
    // timeout message.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(8_000);
    });
    const banner = await findByTestId("dashboard-error");
    expect(banner.textContent).toContain("supervisor not responding (timed out)");
  });

  // Round-3 request-freshness guard (Sol Area-4 / arch F1): two /api/status calls
  // are in flight and resolve OUT OF ISSUE ORDER. A later-issued FAILING poll (B)
  // sets RED; an earlier-issued SUCCESS recheck (A, from a momentary up-blip) then
  // resolves STALE. Without the loadSeqRef/appliedSeqRef guard, A's success clears
  // degradedSince/lastFailAt → RED is falsely dropped/delayed. The guard drops A
  // (seq < appliedSeqRef, a later-issued call already applied) → RED PRESERVED.
  // FAILS on the HEAD baseline (no guard): the stale success clears the banner.
  it("out-of-order resolution: a stale-issued success does not clear a fresher-issued failure's RED", async () => {
    let statusCall = 0;
    let resolveA!: (r: Response) => void; // earlier-issued bound recheck (up-blip → success)
    let resolveB!: (r: Response) => void; // later-issued 30s poll (failure)
    const deferredA = new Promise<Response>((res) => {
      resolveA = res;
    });
    const deferredB = new Promise<Response>((res) => {
      resolveB = res;
    });
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") {
        statusCall += 1;
        if (statusCall === 1) return Promise.resolve(statusResponse([runningRow])); // mount
        if (statusCall === 2) return deferredA; // bound recheck (issued EARLIER), deferred
        if (statusCall === 3) return deferredB; // 30s poll (issued LATER), deferred
        return Promise.resolve(supervisorDown500());
      }
      if (url === "/api/scan") return Promise.resolve(scanResponse([]));
      if (url === "/api/hub/health") {
        return Promise.resolve(jsonResponse(200, { state: "healthy", degraded: false }));
      }
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });

    const { findAllByRole, findByTestId, queryByTestId } = render(<DashboardScreen />);
    await waitFor(async () => {
      expect((await findAllByRole("button")).length).toBe(4);
    });

    // Start the streak via SSE (no fetch), then cross the bound → the ONE recheck
    // (call 2 = A, issued EARLIER) fires and stays in flight (deferred).
    act(() => {
      dispatchSse("poller-error", { err: "supervisor unreachable — restart the hub" });
    });
    await findByTestId("dashboard-reconnecting");
    await act(async () => {
      await vi.advanceTimersByTimeAsync(20_001);
    });
    expect(statusCall).toBe(2); // A (bound recheck) issued, in flight

    // Advance to the next 30s poll → call 3 = B (issued LATER) fires, in flight.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });
    expect(statusCall).toBe(3); // B (poll) issued — both A and B now in flight
    expect(queryByTestId("dashboard-error")).toBeNull(); // no RED yet (both pending)

    // Resolve B FIRST (later-issued, fresh failing observation, past bound) → RED.
    // advanceTimersByTimeAsync fully flushes B's async fetch→setState→re-render
    // chain (2 Promise.resolve ticks are too few to walk fetchOrThrow's awaits).
    await act(async () => {
      resolveB(supervisorDown500());
      await vi.advanceTimersByTimeAsync(100);
    });
    const banner2 = await findByTestId("dashboard-error");
    expect(banner2.textContent).toContain("supervisor unreachable — restart the hub");

    // Resolve A LAST (earlier-issued, STALE success). With the guard it is dropped
    // (seq 2 < appliedSeqRef 3) → does NOT clear the streak → RED PRESERVED. Without
    // the guard (HEAD baseline) A's success would run setDegradedSince(null)/
    // setLastFailAt(null) → RED falsely cleared → this assertion FAILS (teeth).
    await act(async () => {
      resolveA(statusResponse([runningRow]));
      await vi.advanceTimersByTimeAsync(100);
    });
    expect(queryByTestId("dashboard-error")).not.toBeNull(); // RED preserved (stale A dropped)
    expect(queryByTestId("dashboard-reconnecting")).toBeNull();
  });

  // Anti-D1 sampling-density guard: a persistent outage over a ~51s window issues
  // EXACTLY 3 /api/status calls — mount + the 30s poll + the ONE bound recheck.
  // A fast-poll-while-degraded (the reverted D1 fix) would issue ~10 here and let
  // a flapping supervisor streak-reset RED away.
  it("sampling density: exactly one recheck per streak, no fast poll (anti-D1)", async () => {
    let statusCalls = 0;
    let healthy = true;
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") {
        statusCalls += 1;
        return Promise.resolve(healthy ? statusResponse([runningRow]) : supervisorDown500());
      }
      if (url === "/api/scan") return Promise.resolve(scanResponse([]));
      if (url === "/api/hub/health") {
        return Promise.resolve(jsonResponse(200, { state: "healthy", degraded: false }));
      }
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });

    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      expect((await findAllByRole("button")).length).toBe(4); // mount success (call 1)
    });

    // Supervisor goes down persistently.
    healthy = false;
    // ~51s window: poll@30s (call 2) + bound recheck@~50s (call 3). The poll@60s
    // is NOT reached at 51s, and there is NO fast poll → exactly 3 calls.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(51_000);
    });
    expect(statusCalls).toBe(3);
  });
});

describe("DashboardScreen — unmanaged stdio anti-drift signal", () => {
  beforeEach(() => {
    cleanup();
    vi.restoreAllMocks();
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    cleanup();
  });

  it("renders a Discovery adopt banner when /api/scan contains unmanaged stdio entries", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (url === "/api/scan") {
        return Promise.resolve(
          scanResponse([
            {
              name: "local-stdio",
              status: "unknown",
              client_presence: { "claude-code": { transport: "stdio", endpoint: "npx" } },
            },
            {
              name: "local-uvx",
              status: "unknown",
              client_presence: { "codex-cli": { transport: "stdio", endpoint: "uvx" } },
            },
            {
              name: "context7",
              status: "external",
              client_presence: { "claude-code": { transport: "http", endpoint: "https://mcp.context7.com/mcp" } },
            },
          ]),
        );
      }
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });

    const { findByTestId } = render(<DashboardScreen />);
    const banner = await findByTestId("dashboard-unmanaged-stdio");
    expect(banner.textContent).toContain("⚠ 2 unmanaged MCP servers bypassing the hub");
    const link = banner.querySelector("a") as HTMLAnchorElement | null;
    expect(link?.textContent).toBe("Adopt");
    expect(link?.getAttribute("href")).toBe("#/migration");
  });

  it("does not render the unmanaged stdio banner when /api/scan has no drift entries", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (url === "/api/scan") {
        return Promise.resolve(
          scanResponse([
            {
              name: "fetch",
              status: "can-migrate",
              client_presence: { "claude-code": { transport: "stdio", endpoint: "npx" } },
            },
            {
              name: "odd-remote",
              status: "unknown",
              client_presence: { "claude-code": { transport: "http", endpoint: "https://example.test/mcp" } },
            },
          ]),
        );
      }
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });

    const { findAllByRole, queryByTestId } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4);
    });
    expect(queryByTestId("dashboard-unmanaged-stdio")).toBeNull();
  });
});

// Roadmap §B: per-daemon expanded-card metrics. UPTIME is derived
// server-side from the supervisor's started_at (DaemonStatus.uptime_sec);
// RAM is the live working-set bytes looked up by current_pid
// (DaemonStatus.ram_bytes). Both render as .card-kv rows alongside
// Port/PID/State and are omitted when absent/zero.
describe("formatUptime", () => {
  it("humanizes seconds into the two-largest-unit form", () => {
    expect(formatUptime(0)).toBe("");
    expect(formatUptime(undefined)).toBe("");
    expect(formatUptime(-5)).toBe("");
    expect(formatUptime(47)).toBe("47s");
    expect(formatUptime(60)).toBe("1m");
    expect(formatUptime(90)).toBe("1m 30s");
    expect(formatUptime(3600)).toBe("1h");
    expect(formatUptime(2 * 3600 + 14 * 60)).toBe("2h 14m"); // the spec example
    expect(formatUptime(86400)).toBe("1d");
    expect(formatUptime(3 * 86400 + 5 * 3600)).toBe("3d 5h");
  });
});

describe("formatBytes", () => {
  it("humanizes byte counts in binary units", () => {
    expect(formatBytes(0)).toBe("");
    expect(formatBytes(undefined)).toBe("");
    expect(formatBytes(-1)).toBe("");
    expect(formatBytes(512)).toBe("512 B");
    expect(formatBytes(48 * 1024 * 1024)).toBe("48 MB"); // the spec example
    expect(formatBytes(1024)).toBe("1 KB");
    expect(formatBytes(Math.round(1.2 * 1024 * 1024 * 1024))).toBe("1.2 GB");
  });
});

// Pre-spawn existence gate (P1.1) — RENDER coverage.
//
// The pure collapse rule and the copy are unit-tested in lib/spawnHold.test.ts.
// That is NOT the same as proving the Dashboard renders them: an earlier
// revision shipped a correct derivation whose banner nothing verified, and the
// whole feature exists because a correct diagnosis that never reaches a screen
// is worth nothing. These tests drive the real screen from /api/status rows.
describe("DashboardScreen — spawn-hold delivery (banner + card row)", () => {
  beforeEach(() => {
    cleanup();
    vi.restoreAllMocks();
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    cleanup();
  });

  const BIN = "C:\\Users\\<dev>\\.local\\bin\\mcphub.exe";
  const heldRow = (server: string): DaemonStatus => ({
    server,
    daemon: "default",
    state: "Stopped",
    spawn_hold_reason: "missing-binary",
    spawn_hold_path: BIN,
  });

  it("renders the fleet banner naming the cause, the path and the remedy", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      statusResponse([heldRow("memory"), heldRow("fetch"), heldRow("time")]),
    );
    const { findByTestId } = render(<DashboardScreen />);

    const banner = await findByTestId("dashboard-fleet-hold");
    expect(banner.getAttribute("data-hold-reason")).toBe("missing-binary");
    expect(banner.getAttribute("data-hold-count")).toBe("3");
    // role=alert is load-bearing: the operator must not have to go looking.
    expect(banner.getAttribute("role")).toBe("alert");
    expect(banner.textContent).toContain("3 servers cannot start");
    expect(banner.textContent).toContain(BIN);
    expect(banner.textContent?.toLowerCase()).toContain("reinstall");
  });

  it("renders the per-card row so the operator sees WHICH server is held", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([heldRow("memory")]));
    const { findByTestId } = render(<DashboardScreen />);

    const row = await findByTestId("spawn-hold-row");
    expect(row.getAttribute("data-hold-reason")).toBe("missing-binary");
    expect(row.textContent).toContain("Cannot start");
    expect(row.textContent).toContain("mcphub program file missing");
  });

  // FIX-3: on a one-server host the card's remedy is hover-only, so the banner
  // must still fire — otherwise the cause is visible and the fix is not.
  it("still banners the remedy when only ONE server is held", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      statusResponse([heldRow("memory"), { server: "time", daemon: "default", state: "Running" }]),
    );
    const { findByTestId } = render(<DashboardScreen />);

    const banner = await findByTestId("dashboard-fleet-hold");
    expect(banner.textContent).toContain("1 server cannot start");
    expect(banner.textContent?.toLowerCase()).toContain("reinstall");
  });

  it("shows no banner and no hold row for a healthy fleet", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      statusResponse([
        { server: "memory", daemon: "default", state: "Running", pid: 42, uptime_sec: 300 },
      ]),
    );
    const { findByTestId, queryByTestId } = render(<DashboardScreen />);
    // Anchor on a row that DOES render for a healthy daemon, so the absence
    // assertions below run against a fully-rendered card rather than an empty
    // screen (which would make them vacuously true).
    await findByTestId("uptime-row");
    expect(queryByTestId("dashboard-fleet-hold")).toBeNull();
    expect(queryByTestId("spawn-hold-row")).toBeNull();
  });
});

describe("DashboardScreen — expanded-card metrics (Uptime + RAM)", () => {
  beforeEach(() => {
    cleanup();
    vi.restoreAllMocks();
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    cleanup();
  });

  it("renders Uptime and RAM rows when uptime_sec + ram_bytes are present", async () => {
    const row: DaemonStatus = {
      server: "memory",
      daemon: "default",
      port: 9123,
      pid: 12345,
      state: "Running",
      uptime_sec: 2 * 3600 + 14 * 60, // 2h 14m
      ram_bytes: 48 * 1024 * 1024, // 48 MB
    };
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([row]));
    const { findByTestId } = render(<DashboardScreen />);

    const uptimeRow = await findByTestId("uptime-row");
    expect(uptimeRow.textContent).toContain("Uptime");
    expect(uptimeRow.textContent).toContain("2h 14m");

    const ramRow = await findByTestId("ram-row");
    expect(ramRow.textContent).toContain("RAM");
    expect(ramRow.textContent).toContain("48 MB");
  });

  it("omits the Uptime row when uptime_sec is absent/zero", async () => {
    const row: DaemonStatus = {
      server: "memory",
      daemon: "default",
      port: 9123,
      pid: 12345,
      state: "Running",
      ram_bytes: 10 * 1024 * 1024,
      // no uptime_sec
    };
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([row]));
    const { findByTestId, queryByTestId } = render(<DashboardScreen />);
    // RAM row present confirms the card rendered.
    await findByTestId("ram-row");
    expect(queryByTestId("uptime-row")).toBeNull();
  });

  it("omits the RAM row when ram_bytes is absent (non-Windows / lookup failed)", async () => {
    const row: DaemonStatus = {
      server: "memory",
      daemon: "default",
      port: 9123,
      pid: 12345,
      state: "Running",
      uptime_sec: 300,
      // no ram_bytes
    };
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([row]));
    const { findByTestId, queryByTestId } = render(<DashboardScreen />);
    await findByTestId("uptime-row");
    expect(queryByTestId("ram-row")).toBeNull();
  });

  it("does not add extra buttons (metric rows are non-interactive divs)", async () => {
    const row: DaemonStatus = {
      server: "memory",
      daemon: "default",
      port: 9123,
      pid: 12345,
      state: "Running",
      uptime_sec: 300,
      ram_bytes: 10 * 1024 * 1024,
    };
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([row]));
    const { findAllByRole } = render(<DashboardScreen />);
    // 2 bulk header + 2 per-card (Restart + Stop) — metric rows must NOT
    // contribute buttons, so the long-standing count invariant holds.
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      expect(buttons.length).toBe(4);
    });
  });
});

describe("DashboardScreen — recent failures delivery", () => {
  beforeEach(() => {
    cleanup();
    vi.restoreAllMocks();
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    cleanup();
  });

  it("retains a positive snapshot through an ordinary SSE delta, then clears it on a full zero snapshot", async () => {
    let statusCalls = 0;
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") {
        statusCalls++;
        return Promise.resolve(statusResponse([
          { ...runningRow, crashes_in_window: statusCalls === 1 ? 2 : 0 },
        ]));
      }
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });

    const view = render(<DashboardScreen />);
    await view.findByText("Port");
    const metric = view.getByText("Recent failures:");
    expect(metric.closest(".card-kv")?.textContent).toBe("Recent failures:2");

    act(() => dispatchSse("daemon-state", {
      server: runningRow.server,
      daemon: runningRow.daemon,
      state: "Running",
    }));
    expect(view.getByText("Recent failures:").closest(".card-kv")?.textContent).toBe("Recent failures:2");

    await vi.advanceTimersByTimeAsync(30_000);
    expect(statusCalls).toBe(2);
    expect(view.queryByText("Recent failures:")).toBeNull();
  });

  it.each([undefined, 0, -1, Number.NaN, Number.POSITIVE_INFINITY, 1.5])(
    "omits absent or invalid failure count %s without asserting a healthy zero",
    async (count) => {
      vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([
        count === undefined ? { ...runningRow } : { ...runningRow, crashes_in_window: count },
      ]));
      const view = render(<DashboardScreen />);
      await view.findByText("Port");
      expect(view.queryByText("Recent failures:")).toBeNull();
    },
  );
});

// Flowbite-Card metric cards (Feature 3): each daemon card now carries a
// "View logs" link (an <a>, NOT a button) plus Flowbite Card shell classes
// and a Flowbite state badge.
describe("DashboardScreen — Flowbite card layout + View-logs link", () => {
  beforeEach(() => {
    cleanup();
    vi.restoreAllMocks();
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    cleanup();
  });

  it("renders a View-logs link as an anchor to #/logs (not a button)", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([runningRow]));
    const { findByTestId } = render(<DashboardScreen />);
    const link = (await findByTestId("card-view-logs")) as HTMLAnchorElement;
    expect(link.tagName).toBe("A");
    expect(link.getAttribute("href")).toBe("#/logs");
  });

  it("does not add extra buttons (View-logs is a link)", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([runningRow]));
    const { findAllByRole } = render(<DashboardScreen />);
    await waitFor(async () => {
      const buttons = await findAllByRole("button");
      // Still 2 bulk + 2 per-card — the View-logs <a> is link-role, not button.
      expect(buttons.length).toBe(4);
    });
  });

  it("applies Flowbite Card shell classes while keeping the .card test hook", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(statusResponse([runningRow]));
    const { findByTestId } = render(<DashboardScreen />);
    const card = await findByTestId("dashboard-card");
    // Both the legacy class (status coloring + .cards .card selector) and
    // the Flowbite Card vocabulary are present.
    expect(card.className).toContain("card");
    expect(card.className).toContain("rounded-lg");
    expect(card.className).toContain("shadow-sm");
  });
});

describe("DashboardScreen — hub-health banner (Phase-0 item 1)", () => {
  function mockDashboardFetch(hubHealth: Record<string, unknown> = {
    state: "healthy",
    degraded: false,
  }) {
    return vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (url === "/api/hub/health") return Promise.resolve(jsonResponse(200, hubHealth));
      if (url === "/api/scan") return Promise.resolve(scanResponse([]));
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });
  }

  beforeEach(() => {
    cleanup();
    vi.restoreAllMocks();
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
    cleanup();
  });

  it("hydrates a needs-reconcile banner from the initial GET without SSE", async () => {
    mockDashboardFetch({
      state: "needs-reconcile",
      degraded: true,
      operator_action: "mcphub install --reconcile-hub-mode",
    });
    const { findByTestId } = render(<DashboardScreen />);

    const banner = await findByTestId("dashboard-hub-health");
    expect(banner.getAttribute("data-hub-state")).toBe("needs-reconcile");
    expect(banner.textContent).toContain("mcphub install --reconcile-hub-mode");
    expect(banner.textContent).toContain("notice clears when the hub GUI restarts");
  });

  it("re-hydrates hub health on every SSE open, including reconnect", async () => {
    const healthResponses = [
      { state: "healthy", degraded: false },
      {
        state: "needs-reconcile",
        degraded: true,
        operator_action: "mcphub install --reconcile-hub-mode",
      },
      { state: "down", degraded: true },
    ];
    let healthCalls = 0;
    let resolveFirstOpenFetch!: () => void;
    const firstOpenFetch = new Promise<void>((resolve) => {
      resolveFirstOpenFetch = resolve;
    });
    let resolveReconnectOpenFetch!: () => void;
    const reconnectOpenFetch = new Promise<void>((resolve) => {
      resolveReconnectOpenFetch = resolve;
    });
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (url === "/api/hub/health") {
        healthCalls += 1;
        if (healthCalls === 2) resolveFirstOpenFetch();
        if (healthCalls === 3) resolveReconnectOpenFetch();
        const body = healthResponses.shift();
        if (!body) return Promise.reject(new Error("unexpected extra hub-health fetch"));
        return Promise.resolve(jsonResponse(200, body));
      }
      if (url === "/api/scan") return Promise.resolve(scanResponse([]));
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });
    const { findAllByRole, findByTestId } = render(<DashboardScreen />);
    await findAllByRole("button");
    expect(healthCalls).toBe(1);

    const stream = activeStubEventSource();
    act(() => {
      stream.triggerOpen();
    });
    await firstOpenFetch;
    expect(healthCalls).toBe(2);
    let banner = await findByTestId("dashboard-hub-health");
    expect(banner.getAttribute("data-hub-state")).toBe("needs-reconcile");

    act(() => {
      stream.triggerError();
    });
    expect((await findByTestId("connection-badge")).textContent).toContain("reconnecting");
    act(() => {
      stream.triggerOpen();
    });
    await reconnectOpenFetch;
    expect(healthCalls).toBe(3);
    banner = await findByTestId("dashboard-hub-health");
    await waitFor(() => expect(banner.getAttribute("data-hub-state")).toBe("down"));
  });

  it("re-hydrates hub health when the document becomes visible", async () => {
    const healthResponses = [
      { state: "healthy", degraded: false },
      { state: "down", degraded: true },
    ];
    let healthCalls = 0;
    vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (url === "/api/hub/health") {
        healthCalls += 1;
        const body = healthResponses.shift();
        if (!body) return Promise.reject(new Error("unexpected extra hub-health fetch"));
        return Promise.resolve(jsonResponse(200, body));
      }
      if (url === "/api/scan") return Promise.resolve(scanResponse([]));
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });
    const { findAllByRole, findByTestId } = render(<DashboardScreen />);
    await findAllByRole("button");
    await waitFor(() => expect(healthCalls).toBe(1));

    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });

    await waitFor(() => expect(healthCalls).toBe(2));
    const banner = await findByTestId("dashboard-hub-health");
    expect(banner.getAttribute("data-hub-state")).toBe("down");
  });

  it("re-hydrates hub health on the 60-second interval", async () => {
    let healthCalls = 0;
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (url === "/api/hub/health") {
        healthCalls += 1;
        return Promise.resolve(jsonResponse(200, { state: "healthy", degraded: false }));
      }
      if (url === "/api/scan") return Promise.resolve(scanResponse([]));
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });
    const { findAllByRole } = render(<DashboardScreen />);
    await findAllByRole("button");
    await waitFor(() => expect(healthCalls).toBe(1));

    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_000);
    });

    await waitFor(() => expect(healthCalls).toBe(2));
  });

  it("keeps a newer hub-health SSE state when the mount GET resolves stale", async () => {
    let resolveMountHealth!: (response: Response) => void;
    const mountHealth = new Promise<Response>((resolve) => {
      resolveMountHealth = resolve;
    });
    let healthCalls = 0;
    let resolveMountHealthRequested!: () => void;
    const mountHealthRequested = new Promise<void>((resolve) => {
      resolveMountHealthRequested = resolve;
    });
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (url === "/api/hub/health") {
        healthCalls += 1;
        resolveMountHealthRequested();
        return mountHealth;
      }
      if (url === "/api/scan") return Promise.resolve(scanResponse([]));
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });
    const { findAllByRole, findByTestId } = render(<DashboardScreen />);
    await findAllByRole("button");
    await mountHealthRequested;
    expect(healthCalls).toBe(1);

    dispatchSse("hub-health", { state: "recovering", degraded: true });
    let banner = await findByTestId("dashboard-hub-health");
    expect(banner.getAttribute("data-hub-state")).toBe("recovering");

    const staleResponse = jsonResponse(200, { state: "healthy", degraded: false });
    let resolveStaleJSONRead!: () => void;
    const staleJSONRead = new Promise<void>((resolve) => {
      resolveStaleJSONRead = resolve;
    });
    vi.spyOn(staleResponse, "json").mockImplementation(async () => {
      resolveStaleJSONRead();
      return { state: "healthy", degraded: false };
    });
    resolveMountHealth(staleResponse);
    await staleJSONRead;
    await Promise.resolve();
    await Promise.resolve();

    banner = await findByTestId("dashboard-hub-health");
    expect(banner.getAttribute("data-hub-state")).toBe("recovering");
  });

  it("applies an earlier successful mount GET when a later open GET fails", async () => {
    let resolveMountHealth!: (response: Response) => void;
    const mountHealth = new Promise<Response>((resolve) => {
      resolveMountHealth = resolve;
    });
    let healthCalls = 0;
    let resolveOpenHealthRequested!: () => void;
    const openHealthRequested = new Promise<void>((resolve) => {
      resolveOpenHealthRequested = resolve;
    });
    vi.spyOn(globalThis, "fetch").mockImplementation((input: Request | string | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url === "/api/status") return Promise.resolve(statusResponse([runningRow]));
      if (url === "/api/hub/health") {
        healthCalls += 1;
        if (healthCalls === 1) return mountHealth;
        if (healthCalls === 2) {
          resolveOpenHealthRequested();
          return Promise.reject(new Error("open resync failed"));
        }
        return Promise.reject(new Error("unexpected extra hub-health fetch"));
      }
      if (url === "/api/scan") return Promise.resolve(scanResponse([]));
      return Promise.reject(new Error(`unexpected fetch: ${url}`));
    });
    const { findAllByRole, findByTestId } = render(<DashboardScreen />);
    await findAllByRole("button");
    await waitFor(() => expect(healthCalls).toBe(1));

    act(() => {
      activeStubEventSource().triggerOpen();
    });
    await openHealthRequested;
    expect(healthCalls).toBe(2);

    resolveMountHealth(jsonResponse(200, { state: "down", degraded: true }));
    const banner = await findByTestId("dashboard-hub-health");
    expect(banner.getAttribute("data-hub-state")).toBe("down");
  });

  it("shows restart guidance for a down hub-health SSE event", async () => {
    mockDashboardFetch();
    const { findAllByRole, findByTestId } = render(<DashboardScreen />);
    await findAllByRole("button");

    dispatchSse("hub-health", { state: "down", degraded: true });
    const banner = await findByTestId("dashboard-hub-health");
    expect(banner.getAttribute("data-hub-state")).toBe("down");
    expect(banner.textContent).toContain("Restart the hub");
  });

  it("describes needs-reconcile as serving with stale client config", async () => {
    mockDashboardFetch();
    const { findAllByRole, findByTestId } = render(<DashboardScreen />);
    await findAllByRole("button");

    dispatchSse("hub-health", {
      state: "needs-reconcile",
      degraded: true,
      operator_action: "mcphub repair --from-health-event",
    });
    const banner = await findByTestId("dashboard-hub-health");
    expect(banner.textContent).toContain("mcphub repair --from-health-event");
    expect(banner.textContent).not.toContain("mcphub install --reconcile-hub-mode");
    expect(banner.textContent).toContain("notice clears when the hub GUI restarts");
    expect(banner.textContent).not.toContain("cannot reach any server");
  });

  it("shows a degraded hub banner on a needs-reconcile hub-health SSE event, then hides it when healthy", async () => {
    mockDashboardFetch();
    const { findAllByRole, queryByTestId, findByTestId } = render(<DashboardScreen />);
    await findAllByRole("button");

    // Healthy/unknown → no banner (the whole point: green cards never hide a dead hub silently,
    // but a healthy hub shows nothing).
    expect(queryByTestId("dashboard-hub-health")).toBeNull();

    // A needs-reconcile hub is serving on a new address, but stale clients need guidance.
    dispatchSse("hub-health", {
      state: "needs-reconcile",
      degraded: true,
      operator_action: "mcphub install --reconcile-hub-mode",
    });
    const banner = await findByTestId("dashboard-hub-health");
    expect(banner.getAttribute("data-hub-state")).toBe("needs-reconcile");
    expect(banner.textContent).not.toContain("cannot reach any server");
    expect(banner.textContent).toContain("reconcile");

    // Recovered → banner gone.
    dispatchSse("hub-health", { state: "healthy", degraded: false });
    await waitFor(() => expect(queryByTestId("dashboard-hub-health")).toBeNull());
  });
});

describe("DashboardScreen — quarantined daemon recovery", () => {
  const quarantinedRow: DaemonStatus = {
    server: "memory",
    daemon: "default",
    port: 9123,
    state: "Quarantined",
    task_name: "mcp-local-hub-memory-default",
    display_name: "Memory daemon",
  };

  beforeEach(() => {
    cleanup();
    vi.restoreAllMocks();
    vi.useRealTimers();
  });

  afterEach(() => {
    cleanup();
  });

  function mockRecoveryFetch(recoverResponse: Response = jsonResponse(200, {
    task_name: quarantinedRow.task_name,
    state: "respawn_accepted",
    reaped: false,
    port_owner_check: "unbound",
    port_wait_outcome: "not_required",
    audit_handoff: "not_required",
  })) {
    let statusCalls = 0;
    let baselineServerInstance = "33333333-3333-4333-8333-333333333333";
    let baselineAuditState: "released" | "stranded" = "released";
    let activeRecoveryReceiptStatus: "committed_success" | "not_committed" | null = null;
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(
      async (input: Request | string | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") {
          statusCalls += 1;
          return statusResponse([quarantinedRow]);
        }
        if (url === "/api/scan") return scanResponse([]);
        if (url === "/api/hub/health") {
          return jsonResponse(200, { state: "healthy", degraded: false });
        }
        if (url === "/api/daemon/recover/audit-lock-state") {
          return jsonResponse(200, {
            scope: "supervisor_events_log",
            server_instance: baselineServerInstance,
            revision: 1,
            state: baselineAuditState,
            recovery_receipt: null,
            recovery_receipts: [],
          });
        }
        if (url === "/api/daemon/recover/audit-lock-receipt") {
          const request = JSON.parse(String(init?.body)) as Record<string, unknown>;
          if (
            activeRecoveryReceiptStatus === "not_committed" &&
            request.expected_physical !== undefined
          ) {
            return jsonResponse(400, {
              error: "internal error",
              code: "RECOVER_CORRELATION_INVALID",
            });
          }
          activeRecoveryReceiptStatus = null;
          baselineServerInstance = "44444444-4444-4444-8444-444444444444";
          return new Response(null, { status: 204 });
        }
        if (url === "/api/daemon/recover") {
          const request = JSON.parse(String(init?.body)) as {
            audit_lock_attempt: DaemonRecoverCorrelation;
          };
          const responseBody = await recoverResponse.clone().json() as Record<string, unknown>;
          const receiptFreeCodes = new Set([
            "AUDIT_LOCK_ADAPTER_INIT_FAILED",
            "RECOVER_CORRELATION_INVALID",
            "RECOVER_BASELINE_STALE",
            "RECOVER_ATTEMPT_CONFLICT",
            "RECOVER_OCCURRENCE_CONSUMED",
            "RECOVER_OCCURRENCE_CAPACITY_EXCEEDED",
            "RECOVERY_OCCURRENCE_STORE_LOCK_STRANDED",
          ]);
          if (
            responseBody.audit_lock === undefined &&
            !receiptFreeCodes.has(String(responseBody.code ?? ""))
          ) {
            if (responseBody.audit_handoff === "release_unconfirmed") {
              baselineAuditState = "stranded";
            }
            responseBody.audit_lock = {
              scope: "supervisor_events_log",
              server_instance: request.audit_lock_attempt.server_instance,
              revision: 2,
              state:
                responseBody.audit_handoff === "release_unconfirmed"
                  ? "stranded"
                  : responseBody.audit_handoff === "release_pending"
                    ? "outstanding"
                    : "released",
              recovery_receipt: {
                attempt_id: request.audit_lock_attempt.attempt_id,
                occurrence_id: request.audit_lock_attempt.occurrence_id,
                server_instance: request.audit_lock_attempt.server_instance,
                task_name: "\\mcp-local-hub-memory-default",
                status: recoverResponse.ok ? "committed_success" : "not_committed",
                lock_authorization:
                  responseBody.audit_handoff === "release_unconfirmed" ||
                  responseBody.audit_handoff === "release_pending"
                    ? "current_truth"
                    : "none",
                termination_commit_state: recoverResponse.ok
                  ? "committed"
                  : "not_committed",
              },
              recovery_receipts: [],
            };
          }
          activeRecoveryReceiptStatus = recoverResponse.ok
            ? "committed_success"
            : "not_committed";
          return jsonResponse(recoverResponse.status, responseBody);
        }
        throw new Error(`unexpected fetch: ${url}`);
      },
    );
    return { fetchSpy, statusCalls: () => statusCalls };
  }

  it("fences only the pending task while allowing one different eligible recovery", async () => {
    const otherRow: DaemonStatus = {
      server: "vector",
      daemon: "default",
      port: 9124,
      state: "Quarantined",
      task_name: "mcp-local-hub-vector-default",
      display_name: "Vector daemon",
    };
    const pendingCorrelation: DaemonRecoverCorrelation = {
      attempt_id: "11111111-1111-4111-8111-111111111111",
      occurrence_id: "22222222-2222-4222-8222-222222222222",
      server_instance: "33333333-3333-4333-8333-333333333333",
    };
    const pendingReceipt = {
      ...pendingCorrelation,
      task_name: quarantinedRow.task_name!,
      status: "uncertain" as const,
      lock_authorization: "uncertain" as const,
      termination_commit_state: "unknown" as const,
    };
    const postedTasks: string[] = [];
    let revision = 1;

    vi.spyOn(globalThis, "fetch").mockImplementation(
      async (input: Request | string | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") {
          return statusResponse([quarantinedRow, otherRow]);
        }
        if (url === "/api/scan") return scanResponse([]);
        if (url === "/api/hub/health") {
          return jsonResponse(200, { state: "healthy", degraded: false });
        }
        if (url.startsWith("/api/daemon/recover/audit-lock-state?")) {
          return jsonResponse(200, {
            scope: "supervisor_events_log",
            server_instance: pendingCorrelation.server_instance,
            revision: ++revision,
            state: "released",
            recovery_receipt: pendingReceipt,
            recovery_receipts: [pendingReceipt],
          });
        }
        if (url === "/api/daemon/recover/audit-lock-state") {
          return jsonResponse(200, {
            scope: "supervisor_events_log",
            server_instance: pendingCorrelation.server_instance,
            revision: ++revision,
            state: "released",
            recovery_receipt: null,
            recovery_receipts: [pendingReceipt],
          });
        }
        if (url === "/api/daemon/recover") {
          const request = JSON.parse(String(init?.body)) as {
            task_name: string;
            audit_lock_attempt: DaemonRecoverCorrelation;
          };
          postedTasks.push(request.task_name);
          const committedReceipt = {
            ...request.audit_lock_attempt,
            task_name: request.task_name,
            status: "committed_success",
            lock_authorization: "none",
            termination_commit_state: "not_committed",
          };
          return jsonResponse(200, {
            task_name: request.task_name,
            state: "respawn_accepted",
            reaped: false,
            port_owner_check: "unbound",
            port_wait_outcome: "not_required",
            audit_handoff: "not_required",
            termination_committed: false,
            audit_lock: {
              scope: "supervisor_events_log",
              server_instance: pendingCorrelation.server_instance,
              revision: ++revision,
              state: "released",
              recovery_receipt: committedReceipt,
              recovery_receipts: [pendingReceipt, committedReceipt],
            },
          });
        }
        if (url === "/api/daemon/recover/audit-lock-receipt") {
          return new Response(null, { status: 204 });
        }
        throw new Error(`unexpected fetch: ${url}`);
      },
    );

    const view = render(<DashboardScreen />);
    await view.findByTestId("dashboard-recovery-receipt-ack");
    const cards = await view.findAllByTestId("dashboard-card");
    const cardFor = (name: string): HTMLElement => {
      const card = cards.find((candidate) => candidate.textContent?.includes(name));
      if (!card) throw new Error(`missing card ${name}`);
      return card;
    };
    const confirmRecovery = async (card: HTMLElement): Promise<void> => {
      const recover = [...card.querySelectorAll("button")].find(
        (button) => button.textContent === "Recover",
      );
      if (!recover) throw new Error("missing Recover button");
      fireEvent.click(recover);
      const modal = card.querySelector(
        '[data-testid="daemon-recover-modal"]',
      ) as HTMLDialogElement | null;
      if (!modal) throw new Error("missing recovery modal");
      await waitFor(() => expect(modal.open).toBe(true));
      const confirm = modal.querySelector(
        '[data-testid="daemon-recover-modal-confirm"]',
      );
      if (!confirm) throw new Error("missing recovery confirmation");
      fireEvent.click(confirm);
    };

    const pendingCard = cardFor("Memory daemon");
    await confirmRecovery(pendingCard);
    await waitFor(() => {
      expect(pendingCard.textContent).toContain("prior recovery outcome is uncertain");
    });
    expect(postedTasks).toEqual([]);

    const eligibleCard = cardFor("Vector daemon");
    await confirmRecovery(eligibleCard);
    await waitFor(() => {
      expect(eligibleCard.textContent).toContain("Recovery accepted; waiting for supervisor status");
    });
    expect(postedTasks).toEqual([otherRow.task_name]);
  });

  it("shows the quarantine reason and Recover instead of the refused Restart; Cancel sends nothing", async () => {
    const { fetchSpy } = mockRecoveryFetch();
    const view = render(<DashboardScreen />);
    const recover = await view.findByRole("button", { name: "Recover" });

    expect(view.queryByRole("button", { name: "Restart" })).toBeNull();
    expect(view.getByRole("status").textContent).toContain(
      "Automatic restart is paused because this daemon is quarantined after repeated failures.",
    );

    fireEvent.click(recover);
    await waitFor(() => {
      expect((view.getByTestId("daemon-recover-modal") as HTMLDialogElement).open).toBe(true);
    });
    expect(view.getByText("Recover Memory daemon?")).toBeTruthy();
    expect(view.getByText(/It will never stop a foreign or unverifiable process/)).toBeTruthy();
    expect(view.getByText(/Verified lost-child termination is Windows-only in v1/)).toBeTruthy();
    fireEvent.click(view.getByTestId("daemon-recover-modal-cancel"));

    const recoverCalls = fetchSpy.mock.calls.filter((call) => call[0].toString() === "/api/daemon/recover");
    expect(recoverCalls).toHaveLength(0);
  });

  it("confirms the exact task identity, keeps Quarantined pending, and refreshes status immediately", async () => {
    const { fetchSpy, statusCalls } = mockRecoveryFetch();
    const view = render(<DashboardScreen />);
    fireEvent.click(await view.findByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));

    await view.findByText("Recovery accepted; waiting for supervisor status");
    await waitFor(() => expect(statusCalls()).toBeGreaterThanOrEqual(2));
    expect(view.getByTestId("dashboard-card").className).toContain("card warning");
    expect(view.getByTestId("dashboard-card").textContent).toContain("Quarantined");
    const recoveryCall = fetchSpy.mock.calls.find(
      (call) => call[0].toString() === "/api/daemon/recover",
    );
    expect(recoveryCall).toBeTruthy();
    const request = JSON.parse(String(recoveryCall?.[1]?.body)) as {
      task_name: string;
      confirm: boolean;
      audit_lock_attempt: DaemonRecoverCorrelation;
    };
    expect(request.task_name).toBe("mcp-local-hub-memory-default");
    expect(request.confirm).toBe(true);
    expect(request.audit_lock_attempt.server_instance).toBe(
      "33333333-3333-4333-8333-333333333333",
    );
    const canonicalV4 =
      /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;
    expect(request.audit_lock_attempt.attempt_id).toMatch(canonicalV4);
    expect(request.audit_lock_attempt.occurrence_id).toMatch(canonicalV4);
  });

  it("manually consumes a released not_committed receipt correlation-only and then permits a later recovery", async () => {
    const { fetchSpy } = mockRecoveryFetch(jsonResponse(500, {
      error: "internal error",
      code: "RECOVER_RESPAWN_FAILED",
      termination_committed: false,
    }));
    const view = render(<DashboardScreen />);
    fireEvent.click(await view.findByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));

    const acknowledgement = await view.findByTestId("dashboard-recovery-receipt-ack");
    expect(acknowledgement.textContent).toContain("Recovery did not commit");
    const recoveryCalls = () => fetchSpy.mock.calls.filter(
      (call) => call[0].toString() === "/api/daemon/recover",
    );
    expect(recoveryCalls()).toHaveLength(1);
    const firstRequest = JSON.parse(String(recoveryCalls()[0]?.[1]?.body)) as {
      audit_lock_attempt: DaemonRecoverCorrelation;
    };

    // Production accepts expected_physical only for committed_success. Pin the
    // opposite arm here so a future frontend regression cannot consume this
    // durable not_committed receipt through the success-shaped request.
    const wrongResponse = await globalThis.fetch(
      "/api/daemon/recover/audit-lock-receipt",
      {
        method: "DELETE",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          ...firstRequest.audit_lock_attempt,
          acknowledge: true,
          expected_physical: {
            server_instance: firstRequest.audit_lock_attempt.server_instance,
            revision: 2,
            state: "released",
          },
        }),
      },
    );
    expect(wrongResponse.status).toBe(400);
    expect(view.getByTestId("dashboard-recovery-receipt-ack")).toBeTruthy();
    expect(recoveryCalls()).toHaveLength(1);

    fireEvent.click(view.getByRole("button", {
      name: "I checked current status — acknowledge",
    }));
    await waitFor(() => {
      expect(view.queryByTestId("dashboard-recovery-receipt-ack")).toBeNull();
    });

    const deleteCalls = fetchSpy.mock.calls.filter(
      (call) => call[0].toString() === "/api/daemon/recover/audit-lock-receipt",
    );
    expect(deleteCalls).toHaveLength(2);
    const manualRequest = JSON.parse(String(deleteCalls[1]?.[1]?.body)) as Record<string, unknown>;
    expect(manualRequest).toEqual({
      ...firstRequest.audit_lock_attempt,
      acknowledge: true,
    });
    expect(manualRequest).not.toHaveProperty("expected_physical");

    fireEvent.click(view.getByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));
    await waitFor(() => expect(recoveryCalls()).toHaveLength(2));
    const secondRequest = JSON.parse(String(recoveryCalls()[1]?.[1]?.body)) as {
      audit_lock_attempt: DaemonRecoverCorrelation;
    };
    expect(secondRequest.audit_lock_attempt).not.toEqual(firstRequest.audit_lock_attempt);
  });

  it("retains one correlation through response loss and repairs it on EventSource reconnect", async () => {
    const serverInstance = "33333333-3333-4333-8333-333333333333";
    let correlation: DaemonRecoverCorrelation | null = null;
    let postCalls = 0;
    let exactLookups = 0;
    let acknowledgeCalls = 0;
    let acknowledged = false;
    let currentServerInstance = serverInstance;
    let acknowledgedBody: Record<string, unknown> | null = null;
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(
      async (input: Request | string | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") return statusResponse([quarantinedRow]);
        if (url === "/api/scan") return scanResponse([]);
        if (url === "/api/hub/health") {
          return jsonResponse(200, { state: "healthy", degraded: false });
        }
        if (url === "/api/daemon/recover/audit-lock-state") {
          const retainedReceipt = correlation && !acknowledged
            ? {
                attempt_id: correlation.attempt_id,
                occurrence_id: correlation.occurrence_id,
                server_instance: correlation.server_instance,
                task_name: "\\mcp-local-hub-memory-default",
                status: exactLookups === 0 ? "in_flight" : "committed_success",
                lock_authorization: exactLookups === 0 ? "current_truth" : "none",
                termination_commit_state:
                  exactLookups === 0 ? "unknown" : "committed",
              }
            : null;
          return jsonResponse(200, {
            scope: "supervisor_events_log",
            server_instance: currentServerInstance,
            revision: 1,
            state: retainedReceipt?.status === "in_flight" ? "outstanding" : "released",
            recovery_receipt: null,
            recovery_receipts: retainedReceipt ? [retainedReceipt] : [],
          });
        }
        if (url.startsWith("/api/daemon/recover/audit-lock-state?")) {
          exactLookups += 1;
          if (!correlation) throw new Error("lookup before POST");
          return jsonResponse(200, {
            scope: "supervisor_events_log",
            server_instance: serverInstance,
            revision: exactLookups === 1 ? 2 : 3,
            state: exactLookups === 1 ? "outstanding" : "released",
            recovery_receipt: {
              attempt_id: correlation.attempt_id,
              occurrence_id: correlation.occurrence_id,
              server_instance: correlation.server_instance,
              task_name: "\\mcp-local-hub-memory-default",
              status:
                exactLookups === 1 ? "in_flight" : "committed_success",
              lock_authorization:
                exactLookups === 1 ? "current_truth" : "none",
              termination_commit_state:
                exactLookups === 1 ? "unknown" : "not_committed",
            },
            recovery_receipts: [],
          });
        }
        if (url === "/api/daemon/recover/audit-lock-receipt") {
          acknowledgeCalls += 1;
          acknowledged = true;
          currentServerInstance = "44444444-4444-4444-8444-444444444444";
          acknowledgedBody = JSON.parse(String(init?.body)) as Record<string, unknown>;
          return new Response(null, { status: 204 });
        }
        if (url === "/api/daemon/recover") {
          postCalls += 1;
          const body = JSON.parse(String(init?.body)) as {
            audit_lock_attempt: DaemonRecoverCorrelation;
          };
          correlation = body.audit_lock_attempt;
          throw new TypeError("response lost");
        }
        throw new Error(`unexpected fetch: ${url}`);
      },
    );

    const view = render(<DashboardScreen />);
    await waitFor(() => {
      expect(
        fetchSpy.mock.calls.some(
          (call) => call[0].toString() === "/api/daemon/recover/audit-lock-state",
        ),
      ).toBe(true);
    });
    fireEvent.click(await view.findByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));
    const unresolved = await view.findByText(/response was lost/);
    expect(unresolved.textContent).toContain("response was lost");
    expect(unresolved.textContent).toContain("Do NOT retry");
    expect(postCalls).toBe(1);
    expect(exactLookups).toBe(1);
    expect(acknowledgeCalls).toBe(0);

    act(() => {
      activeStubEventSource().triggerError();
      activeStubEventSource().triggerOpen();
    });
    await view.findByText("Recovery result restored after reconnecting.");
    await waitFor(() => expect(acknowledgeCalls).toBe(1));

    expect(postCalls).toBe(1);
    expect(exactLookups).toBeGreaterThanOrEqual(2);
    expect(correlation).not.toBeNull();
    const retainedCorrelation =
      correlation as unknown as DaemonRecoverCorrelation;
    expect(acknowledgedBody).toEqual({
      ...retainedCorrelation,
      acknowledge: true,
      expected_physical: {
        server_instance: serverInstance,
        revision: 3,
        state: "released",
      },
    });
    const exactURLs = fetchSpy.mock.calls
      .map((call) => call[0].toString())
      .filter((url) => url.startsWith("/api/daemon/recover/audit-lock-state?"));
    for (const url of exactURLs) {
      expect(url).toContain(`attempt_id=${retainedCorrelation.attempt_id}`);
      expect(url).toContain(`occurrence_id=${retainedCorrelation.occurrence_id}`);
      expect(url).toContain(`server_instance=${retainedCorrelation.server_instance}`);
    }
  });

  it("retains a release_pending receipt through status refreshes and acknowledges only after a settled reconnect", async () => {
    const serverInstance = "33333333-3333-4333-8333-333333333333";
    let correlation: DaemonRecoverCorrelation | null = null;
    let settled = false;
    let acknowledged = false;
    let acknowledgeCalls = 0;
    let postCalls = 0;
    const receipt = () => {
      if (!correlation) throw new Error("receipt before recovery POST");
      return {
        ...correlation,
        task_name: quarantinedRow.task_name!,
        status: "committed_success" as const,
        lock_authorization: "current_truth" as const,
        termination_commit_state: "committed" as const,
      };
    };
    const snapshot = (exact: boolean) => ({
      scope: "supervisor_events_log" as const,
      server_instance: serverInstance,
      revision: settled ? (exact ? 6 : 5) : (exact ? 4 : 3),
      state: settled ? ("released" as const) : ("outstanding" as const),
      recovery_receipt: exact && !acknowledged ? receipt() : null,
      recovery_receipts: correlation && !acknowledged ? [receipt()] : [],
    });

    vi.spyOn(globalThis, "fetch").mockImplementation(
      async (input: Request | string | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") return statusResponse([quarantinedRow]);
        if (url === "/api/scan") return scanResponse([]);
        if (url === "/api/hub/health") {
          return jsonResponse(200, { state: "healthy", degraded: false });
        }
        if (url === "/api/daemon/recover/audit-lock-state") {
          return jsonResponse(200, correlation ? snapshot(false) : {
            scope: "supervisor_events_log",
            server_instance: serverInstance,
            revision: 1,
            state: "released",
            recovery_receipt: null,
            recovery_receipts: [],
          });
        }
        if (url.startsWith("/api/daemon/recover/audit-lock-state?")) {
          return jsonResponse(200, snapshot(true));
        }
        if (url === "/api/daemon/recover/audit-lock-receipt") {
          acknowledgeCalls += 1;
          acknowledged = true;
          return new Response(null, { status: 204 });
        }
        if (url === "/api/daemon/recover") {
          postCalls += 1;
          const body = JSON.parse(String(init?.body)) as {
            audit_lock_attempt: DaemonRecoverCorrelation;
          };
          correlation = body.audit_lock_attempt;
          return jsonResponse(200, {
            task_name: quarantinedRow.task_name,
            state: "respawn_accepted",
            reaped: true,
            port_owner_check: "reaped",
            port_wait_outcome: "released",
            audit_handoff: "release_pending",
            termination_committed: true,
            audit_lock: {
              ...snapshot(true),
              revision: 2,
              state: "outstanding",
              recovery_receipt: receipt(),
            },
          });
        }
        throw new Error(`unexpected fetch: ${url}`);
      },
    );

    const view = render(<DashboardScreen />);
    fireEvent.click(await view.findByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));
    await view.findByTestId("dashboard-audit-lock-pending");
    await view.findByText("Recovery accepted; waiting for supervisor status");
    expect(acknowledgeCalls).toBe(0);
    expect(postCalls).toBe(1);

    // A reconnect while the writer still holds its physical lock must preserve
    // the same receipt/task fence and never submit a second destructive POST.
    act(() => {
      activeStubEventSource().triggerError();
      activeStubEventSource().triggerOpen();
    });
    await waitFor(() => expect(acknowledgeCalls).toBe(0));
    expect(postCalls).toBe(1);

    settled = true;
    act(() => {
      activeStubEventSource().triggerError();
      activeStubEventSource().triggerOpen();
    });
    await waitFor(() => expect(acknowledgeCalls).toBe(1));
    expect(postCalls).toBe(1);
  });

  it("revalidates after status await and sends zero DELETEs when a newer outstanding SSE arrives", async () => {
    const serverInstance = "33333333-3333-4333-8333-333333333333";
    let correlation: DaemonRecoverCorrelation | null = null;
    let holdNextStatus = false;
    let statusHeld = false;
    let resolveHeldStatus!: (response: Response) => void;
    let acknowledgeCalls = 0;
    let postCalls = 0;
    const receipt = () => {
      if (!correlation) throw new Error("receipt before recovery POST");
      return {
        ...correlation,
        task_name: quarantinedRow.task_name!,
        status: "committed_success" as const,
        lock_authorization: "current_truth" as const,
        termination_commit_state: "committed" as const,
      };
    };
    vi.spyOn(globalThis, "fetch").mockImplementation(
      async (input: Request | string | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") {
          if (!holdNextStatus) return statusResponse([quarantinedRow]);
          holdNextStatus = false;
          statusHeld = true;
          return await new Promise<Response>((resolve) => {
            resolveHeldStatus = resolve;
          });
        }
        if (url === "/api/scan") return scanResponse([]);
        if (url === "/api/hub/health") {
          return jsonResponse(200, { state: "healthy", degraded: false });
        }
        if (url === "/api/daemon/recover/audit-lock-state") {
          return jsonResponse(200, {
            scope: "supervisor_events_log",
            server_instance: serverInstance,
            revision: correlation ? 3 : 1,
            state: correlation ? "outstanding" : "released",
            recovery_receipt: null,
            recovery_receipts: correlation ? [receipt()] : [],
          });
        }
        if (url.startsWith("/api/daemon/recover/audit-lock-state?")) {
          return jsonResponse(200, {
            scope: "supervisor_events_log",
            server_instance: serverInstance,
            revision: 3,
            state: "outstanding",
            recovery_receipt: receipt(),
            recovery_receipts: [receipt()],
          });
        }
        if (url === "/api/daemon/recover/audit-lock-receipt") {
          acknowledgeCalls += 1;
          return new Response(null, { status: 204 });
        }
        if (url === "/api/daemon/recover") {
          postCalls += 1;
          const body = JSON.parse(String(init?.body)) as {
            audit_lock_attempt: DaemonRecoverCorrelation;
          };
          correlation = body.audit_lock_attempt;
          return jsonResponse(200, {
            task_name: quarantinedRow.task_name,
            state: "respawn_accepted",
            reaped: true,
            port_owner_check: "reaped",
            port_wait_outcome: "released",
            audit_handoff: "durable",
            termination_committed: true,
            audit_lock: {
              scope: "supervisor_events_log",
              server_instance: serverInstance,
              revision: 2,
              state: "released",
              recovery_receipt: receipt(),
              recovery_receipts: [receipt()],
            },
          });
        }
        throw new Error(`unexpected fetch: ${url}`);
      },
    );

    const view = render(<DashboardScreen />);
    await view.findByTestId("dashboard-card");
    holdNextStatus = true;
    fireEvent.click(view.getByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));
    await waitFor(() => expect(statusHeld).toBe(true));

    act(() => {
      dispatchSse("audit-lock-state", {
        scope: "supervisor_events_log",
        server_instance: serverInstance,
        revision: 3,
        state: "outstanding",
        recovery_receipt: receipt(),
        recovery_receipts: [receipt()],
      });
      resolveHeldStatus(statusResponse([quarantinedRow]));
    });

    await view.findByTestId("dashboard-audit-lock-pending");
    expect(acknowledgeCalls).toBe(0);
    expect(postCalls).toBe(1);
  });

  it("retains an unobserved backend ACK conflict and succeeds once after a later released snapshot", async () => {
    const serverInstance = "33333333-3333-4333-8333-333333333333";
    let correlation: DaemonRecoverCorrelation | null = null;
    let physicalState: "released" | "outstanding" = "released";
    let physicalRevision = 1;
    let acknowledged = false;
    let deleteCalls = 0;
    let successfulDeletes = 0;
    let postCalls = 0;
    let baselineLookups = 0;
    const deleteBodies: Array<Record<string, unknown>> = [];
    const receipt = () => {
      if (!correlation) throw new Error("receipt before recovery POST");
      return {
        ...correlation,
        task_name: quarantinedRow.task_name!,
        status: "committed_success" as const,
        lock_authorization: physicalState === "released" ? ("none" as const) : ("current_truth" as const),
        termination_commit_state: "committed" as const,
      };
    };
    const snapshot = (exact: boolean) => ({
      scope: "supervisor_events_log" as const,
      server_instance: serverInstance,
      revision: physicalRevision,
      state: physicalState,
      recovery_receipt: exact && !acknowledged ? receipt() : null,
      recovery_receipts: correlation && !acknowledged ? [receipt()] : [],
    });

    vi.spyOn(globalThis, "fetch").mockImplementation(
      async (input: Request | string | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") return statusResponse([quarantinedRow]);
        if (url === "/api/scan") return scanResponse([]);
        if (url === "/api/hub/health") {
          return jsonResponse(200, { state: "healthy", degraded: false });
        }
        if (url === "/api/daemon/recover/audit-lock-state") {
          baselineLookups += 1;
          return jsonResponse(200, correlation ? snapshot(false) : {
            scope: "supervisor_events_log",
            server_instance: serverInstance,
            revision: 1,
            state: "released",
            recovery_receipt: null,
            recovery_receipts: [],
          });
        }
        if (url.startsWith("/api/daemon/recover/audit-lock-state?")) {
          return jsonResponse(200, snapshot(true));
        }
        if (url === "/api/daemon/recover/audit-lock-receipt") {
          deleteCalls += 1;
          deleteBodies.push(JSON.parse(String(init?.body)) as Record<string, unknown>);
          if (deleteCalls === 1) {
            // Simulate a backend transition that the browser did not receive.
            physicalState = "outstanding";
            physicalRevision = 3;
            return jsonResponse(409, {
              error: "internal error",
              code: "RECOVER_ACK_PHYSICAL_STATE_CHANGED",
            });
          }
          acknowledged = true;
          successfulDeletes += 1;
          return new Response(null, { status: 204 });
        }
        if (url === "/api/daemon/recover") {
          postCalls += 1;
          const body = JSON.parse(String(init?.body)) as {
            audit_lock_attempt: DaemonRecoverCorrelation;
          };
          correlation = body.audit_lock_attempt;
          physicalState = "released";
          physicalRevision = 2;
          return jsonResponse(200, {
            task_name: quarantinedRow.task_name,
            state: "respawn_accepted",
            reaped: true,
            port_owner_check: "reaped",
            port_wait_outcome: "released",
            audit_handoff: "durable",
            termination_committed: true,
            audit_lock: snapshot(true),
          });
        }
        throw new Error(`unexpected fetch: ${url}`);
      },
    );

    const view = render(<DashboardScreen />);
    fireEvent.click(await view.findByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));
    await view.findByText(/backend physical lock state changed before acknowledgement/);
    await waitFor(() => expect(baselineLookups).toBeGreaterThanOrEqual(2));
    expect(deleteCalls).toBe(1);
    expect(successfulDeletes).toBe(0);
    expect(postCalls).toBe(1);

    act(() => {
      activeStubEventSource().triggerError();
      activeStubEventSource().triggerOpen();
    });
    await waitFor(() => expect(deleteCalls).toBe(1));

    physicalState = "released";
    physicalRevision = 4;
    act(() => {
      activeStubEventSource().triggerError();
      activeStubEventSource().triggerOpen();
    });
    await waitFor(() => expect(successfulDeletes).toBe(1));
    expect(deleteCalls).toBe(2);
    expect(postCalls).toBe(1);
    expect(deleteBodies[0]?.expected_physical).toEqual({
      server_instance: serverInstance,
      revision: 2,
      state: "released",
    });
    expect(deleteBodies[1]?.expected_physical).toEqual({
      server_instance: serverInstance,
      revision: 4,
      state: "released",
    });
  });

  it("surfaces a conflicting binding without relabeling or retrying", async () => {
    const { fetchSpy } = mockRecoveryFetch(jsonResponse(409, {
      error: "internal error",
      code: "RECOVER_ATTEMPT_CONFLICT",
    }));
    const view = render(<DashboardScreen />);
    fireEvent.click(await view.findByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));

    const alert = await view.findByText(/already bound to a different action/);
    expect(alert.textContent).toContain("already bound to a different action");
    expect(alert.textContent).toContain("Nothing was relabeled or retried");
    expect(
      fetchSpy.mock.calls.filter(
        (call) => call[0].toString() === "/api/daemon/recover",
      ),
    ).toHaveLength(1);
    expect(
      fetchSpy.mock.calls.filter(
        (call) =>
          call[0].toString() ===
          "/api/daemon/recover/audit-lock-receipt",
      ),
    ).toHaveLength(0);
  });

  it.each([
    [409, "RECOVER_REFUSED_PORT_OWNER", "Recovery was refused: the port owner could not be verified as this daemon's child. No process was stopped."],
    [500, "RECOVER_RESPAWN_FAILED", "The supervisor did not accept recovery. View logs and retry after resolving the failure."],
    [503, "RECOVER_SUPERVISOR_UNAVAILABLE", "The supervisor is unavailable. Restart the hub, then retry recovery."],
    [408, "RECOVER_REQUEST_CANCELED", "Recovery was canceled before any process was stopped. Retry if recovery is still needed."],
    [504, "RECOVER_BOUNDARY_PROBE_TIMEOUT", "Recovery verified the process identity but timed out while rechecking the port owner. No process was stopped."],
    [503, "RECOVER_RESPAWN_BUDGET_INSUFFICIENT", "Recovery could not reserve enough time for a safe restart. No process was stopped; retry when the local system is less busy."],
    [500, "RECOVER_UNCLASSIFIED_FAILURE", "Recovery failed for an unclassified reason. No specific cause can be asserted; check the supervisor logs before retrying."],
  ])("maps HTTP %i code %s to persistent safe inline copy without claiming an undisclosed termination", async (status, code, message) => {
    const raw = "C:\\attacker\\owned.exe --secret-token";
    mockRecoveryFetch(jsonResponse(status, { error: raw, code }));
    const view = render(<DashboardScreen />);
    fireEvent.click(await view.findByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));

    const alert = await view.findByText(message, { exact: true });
    expect(alert.textContent).toBe(message);
    expect(alert.textContent).not.toContain("A process was already stopped during this recovery attempt.");
    expect(view.container.textContent).not.toContain(raw);
    expect(view.getByRole("button", { name: "Recover" })).toBeTruthy();
  });

  it.each([
    [500, "RECOVER_RESPAWN_FAILED", "The supervisor did not accept recovery. View logs and retry after resolving the failure."],
    [503, "RECOVER_SUPERVISOR_UNAVAILABLE", "The supervisor is unavailable. Restart the hub, then retry recovery."],
  ])("discloses a committed termination for HTTP %i code %s", async (status, code, message) => {
    const raw = "C:\\attacker\\owned.exe --secret-token";
    mockRecoveryFetch(jsonResponse(status, {
      error: raw,
      code,
      termination_committed: true,
    }));
    const view = render(<DashboardScreen />);
    fireEvent.click(await view.findByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));

    const expectedMessage = `${message} A process was already stopped during this recovery attempt.`;
    const alert = await view.findByText(expectedMessage, { exact: true });
    expect(alert.textContent).toBe(expectedMessage);
    expect(view.container.textContent).not.toContain(raw);
  });
  // F2 regression guard. postDaemonRecover's response used to be DISCARDED by
  // the Dashboard's onRecover handler, so the audit_handoff warning — the ONLY
  // signal that this long-lived GUI process may still hold the
  // supervisor-events.log flock — was invisible in the exact surface where the
  // strand actually hurts. Only the one-shot CLI reported it.
  //
  // MUTATION: restore `await postDaemonRecover(d.task_name!);` (drop the
  // `result.audit_handoff` branch) in DashboardScreen's onRecover. This test
  // fails with "Unable to find an element by: [data-testid=\"dashboard-audit-lock-stranded\"]".
  it("surfaces a release_unconfirmed audit handoff as a persistent screen-level warning", async () => {
    mockRecoveryFetch(jsonResponse(200, {
      task_name: quarantinedRow.task_name,
      state: "respawn_accepted",
      reaped: true,
      port_owner_check: "reaped",
      port_wait_outcome: "released",
      audit_handoff: "release_unconfirmed",
    }));
    const view = render(<DashboardScreen />);
    fireEvent.click(await view.findByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));

    const banner = await view.findByTestId("dashboard-audit-lock-stranded");
    expect(banner.textContent).toContain("could not confirm it released");
    expect(banner.textContent).toContain("Do NOT re-run recovery");
    expect(banner.textContent).toContain("Restart mcphub to release the lock");

    // Screen-level, NOT inside the daemon tile: the condition is process-scoped
    // and is not attributable to one daemon.
    expect(view.getByTestId("dashboard-card").contains(banner)).toBe(false);

    // STICKY. A daemon-state delta clears the Card's own transient recovery
    // feedback; the lock warning must survive it, because the strand outlives
    // the recovery and its only remedy is restarting this process.
    await view.findByText("Recovery accepted; waiting for supervisor status");
    act(() => {
      dispatchSse("daemon-state", {
        server: "memory",
        daemon: "default",
        port: 9123,
        pid: 12345,
        state: "Running",
      });
    });
    await waitFor(() => {
      expect(view.queryByText("Recovery accepted; waiting for supervisor status")).toBeNull();
    });
    expect(view.getByTestId("dashboard-audit-lock-stranded")).toBeTruthy();
  });

  // F-1 regression guard, and the one the shipped shape FAILED.
  //
  // The banner is a permanent, undismissable "restart the app" alarm. Before the
  // wire enum was widened, a TRANSIENT condition reached it: a concurrent
  // healthy bounded emit anywhere in the GUI process made a recovery report
  // "release_unconfirmed", and nothing ever cleared it. On this product that
  // advice costs the operator their tray and their whole fleet.
  //
  // A later CONFIRMED release is proof the process is clean, so it must clear.
  //
  // NOTE ON SCOPE: the clearing pair is release_pending -> durable, NOT
  // release_unconfirmed -> durable. release_unconfirmed now means a release that
  // ATTEMPTED AND FAILED, which is permanent for the process's lifetime, so it
  // deliberately does NOT clear — that latch is pinned by the nextAuditLockWarning
  // transition table at the bottom of this file.
  //
  // MUTATION: replace the reducer call in DashboardScreen's onRecover with the
  // old assignment, `if (result.audit_handoff === "release_unconfirmed")
  // setAuditLockWarning("stranded");`. Verified this session: the test fails at
  // the FIRST await, because that shape drops release_pending on the floor
  // entirely and no banner is ever rendered:
  //
  //	Unable to find an element by: [data-testid="dashboard-audit-lock-pending"]
  //	  Dashboard.test.tsx:2132  await view.findByTestId("dashboard-audit-lock-pending")
  it("clears the pending warning only when an authoritative settlement update confirms release", async () => {
    mockRecoveryFetch(jsonResponse(200, {
      task_name: quarantinedRow.task_name,
      state: "respawn_accepted",
      reaped: true,
      port_owner_check: "reaped",
      port_wait_outcome: "released",
      audit_handoff: "release_pending",
    }));
    const view = render(<DashboardScreen />);
    fireEvent.click(await view.findByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));
    await view.findByTestId("dashboard-audit-lock-pending");

    // A physical-settlement event, not another destructive recovery, proves
    // that the process-wide writer released its lock.
    act(() => {
      dispatchSse("audit-lock-state", {
        scope: "supervisor_events_log",
        server_instance: "33333333-3333-4333-8333-333333333333",
        revision: 3,
        state: "released",
        recovery_receipt: null,
        recovery_receipts: [],
      });
    });

    await waitFor(() => {
      expect(view.queryByTestId("dashboard-audit-lock-pending")).toBeNull();
    });
    expect(view.queryByTestId("dashboard-audit-lock-stranded")).toBeNull();
  });

  // The transient variant must NOT wear the permanent remedy. "Restart mcphub"
  // for an in-flight write that clears in milliseconds is the specific piece of
  // advice this split exists to stop emitting.
  it("tells a pending release to wait, never to restart", async () => {
    mockRecoveryFetch(jsonResponse(200, {
      task_name: quarantinedRow.task_name,
      state: "respawn_accepted",
      reaped: true,
      port_owner_check: "reaped",
      port_wait_outcome: "released",
      audit_handoff: "release_pending",
    }));
    const view = render(<DashboardScreen />);
    fireEvent.click(await view.findByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));

    const banner = await view.findByTestId("dashboard-audit-lock-pending");
    expect(banner.textContent).toContain("clears on its own");
    expect(banner.textContent).toContain("no restart needed");
    expect(banner.textContent).toContain("Do NOT re-run recovery");
    expect(banner.textContent).not.toContain("Restart mcphub");
    expect(view.queryByTestId("dashboard-audit-lock-stranded")).toBeNull();
  });

  it("orders settlement SSE by revision and clears a pending warning without another recovery", async () => {
    mockRecoveryFetch(jsonResponse(200, {
      task_name: quarantinedRow.task_name,
      state: "respawn_accepted",
      reaped: true,
      port_owner_check: "reaped",
      port_wait_outcome: "released",
      audit_handoff: "release_pending",
    }));
    const view = render(<DashboardScreen />);
    fireEvent.click(await view.findByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));
    await view.findByTestId("dashboard-audit-lock-pending");

    dispatchSse("audit-lock-state", {
      scope: "supervisor_events_log",
      server_instance: "33333333-3333-4333-8333-333333333333",
      revision: 1,
      state: "released",
      recovery_receipt: null,
      recovery_receipts: [],
    });
    expect(view.getByTestId("dashboard-audit-lock-pending")).toBeTruthy();

    dispatchSse("audit-lock-state", {
      scope: "supervisor_events_log",
      server_instance: "33333333-3333-4333-8333-333333333333",
      revision: 3,
      state: "released",
      recovery_receipt: null,
      recovery_receipts: [],
    });
    await waitFor(() => {
      expect(view.queryByTestId("dashboard-audit-lock-pending")).toBeNull();
    });
  });

  // F2 negative: a "durable" handoff must not raise the banner, or the warning
  // becomes noise on every successful recovery.
  it("shows no lock warning when the audit handoff is durable", async () => {
    mockRecoveryFetch(jsonResponse(200, {
      task_name: quarantinedRow.task_name,
      state: "respawn_accepted",
      reaped: true,
      port_owner_check: "reaped",
      port_wait_outcome: "released",
      audit_handoff: "durable",
    }));
    const view = render(<DashboardScreen />);
    fireEvent.click(await view.findByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));

    await view.findByText("Recovery accepted; waiting for supervisor status");
    expect(view.queryByTestId("dashboard-audit-lock-stranded")).toBeNull();
  });

  // F3 regression guard. RECOVER_AUDIT_DURABILITY_FAILED had no switch arm, so
  // it fell through to the generic default and told the operator to "try
  // again" — the one instruction this code exists to prevent, because the
  // destructive step has already run.
  //
  // MUTATION: delete the RECOVER_AUDIT_DURABILITY_FAILED arm from
  // daemonRecoverCodeMessage. tsc fails the exhaustiveness guard first; forcing
  // past it, this test fails with the generic "Recovery failed. Check the
  // supervisor logs and try again." copy.
  it("never offers a retry for RECOVER_AUDIT_DURABILITY_FAILED", async () => {
    mockRecoveryFetch(jsonResponse(500, {
      error: "internal error",
      code: "RECOVER_AUDIT_DURABILITY_FAILED",
      termination_committed: true,
    }));
    const view = render(<DashboardScreen />);
    fireEvent.click(await view.findByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));

    const alert = await view.findByText(/Recovery already stopped the process and requested a respawn/);
    expect(alert.textContent).toContain("Do NOT retry");
    expect(alert.textContent).toContain("already stopped the process and requested a respawn");
    expect(alert.textContent).toContain("A process was already stopped during this recovery attempt.");
    // The generic fall-through copy is exactly what the missing arm produced.
    expect(alert.textContent).not.toContain("Recovery failed. Check the supervisor logs and try again.");
  });

  it.each([
    ["pre-action", {
      error: "internal error",
      code: "RECOVERY_OCCURRENCE_STORE_LOCK_STRANDED",
      occurrence_store_health: "stranded",
      occurrence_store_health_revision: 1,
      restart_required: true,
    }],
    ["terminal", {
      error: "internal error",
      code: "RECOVERY_OCCURRENCE_STORE_LOCK_STRANDED",
      occurrence_store_health: "stranded",
      occurrence_store_health_revision: 2,
      restart_required: true,
      audit_lock: {
        scope: "supervisor_events_log",
        server_instance: "33333333-3333-4333-8333-333333333333",
        revision: 2,
        state: "stranded",
        occurrence_store_health: "stranded",
        occurrence_store_health_revision: 2,
        restart_required: true,
        recovery_receipt: {
          attempt_id: "11111111-1111-4111-8111-111111111111",
          occurrence_id: "22222222-2222-4222-8222-222222222222",
          server_instance: "33333333-3333-4333-8333-333333333333",
          task_name: "\\mcp-local-hub-memory-default",
          status: "uncertain",
          lock_authorization: "uncertain",
          termination_commit_state: "unknown",
        },
        recovery_receipts: [{
          attempt_id: "11111111-1111-4111-8111-111111111111",
          occurrence_id: "22222222-2222-4222-8222-222222222222",
          server_instance: "33333333-3333-4333-8333-333333333333",
          task_name: "\\mcp-local-hub-memory-default",
          status: "uncertain",
          lock_authorization: "uncertain",
          termination_commit_state: "unknown",
        }],
      },
    }],
  ])("requires conservative guidance for a %s stranded recovery occurrence-store lock", async (_shape, response) => {
    mockRecoveryFetch(jsonResponse(503, response));
    const view = render(<DashboardScreen />);
    fireEvent.click(await view.findByRole("button", { name: "Recover" }));
    fireEvent.click(view.getByTestId("daemon-recover-modal-confirm"));

    const alert = await view.findByText(/occurrence store lock is stranded/);
    expect(alert.textContent).toContain("Restart mcphub");
    expect(alert.textContent).toContain("reconcile the retained recovery outcome");
    expect(alert.textContent).toContain("inspect the daemon and supervisor state");
    expect(alert.textContent).toContain("Do NOT retry");
    expect(alert.textContent).not.toContain("try recovery again");
    expect(alert.textContent).not.toContain("try again");
    expect(alert.textContent).not.toContain("before retrying");
    expect(alert.textContent).not.toContain("Recovery failed. Check the supervisor logs and try again.");
  });

  it("reconciles a dropped audit-lock event while EventSource remains open", async () => {
    let auditGets = 0;
    let advanced = false;
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(
      async (input: Request | string | URL) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") return statusResponse([quarantinedRow]);
        if (url === "/api/scan") return scanResponse([]);
        if (url === "/api/hub/health") {
          return jsonResponse(200, { state: "healthy", degraded: false });
        }
        if (url === "/api/daemon/recover/audit-lock-state") {
          auditGets += 1;
          return jsonResponse(200, {
            scope: "supervisor_events_log",
            server_instance: "33333333-3333-4333-8333-333333333333",
            revision: advanced ? 2 : 1,
            state: advanced ? "outstanding" : "released",
            recovery_receipt: advanced
              ? {
                  attempt_id: "11111111-1111-4111-8111-111111111111",
                  occurrence_id: "22222222-2222-4222-8222-222222222222",
                  server_instance: "33333333-3333-4333-8333-333333333333",
                  task_name: "\\mcp-local-hub-memory-default",
                  status: "committed_success",
                  lock_authorization: "current_truth",
                  termination_commit_state: "not_committed",
                }
              : null,
            recovery_receipts: [],
          });
        }
        throw new Error(`unexpected fetch: ${url}`);
      },
    );
    vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");

    const view = render(<DashboardScreen />);
    await view.findByTestId("dashboard-card");
    const stream = activeStubEventSource();
    act(() => stream.triggerOpen());
    await waitFor(() => expect(auditGets).toBeGreaterThanOrEqual(2));

    advanced = true;
    // No audit-lock SSE is dispatched. The stream remains open while the
    // authoritative visibility GET observes the newer revision.
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await view.findByTestId("dashboard-audit-lock-pending");

    expect(activeStubEventSource()).toBe(stream);
    expect(
      fetchSpy.mock.calls.filter(
        (call) => call[0].toString() === "/api/daemon/recover",
      ),
    ).toHaveLength(0);
  });

  it("rejects a delayed GET from a prior server instance after a newer SSE", async () => {
    let resolveAudit!: (response: Response) => void;
    let auditIssued = false;
    vi.spyOn(globalThis, "fetch").mockImplementation(
      async (input: Request | string | URL) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") return statusResponse([quarantinedRow]);
        if (url === "/api/scan") return scanResponse([]);
        if (url === "/api/hub/health") {
          return jsonResponse(200, { state: "healthy", degraded: false });
        }
        if (url === "/api/daemon/recover/audit-lock-state") {
          return await new Promise<Response>((resolve) => {
            resolveAudit = resolve;
            auditIssued = true;
          });
        }
        throw new Error(`unexpected fetch: ${url}`);
      },
    );

    const view = render(<DashboardScreen />);
    await view.findByTestId("dashboard-card");
    await waitFor(() => expect(auditIssued).toBe(true));
    act(() => {
      dispatchSse("audit-lock-state", {
        scope: "supervisor_events_log",
        server_instance: "44444444-4444-4444-8444-444444444444",
        revision: 5,
        state: "stranded",
        recovery_receipt: null,
        recovery_receipts: [],
      });
    });
    await view.findByTestId("dashboard-audit-lock-stranded");

    act(() => {
      resolveAudit(jsonResponse(200, {
        scope: "supervisor_events_log",
        server_instance: "33333333-3333-4333-8333-333333333333",
        revision: 99,
        state: "released",
        recovery_receipt: null,
        recovery_receipts: [],
      }));
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(view.getByTestId("dashboard-audit-lock-stranded")).toBeTruthy();
  });

  it("lets the latest issued audit-lock GET win reordered responses", async () => {
    const resolvers: Array<(response: Response) => void> = [];
    vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
    vi.spyOn(globalThis, "fetch").mockImplementation(
      async (input: Request | string | URL) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") return statusResponse([quarantinedRow]);
        if (url === "/api/scan") return scanResponse([]);
        if (url === "/api/hub/health") {
          return jsonResponse(200, { state: "healthy", degraded: false });
        }
        if (url === "/api/daemon/recover/audit-lock-state") {
          return await new Promise<Response>((resolve) => resolvers.push(resolve));
        }
        throw new Error(`unexpected fetch: ${url}`);
      },
    );

    const view = render(<DashboardScreen />);
    await view.findByTestId("dashboard-card");
    await waitFor(() => expect(resolvers).toHaveLength(1));
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await waitFor(() => expect(resolvers).toHaveLength(2));

    act(() => {
      resolvers[1]!(jsonResponse(200, {
        scope: "supervisor_events_log",
        server_instance: "44444444-4444-4444-8444-444444444444",
        revision: 2,
        state: "outstanding",
        recovery_receipt: {
          attempt_id: "11111111-1111-4111-8111-111111111111",
          occurrence_id: "22222222-2222-4222-8222-222222222222",
          server_instance: "44444444-4444-4444-8444-444444444444",
          task_name: "\\mcp-local-hub-memory-default",
          status: "committed_success",
          lock_authorization: "current_truth",
          termination_commit_state: "not_committed",
        },
        recovery_receipts: [],
      }));
    });
    await view.findByTestId("dashboard-audit-lock-pending");

    act(() => {
      resolvers[0]!(jsonResponse(200, {
        scope: "supervisor_events_log",
        server_instance: "33333333-3333-4333-8333-333333333333",
        revision: 99,
        state: "released",
        recovery_receipt: null,
        recovery_receipts: [],
      }));
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(view.getByTestId("dashboard-audit-lock-pending")).toBeTruthy();
  });

  it("aborts a hung audit-lock GET after eight seconds and keeps the last good view", async () => {
    let hang = false;
    const hungSignal: { current: AbortSignal | null } = { current: null };
    vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
    vi.spyOn(globalThis, "fetch").mockImplementation(
      async (input: Request | string | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") return statusResponse([quarantinedRow]);
        if (url === "/api/scan") return scanResponse([]);
        if (url === "/api/hub/health") {
          return jsonResponse(200, { state: "healthy", degraded: false });
        }
        if (url === "/api/daemon/recover/audit-lock-state") {
          if (hang) {
            hungSignal.current = init?.signal ?? null;
            return await new Promise<Response>((_resolve, reject) => {
              hungSignal.current?.addEventListener("abort", () => {
                reject(new DOMException("aborted", "AbortError"));
              }, { once: true });
            });
          }
          return jsonResponse(200, {
            scope: "supervisor_events_log",
            server_instance: "33333333-3333-4333-8333-333333333333",
            revision: 1,
            state: "outstanding",
            recovery_receipt: {
              attempt_id: "11111111-1111-4111-8111-111111111111",
              occurrence_id: "22222222-2222-4222-8222-222222222222",
              server_instance: "33333333-3333-4333-8333-333333333333",
              task_name: "\\mcp-local-hub-memory-default",
              status: "committed_success",
              lock_authorization: "current_truth",
              termination_commit_state: "not_committed",
            },
            recovery_receipts: [],
          });
        }
        throw new Error(`unexpected fetch: ${url}`);
      },
    );

    const view = render(<DashboardScreen />);
    await view.findByTestId("dashboard-audit-lock-pending");
    vi.useFakeTimers();
    hang = true;
    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await act(async () => {
      await Promise.resolve();
    });
    expect(hungSignal.current).not.toBeNull();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(8_000);
    });
    expect(hungSignal.current?.aborted).toBe(true);
    expect(view.getByTestId("dashboard-audit-lock-pending")).toBeTruthy();
    vi.useRealTimers();
  });

  it("requests audit-lock reconciliation on mount, SSE open, visibility, and the 60-second tick", async () => {
    vi.useFakeTimers();
    let auditGets = 0;
    vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
    vi.spyOn(globalThis, "fetch").mockImplementation(
      async (input: Request | string | URL) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") return statusResponse([quarantinedRow]);
        if (url === "/api/scan") return scanResponse([]);
        if (url === "/api/hub/health") {
          return jsonResponse(200, { state: "healthy", degraded: false });
        }
        if (url === "/api/daemon/recover/audit-lock-state") {
          auditGets += 1;
          return jsonResponse(200, {
            scope: "supervisor_events_log",
            server_instance: "33333333-3333-4333-8333-333333333333",
            revision: auditGets,
            state: "released",
            recovery_receipt: null,
            recovery_receipts: [],
          });
        }
        throw new Error(`unexpected fetch: ${url}`);
      },
    );

    render(<DashboardScreen />);
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(auditGets).toBe(1);

    act(() => activeStubEventSource().triggerOpen());
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(auditGets).toBe(2);

    act(() => {
      document.dispatchEvent(new Event("visibilitychange"));
    });
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(auditGets).toBe(3);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_000);
    });
    expect(auditGets).toBeGreaterThanOrEqual(4);
    vi.useRealTimers();
  });

  it("hydrates an uncertain receipt without a second POST and requires explicit acknowledgement", async () => {
    const correlation: DaemonRecoverCorrelation = {
      attempt_id: "11111111-1111-4111-8111-111111111111",
      occurrence_id: "22222222-2222-4222-8222-222222222222",
      server_instance: "33333333-3333-4333-8333-333333333333",
    };
    let acknowledged = false;
    let postCalls = 0;
    let statusCalls = 0;
    const fetchSpy = vi.spyOn(globalThis, "fetch").mockImplementation(
      async (input: Request | string | URL) => {
        const url = typeof input === "string" ? input : input.toString();
        if (url === "/api/status") {
          statusCalls += 1;
          return statusResponse([quarantinedRow]);
        }
        if (url === "/api/scan") return scanResponse([]);
        if (url === "/api/hub/health") {
          return jsonResponse(200, { state: "healthy", degraded: false });
        }
        if (url === "/api/daemon/recover/audit-lock-state") {
          const receipt = {
            ...correlation,
            task_name: "\\mcp-local-hub-memory-default",
            status: "uncertain",
            lock_authorization: "uncertain",
            termination_commit_state: "unknown",
          };
          return jsonResponse(200, {
            scope: "supervisor_events_log",
            server_instance: acknowledged
              ? "44444444-4444-4444-8444-444444444444"
              : correlation.server_instance,
            revision: acknowledged ? 0 : 1,
            state: "released",
            recovery_receipt: null,
            recovery_receipts: acknowledged ? [] : [receipt],
          });
        }
        if (url === "/api/daemon/recover/audit-lock-receipt") {
          acknowledged = true;
          return new Response(null, { status: 204 });
        }
        if (url === "/api/daemon/recover") {
          postCalls += 1;
          throw new Error("durable hydration must not POST");
        }
        throw new Error(`unexpected fetch: ${url}`);
      },
    );

    const view = render(<DashboardScreen />);
    const acknowledgement = await view.findByTestId("dashboard-recovery-receipt-ack");
    expect(acknowledgement.textContent).toContain("Do NOT repeat recovery");
    expect(postCalls).toBe(0);

    fireEvent.click(view.getByRole("button", {
      name: "I checked current status — acknowledge",
    }));
    await waitFor(() => {
      expect(view.queryByTestId("dashboard-recovery-receipt-ack")).toBeNull();
    });
    expect(statusCalls).toBeGreaterThanOrEqual(2);
    expect(postCalls).toBe(0);
    expect(
      fetchSpy.mock.calls.filter(
        (call) =>
          call[0].toString() === "/api/daemon/recover/audit-lock-receipt",
      ),
    ).toHaveLength(1);
  });
});

describe("nextAuditLockView", () => {
  const serverInstance = "33333333-3333-4333-8333-333333333333";
  const snapshot = (
    revision: number,
    state: AuditLockSnapshot["state"],
    authorized = false,
    instance = serverInstance,
  ): AuditLockSnapshot => ({
    scope: "supervisor_events_log",
    server_instance: instance,
    revision,
    state,
    recovery_receipt: authorized
      ? {
          attempt_id: "11111111-1111-4111-8111-111111111111",
          occurrence_id: "22222222-2222-4222-8222-222222222222",
          server_instance: instance,
          task_name: "\\demo/default",
          status: "committed_success",
          lock_authorization: "current_truth",
          termination_commit_state: "committed",
        }
      : null,
    recovery_receipts: [],
  });

  it("ignores older revisions and clears pending on a newer release", () => {
    const pending = nextAuditLockView(null, snapshot(8, "outstanding", true));
    expect(pending.warning).toBe("pending");
    expect(nextAuditLockView(pending, snapshot(7, "released"))).toBe(pending);
    expect(nextAuditLockView(pending, snapshot(9, "released")).warning).toBeNull();
  });

  it("does not alarm for an unrelated outstanding baseline", () => {
    expect(nextAuditLockView(null, snapshot(1, "outstanding")).warning).toBeNull();
  });

  it("latches stranded only within the same server instance", () => {
    const stranded = nextAuditLockView(null, snapshot(4, "stranded"));
    expect(nextAuditLockView(stranded, snapshot(5, "released")).warning).toBe(
      "stranded",
    );
    const restarted = nextAuditLockView(
      stranded,
      snapshot(
        1,
        "released",
        false,
        "44444444-4444-4444-8444-444444444444",
      ),
    );
    expect(restarted.warning).toBeNull();
    expect(restarted.revision).toBe(1);
  });
});
