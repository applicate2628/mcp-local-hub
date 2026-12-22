// SectionDaemons — editable cron + retry policy + register-time default knob
// + per-workspace WeeklyRefresh membership table. ONE Save button drives
// THREE sequential transactional operations per memo D4:
//
//   op 1: settings — putSetting per dirty key (knob, retry policy)
//   op 2: weekly schedule — putWeeklySchedule(value), parses + swaps task
//   op 3: membership — putMembership(deltas), idempotent partial update
//
// Partial-failure semantics (memo D4):
//   - op 1 fails → ops 2+3 skipped; banner names failed key. Settings dirty.
//   - op 2 fails → op 3 skipped. Schedule field stays dirty; settings ops 1
//     committed. Banner carries restore_status + manual_recovery.
//   - op 3 fails → ops 1+2 already committed; membership stays dirty.
//
// The banner copy MUST explicitly tell the user which prior ops committed
// and which remain dirty — that is the D4 "UI messaging contract".
//
// Reset reverts the three field values to baseline and bumps tableResetKey,
// which remounts WeeklyMembershipTable (same `key` pattern app.tsx uses for
// navigation discard via discardKey). Remount clears the edits map and fires
// onDirtyChange(false), so tableDirty drops back to false.

import { useEffect, useMemo, useRef, useState } from "preact/hooks";
import { putSetting } from "../../lib/settings-api";
import {
  putMembership,
  putWeeklySchedule,
  type MembershipDelta,
  type WeeklyScheduleParseError,
  type WeeklyScheduleSwapFailure,
} from "../../lib/api-daemons";
import { WeeklyMembershipTable } from "./WeeklyMembershipTable";
import { DaemonEnvSettings } from "./DaemonEnvSettings";
import { InfoTip } from "../InfoTip";
import { SettingsCard } from "./SettingsCard";
import type { SettingsSnapshot, ConfigSettingDTO } from "../../lib/settings-types";

export type SectionDaemonsProps = {
  snapshot: SettingsSnapshot;
  /** Bubbles dirty-state for the cross-section unsaved-changes guard. Optional. */
  onDirtyChange?: (b: boolean) => void;
};

type Banner =
  | { kind: "ok"; text: string }
  | { kind: "partial"; text: string }
  | { kind: "error"; text: string };

const SCHEDULE_KEY = "daemons.weekly_schedule";
const RETRY_KEY = "daemons.retry_policy";
const KNOB_KEY = "daemons.weekly_refresh_default";
const AUTO_PRUNE_KEY = "daemons.auto_prune_workspaces";
const PRUNE_DEAD_WT_KEY = "daemons.prune_dead_worktrees";
const PRUNE_IDLE_KEY = "daemons.prune_idle_hours";

export function SectionDaemons({
  snapshot,
  onDirtyChange = () => {},
}: SectionDaemonsProps): preact.JSX.Element {
  if (snapshot.status === "loading") {
    return (
      <section data-section="daemons" class="mb-6 rounded-xl border border-app-border bg-app-card p-5 shadow-sm sm:p-6">
        <h2 class="m-0 mb-2 text-lg font-semibold text-app-text">Daemons</h2>
        <p>Loading…</p>
      </section>
    );
  }
  if (snapshot.status === "error") {
    return (
      <section data-section="daemons" class="mb-6 rounded-xl border border-app-border bg-app-card p-5 shadow-sm sm:p-6">
        <h2 class="m-0 mb-2 text-lg font-semibold text-app-text">Daemons</h2>
        <p class="error-banner">Schedule unavailable.</p>
      </section>
    );
  }

  const sched = snapshot.data.settings.find((s) => s.key === SCHEDULE_KEY) as ConfigSettingDTO | undefined;
  const retry = snapshot.data.settings.find((s) => s.key === RETRY_KEY) as ConfigSettingDTO | undefined;
  const knob = snapshot.data.settings.find((s) => s.key === KNOB_KEY) as ConfigSettingDTO | undefined;
  const autoPrune = snapshot.data.settings.find((s) => s.key === AUTO_PRUNE_KEY) as ConfigSettingDTO | undefined;
  const pruneDeadWt = snapshot.data.settings.find((s) => s.key === PRUNE_DEAD_WT_KEY) as ConfigSettingDTO | undefined;
  const pruneIdle = snapshot.data.settings.find((s) => s.key === PRUNE_IDLE_KEY) as ConfigSettingDTO | undefined;

  const persistedSched = sched?.value ?? sched?.default ?? "";
  const persistedRetry = retry?.value ?? retry?.default ?? "";
  const persistedKnob = (knob?.value ?? knob?.default ?? "false") === "true";
  const persistedAutoPrune = (autoPrune?.value ?? autoPrune?.default ?? "true") === "true";
  const persistedPruneDeadWt = (pruneDeadWt?.value ?? pruneDeadWt?.default ?? "true") === "true";
  const persistedPruneIdle = pruneIdle?.value ?? pruneIdle?.default ?? "0";

  const [schedValue, setSchedValue] = useState<string>(persistedSched);
  const [retryValue, setRetryValue] = useState<string>(persistedRetry);
  const [knobValue, setKnobValue] = useState<boolean>(persistedKnob);
  const [autoPruneValue, setAutoPruneValue] = useState<boolean>(persistedAutoPrune);
  const [pruneDeadWtValue, setPruneDeadWtValue] = useState<boolean>(persistedPruneDeadWt);
  const [pruneIdleValue, setPruneIdleValue] = useState<string>(persistedPruneIdle);
  const [tableDirty, setTableDirty] = useState(false);
  const [tableDeltas, setTableDeltas] = useState<MembershipDelta[]>([]);
  const [tableResetKey, setTableResetKey] = useState(0);
  const [envDirty, setEnvDirty] = useState(false);
  const [envResetKey, setEnvResetKey] = useState(0);
  const [busy, setBusy] = useState(false);
  const [banner, setBanner] = useState<Banner | null>(null);
  const [schedError, setSchedError] = useState<string | null>(null);
  const bannerTimer = useRef<ReturnType<typeof setTimeout> | null>(null);

  function clearBannerTimer() {
    if (bannerTimer.current !== null) {
      clearTimeout(bannerTimer.current);
      bannerTimer.current = null;
    }
  }

  useEffect(() => clearBannerTimer, []);

  // Re-anchor field state when the underlying snapshot value changes
  // (e.g. a successful refresh after a save). Fields are disabled during
  // busy=true so the user cannot edit during save; once persistedX moves,
  // the baseline moves and dirty correctly drops back to false. Mirrors
  // SectionBackups's `useEffect(() => setDraft(baseline), [baseline])`.
  useEffect(() => { setSchedValue(persistedSched); }, [persistedSched]);
  useEffect(() => { setRetryValue(persistedRetry); }, [persistedRetry]);
  useEffect(() => { setKnobValue(persistedKnob); }, [persistedKnob]);
  useEffect(() => { setAutoPruneValue(persistedAutoPrune); }, [persistedAutoPrune]);
  useEffect(() => { setPruneDeadWtValue(persistedPruneDeadWt); }, [persistedPruneDeadWt]);
  useEffect(() => { setPruneIdleValue(persistedPruneIdle); }, [persistedPruneIdle]);

  const schedDirty = schedValue !== persistedSched;
  const retryDirty = retryValue !== persistedRetry;
  const knobDirty = knobValue !== persistedKnob;
  const autoPruneDirty = autoPruneValue !== persistedAutoPrune;
  const pruneDeadWtDirty = pruneDeadWtValue !== persistedPruneDeadWt;
  const pruneIdleDirty = pruneIdleValue !== persistedPruneIdle;
  const sectionDirty = schedDirty || retryDirty || knobDirty || autoPruneDirty || pruneDeadWtDirty || pruneIdleDirty || tableDirty;
  const dirty = sectionDirty || envDirty;

  useEffect(() => onDirtyChange(dirty), [dirty, onDirtyChange]);

  const retryOptions = useMemo<string[]>(() => retry?.enum ?? ["none", "linear", "exponential"], [retry]);

  function reset() {
    clearBannerTimer();
    setSchedValue(persistedSched);
    setRetryValue(persistedRetry);
    setKnobValue(persistedKnob);
    setAutoPruneValue(persistedAutoPrune);
    setPruneDeadWtValue(persistedPruneDeadWt);
    setPruneIdleValue(persistedPruneIdle);
    setBanner(null);
    setSchedError(null);
    // Bump key → WeeklyMembershipTable remounts → edits map clears + re-fetch
    // fires → onDirtyChange(false) bubbles. Mirrors the discardKey pattern in
    // app.tsx used for navigation discard.
    setTableResetKey((k) => k + 1);
    setEnvResetKey((k) => k + 1);
  }

  async function save() {
    if (!sectionDirty) return;
    clearBannerTimer();
    setBusy(true);
    setBanner(null);
    setSchedError(null);

    // Track which ops committed so the partial-failure banner can name
    // them explicitly per D4's UI messaging contract.
    const committed: string[] = [];
    const stillDirty: string[] = [];

    // -------- op 1: settings (knob + retry policy) --------
    // One key fails → STOP; do not attempt ops 2+3.
    let op1Failure: string | null = null;
    if (knobDirty) {
      try {
        await putSetting(KNOB_KEY, knobValue ? "true" : "false");
        committed.push(humanKey(KNOB_KEY));
      } catch (e: any) {
        op1Failure = `${humanKey(KNOB_KEY)}: ${errReason(e)}`;
      }
    }
    if (op1Failure === null && autoPruneDirty) {
      try {
        await putSetting(AUTO_PRUNE_KEY, autoPruneValue ? "true" : "false");
        committed.push(humanKey(AUTO_PRUNE_KEY));
      } catch (e: any) {
        op1Failure = `${humanKey(AUTO_PRUNE_KEY)}: ${errReason(e)}`;
      }
    }
    if (op1Failure === null && pruneDeadWtDirty) {
      try {
        await putSetting(PRUNE_DEAD_WT_KEY, pruneDeadWtValue ? "true" : "false");
        committed.push(humanKey(PRUNE_DEAD_WT_KEY));
      } catch (e: any) {
        op1Failure = `${humanKey(PRUNE_DEAD_WT_KEY)}: ${errReason(e)}`;
      }
    }
    if (op1Failure === null && retryDirty) {
      try {
        await putSetting(RETRY_KEY, retryValue);
        committed.push(humanKey(RETRY_KEY));
      } catch (e: any) {
        op1Failure = `${humanKey(RETRY_KEY)}: ${errReason(e)}`;
      }
    }
    if (op1Failure === null && pruneIdleDirty) {
      try {
        await putSetting(PRUNE_IDLE_KEY, pruneIdleValue);
        committed.push(humanKey(PRUNE_IDLE_KEY));
      } catch (e: any) {
        op1Failure = `${humanKey(PRUNE_IDLE_KEY)}: ${errReason(e)}`;
      }
    }
    if (op1Failure !== null) {
      // Whatever didn't commit stays dirty.
      if (knobDirty && !committed.includes(humanKey(KNOB_KEY))) stillDirty.push(humanKey(KNOB_KEY));
      if (autoPruneDirty && !committed.includes(humanKey(AUTO_PRUNE_KEY))) stillDirty.push(humanKey(AUTO_PRUNE_KEY));
      if (pruneDeadWtDirty && !committed.includes(humanKey(PRUNE_DEAD_WT_KEY))) stillDirty.push(humanKey(PRUNE_DEAD_WT_KEY));
      if (retryDirty && !committed.includes(humanKey(RETRY_KEY))) stillDirty.push(humanKey(RETRY_KEY));
      if (pruneIdleDirty && !committed.includes(humanKey(PRUNE_IDLE_KEY))) stillDirty.push(humanKey(PRUNE_IDLE_KEY));
      if (schedDirty) stillDirty.push("schedule");
      if (tableDirty) stillDirty.push("membership");
      await refreshBestEffort();
      setBusy(false);
      setBanner({
        kind: "error",
        text: composeBanner(committed, stillDirty, `Settings save failed: ${op1Failure}.`),
      });
      return;
    }

    // -------- op 2: weekly schedule swap --------
    let op2Failure: string | null = null;
    let scheduleWarning: string | null = null;
    if (schedDirty) {
      try {
        const result = await putWeeklySchedule(schedValue);
        committed.push("schedule");
        if (result.warning || result.manual_recovery) {
          scheduleWarning = result.manual_recovery
            ?? "The weekly schedule was saved, but final verification requires attention. Check the running process and installed files before making another schedule change.";
        }
      } catch (raw: unknown) {
        // The thrown envelope is either WeeklyScheduleParseError (400) or
        // WeeklyScheduleSwapFailure (5xx). They share `error` + `detail`
        // but the discriminator value distinguishes them. Cast to an
        // open record to read both shapes safely without forcing a
        // type-narrow over a runtime-checked branch.
        const err = (raw ?? {}) as Record<string, unknown>;
        if (err.error === "parse_error") {
          const parseErr = err as unknown as WeeklyScheduleParseError;
          // Inline-only error per D8: parse failure is re-editable; the
          // banner does not need to repeat the detail.
          const example = parseErr.example ? ` (example: ${parseErr.example})` : "";
          setSchedError(`${parseErr.detail}${example}`);
          op2Failure = `Schedule input rejected.`;
        } else {
          // 5xx swap failure — surface restore_status + manual_recovery.
          const swapErr = err as unknown as Partial<WeeklyScheduleSwapFailure>;
          const restore = swapErr.restore_status ?? "n/a";
          const recovery = swapErr.manual_recovery ? ` ${swapErr.manual_recovery}` : "";
          op2Failure = `Schedule update failed (restore: ${restore}). ${swapErr.detail ?? ""}${recovery}`.trim();
        }
      }
    }
    if (op2Failure !== null) {
      stillDirty.push("schedule");
      if (tableDirty) stillDirty.push("membership");
      await refreshBestEffort();
      setBusy(false);
      setBanner({
        kind: "partial",
        text: composeBanner(committed, stillDirty, op2Failure),
      });
      return;
    }

    // -------- op 3: membership update --------
    let op3Failure: string | null = null;
    if (tableDirty && tableDeltas.length > 0) {
      try {
        await putMembership(tableDeltas);
        committed.push("membership");
      } catch (e: any) {
        op3Failure = `Membership update failed: ${errReason(e)}.`;
      }
    } else if (tableDirty) {
      // Edge case: dirty flag but no deltas (shouldn't happen, but guard).
      committed.push("membership");
    }
    if (op3Failure !== null) {
      stillDirty.push("membership");
      await refreshBestEffort();
      setBusy(false);
      setBanner({
        kind: "partial",
        text: composeBanner(committed, stillDirty, [scheduleWarning, op3Failure].filter(Boolean).join(" ")),
      });
      return;
    }

    // -------- success --------
    await refreshBestEffort();
    setBusy(false);
    if (scheduleWarning) {
      // Keep the applied result and its recovery guidance visible. There is
      // no automatic retry or rollback of the already committed schedule.
      setBanner({ kind: "partial", text: `Saved. ${scheduleWarning}` });
    } else {
      setBanner({ kind: "ok", text: "Saved." });
      bannerTimer.current = setTimeout(() => {
        bannerTimer.current = null;
        setBanner(null);
      }, 2000);
    }
  }

  async function refreshBestEffort() {
    try {
      await snapshot.refresh();
    } catch {
      /* ignore — banner already conveys status */
    }
  }

  return (
    <SettingsCard
      section="daemons"
      title="Daemons"
      infoTipLabel="About this section"
      infoTip="One Save runs settings, schedule swap, and membership update in sequence. If a step fails, the banner names which prior steps committed and which remain dirty."
      subtitle="Background scheduling, restart policy, and workspace cleanup."
    >
      <div class="divide-y divide-app-border/60">
        <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-1.5 py-3">
          <label class="flex items-center gap-1.5 text-sm font-medium text-app-text" for="daemons-weekly-schedule">
            Weekly schedule
            {sched?.help ? <InfoTip text={sched.help} /> : null}
          </label>
          <div class="flex flex-col items-start gap-1 sm:items-end">
            <input
              id="daemons-weekly-schedule"
              type="text"
              class="field-ctl w-56"
              value={schedValue}
              placeholder="weekly Sun 03:00"
              disabled={busy}
              onInput={(e) => {
                setSchedValue((e.target as HTMLInputElement).value);
                if (schedError) setSchedError(null);
              }}
              aria-invalid={schedError ? true : undefined}
              aria-describedby={schedError ? "daemons-weekly-schedule-error" : undefined}
              data-testid="daemons-weekly-schedule-input"
            />
            {schedError ? (
              <small id="daemons-weekly-schedule-error" class="text-xs text-app-danger" role="alert">
                {schedError}
              </small>
            ) : null}
          </div>
        </div>

        <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-1.5 py-3">
          <label class="flex items-center gap-1.5 text-sm font-medium text-app-text" for="daemons-retry-policy">
            Retry policy
            {retry?.help ? <InfoTip text={retry.help} /> : null}
          </label>
          <select
            id="daemons-retry-policy"
            class="field-ctl w-56"
            value={retryValue}
            disabled={busy}
            onChange={(e) => setRetryValue((e.target as HTMLSelectElement).value)}
            data-testid="daemons-retry-policy-select"
          >
            {retryOptions.map((opt) => (
              <option key={opt} value={opt}>{opt}</option>
            ))}
          </select>
        </div>

        <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-1.5 py-3">
          <label class="flex items-center gap-1.5 text-sm font-medium text-app-text" for="daemons-weekly-refresh-default">
            Enroll new workspaces in weekly refresh
            {knob?.help ? <InfoTip text={knob.help} /> : null}
          </label>
          <input
            id="daemons-weekly-refresh-default"
            type="checkbox"
            class="h-4 w-4 accent-app-accent"
            checked={knobValue}
            disabled={busy}
            onChange={(e) => setKnobValue((e.target as HTMLInputElement).checked)}
            data-testid="daemons-weekly-refresh-default-checkbox"
          />
        </div>
      </div>

      <div class="mt-5">
        <div class="mb-1 flex items-center gap-1.5">
          <h3 class="m-0 text-xs font-semibold uppercase tracking-wide text-app-muted">Auto-prune</h3>
          <InfoTip text="Automatically retire workspace LSP daemons that are no longer needed: drop daemons for workspaces whose directory no longer exists, and stop daemons that have been idle past a configurable number of hours (0 disables idle pruning)." />
        </div>
        <div class="divide-y divide-app-border/60">
          <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-1.5 py-3">
            <label class="flex items-center gap-1.5 text-sm font-medium text-app-text" for="daemons-auto-prune-workspaces">
              Auto-prune dead workspaces
              {autoPrune?.help ? <InfoTip text={autoPrune.help} /> : null}
            </label>
            <input
              id="daemons-auto-prune-workspaces"
              type="checkbox"
              class="h-4 w-4 accent-app-accent"
              checked={autoPruneValue}
              disabled={busy}
              onChange={(e) => setAutoPruneValue((e.target as HTMLInputElement).checked)}
              data-testid="daemons-auto-prune-workspaces-checkbox"
            />
          </div>

          <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-1.5 py-3">
            <label class="flex items-center gap-1.5 text-sm font-medium text-app-text" for="daemons-prune-dead-worktrees">
              Auto-prune dead git worktrees
              {pruneDeadWt?.help ? <InfoTip text={pruneDeadWt.help} /> : null}
            </label>
            <input
              id="daemons-prune-dead-worktrees"
              type="checkbox"
              class="h-4 w-4 accent-app-accent"
              checked={pruneDeadWtValue}
              disabled={busy}
              onChange={(e) => setPruneDeadWtValue((e.target as HTMLInputElement).checked)}
              data-testid="daemons-prune-dead-worktrees-checkbox"
            />
          </div>

          <div class="flex flex-wrap items-center justify-between gap-x-4 gap-y-1.5 py-3">
            <label class="flex items-center gap-1.5 text-sm font-medium text-app-text" for="daemons-prune-idle-hours">
              Auto-prune idle workspaces after
              {pruneIdle?.help ? <InfoTip text={pruneIdle.help} /> : null}
            </label>
            <div class="flex items-center gap-2">
              <input
                id="daemons-prune-idle-hours"
                type="number"
                min={0}
                class="field-ctl w-20"
                value={pruneIdleValue}
                disabled={busy}
                onInput={(e) => setPruneIdleValue((e.target as HTMLInputElement).value)}
                data-testid="daemons-prune-idle-hours-input"
              />
              <span class="text-sm text-app-muted">hours <span class="opacity-70">(0 = off)</span></span>
            </div>
          </div>
        </div>
      </div>

      <div class="mt-5 border-t border-app-border/60 pt-4">
        <WeeklyMembershipTable
          key={tableResetKey}
          onDirtyChange={setTableDirty}
          onDeltasChange={setTableDeltas}
        />
      </div>

      <div class="mt-5 border-t border-app-border/60 pt-4">
        <DaemonEnvSettings key={envResetKey} onDirtyChange={setEnvDirty} />
      </div>

      <div class="settings-section-footer">
        {banner ? (
          <span class={`save-banner ${banner.kind}`} role="status" data-testid="daemons-save-banner">
            {banner.text}
          </span>
        ) : null}
        <button
          type="button"
          class="btn-primary"
          disabled={!sectionDirty || busy}
          onClick={() => void save()}
          data-testid="daemons-save"
        >
          {busy ? "Saving…" : "Save"}
        </button>
        <button
          type="button"
          disabled={!dirty || busy}
          onClick={reset}
          data-testid="daemons-reset"
        >
          Reset
        </button>
      </div>
    </SettingsCard>
  );
}

function humanKey(key: string): string {
  switch (key) {
    case KNOB_KEY:
      return "weekly refresh default";
    case AUTO_PRUNE_KEY:
      return "auto-prune workspaces";
    case PRUNE_DEAD_WT_KEY:
      return "prune dead worktrees";
    case PRUNE_IDLE_KEY:
      return "idle-prune hours";
    case RETRY_KEY:
      return "retry policy";
    case SCHEDULE_KEY:
      return "weekly schedule";
    default:
      return key;
  }
}

function errReason(e: any): string {
  return String(e?.body?.reason ?? e?.message ?? "unknown error");
}

// composeBanner builds the D4-mandated "what committed / what's still dirty"
// banner copy. The canonical sample copy from the memo D4 contract is:
//   "Settings saved. Schedule update failed (degraded restore — see
//    Recovery). Membership not attempted; still dirty."
//
// We follow the same shape: sentence 1 lists committed ops (or "Nothing
// committed" if empty); sentence 2 carries the failure detail; sentence 3
// names what stays dirty.
function composeBanner(committed: string[], stillDirty: string[], failure: string): string {
  const parts: string[] = [];
  if (committed.length > 0) {
    parts.push(`Saved: ${committed.join(", ")}.`);
  } else {
    parts.push("Nothing committed.");
  }
  parts.push(failure);
  if (stillDirty.length > 0) {
    parts.push(`Still dirty: ${stillDirty.join(", ")}.`);
  }
  return parts.join(" ");
}
