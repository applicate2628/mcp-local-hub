# Native failure presence in ABI1 outcomes

## Contents

1. [Decision and scope](#decision-and-scope)
2. [Wire values](#wire-values)
3. [Compatibility](#compatibility)
4. [Verification boundary](#verification-boundary)
5. [Sources](#sources)

## Decision and scope

RUST-02 is a mismatch between the existing Rust encoder and the earlier header/Go decoder. Rust already returns `MH_NATIVE` for `Some(0)` and sets a cleanup-mask bit for a `NativeFailure` whose code is zero. The numeric value is diagnostic data; the call status or mask bit records that the operation failed.

Correct the ABI1 value contract and its common Go decoder to retain that distinction. Keep the 48-byte `mh_out`, version 1, export signatures, status values, slot order and original Rust encoder unchanged. No replacement OS code, extra owner state, automatic cleanup retry or additional process engine is introduced.

This is a value-contract correction, not a native reproduction of Windows returning failure with last-error zero. The independent RUST-01 identity-report limitation needs its own versioned representation because its legacy token-close field has no independent presence bit.

## Wire values

**Table 1. Failure presence and payload.**

| Field or status | Presence rule | Numeric payload |
| --- | --- | --- |
| `MH_NATIVE` | The returned status denotes a native failure | `native_error` preserves the raw signed 32-bit code, including zero |
| Other call statuses | No native-error payload is present | `native_error` must be zero |
| Cleanup mask bit 0 | Closing the thread handle failed | `cleanup_codes[0]` preserves its raw code, including zero |
| Cleanup mask bit 1 | Closing the process handle failed | `cleanup_codes[1]` preserves its raw code, including zero |
| Cleanup mask bit 2 | Closing the Job handle failed | `cleanup_codes[2]` preserves its raw code, including zero |
| An unset cleanup bit | That slot has no reported failure | Its unused code must be zero |

A nonempty cleanup mask still requires `MH_CLEANUP_FAILED`. That terminal state still requires a known root exit, diagnostic PID and no active members. Unknown status/state/flag/mask bits and nonzero unused fields remain invalid. `MH_OK` with `MH_CLEANUP_FAILED` remains a successfully delivered failed-cleanup observation.

The Go `CallError` retains `Status=MH_NATIVE` and `Native=0`; it does not turn the failure into a nil error. A validated `Outcome` retains root exit and each failed cleanup slot independently of the associated code.

## Compatibility

**Table 2. Caller and producer combinations.**

| Caller | Existing or updated ordinary DLL | Result |
| --- | --- | --- |
| Earlier strict Go decoder | Previously valid nonzero-code or successful value | Existing interpretation is unchanged |
| Earlier strict Go decoder | Native-zero or cleanup-zero value | Existing decoder rejects it as `ErrInvalidOutcome`; this was already possible with the original producer |
| Corrected Go decoder | Previously valid value | Existing interpretation is unchanged |
| Corrected Go decoder | Native-zero or cleanup-zero value | The status/mask preserves failure presence and the raw zero is retained |

There is no new producer capability to negotiate: the ordinary Rust encoder already emits the values being admitted. The accepted set expands only to these already-representable failures, without changing byte layout or reinterpreting a successful value as a failure.

A malformed observation never revokes an independently transferred owner or a cleared release slot. The existing Go `Release` updates library custody after native deallocation even when response decoding returns an error. Terminal native cleanup remains cached; neither accepting the zero-code receipt nor releasing the wrapper retries consumed handle values.

## Verification boundary

Preparation state: **SOURCE CANDIDATE; NATIVE EXECUTION NOT RUN**.

The existing Rust conversion tests now include native code zero in ordinary and create classification, and all nonempty close masks with nonzero, all-zero and mixed code vectors. Existing Go value tests accept the same presence/code combinations and continue rejecting stray unmasked codes.

The existing opt-in response-fixture tests distinguish the former `native-no-code` and `cleanup-no-code` cases from malformed metadata. They cover finite/context finish, retained terminal observations, repeated cached finish, owner release and library unload. Zero close masks use `valid-zero-cleanup-N` for N=1..7; the old `cleanup-no-code` fixture remains an alias for mask 1. The release-response test accepts a separate `release-native-zero` fixture and verifies that a second release does not reuse the cleared pointer.

These serialized-response fixtures must retain real child creation, settlement and allocation release. Their injected numbers are not evidence of actual `CloseHandle` or release failures with OS code zero. The existing core's cached-close and protected-native-close checks remain separate evidence with their original source applicability.

## Sources

1. [Original full a217 review](../stdio-consumer-2026-11-26/continuation-363b/full-a217-review/RUST-ABI-REVIEW.md), finding RUST-02 and its bounded acceptance criteria.
2. [ABI1 header](../../include/owner_v1.h), [unchanged Rust encoder](../../src/lib.rs) and [conversion tests](../../src/tests.rs).
3. [Common Go outcome decoder](../../go/outcome_windows.go), [value tests](../../go/outcome_windows_test.go), [serialized-response tests](../../go/outcome_faults_windows_test.go) and [release custody test](../../go/faults_windows_test.go).
