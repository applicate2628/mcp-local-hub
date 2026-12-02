# Owned test I/O: strict receipt and bounded endpoint cleanup

**Result: the focused correction is accepted on Windows amd64.** All five
ordinary I/O roots passed with the race detector. Four controlled timeout cases
retained their actual FAIL results and process exit 1; their original readers
and closers were then received. The explicit endpoint interruption control
passed and preserved its expected I/O error. The negative command was not
relabelled as a successful Go test run.

The baseline is `cfd43402251b5840a0271ac7b67fb2cc037b8972`. The repository change
is confined to `ffi/go/io_lifecycle_windows_test.go`. The existing `pipeEOFReader`
helper, Go bridge, Rust sources, ABI, ordinary DLL and child executable are
unchanged. This packet is independent of the separately received
[cleanup/Release combination fixture](../cleanup-release-combination-20261201/README.md).

## Contents

1. [Defect and correction](#defect-and-correction)
2. [Native results](#native-results)
3. [Original process and stream receipt](#original-process-and-stream-receipt)
4. [Source and artifact binding](#source-and-artifact-binding)
5. [Evidence and reproduction](#evidence-and-reproduction)
6. [Limits and remaining work](#limits-and-remaining-work)

## Defect and correction

`beginOwnedIO` previously called an endpoint's `Close` synchronously in cleanup
before creating its three-second receive timer. A blocking close therefore
escaped the intended local cleanup deadline. The two explicit interruption
callers likewise closed their endpoint before entering `await`. Finally, a
`select` between an available result and an expired timer could accept a result
received after the work deadline.

The correction reuses the already reviewed `pipeEOFReader` contract from
`stdio_windows_test.go`. Cleanup records its absolute deadline before launching
the one asynchronous close. It retains the same read and close channels and
checks the time of receipt even when a result is ready. Timeouts are sticky:
late physical receipt does not turn a failed operation into success, restart
its budget, or issue another close.

`joinedIO` stores its `ioOutcome` before the original reader sends completion;
receiving that completion establishes the ordering needed to read the result.
An expected read/write error belongs to that result. The helper's completion
callback returns nil so that an expected `os.ErrClosed` is not incorrectly
classified as cleanup failure. `closeAndAwait` replaces the two synchronous
close-then-wait call sites. Cleanup is registered before the reader starts.
The unchanged source owner is described in the earlier
[EOF watchdog qualification](../eof-watchdog-20261130/README.md).

Each normal caller performs one live `await`. A later cached result is rejected
if work or cleanup previously timed out. If cleanup remains incomplete, the
test reports failure while retaining its original channels; the original
native test-process owner remains the final containment boundary. This change
does not invent a new pipe/pump framework or silently abandon a failed owner.

## Native results

Table 1 lists every ordinary root selected by the final command. Each has one
RUN and PASS record, no subtests, no SKIP, and no race diagnostic.

| Ordinary root | Actual result |
| --- | --- |
| `TestIOCancelWaitDoesNotCloseBlockedWriter` | PASS |
| `TestIOCanceledObserverCanResumeNormalDrainWithoutStop` | PASS |
| `TestIORootExitIsNotOutputEOFWhileDescendantLives` | PASS |
| `TestIONativeSettlementDoesNotDiscardUnreadFinalBytes` | PASS |
| `TestIOEndpointOwnerCanInterruptReadWithoutStoppingChild` | PASS |

The ordinary package returned 0 in 1.317 seconds of reported package time.
The complete Go command, including compilation, took 44.924 seconds. It used
`-v -json -race -count=1 -p=1 -parallel=1 -timeout=45s`, with a separate
120-second outer command budget.

Table 2 distinguishes expected failure from successful qualification of the
failure behavior. The four failing subtests leave their two parent roots and
the package failed. The interruption root passes. These are actual test results.

| Control | Actual test result | Received observation |
| --- | --- | --- |
| `TestOwnedIOControlledTimeouts/reader` | FAIL, expected | Reader delivery held beyond work and cleanup deadlines; after gate release the same read/close results were received, one close attempt, timeout preserved |
| `TestOwnedIOControlledTimeouts/closer` | FAIL, expected | The original closer held before physical close; after gate release both originals received, one close attempt, timeout preserved |
| `TestOwnedIOControlledStickyDeadline/work` | FAIL, expected | Ready completion received with expired work budget; cached `await` cannot report success |
| `TestOwnedIOControlledStickyDeadline/cleanup` | FAIL, expected | Ready original channels received after expired cleanup deadline; repeated receipt keeps the same deadline and failure |
| `TestOwnedIOControlledInterruption` | PASS | Actual endpoint close receives the original read error; repeated receipt preserves it and performs no second close |

The held controls use real Go pipes and explicitly controlled delivery/close
gates. Their 10-second escape mechanism did not fire. Each failed after the
three-second work plus three-second cleanup interval; cleanup released and
joined its original gate controller and received the original read and close.
The late cases use controlled ready channels to test the strict receipt rule.
They do not claim naturally occurring kernel failures.

The controlled command returned **1**, with `command_success=false`, and the
package reported FAIL in 12.029 seconds. Its complete command took 23.979 seconds.
It used the same race and serial settings, `-tags=ffi_owned_io_controls`, the
three named control roots, a 30-second Go timeout and a 90-second outer budget.
All five `OWNED_IO_CONTROL_PASS` observation records occurred exactly once;
these markers describe the oracle's observations, not a rewritten test status.

## Original process and stream receipt

Table 3 records the two original cohorts. Source preparation and runtime
acceptance are separate records; the original preparation status remains a
historical pre-runtime statement.

| Cohort | Actual command exits | Captures / joins | Capture bytes | Immutable input maps |
| --- | --- | ---: | ---: | --- |
| Prepare, format and freeze | `[0, 0, 0, 0]` | 8 / 8 | 185 | 3 × 57 pins |
| HEAD, admission, ordinary, controls, readback | `[0, 0, 0, 1, 0]` | 10 / 10 | 14287 | 4 × 91 pins |

All nine original processes were reaped, their Windows Jobs reached zero active
processes, and native handles closed without wrapper termination. Every original
stdout/stderr worker reached EOF, returned from pipe and capture close, and was
joined. All runtime stderr captures were empty. The two outer controllers
returned 0 and closed their capture handles. The runtime controller took
69.604 seconds. Its exit 0 means the declared command outcomes and closure were
received; it does not erase the expected controlled child exit 1.

The existing generic original receiver checked native closure, exact raw captures
and complete input maps before the semantic receiver examined the Go JSON.
Root independently repeated that DATA-only receipt against the same originals.
No second native test run was generated for review.

## Source and artifact binding

Table 4 gives the central byte identities. The complete 45-file baseline source
map, unchanged 14 Rust/Cargo inputs, process projections and original receipt
bindings are in [evidence.json](evidence.json).

| Object | Bytes | SHA-256 |
| --- | ---: | --- |
| Exact baseline I/O test source | 8881 | `797fdd4b33b40e14264d8e107d488a649e14cad500f9002f60803d21a970f74b` |
| Qualified I/O test source | 9418 | `e9f62dfa0bd6ac0f606abaafc6f0bdf41248efa3345f9cb3e4cae09482931c8e` |
| Existing normal DLL | 160256 | `94728e98bb303298c6fe476f6e2ceed34236660db0f9c4ab9f91a40a007f6e5b` |
| Existing child executable | 271872 | `ddd93967bc69580807b4aa3c9037c7b5cd18cc33e66f49c2037145006eda48fe` |
| Runtime receipt | 105782 | `e678534dca3eff208bfa00b4b2a23c2b13ef9253a7aafcdd523d4dd644fc9896` |
| Original runtime controller receipt | 242 | `5d9bafe2ffafd68f29633d040427ca1280ec7319f93e301cbd915f0fe5ba7574` |

The isolated Go/header copy contained 29 files: 28 baseline inputs with one
replacement, plus one explicit control overlay. Native gofmt left the actual
I/O correction byte-identical and added one alignment space to the control
source. The published control is the exact formatted source used by the tests.
The source map is a [portable projection](source-freeze.json) bound to the exact
original freeze, SHA-256 `f551b3bbaa0942f23f4d5ce1f5baa2539330fadf2cf9d76621b763ab2ca19e68`.

No Rust build was repeated. The normal DLL and original child were hash-checked
along with their previously received source and artifact bindings. Offline
module resolution and the existing toolchain/cache were used. Temporary files
were isolated on D:. Inherited `MCPHUB_*` selectors were cleared; only the normal
DLL and child selectors were set, with no native fault profile.

## Evidence and reproduction

- [qualification.json](qualification.json) is the exact semantic receiver result.
- [ordinary-events.jsonl](ordinary-events.jsonl) and
  [controlled-events.jsonl](controlled-events.jsonl) are the exact original Go
  stdout bytes, including all real PASS/FAIL records.
- [source-delta.patch](source-delta.patch) is the zero-context projection of the
  single source change. The full before/after source is pinned in Table 4.
- [owned_io_receiving_controls.go.txt](owned_io_receiving_controls.go.txt) is an
  opt-in overlay, stored as text so ordinary package discovery does not include
  it. In an isolated copy only, materialize it as
  `ffi/go/owned_io_receiving_controls_test.go` and use the explicit build tag.
- [receive_io.py](receive_io.py) is the exact DATA-only semantic receiver. It
  requires `-I -S -B` and the retained generic receiver with SHA-256
  `571d391a2b1377fef8f93ee8f8abb93f12ffbb2ad652a6d35f791d2c0ed9ae1e`.
  Its `--config`, `--original`, `--maps` and `--receiver` operands refer to the
  already retained originals. It starts no native tests or subprocesses.

The complete native configs, source copy, maps and original captures remain in
Wave's `c631-owned-io-receiving-20261201-pipeline-v1` packet. The portable JSON
projections preserve their hashes and scope; they do not replace the originals
or assert a new execution when copied. The commands and distinct work/cleanup
budgets are recorded in `evidence.json`. Reproduction requires an isolated
Windows amd64 copy, the pinned normal DLL/child, and the exact source map.

## Limits and remaining work

This closes the two synchronous endpoint-cleanup gaps and the selected
`beginOwnedIO` receipt path. It does not claim a pristine old-code counterfactual
campaign; the earlier EOF helper controls retain their own recorded scope.
The previous full ordinary package remains bound to its earlier source cohort;
this final change was qualified through the five affected ordinary roots and
explicit failure controls, not a repeated full package.

The real cleanup-failure plus malformed-Release combination has its separate
fixture source and DLL. Its Rust afterimages must never replace ordinary source.
Exact old-v6 originals, natural FreeLibrary failure for GT2, remaining applicable
stop/closure contracts, broader reader compatibility and platform qualification
retain their existing status. Full root standard/tagged regression and installed
Hub acceptance belong to their separate plan branches. This result does not
complete the whole C block or all PR #631 acceptance.
