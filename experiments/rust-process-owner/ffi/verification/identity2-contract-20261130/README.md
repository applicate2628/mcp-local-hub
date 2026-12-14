# RUST-01: lossless identity failure presence

Status: SOURCE_ONLY_NOT_RUN. This candidate targets base
`69113bed50f1ef57b346b962c2bb2b6f077599d0` and requires the separate RUST-02
outcome correction when qualified with the current Go caller. No native Windows
zero-last-error occurrence is asserted.

## Contents

1. [Defect and decision](#1-defect-and-decision)
2. [Wire layouts and validity](#2-wire-layouts-and-validity)
3. [Compatibility](#3-compatibility)
4. [Lifecycle and custody](#4-lifecycle-and-custody)
5. [Required qualification](#5-required-qualification)
6. [Evidence scope](#6-evidence-scope)

## 1. Defect and decision

The legacy identity report stores query-error kind independently of query code,
but stores token-close failure only as its numeric code. Query failure 5 with
token-close failure 0 therefore has the same legacy bytes as query failure 5
without a token-close failure. Simply accepting zero in the old Go decoder
cannot recover the missing fact.

Add independently optional `mh_admit_identity2` and `mh_query_identity2`
exports. Their request/report version is 2 and their output adds one explicit
32-bit close-presence field. Keep the original callbacks, identity observations,
ABI1 outcome and legacy exports. The same native collection, admission and
read-only query actions serve both report revisions; legacy wrappers project
the completed result without repeating any native operation.

## 2. Wire layouts and validity

**Table 1. Windows AMD64 layouts.**

| Layout | Bytes | Fields and offsets |
|---|---:|---|
| `mh_out` | 48 | Existing ABI1 layout, unchanged by RUST-01 |
| `mh_identity` | 120 | Existing version 1 callback schema, unchanged |
| `mh_identity_report` | 24 | Legacy six 32-bit fields; no separate close presence |
| `mh_identity_report2` | 28 | size 0, version 4, stage 8, query kind 12, query code 16, close code 20, close-failed 24 |

Report2 size is exactly 28 and version is exactly 2. Its alignment is 4.
Query kind NATIVE denotes a query failure even if its signed raw 32-bit code is
zero. Other kinds require query-native-code zero. Close-failed is exactly 0 or 1;
zero requires close-code zero, while one preserves any raw close code including
zero. A close failure is permitted only at TOKEN. NONE and COMPLETE contain no
failure; PID through TOKEN requires a query failure or a TOKEN close failure.
Unknown presence values, stages and kinds are refused.

Callback identity metadata remains size 120/version 1. Report version 2 does
not relabel callback storage. The C header and Rust layout checks cover the
size and offsets independently.

## 3. Compatibility

**Table 2. Caller/producer combinations.**

| Caller | Producer | Result |
|---|---|---|
| Existing identity1 caller | Existing producer | Original legacy behavior |
| Existing identity1 caller | New producer, identity1 exports | Same 24-byte legacy projection; close-zero information remains limited |
| New Go identity caller | Old ABI1 or identity1-only DLL | DLL may load; requested identity operation returns unsupported before the native call |
| New Go identity caller | Producer with only the requested identity2 export | Uses that export; query/admission support are independent |
| New Go identity caller | New producer | 28-byte report preserves query and close presence independently |
| Raw caller gives v1 request or 24-byte report to identity2 | New producer | Exact version/size preflight refusal; no callback or admission attempt |

The loader does not automatically fall back to identity1, checked admission,
boolean admission, or a different query. After a proven local unsupported
response, an application can explicitly choose another supported operation.
An actual admission attempt is never replayed based on its result report.

The added exported Go field `IdentityError.TokenCloseFailed` is required to
interpret close-zero. Callers constructing this exported error themselves
should use named fields and set presence consistently. `Error()` includes the
boolean explicitly. `Unwrap()` uses query kind and close presence, retaining
`syscall.Errno(0)` as a present cause rather than inventing a nonzero code.
Two zero-valued causes remain two entries.

## 4. Lifecycle and custody

Observation failure blocks the callback. Admission observation is collected
inside the same one-shot native admission and consumes that attempt on failure.
A read-only query does not consume admission. Existing stop, finish, cached
terminal result, original owner and library lifetime behavior stays in place.
Report conversion performs no retry, replacement lookup or owner recreation.

The producer's old identity1 and new identity2 wrappers call one shared action
per operation. New Go code still copies the version-1 identity inside the same
synchronous call-scoped handle, under the existing owner mutex. No callback,
image pointer, token handle or Go pointer is retained across the call.

## 5. Required qualification

Source tests cover actual Rust error-to-report conversion for native query zero,
close-only zero, query 5 plus close zero, and both zero. They preserve existing
nonzero and non-native cases. A separate test documents the legacy projection
collision rather than falsely asserting that identity1 became lossless.

Native v2 tests must prove exact report preflight, no callback or consumed
admission on preflight rejection, repeated query before admission, version-1
callback metadata, denial of the original admission, query after denial,
single-use admission and refusal after stop. Existing native identity1 tests
remain applicable to the same shared lifecycle implementation.

The existing tagged Go foreign-response tests add the same four zero cases and
reject an unknown close-presence bit. They must assert the typed error and raw
codes, explicit error text, independent unwrapped causes and zero callback
invocations. Admission-failure cases must still settle the original explicitly
stopped owner; query-failure cases must permit a later explicit identity2
admission on that same owner. No failed query may expose a partial observation.

Existing ordinary identity/query tests, old-DLL unsupported tests, and a
query2-absent/admission2-present DLL check are required. No synthetic report
case proves that Windows naturally returned last-error zero. Fixture producers
must be separately pinned and disclosed as controlled response mutations.

## 6. Evidence scope

This document records the design and required checks, not completed execution.
The source manifest records exact preimages and candidate bytes. Native builds,
formatting, fixtures, test outcomes and process/reader closure require separate
receipts before this candidate is accepted. Earlier identity1, query1 and
a217/current-head review records retain their original applicability; they are
not relabeled as identity2 acceptance.
