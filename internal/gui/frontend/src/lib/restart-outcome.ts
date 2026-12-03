export interface RestartResult {
  task_name: string;
  error: string;
  // The Scheduler accepted a request; process startup and readiness are unverified.
  start_requested?: boolean;
}

export function decodeRestartResults(value: unknown, partialFailure = false): RestartResult[] {
  const rows = (Array.isArray(value) ? value : []).flatMap((row: unknown) => {
    if (typeof row !== "object" || row === null) return [];
    const { task_name, error, start_requested } = row as Record<string, unknown>;
    if (typeof error !== "string") return [];
    if (typeof task_name !== "string" || task_name.trim() === "") {
      return error === "" ? [] : [{ task_name: "Unknown daemon", error }];
    }
    return [{ task_name, error, ...(start_requested === true ? { start_requested: true } : {}) }];
  });
  if (partialFailure && !rows.some((row) => row.error !== "")) {
    rows.push({ task_name: "Unknown daemon", error: "Restart reported a partial failure without task details." });
  }
  return rows;
}

export function summarizeRestartResults(results: RestartResult[]) {
  let accepted = 0;
  let requested = 0;
  for (const row of results) {
    if (row.error !== "") continue;
    accepted++;
    if (row.start_requested === true) requested++;
  }
  return { accepted, requested };
}

export function restartOutcomeText(results: RestartResult[]): string {
  const { accepted, requested } = summarizeRestartResults(results);
  if (results.length === 0) return "No restart outcome was reported.";
  if (accepted === 0) return "No successful restart outcome was reported.";
  const unknown = accepted - requested;
  return [
    requested > 0 ? `Scheduler start requests accepted for ${requested} daemon(s); startup unverified.` : "",
    unknown > 0 ? `Restart completion was not verified for ${unknown} daemon(s).` : "",
  ].filter(Boolean).join(" ");
}
