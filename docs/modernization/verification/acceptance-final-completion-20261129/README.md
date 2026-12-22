# Acceptance completion evidence — 29 November 2026

**Exact Source12 is published and the selected fixture tests pass. Full acceptance remains incomplete.**

The current code commit is `ac5fc23b75963c1b5a28294cbda5bdb90db8d893`, tree `150e7f079b0133d9436f8bc03f4256b3be1ef195`, with sole parent `a81628ec65cd2d1946ff00dd6cd2b44725166a70`. Independent receiving verified 4,891 tracked files and 225,267,918 source bytes: four reviewed test-file changes and 4,887 unchanged files. Both mandatory full commands are **NOT_RUN_ON_THIS_COMMIT**. The earlier full r11 remains **FAIL/UNKNOWN**.

This directory preserves accepted source/control metadata, permitted closed captures and static preparation history. Its name identifies the completion evidence stream; it is not a statement that the remaining acceptance work passed.

## Contents

1. [Source and publication](#source-and-publication)
2. [Tests and remaining acceptance](#tests-and-remaining-acceptance)
3. [Historical scope](#historical-scope)
4. [Inventory and byte identity](#inventory-and-byte-identity)
5. [Typed acquisition gates](#typed-acquisition-gates)
6. [Transparent representation and reconstruction](#transparent-representation-and-reconstruction)
7. [Resources and cleanup](#resources-and-cleanup)
8. [Package boundary and receiving](#package-boundary-and-receiving)

## Source and publication

Table 1. Current Source12 proof.

| Property | Accepted result |
|---|---|
| Code PR | Existing PR666 |
| Commit | `ac5fc23b75963c1b5a28294cbda5bdb90db8d893` |
| Tree | `150e7f079b0133d9436f8bc03f4256b3be1ef195` |
| Sole parent | `a81628ec65cd2d1946ff00dd6cd2b44725166a70` |
| Tracked files | 4,891 |
| Total source bytes | 225,267,918 |
| Changed files | Four API test files |
| Unchanged files | 4,887 |
| Production-file changes | None |
| Full commands on this commit | NOT_RUN |

Commit25 passed its original native closure and independent semantic receiving: 14 commands, 28 captures, 13 input maps and all 4,891 index rows. Push19 passed through the unchanged native publication gate: 10 commands, 20 captures, one selected commit, eight objects and four blobs totaling 84,983 bytes. Its separate public readback verified the remote commit/tree, parent, PR head and exact four public file bodies. A snapshot that still says public readback pending is preserved as its original pre-readback state.

The Source freezer was reviewed as DATA source, bound to the accepted committed code, and executed once. Its synchronous original child returned 0. Independent receiving compared the SHA-256 source map, Git blob map, full index, public code and baseline. Its 4 accepted outputs preserve complete metadata for every tracked file. The evidence author did not traverse or copy working Source payloads.

Useful original roles in `source-bindings.json` are:

- `source12/commit25/scoped-root-acceptance.json`
- `source12/push19/scoped-root-acceptance.json`
- `source12/publication/public-readback.json`
- `source12/final-binding/root-source-final-freeze.json`
- `source12/final-binding/source-final-input-sha256.json`
- `source12/final-binding/source-final-git-map.json`
- `source12/final-binding/source-final-index.txt`
- `source12/final-binding/root-source-acceptance.json`

These are logical reconstruction roles. The actual published files are content-addressed payloads recorded by the bindings; the logical role names are not literal subdirectories in this package.

## Tests and remaining acceptance

Table 2. Accepted outcomes remain limited to their actual scope.

| Event | Actual result and limit |
|---|---|
| Producer7 | Original preparation PASS/CLOSED, 12 commands/24 command captures; later consumers do not inherit closure or full qualification |
| Full r11 | FAIL/UNKNOWN; default test exit 1; tagged full NOT_RUN; retained custody prevents a whole-run closure claim |
| Scoped r11 API receiving | Original API FAIL/CLOSED, DATA receiving PASS, exactly 10 permitted captures; no whole-run, CLI, Source or cache release |
| Stage61 | FAIL/CLOSED setup failure, 22 of 29 commands, 44 captures; selected focused tests did not run |
| Stage62 | FAIL/CLOSED, 3 of 12 commands, 6 captures; selected default roots 7 PASS + 1  FAIL; tagged NOT_RUN |
| Stage63 | PASS/CLOSED, 15 commands/30 captures; exactly 8 default and 8 tagged focused API roots pass |
| ACK decision candidate | Nine isolated decision cases PASS; candidate not applied to runtime and r11 cause not proved |
| Module-cache copy | COPIED/CLOSED metadata for 3,778 files/105,167,881 bytes; no full qualification transfer |
| Expected negative | NOT_BOUND/NOT_RUN; requires separately accepted full commands |

Stage63 independently received the exact four final postimages, 14 input maps with 16 observed inputs each, the sole authorized two-file apply transition, clean formatting/whitespace and unchanged precommit HEAD/index. The combined four-file diff was checked against the exact public parent. The two corrected install-planning tests, including the default-scope and global-daemonless cases, are planning tests. **They are not the two mandatory canonical environment-control checks.**

The fixed general native audit field `tests_executed=false` states that the DATA receiver itself ran no tests. Stage63's separate semantic acceptance explicitly verifies the original native focused tests. Preserve both records with their respective meanings.

The mandatory full commands remain unchanged:

```bash
go build ./... && go vet ./... && go test -count=1 -timeout 5m ./...
go test -tags=test_state_path_env -count=1 -timeout 5m ./internal/api/ ./internal/cli/
```

The complete 44 mandatory observations, 22 per mode, remain unqualified on the current commit. This includes the 14 migration and 2 canonical environment-control checks for each mode and the agreed stderr scenarios within the full acceptance contract. No focused result, Source map, successful build, cache copy or publication outcome substitutes for either full command.

The frozen materializer writes the legacy field:

```json
"primary_full_results": "NOT_RECEIVED_IN_THIS_PREPARATION_PACKET"
```

That field has a narrow preparation-packet meaning. It does not erase the already known r11 FAIL/UNKNOWN, does not assert that no earlier full run occurred, and does not promote focused PASS to full PASS. Current acceptance is stated here and in the separate reviewed publication-time receiving/resource record.

## Historical scope

The recovered 717CLI aggregate is712 PASS/5 SKIP in its historical scope. It is not a current complete full run. Exact recovered commit identities remain:

- `33eaf8af8fc46cb231f48c70f4775922393245b1`
- `06f77b3856e43ec5e8e3736123aedb896ae58817`

Their existing `historical-cli717-recovery-20261128` and `recovered-cli-commits-20261128` packages are retained separately; their payloads are not copied again here. The older full-v8 UNKNOWN remains a separate historical result. Earlier r7/r8/r9/r10 and producer4 restrictions, failed attempts and unresolved historical negative argv remain unchanged. The original r11 API result remains FAIL/CLOSED within its scoped receiving; the entire r11 remains FAIL/UNKNOWN.

An original RDC session follow-up of NoSession is not closure proof. Where relevant, this package preserves it separately from the original process object, synchronous child return, native/stream closure and independent DATA receiving.

## Inventory and byte identity

Table 3. Frozen logical composition before materialization.

| Item | Count or bytes |
|---|---:|
| Logical evidence rows | 516 |
| Logical original bytes | 51,382,456 |
| Exact existing public references | 159 |
| New logical materializer input rows | 357 |
| New logical input bytes | 45,700,487 |
| Distinct new original fingerprints | 333 |
| Internal duplicate logical rows | 24 |
| Mandatory typed gates | 59 |
| Explicit private input roles | 38 |
| Expected reconstructed originals, including the materializer inventory | 358 |

The actual materialized manifest determines the final physical file count and published byte total. These must not be inferred from the distinct-original count because publication suffixes and transparent templates are separately bound.

All159 public references retain the existing exact source-binding-reference contract against docs commit `80660ea427128f8fff07ccf8fed51d40d6b7f639`. The chain is 68 references from the restored base, 59 more from the stage63 continuation and 32 more from commit25/push19. The four candidate postimages remain in the materialized composition even though the same bytes are now independently verified in public code. No new code-file overlay or reconstruction type was introduced.

Reference equality is content equality only. It transfers no producer, Source, cache, test or closure qualification. Empty and repeated captures remain distinct logical rows. Each new original retains its size, SHA, source path, typed gate and authoring scope; identical physical payloads may be stored once.

The two exact JSON inputs to the accepted85-row static review are preserved as lineage originals. Other intermediate working dumps are represented by their retained rows, pins, scope and statuses instead of duplicated wholesale. Candidate NOT_EXECUTED/NOT_BOUND snapshots are not rewritten after later successful execution.

## Typed acquisition gates

All59 listed gates are mandatory and must be checked before any future original acquisition. A gate matches the exact control-file SHA and exact JSON value types/values for the selected top-level fields. Selected nested arrays and objects compare in full. The original-controller gates remain mandatory even when no row points to them directly; native capture rows also rely on these original return/reaping/handle-close predicates.

The scope is explicit:

- Static gates admit only enumerated immutable DATA or source files, with exact pins. They grant no execution.
- Native audit and original-controller gates admit only the exact closed command captures and controls.
- The r11 control snapshot admits only named JSON controls. It grants no raw stream, Source, cache, image or new-wait authority.
- The scoped API receiving admits its exact ten captures only.
- Source receiving admits the four output metadata files and accepted proof records; Source payload and installed/compiled binaries are excluded.
- The new cleanup review admits exactly the plan, mover source and static review record. Its 989 movable payload files are not evidence inputs. Its static acceptance does not assert that movement or the later postcheck completed.

No native scanner, publication gate, custody predicate, budget or required command was changed by evidence preparation. No Source/cache/image traversal, PID probing, new waits, imports or native execution was performed by the evidence author.

## Transparent representation and reconstruction

Original bytes are either stored exactly or represented by reversible explicit role substitutions. Each source-binding row records original and published bytes/SHA, the exact marker, role, transform and occurrence count. Substitution uses the unchanged materializer's longest-first literal rules. Every inverse must restore the original fingerprint exactly.

The 38 private input values are excluded from the public originals. Public definitions contain descriptions, UTF-8 lengths, hashes and exact source scope only. The frozen predecessor inputs remain unchanged. Revision 2 renames only the approved-work-area role to `completion_work_area`, retaining its exact 14-byte value and the same replacement path bytes; in that revision, the other 32 predecessor key/value pairs were unchanged. This avoids a service-marker collision in an existing lineage original without modifying that original. The five roles added in revision 2 represent two complete synthetic launcher filenames, two entire quoted Go diagnostic format strings and one entire encoded Python match clause. There is no broad drive-prefix, printf, regex or variable/colon exemption. These representations grant no host, filesystem or runtime authority.

Representation approval grants no filesystem or runtime authority. The current R runtime placement proposal is optional and awaits a user decision. Previously permitted trash use is separate. Source, Product and durable results remain in the D workspace; installed tools stay at their existing C/E/Q locations. Volume type/capacity observations do not prove RAM backing, performance or reboot persistence. No literal machine paths are needed in this README; exact proposal metadata is preserved through the bindings.

The first completion materialization attempt was received as **FAIL before output creation**. Its unchanged classifier found a synthetic launcher path while checking an original control file. A separate DATA diagnostic then verified all 59 gates and all 357 input pins plus the inventory: it identified 31 exact unmatched occurrences and one existing lineage-marker collision. The five new complete literals cover those occurrences as 13 + 13 + 2 + 2 + 1; the key-only rename addresses the collision. That diagnostic coverage was followed by the separately received second materialization described below. The failed inventory and its six-file candidate remain preserved unchanged through separate receiving records.

The **second materialization passed**: 340 published files / 49,138,167 bytes and 358 originals / 46,680,929 bytes. A separate independent DATA verifier accepted all actual published bytes and exact inverse fingerprints. That verifier had not executed the renderer. The later original unchanged renderer **failed before creating reconstructed output**, reporting an unreconstructed preservation marker. The byte-review PASS and actual renderer FAIL are separate results; neither is substituted for the other.

A root diagnostic checked all 358 exact inverses against 46 global service markers and found exactly one collision in the preserved static-85 lineage. **Revision 3 renames only `native_user_profile` to `completion_native_user_profile`**, retaining the same exact 14-byte value and leaving the other 37 key/value pairs unchanged. No new literal value or general exception is added. The materializer, renderer algorithm, classifier and acquisition gates remain unchanged. The earlier materialized packet remains intact; revision 3 selects a fresh output directory and is a new original DATA attempt. Its actual materialization and renderer outcomes must be recorded separately after execution.

`representation_revision` in the materializer inventory contains the exact predecessor role definitions, private-input fingerprint, public README, prior output and prior representation revision. Its explicit inverse restores revision 2 inventory and README byte for byte; the retained earlier inverse then restores revision 1. The 516 logical rows, 357 input rows, 159 public references and 59 typed gates are unchanged. No new payload is admitted by this representation correction.

The materializer validates the exact full input role-key set. The reconstruction script instead requires **only the actually used subset** emitted in `source-bindings.json`; do not assume that all 38 keys should be passed to it. Supply exact operator values matching the published fingerprints.

For example, after verifying the manifest and bindings and preparing that exact used subset:

```bash
python reconstruct_sources.py --roles-json operator-used-roles.json --output new-restored-directory
```

Use a fresh absent directory in the approved workspace. Reconstruction validates every original before creating outputs, writes only new files and creates its own `reconstruction-receipt.json`. It executes none of the restored scripts. Existing public references are reconstructed separately from their pinned package bindings; their bytes and original fingerprints must match before use.

The selected materializer remains `882ff10082583b99c46d276ccec56f329509d288bbd6cefcd48e3db8641578d3`. The reviewed renderer source is the already published 7555-byte script with SHA `caba50b70096244f86345d06ef2fda4cff6b87ef9532018ec9eba5d2b06a9b7b`. Materialization changes only its single bindings-SHA assignment for this package.

## Resources and cleanup

Source11/r11 and consumer-related producer7 resources remain HELD where original custody is unresolved. Earlier held scopes are unchanged. The current Source12 working copy, installed tools, Products, compiled helpers, caches, common Git storage and shared worktrees are outside the evidence author's cleanup authority.

Previously accepted reconstruction and published-copy moves are preserved with their own exact scopes. The new four-directory cleanup plan covers989 disposable DATA-copy files/99,035,746 bytes: 435published packet files, 552 reconstructed originals and 2reconstruction receipts. Its static plan/mover review requires actual exact-set/hash preflight before the first move. A later actual move receipt and independent postcheck belong to direct receiving records; the static gate's `new_move_executed=false` snapshot is retained unchanged. No permanent deletion or trash emptying is claimed.

The author confirmed no acquisition row, gate path or selected renderer dependency under those four old local packet/reconstruction roots. The renderer uses the public DOCS counterpart and original evidence inputs remain in place. This dependency check is not a global PID or liveness claim.

## Package boundary and receiving

The frozen input boundary ends with accepted code publication, Source12 freeze, their cumulative root actions, and the explicitly admitted static cleanup plan/mover/review. Later report preparation, actual cleanup, materialization, independent reconstruction and Docs-publication outcomes are supplied as direct receiving records or final PR proof, not silently added to this input inventory.

The public-facing resource record is supplied separately as `acceptance-final-completion-receiving-20261129/resource-state.json`. Current Source and focused/publication success must remain distinguishable from outstanding full and negative acceptance. This package does not merge either PR, change foreign report sections, force-push, reclassify historical failures or authorize a new runtime environment.

