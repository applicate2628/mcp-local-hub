# Library constructor admission after an unload attempt

The experimental Go FFI caller now closes constructor admission before calling native `FreeLibrary`. The change uses the existing `Library` mutex and `ready` state. A refusal caused by live owners occurs before this state change; explicit retry after a native unload failure remains available through the retained error.

## Evidence

The original component was `eb8693bd01b0df766ea0668cd8934517402975a2`. The ordinary bridge changed from SHA-256 `1444d19144584d9aca4a90f2953c0ddd073fc4a44a85ffbe4a3042b9778e63e3` to `e23457bdbce688ef680398bcff82c0dbafa5da3eefb70f3a6036096d320c5b99`. The accepted candidate adds three lines and changes no C ABI, native loader function or public method signature. [Qualification](qualification.json)

The regression uses the existing [reference-preserving control](../library-custody-20261130/control-template.json) and [constructor-refusal oracle](../library-custody-20261130/library_custody_oracle_windows_test.go.txt). It extends the existing [explicit retry test](../retained-library-retry-20261205/retained_library_retry_windows_test.go.txt). It does not add a production failure-injection seam.

| Actual invocation | Result |
| --- | --- |
| Original bridge, new regression, error codes 5 and 0 | Expected test exit 1; both cases admitted a new owner after the controlled unload failure. Both fixture references were explicitly released during cleanup. This original failure is preserved. |
| Candidate controlled bridge, same regression | Test exit 0; one root and two subtests passed. `New`, `NewWithEnvironment` and `NewWithStdio` refused before wide/C allocation in both cases; original-reference and native-call counters stayed unchanged before explicit recovery. |
| Existing controlled loader/custody siblings | Two roots and eight subtests passed. |
| Existing ordinary live-owner, peer-reference and release siblings | Three roots passed. |
| Entire ordinary nested FFI package, without an overlay | 57 roots and 86 subtests passed, with zero failures, skips or race reports. |

All five Go test invocations used the race detector on native Windows AMD64 with Go 1.27.5. The three parent campaigns closed eight original commands and sixteen captured streams. Their native command owners reported direct reaping, zero active members and closed handles; the original output readers reached EOF and were joined. The parent records report their original process exit and capture closure; they do not additionally assert an explicit Python Popen-handle close.

## Reproduction

Use an existing admitted temporary scope, the pinned native DLL/child/loader fixtures and current tool identities in the qualification record. The nested module has no external Go module dependencies. Preserve prior failed outputs; use a fresh output scope for each campaign.

Generate the controlled bridge with the unchanged `c_overlay` and `go_overlay` from the linked control template, exactly as in the retained-retry reproduction. Add the template's existing `go01WideEntries` counter at `wide`. For each bridge variant, a Go overlay maps the ordinary bridge path to that controlled bridge, `go/close_admission_windows_test.go` to [this regression](close_admission_windows_test.go.txt), and `go/library_custody_oracle_windows_test.go` to the linked existing oracle. Source and overlay hashes must match the recorded variant.

From `experiments/rust-process-owner/ffi/go`, use:

```text
go test -v -json -race -count=1 -p=1 -parallel=1 -timeout=60s -tags=ffi_loader_faults,ffi_faults,ffi_outcome_faults -overlay <variant-overlay> -run=^TestLibraryCloseFailureRefusesConstructorsAndKeepsRetry$ .
```

The baseline expects test exit 1; the candidate expects zero. The two existing controlled roots use the same tags/overlay. The three ordinary owner siblings use only `ffi_loader_faults` with no overlay. The full ordinary package uses no tags or overlay and `-timeout=120s`. Provide a fresh existing parent directory for `MCPHUB_RX02_IDENTITY_FIXTURES`; its private identity-marker files are not publication artifacts.

## Limits

The control deliberately preserves the actual module reference when it substitutes a failed return. Explicit retry then releases that reference through the real native function. Microsoft documents the failure return and diagnostic without guaranteeing retained reference/function-pointer validity in that case; denying new constructors is a conservative boundary. Natural `FreeLibrary` failure and its reference-count effect remain UNKNOWN. [Microsoft contract](https://learn.microsoft.com/en-us/windows/win32/api/libloaderapi/nf-libloaderapi-freelibrary)

This is acceptance of the changed experimental FFI component and its named siblings. It does not replace either mandatory full root Go command, installed Product acceptance, Reader qualification, or a product adoption decision. Raw-capture identities are recorded in the qualification file; A/C/D evidence publication is tracked in [PR #631](https://github.com/applicate2628/mcp-local-hub/pull/631). Go remains the product path.
