import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/preact";
import { afterEach, describe, expect, it, vi } from "vitest";
import { CREATE_HASH, INITIAL_ATTEMPT, RECEIPT_TOKEN } from "../../testdata/install-attempts";
import { InstallAttemptRecovery, useInstallAttempt } from "./InstallAttemptRecovery";

const generation = "a".repeat(32);
const ackPath = "/api/install/attempt/ack";

function Demo({ name, onInstalled }: { name: string; onInstalled: (warning: string) => void }) {
  const attempt = useInstallAttempt(name);
  const state = attempt.inspection.state;
  return (
    <>
      <button type="button" disabled={attempt.blocked || state?.status !== "free"} onClick={() => {
        if (state?.status === "free") void attempt.submit(state.generation, CREATE_HASH, onInstalled);
      }}>Start install</button>
      <InstallAttemptRecovery attempt={attempt} name={name} showFree />
    </>
  );
}

function receipt(key: string) {
  return { generation, key, manifest_hash: CREATE_HASH, status: "awaiting_ack", result: "verified", token: RECEIPT_TOKEN };
}

function installed(receiptHeader: unknown, warning?: string) {
  return new Response(warning ? JSON.stringify({ warning }) : null, {
    status: warning ? 200 : 204,
    headers: { "X-MCPHub-Install-Receipt": JSON.stringify(receiptHeader) },
  });
}

async function start() {
  const button = screen.getByRole("button", { name: "Start install" }) as HTMLButtonElement;
  await waitFor(() => expect(button.disabled).toBe(false));
  fireEvent.click(button);
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("install attempt recovery", () => {
  it.each([undefined, "The shipped manifest was used."])("acknowledges only the validated receipt (%s)", async (warning) => {
    let accepted: ReturnType<typeof receipt> | undefined;
    const writes: string[] = [];
    const fetchMock: typeof fetch = async (input, init) => {
      if (String(input).includes("?name=demo")) return Response.json(INITIAL_ATTEMPT);
      writes.push(String(input));
      if (String(input) === "/api/install") {
        const body = JSON.parse(String(init?.body));
        expect(body).toEqual({ name: "demo", expected_hash: CREATE_HASH, attempt: { generation: "0", key: expect.stringMatching(/^[a-f0-9]{32}$/) } });
        accepted = receipt(body.attempt.key);
        return installed(accepted, warning);
      }
      const { token, ...binding } = accepted!;
      expect(String(input)).toBe(ackPath);
      expect(JSON.parse(String(init?.body))).toEqual({ name: "demo", token, ...binding });
      return Response.json({ ...binding, status: "free", reviewable: false });
    };
    vi.stubGlobal("fetch", fetchMock);
    const onInstalled = vi.fn();
    render(<Demo name="demo" onInstalled={onInstalled} />);
    await start();
    await waitFor(() => expect(onInstalled).toHaveBeenCalledWith(warning ?? ""));
    expect(writes).toEqual(["/api/install", ackPath]);
  });

  it.each(["reply lost", "wrong receipt binding", "acknowledgment lost"])("requires explicit review after %s", async (failure) => {
    let state: Record<string, unknown> = INITIAL_ATTEMPT;
    let postCount = 0;
    let ackCount = 0;
    const fetchMock: typeof fetch = async (input, init) => {
      if (String(input).includes("?name=demo")) return Response.json(state);
      const payload = JSON.parse(String(init?.body));
      if (String(input) === "/api/install") {
        postCount++;
        const { token, ...binding } = receipt(payload.attempt.key);
        state = { ...binding, reviewable: true };
        if (failure === "reply lost") throw new TypeError("connection reset");
        if (failure === "wrong receipt binding") return installed({ ...binding, key: "e".repeat(32), token });
        return installed({ ...binding, token });
      }
      expect(String(input)).toBe(ackPath);
      ackCount++;
      if (failure === "acknowledgment lost" && ackCount === 1) throw new TypeError("connection reset");
      const { generation, key, manifest_hash, status, result } = state;
      expect(payload).toEqual({ name: "demo", generation, key, manifest_hash, status, result, review: true });
      state = { ...state, status: "free", reviewable: false };
      return Response.json(state);
    };
    vi.stubGlobal("fetch", fetchMock);
    const onInstalled = vi.fn();
    render(<Demo name="demo" onInstalled={onInstalled} />);
    await start();
    const review = await screen.findByRole("button", { name: "Acknowledge reviewed result" });
    expect((screen.getByRole("button", { name: "Start install" }) as HTMLButtonElement).disabled).toBe(true);
    const priorAckCount = failure === "acknowledgment lost" ? 1 : 0;
    expect(ackCount).toBe(priorAckCount);
    expect(onInstalled).toHaveBeenCalledTimes(priorAckCount);
    fireEvent.click(review);
    await screen.findByText("Installation result acknowledged.");
    expect(postCount).toBe(1);
    expect(ackCount).toBe(priorAckCount + 1);
  });

  it("leaves a receipt for explicit review when its receiving view changes", async () => {
    let finish: ((response: Response) => void) | undefined;
    let accepted: ReturnType<typeof receipt> | undefined;
    const writes: string[] = [];
    const fetchMock: typeof fetch = async (input, init) => {
      const url = String(input);
      if (url.includes("?name=second")) {
        return Response.json({ generation, key: "b".repeat(32), manifest_hash: CREATE_HASH, result: "unknown", status: "unknown", reviewable: false });
      }
      if (url.includes("?name=first")) return Response.json(INITIAL_ATTEMPT);
      writes.push(url);
      if (url === "/api/install") {
        const body = JSON.parse(String(init?.body));
        accepted = receipt(body.attempt.key);
        return new Promise<Response>((resolve) => { finish = resolve; });
      }
      throw new Error("Unexpected write in fixture");
    };
    vi.stubGlobal("fetch", fetchMock);
    const onInstalled = vi.fn();
    const { rerender } = render(<Demo name="first" onInstalled={onInstalled} />);
    await start();
    await waitFor(() => expect(finish).toBeDefined());
    rerender(<Demo name="second" onInstalled={onInstalled} />);
    await screen.findByText("The installation outcome is unknown.");
    await act(async () => { finish!(installed(accepted)); });
    expect(onInstalled).not.toHaveBeenCalled();
    expect(writes).toEqual(["/api/install"]);
    expect(screen.queryByRole("button", { name: "Acknowledge reviewed result" })).toBeNull();
  });
});
