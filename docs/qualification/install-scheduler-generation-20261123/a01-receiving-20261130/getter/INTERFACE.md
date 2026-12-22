# A01 result getter: public interface and portable build recipe

## Contents

1. [Scope and required inputs](#1-scope-and-required-inputs)
2. [Reconstruct the physical build](#2-reconstruct-the-physical-build)
3. [Transport, deadlines and exit codes](#3-transport-deadlines-and-exit-codes)
4. [Before request](#4-before-request)
5. [Baseline and after request](#5-baseline-and-after-request)
6. [Result JSON](#6-result-json)
7. [Acceptance rules and limits](#7-acceptance-rules-and-limits)
8. [Implementation references](#8-implementation-references)

## 1. Scope and required inputs

This document describes the six byte-exact Go files published as `*.go.txt`.
It is sufficient to reconstruct the getter module, workspace and API overlay
without the private native run configs. It does not provide an installed A01
mutation command or an original process/capture controller.

The qualified source composition is commit
`c9e3be924f32a0e639ef0ac94234f9a586f0fa7a`, tree
`5fdf526a8b89008624efadfd0f98287d5045398d`, plus these getter files. A checkout
of another PR head is not a substitute for that complete composition. The source
must include its `go.mod`, `go.sum`, current registry and local `third_party`
replacements for `go-winio` and `flock`.

**Table 1. Path roles used below; none denotes a private recorded path.**

| Role | Meaning |
|---|---|
| `<complete-source>` | Existing verified complete source directory for the commit/tree above; it remains unchanged |
| `<getter-stage>` | New disposable directory outside the complete source; receives copied files, module/workspace, overlay, caches and binaries |
| `<public-packet>` | Local directory containing the published six `*.go.txt` files; each required basename must occur once |
| `<existing-module-cache>` | Existing Go module cache containing the source dependencies; the recipe does not download missing dependencies |
| `state_dir` in a request | Explicit state namespace being observed; it is an operational input, not the source or staging directory |

Use an existing Windows Go toolchain. The recorded compiler was
`go1.27.4 windows/amd64`; `go 1.26.2` is the module minimum. Rebuilding at different
paths or with another toolchain produces a new build observation. The published
binary digests describe the original native builds, not a promise that another
build will be byte-identical.

The recipe below reconstructs the build. It has not been run again as part of
this documentation update. The reported qualification remains the earlier
addressed tests and two native empty-fixture calls described in
`README.md` and `QUALIFICATION_PUBLIC.json`.

## 2. Reconstruct the physical build

### 2.1 Copy the published files without changing their bytes

Replace the four path-role strings from Table 1 before using this PowerShell
recipe. It uses existing PowerShell/.NET and Go facilities; no extra package,
script framework or test dependency is required. Use a new staging directory.
Do not place the stage inside the complete source.

```powershell
$ErrorActionPreference = 'Stop'
$CompleteSource = [IO.Path]::GetFullPath('<complete-source>')
$GetterStage = [IO.Path]::GetFullPath('<getter-stage>')
$PublicPacket = [IO.Path]::GetFullPath('<public-packet>')
$ExistingModuleCache = [IO.Path]::GetFullPath('<existing-module-cache>')
$Go = (Get-Command go.exe -ErrorAction Stop).Source
$Utf8NoBom = New-Object System.Text.UTF8Encoding($false)

$sourcePrefix = $CompleteSource.TrimEnd([char[]]'\/') + [IO.Path]::DirectorySeparatorChar
if ([string]::Equals($GetterStage, $CompleteSource, [StringComparison]::OrdinalIgnoreCase) -or
    $GetterStage.StartsWith($sourcePrefix, [StringComparison]::OrdinalIgnoreCase)) {
    throw 'The getter stage must be outside complete-source.'
}
if (Test-Path -LiteralPath $GetterStage) {
    throw 'Use a new getter stage; existing contents must be preserved.'
}
New-Item -ItemType Directory -Path $GetterStage -ErrorAction Stop | Out-Null
foreach ($directory in @('cmd', 'bridge', 'go-cache', 'go-tmp')) {
    New-Item -ItemType Directory -Path (Join-Path $GetterStage $directory) -ErrorAction Stop | Out-Null
}

$copies = @(
    @('main_windows.go.txt', 'cmd\main_windows.go',
      '27da88c16e094778e0ac902e586b90c7442132e96ac8846f6864bb20ecc22f7a'),
    @('observe_windows.go.txt', 'cmd\observe_windows.go',
      'd987bafa3adbf7581cdb9105177779a6b6c117c66dd294d38385d1493eb6c8dc'),
    @('events_windows.go.txt', 'cmd\events_windows.go',
      'fbdd09db2f8a6254b8450c001c7aa76b75a0e84c571dfa50a4c8751f1228b8ee'),
    @('getter_windows_test.go.txt', 'cmd\getter_windows_test.go',
      'f402df672566471482ddf525ae787d823dc7e1e8ff9534585b8c302dd110103e'),
    @('a01_getter_bridge_windows.go.txt', 'bridge\a01_getter_bridge_windows.go',
      '8d64a1e402c4cabd163656e843143fc61f1002bdd7a1c31fdd6bf15df0495ed7'),
    @('a01_getter_bridge_windows_test.go.txt', 'bridge\a01_getter_bridge_windows_test.go',
      '7e51d2fd13fc668aed009ebaf92f8123edfc017e1acfff7e958f90e176422211')
)
foreach ($row in $copies) {
    $matches = @(Get-ChildItem -LiteralPath $PublicPacket -Recurse -File |
        Where-Object { $_.Name -ceq $row[0] })
    if ($matches.Count -ne 1) { throw ('Expected one published file: ' + $row[0]) }
    $destination = Join-Path $GetterStage $row[1]
    Copy-Item -LiteralPath $matches[0].FullName -Destination $destination -ErrorAction Stop
    $copyHasher = [Security.Cryptography.SHA256]::Create()
    try {
        $copiedHash = ([BitConverter]::ToString($copyHasher.ComputeHash([IO.File]::ReadAllBytes($destination)))).Replace('-', '').ToLowerInvariant()
    } finally {
        $copyHasher.Dispose()
    }
    if ($copiedHash -cne $row[2]) { throw ('Published bytes differ: ' + $row[0]) }
}
```

Only the `.txt` suffix is removed. The copied Go files are already the tested
post-gofmt bytes; do not re-encode or otherwise transform their contents.

### 2.2 Create the module, workspace and API-only overlay

The physical module path must remain within `mcp-local-hub/...` for Go's
`internal` import rule. The workspace includes the exact complete source so its
local dependency replacements remain in effect. The command package is a real
directory: standard vet must be able to enter it.

```powershell
$moduleText = "module mcp-local-hub/a01-result-getter`n`ngo 1.26.2`n"
[IO.File]::WriteAllText((Join-Path $GetterStage 'go.mod'), $moduleText, $Utf8NoBom)

$quotedSource = '"' + $CompleteSource.Replace('\', '/') + '"'
$workText = "go 1.26.2`n`nuse (`n`t.`n`t$quotedSource`n)`n"
[IO.File]::WriteAllText((Join-Path $GetterStage 'go.work'), $workText, $Utf8NoBom)

$replacements = [ordered]@{}
foreach ($name in @('a01_getter_bridge_windows.go', 'a01_getter_bridge_windows_test.go')) {
    $virtualPath = Join-Path $CompleteSource ('internal\api\' + $name)
    if (Test-Path -LiteralPath $virtualPath) {
        throw 'The complete source already contains a bridge path; source composition differs.'
    }
    $replacements[$virtualPath] = Join-Path $GetterStage ('bridge\' + $name)
}
$Overlay = Join-Path $GetterStage 'overlay-api.json'
$overlayText = @{ Replace = $replacements } | ConvertTo-Json -Depth 4
[IO.File]::WriteAllText($Overlay, $overlayText + "`n", $Utf8NoBom)
```

The generated files have these logical forms. The quoted paths are generated
from the roles above; they are not literal strings to pass to Go:

```text
go.mod:
  module mcp-local-hub/a01-result-getter
  go 1.26.2

go.work:
  go 1.26.2
  use (
      .
      "<complete-source>"
  )

overlay Replace:
  <complete-source>/internal/api/a01_getter_bridge_windows.go
      -> <getter-stage>/bridge/a01_getter_bridge_windows.go
  <complete-source>/internal/api/a01_getter_bridge_windows_test.go
      -> <getter-stage>/bridge/a01_getter_bridge_windows_test.go
```

Do not copy bridge files into the complete source. Do not create an overlay-only
command directory: that was the initial tooling failure, because vet attempted
to enter a directory which did not physically exist.

### 2.3 Supply the exact existing registry linker input

The existing receipt decoder and current target-path constructor require the
compiled current Windows Product registry. Omitting it causes an actual codec
refusal. Reuse the original builder's `ReadAllBytes → Base64 → -X` mapping; do not
execute the Product or builder and do not invent a substitute registry.

```powershell
$registryPath = Join-Path $CompleteSource 'windows-product-artifacts.json'
$RegistryBytes = [IO.File]::ReadAllBytes($registryPath)
$hasher = [Security.Cryptography.SHA256]::Create()
try {
    $registryHash = ([BitConverter]::ToString($hasher.ComputeHash($RegistryBytes))).Replace('-', '').ToLowerInvariant()
} finally {
    $hasher.Dispose()
}
if ($RegistryBytes.Length -ne 827 -or
    $registryHash -cne '5e979049615428188bc345c1f08e1e58a10a3d29e498d41abec98cd05b91839f') {
    throw 'The complete-source registry differs from the qualified original bytes.'
}
$RegistryFlags = '-X mcp-local-hub/internal/binaryadmission.compiledWindowsProductRegistryBase64=' +
    [Convert]::ToBase64String($RegistryBytes)
```

Those 827 bytes and the original builder are bound by Product build receipt
`032ca90cab19064e6100524d9161fa48baa5f60689467cd661183b6e72a34854`.
Their original export was received equal to the C9 registry byte for byte.
The corresponding projection SHA-256 is
`4b90539cb5458a4e2026ace9d736452b117f8a5a0c2fdbcabbcf78aaace81228`.
This is source-byte provenance. The separate read-only build-info inspection
did not expose ldflags, so the operand is not claimed to have been extracted
from the Product executable.

### 2.4 Build with ordinary checks and isolated compiler storage

Use the existing populated module cache. Missing dependencies cause an offline
failure; this recipe does not change the source module or fetch dependencies.

```powershell
$env:GOWORK = Join-Path $GetterStage 'go.work'
$env:GOCACHE = Join-Path $GetterStage 'go-cache'
$env:GOTMPDIR = Join-Path $GetterStage 'go-tmp'
$env:TEMP = $env:GOTMPDIR
$env:TMP = $env:GOTMPDIR
$env:TMPDIR = $env:GOTMPDIR
$env:GOMODCACHE = $ExistingModuleCache
$env:GOPROXY = 'off'
$env:GOSUMDB = 'off'
$env:GOTOOLCHAIN = 'local'
$env:GOENV = 'off'
$env:GOFLAGS = '-mod=readonly'
$env:CGO_ENABLED = '0'

& $Go -C $GetterStage test -p=2 -tags=a01_getter -ldflags $RegistryFlags "-overlay=$Overlay" `
    '-run=^TestA01Getter' -count=1 -timeout=120s -v mcp-local-hub/internal/api ./cmd
if ($LASTEXITCODE -ne 0) { throw 'Addressed getter tests failed; retain their original result.' }

& $Go -C $GetterStage build -p=2 -tags=a01_getter -ldflags $RegistryFlags "-overlay=$Overlay" `
    -o (Join-Path $GetterStage 'a01-result-getter.exe') ./cmd
if ($LASTEXITCODE -ne 0) { throw 'Ordinary getter build failed; retain its original result.' }
```

Normal vet remains enabled. These commands reconstruct the addressed build;
the enclosing command controller still owns its finite work deadline and actual
process/input/output completion. The recipe is not a replacement for that owner.

For a separate isolated runtime fixture, build a distinct executable using the
existing test namespace tag:

```powershell
& $Go -C $GetterStage build -p=2 -tags=a01_getter,test_state_path_env `
    -ldflags $RegistryFlags "-overlay=$Overlay" `
    -o (Join-Path $GetterStage 'a01-result-getter-fixture.exe') ./cmd
if ($LASTEXITCODE -ne 0) { throw 'Separate fixture getter build failed.' }
```

Only for that fixture executable, the controller supplies
`MCPHUB_STATE_DIR_OVERRIDE` equal to its fresh fixture `state_dir`. The ordinary
binary ignores this test namespace mechanism. Its policy resolver reads
canonical installed supervisor intent even if an individual requested file is
under a different directory. Merely changing `state_dir`, `LOCALAPPDATA` or
`USERPROFILE` is not equivalent isolation. A tagged fixture result does not
qualify production KnownFolder resolution or installed acceptance.

No getter execution or Product invocation is part of this build recipe.

## 3. Transport, deadlines and exit codes

The executable accepts **one JSON object on stdin** and then EOF. It has no
command-line request-file flag. On a completed observation it writes one JSON
result followed by a newline to stdout. Input errors and output transport errors
are reported to stderr. The caller must retain stdout, stderr and the actual
process result, including failed outcomes.

Unknown request fields, duplicate JSON object keys, trailing JSON values and
invalid field types are rejected. Use the canonical field names in Table 4.
Stdin/stdout are borrowed process streams; the getter does not close the caller's
capture owners or turn their completion into authority.

**Table 2. Size and time bounds implemented by the getter.**

| Input or operation | Bound and behavior |
|---|---|
| Complete request, including `baseline` | At most 4 MiB = 4,194,304 bytes |
| Receipt file | At most 1 MiB = 1,048,576 bytes |
| Each recovery leaf | At most 16 MiB = 16,777,216 bytes |
| Each active/rotated event log | `max_log_bytes`; default 16 MiB; positive and no greater than 64 MiB, also subject to the existing API capacity validator |
| One complete event line / exact pending file | At most 16 KiB plus LF = 16,385 bytes |
| Parsed committed rows per carrier | At most 4,096; duplicate rows count during the scan, before final baseline deduplication |
| JSON recursive parser | Nesting deeper than its 64-level bound is refused |
| `deadline_utc` | Required finite absolute time, parsed with Go `time.RFC3339Nano`; must be in the future when input has been received |

Full files are read under these capacities. Overflow is an error, not silent
truncation. There is no fixed maximum duration imposed above the supplied
absolute deadline. Send UTC with `Z`; the implementation also accepts a valid
RFC 3339 numeric offset. Each getter invocation has its own original deadline.

The deadline context starts **after stdin has been read and the request
validated**. Stdin receipt and stdout serialization are not protected by that
context. Context expiry prevents accepted observation; it is not a promise of
asynchronous termination of every native call. The original caller must provide
its finite process/stream envelope and receive actual closure. It must not infer
closure from a wall-clock timeout or renew the original Product operation by
supplying a later getter deadline.

**Table 3. Exit meanings.**

| Exit | Meaning |
|---|---|
| `0` | Completed JSON result with `data_accepted=true` for the requested phase |
| `1` | Completed JSON result with `data_accepted=false`; observation errors/refusals remain in the result |
| `2` | Request input/validation/deadline parsing or result-output transport failed; there may be no complete result JSON |

Getter exit 0 is never Product exit 0. A successful `before` means baseline DATA
was accepted. It does not authorize setup/upgrade or prove original process,
saved-fleet or B completion. Preserve unexpected process failures separately
from this normal exit table.

## 4. Before request

**Table 4. Complete request object.**

| JSON key | Type | Contract |
|---|---|---|
| `schema` | string | Exactly `a01-result-getter-request-v1` |
| `phase` | string | `before` or `after` |
| `invocation_id` | string | Exactly 32 lowercase hexadecimal characters; caller correlation ID, not Product's TxID |
| `state_dir` | string | Clean absolute Windows path, equal to its `filepath.Clean` result |
| `deadline_utc` | string | Original future absolute deadline described in Table 2 |
| `max_log_bytes` | integer | Whole-file limit for each active/rotated log; omitted or zero selects 16 MiB |
| `expected` | object | All fields in Table 5; required even in `before` |
| `expected_peer_sid` | string | Explicit nonempty private expected Windows security identifier (SID) |
| `expected_peer_session_id` | integer | Explicit unsigned 32-bit session number; zero is valid, omission/null is refused |
| `baseline` | object | Omitted in `before`; actual retained before baseline required in `after` |

The implementation also treats `baseline:null` as absent in `before`; omitting
the key is the canonical form. A non-null baseline supplied to `before` refuses.

**Table 5. Complete `expected` object.**

| JSON key | Required type and binding |
|---|---|
| `build_id` | 32 lowercase hexadecimal characters |
| `registry_projection_sha256` | 64 lowercase hexadecimal characters |
| `canonical_entry_path` | Clean absolute canonical entry path |
| `canonical_entry_sha256` | 64 lowercase hexadecimal characters |
| `product_path` | Clean absolute Product path |
| `product_sha256` | 64 lowercase hexadecimal characters |
| `identity_path` | Clean absolute identity-manifest path |
| `identity_sha256` | 64 lowercase hexadecimal characters |
| `version` | Nonblank exact expected artifact version |
| `commit` | 40 lowercase hexadecimal characters |
| `build_date` | Nonblank exact expected artifact build date |
| `machine` | Integer: `34404` (`0x8664`, AMD64) or `43620` (`0xaa64`, ARM64) |

`product_path` and `identity_path` must also equal the results of the existing
`binaryadmission.CanonicalEntryTargetsV2(canonical_entry_path)` for the compiled
current registry. For this registry the relative Product path is
`mcphub-product/mcphub.exe`, and the identity path is
`mcphub-product/windows-product-identity.json` next to the canonical entry.
This input-domain allowance for ARM64 is not an ARM64 native qualification.

The caller binds real expected values to its separately accepted build and
target namespace. It must not fill expected values from the same untrusted
postimage it is trying to verify. Request validation checks version/build date
for nonblank values; the after comparison requires exact equality with the
production-decoded receipt. The getter does not hash installed executable or
identity-manifest files to establish those inputs.

The following is a complete **synthetic shape example**, not an installed
configuration or a real accepted build. Its paths and identity values are
illustrative. A real deadline must be chosen by the original caller at dispatch;
the future date below is not a recommended work budget.

```json
{
  "schema": "a01-result-getter-request-v1",
  "phase": "before",
  "invocation_id": "1234567890abcdef1234567890abcdef",
  "state_dir": "D:\\A01Example\\state",
  "deadline_utc": "2099-01-01T00:00:00Z",
  "max_log_bytes": 16777216,
  "expected": {
    "build_id": "faced00dfaced00dfaced00dfaced00d",
    "registry_projection_sha256": "4b90539cb5458a4e2026ace9d736452b117f8a5a0c2fdbcabbcf78aaace81228",
    "canonical_entry_path": "D:\\A01Example\\bin\\mcphub.exe",
    "canonical_entry_sha256": "1111111111111111111111111111111111111111111111111111111111111111",
    "product_path": "D:\\A01Example\\bin\\mcphub-product\\mcphub.exe",
    "product_sha256": "2222222222222222222222222222222222222222222222222222222222222222",
    "identity_path": "D:\\A01Example\\bin\\mcphub-product\\windows-product-identity.json",
    "identity_sha256": "3333333333333333333333333333333333333333333333333333333333333333",
    "version": "SYNTHETIC_FIXTURE",
    "commit": "4444444444444444444444444444444444444444",
    "build_date": "SYNTHETIC_FIXTURE",
    "machine": 34404
  },
  "expected_peer_sid": "S-1-5-21-1-2-3-1001",
  "expected_peer_session_id": 0
}
```

Before reads receipt/recovery, the two complete event logs and, when a decoded
V3 receipt is present, its exact expected pending event leaf. It repeats the
receipt/recovery observations. It does not query current peer readiness.
An existing receipt is decoded as V3 but need not match the new expected bundle
or be a current nested V2 arm at this preimage stage. The current bundle
comparison is an after requirement.

A before baseline is returned only when every required observation is accepted,
the three recovery leaves are absent, and final receipt/recovery bytes agree.
Before does not require an event for an old preimage to be published. Malformed,
ambiguous or unreadable observed event data still refuses the baseline.

## 5. Baseline and after request

The after request has **the same complete request shape** as Table 4. Change
`phase` to `after`, supply that getter call's original future deadline, and add
the entire `baseline` object from the caller's actual accepted before result.
Keep `invocation_id`, `state_dir`, normalized `max_log_bytes`, every `expected`
field, SID and session unchanged.

**Table 6. Complete baseline object emitted by an accepted before.**

| JSON key | Content |
|---|---|
| `schema` | `a01-result-getter-baseline-v1` |
| `invocation_id` | Same caller ID |
| `binding_sha256` | Getter's opaque DATA correlation digest |
| `captured_at` | Capture timestamp, RFC 3339 with optional fractional seconds |
| `receipt` | File stamp: `{"state":"absent"}` or `{"state":"present","sha256":"…"}` |
| `receipt_transaction_id` | Included when receipt is present; 32 lowercase hex characters |
| `recovery` | Map containing exactly the three leaf keys below, each with `{"state":"absent"}` |
| `events` | Array of complete event identities; may be empty; each identity has `transaction_id`, `receipt_sha256`, `event_sha256` |

The exact recovery keys are:

* `windows-product-recovery-v3.json`;
* `windows-product-pair-recovery-v1.json` — also the legacy V2 journal carrier;
* `windows-product-aggregate-rollback-pending-v1.json`.

Baseline events are deduplicated by exact event SHA-256 and sorted by that
digest. They include only parsed committed-event identities from the observed
bounded carriers, not unrelated rows or a scan of every pending filename.

The binding digest covers the caller ID, state directory, all expected bundle
values, SHA-256 of the private SID, session and normalized log capacity. It does
not authenticate who produced the JSON. Do not synthesize, edit or recompute a
baseline as a substitute for the actual before invocation. The caller must
retain the original complete before stdout, its exact request, exit and
process/stream closure, then pass its baseline forward. The getter cannot
reconstruct that custody from serialized JSON.

There is no built-in maximum baseline age or timestamp-to-invocation proof.
`captured_at` is parsed, not accepted as causal authority. The single admitted
operation and exclusion of competing operations remain controller obligations.

This PowerShell fragment shows complete **JSON assembly only** from already
retained files. It does not run a getter, accept original closure, or authorize
Product. The enclosing controller must already have received a successful
before invocation and chosen the after getter's original deadline.

```powershell
# Bind these to the caller's own retained before inputs/output and new output.
$BeforeRequestFile = '<retained-before-request.json>'
$BeforeResultFile = '<retained-before-stdout.json>'
$AfterRequestFile = '<new-after-request.json>'
$AfterDeadlineUTC = '<original-future-after-getter-deadline>'

$beforeRequest = [IO.File]::ReadAllText($BeforeRequestFile) | ConvertFrom-Json
$beforeResult = [IO.File]::ReadAllText($BeforeResultFile) | ConvertFrom-Json
if ($beforeRequest.schema -cne 'a01-result-getter-request-v1' -or
    $beforeRequest.phase -cne 'before' -or
    $beforeResult.schema -cne 'a01-result-getter-result-v1' -or
    $beforeResult.phase -cne 'before' -or
    $beforeResult.data_accepted -ne $true -or
    $null -eq $beforeResult.baseline) {
    throw 'The retained result does not supply an accepted before DATA baseline.'
}
if (Test-Path -LiteralPath $AfterRequestFile) { throw 'Preserve the existing after request.' }
$beforeRequest.phase = 'after'
$beforeRequest.deadline_utc = $AfterDeadlineUTC
$beforeRequest | Add-Member -MemberType NoteProperty -Name baseline -Value $beforeResult.baseline -Force
$afterJson = $beforeRequest | ConvertTo-Json -Depth 64
[IO.File]::WriteAllText($AfterRequestFile, $afterJson + "`n", $Utf8NoBom)
```

Pass only the extracted baseline as `request.baseline`, not the whole before
result. The complete serialized after request must still fit the 4 MiB limit.
The rest of the result is retained separately as original observation evidence.

The after phase requires a fresh current V3 receipt, exact expected bundle,
matching complete event publication, no newly observed competing commit, current
native peer/readiness acceptance, absence of all recovery leaves, and unchanged
final receipt/recovery. It still produces diagnostic output when these fail.

## 6. Result JSON

Consumers should use the explicit phase, overall `data_accepted`, errors and
original process outcome. A true subsidiary Boolean does not override another
failed axis. In particular, `resources_finalized=true` is distinct from accepted
content, and `published_exact=true` does not remove an error in another carrier.

### 6.1 Top-level result

**Table 7. Complete result object (`schema=a01-result-getter-result-v1`).**

| JSON key | Type and interpretation |
|---|---|
| `schema`, `phase`, `invocation_id` | Result discriminator and request identity |
| `binding_sha256` | Correlation digest when request admission reached it; may be omitted on early refusal |
| `started_at`, `finished_at` | Getter observation timestamps |
| `data_accepted` | All phase-specific DATA conditions accepted |
| `original_invocation_authority` | Always `false` |
| `receipt` | Initial `ReceiptResult` in §6.2 |
| `recovery` | Initial array of three `RecoveryResult` objects in §6.2 |
| `events` | `EventsResult` in §6.3 |
| `peer` | `PeerResult` in §6.4; omitted in before |
| `final_receipt` | Final `FileResult`, preserving raw-byte digest/observation |
| `final_recovery` | Final array of three `RecoveryResult` objects |
| `fresh_transaction` | Computed for after; remains false in before |
| `stable_receipt_and_recovery` | Initial/final accepted stamps and bytes agree at both observed endpoints |
| `baseline` | Present only for an accepted before; complete object from Table 6 |
| `errors` | Array of explanatory strings; empty on accepted observation |

Error strings are diagnostics, not a versioned error-code enumeration. Early
refusals can leave unperformed nested observations at their zero values. Absence
of a nested result is not success. Requests and native result diagnostics can
contain private paths; keep them private unless separately reviewed for release.

### 6.2 File, receipt and recovery objects

`FileResult` always contains `path`, `stamp`, `resources_finalized` and
`observation`. `original_read_error` and `error` are optional strings.

`stamp.state` is `present`, `absent` or `unknown`. A present stamp includes the
original raw-byte `sha256`; an absent stamp has no digest. `unknown` is never
qualified absence. A legitimate absent file can have `original_read_error` and
an observation with `complete=false`: it is accepted through the original
`ValidateAbsence`, not through successful content validation. A failed native
close, joined error or expired original read cannot be converted to absence.

`observation` is the existing API `StateFileReadSnapshotV1` JSON projection,
with these exact keys:

```text
schema, version, stage, read_attempted,
bytes_defined, bytes_read, content_sha256, path_identity_sha256,
parent_identity_defined, parent_identity_sha256,
leaf_identity_defined, leaf_identity_sha256,
policy_qualified, absence, resources,
borrowed_resources_complete, owned_resources_complete, complete,
primary_error, cleanup_errors
```

`bytes_read` is an integer or null; optional digest pointers are string or null.
`primary_error` is null or `{code, stage, slot}`; each cleanup error has the same
three string fields. Each `resources` row contains:

```text
slot, ownership, acquired, identity_defined, identity_sha256,
close_attempted, close_result_defined, closed,
native_error_defined, native_error_kind, native_error_code
```

Resource digest/error pointers can be null, and native error code is an unsigned
integer when defined. These are DATA snapshots of the original reader. They
cannot reconstruct an issuer, retained handle, namespace owner or capability.

`ReceiptResult` has `file`, optional `receipt`, and optional `decode_error`.
`receipt` is the existing decoded `cli.UpgradeReceiptV3` JSON shape:

```text
schema, transaction_id, mode, admission,
artifact { role, subsystem, machine, version, commit, build_date, sha256 },
task_set_sha256,
retired { windowless_absent, admission_helper_absent_from_payload, rollback_images_absent },
installed_at,
entry_set {
  schema, transaction_id, build_id, registry_projection_sha256,
  canonical_entry_path, canonical_entry_sha256, product_path,
  identity_path, identity_sha256, machine
}
```

The after arm requires `schema=upgrade-receipt-v3`, `mode=upgrade`,
`admission=canonical-entry-product-v2`, and current nested
`binaryadmission.WindowsCanonicalEntrySetSchemaV2`. The production decoder
validates its discriminators, artifact role/subsystem and retired flags. The
getter then compares all expected fields and exact outer/nested transaction
identity. `entry_set` can have a historical shape in a before preimage; only the
current arm qualifies after. The report's decoded receipt is not the byte
representation hashed by the getter: the digest belongs to the original read.

`RecoveryResult` has `file` and
`full_production_schema_validated=false`. When available, its diagnostic
projection includes `schema`, `transaction_id`, `phase`, `mode`, `gui_owner` and
`header_error`; empty optional fields are omitted. `gui_owner` comes from the
actual `pre_settlement.gui_owner` source field. Any present recovery leaf blocks
acceptance, including `settled_commit`. The header is not full journal
validation and cannot select forward recovery, inverse or retry.

### 6.3 Event objects

`EventsResult` contains optional `expected_sha256`, `carriers`,
`published_exact`, and `pending_directory_enumerated=false`.

Each carrier contains `kind` (`active`, `rotated`, `pending`), `file`,
`exact_matches`, `incomplete_tail`, `commits`, and optional `error`. Pending is
included only when an expected event was successfully formed from a decoded
receipt. Each `commits` row contains exactly `transaction_id`,
`receipt_sha256`, and `event_sha256`.

The active and rotated names are `supervisor-events.log` and
`supervisor-events.log.1`. The pending path is
`supervisor-events.log.pending/<exact-event-sha256>.jsonl`. No pending directory
enumeration occurs. A pending file must be one exact complete normalized record;
a log must contain the exact complete line. SHA-256 includes the terminal LF.

The expected event uses the existing producer's source `migration`, event
`windows-product-committed`, receipt timestamp, and complete receipt-derived
body. Its actual `body.schema` is `upgrade-receipt-v3`, not the separately
declared `WindowsProductPairCommittedSchemaV1`. Exact reconstruction alone is
not publication; bytes must be observed in a real carrier. Any incomplete tail
blocks the overall before/after result, even if another carrier contains the
exact event. `_truncated=true` cannot bind a complete receipt.

### 6.4 Peer objects

`PeerResult` contains:

```text
first_owner { pid, started_at },
first_owner_observed, first_owner_resources_finalized,
native_identity_accepted, pid, creation_time?, image_path?, sid_sha256?, session_id,
readback?,
final_owner { pid, started_at },
final_owner_observed, final_owner_resources_finalized,
same_generation, accepted, errors
```

A question mark here means the JSON key is omitted when unset. Explicit peer
DATA hashes the SID; the request contains the private SID used for comparison.
Native error text remains a production diagnostic and must not be assumed to
be scrubbed of private details.

`readback`, when reached, contains `owner_observed`,
`owner_resources_finalized`, `readiness` and `connection`. The existing API
readiness type has **capitalized JSON keys**, because its fields have no custom
JSON tags:

```json
{
  "ReconcileReadyPresent": true,
  "ReconcileReadyValid": true,
  "ReconcileReady": true
}
```

This shows the successful flag shape, not an observed live-peer result from the
empty fixture. All three must be true, with nil readback errors and unchanged
owner generation, for peer acceptance.

`connection` contains `acquired`, `close_calls`, `close_attempted`,
`close_returned`, `closed`, and optional `close_error`. A reached exchange must
receive exactly one successful original Close. Readiness flags remain visible
as DATA if a late Close fails; that failure still prevents acceptance. The
getter does not invent a process-resource Boolean for the checked native
identity API, which conveys its process/token close failures through its error.

## 7. Acceptance rules and limits

After accepts only a new transaction and receipt digest relative to before. If
the target transaction already appears in the before event baseline it is
stale. A same-transaction event with different exact bytes or another newly
observed committed event prevents unambiguous acceptance. Exact retry copies in
multiple carriers count as one event.

The controller must independently exclude concurrent admitted operations. The
bounded expected pending/log observations cannot establish absence of every
unseen pending transaction. Initial/final equal receipt and recovery bytes show
two equal endpoints, not an atomic snapshot or a hostile-writer lock; an
intervening change-and-restore is not ruled out.

Current peer acceptance is a subsequent native observation. It does not recreate
Product's original creator handle, private control binding or authority to exit
a process. `reconcile_ready` means initial reconciliation was scheduled by the
existing protocol; it does not certify the whole fleet's health. Receipt/event
task-set digests are consistency of one issuer, not independent XML/calendar
verification.

The getter does not perform full recovery-schema admission, installed executable
hashing, actual task/XML/calendar checks, watchdog/autostart/autorun acceptance,
or original A01 foreground/capture receiving. New V3/event/peer DATA cannot turn
a nonzero Product exit, unknown original wait, failed capture close, unresolved
B completion or unavailable saved-fleet route into success.

The qualified native runtime scope was exactly two calls to a separate test
namespace binary: accepted empty `before`, followed by refused empty `after`
with the same retained baseline. That received twenty finalized native absence
observations and original process/stdin/stdout/stderr closure, with an unchanged
empty state tree. It did not qualify production KnownFolder allocation/free or
successful live IPC. The normal binary was built but not run against installed
state. No claim of overall A–D completion follows.

## 8. Implementation references

**Table 8. Source of the interface statements.** The published `*.go.txt` files
become the corresponding logical Go paths through §2.1.

| Reference | Exact responsibility |
|---|---|
| [S1] `cmd/main_windows.go` | Request/result/baseline JSON fields; limits; duplicate-key and request validation; binding digest; stdin/stdout and exit handling |
| [S2] `cmd/observe_windows.go` | Original observed reads and absence; production receipt codec; expected bundle comparison; recovery projections; before/after orchestration; current peer |
| [S3] `cmd/events_windows.go` | Pure producer mapping; normalized carrier parsing; incomplete-tail refusal; exact pending/log comparisons; deduplicated baseline and conflict detection |
| [S4] `bridge/a01_getter_bridge_windows.go` | Tagged no-audit original reader bridge and authenticated status exchange with original connection Close observation |
| [S5] `cmd/getter_windows_test.go`, `bridge/a01_getter_bridge_windows_test.go` | Addressed composition, error/absence/closure and ambiguity cases; no full installed acceptance claim |
| [S6] Complete-source `internal/cli/windows_product_pair.go`, `windows_canonical_entry_set.go`, `windows_product_pair_wiring_windows.go` | Producer receipt/event/recovery field meanings and exact event construction |
| [S7] Complete-source `internal/api/state_read_observation.go`, `state_read_policy_observation.go`, `supervisor_ipc_status_client.go`, `state_paths_envfallback.go` | Native observation projection, policy namespace, readiness semantics and existing test namespace tag |
| [S8] Complete-source `build.ps1`, `internal/binaryadmission/windows_product_registry_compiled.go` | Exact registry bytes-to-linker mapping and required compiled registry decoder |

The digest table in the copy recipe identifies the tested six-file code set.
The retained qualification document identifies the original compilation,
registry, binary and receiving evidence. This interface adds portable
instructions and field documentation; it does not add runtime code, scripts,
dependencies, tests or a new native execution claim.
