# Library custody after loader validation or unload failure

This packet qualifies the narrow A217-GO-01 change in the isolated Windows AMD64 Go caller experiment. The source base is commit `765dbb5a954500f5e9f34d88f62b5eae19da83dd`. The seven changed source files and their preimage/postimage hashes are recorded in [qualification.json](qualification.json); the exact source delta is [source-delta.patch](source-delta.patch).

## Contents

1. [Contract and source change](#1-contract-and-source-change)
2. [Observed results](#2-observed-results)
3. [Controlled failure and applicability](#3-controlled-failure-and-applicability)
4. [Original evidence and review](#4-original-evidence-and-review)
5. [Files and replay inputs](#5-files-and-replay-inputs)
6. [Limits and remaining work](#6-limits-and-remaining-work)

## 1. Contract and source change

`Open` can return both a non-nil `*Library` and an error when DLL validation fails and the attempted `FreeLibrary` also fails. A caller must retain every non-nil result before handling the error. The returned carrier records the `HMODULE` passed to `FreeLibrary` and permits only explicit `Close`. Section 3 describes how the fixture preserved the Windows module reference. The primary validation error and the secondary unload error remain separate causes in the returned joined error.

The C bridge returns the retained carrier instead of freeing it after the failed unload. The Go carrier records whether validation completed. The common constructor path rejects a partial library before input conversion, C allocation, stream duplication, or an ABI call. This covers `New`, `NewWithEnvironment`, and `NewWithStdio`.

For an explicit `Close`, the native Boolean result is independent of the diagnostic code. `FALSE` with code 0 is an error and preserves the original carrier. A successful explicit caller retry clears it. There is no automatic retry, finalizer, global ownership registry, or new owning-error layer.

All nine direct `Open` sites in the experiment register any non-nil result before examining its error. Five existing test paths that explicitly unload after owner release now receive the same registered close function through `setupWithClose`. That function disables fallback cleanup before attempting the explicit unload, so a failed explicit `Close` is not retried by test teardown. Existing live-owner refusal checks still call `Close` directly; those checks return before native unloading.

## 2. Observed results

**Table 1 — Selected negative controls and candidate checks.** Each old-bridge negative control ran in a separate test process. The negative results remain actual command failures with exit code 1 in the original receipts.

| Source/control | Observation | Result |
| --- | --- | --- |
| Old bridge; missing export 127; controlled unload `FALSE/5` | `Open` returns no carrier although the module remains mapped | Expected FAIL, exit 1 |
| Old bridge; version mismatch 1306; controlled unload `FALSE/0` | `Open` returns no carrier although the module remains mapped | Expected FAIL, exit 1 |
| Old bridge; explicit `Close` with controlled `FALSE/0` | Reports success, clears the carrier, and leaves the module mapped | Expected FAIL, exit 1 |
| Candidate; missing export and version mismatch, each with secondary code 5 and 0 | Both causes survive; all three constructors refuse; explicit `Close` releases the original retained reference | Four cases PASS |
| Candidate; explicit `Close` with code 5 and 0 | Carrier survives the failure and inner test teardown; exactly one native attempt before the caller retries, then successful release | Two cases PASS |

The candidate controls comprise two test roots and eight nested PASS records: four refusal cases, two explicit-close cases, and their two inner failure-observation subtests. The same-reference check, native attempt counter, carrier pointer, and non-owning module observation agree.

**Table 2 — Selected ordinary checks without the controlled bridge overlay.**

| Check | Observed result |
| --- | --- |
| Ordinary owner lifecycle and copied inputs | PASS |
| Owner release, explicit library close, and refusal after close | PASS |
| All nine missing mandatory exports | PASS, nine subtests |
| Versions 0, 2, and maximum uint32 | PASS, three subtests |
| Refusal preserves an independently acquired module reference | PASS, two subtests |
| Two valid `Library` values retain independent references | PASS |

The ordinary run has six passing roots and fourteen nested subtests. The five `go test` invocations used `-count=1` and the build tags `ffi_loader_faults,ffi_faults,ffi_outcome_faults`; only the explicitly selected tests ran. The affected tagged caller files therefore compiled, but their other fault scenarios were not rerun.

## 3. Controlled failure and applicability

The negative baseline is **the exact old `bridge_windows.go` from the pinned base with the current v2 test callers/helpers**, plus the recorded control overlay. It is not a pristine execution of the whole old checkout. This isolates the production bridge change while giving both variants the same custody oracle and cleanup helpers.

The overlay substitutes one armed `FreeLibrary` result/effect: it records the real module handle, sets the selected diagnostic code, returns `FALSE`, and deliberately leaves the real `LoadLibraryExW` reference intact. The next call uses Windows `FreeLibrary` and records successful release of that same owned module. No control hook is present in production source. These are controlled API-result/effect failures; the campaign did not induce a real kernel unload failure.

The module observations are sequential and limited to owned test fixtures. `GetModuleHandleExW` uses `UNCHANGED_REFCOUNT`; the observed borrowed handle is never freed. The combined carrier, attempt-count, same-HMODULE, and mapping checks do not establish a general concurrent module-identity theorem.

The overlay also counts entry to `wide` before its C allocation. Together with the reviewed common ready guard, its unchanged count during all three constructor calls demonstrates refusal before that input-conversion path. This counter is not a general tracer of every possible C call.

Two already qualified normal Rust artifacts were reused after exact comparison of all fourteen Rust/Cargo source inputs against the previous accepted normal build copy and comparison of both binary hashes:

- `owner_child.exe`: 271872 bytes; SHA-256 `9f8d05dda305af52d8fdeb20e176c40d024fa8bdc3ce4b531b881eb1904c51bb`.
- `mcphub_owner_ffi_spike.dll`: 158720 bytes; SHA-256 `82a04616b2bee14c0fcdb02dd4d4b4a6d795e502003dc58e0de899f1cf47d6cd`.

Rust was not rebuilt. Thirteen benign loader DLLs were built separately from the exact historical `loader-2026-11-14/fixture.c` inside the pinned legacy archive. The archive, extracted source, header, compiler, variants, and resulting artifact pins are bound in the evidence.

## 4. Original evidence and review

The original command runner and native owner/reader protocol were unchanged. The data-only receiver verified seven original campaigns: 45 commands and 90 stdout/stderr captures. It checked the original controller receipt bindings, command exit values, native direct-child reaping, zero active descendants, native handle closure, original reader retention and joins, end-of-file, capture closure, and raw byte counts and SHA-256 hashes.

Three original commands are intentionally unsuccessful. Their `command_success=false` and actual exit 1 remain visible in [qualification.json](qualification.json). Acceptance of an expected negative observation does not turn the observed command into a success.

The parent independently reviewed the frozen production/caller delta and the controls. Its separate data-only receipt reviewed the two functional campaigns: twelve commands, twenty-four raw captures, sixty-one source/artifact files, all three expected negative failures, the candidate results, and the ordinary six-root/fourteen-subtest result. That receipt is pinned as SHA-256 `0e076d62b52102158b29763b9fe370d9485181c112bd396e5a516b6043ec8d44`; it did not rerun the functional tests.

The data-only receiver for all seven campaigns completed with original receipt SHA-256 `3d99a1761d864db45ecdde3ceb3c8c7b7d046faf80b0e5a0629eece3d037fb00`. Full original receipts, raw captures, preparation records, native artifacts, controlled copies, and preimages remain preserved in the approved private qualification area. This public projection contains no machine paths, account data, raw private logs, or binaries.

## 5. Files and replay inputs

**Table 3 — Packet contents.**

| File | Purpose |
| --- | --- |
| [qualification.json](qualification.json) | Original receipt/capture pins, observed outcomes, source mutation binding, explicit applicability, and parent review |
| [source-hashes.json](source-hashes.json) | Exact qualified Go/header, controlled-file, fixture, reused artifact, and Rust source hashes |
| [source-delta.patch](source-delta.patch) | Exact seven-file source delta against the pinned base, with zero context |
| [control-template.json](control-template.json) | Exact controlled C/Go insertions and pre-format oracle text |
| [prepare-controls.py](prepare-controls.py) | Exact generator used with retained preparation records and preimages |
| [library_custody_oracle_windows_test.go.txt](library_custody_oracle_windows_test.go.txt) | Exact formatted oracle used through Go overlay; excluded from ordinary package compilation |
| [receive-originals.py](receive-originals.py) | Data-only verifier for the seven retained original campaigns |
| [SHA256SUMS.txt](SHA256SUMS.txt) | Packet hashes, excluding the manifest itself |

The generator takes the source checkout, the separate qualification runtime, and the template file. Its retained preparation records bind the old bridge preimage and current candidate before insertion. The generator inserts the C control after the bridge declaration, the counter at the start of `wide`, and the Go observation helpers after the original file; it writes separate baseline/candidate overlay mappings. Both generated Go files and the oracle were formatted before their final hashes were frozen.

Replay requires the recorded owned fixtures, matched normal artifacts, Windows AMD64/cgo toolchain, the original preparation records, and an isolated approved test area. The packet preserves the actual qualified recipe and its inputs; it is not a new installation or cross-platform harness.

## 6. Limits and remaining work

This closes only the retained-library and unload-error defect in the experimental caller under the stated contract and controls. It does not complete C as a whole.

The campaign did not rerun full standard/tagged suites, the release-metadata or identity/outcome fault families, other platforms, or installed product scenarios. It does not recover missing historical v6 originals, qualify unrelated a217 findings, change Go/Rust stop semantics, or resolve the separate B source/custody dependencies. Existing historical failures and originals remain retained with their original applicability.
