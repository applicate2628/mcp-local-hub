# Cleanup failure and malformed Release: received native qualification

**Result: scoped PASS.** On Windows amd64, the existing qualification DLL passed
`TestNativeCleanupReleaseMetadataPreservesCustody` in both `finite` and `context`
modes with the race detector enabled. The original process, Job, stream and
reader results were received before parsing the test events. This closes this
specific combination scenario, with zero FAIL and zero SKIP.

## Contents

1. [Scope and fixture boundary](#scope-and-fixture-boundary)
2. [Observed behavior](#observed-behavior)
3. [Commands and original closure](#commands-and-original-closure)
4. [Source and binary identity](#source-and-binary-identity)
5. [Evidence and reproduction](#evidence-and-reproduction)
6. [Limits and remaining work](#limits-and-remaining-work)

## Scope and fixture boundary

The baseline is published commit
`cfd43402251b5840a0271ac7b67fb2cc037b8972`. Its ordinary DLL and source files remain
unchanged. An already built, separately retained qualification DLL was reused;
the build was not repeated to run or receive this test.

**The two Rust afterimages in `fixture/afterimages` are controlled fault
fixtures, not production corrections. Do not apply them to the ordinary
`experiments/rust-process-owner/ffi/src/lib.rs` or `src/windows.rs`.** The FFI
afterimage deliberately sets the Release response's layout size to 47 after
encoding its real terminal result, then uses the unchanged deallocation and
slot-clearing logic. It also exposes original slots only so the fixture can
induce and recover real native close failures. The native afterimage adds the
matching observation method. Both are applied solely to a disposable source copy.

The opt-in Go fixture requires `windows`, `amd64`, `cgo`, `ffi_native_faults` and
`ffi_faults`, and explicitly refuses missing `protected-close` /
`release-metadata` environment selectors. The ordinary allocation and
deallocation algorithms, Go bridge and existing test helpers are reused.

## Observed behavior

Table 1 records the two actual child identities and their original outcomes.

| Mode | Original child PID | Root exit | State | Active | Cleanup mask | Native cleanup codes |
| --- | ---: | ---: | ---: | ---: | ---: | --- |
| `finite` | 61740 | 259 | 3 (`cleanupFailed`) | 0 | 7 | `[6, 6, 6]` |
| `context` | 13812 | 259 | 3 (`cleanupFailed`) | 0 | 7 | `[6, 6, 6]` |

The three native codes were measured by the fixture's protected-handle probe;
they were not assumed as a required cross-machine constant. Flags were 1 and
NativeError was 0 in both cases. The original result continued to report the
three failed closes after separate fixture recovery.

Each mode produced these five ordered records:

1. **Finish:** a terminal cleanup failure with the actual root exit, zero active
   processes and the three observed cleanup codes.
2. **Cached finish:** the same outcome; original resource slots were detached and
   the original handles remained protected.
3. **Release:** exactly one explicit attempt returned `ErrInvalidOutcome`
   (`invalid native outcome: incompatible layout`), independently cleared the
   owner allocation slot and reduced the library's live allocation count from
   1 to 0. This was not a `CallError`; no second Release was attempted.
4. **Fixture recovery:** all three protected resources were recovered separately.
   The original cleanup-failure outcome remained unchanged.
5. **Primary library Close:** the primary slot cleared successfully with live
   allocation count 0. The slot probe still had its own genuine library reference,
   whose existing registered cleanup subsequently returned before test completion.

The exact Go JSON stream contains 26 events, one root and two subtests, one
RUN/PASS pair per test name, ten `C_NATIVE_COMBINATION` records, no FAIL/SKIP,
and a final package PASS. See [runtime-events.jsonl](runtime-events.jsonl).

## Commands and original closure

The unchanged qualified command runner was used with guard SHA-256
`56d6ccee190472cbdacd5f0ec5f7636df3487f27ec208e0776c20c12a22b72f2`
and native Windows Job owner SHA-256
`e3986f6fae259dccc07653bd1c48e1a1796019550a978f67dbc953dc9583b788`.

Table 2 describes the original command sets. Every listed command returned 0.

| Cohort | Original commands | Captures / reader joins | Closed capture bytes | Immutable input maps |
| --- | --- | ---: | ---: | --- |
| Existing build | HEAD, materialize, gofmt, source freeze, DLL build, artifact bind | 12 / 12 | 11859 | 5 × 73 pins |
| New runtime | HEAD, input admission, one Go test command, input readback | 8 / 8 | 18988 | 3 × 130 pins |

For all ten original command records, the direct process was reaped, the Job had
zero active processes, native handles were closed, and the Job was not terminated
by the wrapper. Both original stream workers reached EOF, returned from pipe and
capture close, and were joined without errors. No work or cleanup deadline was
exceeded. Each outer controller exited 0, was reaped and closed its capture handles.

The new runtime controller completed in 96.4200937 seconds, including compilation
of the Go test binary and input checks. The Go package reported approximately
1.277 seconds; its root test reported 0.07 seconds. The command retained the
prepared 120-second Go test timeout and 300-second outer compile-and-test window:

```text
go -C <isolated-source>/ffi/go test -v -json -race \
  -tags=ffi_native_faults,ffi_faults \
  -run=^TestNativeCleanupReleaseMetadataPreservesCustody$ \
  -count=1 -timeout=120s -p=1 -parallel=1 .
```

The executable was the existing pinned Windows Go tool. The prepared environment
kept local tools, offline dependency resolution, its private Go cache and the
exact DLL/child selectors. The test did not change installed Hub configuration,
policies, Windows Tasks, Git state or the ordinary DLL.

## Source and binary identity

Table 3 gives the principal binary identities. Full source afterimage hashes,
original command/capture projections and receipt bindings are in
[evidence.json](evidence.json).

| Artifact | Bytes | SHA-256 |
| --- | ---: | --- |
| Qualification DLL | 160256 | `2454f89499af0423de47351b5a3ca2b0471c353e4de3b19ea661b84f767a3b79` |
| Preserved ordinary DLL | 160256 | `94728e98bb303298c6fe476f6e2ceed34236660db0f9c4ab9f91a40a007f6e5b` |
| Original child executable | 271872 | `ddd93967bc69580807b4aa3c9037c7b5cd18cc33e66f49c2037145006eda48fe` |
| Existing build receipt | 115463 | `f90b169fbb626a2e0a9dc8e340e243daa4182405dd854d352118a8fb8008f663` |
| Runtime receipt | 110002 | `04b46fb08a2aab49a11cad18bb7b42dcbc7bd046df9e3b297a74b644db201ca8` |
| Semantic receiving | 3326 | `324c48166bf7fa88b602baa9af10f435bd0bc2c969174b705e2a884550cc0659` |

The source freeze contains exactly 46 leaves: the 45 selected baseline files,
with two fixture replacements and one new Go fixture. It covers 43 compiler
inputs and three documentation files. Gofmt changed no bytes. The two existing
vendored crates contained 267 leaves including checksum manifests; the complete
vendor inventories before and after build were identical. Native runtime
admission and readback rechecked the source, artifacts, original build receipts
and full vendor bytes. See [source-freeze.json](source-freeze.json).

## Evidence and reproduction

The existing generic receiver first verified exact raw build and runtime
receipts, original outer records, capture bodies and complete input maps. Only
then did the unchanged semantic receiver parse the Go events. A second DATA-only
readback in the review workspace verified all 50 exported files, 678580 bytes,
and ran the same original and semantic receivers. This readback started no native
tests and did not generate a second native result.

The full originals remain in the Wave workspace under the existing
`c-cleanup-release-combination-20261201-c-v1/native-profile-v1` packet, including
`received-build-v1`, `rendered-runtime` and `received-runtime-v1`. The published
JSON is a portable projection with hashes; it does not replace those originals.

[qualification-fixture.patch](qualification-fixture.patch) is a zero-context
review patch whose paths deliberately use `fixture-source/`. To reproduce the
fixture, materialize the frozen baseline into an isolated copy and use the three
exact afterimages under `fixture/afterimages`. Preserve separate ordinary and
qualification binaries and explicit selectors. The patch is not an ordinary
source upgrade and must not be applied to a production worktree.

## Limits and remaining work

The native close failures are real results from deliberately protected original
handles. The malformed Release layout is controlled. This establishes the stated
combination contract; it does not claim a naturally occurring FreeLibrary failure,
count every internal Windows call, or prove that a primary library Close immediately
unmaps a DLL while another reference remains.

Previously unresolved FreeLibrary and old-v6 originals keep their earlier status.
This cohort does not complete PR #627, all-reader compatibility, a complete
ordinary package rerun, or the separate Go owned-I/O correction. Existing ordinary
acceptance remains bound to its own source and DLL. Publication can combine these
independent evidence packets while retaining their distinct source/binary scopes.
