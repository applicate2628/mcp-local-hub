# Final completion receiving — 2026-11-29

## Accepted reconstruction

The main completion package contains **340 files / 49,193,802 B**. Materialization returned 0; an independent verifier checked all 59 gates, every actual input and every exact inverse. The subsequent unchanged renderer returned 0, and root rehashed **358 written originals / 46,732,092 B**. These are DATA checks and grant no full-test acceptance.

The direct capsule in this directory preserves **28 original roles / 3,177,649 B** in 29 files: 27 distinct payloads, bindings and a renderer whose only change is its bindings hash. Its original renderer (RDC 410780) returned 0, and root independently verified all 28 written originals. Other explicitly named files are direct receiving, review and resource records. The capsule bindings cover its 28 originals; they do not describe the additional direct records.

## Preserved attempt history

- Materializer attempt 1: FAIL before output creation.
- Attempt 2 materialization: PASS; independent byte-inverse verification: PASS, with no renderer execution in that verifier.
- Subsequent original attempt-2 renderer: FAIL before writes because one global marker remained.
- Attempt 3: materialization, actual-byte verification and actual renderer reconstruction PASS in the scopes above.

Attempt 3 changes only the role name `native_user_profile` to `completion_native_user_profile`; all 38 values are unchanged. The same 516 logical rows, 357 inputs, 159 exact public references and 59 gates remain. The materializer, renderer algorithm and classifier are unchanged. Attempt 2 is retained through its inventory, six exact metadata files and shared exact originals, without duplicating its complete physical packet. The earlier inventories have exact inverse and forward proofs.

`data-original-calls.json` distinguishes actual synchronous child returns from later RDC NoSession observations. NoSession is not closure proof, and original side-effecting calls were not replayed. The original execution records, independent byte reviews and actual reconstruction receipts keep these scopes separate.

## Qualification and resources

Current Source `ac5fc23b75963c1b5a28294cbda5bdb90db8d893` is published. Focused tests pass 8+8. Both full commands remain **NOT_RUN**; **44 mandatory observations are unqualified**; reconstructed expected refusal is **NOT_RUN**. Historical 717 CLI roots remain **712 PASS + 5 SKIP**. Full-v6 FAIL/CLOSED, r11 FAIL/UNKNOWN and the separate old full-v8 UNKNOWN retain their respective scopes. Historical refusal arguments remain UNIDENTIFIED.

The owned report drafts and their preservation review accompany `resource-state.json`. Three completed trash-move waves total **2,533 files / 428,204,347 B**. Active, unique and held materials remain separately accounted for; trash was not emptied. The proposed new runtime placement remains pending and unapplied.

Native publication, public readback and subsequent cleanup receiving are recorded separately in the existing PR proof comment. This snapshot does not anticipate those results or merge either PR.
