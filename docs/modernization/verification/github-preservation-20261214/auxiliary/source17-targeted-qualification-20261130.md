# Source17 functional repair — scoped qualification

## Contents

- [Source and owner](#source-and-owner)
- [Corrections reviewed](#corrections-reviewed)
- [Received verification](#received-verification)
- [Remaining acceptance](#remaining-acceptance)

## Source and owner

The candidate is `0e7abb4ff5a30b9a77274e7fc27c1c24cc3e5a3d`, tree `8e7c462a98e7d02154016ff438b7d3be55bc0360`. Git commit objects show eleven successive commits after the existing [PR #666](https://github.com/applicate2628/mcp-local-hub/pull/666) head `ac5fc23b75963c1b5a28294cbda5bdb90db8d893` (tree `150e7f079b0133d9436f8bc03f4256b3be1ef195`). The complete difference changes 31 paths; its 98,832-byte full-index binary-capable patch has SHA-256 `6f5b7a24b9deb18d83c591e90df853cb128328f3145ccc21aa5e34308eef21f7`.

Source14 is a separate branch from the same Source12 base. Its runtime evidence is not transferred to Source17. Existing [PR #664](https://github.com/applicate2628/mcp-local-hub/pull/664) remains the composition reference; [PR #627](https://github.com/applicate2628/mcp-local-hub/pull/627) remains the qualification evidence owner. No duplicate PR is required.

## Corrections reviewed

The complete Source16→Source17 difference was reviewed: 13 paths, 29,139 bytes, SHA-256 `0753739f4c1fc3fbc5ebb94433bc656720e9d372f1959886777147135361742b`. It addresses the ten identified Source16 groups without weakening their behavioral assertions.

**Table 1 — Source16 failure groups and Source17 changes**

| Group | Failed roots | Change |
| --- | ---: | --- |
| Serena migration | 14 | Use known `uvx` native-preparation manifests while preserving complete versus short command prefixes. |
| Reconcile fixtures | 20 | Disable built-in route seeding only inside the selected isolated fixtures. |
| Cold recovery | 2 | Bind the operation's context, journal allowance and evidence owner for direct rollback calls. |
| PE canonicalization | 2 | Use transaction and complete-set fixtures that reach the intended PE-role and replacement gates. |
| No-client dry run | 1 | Allocate an available port through the existing helper. |
| Corrupt intent | 1 | Require the intent filename and the retained `json.SyntaxError`. |
| Pipe DACL | 1 | Inspect parsed DACL trustees rather than matching the descriptor's owner text. |
| GUI autorun OFF | 1 | Retain the final projection callback after the early pair projection. |
| Journal fault injection | 1 | Mark the explicitly injected reader non-default. |
| Native workspace producer | 1 | Remove the unsupported `--backend serena` flag. |
| **Total** | **44** | **61 failed terminal records, including subtests, in the historical Source16 run.** |

The additional one-file oracle patch is based on Source17's `internal/cli/windows_product_pair_test.go` blob `3aa9b8c73af535186a1af524e7da5db42be48236`. It requires exactly one injected write/read call and retention of both the existing preparation category and the exact injected cause through `errors.Is`. The unprepared-state and unchanged-prior-byte assertions remain. This tests the existing `%w`/`Unwrap` contract. Patch SHA-256: `815f528f19c0886be3b1ca1a0614e435d1cebe7b01ab0aaa1eb3fa65a2b82c99`.

## Received verification

On exact Source17 plus that test-only overlay, five roots and eighteen subtests passed, with no failures or skips: partial prior cold recovery, non-upgrade cold recovery, PE canonicalization, replacement refusal, and journal write/read failure handling. These tests use isolated files and test task backends; synthetic PE images are not executed.

Restoring the old `journalReaderDefault=true` marker in a separate negative overlay made the read subtest fail with `read failure did not retain its injected cause as preparation failure: <nil>` while the write subtest passed. Thus the successful candidate observes the intended fault instead of accepting an unrelated preparation failure.

The ordinary campaign completed with seven commands and fourteen original output readers closed, direct children reaped, Job active counts zero, and no termination, timeout, or native/I/O error. All 22 observed input hashes agreed across six command boundaries. `git apply --check` passed; `gofmt -l` produced zero bytes; the Source17 worktree remained unchanged. Receipt SHA-256: `d7e911e447337d9f84f4124185c39948d8f47b9d681b0ade839d29d01c4c4f20`.

The second host campaign passed twenty reconcile roots, the DACL root and the no-client check/dry-run root: twenty-two roots and four subtests, with no failure or skip. All four commands and eight original output readers closed; fifteen input hashes agreed across three command boundaries. Its receipt SHA-256 is `54f90924668a1df8287e06577ec642adb1c31efbcda055b0c262cf9517be5c01`; the 4,008-byte stdout has SHA-256 `9205e5eb04cdbc65c5075f78c460f106fcfc6718729109326ae05f66b8cdad61`.

Together these two disjoint host selections passed **27 roots and 22 subtests** on the same source and positive test overlay. The negative control remains separately recorded as the intended failing read case.

## Remaining acceptance

The ordinary and tagged complete repository commands are not accepted by this scoped evidence. The corrupt-intent and GUI command roots require a qualified executing Product; the workspace producer and fourteen migration roots require actual native Serena preparation. The existing Sandbox acceptance owner continues that work separately on frozen Source17. Historical HELD runs and their resources remain unadopted.

This note records the exact prepared source and received targeted evidence. It does not claim installed A acceptance, full B qualification, platform coverage, or release readiness.
