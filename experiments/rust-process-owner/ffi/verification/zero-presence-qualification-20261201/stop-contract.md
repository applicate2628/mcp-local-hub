# Go/Rust stop receiving contract and raw exit codes

This records the existing real-consumer test contract. It does not change an external exit-code API or claim a new Go/Rust Product comparison. Original owner completion, initiating cause, primary cancellation and raw root exit remain separate facts.

## Contents

1. [Exact source and scope](#1-exact-source-and-scope)
2. [Three scenarios](#2-three-scenarios)
3. [Terminal receiving](#3-terminal-receiving)
4. [Raw exit compatibility](#4-raw-exit-compatibility)
5. [Evidence and remaining limits](#5-evidence-and-remaining-limits)

## 1. Exact source and scope

The source is [the saved real-consumer test](../stdio-consumer-2026-11-26/continuation-363b/testdata/zz_rust_adoption_stdio_consumer_windows_test.go), 11107 bytes, SHA-256 `c7218f274e9ef00906eff79975ca439f48974ef0fd9593f7198fc27a65a7b6c8`. It binds private commit `3ebe335a2f666a5279d7fafc31a6f4dc3feedff4` and Rust DLL mark `dfa87a10a39e9110cda735ae6a987bfa64b03446529072710723e9b6ea0dca56`. Neither is silently replaced by the current FFI qualification inputs.

Both arms use production `NewStdioHost`, the same unmarked helper image and its measured SHA-256. The compiled backend selection differs. The test retains the actual original process identity and rejects replacement through a constructor, launch capability or loader seam. The workload uses the existing JSON-RPC helper and in-process handler; a separate MCP initialize exchange and external network listener are outside its scope.

## 2. Three scenarios

**Table 1 — Initiating event, primary outcome and raw exit.**

| Scenario | Actual operation | Required primary outcome | Required raw exit |
| --- | --- | --- | --- |
| `healthy-after-canceled-observers` | Pre-canceled source/member/stop observations; 64 successful RPCs; then an explicit stop with a live observer | `nil` | Record the actual value; the test does not require zero |
| `final-reply` | One RPC, final reply and natural child exit; receive the same original | `nil` | Known raw exit **0** |
| `lifetime-cancel` | One RPC, cancel the original service lifetime, receive ChildExited and the same original | Preserve `context.Canceled` through `errors.Is` | Record the actual value; the test does not require zero |

Canceling an observer is not cancellation of the service lifetime. The first two pre-canceled observers return no source/observation and `context.Canceled`; the pre-canceled `StopObserved` returns Pending and `context.Canceled`. The test requires `owner.stopStarted == false` and then completes 64 RPCs through that same live owner. Lifetime cancellation is a separate operation in the third scenario.

## 3. Terminal receiving

**Table 2 — Required facts from the source contract.**

| Area | Exact requirement |
| --- | --- |
| Stop observation | `stopErr == nil`, Complete, native attempt performed, non-nil native settlement |
| Original identity and wait | Known root wait, no root-wait error, same PID/native birth identity and retained original owner |
| Original time bound | Nonzero original deadline; complete evidence arrives before that same deadline |
| Owned workers | Root, stdout, stderr, watcher, lifetime, stop, input joined and ChildExited: eight explicit completion signals |
| Owned files | Every original `owner.files` entry has no close error, an invalidated descriptor and a closed/invalid-handle Stat result; the historical reporter records six file closes |
| Native snapshot | No native error, same root identity, handles closed, root wait known, final active count zero |
| Process tree | `OriginalJobExited OR (MembersExited AND AccountingKnown)`; retain every individual false or unknown field |
| Repeat receiving | Same terminal native object, RootWait, identity and deadline; no replacement invocation or renewed deadline |

The ten-second observer timeout bounds the observer. It does not replace the original two-second stop or five-second natural-drain deadline described by the test. A root exit alone is not evidence of tree completion, output EOF, descriptor closure or worker joins.

## 4. Raw exit compatibility

The [historical consumer-v6 report](../stdio-consumer-2026-11-26/continuation-363b/consumer-v6/README.md) reports final-reply Go 0 / Rust 0, and explicit stop or lifetime cancellation Go 1 / Rust 0. These remain published historical observations: the exact old v6 original captures have not been recovered in the current receiving scope. Reading the report or test source does not replace them.

The source requires raw zero only for natural final-reply. For an explicit stop, successful receipt of terminal resources may coexist with raw exit 1. For lifetime cancellation, fully received closure may coexist with `context.Canceled`. Neither fact turns an original exit 1 into exit 0 or cancellation into a successful service result.

A reviewable report keeps the actual initiating scenario, primary error/cancellation, root-wait known flag and raw exit value, observer error, native tree/accounting/handle facts, owned I/O/worker results, original identity and original deadline. The initiating scenario comes from the received operation, not from guessing its cause from the exit code. This is an evidence projection of the existing contract, not a new production API or a normalization rule.

## 5. Evidence and remaining limits

The [current complete ordinary FFI trace](ordinary-full-20261201.jsonl) and [its receiving summary](ordinary-full-20261201.json) include actual passing roots for independent observer cancellation, retained deadlines, blocked-writer custody, descendant settlement, unread final output, and separate cleanup outcomes. This Windows amd64 Go FFI package is not a new two-backend Product campaign.

The raw-zero and close-error controls elsewhere in this qualification retain their synthetic scope. They do not establish naturally occurring failing Windows operations. GT2's actual native FreeLibrary failure, missing native metadata/cleanup combinations, old v6 original recovery, Unix/ARM64 and broader Product/API compatibility remain open. An external CLI exit-code promise, if required, needs its own explicit contract and evidence.

The source contract was read and accepted separately from the complete ordinary FFI run. The original contract document and the independent receiving record are hash-bound in `ordinary-full-20261201.json`; source review is not relabeled as a native test result.
