# C9 source and functional A successor

## Contents

1. [Identity and applicability](#1-identity-and-applicability)
2. [Changes and native evidence](#2-changes-and-native-evidence)
3. [Reconstruction](#3-reconstruction)
4. [Qualification limits](#4-qualification-limits)
5. [Sources](#5-sources)

## 1. Identity and applicability

This packet extends the existing composed Source capsule with its exact Source52-to-C9 delta and the small reservation diagnostic and GUI shutdown outcome successors. It preserves source and scoped evidence for the installed A work. The ordinary code tree of PR #664 is a different source; these patches belong to this reconstruction capsule.

Table 1. Exact source chain.

| Layer | Commit | Tree |
| --- | --- | --- |
| Existing Source52 snapshot | Original `52a2d9ef57b7c372b9fa149adf062ad7e503b22d`; local baseline `21b2d31c287768e2e1fce88208b7913ac1398799` | `51258ebd9ad3a654418b6ecb9163947734ef0314` |
| C9 | `c9e3be924f32a0e639ef0ac94234f9a586f0fa7a` | `5fdf526a8b89008624efadfd0f98287d5045398d` |
| Reservation diagnostic | `f7419bb6a1176684947883e71e9306d96f276abe` | `4a86519ecdd24218117a6e75ef4c82fc55a6fa40` |
| GUI shutdown outcome | `7e58395e16d5c1bc450044b8476558be1fdba5f9` | `5f220361273218cb380bed75f485c97042171c5d` |

The local baseline has the exact Source52 tree and its actual public parent `2bfc4a7bb6bc61db1f7de713368b6db1916fc334`. It is a separate commit; the original Source52 commit's history was not recreated. The raw commit files retain actual Git metadata without fabricated author, committer, date or parent values.

## 2. Changes and native evidence

The [Source52-to-C9 patch](source52-to-c9.patch) contains the eight A paths accepted in the existing complete source materialization. It is retained once as the 49,750-byte zero-context delta; the full 111,712,871-byte checkout is not duplicated here.

The [diagnostic patch](c9-to-diagnostic.patch) changes one production expression in `internal/cli/windows_product_aggregate_qualification_windows.go`. The existing ordinary error projection receives the typed reservation error and its cleanup result at the reservation owner. Original causes, `errors.Is/As`, namespace ownership and absence checks remain part of the same path.

The existing `TestPriorAggregateNativeReservationAndVacancy` now checks the typed reservation step, its original cause and the returned diagnostic while preserving the original token bytes and native identity. Applied alone to C9, that added oracle failed on the missing diagnostic. Applied with the production expression, it passed, including the existing original-child boundary subtest. Three original commands and six readers closed; no test was skipped. This qualifies the exact two-file overlay, not unrelated source behavior.

The subsequent ordinary Git materialization applied the original full-index diagnostic patch to C9, received the exact two staged blobs and resulting tree, created the normal private commit, and read back its raw commit and clean source. All 17 original commands and 34 readers closed with controller exit 0. The earlier preparation-only failure is preserved separately in [source.json](source.json).

The [GUI shutdown patch](diagnostic-to-gui-shutdown.patch) carries the existing ordinary Hub shutdown result through the GUI Server's terminal return. The existing once-only shutdown barrier caches that result. Normal cancellation, an HTTP server-closed result and an actual listener error all retain the Hub cleanup result; the listener-error path also retains the existing GUI drain result. The public void restart callback keeps its signature, and the strict original-retirement path is unchanged.

Its new test uses a real ordinary Hub in the existing isolated Supervisor fixture. With original C9 production, the clean case passed and the three cleanup-error cases failed because Server discarded the error. With the candidate, all four selected test roots and six subtests passed with no SKIP. The test also exercises the supported new ordinary generation and its owned shutdown, retaining the persistent endpoint identity and checking that the new token is removed. Four original commands and eight readers closed.

The separate three-file integration then created the final commit in Table 1 through normal Git staging and commit. All 17 commands and 34 readers closed. The first GUI fixture failure is retained separately; it is not counted as the desired negative control. These independent native scopes are recorded in [source.json](source.json).

The [ordinary build appendix](BUILD.md) binds the complete final source to the actual Windows launcher/Product pair and staged runtime. Its unchanged builder completed with five original commands and ten readers closed. [build-output.json](build-output.json) retains the original output binding, including its original identity and entry-set result lines. Installed acceptance remains separate.

## 3. Reconstruction

First reproduce the exact Source52 index through the [existing source reconstruction](../text-source-reconstruction-363b/README.md) and [Source52 capsule](../source52-363b/README.md). Verify the first tree in Table 1.

In an isolated index for that exact tree, check and apply `source52-to-c9.patch` with `git apply --cached --check --unidiff-zero` and `git apply --cached --unidiff-zero`. The resulting `git write-tree` must equal C9's tree in Table 1. Check and apply `c9-to-diagnostic.patch` in the same way; the resulting tree must equal the diagnostic successor tree. Finally check and apply `diagnostic-to-gui-shutdown.patch`; its resulting tree must be `5f220361273218cb380bed75f485c97042171c5d`. The explicit full-index before and after blob identifiers and SHA-256 file pins are retained in [source.json](source.json).

The public patch representations were regenerated from the exact adjacent commit pairs in Table 1 with `git diff --full-index --binary --no-renames --unified=0`. They have no surrounding context lines, so `--unidiff-zero` is required. Apply them only to the exact before tree; the recorded full-index blob identifiers and resulting tree checks remain mandatory. One native replay through an isolated index reproduced all three trees exactly, with 26 original commands and 52 readers closed. The original source index and worktree remained unchanged. [source.json](source.json) records the replay receipt and the unchanged local context-bearing originals. This representation change does not alter the source or extend behavioral acceptance.

To preserve the exact commit objects, `git hash-object -t commit` over each raw commit must reproduce its recorded commit identifier. Writing those objects is optional for tree reconstruction. No private target commit is required as a read-tree input, and no older missing history is inferred.

Git commit/tree/blob identifiers here use the repository's SHA-1 object format. SHA-256 pins bind exported file bytes; the two hash domains have different purposes.

## 4. Qualification limits

The diagnostic does not establish the exact reservation phase of the earlier failed installed A01 attempt. It does not authorize token deletion or convert a vacant port into an owned aggregate absence receipt.

Whole standard tests, tagged API/CLI tests, the installed lifecycle, the next A01 attempt and release readiness remain unaccepted. The exact GUI shutdown candidate has its targeted overlay qualification and source integration received. Root also accepted the final 3,873-file source snapshot and the ordinary Windows Product build described in [BUILD.md](BUILD.md). The new source epoch is `a9bdbfa05b1a3daef19271918e3226bcb5062cd5090d33fd8379dc98e579f3bd`; the old C9 epoch was not reused.

This capsule preserves the existing Source52 runtime FAIL and historical HELD evidence. It does not transfer their closure or results to this successor. Native receipt hashes and applicability are recorded explicitly in [source.json](source.json).

## 5. Sources

1. [Existing complete composed source capsule](../README.md).
2. [Exact Source52 source and limitations](../source52-363b/README.md).
3. [Complete text source reconstruction](../text-source-reconstruction-363b/README.md).
4. [Source chain, before/after bytes and scoped original receipts](source.json).
5. [Exact Source52-to-C9 delta](source52-to-c9.patch), [diagnostic delta](c9-to-diagnostic.patch), [GUI shutdown delta](diagnostic-to-gui-shutdown.patch).
6. [Actual Source52 baseline commit](commit-source52-baseline.raw), [C9 commit](commit-c9.raw), [diagnostic commit](commit-diagnostic.raw), [GUI shutdown commit](commit-gui-shutdown.raw).

7. [Ordinary build evidence and scope](BUILD.md), [unchanged original output binding](build-output.json).
