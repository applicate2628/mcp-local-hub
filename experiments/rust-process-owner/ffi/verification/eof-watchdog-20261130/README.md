# GT3: bounded receipt of pipe EOF and endpoint cleanup

This packet addresses GT3 from the [a217 Go test review](../stdio-consumer-2026-11-26/continuation-363b/full-a217-review/go-tests-review.md). The change is confined to the two pipe end-of-file (EOF) tests and their test-owned reader helper in [stdio_windows_test.go](../../go/stdio_windows_test.go). Base commit: `b5526b62d50a58eeece1075c1dfcbcee9234c2da`.

The final helper keeps one original reader, one endpoint-close attempt and fixed receipt deadlines. An expired deadline remains a failure when the original operation later finishes. The production Go bridge, Rust library and native child are unchanged. This is a focused test-watchdog qualification; old v6 originals, historical runner timing, and general Go/Rust exit-code compatibility remain outside this acceptance.

## Contents

1. [Defect and contract](#1-defect-and-contract)
2. [Controlled evidence](#2-controlled-evidence)
3. [Ordinary native checks and applicability](#3-ordinary-native-checks-and-applicability)
4. [Original evidence and artifact reuse](#4-original-evidence-and-artifact-reuse)
5. [Source revisions and retained failures](#5-source-revisions-and-retained-failures)
6. [Review and limits](#6-review-and-limits)
7. [Packet files](#7-packet-files)

## 1. Defect and contract

The base tests had a three-second EOF timer, but its timeout arm called the endpoint's synchronous `Close()` and then waited on a bare `<-done`. Either operation could keep that arm from returning. The installed, hash-pinned Go implementation confirms a relevant blocking point: Windows `internal/poll.FD.Close` cancels pending I/O, drops its reference, and waits on a semaphore for final destruction. A timer surrounding the earlier read does not bound that later wait. [Table 1](#table-1-helper-contract) defines the replacement.

### Table 1. Helper contract

| Operation | Implemented behavior |
| --- | --- |
| Reader | One buffered result channel receives the original read's result. The reader is never replaced with a synthetic successful result. |
| Work deadline | Each test uses one `await` invocation, which sets its absolute receipt deadline; repeated `await` is outside this helper's exercised contract. A result is successful only when received before that deadline. The code checks the time after selecting a ready read result as well as after selecting the timer. |
| Close | One asynchronous call closes the same owned endpoint. Its original result remains in a separate buffered channel. Re-entering cleanup never issues another close. |
| Cleanup deadline | One absolute deadline is set with the first close attempt. Re-entering cleanup does not extend it. Timeout remains sticky even if both original result channels are already ready when cleanup is entered again. |
| Errors | The work-timeout error is retained independently of the read and close errors; `errors.Join` preserves the applicable failures. Cleanup reports whether the reader and closer were actually received. |
| Ownership boundary | Incomplete cleanup is a test failure. The retained native owner of the test process is the final containment backstop. Local timeout reporting does not prove that a stalled kernel operation physically completed. |

The ordinary EOF paths retain their existing three-second work budget and use a three-second cleanup budget. Cleanup registration removes the old independent synchronous close of the reader endpoint. The same helper owns both the normal cleanup and timeout cleanup, so a test failure cannot introduce a second close attempt.

These are **receipt-time** deadlines. The helper does not record the exact instant at which the kernel finished an operation. An earlier physical completion whose result is observed after the deadline is conservatively late. Conversely, a later cleanup call does not change an already timely, fully received result.

## 2. Controlled evidence

The exact final oracle is [oracle.go.txt](oracle.go.txt). It is an overlay-only qualification input, not an additional default test root. [control-mutations.json](control-mutations.json) binds each source replacement to its full-file hashes and records the actual replacement text. It also verifies that the first oracle is the exact prefix of the final oracle before the appended ready-both control, normalized to one terminal newline.

### Table 2. Controlled observations

| Control | Counterfactual actually executed | Observed counterfactual | Final helper |
| --- | --- | --- | --- |
| Original reader completion held | First-repair scaffolding with only `await` changed to the original synchronous close, then bare-receive order | Failed; returned only after the external gate released the original reader | Returned a local timeout before release; later received the same original reader and closer |
| Original close held | Same old-order replacement | Failed; returned only after the external gate allowed the original close | Returned a local timeout before release; exactly one close attempt |
| Late EOF and late errors | Positive controls, available after close starts | First repair passed these controls; they did not cover simultaneous readiness | Both final controls passed; timeout and secondary errors remained visible |
| Read and timer both ready | Final scaffolding with the exact first-repair `await` and cleanup bodies restored | 31 of 64 iterations incorrectly accepted the late read as success | 0 of 64 late successes |
| Reader and closer ready after cleanup deadline | Same first-repair bodies, with an already expired cleanup deadline | Accepted cleanup as success and left its timeout flag false | Received both physical results, retained the cleanup timeout, left the deadline unchanged and made no new close attempt |

The two counterfactual commands exited with actual Go exit code **1** and `command_success=false`. Their outer receipts say PASS because the unchanged native runner successfully received the expected failure and closed its original process and capture resources. That outer status does not change the failing test result.

The first counterfactual is **not the pristine whole old head**: it uses the first-repair scaffolding with the old wait order. The second is **not the pristine whole first-repair package**: it uses final scaffolding with the exact first-repair receiving bodies; final diagnostic fields are unused by those restored bodies. The original failures remain separately pinned.

The held controls use real owned Go pipe endpoints and a test-controlled gate around result delivery or close entry. They do not induce a spontaneous kernel close failure. The ready-both controls use constructed result channels. Timer selection is intentionally nondeterministic: 31 is the observation from this run, not a required distribution. The cleanup ready-pair check is deterministic. This campaign sets `GODEBUG=asynctimerchan=0` and checks it in the oracle.

## 3. Ordinary native checks and applicability

All Go commands used Windows/amd64/cgo, `-race -count=1 -timeout=30s -p=1 -parallel=1`. There were no skipped test records and no race diagnostic in the received output.

### Table 3. Ordinary native results

| Executed source revision | Checks | Result and applicability |
| --- | --- | --- |
| Final V3 | `TestStdioPipeEOFHasNoHiddenParentWriter`; `TestStdioGoPipesCarryBinaryInputAndReachEOF` | Both PASS. These are the two actual changed call sites, using the reused native DLL and child. Binary byte comparisons and EOF observations remain in the tests. |
| First repair V1 | The same two EOF roots plus five existing I/O lifecycle roots | All seven PASS. The two EOF results are superseded for final-source acceptance by V3 above. |
| First repair V1; relevant source unchanged through V3 | Observer cancellation with blocked writer; resuming drain without stop; root exit while descendant retains output; unread final bytes after native settlement; endpoint interruption without stopping the child | All five PASS on V1. Their test/helper source and production code match final V3 byte-for-byte. This is mapped evidence from the V1 package, not a claim that the whole final package reran these five roots. |

The existing lifecycle tests distinguish root exit from pipe EOF, preserve root exit 7 while a descendant is stopped with 89, and exercise explicit stop values 88 and 90 in their own cases. They support those concrete fixture semantics. They do not establish universal equivalence of Go process errors, Rust exit codes, all stop causes, or historical old v6 behavior.

V3 controlled execution contains three passing test roots and four passing subtests. V3 ordinary execution contains two passing test roots. The earlier V1 controlled execution and seven ordinary roots remain identified as V1. No full compatibility suite was added.

## 4. Original evidence and artifact reuse

[qualification.json](qualification.json) records all four original runtime receipt pins, config pins, outer-controller receiving pins, actual exit codes, test records and the byte count/SHA-256 of every captured stream. The data-only [receive-originals.py](receive-originals.py) checks 18 commands and 36 streams against the original native records: process reaping, active-job zero, handle closure, reader joins, EOF, capture closure, raw lengths and SHA-256, fixed input maps, and the two actual failed exits. It executes no tests or subprocesses and does not reconstruct receipts.

The first revision's source is checked against its retained original file, rather than compared to the changed current worktree. The verifier also checks 27 Go/header inputs per revision, 14 Rust sources, the two reused native artifacts, four controlled files per revision and five toolchain files.

The native artifacts were reused from the already accepted C scope after exact Rust-source and artifact comparison:

- `owner_child.exe`: 271,872 bytes, SHA-256 `9f8d05dda305af52d8fdeb20e176c40d024fa8bdc3ce4b531b881eb1904c51bb`.
- `mcphub_owner_ffi_spike.dll`: 158,720 bytes, SHA-256 `82a04616b2bee14c0fcdb02dd4d4b4a6d795e502003dc58e0de899f1cf47d6cd`.

No Rust rebuild, installed-system operation, B-held input reuse, new environment, or old v6 runtime was needed. Machine paths and private raw logs remain in the retained native evidence; this packet contains portable projections and cryptographic bindings.

## 5. Source revisions and retained failures

V1 fixed the synchronous-close and bare-receive wait order, and passed the original four controls and seven ordinary roots. Review then found the simultaneous-readiness hole. Its late-EOF/late-error checks did not cover that condition.

V2 made the work deadline strict. Before a functional run, the analogous cleanup receipt boundary was identified and corrected in V3. V2 therefore has a source freeze but no functional acceptance claim.

One V2 preparation attempt failed an exact replacement-count precondition because of the preparation script's pattern spelling. It stopped before any source write. That failed receipt and stderr are preserved, with the corrected preparation recorded separately. It is a preparation failure, not a failing Go runtime test and not a hidden retry of an accepted result.

The base, V1, V2, V3 source hashes, both patches and retained negative receipts are listed in qualification data. [first-repair.patch](first-repair.patch) preserves the exact earlier source delta; [source-delta.patch](source-delta.patch) is the final delta against the base commit.

The published patch files use zero-context unified format. Their original full-context bytes remain preserved and pinned separately in qualification.json.publication_format. Each published projection was applied as data to the exact base source and reproduced its pinned V1 or V3 target bytes. The first staged whitespace check rejected context indentation inside the full patch evidence files; that exit-2 refusal is retained. The unchanged check is repeated on the corrected representations; no source code, runtime result or check policy was changed.

## 6. Review and limits

Author source and original-data review is complete. Root independently read the final source patch, final oracle, data-only verifier, all four original runtime receipts, four outer-controller receiving records and six functional stdout files, and checked the relevant native closure and failure fields. No additional defect was identified within this scope. That review is a direct source-and-record review, with no separate native review receipt. Root also independently read the public README, qualification and control-mutation projection. The public projection is accepted for this scoped change; the review record preserves the actual method and has no separate native review receipt.

This closes the identified GT3 wait-order and receiving-deadline defect in these two test call sites. The existing `beginOwnedIO` helper was inspected but not changed; its inline-close behavior is outside this patch. No broader claim about every helper's bounded cleanup is made. A local deadline cannot guarantee prompt scheduling or termination of an uncooperative native operation. The original native test-process owner and explicit incomplete-cleanup failure remain required.

Exact old v6 originals and the historical QPC/zero-exit questions remain unresolved. This evidence is newly observed, separately named qualification, not recovered old evidence or an experimental production DLL fix.

## 7. Packet files

- [qualification.json](qualification.json): source/artifact bindings, original receipt and capture projections, applicability, review status and preserved failures.
- [control-mutations.json](control-mutations.json): exact source regions used for both counterfactuals and the oracle-prefix derivation.
- [oracle.go.txt](oracle.go.txt): exact final, formatted overlay oracle.
- [receive-originals.py](receive-originals.py): exact executed data-only original-receiving verifier.
- [source-delta.patch](source-delta.patch) and [first-repair.patch](first-repair.patch): final and historical V1 deltas against the same base.
- [manifest.json](manifest.json): byte counts, SHA-256 and Git blob identifiers for the changed test source and packet members, excluding the manifest itself.
