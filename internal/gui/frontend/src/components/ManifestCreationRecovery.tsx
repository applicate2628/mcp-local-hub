import { useRef, useState } from "preact/hooks";
import { getManifest, type APIError } from "../api";
import { clearPendingManifestCreation, type PendingManifestCreation } from "../lib/manifest-creation";

export function ManifestCreationRecovery({ pending, message, onCleared }: {
  pending: PendingManifestCreation;
  message?: string;
  onCleared: () => void;
}) {
  const [status, setStatus] = useState<"unchecked" | "checking" | "present" | "absent" | "failed">("unchecked");

  const checking = useRef(false);

  async function check() {
    if (checking.current) return;
    checking.current = true;
    setStatus("checking");
    try {
      const { yaml, hash } = await getManifest(pending.name);
      setStatus(yaml && hash ? "present" : "failed");
    } catch (err) {
      const failure = err as APIError;
      setStatus(failure.status === 404 && failure.code === "MANIFEST_NOT_FOUND" ? "absent" : "failed");
    } finally {
      checking.current = false;
    }
  }

  function clear() {
    try {
      clearPendingManifestCreation(pending);
      onCleared();
    } catch {
      setStatus("failed");
    }
  }

  return (
    <div class="banner warning" role="status">
      <p>{message ?? "Check whether the manifest was saved before starting another creation."}</p>
      {status === "absent" && (
        <p>
          No saved manifest was found for {pending.name}. The earlier request may still finish.
          Clear this check if you want to allow a new creation attempt.
        </p>
      )}
      {status === "failed" && <p>Could not confirm the saved manifest. Check again before continuing.</p>}
      <div class="banner-actions">
        {status === "present" ? (
          <a class="btn btn-secondary" href={`#/edit-server?name=${encodeURIComponent(pending.name)}`}>
            Open existing manifest
          </a>
        ) : (
          <button class="btn btn-secondary" type="button" onClick={check} disabled={status === "checking"}>
            {status === "checking" ? "Checking manifest…" : "Check manifest"}
          </button>
        )}
        {status === "absent" && (
          <button class="btn btn-secondary" type="button" onClick={clear}>Clear pending check</button>
        )}
      </div>
    </div>
  );
}
