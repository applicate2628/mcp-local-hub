# Final recovery control and candidate tail

This is a bounded DATA preservation packet. Its last native event is **push14**. It keeps the original FAIL/UNKNOWN and failed-publication records alongside later CLOSED native events. It grants no full-test qualification, cache handoff, permission to inspect held payloads, or permission to release an original owner.

## Contents

- [Recorded states and scope](#recorded-states-and-scope)
- [Eight closed native events](#eight-closed-native-events)
- [Frozen candidates and known blocker](#frozen-candidates-and-known-blocker)
- [Exact reconstruction and roles](#exact-reconstruction-and-roles)
- [Boundary and retention](#boundary-and-retention)

## Recorded states and scope

The historical r8 attempt used Source `b8c9db8452e1c7ea7aef4e92b05b5efe3e3e623f`, tree `f59cdd6c253bce93082fff77044c664c41fc1eca`, 4891 files. The CLI original root exited 2 after approximately 300.18 seconds. Its original native/IO work finished, but all seven required escaped-cleanup observations were zero; sinks and path pins remained retained. The recorded qualification is **UNKNOWN**, with physical completion and capture access false.

Only six original control JSON files are included: started, completed, request, response, abandoned and foreground result. The previously frozen point-in-time observation binds their exact hashes. This packet contains no r8 raw stdout/stderr, Source, cache, test image, PID probe, reopened handle or cleanup action. It does not identify the test responsible for the five-minute exit. The whole invocation receipt is excluded: its reported hash alone is not an independently received whole-file copy.

The later source tuple is `a81628ec65cd2d1946ff00dd6cd2b44725166a70` / `a0e0ef6f94e5d10811c8761763e68c9ed5c94742` / 4891. Its native commit and publication observations are preserved below; they are not test results. Actual portable-freezer output and the next producer are outside this packet.

## Eight closed native events

| Event | Original native outcome | Independent observation | Commands / command captures |
| --- | --- | --- | --- |
| stage49 | PASS/CLOSED | PASS | 11 / 22 |
| commit19 | PASS/CLOSED | PASS | 5 / 10 |
| push13 | FAIL/CLOSED | FAIL | 2 / 4 |
| stage50 | PASS/CLOSED | DIAGNOSTIC_FINDINGS | 2 / 4 |
| stage51 | PASS/CLOSED | PASS | 8 / 16 |
| stage52 | PASS/CLOSED | PASS | 9 / 18 |
| commit20 | PASS/CLOSED | PASS | 6 / 12 |
| push14 | PASS/CLOSED | PASS | 4 / 8 |

Each event retains its exact config, execution, independent audit, original controller receiving, original outer, launch metadata and controller streams. All **47 commands and 94 command captures** remain associated with their original event. Before reading payload, the materializer retains the same gates and requires the exact independent physical-closure audit, original controller reaping and closed capture handles, original outer Wait/Dispose, and the exact execution's complete command-quiescence ledger. The 24 launch/controller files that lacked historical pins are first measured only behind these gates.

Push13 remains **FAIL/CLOSED**; the publication scan refused range coverage. Stage50's native route accepted its diagnostic exit, while the independent audit is **DIAGNOSTIC_FINDINGS**. Its seven findings remain recorded. Push14 is **PASS/CLOSED publication**, without any claim that the required full tests passed.

## Frozen candidates and known blocker

Seven immutable candidate groups are preserved with their original authoring statuses: producer-v4, runtime-v3, runtime-binder-v2, reconstructed-negative-v2, namespace-copy, foreground-progress and portable-prespawn. The prospective producer/runtime remain unbound in these snapshots. The portable fixture application and commit are separate native observations above; the old candidate's authoring status is not rewritten.

The runtime still requires both exact commands:

```text
go build ./... && go vet ./... && go test -count=1 -timeout 5m ./...
go test -tags=test_state_path_env -count=1 -timeout 5m ./internal/api/ ./internal/cli/
```

Its inventory retains 14 migration roots, two canonical roots, three agreed API stderr roots and three additional CLI stderr roots **in each mode**. Focused or preparation results do not satisfy this inventory. The future short-root operands are r9/o9; an old explanatory r8/o8 sentence in frozen producer-v4 is editorial history and supplies no runtime authority.

**Reconstructed-negative-v2 is NOT_EXECUTED and not usable.** Its actual caller hash is `98e23f91672bd3d9c55c969fe065c38b8c21687f0333aca348e32d36d721303c`, while the launcher at line13 and receiver at line18 retain `40c4ca6c837c5e8d180265fdb78ede732310d4aa90878884c747c105191c6968`. This concrete review blocker is preserved without altering those immutable files. The subsequent correction is outside this packet. The historical expected-refusal identity remains **UNRESOLVED**; the generic SHA refusal is a separately labelled proposal and cannot replace it.

The foreground extension adds future bounded frame-progress metadata only. It does not retrospectively parse the held r8 stream, weaken its seven cleanup counters, or change deadlines/owners. The namespace copy candidate keeps its original admission/closure conditions. Candidate files themselves are text data, not commands to execute.

## Exact reconstruction and roles

The corrected DATA materializer has SHA256 `882ff10082583b99c46d276ccec56f329509d288bbd6cefcd48e3db8641578d3`. Only its per-match lexical classifier differs from f37c; acquisition, closure, exact role reversal and the native publication scanner are unchanged. The v3 source delta, full before/after function, 46 expected adversarial cases and revision are included. The expected table remains its immutable authoring record; a subsequent independent root DATA check received all46 rows/79 concrete cases PASS with0 failures (receipt bcee871744e214ccd52791d0e738fd5dc3f6182d3be338b56a8adf88ad99d570). Its exact harness and receipt are included; they grant no native or full-run qualification.

The initial attempt remains **FAIL_BEFORE_OUTPUT** (original exit1 received). Its exact inventory b048570b285c944c05b88fa318655e4e02babd7d379254758b42a0a69a6f0914 and failure observation ef79a88a9cceb7ff0c8210aecc2035ac8a40d3a9fd218817f801f015480f0a9a are preserved as reconstructable originals. The complete portable-prespawn afterimage is deduplicated against its exact public Source counterpart; unique patch and diagnostic evidence remains. The initial failure proposed deduplication alone; later read-only diagnosis established additional lexical false positives, motivating the separately reviewed function change.

[Source bindings](source-bindings.json) map each original role to its exact original SHA256/size and its published payload. [Evidence](evidence.json) retains input gates and distinctions between original outcomes and DATA materialization. Reconstruct with `reconstruct_sources.py` and an explicitly supplied role JSON. Fifteen explicit roles have no embedded defaults. The additional diagnostic_unmatched_scheme_specimen role preserves the exact synthetic rejected URL suffix from table rows43/44 (lines58/59), 16bytes/SHA6f1cbbd7f1944a9acdc6f3b3c0ce6959322485e52283f166e8bcfd985ca244e2; this is transparent test DATA, not an exemption. The additional prespawn_canonical_windows_binary role preserves the exact pre-existing fixture operand at public Source line349; its 17-byte value is pinned by SHA256 3b418dbd178411003d9dff9a73c0cf238a57a37d296610c3b8d56ad1164d877a and is not a classifier exemption. The portable fixture's existing three source-derived markers stay as literal DATA; they are not replaced by guessed machine values. Received push13/stage50 stderr contains rule/line findings, not the old fixture literals.

Nine candidate members whose exact original hashes already occur in the **verified local** 131-file preceding capsule are referenced instead of copied. The predecessor is bound by manifest `03c1bf5c8fb76e8864a64a8ca33b057285a4830613408acf71398f273b852e09`, bindings `19b743e55cd8a1c3bdaae0a8ad89deb1f04cbe62fc3db1e97541f0fdab45146f` and its independently verified reconstruction receipt. These are local counterpart facts, not an assertion that that capsule was already published.

The additional external counterpart is [the complete portable-prespawn Source file](https://github.com/applicate2628/mcp-local-hub/blob/a81628ec65cd2d1946ff00dd6cd2b44725166a70/internal/cli/supervise_prespawn_binary_gate_test.go), commit a81628ec65cd2d1946ff00dd6cd2b44725166a70, Git blob 8b01959cbd0b6b0e599955f049c953b6c3049c7d, 32726 bytes, SHA256 6b3f7f4e82dc9047c2b0462178970ecf5e6ba2a97d8a277a706aea26ad5ed392. No duplicate afterimage payload is included.

Every selected original and role reversal must match before any output is written. Published Go artifacts receive a noncompiling text suffix. No binaries, cache trees, Source directory traversal, imports or native execution are part of materialization.

## Boundary and retention

The native-event packet ends at push14 and the expressly listed frozen candidates; the small DATA materializer failure and correction provenance is the only added follow-up scope. It excludes old 715/124/138/287/131 capsule contents, the peer's 422-file checkpoint, old r7/full59f and original full-v8 payloads, actual portable-freezer outputs, producer3, receiver-v3, negative-v3 and subsequent runtime results. The materializer's broad historical bindings-purpose sentence does not override these row-level scopes: r8 rows are **control-only UNKNOWN**, candidate gates prove immutability only, and only the eight native groups have received physical closure.

Keep all original held owners, raw captures, Source/cache/image inputs and uniquely retained images outside trash. This packet authorizes no move, deletion, release, replay or extra test. Later evidence requires its own original receiving and a separate bounded inventory.

