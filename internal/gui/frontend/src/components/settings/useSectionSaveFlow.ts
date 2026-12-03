import { useState, useEffect, useLayoutEffect, useMemo, useRef } from "preact/hooks";
import { putSetting } from "../../lib/settings-api";
import type { SettingsSnapshot, SettingsEnvelope, ConfigSettingDTO } from "../../lib/settings-types";

export type SaveOutcome = {
  failures: Record<string, string>;
  successes: string[];
};

export function useSectionSaveFlow(
  snapshot: SettingsSnapshot,
  sectionKeys: string[],
  onDirtyChange: (b: boolean) => void,
) {
  const [edits, setEdits] = useState<Record<string, string>>({});
  // Ref mirror of edits — kept in sync by setLocal, reset, and save so that
  // save() can read the live edit value synchronously during async PUT loops
  // without requiring a nested functional-setState trick.
  // Codex r12 P2: used for CAS gating of failure errors.
  const editsRef = useRef<Record<string, string>>({});
  // Non-null owns the save until its refresh completes. Before settlement it
  // also keeps edits to a pending key distinct from "no edit".
  const pendingSave = useRef<Record<string, string> | null>(null);
  const unconfirmed = useRef(new Set<string>());
  // Codex r9 P2: keys that have been successfully PUT but whose new value
  // has not yet been confirmed by a fresh snapshot (refresh failed). These
  // are NOT dirty (work is done) but effective() must surface them so the
  // UI doesn't fall back to the stale snapshot value. Reset() preserves
  // lastSent — only edits are pending discard work.
  const [lastSent, setLastSent] = useState<Record<string, string>>({});
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [banner, setBanner] = useState<{ kind: "ok" | "partial"; text: string } | null>(null);

  const persisted = useMemo(() => {
    const out: Record<string, string> = {};
    if (snapshot.status === "ok") {
      for (const k of sectionKeys) {
        const dto = snapshot.data.settings.find((s) => s.key === k) as ConfigSettingDTO | undefined;
        if (dto) out[k] = dto.value;
      }
    }
    return out;
  }, [snapshot, sectionKeys]);

  const disk = useRef({ persisted, lastSent });
  useLayoutEffect(() => {
    disk.current.persisted = persisted;
  }, [persisted]);

  function committedValue(key: string): string {
    return disk.current.lastSent[key] ?? disk.current.persisted[key] ?? "";
  }

  function rememberCommitted(values: Record<string, string>) {
    disk.current.lastSent = values;
    setLastSent(values);
  }

  // A fresh snapshot can replace a confirmed value only once it agrees.
  useEffect(() => {
    const old = disk.current.lastSent;
    const next = { ...old };
    for (const k of Object.keys(old)) {
      if (persisted[k] === old[k]) delete next[k];
    }
    if (Object.keys(next).length !== Object.keys(old).length) rememberCommitted(next);
  }, [persisted]);

  const dirty = Object.keys(edits).length > 0;
  useEffect(() => onDirtyChange(dirty), [dirty, onDirtyChange]);

  function effective(key: string): string {
    if (key in edits) return edits[key];
    if (key in lastSent) return lastSent[key];
    return persisted[key] ?? "";
  }

  function setLocal(key: string, value: string) {
    const next = { ...editsRef.current };
    if (committedValue(key) === value &&
        pendingSave.current?.[key] === undefined &&
        !unconfirmed.current.has(key)) {
      delete next[key];
    } else {
      next[key] = value;
    }
    editsRef.current = next;
    setEdits(next);
    setErrors((prev) => {
      if (!(key in prev)) return prev;
      const next = { ...prev };
      delete next[key];
      return next;
    });
  }

  function reset() {
    // Codex r9 P2: clear pending edits but PRESERVE lastSent. The latter
    // represents saved-on-disk values whose refresh failed; discarding
    // them would silently revert the UI to the stale snapshot.
    editsRef.current = {};
    setEdits({});
    setErrors({});
    setBanner(null);
  }

  function observeUnconfirmed(readback: SettingsEnvelope) {
    if (unconfirmed.current.size === 0) return;
    const observed = { ...disk.current.lastSent };
    let changed = false;
    for (const key of unconfirmed.current) {
      const actual = readback.settings.find((setting) => setting.key === key);
      if (!actual || actual.type === "action") continue;
      // A GET observes a value; it does not prove the disconnected PUT
      // finished. Update the baseline, but keep the explicit edit pending.
      if (disk.current.persisted[key] === actual.value) {
        if (observed[key] === undefined) continue;
        delete observed[key];
      } else {
        if (observed[key] === actual.value) continue;
        observed[key] = actual.value;
      }
      changed = true;
    }
    if (changed) rememberCommitted(observed);
  }

  async function save(): Promise<void> {
    if (pendingSave.current !== null) return;
    const snapshotEdits = { ...editsRef.current };
    const dirtyKeys = Object.keys(snapshotEdits);
    if (dirtyKeys.length === 0) return;
    pendingSave.current = snapshotEdits;
    setBusy(true);
    setBanner(null);

    const failures: Record<string, string> = {};
    const successes: { key: string; sentValue: string }[] = [];

    // Sequential PUTs — deterministic ordering, avoids server-side write races.
    for (const k of dirtyKeys) {
      try {
        await putSetting(k, snapshotEdits[k]);
        unconfirmed.current.delete(k);
        successes.push({ key: k, sentValue: snapshotEdits[k] });
      } catch (e: any) {
        const reason = e?.body?.reason ?? e?.message ?? "save failed";
        failures[k] = String(reason);
        // The keyed validation refusal occurs before the settings owner
        // writes. A missing response or other failure does not prove that.
        if (!(e?.status === 400 && e?.body?.error === "validation_failed" && e?.body?.key === k)) {
          unconfirmed.current.add(k);
        }
      }
    }

    // A successful PUT establishes the disk baseline even if the user has
    // already edited this field again. Reset must never fall back to stale data.
    if (successes.length > 0) {
      const stored = { ...disk.current.lastSent };
      for (const { key, sentValue } of successes) stored[key] = sentValue;
      rememberCommitted(stored);
    }

    // Compare the latest intent to what actually committed, not to the old
    // snapshot or the attempted value. A proved pre-write rejection keeps its
    // baseline; an uncertain result must not discard a newer explicit intent.
    const remaining = { ...editsRef.current };
    for (const key of dirtyKeys) {
      if (!unconfirmed.current.has(key) && remaining[key] === committedValue(key)) delete remaining[key];
    }
    editsRef.current = remaining;
    setEdits(remaining);
    pendingSave.current = {}; // still owns refresh, but no PUT is pending

    setErrors((prev) => {
      const next = { ...prev };
      for (const key of dirtyKeys) delete next[key];
      for (const [key, reason] of Object.entries(failures)) {
        if (remaining[key] === snapshotEdits[key]) next[key] = reason;
      }
      return next;
    });

    let refreshOK = true;
    try {
      const readback = await snapshot.refresh();
      if (readback) observeUnconfirmed(readback);
    } catch {
      refreshOK = false;
    }
    // The persisted-catches-up effect above will clear lastSent entries
    // whose snapshot value now matches; no manual cleanup needed here.

    pendingSave.current = null;
    setBusy(false);
    if (Object.keys(failures).length === 0) {
      if (refreshOK) {
        setBanner({ kind: "ok", text: "Saved." });
        setTimeout(() => setBanner(null), 2000);
      } else {
        // Codex r12 P3: after a refresh failure the section is clean (edits
        // cleared, lastSent holds the value). Save is disabled — telling the
        // user to "click Save again" is misleading. Suggest reload instead.
        setBanner({
          kind: "partial",
          text: "Saved on disk. The live view didn't refresh — reload or revisit Settings to confirm.",
        });
      }
    } else if (Object.keys(failures).some((key) => unconfirmed.current.has(key))) {
      setBanner({
        kind: "partial",
        text: Object.keys(editsRef.current).length > 0
          ? "The server did not confirm the save. Your edits are still available."
          : "The server did not confirm the save. Reload to verify the current values.",
      });
    } else {
      setBanner({
        kind: "partial",
        text: `Saved ${successes.length} of ${dirtyKeys.length} settings. Fix errors below and try again.`,
      });
    }
  }

  return { effective, setLocal, reset, save, dirty, busy, errors, banner };
}
