import { useCallback, useLayoutEffect, useMemo, useRef, useState } from "preact/hooks";
import {
  acknowledgeInstallAttempt,
  dispatchInstallAttempt,
  newInstallAttemptKey,
  readInstallAttempt,
  type InstallAttemptState,
  type ProtectedInstallAttempt,
} from "../lib/install-attempt";

const unavailable = "Installation status is unavailable. Check again before installing.";
const uncertain = "The previous installation response could not be confirmed. Check its status before installing again.";
const acknowledgmentUnconfirmed = "Acknowledgment could not be confirmed. Check installation status again.";

interface Inspection {
  checking?: boolean;
  state?: InstallAttemptState;
  notice?: string;
  requiresCheck?: boolean;
}

type InstallOutcome =
  | { kind: "handled" }
  | { kind: "acknowledged" }
  | { kind: "refused"; code: string; message: string };

export function useInstallAttempt(name: string, autoCheck = true) {
  const view = useMemo(() => ({ name }), [name]);
  const active = useRef<typeof view | null>(null);
  const sequence = useRef(0);
  const readView = useRef<typeof view | null>(null);
  const working = useRef<typeof view | null>(null);
  const [current, setCurrent] = useState<{ view: typeof view; inspection: Inspection }>();
  const inspection = current?.view === view ? current.inspection : {};

  const update = useCallback((change: Partial<Inspection>) => {
    if (active.current !== view) return;
    setCurrent((previous) => ({
      view,
      inspection: { ...(previous?.view === view ? previous.inspection : {}), ...change },
    }));
  }, [view]);

  const read = useCallback(async (manual = false) => {
    if (!view.name || active.current !== view) return;
    readView.current = view;
    const request = ++sequence.current;
    update({ checking: true });
    try {
      const state = await readInstallAttempt(view.name);
      if (active.current !== view || request !== sequence.current) return;
      update({
        checking: false,
        state,
        ...(manual ? { requiresCheck: false, notice: undefined } : {}),
      });
      return state;
    } catch {
      if (active.current === view && request === sequence.current) {
        update({ checking: false, state: undefined, notice: unavailable, requiresCheck: true });
      }
    }
  }, [update, view]);

  useLayoutEffect(() => {
    active.current = view;
    return () => { active.current = null; };
  }, [view]);

  useLayoutEffect(() => {
    if (autoCheck && view.name && readView.current !== view) void read();
  }, [autoCheck, read, view]);

  async function admit(expectedGeneration?: string) {
    const fresh = await read();
    if (fresh?.status !== "free" || active.current !== view) return;
    if (expectedGeneration !== undefined && fresh.generation !== expectedGeneration) {
      update({ notice: "Installation state changed. Check the current attempt before installing again.", requiresCheck: true });
      return;
    }
    return fresh.generation;
  }

  async function submit(
    expectedGeneration: string,
    expectedHash: string | undefined,
    publish: (warning: string) => void,
  ): Promise<InstallOutcome> {
    if (working.current === view) return { kind: "handled" };
    working.current = view;
    try {
      const generation = await admit(expectedGeneration);
      if (generation === undefined || active.current !== view) return { kind: "handled" };
      let key: string;
      try {
        key = newInstallAttemptKey();
      } catch {
        return { kind: "refused", code: "INSTALL_KEY_UNAVAILABLE", message: "Could not create an installation attempt key." };
      }
      update({ notice: undefined });
      const result = await dispatchInstallAttempt(view.name, expectedHash, { generation, key });
      if (active.current !== view) return { kind: "handled" };
      if (result.kind === "verified") {
        publish(result.warning);
        update({ checking: true });
        try {
          const state = await acknowledgeInstallAttempt(view.name, result.receipt);
          update({ state, checking: false, notice: undefined, requiresCheck: false });
          return active.current === view ? { kind: "acknowledged" } : { kind: "handled" };
        } catch {
          const state = await read();
          if (state?.status === "free" && state.key === key && state.generation === result.receipt.generation &&
              state.manifest_hash === result.receipt.manifest_hash && state.result === result.receipt.result) {
            return active.current === view ? { kind: "acknowledged" } : { kind: "handled" };
          }
          update({ notice: acknowledgmentUnconfirmed, requiresCheck: true });
        }
        return { kind: "handled" };
      }
      const state = await read();
      if (active.current !== view) return { kind: "handled" };
      if (result.kind === "refused" && !result.code.startsWith("INSTALL_ATTEMPT_") && state?.status === "free" &&
          (state.generation === generation || (state.key === key && state.result === "pre_effect"))) {
        return result;
      }
      if (state?.status === "free" || !state) update({ notice: uncertain, requiresCheck: true });
      return { kind: "handled" };
    } finally {
      if (working.current === view) working.current = null;
    }
  }

  async function review(state: ProtectedInstallAttempt) {
    if (active.current !== view || working.current === view || inspection.checking || !state.reviewable ||
        state !== inspection.state) return;
    working.current = view;
    update({ checking: true, notice: undefined });
    try {
      const { generation, key, manifest_hash, status, result } = state;
      const settled = await acknowledgeInstallAttempt(view.name, { generation, key, manifest_hash, status, result, review: true });
      update({ state: settled, checking: false, notice: "Installation result acknowledged.", requiresCheck: false });
    } catch {
      const settled = await read();
      if (settled?.status === "free" && settled.generation === state.generation && settled.key === state.key &&
          settled.manifest_hash === state.manifest_hash && settled.result === state.result) {
        update({ notice: "Installation result acknowledged.", requiresCheck: false });
      } else {
        update({ notice: acknowledgmentUnconfirmed, requiresCheck: true });
      }
    } finally {
      if (working.current === view) working.current = null;
    }
  }

  return {
    inspection,
    blocked: Boolean(inspection.checking || inspection.requiresCheck || (inspection.state && inspection.state.status !== "free")),
    admit,
    submit,
    check: () => { if (working.current !== view) void read(true); },
    review,
  };
}

function describeStatus(state: InstallAttemptState): string {
  switch (state.status) {
    case "free":
      return "No installation is awaiting acknowledgment.";
    case "awaiting_ack":
      return "Installation completed and is awaiting acknowledgment.";
    case "committed_unverified":
      return "The configuration was applied. Readiness is unconfirmed.";
    case "unknown":
      return "The installation outcome is unknown.";
  }
}

export function InstallAttemptRecovery({ attempt, name, showFree = false, serverLink = false, busy = false }: {
  attempt: ReturnType<typeof useInstallAttempt>;
  name: string;
  showFree?: boolean;
  serverLink?: boolean;
  busy?: boolean;
}) {
  const { state, checking, notice } = attempt.inspection;
  const statusRef = useRef<HTMLDivElement>(null);
  const protectedState = state && state.status !== "free" ? state : null;
  if (!name || (!showFree && !protectedState && !notice)) return null;
  return (
    <div class={`banner ${protectedState || notice ? "warning" : "info"}`} data-testid={`install-attempt-${name}`}>
      <div role="status" tabIndex={-1} ref={statusRef}>
        {state && <p>{describeStatus(state)}</p>}
        {checking && <p>Checking installation status…</p>}
        {notice && <p>{notice}</p>}
      </div>
      {serverLink && protectedState && <a class="btn btn-secondary" href="#/servers">Review server status</a>}
      <button
        type="button"
        class="btn btn-secondary"
        onClick={attempt.check}
        disabled={Boolean(checking || busy)}
      >
        Check installation status
      </button>
      {protectedState?.reviewable && (
        <button
          type="button"
          class="btn btn-secondary"
          disabled={Boolean(checking || busy)}
          onClick={() => {
            statusRef.current?.focus();
            void attempt.review(protectedState);
          }}
        >
          Acknowledge reviewed result
        </button>
      )}
    </div>
  );
}
