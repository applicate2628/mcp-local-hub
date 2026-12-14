# Independent review — Windows beneath-root Reader custody

**Verdict: scoped DESIGN PASS.** The frozen proposal is suitable for a small implementation patch. No design blocker was found in the inspected source. This is not implementation, compilation, native acceptance, or external PR review.

Reviewer: `/root/c_go_reader_independent_review`. Scope: local read-only examination of the frozen proposal and original source references; no native process, installation, Git, PR, production-source, or policy mutation.

## Contents

1. [Evidence examined](#1-evidence-examined)
2. [Decisions accepted](#2-decisions-accepted)
3. [Conditions for reviewing the actual patch](#3-conditions-for-reviewing-the-actual-patch)
4. [Limits and next step](#4-limits-and-next-step)

## 1. Evidence examined

The four authored deliverables match the supplied SHA-256 values. All 15 source references were independently rehashed: byte counts, SHA-256, and Git blob SHA-1 match the frozen manifest. This verifies the local packet's exact contents; remote provenance was not refreshed in this local review.

Manifest reviewed: `bd9191e328aca7f07f4a240e46ef261914a081cb4ba453026832478b64d2273b`.

Reader reviewed: 10,285 bytes, Git blob `82047cdfebfc7334f4f7a7c158df3e8cc8b722cd`, SHA-256 `e49d0763bee4a7ccb95c6f4cd7d53929448cb6485a3c4769a195ad11b1ad2a83`.

**Table 1. Findings grounded in the inspected code.**

| Source and location | Finding and consequence |
|---|---|
| `preimage/internal/api/state_read_beneath_root_windows.go:65–76,91–99,114–120` | Root/component refusal ignores close results; failed intermediate parent close leaves the same handle in the deferred slot; deferred failures are discarded when a primary error exists. The repeat-close and missing-cleanup-error conditions are real source defects. |
| `reference-current-a/internal/api/serena_owned_tree_windows.go:23–38` and the complete Source3ebe counterpart | The exact `serenaTreeHandle` and `closeOnce` block is equal in both source versions. It retains the original input and immutable first `Attempted/Closed/Error` result. It has no internal mutex and must remain invocation-owned while being changed. |
| `reference-current-a/internal/api/managed_registration_backup_io.go:51–61` | The read adapter returns the Reader result directly and has no persistent native resource receiver. |
| Current A `internal/clients/managed_registration.go:791–796,1144–1147`; Source3ebe `:792–797,1145–1148` | Actual consumers discard or replace the original read error. Error-only ownership cannot preserve the original handle through these paths. |
| `preimage/internal/api/state_read_beneath_root_common.go:25–57` | The public typed error exposes its Cause through `Unwrap`; absence is specially projected only for native missing-open causes. A cleanup aggregate must prevent both this special projection and ordinary unwrap traversal into a missing sentinel. |
| `reference-current-a/internal/api/managed_backend_install.go:68–90` | The compensation path creates an inverse file when `errors.Is(err, os.ErrNotExist)` is true. Missing plus unconfirmed parent close must therefore not qualify as absence. |
| `reference-current-a/internal/api/retained_task_material_windows.go:23–39,169–195` | The existing store retains failed native owners and refuses new access after unconfirmed close. Its instance lifetime does not cover all beneath-root callers, so it is a pattern rather than the common receiver itself. |

The entire Windows Reader, common error implementation, close-once helper, relevant retained-store methods, and actual client/compensation branches were read. Claims about source equality are scoped to the identities above, not to equality of the complete A and C trees.

## 2. Decisions accepted

### One private process receiver for the two Reader entrypoints

This is a reasonable minimum given the existing free-function signatures and proven error-discarding callers. An error field alone is insufficient. A per-API receiver would miss consumers outside that API instance. A generic observation/lifecycle framework would broaden the change without repairing those lifetime boundaries more directly.

Retain only each failed original owner and its first native outcome. Do not retain file data or grant future close authority from a pathname or a copied numeric handle. Blocking both shared Windows Reader entrypoints after reception of uncertainty is an explicit availability tradeoff. It is acceptable for this proposal; it does not establish that the rest of the Product is quiescent or that in-process recovery exists.

### Per-invocation close-once ownership

Immediate adoption before metadata inspection, two current handle slots, and cleanup of both slots on every return address the observed defects. A successfully closed intermediate parent need not be retained. A failed close remains unconfirmed even if the numeric value might already be invalid or later reused; no automatic retry is justified.

### Mixed-error absence suppression

The proposed private Cause can satisfy the inspected public contract: preserve the primary typed fields, expose underlying native/cancellation diagnostics through custom `Is/As`, reject the `os.ErrNotExist` target, and provide no generic `Unwrap` from that mixed Cause.

With that shape, the outer `StateFileReadError.Is` no longer sees a direct `windows.NTStatus`; its `Unwrap` reaches the private Cause, whose own absence check is false and whose chain ends there. Thus `errors.Is(aggregate, os.ErrNotExist)` cannot accidentally reopen the creation branch. Forwarding `As` still permits native diagnostic extraction. Ordinary errors with confirmed cleanup must retain their existing object/chain behavior.

The changed manual unwrap behavior is confined to newly represented mixed cleanup outcomes and is disclosed. No new public fields, disk ledger, retry loop, or reset mechanism are needed for this change.

## 3. Conditions for reviewing the actual patch

These are specific implementation/test requirements, not blockers to authoring the patch.

1. **Define the admission linearization point precisely.** It is the mutex-protected publication of a failed owner, not the instant the native close returns. A call admitted before that point may begin native I/O afterward. This is consistent with the proposal's already-admitted-call contract. No call admitted after publication may acquire a native handle. The memory bound is relative to already-admitted calls, not a constant global cap.

2. **Publish only an immutable first result.** Complete `closeOnce` before exposing its owner under the receiver mutex; do not mutate that result after publication. The invocation owns its slots and failure list. A native fixture's separate recovery must not change `Attempted`, `Closed`, or `Error` in the original Reader record.

3. **Account by original owner, not error value.** Two different handles can fail with the same native error. Keep both failed owners and both first outcomes. Revisiting one owner during finish must not count or register a second native attempt. If the primary error was itself the first close failure, do not misreport a repeated error reference as another attempt.

4. **Qualify the attempt-count oracle.** A `beforeClose` hook counts calls mediated by that wrapper. It is not an independent OS-level `CloseHandle` counter. An accidental leftover raw deferred close could bypass the hook and fail again against the protected handle. The actual patch review must therefore verify removal of every raw close in the Reader and complete routing through the one close-once owner. Report the test count with this scope; the protected original still being open after return separately proves retention.

5. **Make native fixture recovery survive test failure.** Register fixture cleanup when protection is successfully installed, before fatal assertions. A failing protection/setup call should record its error and permit normal Reader-owned cleanup; avoid `t.Fatal`/`Goexit` inside a before-close hook before the first close attempt. Recovery must use the retained original owner and its protection witness, and remain a separate result.

6. **Check both diagnostics and the actual effect gate.** Test ordinary missing, missing plus failed cleanup, native primary read failure plus each cleanup failure, cancellation, nil primary Cause, and two equal native close errors. Assert `errors.As` still finds the outer typed error/native cause, ordinary `errors.Is` diagnostics remain available, and mixed absence cannot reach the compensation create effect. `errors.As` returns one matching cause; it is not an oracle that all failed owners were retained.

7. **Keep platform scope narrow.** A private helper referenced from the common error file must not depend on Windows-only owner types. No unrelated POSIX behavior, public schema, caller rewrite, or general resource framework is needed. Keep test receivers invocation-local rather than resetting the production receiver.

## 4. Limits and next step

No production patch currently exists in this packet. No Go compilation, native protected-handle test, concurrency execution, Windows metadata failure, or full caller census was performed by this reviewer. No quantitative performance claim follows from this review.

Proceed with the small frozen implementation patch and the proposed focused tests, then review that actual diff and run the parent-owned Windows acceptance. The historical v6 measurements, real original-file metadata failures, Go/Rust stop and close contracts, whole-tree compatibility, and external PR review remain outside this decision.
