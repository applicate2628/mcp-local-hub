# Zero-valued failure codes and identity report version 2

## Contents

1. [Qualified source and contract](#1-qualified-source-and-contract)
2. [Observed results](#2-observed-results)
3. [Preserved failures and targeted repair](#3-preserved-failures-and-targeted-repair)
4. [Compatibility and limits](#4-compatibility-and-limits)
5. [Evidence bindings](#5-evidence-bindings)

## 1. Qualified source and contract

The combined, final formatted RUST02 and RUST01 source was qualified on Windows amd64 from base `69113bed50f1ef57b346b962c2bb2b6f077599d0`. The original qualification bytes for 45 normal input files and 17 changed files are listed in [source-and-qualification.json](source-and-qualification.json). The intermediate RUST02-only commit was not separately qualified.

RUST02 makes the status and cleanup mask carry the presence of a failure independently of its raw numeric code. A zero raw code therefore remains a failure when its status or cleanup bit says that a failure occurred. The 48-byte version-1 outcome layout and native lifecycle remain unchanged. See [the outcome decoder](../../go/outcome_windows.go) and [the C contract](../../include/owner_v1.h).

RUST01 adds version-2 identity reports with a separate token-close failure flag. Its 28-byte report preserves both failure presence and the raw code. Legacy version-1 exports retain their 24-byte report, and the callback contract retains its version-1, 120-byte layout. Both report versions use the same native identity operation. The Go caller requires the optional version-2 export for this lossless report; a missing export is an unsupported capability. See [the identity implementation](../../src/identity.rs), [the new C report](../../include/identity_v2.h), and [the Go identity boundary](../../go/identity_windows.go).

## 2. Observed results

Table 1 counts root tests separately from their nested subtests. Counts must not be added and described as independent root tests. Every executed Go scope used `-race`, `-count=1`, one package worker and one parallel test worker. No test was skipped.

**Table 1 — Functional scope and actual outcomes.**

| Scope | Actual result | Meaning |
| --- | --- | --- |
| Four Rust builds | PASS | Original child, normal DLL, controlled DLL and DLL lacking query2 built successfully. |
| Rust FFI unit tests | 23 PASS; 0 failed or ignored | Includes report layout, shared admission, zero-code and independent query/close failure cases. |
| Original ordinary Go package | 55 root tests and 82 subtests PASS; 2 roots and 4 subtests FAIL; package exit 1 | Failure was the missing required fixture-root environment variable; this original run remains FAIL. |
| Targeted ordinary repair | 2 roots and 4 subtests PASS; package exit 0 | Executes only the two previously failed observation roots after providing the required owned fixture root. |
| Old identity1 Go caller with the new DLL | 8 roots and 9 subtests PASS | Checks the explicit legacy admission/query interoperability scope. |
| Controlled zero and compatibility driver | 1 driver, 60 selected cases and 62 deeper subtests PASS | Covers declared outcome, cleanup, release, identity, query and capability fixtures. |
| Old decoder negative control | Expected package exit 1; 1 driver, 2 selected cases and 4 deeper subtests FAIL | Both finite and context paths reject the old decoder for the two expected reasons. |

The old decoder diagnostics were `native-zero failure lost its status or raw code` and `valid cleanup report was lost or collapsed`. This is an intentional negative control, not a passing run of the old decoder.

Across the original ordinary successes and the targeted repair, all 57 ordinary root tests and 86 nested subtests have passing observations for unchanged source and native artifact bytes. The original full-package run still has status FAIL; no later clean full-package run is claimed.

## 3. Preserved failures and targeted repair

**Table 2 — Original receiving history.**

| Phase | Status retained | Native commands / original readers |
| --- | --- | --- |
| Materialize and freeze | PASS | 6 / 12 |
| Original build and Rust tests | FAIL at final binder | 8 / 16 |
| Read-only artifact inspection | PASS | 2 / 4 |
| Bind-only continuation | PASS | 2 / 4 |
| Original ordinary Go package | FAIL | 3 / 6 |
| Fixture continuation | PASS, including expected negative control | 7 / 14 |

All native processes and original readers in Table 2 reached CLOSED. Direct processes were reaped, descendant activity reached zero, pipes and captures closed, and original readers joined. No work or cleanup deadline was exceeded, and no forced job termination was used.

The original build phase failed after its four successful builds and 23 successful Rust tests: the qualification binder assumed a `release/deps` directory. Cargo had actually executed its test binary below `release/build/.../out`. The correction obtains the executed path from the original captured Cargo stderr, requires the expected basename and a unique matching file under the exact target root, and binds the five inspected binary hashes. It neither recompiles nor reruns the Rust tests. The artifact manifest preserves the original build's FAIL status and controller exit code 1.

The original ordinary Go failure came from the unchanged `identityFixtureDir` contract: the runner had omitted `MCPHUB_RX02_IDENTITY_FIXTURES`. Completed source searches found only its single environment read and two observation-root callers in each normal and legacy tree. The continuation supplies an owned directory within the existing runtime, retries only the two failed ordinary roots, and executes the three previously unrun Go scopes. It does not change production code, test code or acceptance gates. Private child observations remain held locally.

The original 184 input pins match all six continuation maps. The continuation's final admission rechecks the 104 frozen materialized files, original source/tool bindings and five native artifacts. The original failed run and its 137 passing test/subtest events are retained separately.

## 4. Compatibility and limits

The three controlled DLL forms and zero-valued error reports are synthetic qualification fixtures. These results demonstrate the declared behavior when a failure carries raw code zero; they do not demonstrate a naturally occurring Windows operation that failed with `GetLastError() == 0`.

The legacy caller checks use the exact base-head Go caller and headers with the new normal DLL. They do not induce zero-valued identity close failures in the old protocol, which cannot represent their presence losslessly. Controlled missing-export checks separately verify that unsupported identity2/query2 capabilities preserve explicit admission, including the combination where admission2 is present and query2 is absent.

This scope covers Windows amd64 and the combined runtime source listed in the evidence map, with the documentation-only publication mapping described below. It does not close unrelated historical-v6 questions, other platform acceptance, or the wider A-D programme.

## 5. Evidence bindings

[source-and-qualification.json](source-and-qualification.json) records SHA-256 and byte sizes for the 45 normal inputs, 17 changed files, five native binaries, materialization freeze, native artifact manifest, all six original receipt/root pairs, and all four continuation Go JSON streams. It records actual counts and preserves both initial failures. Original raw receipts and complete captures remain in the retained local qualification area; private account SID bytes are not included in this publication.

The earlier [zero-code candidate notes](../zero-code-contract-20261130/README.md) and [identity2 candidate notes](../identity2-contract-20261130/README.md) describe their source-only preparation checkpoints. Table 1 and the linked evidence map record the later functional qualification.

### Documentation-only publication mapping

After functional qualification, the unchanged publication gate rejected the retained unpublished candidate `fa48ef8edcb9cc1089436cc2f0d5038c6cbf4637`. Its canonical diagnostic reported two `machine-path` findings in the full FFI README blob, at lines 422 and 426. These were historical command examples containing a specific local working directory. The published README instead describes a caller-selected `$LabRoot` and passes that value through the existing `-LabRoot` argument. Set `$LabRoot` to a new lab directory in the approved work area before running that example.

**Table 3 — Single normal-input documentation difference.**

| README form | Bytes | SHA-256 |
| --- | ---: | --- |
| Original qualified document | 56294 | `52840bdcce9a262990fdb0b695a796336a405c8026c02fe060d2e9ce75c918a5` |
| Portable published document | 56277 | `8cfeeed2d2bfedcc3577246e6193684927d569962f760541c77bf9d3f60cd2c6` |

The other 44 normal inputs remain byte-identical to qualification. Production code, test code, compiler inputs and native artifacts are unchanged; no build or test was repeated for this documentation change. The two qualification documents explain this mapping. The original 45-file freeze, both initial functional failures, the prepush admission failure, the native gate rejection and the diagnostic originals remain preserved. The unchanged RUST02 commit `0f14e2d56064d90de1ac46ae60108935f72aa42f` is reused; its intermediate state was not separately qualified. Gate and publication-safety code are unchanged.
