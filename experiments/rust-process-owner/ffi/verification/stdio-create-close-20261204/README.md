# Native creation and stdout-copy cleanup

On Windows AMD64, the qualified Go caller returned both errors when the executable was missing and Windows refused to close its temporary stdout handle. When native creation succeeded with the same close failure, the caller received the suspended child owner and settled it explicitly.

[Results](#results) · [Qualification fixture](#qualification-fixture) · [Reproduction](#reproduction) · [Terms and abbreviations](#terms-and-abbreviations)

## Results

**Table 1. Two protected-close scenarios for `Library.NewWithStdio`, 4 December 2026 UTC.**

| Executable | Public return | Independently checked observations from the run |
| --- | --- | --- |
| Missing file | No owner. `CallError` reported native creation failure with code 2. `StdioCopyError` reported slot 1, operation `close`, code 6. | The creation outcome matched a separate unprotected call with the same inputs. The joined error exposed both typed causes. The library had zero live owners. |
| Retained ordinary child fixture | A nonzero original child PID and its owner, with a `StdioCopyError` for slot 1, code 6. | The library refused unloading while the owner was live. Admission was denied. The same owner stopped the child with code 73, observed zero active processes on finish, then released it. The fixture marker remained absent and explicit library close succeeded. |

In both cases `errors.Is` found the original stdout close code through the public error. The caller's three source-handle flags retained their original values, its stdout remained writable, and the test explicitly recovered its protected duplicate. The code values in Table 1 are observations from this host.

The run produced 18 Go events. One root and both subtests passed exactly once with zero failures, skips or race reports. The root verifier checked the five native commands, ten captured streams (4,491 bytes), four per-step input maps, and all 38 pinned input files. The original command owners reaped their processes and joined their stream readers. Input identities, result records and original receipt digests are recorded in [qualification.json](qualification.json).

## Qualification fixture

The public call ran the ordinary `newRequest` bridge, the retained Rust DLL, and the normal deferred error join. A Go build overlay adds a synchronous observer at entry to `stdioCopies.close`, after native creation has returned. It verifies that slot 1 is a distinct handle to the caller's stdout file and sets Windows' protect-from-close flag. The regular `syscall.CloseHandle` then supplies the actual failure. Before its single recovery attempt, the fixture checks the retained protection and file identity again. The observation changes only the qualification build.

The selected cases exercise creation and cleanup of the caller's temporary stream handle. A natural `FreeLibrary` failure and a failing `GetFileInformationByHandle` on a valid retained file handle remain open questions.

## Reproduction

Use a Windows AMD64 Go toolchain with cgo and the race detector, a compatible C compiler, and the ordinary DLL and child identified in [qualification.json](qualification.json). Set `MCPHUB_RX02_FFI_DLL` and `MCPHUB_RX02_FFI_CHILD` to their absolute paths. Use the configured Go cache, an existing private `GOTMPDIR` for the run, and the recorded Go environment. The source commit and the two overlay input digests in the record identify the tested revision.

Run the following PowerShell commands from `experiments/rust-process-owner/ffi/go` through the command owner that captures completion of the test and its children. The tested C26 commit predates this evidence directory. With C26 checked out, set `$evidencePath` in the first line to the directory containing this packet from the evidence commit. The relative default uses the packet in the evidence commit's own tree. In either case, the checks below compare the physical bytes of all 28 package and header inputs and both fixture files with the recorded SHA-256 digests before creating the overlay map or starting Go.

```powershell
$evidencePath = '..\verification\stdio-create-close-20261204'
$package = (Get-Location).Path
$sourceRoot = (Resolve-Path '..\..\..\..').Path
$evidence = (Resolve-Path -LiteralPath $evidencePath -ErrorAction Stop).Path
$record = [IO.File]::ReadAllText((Join-Path $evidence 'qualification.json')) | ConvertFrom-Json
$inputs = @($record.source.package_and_header_files_sha256.PSObject.Properties)
$overlayInputs = @($record.qualification_overlay)
if ($inputs.Count -ne 28 -or $overlayInputs.Count -ne 2) { throw 'Incomplete qualification record' }

function Confirm-QualificationFile([string]$path, [string]$expected) {
    if (-not [IO.File]::Exists($path) -or
        (Get-FileHash -LiteralPath $path -Algorithm SHA256 -ErrorAction Stop).Hash -ne $expected) {
        throw "Missing or different bytes at $path. Materialize the unchanged Git blobs or use a checkout that preserves LF line endings, then repeat the checks."
    }
}
foreach ($item in $inputs) {
    Confirm-QualificationFile (Join-Path $sourceRoot $item.Name) $item.Value
}
$replace = [ordered]@{}
foreach ($item in $overlayInputs) {
    $backing = [IO.Path]::GetFullPath((Join-Path $evidence $item.backing))
    Confirm-QualificationFile $backing $item.backing_sha256
    $replace[[IO.Path]::GetFullPath((Join-Path $sourceRoot $item.target))] = $backing
}
$map = Join-Path $env:GOTMPDIR ('stdio-create-close-' + [guid]::NewGuid().ToString('N') + '.json')
$json = @{ Replace = $replace } | ConvertTo-Json -Depth 3
[IO.File]::WriteAllText($map, $json, [Text.UTF8Encoding]::new($false))
go -C $package test -v -json -race -count=1 -timeout=60s -p=1 -parallel=1 -tags=ffi_native_faults "-overlay=$map" '-run=^TestPublicStdioCreationPreservesTemporaryCloseFailure$' .
if ($LASTEXITCODE -ne 0) { throw "Go test exited with $LASTEXITCODE" }
```

Receive the package result and the two `C26_STDIO_CUSTODY` observations for `missing-image` and `transferred-owner`. The input and output hashes distinguish the retained original from a later execution.

## Terms and abbreviations

* **AMD64** is the 64-bit x86 architecture. **cgo** is the Go tool used here to call the C bridge.
* **DLL** means Windows dynamic-link library. **PID** means process identifier.
* **stdout** is the standard output stream, slot 1 in the three-handle array. A Go **build overlay** maps source paths to alternate file contents for a single build.
