# Explicit retry after a failed library close

On Windows AMD64 the experimental FFI caller returns a retry capability when `Library.Close` calls `FreeLibrary` and Windows reports `FALSE`. A caller can retrieve that capability from a joined error even if another layer handled the original `*Library`. The native diagnostic remains accessible through `errors.Is`, including error code zero.

[Contract](#contract) | [Qualification](#qualification) | [Reproduction](#reproduction)

## Contract

`errors.As(joined, &retry)`, with `var retry interface{ RetryLibraryClose() error }`, recovers the operation for the same library. On `FALSE`, the error retains that `*Library`, whose bridge records the `HMODULE` passed to `FreeLibrary`. `retry.RetryLibraryClose()` calls the existing mutex-protected `Library.Close`. A successful close clears the bridge, so later retries make no native call. A live owner still prevents native unload. The primary error and the original unload error remain inspectable after recovery.

## Qualification

**Table 1. Native Windows AMD64 results for the experimental caller on 5 December 2026.** The baseline was commit `de5645f5095dcd0e07fd8a9c5520c1e489375de1`. The candidate changed only `ffi/go/bridge_windows.go`. All five Go invocations used the race detector.

| Configuration | Observed result |
| --- | --- |
| Baseline with one controlled unload failure | The new test failed for codes 5 and 0 because `errors.As` found no retry capability. Each case explicitly released its retained reference during failure cleanup. |
| Candidate with the same control | Both cases retrieved the capability through the joined error. The native call count went from 1 to 2 on explicit recovery and stayed at 2 on a second retry. The same original module reference was released. |
| Prior loader-fault controls | Two roots and eight subtests passed. |
| Ordinary owner and release siblings | All three roots passed, including a peer close while the original child remained suspended. |
| Full ordinary FFI caller package | All 57 roots and 86 subtests ran and passed. The original JSON stream contained 576 events, with zero failures, skips or race reports. |

The control keeps the original Windows module reference intact when it substitutes `FALSE`. The retry released that reference through the real `FreeLibrary` call. Microsoft specifies the failure return and `GetLastError` without a reference-count postcondition for that case. A natural `FALSE` and its effect on the original reference remain **UNKNOWN**. Full repository Go verification is a separate pre-push requirement. [Microsoft FreeLibrary contract](https://learn.microsoft.com/en-us/windows/win32/api/libloaderapi/nf-libloaderapi-freelibrary) · [Qualification data and original capture digests](qualification.json)

## Reproduction

Use the Windows AMD64 cgo toolchain, the ordinary owner DLL and child, and the benign loader fixtures identified in the qualification data. Set `GOWORK=off`, `CGO_ENABLED=1`, `MCPHUB_RX02_FFI_DLL`, `MCPHUB_RX02_FFI_CHILD` and `MCPHUB_FFI_LOADER_FIXTURES` for this run. Set `MCPHUB_RX02_IDENTITY_FIXTURES` to a fresh private directory for the ordinary package tests. The fixture uses a serialized, process-local failure control.

Run the following Python source from the repository root with a vacant output directory as its argument. It reads both historical bridge versions from Git and checks the generated overlay bytes. To reproduce the complete historical Go run, use the surrounding source and fixtures at `87564fa6bb47d6c7abdbc7d1c7f04b0d8f876759`.

~~~python
import hashlib
import json
import subprocess
import sys
from pathlib import Path

out = Path(sys.argv[1]).resolve()
out.mkdir(exist_ok=False)
pkg = Path("experiments/rust-process-owner/ffi/go").resolve()
packets = pkg.parent / "verification"
packet = packets / "retained-library-retry-20261205"
prior = packets / "library-custody-20261130"
info = json.loads((packet / "qualification.json").read_bytes())
template = json.loads((prior / "control-template.json").read_bytes())
bridge = pkg / "bridge_windows.go"
rel = bridge.relative_to(Path.cwd()).as_posix()
baseline = subprocess.check_output(["git", "show", info["base_commit"] + ":" + rel])
ordinary = subprocess.check_output(["git", "show", "87564fa6bb47d6c7abdbc7d1c7f04b0d8f876759:" + rel])

def overlay(name, replacements):
    mapping = {"Replace": {str(k): str(v) for k, v in replacements.items()}}
    (out / (name + ".json")).write_text(json.dumps(mapping), encoding="utf-8")

def check(raw, expected):
    if hashlib.sha256(raw).hexdigest() != expected:
        raise ValueError("source digest differs")

for name, raw in (("baseline", baseline), ("candidate", ordinary)):
    check(raw, info["bridge_sha256"][name])
    c = b"} bridge;\n"
    go = b"func wide(s string) (C.mh_u16, func(), error) {\n"
    if raw.count(c) != 1 or raw.count(go) != 1:
        raise ValueError("control insertion point differs")
    controlled = raw.replace(c, c + template["c_overlay"].encode() + b"\n")
    controlled = controlled.replace(go, go + b"\tgo01WideEntries++ // verification-only entry counter before C allocation\n")
    controlled += template["go_overlay"].encode()
    check(controlled, info["controlled_bridge_sha256"][name])
    target = out / (name + "-controlled.go")
    target.write_bytes(controlled)
    overlay(name, {
        bridge: target,
        pkg / "retained_library_retry_windows_test.go": packet / "retained_library_retry_windows_test.go.txt",
        pkg / "library_custody_oracle_windows_test.go": prior / "library_custody_oracle_windows_test.go.txt",
    })

target = out / "ordinary-bridge.go"
target.write_bytes(ordinary)
overlay("ordinary", {bridge: target})
~~~

From `experiments/rust-process-owner/ffi/go`, invoke `go test -v -json -race -count=1 -p=1 -parallel=1` with `-overlay <absolute-overlay-path>` and the options in Table 2.

**Table 2. Go test selections.** Each command ends with `.`.

| Overlay | Additional options |
| --- | --- |
| `baseline.json`, then `candidate.json` | `-timeout=60s -tags=ffi_loader_faults,ffi_faults,ffi_outcome_faults -run='^TestLibraryCloseErrorCarriesExplicitRetry$'` |
| `candidate.json` | `-timeout=60s -tags=ffi_loader_faults,ffi_faults,ffi_outcome_faults` and `-run='^(TestLibraryRefusalRetainsUnloadFailure\|TestLibraryExplicitCloseFailurePreservesCustody)$'` |
| `ordinary.json` | `-timeout=60s -tags=ffi_loader_faults` and `-run='^(TestClosingPeerLibraryPreservesLiveOwner\|TestLoaderSeparateLibrariesKeepIndependentReferences\|TestForeignReleaseClearsHandleAndDisallowsUse)$'` |
| `ordinary.json` | `-timeout=120s` |

The baseline command exits 1 on the missing retry capability. The three candidate selections and full ordinary package command exit 0.
