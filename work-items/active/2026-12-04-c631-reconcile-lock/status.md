# C631 reconcile lock quickfix

Status: two-file correction implemented; focused verification PASS and independent review PASS. Both full mandatory Go commands and publication remain pending.
Scope: C and existing PR #631. A is handled separately; B belongs to the active acceptance session.
Base: b29ac10b120951454685d53f163e143d7b47d3fe.
Branch: work/c631-reconcile-lock-20261204-v1.

## Observable invariant

A reconcile request whose Serena repair reports SkippedIntentLock must return the typed retryable skip without blocking on the same intent lock in subsequent apply convergence. Existing drift reporting continues from the fresh on-disk snapshot. Preview remains read-only. Registry-lock and intent-lock fixtures keep their repair inputs unchanged.

Falsifiers: a timeout/reacquisition of the held lock, a changed repair input, a non-OK final frame, a missing typed outcome, or incorrect apply/preview audit events.

## Evidence and bounded correction

The existing C21 full run used this base and failed in TestReconcileIPC_SerenaRepairLockSkipsRemainOK: apply_registry_lock changed intent through unrelated builtin-route seeding; apply_intent_lock timed out in ConvergeGeneratedSupervisorImage after the bounded repair skip. C21 build/vet passed, but the full gate did not pass and its receiver retains custody with physical completion UNKNOWN. Preserve that source and evidence.

Reused the two-file correction already present in the independent B source: guard apply convergence for SkippedIntentLock, and scope the existing builtin-route-seeding test seam to the four-case lock regression. No new abstraction, API or fixture wrapper is required. This recovery note was created after the edit because the initial write found its parent directory absent; the initial checkout was verified clean at the base above.

## Verification and next action

Run the existing four-case root in ordinary and test_state_path_env modes with separate C output, profile, temporary files and build cache. Review the written delta independently. Inspect original-command exit, native closure, no skips and unchanged source pins. Then commit through normal hooks, prepare the corrected source for both full mandatory Go commands, and publish only after their successful results through the selected Orchestrarium publication gate. Preserve previous failures and unchecked installed/Linux/ARM64 scope.

## Focused receiving, 2026-12-04

Both ordinary and test_state_path_env executions of TestReconcileIPC_SerenaRepairLockSkipsRemainOK passed: four subcases and their parent in each mode, no failures or skips. All five original commands returned zero, completed quiescence, joined their output readers and did not time out. The original controller returned zero, was reaped and closed both capture handles. The runner verified 2,675 source/tool input pins before and after each step; gofmt produced no changed-file names and diff --check passed.

Focused receipt SHA-256: 97eb8cabf3a259be81d876fcfac19261e4e84721b7ee87d742ef96f222e953d9.
Independent non-author review found no correctness, compatibility, scope or cleanup issues in the written two-file delta. This result is limited to the lock regression and does not replace either full mandatory Go command.
