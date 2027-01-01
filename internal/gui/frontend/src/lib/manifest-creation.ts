import { ManifestCreateCommittedError, ManifestCreateOutcomeUnknownError } from "../api";
import { generateUUID } from "./uuid";

const prefix = "mcphub.pending-manifest-create.v1.";

export interface PendingManifestCreation {
  key: string;
  name: string;
}

function findPending(scope: string, name?: string): PendingManifestCreation | undefined {
  for (let index = 0; index < localStorage.length; index++) {
    const key = localStorage.key(index);
    if (!key?.startsWith(prefix)) continue;
    const raw = localStorage.getItem(key);
    if (raw === null) continue;
    let record: { scope?: string; name?: string } | null;
    try {
      record = JSON.parse(raw);
    } catch {
      continue;
    }
    if (typeof record?.name === "string" && record.name && (record.scope === scope || record.name === name)) {
      return { key, name: record.name };
    }
  }
}

export function pendingManifestCreation(scope: string, name?: string): PendingManifestCreation | undefined {
  try {
    return findPending(scope, name);
  } catch {
    // A rendering read can fail when storage is denied. The POST guard still
    // requires a successful persistence check before sending a request.
    return undefined;
  }
}

export function clearPendingManifestCreation(pending: PendingManifestCreation): void {
  localStorage.removeItem(pending.key);
}

// Persist only the target and its screen identity before sending the POST.
// Independent keys prevent another tab's completion from clearing this attempt.
export async function trackManifestCreation<Result>(
  scope: string,
  name: string,
  create: () => Promise<Result>,
  keepPending: (result: Result) => boolean = () => false,
): Promise<Result> {
  const key = prefix + generateUUID();
  let existing: PendingManifestCreation | undefined;
  try {
    existing = findPending(scope, name);
    if (!existing) {
      const record = JSON.stringify({ scope, name });
      localStorage.setItem(key, record);
      if (localStorage.getItem(key) !== record) throw new Error("Creation record could not be read back.");
    }
  } catch (err) {
    throw new Error("Browser storage cannot record this creation. Enable storage before trying again.", { cause: err });
  }
  if (existing) throw new ManifestCreateOutcomeUnknownError();

  let result: Result;
  try {
    result = await create();
  } catch (err) {
    if (!(err instanceof ManifestCreateCommittedError || err instanceof ManifestCreateOutcomeUnknownError)) {
      clearPendingManifestCreation({ key, name });
    }
    throw err;
  }
  if (!keepPending(result)) clearPendingManifestCreation({ key, name });
  return result;
}
