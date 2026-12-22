# A01 read-only result getter: bounded qualification

## Contents

1. [Result and scope](#result-and-scope)
2. [Implemented observations](#implemented-observations)
3. [Native qualification](#native-qualification)
4. [Build composition and registry](#build-composition-and-registry)
5. [Remaining limits](#remaining-limits)

For the complete JSON contract and portable physical module/workspace/overlay
recipe, see [INTERFACE.md](INTERFACE.md).

## Result and scope

The six accompanying Go files implement a read-only A01 DATA getter against
full source commit `c9e3be924f32a0e639ef0ac94234f9a586f0fa7a`, tree
`5fdf526a8b89008624efadfd0f98287d5045398d`, plus the tagged API overlay.
The physical staging module is `mcp-local-hub/a01-result-getter` and uses the
exact source checkout as a workspace module. Production source stays unchanged.

The exact composition compiled with normal Go vet checks and passed 26
addressed test/subtest outcomes. A separate empty native fixture verified real
qualified absence and original reader/command closure, followed by the expected
refusal with the same baseline. This is not installed A01 acceptance or
qualification of the whole public PR branch.

The getter launches no Product, selects no recovery route, emits or replays no
events, removes no files, changes no tasks/settings and terminates no processes.
Its readiness path uses the existing authenticated `status` exchange. A getter
result cannot replace the original controller's Product exit, process wait,
capture ownership or route/fleet admission.

## Implemented observations

**Table 1. DATA contract.**

| Axis | Implemented behavior |
|---|---|
| Before | Original observed receipt presence/bytes/digest; all three recovery leaves; bounded event baseline; final unchanged receipt/recovery readback |
| Receipt | Existing `cli.DecodeUpgradeReceipt`; current V3/current nested V2 arm; exact expected build, registry projection, artifact hashes, metadata, machine and paths |
| Freshness | New transaction and receipt digest relative to the retained baseline; a transaction already in before event data is stale |
| Event | Actual producer mapping through the existing pure event codec; exact original receipt SHA and timestamp; pending, active and rotated carriers; identical retries are one event |
| Ambiguity | Duplicate JSON identities, incomplete/truncated rows, conflicting target events, newly observed competing commits and changing final receipt/recovery refuse acceptance |
| Recovery | All three production leaves observed; any presence blocks acceptance; selected source-defined header fields remain diagnostic DATA, not full recovery validation |
| Current peer | Observed occupied owner, checked independent native identity, same-connection authenticated readiness, actual connection Close result, final unchanged occupied owner |
| Resources | Original `ResourcesFinalized()` and `ValidateAbsence()` results; errors and readiness DATA remain separate |

The actual committed event producer supplies `body.schema=upgrade-receipt-v3`.
The separately declared `WindowsProductPairCommittedSchemaV1` is not that value.
Expected bytes include the producer's original `installed_at` and terminal LF.
A verified pending carrier is publication DATA even if it has not been replayed
into the append log.

The minimal API bridge is built only with `windows && a01_getter`. It retains the
production observed-reader builder and policy while suppressing audit fallback
output. A legacy no-op audit sink would lose native CloseHandle failures because
that path has no observation builder. The readiness bridge reuses the original
status exchange and retains its original connection Close return. It forwards
the original `Fd()` interface only when the actual connection provides it.

## Native qualification

**Table 2. Received evidence and applicability.**

| Evidence | Outcome | Applicability |
|---|---|---|
| Initial overlay-only command package | FAIL; all original commands CLOSED | Standard vet could not enter a virtual-only directory; retained as tooling evidence |
| Physical module without registry linker input | FAIL; all original commands CLOSED | Actual production codec refused its missing compiled registry; retained as dependency evidence |
| Physical module, exact registry, API overlay | PASS; 26 test/subtest outcomes; standard vet enabled | Exact full source + overlay + recorded module/workspace/linker composition |
| Ordinary observer build | PASS | `a01_getter`; built only, no installed run |
| Separate native fixture build | PASS | `a01_getter,test_state_path_env`; existing explicit test namespace seam |
| Empty native fixture before | Exit 0; accepted DATA baseline | Ten actual qualified absence observations, actual read resources finalized |
| Same empty fixture after | Expected exit 1; DATA refused | Exact retained baseline; no receipt, committed event or accepted peer |

The two native fixture invocations used the unchanged original ordinary guard's
`stdin_path` mechanism. Both original processes, four output streams and two
stdin writers closed, with input EOF/delivery/close/join received. The state tree
was empty before and after. No live peer readiness exchange was reached.

The standard native fixture succeeded as an experiment because the after call
correctly failed. Its nonzero getter outcome remains in the original evidence.
The ordinary observer was not executed against installed state.

The actual compiler was `go1.27.4 windows/amd64`; `go 1.26.2` is the module
minimum. Dependencies came from the existing cache with offline, read-only
module configuration and isolated compiler cache/temp. Normal vet and original
guard policy remained enabled. No extra checks followed the two native calls.

## Build composition and registry

The source files are stored as `.go.txt` in this evidence package. Copy the
`cmd` and `bridge` files into the physical staging module and remove only the
final `.txt` suffix. Their bytes must match the recorded formatted-source
SHA-256 values. Use the accompanying `go.mod`; set the workspace and API-only
overlay paths to the actual admitted source and staging locations.

The successful recipe uses a physical command package in a separate staging
module, a workspace containing the exact source checkout, and an overlay for
the two API bridge files only. This preserves the source checkout's local
`go-winio` and `flock` replacements and Go's internal import boundary. The
obsolete virtual-only package recipe must not be used.

Both the addressed test run and build supply the existing
`mcp-local-hub/internal/binaryadmission.compiledWindowsProductRegistryBase64`
linker operand. The original builder defines it as Base64 of exact validated
registry UTF-8 bytes. The received operand contains 827 bytes, SHA-256
`5e979049615428188bc345c1f08e1e58a10a3d29e498d41abec98cd05b91839f`.
Its source bytes and builder are bound by original Product build receipt
`032ca90cab19064e6100524d9161fa48baa5f60689467cd661183b6e72a34854`,
and the registry equals the C9 checkout's file byte for byte.

A separate read-only `go version -m` of the previously accepted Product binary
did not expose ldflags. The registry operand was received from the original
build's pinned source bytes using the read builder mapping; it was not extracted
from build info. Neither Product nor its builder was executed in this work.

`QUALIFICATION_PUBLIC.json` records exact formatted source, binary, composition,
registry and original evidence digests without private native paths. The full
native configs, captured commands, inputs, outputs, original FAIL/PASS receipts
and root receiving results remain retained privately for review.

## Remaining limits

The pending directory is not enumerated. Exact expected pending plus bounded
active/rotated observations do not prove absence of every concurrent transaction.
The original controller must retain its actual before output and admit only its
own intended operation. A matching baseline digest is DATA consistency, not
proof of baseline provenance or original creator authority.

The byte snapshots show identical receipt/recovery at two observed endpoints;
they do not establish a hostile-writer lock. Current peer readiness means initial
reconciliation was scheduled, not that the whole fleet is healthy. Receipt and
event task-set digests are consistency within one issuer, not independent task
XML/calendar validation.

The native fixture uses the existing test namespace tag to avoid canonical
installed supervisor-intent reads. It does not qualify production KnownFolder
allocation/free behavior or successful live IPC. Recovery schemas remain
diagnostic-only; no recovery authority, installed scenario, original A01
foreground receipt, saved-fleet admission, external review or overall A–D
completion is asserted.
