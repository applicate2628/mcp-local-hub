# Final Source and preparation evidence

## Contents

- [Scope and status](#scope-and-status)
- [Closed events](#closed-events)
- [Exact reconstruction](#exact-reconstruction)
- [Pins and first measurements](#pins-and-first-measurements)
- [Retained inputs](#retained-inputs)
- [Later results and ancestry](#later-results-and-ancestry)

## Scope and status

This DATA capsule preserves the final Source composition and the closed preparation events preceding the mandatory full acceptance run. The selected Source is `b8c9db8452e1c7ea7aef4e92b05b5efe3e3e623f`, tree `f59cdd6c253bce93082fff77044c664c41fc1eca`, with 4891 tracked files. Source file maps are evidence; this capsule does not copy or inspect the working Source.

Materialization, native physical closure, preparation success, and full acceptance are separate facts. This packet contains **no received primary full result** and **no executed reconstructed refusal result**. A successful materialization verifies exact preserved bytes. It does not make a failed producer pass or qualify a Product, helper, test image, or final PR head.

## Closed events

| Event | Original outcome | Preserved scope |
| --- | --- | --- |
| Native stage47 | PASS/CLOSED; the first merged index still had three extra documentation files | Original configuration, outer/controller proof, eight command results and sixteen command captures |
| Native stage48 | PASS/CLOSED; the exact index has 4891 paths | Original removal/staging proof, eight command results and sixteen captures |
| Native commit18 | PASS/CLOSED | Original commit identity/index/status, five command results and ten captures |
| Producer-v1 | FAIL/CLOSED after its first command | Original relative-key mismatch, failed plan and capture; no cache payload or Product qualification is inferred |
| Producer candidate-v3 and bound-v2 | Prepared inputs and own review | The one-line relative-key correction, exact generated inputs, source/toolchain/build commands and receiving source |
| Producer-v2 | PASS/CLOSED; twelve commands, twenty-four input maps and twenty-four command captures | Actual closed producer controls and Product/helper provenance; full acceptance was not executed by this producer |

Historical source/receiver/plan files keep their original status fields. The old `NOT_RUN`, `PREPARED`, or `FAIL` labels describe the event at which those files were frozen; the materializer does not rewrite them.

## Exact reconstruction

The schema and renderer reuse the existing `original-v6-source-preservation-bindings-v1` format. `source-bindings.json` maps every original role path to either exact UTF-8 bytes or a transparent role template and records both original and published SHA-256 hashes and sizes.

`reconstruct_sources.py` is the previously reviewed renderer, with only its pinned bindings hash changed. Supply an explicit roles JSON whose keys exactly match the emitted bindings' `required_roles`. The renderer has no host defaults. It verifies every template, substitution occurrence count, reconstructed size and original hash before writing to a fresh output directory. It does not import or run preserved source, execute Git or native programs, access a network, or reconstruct cache/binary payloads.

Published Go source uses `.go.txt` or `.template`; original role paths and reconstructed bytes are unchanged. Identical payloads can be shared by multiple original roles. Existing earlier capsules are referenced by provenance and are not duplicated here.

## Pins and first measurements

The reviewed input inventory is itself preserved as an original role. All original closure controls are verified before any command capture is read. Exact command-capture pins come from the already accepted original receiving metadata.

Nine exact auxiliary files (three `launch.json` controls and six controller streams) did not have hashes in their original native root records. They are first measured only after the corresponding exact original root proves that the controller was reaped and both capture handles were closed. Their new DATA measurement is explicitly distinguished from a pre-existing original pin.

Some local preparation metadata is likewise preserved as a first DATA measurement. Such a measurement proves the preserved bytes and does not retroactively claim that an unpinned script was executed. The originally used failed cache-copy source is instead bound through the accepted failed producer plan's input map.

`evidence.json` records each acquisition's gate and pin basis. Every original text is reconstructed in memory byte for byte before output creation. Unmapped absolute machine paths, changed hashes, reparse paths, binary inputs, or existing output directories stop materialization.

## Retained inputs

`evidence.json` lists the six compiled helpers, both three-file Products and the compiler resource by actual accepted size/hash. They remain **KEEP** outside this capsule; this materializer does not copy them or imply bit-for-bit reproducibility of an unexecuted rebuild. Source, toolchain, build commands, accepted entry observations and Product plans provide their provenance.

Any unique cache-inventory or captured build-config metadata awaiting an explicit pin remains KEEP. Cache payload is excluded. Original command captures, receipts and source-composition data remain KEEP until their capsule reconstruction and publication are independently received. This packet performs no moves or deletion.

## Later results and ancestry

The primary full run and the separately proposed `RECONSTRUCTED_GENERIC_PRECHILD_SHA_REFUSAL` are not admitted by this preparation packet. The historical requested expected-refusal command remains **UNRESOLVED**; the new generic control must never be presented as its recovered identity.

The recorded public PR #666 head `9482a744e2a36175034f379181513b925d3db94b` is a future ancestry integration constraint reported by the root reviewer. No integration is performed here. Any later merge must preserve the qualified Source tree, and test qualification must remain explicitly associated with the Source commit and tree actually tested.

