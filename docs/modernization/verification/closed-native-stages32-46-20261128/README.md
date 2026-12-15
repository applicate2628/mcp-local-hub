# Closed native stages 32–46: exact evidence preservation

This capsule preserves **22 original CLOSED events**, their **127 native commands**, **254 command capture files**, and **44 empty controller capture files**. It includes the exact frozen source candidates and DATA preparation scripts used around these events, Source 5cf maps, the three-root trace, and the publication correction through push12. Every native receipt keeps its original result.

The first inventory message incorrectly said **99 commands in the first 15 events**. The actual primary receipts contain **89**. The seven later events add 38, so this fixed capsule contains **127** commands. This correction changes no original receipt or test result.

## Contents

1. [Event table](#1-event-table)
2. [Evidence and reconstruction](#2-evidence-and-reconstruction)
3. [Source and trace scope](#3-source-and-trace-scope)
4. [Publication findings and historical failures](#4-publication-findings-and-historical-failures)
5. [Resources and cleanup](#5-resources-and-cleanup)
6. [Exact preserved source pins](#6-exact-preserved-source-pins)
7. [Boundaries and references](#7-boundaries-and-references)

## 1. Event table

**Table 1. Original events, in the preserved work sequence.** PASS applies only to the event's stated scope. A native diagnostic expected to return a nonzero code can have a PASS receipt without being a clean diagnostic result.

| Original event | Actual commands | Original result | Meaning and limits |
|---|---:|---|---|
| stage-20261128-v32 | 9 | PASS/CLOSED | Rebased the sole unpublished documentation checkpoint while preserving the foreign public suffix. |
| push-20261128-v10 | 4 | PASS/CLOSED | Native publication of the prior 715-file checkpoint; public readback 747cc17a966b0a0cbcdfbe4607e392c771009ba4. |
| stage-20261128-v33 | 7 | FAIL/CLOSED | First API fixture candidate: default focused run 23 PASS and 2 FAIL; tagged run not reached. |
| stage-20261128-v34 | 7 | PASS/CLOSED | Read and compared the foreign published code change; no full qualification. |
| stage-20261128-v35 | 8 | PASS/CLOSED | Corrected typed admission-error assertions: 2 default and 25 tagged focused roots PASS. |
| commit-20261128-v14 | 10 | PASS/CLOSED | Created source commits 53594be38fd479f7099af15a2c2d67b220d7c683 and a130f1582bdd5b844c2ab5389e0ebc6b3734fdeb; resulting tree 63329b431f696e750ed65e5cc15b5853725acab4. |
| stage-20261128-v36 | 5 | PASS/CLOSED | Read-only comparison; one declared nonzero command result is retained as expected DATA, not a test failure. |
| stage-20261128-v37 | 2 | FAIL/CLOSED | Preparation stopped because an ordinary native command required an absolute executable; no tests ran. |
| stage-20261128-v38 | 11 | PASS/CLOSED | Applied and verified the reviewed overlap composition; no full test qualification. |
| commit-20261128-v15 | 7 | PASS/CLOSED | Committed Source 5cf16febc74e208ce5864efa976741dd6c47306e, tree 10bdda2f5f009ce275fd50b79b76111510179ea7. |
| stage-20261128-v39 | 1 | FAIL/CLOSED | DATA preparation received a directory/file permission error before tests. |
| stage-20261128-v40 | 2 | FAIL/CLOSED | The original trace preparer refused its already-existing trace output directory at the pre-Go Test-Path check. |
| stage-20261128-v41 | 10 | PASS/CLOSED | Staged documentation evidence and safe text suffixes; no Go tests. |
| stage-20261128-v42 | 2 | PASS/CLOSED | Focused three-root trace on immutable Source 5cf completed PASS/CLOSED; not either full command. |
| commit-20261128-v16 | 4 | PASS/CLOSED | Created unpublished documentation commit e143234d78cf76bcc31820c231bce9e200ef1dfc, tree 0f070fd8805470a753470aa9d773e14d6567a4f5. |
| stage-20261128-v43 | 9 | PASS/CLOSED | Derived four trace profiles and retained complete textual pprof views; no tests were rerun. |
| push-20261128-v11 | 2 | FAIL/CLOSED | Unchanged native gate rejected range-coverage with PGG-SCAN-FINDING; no remote update. |
| stage-20261128-v44 | 2 | Native PASS; **DIAGNOSTIC_FINDINGS/CLOSED** | DIAGNOSTIC_FINDINGS/CLOSED: seven source-defined fixture-path findings in one blob. Diagnostic exit 1 was expected; this was not a clean scan. |
| stage-20261128-v45 | 6 | PASS/CLOSED | Read current remote source state before publication; no test qualification inherited. |
| stage-20261128-v46 | 9 | PASS/CLOSED | Staged the transparent fixture-template correction with unchanged 197-original contracts and protected report suffix. |
| commit-20261128-v17 | 6 | PASS/CLOSED | Replaced only the unpublished documentation commit with f78059f582ea0bef8f2b1cd2adc89c18ff0cac82, tree 9ec7ebca8882e7d16cc8698f45db0278eab17cf3. |
| push-20261128-v12 | 4 | PASS/CLOSED | Native gate and publication PASS/CLOSED; root confirmed public head f78059f582ea0bef8f2b1cd2adc89c18ff0cac82. |

For every row, `event-index.json` contains the exact primary receipt SHA-256 and the independent root-audit locator. `source-bindings.json` maps `events/<event>/receipt.json`, the original root receiving record, the same-process outer record, configuration, launch metadata, root audit and every capture to their immutable byte counts and SHA-256 digests. Historical failure controls and stderr remain reconstructible.

The receipt checks require native exit observation, reaping of the original process, no remaining active native children, closed native handles, the retained original owner and readers, joined original readers, EOF and returned closes for both stream/capture handles, and an original completion record equal to those native/IO fields. The original outer start object must have returned from its wait and been disposed without a replacement job/tree wait. The DATA materializer checks these controls before command capture payloads.

## 2. Evidence and reconstruction

The capsule preserves **499 original files**, including 498 UTF-8 source/receipt/capture files totaling 34,836,710 bytes and the 2,945,227-byte binary trace. Duplicate byte payloads share storage; the full logical inventory and separate event identities remain in the bindings. There are **276 stored payloads**, plus the readable tools and indexes.

**Table 2. Binding and renderer pins.**

| Artifact | Exact SHA-256 |
|---|---|
| `source-bindings.json` | `1fb5a0573a95cb5aa80836cce875a573a5361310993f34c9c963b4a394944c8f` |
| `reconstruct_sources.py` | `06551fee2467a718cfe91e360fcaf6d3b4966cb61a791acb54c7ef389401a7f3` |

`artifact-manifest.json` lists the actual size and SHA-256 of every other public file. The manifest does not include its own hash. Preserve its independently reported publication pin with the PR readback.

Machine paths and source-defined fixture values are explicit role placeholders. No original role value, encoded host path, scanner approval or policy exception is embedded. Supply the original values under exactly the keys in `required_roles`; those values stay in an operator-owned JSON outside this capsule. The renderer verifies the binding, every stored payload, exact replacement counts, and every reconstructed original size/hash **before it creates a new output directory**:

```text
python reconstruct_sources.py --roles-json <operator-owned-roles.json> --output <new-absent-data-directory>
```

This is DATA reconstruction. The renderer never imports or executes the reconstructed source, invokes Git or tests, contacts a network, changes a gate, cleans an existing directory, or grants historical qualification. It refuses incorrect role values through the original SHA-256 check. Marker spellings appearing as literal historical DATA are preserved unless that specific row declares them as substitutions.

The established renderer was extended only for explicit forward-slash role spelling and the already-reviewed gzip trace template. Gzip is decompressed only after its stored size/hash passes; the uncompressed template has its own size/hash, then exact role reversal must reproduce the original binary trace. Ordinary source payloads remain readable text templates. Preserved Go files use `.go.txt` or `.go.txt.template` storage names so documentation does not create new Go packages.

`materialize_capsule.py` is the fixed DATA packaging source. Its private operational plan is not an execution or publication approval. It reads only the enumerated CLOSED controls, captures, frozen candidates and metadata; it performs no Go/Git/test commands. The public renderer is sufficient to reconstruct the archived evidence without rerunning the materializer or any preserved runtime source.

## 3. Source and trace scope

Source **5cf16febc74e208ce5864efa976741dd6c47306e**, tree **10bdda2f5f009ce275fd50b79b76111510179ea7**, has an archived 3,882-file map covering 106,029,340 tracked bytes. The source freeze, Git map, byte-SHA map, index, composition receiving record and their exact hashes are preserved. The candidate afterimages and their original manifests remain separate from actual execution receipts: an author's earlier PREPARED/NOT_EXECUTED note is historical, while subsequent focused application/results are recorded in Table 1.

Stage42 ran only these three roots with the original five-minute test timeout:

- `TestAttachExisting_FinalInLockAdmissionVetoesIntentDrift`
- `TestAttachExisting_CommittedApplyRepeatSourceDrift`
- `TestAttachExisting_WriteTimeSymlinkRefusedUnderGlobalOptIn`

The full exact argv, environment, immutable Source relation, executable/trace output operands and capture hashes remain in the stage42 configuration and receipt. Stage42 is not either mandatory full command. Stage43 derived profiles and textual views from that same closed trace; it did not rerun the tests.

**Table 3. Lossless trace preservation.**

| Representation | Bytes | SHA-256 |
|---|---:|---|
| Original binary trace | 2,945,227 | `949ea4ed9d1463a19bfe194df9f3f8873f703d55cea5d9290b79251846f2e968` |
| Explicit-role binary template before gzip | 2,967,261 | `8056e1a485431fb8ce3a5244a0db18832233047e01f256da1e1eca64f685dcce` |
| `trace/attach.trace.template.gz` | 628,797 | `f6f5c8f65d62cf994943552de6c4876d7bfab34f133ff4c7e46c93cf1dcc0786` |
| Original trace-binding receipt | 959 | `1f9c827316d60ed1a11ea273d6270c5463add7862da75cbb8063e23fd7fb0f52` |

Before gzip, the reviewed preservation step replaced 190 approved-work-area and 341 Go-distribution forward-path occurrences with their named markers. Gzip uses timestamp zero. Root's DATA receiving reversed those 531 substitutions and compared the complete original bytes; the capsule materializer rechecks the exact raw SHA. Compression contains no hidden original path value.

The closed root analysis records three root durations of 0.42, 1.55 and 0.84 seconds. Its syscall profile attributes 1,186.23 ms cumulatively to owner lookup and 768.78 ms cumulatively to FlushFileBuffers. These are accumulated profile delays, **not exclusive wall-clock contributions**. The older 60.19-second observation used a different partial Source and does not establish a causal speedup factor. The recorded decision was to proceed to the full commands without an additional production performance patch. Complete derivation commands, pprof text views and the analysis JSON are preserved.

## 4. Publication findings and historical failures

Push11 remains **FAIL/CLOSED**. The unchanged native publication gate rejected its range at `range-coverage`. Stage44's original native receipt is PASS because its diagnostic command's exit 1 was expected; its substantive result is **DIAGNOSTIC_FINDINGS/CLOSED**, with seven machine-path fixture locations in one source blob. It is never relabeled as a clean scan.

The reviewed correction replaced only those source-defined fixture literals with explicit role placeholders. Their public beforeimage is Git blob `9d4a403e4d45794681a960ba357301506ef652eb`, path `internal/cli/supervise_prespawn_binary_gate_test.go`, at commit `5ad374eb60cadb8ad56ea167e3fb06edb44bdc18`. The complete fixture proof and 197-original reconstruction contracts are in [the earlier corrected capsule](../closed-native-stages21-28-20261128/fixture-template-revision.json). Scanner code and policy were unchanged. Stage46/commit17 replaced only the unpublished document revision; push12 subsequently passed the native gate and root confirmed public head `f78059f582ea0bef8f2b1cd2adc89c18ff0cac82`.

The archived original API fixture v1 retains its two failures; v2's focused passes do not rewrite v1. Stages37,39,40 retain their preparation failures before tests. Root also recorded a DATA composer-v1 parser error from JavaScript replacement-string expansion; both composer source versions are archived. The corrected composer produced the configuration for the **single actual native push12**. A DATA wrapper/parser error is not a new test failure or a second native push attempt.

## 5. Resources and cleanup

The complete trace is reconstructible in this capsule. The 52,978,688-byte compiled `api.test.exe`, SHA-256 `67de0fee324d0b90307026149aae5120db791713688d7935395b87e2df2c1da4`, is not duplicated here. Its exact Source, build argv, environment and original build/run receipt are preserved; the local binary stays **KEEP** until independent public sufficiency/readback review.

Four unique profile binaries also stay **KEEP**: syscall 108,190 bytes, sync 6,186 bytes, net 1,555 bytes, and sched 19,950 bytes. Their actual pins are in the archived root profile analysis; derivation commands and complete text output are in stage43. Recreating a semantically equivalent profile is not a claim of byte-identical regeneration.

The only new cleanup fact within this boundary is root's verified move of one superseded 32,663-byte publication copy to trash, SHA-256 `5e3a6517a9fed3a329cea60d12915965720b37c2bb6a865880d3c0c05ed48feb`. The frozen original and exact corrected reconstruction remain; `publication/docs124-v3-file-scope.json` and its transfer script preserve the actual move receiving. No permanent deletion is claimed. Older cleanup records remain in their already-published capsules and are not counted again. This preservation author performed no moves or deletions.

## 6. Exact preserved source pins

**Table 4. Original source, preparation and Source-map byte pins.** These are original hashes, not template hashes. Corresponding public storage and exact inverse substitutions are in `source-bindings.json`.

| Original role path | Bytes | Original SHA-256 |
|---|---:|---|
| source5cf/root-source5cf-freeze.json | 992 | 6f07c0356df666efd176e90215165cf04628256569eb2f8c57159cde2ac4c2b8 |
| source5cf/source5cf-input-sha256.json | 560351 | 8c56806db5c80541d1075b181c553c91194066d650be49f39a50f7ab3d6ce60b |
| source5cf/source5cf-git-map.json | 2522938 | f866f9243a9175e2dfa7aadbb6a128983cf2c15721d819fa73bf1ee18266db05 |
| source5cf/source5cf-index.txt | 400891 | 6e93471ff3df9dd99840d4b5c036d4fc57da6c05e8191e0fdc8b9857c5f1a85e |
| source5cf/freeze-source5cf-v1.ps1 | 3808 | 27c34d1f1dab784648ca053c901341cda6f206a9fbd12448ccb1a67d26f9c438 |
| source5cf/composed-d97-source-data-v1.json | 2525789 | e9cb85ceb0b942e885edfe33f117277e91d9949e8fc29a94463b17dda4c0788b |
| scripts/apply-reviewed-api-fixtures-v1.ps1 | 3875 | d6f90a29399a80278fb6216472511f2b902dff2b3ce5882d8ee18854998bcd95 |
| scripts/apply-api-admission-assertions-v2.ps1 | 1179 | d91ae655cec652344f46e9ea94221ae3d6e8d17924c4e5ea664f1b157fb97774 |
| scripts/apply-d97-overlap-v1.ps1 | 2866 | cbcdd5cf66fd4ff28caa27d6409571e6c1f12b65250f0a3fcc3c8ac855b490de |
| scripts/apply-d97-overlap-v2.ps1 | 2866 | 7a3fc26ba806315a992168681abc9294d1a1e95b383e4048d53a89a5dd21b032 |
| scripts/verify-docs39-scope-v1.ps1 | 1076 | e092ff3e61f313ee203b085a6c59ac259fbbc003561eb07afe83449cdc72a59d |
| scripts/verify-docs41-scope-v1.ps1 | 1076 | 0304b762789b7ad604966627e36ae3e11e8367db3006dc47c5856e26b5cd6f7d |
| scripts/verify-docs46-scope-v1.ps1 | 2012 | 5fa1ef2ae64d7e130bf4e1d4db998216c3f9e0b1962d133d31d57edba8cc9988 |
| scripts/prepare-trace42-output-data.ps1 | 1294 | 165ed808b7abcf340ce964a71dade9afc573f092b939a7bf1125ee53eb902d1d |
| scripts/receive-trace42-root-data.py | 15091 | 9dd612efe84f30f6efea313ded2b16be0a79248bf26a7c6b0ac8f02cc9e962d5 |
| scripts/receive-api-fixtures-stage33-v1.ps1 | 5816 | 84e977705886697f63fad7a33a837bde94913f3ec60574e0423bc541ee97b879 |
| scripts/receive-api-fixtures-stage35-v1.ps1 | 6327 | 219824871e887a8a26afeedf81b7d904b784e832e5d612e67728e852cbbb5935 |
| scripts/receive_publication_original_data.ps1 | 4122 | bd67d604d69fcd0b7195a1fc07e77748c5c1476a05b718c3e9eef39cfe36f604 |
| scripts/receive_closed_outer_hashes_data.py | 428 | 72806e527a9013e8aa0ff590fc0a5d96ea65d3855681dd0aabf349fa45604a5f |
| scripts/api-fixture-stage33-base.json | 8056 | 67255a93b35c2b4b366686881f96de91e323a83b59181f417962bcdc295d632c |
| scripts/api-fixture-stage35-base.json | 6443 | f94a64b83ca6a2ad589d55bb5e126656b1cdd28521a6ce98e4e58e8890f7705d |
| scripts/prepare-api-fixture-stage33-v1.ps1 | 3937 | 05f2914e49665c38e2780d8a84c0bdbbf28b798ac2653312b26dba26362127ed |
| scripts/prepare-api-fixture-stage35-v1.ps1 | 2213 | 46867f00af93733c98ea64e8b3ad3a7f3fd02db09e193e8ed45f85b3915758ea |
| trace/preservation-source/preserve_closed_bytes.py | 5254 | 0c4a0f1ad38cbf4b6077c59cecbed3808525f9209159210c876ff76ce191a96b |
| trace/preservation-source/inputs.json | 2501 | 8f2383573ce2c0245d762936c9e7444ccc34c5641164014caf41727a45cf8da0 |
| candidates/api-v1/api-parsed-fixtures.patch | 12566 | d7a163728b68afe15f94a486a357f2d3ffa1033491f411515769dc223f56613a |
| candidates/api-v1/candidate.json | 10768 | bc77fca1a18c7056c3477b757c9c52d7d78809f4a3d6f547df63d81c1dd789a5 |
| candidates/api-v1/install_parsed_manifest_lane_b_test.go.after.txt | 17810 | 49640c31e9c6979acf5fe8de734526dd8493b41cf8e573f29fccf6fa413290ad |
| candidates/api-v1/install_parsed_manifest_test.go.after.txt | 146851 | 8a472f2ebf5122cd892cbdff0760bd8b0b9cacef3dde51433e76cf036ab842f7 |
| candidates/api-v1/README.md | 6854 | cfc0f6c98db72c21ae0a7ed6fd80ae9de679ec32f965fcca5ae2228741912b04 |
| candidates/api-v2/candidate.json | 1255 | 8ffbe71fe1266729231a19179545f15bc487ae63612433a9a19afa3b96d03801 |
| candidates/api-v2/install_parsed_manifest_test.go.after.txt | 147069 | 54e77f3fc7bb1fc5cd31af4b357afb785c0d94ca5763da4ab83ad6afc3177573 |
| candidates/foreground/.gitattributes | 8 | 705fd4d6451a31d36b3df7de96f83f30ac976c9b4a6d1e51671d8e2f33e2d0da |
| candidates/foreground/artifact-manifest.json | 1045 | 91c8e03d7443a2e5d21bdabf200d7966f8636d0c3014ec04baec339d8dbf9b4d |
| candidates/foreground/candidate.json | 5071 | c451b76ab9377edb8e59a30f24b38b3fcbf0aecf5105e9c05a7a6a04efc9312e |
| candidates/foreground/candidate.patch | 3342 | ae5b1331b043822380e9e7aad43cd511c309dd5ca9c794c850cc11a09c9737c2 |
| candidates/foreground/README.md | 6454 | 452b683d8cec388043e29a3471a9ae3e36ff40a03af0484b2befdcb87215c1a3 |
| candidates/foreground/after/attach_client_apply.go | 29992 | 3e2075cb29a125ba8d71fddf52c77468462044aecef3d3158baf31b75d5922c2 |
| candidates/foreground/after/attach_client_plan_windows_test.go | 72253 | 4e958797bf7713207620bf6e8767d8e0932203ca865900e78370378631164a45 |
| candidates/timing/artifact-manifest.json | 618 | a71608486df6111086a786a56ef6007dd5e3d443d74f76d8cf8d6ae8b12f5e9d |
| candidates/timing/diagnostic-proposal.json | 14786 | 0c1fb8d7cd5ebf74422aa9e9aaddc1a46c2ad32182022e6fe06d524b04545519 |
| candidates/timing/go-tool-evidence.json | 12120 | aaaa58057f40c2036961a3dbdfad4ffb16cc707f2687d50df558b27001c9e8d9 |
| candidates/timing/README.md | 9045 | 5c2626dfac40fabd011ff9ec0e4d6929a1ef870d36a14d966e3eaa97654ded1f |
| candidates/composition/.gitattributes | 8 | 705fd4d6451a31d36b3df7de96f83f30ac976c9b4a6d1e51671d8e2f33e2d0da |
| candidates/composition/artifact-manifest.json | 1162 | 456ac7d9c0b60a662a04076cd95acdb3770cc37cd74e18669e874373ab29731f |
| candidates/composition/candidate.json | 8339 | dc30e3837a7ad9fcc14c85990b38c2f55d9f99015e571916774d57cabc378aac |
| candidates/composition/ours-to-composed.patch | 1940 | 66e5738df9b91a8ea21ab27edf781e8481b550beef681553e8c9b9d5918d40e2 |
| candidates/composition/README.md | 7676 | 36bc29832760e8d43cc5652ade867f34e37e1bda884a630ae43a6c1d80f24819 |
| candidates/composition/after/internal/cli/supervisor_controller_orphan_reap_test.go | 127581 | 2f72edcd4012e897b59bc42098c0f988a5343a40d2491338018bfbbd2b76711e |
| candidates/composition/after/internal/process/run_strictly_contained_windows_test.go | 23154 | 3ad1ffa90f2b719a21388812b0c6f45d893cf38be97b6dc701b789f2ee7941a4 |
| candidates/native-trace/.gitattributes | 8 | 705fd4d6451a31d36b3df7de96f83f30ac976c9b4a6d1e51671d8e2f33e2d0da |
| candidates/native-trace/artifact-manifest.json | 1103 | ecd972232fcb9846fd6f1fa9a6bf6e6f6f4ff636273550a1319a9bead0d52f1a |
| candidates/native-trace/bind_stage40_data.py | 3503 | f55f2c25f5e6849ba0fb3d03b34929d4adfc797ba042b3caf966129342ed0856 |
| candidates/native-trace/cache-acceptance-stage-20261128-v40.json.template | 8485 | 51d73671bf797927d39840672c1ea1927ec529bdbe8a5739448aae216e24a8e2 |
| candidates/native-trace/prepare_trace_outputs.ps1 | 1292 | 482d85e81c5ce71b913afb598d3666507984d0d669039eba7e784fa4f7d1af66 |
| candidates/native-trace/README.md | 6579 | 69f2246f71dcd6fda10769c540816c445953460237739413d0e181450931d038 |
| candidates/native-trace/receive_trace3_data.py | 14171 | 6698e906c56c8f9e12a68a293d59766ea0277723772ccb3945e658cf8cc509d3 |

## 7. Boundaries and references

This capsule ends at stage46/commit17/push12. Stages47 onward, Source b8c9 and later producers or full runtime are outside its inventory. It reads no active or UNKNOWN runtime payload, Source worktree or cache. The historical full-v8 and retained full59f UNKNOWN states stay unchanged. The original outstanding expected-refusal identity remains **UNRESOLVED**; neither stage44 nor these focused/preparation failures substitutes for it.

No full PASS transfers across Sources, candidate revisions, ordinary versus qualified owners, or default versus tagged mode. No result here grants a completed-cache handoff. Future final qualification and native code publication require their own exact Source and receiving records.

References:

1. [Source267f/API/publication tail](../source267f-api-publication-tail-20261128/README.md) — earlier 185-original boundary.
2. [Closed stages21–28 corrected capsule](../closed-native-stages21-28-20261128/README.md) — 197 originals, explicit fixture templates.
3. [Event index](event-index.json), [complete byte bindings](source-bindings.json), and [resource disposition](resource-disposition.json) — this boundary.
4. [Source provenance](source-provenance.json) — immutable Source and public fixture references.
