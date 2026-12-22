# Final acceptance checkpoint v3: exact representation after materializer refusal

## Contents

1. [Status and scope](#status-and-scope)
2. [Evidence catalogue](#evidence-catalogue)
3. [Closure gates](#closure-gates)
4. [Source and test qualification](#source-and-test-qualification)
5. [Reconstruction and publication](#reconstruction-and-publication)
6. [Resource custody and later work](#resource-custody-and-later-work)
7. [V2 refusal and exact role correction](#v2-refusal-and-exact-role-correction)

## Status and scope

This is frozen DATA candidate v3 for the public package `acceptance-final-run-20261129`. Root's preceding v2 materialization was refused before package output; that failure is preserved below. The author did not run the evidence materializer or renderer. The new v3 materialization has not run at this authoring snapshot. Root must independently review the frozen manifest, materialize the exact inventory, reconstruct and rehash its originals, and use the unchanged native publication route. All counts below are catalogue counts until that receiving completes. This checkpoint grants no full-test or negative-test acceptance.

Table 1. Exact scope and qualification.

| Scope | Preserved result | Qualification limit |
|---|---|---|
| Producer5 | Historical PASS/CLOSED, 12 of 12 commands, 24 command captures and two parent captures | Preparation and compilation evidence only. Its old eligibility flag does not prove a later consumer is quiescent. |
| Full r10 | Frozen metadata-only control snapshot, main FAIL and structural UNKNOWN | Build and vet completed with exit0; default Go test exited1 in291.726s; tagged command NOT_RUN; zero of44 required observations qualified. No physical closure is asserted. |
| Stage59 | PASS/CLOSED, seven commands and14 command capture identities | Independent checkout and identity evidence; no tests executed. One exact index-output body is referenced from existing public evidence. |
| Source11 | Accepted SHA256/Git identity metadata for4891 tracked files and225267759 bytes | Exact Source identity does not confer full-command PASS. Source bodies are outside this package. |
| Producer6 | Ordinary FAIL/CLOSED, two of12 commands, four command captures and two parent captures | Copy219.0070866s PASS; preparation120.0235905s timed out. Native process/Job/IO closure was received. Cache handoff is false; compiled outputs are empty. |
| Negative candidate v5 | Static review completed; NOT_BOUND and NOT_EXECUTED | Historical expected refusal remains unresolved and its exact historical argv unidentified. No expected-refusal PASS is claimed. |
| Acceptance applier | Exact six-file candidate and scoped root review | Prepared source/configuration evidence only; no application or native execution by this author. |

The producer6 timeout identifies the bounded preparation command. The exact internal operation reached at timeout is UNKNOWN. Postclosure absence of the temporary Source resource/preparation file and existence of a partial export are limited root observations; the export and failed cache payloads were not acquired. The preserved earlier RUNNING action-receipt snapshot remains byte-exact, with the later FAIL/CLOSED controls added separately.

## Evidence catalogue

The inventory has288 explicit input rows and54 pinned typed gates. The materializer also preserves its exact reviewed inventory, yielding289 prospective reconstructed originals. There are34 separate exact-reference records; these are not added to the289 count. The package's eventual physical file count and bytes are deliberately unspecified before actual materialization.

The preceding frozen v2's273 input rows,49 gates and24 role definitions/values remain unchanged. Its461418-byte inventory, SHA256 `abb70d7664cc44b599feedc0893918d8e308bbbc12f3cbb5394d949c6549e87e`, and3711-byte manifest, SHA256 `e38fa085e03bfde51afa6145332a98d49ed934ff3d3de5b92b50e118790f1d69`, are added as exact originals. Earlier draft-v1's156 rows/26 gates and original inventory/README remain preserved within that unchanged prefix. V3 adds15 input rows, five gates and four narrowly defined complete-literal roles. Neither prior candidate is modified.

The retained checkpoint includes six immutable candidate groups, actual stage59 controls and captures, Source11 identity/freeze records, the root Source/runtime/producer reviews, the15-record root action snapshot, producer6 closed controls and captures, and the negative/applier review pair. V3's15 new inputs comprise two predecessor files, seven fixed root failure/review/diagnostic sources or records, and six fresh authoring records. Candidate authoring statuses remain their original snapshots even where later execution exists in separate records.

The preserved v2 fixed-control collector read exactly11 expressly listed metadata files. Their actual sizes and SHA256 matched the known pins; the concrete producer6 receiver-binding pin was measured for the first time. Collector original490844 finished. Its structured result is preserved separately from the submitted collector source; it is not described as a byte-copy of raw tool stdout.

## Closure gates

The unchanged materializer is17332 bytes, SHA256 `882ff10082583b99c46d276ccec56f329509d288bbd6cefcd48e3db8641578d3`. It receives all exact gate hashes and top-level typed field matches before acquiring input rows. No generic PASS requirement is substituted for the actual result.

Producer5 retains its independent root, parent, outer and execution predicates. Producer6 adds independent predicates for its accepted FAIL/CLOSED root, closed parent, original outer, exact execution and prepared receiver binding. Execution predicates preserve both original command objects, native direct reaping/zero active count/closed handles, joined original readers, stream EOF/pipe/capture closure and exact recorded capture hashes. The second command retains timeout and Job-termination flags, exit1 and failed-command status. All six capture identities remain separate logical rows, including the five zero-byte streams.

Producer6's accepted root is3990 bytes, SHA256 `24ba7491186e948d8dc61dfec7d824f3dea3a70fb7dc2b28585c880868089839`; its execution control is3540470 bytes, SHA256 `73cbcfd2ca967da2c924393f5d1bcd67fb813532c7ade07d6ca105faa44dcd48`. The unchanged receiver source is19938 bytes, SHA256 `29e548fc5d6d4e6c517694e0de21964b146f25701d585d540d4bba8659c56795`. The recorded root explicitly requires `cache_handoff_eligible=false`, empty compiled outputs and no full acceptance.

R10 uses only the frozen snapshot's exact `CONTROL_FAILURE_SNAPSHOT_VERIFIED` predicates. They preserve `capture_access_issued=false`, `source_or_cache_access_issued=false`, `full_qualification_passed=false` and the structural closure barrier. A missing Run receipt, issuer record with no run and zero retained invocations cannot prove closure of the original named capture handles. No ordinary closed-capture gate is attached to r10 data.

Only stage59 has three permitted first measurements: its original launch record and two closed controller stream files. All three are gated by that stage's exact root receipt with original controller reaped and capture handles closed. They confer no permission to inspect any held run.

## Source and test qualification

Source remains commit `a81628ec65cd2d1946ff00dd6cd2b44725166a70`, tree `a0e0ef6f94e5d10811c8761763e68c9ed5c94742`. Source11 reuses the public exact Git map and index by content reference; its fresh input map and root receipt remain distinct originals. The frozen Source records explicitly state that full commands have not run on this checkout and that prior same-commit attempts retain FAIL/UNKNOWN.

The combined root and independent scoped Source review reports no confirmed Source defect in its reviewed scope. It preserves production/test path distinctions, migration-root checks and unchanged stderr fixture identities. This source review is not a test execution result.

Both required commands still require an accepted complete PASS:

```bash
go build ./... && go vet ./... && go test -count=1 -timeout 5m ./...
go test -tags=test_state_path_env -count=1 -timeout 5m ./internal/api/ ./internal/cli/
```

Fourteen migration checks and two canonical environment controls per mode, and all three agreed stderr scenarios, remain subject to actual full qualification. Historical717-case summaries and the separate old full-v8 FAIL/UNKNOWN keep their original Source/run scope; this checkpoint neither reruns nor promotes them.

## Reconstruction and publication

The private operator JSON supplies exactly28 explicit roles; public inventory metadata contains only their definitions and byte fingerprints. The renderer receives only the subset actually used in the emitted bindings, not automatically all28 keys. Two narrowly named roles represent two entire non-secret module-relative filenames. Five earlier roles preserve exact synthetic diagnostic specimens. Four new complete-literal roles resolve the diagnosed collisions using the existing longest-first substitution order. These are reversible representations, not broad path/keyword exemptions, and do not change the canonical scanner or execution gates.

The original hashes of every reconstructed input remain authoritative. Public payloads may use transparent role markers, with substitutions and inverse checks recorded by the unchanged materializer. The native scanner and publication gate stay unchanged. A materializer refusal must retain its real scope; the package is not qualified merely because a candidate is frozen.

The separately accepted package `publication-recovery-closed-tail-20261129` remains a joint-publication dependency:177 files,11124762 package bytes,263 reconstructed originals and11475446 original bytes. Its manifest SHA256 is `64e56c381790c69c4365b4ac8f93baf347c1a4638f67d2a3a967da989e53f05a`; bindings SHA256 is `148a1ee700b5f0b6d4748e7633a194906bbc78436d73fd5aa9cec561b231bd02`. Its16 existing-public references are separate. It is not recopied as273 new inputs and is not called public before publication.

Already published references are pinned to public commits `06ccdc2cd92711e4c84ba442712e009441c3d516` or `d92001d88a605a2286a146fea6ad2776fe6ce43d` and exact source-binding rows. Content equality does not inherit qualification. The known295-byte native identity under the held Source resource area has no acquired exact counterpart: it remains `NOT_CAPTURED` with SHA256 `ad233e957c5dbcd84b1afb5cfa5ce91c74dff4bd435cf6594ce1f41fe58f3ee9`, outside reconstructed-original counts.

The frozen materialization configuration resolves the reviewed inventory hash through the adjacent candidate manifest's exact `input-inventory.json` entry. Root must first verify the separately handed-off manifest fingerprint. This avoids a circular embedded inventory hash while preserving a concrete fixed file set. The raw candidate manifest contains local machine paths and is not a direct public-copy record. The predecessor v2 manifest is now an exact role-bound original in this package; the fresh v3 manifest remains an immutable future-tail input unless root supplies an independently reversible public representation.

## Resource custody and later work

The658 reconstruction payload duplicates,113096216 bytes, were moved to the approved trash and independently rehashed by root. The three original reconstruction receipts remain in their receipt-only roots. The155229-byte journal has SHA256 `7066dd2a84d6d8ce4a8606abad98b68388de392aeee0531ae79bc9e9e3ddbc7a`; the534-byte root postcheck has SHA256 `90cc16251f25fdfb22d9274009a3ba41077db26fc7d05521b7caaf237ad5848e`. The original mover's NoSession response remains distinct from the later byte-exact postcheck. No trash emptying is claimed.

Held r7/r8/r9/r10, the old Source, old UNKNOWN payloads, producer4 resources, common Git storage and shared worktrees remain outside cleanup and acquisition. Unique unarchived data remains KEEP. The optional RAM proposal remains NOT_APPROVED/NOT_EXECUTED; it is not a prerequisite for an otherwise authorized D-only retry.

The subsequent producer7/runtime7 preparation and results are outside this checkpoint. The planned preparation budget changes120 to300 seconds and the parent budget4100 to4300 seconds; the planned command-budget sum changes3720 to3900 seconds. This is a DATA staging budget change, preserving sync/algorithms, five-minute tests, five-second admission and ten-second cleanup. Full r11 and the expected-negative run require fresh actual receipts before a later package can include or qualify them.

## V2 refusal and exact role correction

Table 2. Original observations remain separate.

| Observation | Exact result and scope |
|---|---|
| Root inventory review137136 | FINISHED, metadata pins and49 typed gates matched. This preceded materialization and was not a materializer PASS. |
| Original v2 materialization85060 | Stderr received; original tool terminal NOT_RECEIVED/NoSession. Durable original wrapper reports exit1. Failure: unmapped absolute-machine-path marker in preserved classifier diagnostic line76, before the first package write. |
| Independent output check140348 | FINISHED; old package output absent. This is a separate observation, not a fabricated original terminal result. |
| Diagnostic v1,467908 | FINISHED exit0/11.67s. Adding only two complete UTC validator roles reduced six unmapped matches to three. |
| Diagnostic v2,226876 | FINISHED exit0/11.85s. Four additional exact roles reduced six unmapped matches to zero; all inverse bytes matched across274 predecessor originals/35188453 bytes. |
| New v3 materialization | NOT_RUN by the author. New provenance and authoring inputs still require root's actual materializer receiving. |

The materializer applies roles longest first and then classifies remaining path-like sequences. An earlier short regex-specimen role split a complete quoted UTC validator, so the unchanged classifier no longer recognised that complete literal. Two complete UTC roles prevent the split. The other two roles cover an entire quoted optional volume-root literal and an entire encoded Python membership clause. Quotes and the encoded line ending are part of the exact selected values.

Table 3. Four added complete-literal fingerprints; the first24 roles are unchanged.

| Role | UTF8 bytes | SHA256 |
|---|---:|---|
| diagnostic_complete_utc_validator_anchored |33|93e535c6995bbc80060e7d142107a460de00c431fc3dd798509819bd8d1a5ef8|
| diagnostic_complete_utc_validator_unanchored |31|dc445df9d721148bcb9c590c34219497fd8363973f2ad3693a0f0c4aa8ae3645|
| optional_replay_volume_root_literal |5|1c0440e71ab5ef2848dcb793c643526bab2f4e1d1bb7cb0640e93b12fa4fbfc5|
| encoded_python_path_sha_membership_clause |35|3fc0374ada13b871169fce7ff70642677969ca257bb641ae244ab5bea8b1cdf0|

No bare volume root, variable, colon, or generic regex exemption is added. No materializer, classifier, scanner or native gate code is changed. The extra roles confer no permission to execute the optional RAM proposal or access held resources.

The seven root records/sources preserve the original failed attempt, inventory review and its source, compact final diagnostic and both diagnostic sources, and the complete root action chronology. The503-byte failed-wrapper record has SHA256 `0340360e26e441db97499a8c3084f334685d2ea3959127ce0f3758146b52b780`; the4033-byte compact diagnostic has SHA256 `827e49a80e462f4cab09ae22fb59628a21931b23bc4ff4f0e537ce7cbce71eca`; the9845-byte chronology has SHA256 `63430d2d0529bbde571f90e456d8b87bf93993098881c51bafb63aca8fa168e7`.

The reproducible73019-byte verbose diagnostic intermediate, SHA256 `81d0536af84e6c291a28c21eb52284c121be5af3ba1f0e2e0f0fcb7fb41bb6dc`, is not reacquired or embedded. Essential six-to-three-to-zero findings and the exact reproducing sources are retained. No cleanup of that intermediate is claimed by this author.

