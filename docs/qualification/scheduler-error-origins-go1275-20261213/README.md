# Windows Go 1.27.5 native error-origin qualification

Date: 2026-12-13. Source base: `d0d3b7452fd5cc82abbc904ef79d99f8149b3b08`.

## Contents

- [Result and invariant](#result-and-invariant)
- [Source evidence](#source-evidence)
- [Origin and callback review](#origin-and-callback-review)
- [Regression evidence](#regression-evidence)
- [Scope and limits](#scope-and-limits)

## Result and invariant

Go `go1.27.5` is now separately qualified for the Windows native error summaries
owned by `weeklyProductionNativeErrorContracts` in
[`weekly_refresh_call_graph_origins_test.go`](../../../internal/api/weekly_refresh_call_graph_origins_test.go).
The owner admits this exact version in addition to the previously reviewed
`go1.27.4`. Production code is unchanged.

The invariant is that the admitted native error producers and standard formatting
wrappers have closed error origins: they cannot conceal an application callback
that acquires the settings mutex. A changed source body, module replacement,
unreviewed producer/signature, custom formatting method, unknown error origin, or
unreviewed SDK invalidates that proof. These rejection mechanisms remain intact.

This change follows an observed default `internal/api` failure in
`TestWeeklyRefreshLockOrderInventory`: the installed compiler was Go 1.27.5 while
the version gate admitted only Go 1.27.4. That earlier result remains a failure;
the scoped verification below applies to the patched owner.

## Source evidence

The actual compiler reported `go version go1.27.5 windows/amd64`. Its executable
SHA-256 is
`cda035f9e5a2a0683c407d02c837912e4e8a9032a935fc5180b73b0bc9781b67`.
The installed `VERSION` file contains `go1.27.5` and release time
`2026-12-04T21:51:27Z`.

The actual module resolves to unreplaced `golang.org/x/sys v0.47.0`. Its module
and go.mod sums are recorded in [qualification.json](qualification.json).
The six installed standard-library files and four module files were compared
directly, byte for byte, with the retained source captures from the
[Go 1.27.4 qualification](../scheduler-generation-error-origins-20261123/README.md).
All ten complete files, **602,512 bytes**, are identical. No expected source hash
was changed in the owner.

**Table 1. Reviewed complete source files.**

| Source | Bytes | SHA-256, identical in both captures |
|---|---:|---|
| `toolchain/src/errors/errors.go` | 3091 | `865b9cce008bf68d4d2cc4146455a9c5692756bbe57be29ee1ef0de345dafe1e` |
| `toolchain/src/fmt/errors.go` | 2299 | `01fd304868493a3aa1198cc79a56274930f687353e9405211ca063c1b8195ea6` |
| `toolchain/src/fmt/print.go` | 33315 | `10d7cd625d83a15f70b6e61641d3cebd4e4d49d7e0f2a24d5d2b59988074d2f7` |
| `toolchain/src/syscall/syscall_windows.go` | 57661 | `d1d263b03c6296ca78344bf981242020a9ec344c23e558b80c03fbc4ad777620` |
| `toolchain/src/syscall/zsyscall_windows.go` | 57509 | `111e00a4bf0cfad03076efb0067c014f349255015b455aa2f99709dd7c147c99` |
| `toolchain/src/syscall/dll_windows.go` | 10484 | `fea84c96a3b8cbe83e7670fdf87db829de71e192d099d9e8ef1539dd9991a5ca` |
| `x-sys/windows/syscall_windows.go` | 88929 | `589a6e28bca016f69eb25b75e82a808162d707de98d3d50367337303dcdd7018` |
| `x-sys/windows/zsyscall_windows.go` | 209178 | `c40bdeba110bf46782feb55976a00c88c2ae51d8c812de5ae023326eeb083c92` |
| `x-sys/windows/types_windows.go` | 129524 | `afa1ce9faf38958759a3cabca512e105bf937970e8ed411e6d8a7a9fa9de4558` |
| `x-sys/windows/dll_windows.go` | 10522 | `1c62d9345dd0c1d8e660792c1955a407b2049210c3bd2d8000004375f07afed9` |

The retained source archive is
[`scheduler-error-origins-20261123-57604a3a.zip`](../scheduler-generation-error-origins-20261123/scheduler-error-origins-20261123-57604a3a.zip),
SHA-256 `26501be50a4ba36c136963fd4e68f42984d1df12af49233b079fdee6540b9102`.
The three nested capture hashes, receipt hashes, and exact member mapping are in
[qualification.json](qualification.json). This reuses the retained source bytes
without duplicating another source archive.

## Origin and callback review

The current bodies were reviewed together with the prior qualification:

1. `windows.UTF16FromString` delegates to the reviewed syscall conversion.
   A NUL-containing string produces `syscall.EINVAL`; otherwise conversion returns
   a UTF-16 slice and nil. `NewNTUnicodeString` preserves that error, also returns
   `EINVAL` for an excessive length, and otherwise returns the native string and nil.
2. The generated `NtCreateFile` and `NtSetInformationFile` wrappers return nil for
   zero status and `windows.NTStatus(r0)` for nonzero status. The contract keeps
   their exact error-result slots and signatures.
3. `syscall.Errno.Error` and `windows.NTStatus.Error` format native numeric values
   using the reviewed Windows message/DLL helpers and string fallbacks. The
   generated message wrappers preserve native `Errno` results. DLL lookup errors
   store message strings; lazy DLL/procedure synchronization is internal to these
   reviewed helpers. No application-supplied formatting or settings callback is
   introduced by this admitted path.
4. `errors.New` stores a string. The reviewed single-error `fmt.Errorf` wrapper
   stores the formatted string and its wrapped error; `Error` returns the stored
   message and `Unwrap` returns that error. General fmt dispatch can invoke user
   methods, so the existing summary still requires exactly one `%w`, the exact
   reviewed string operands, and a proved inner origin. Unknown formats, extra
   operands, named strings with methods, user `Error`/`Format` methods, and opaque
   inner errors remain rejected.

Full-file equality supports carrying forward this bounded body review; it is not
a claim about every Go compiler implementation or every Windows call. The owner
still checks all ten installed fingerprints at execution, exact package
identities and producer signatures, `Errno`'s `uintptr` and `NTStatus`'s `uint32`
underlying types, and the absence of unreviewed leaf methods. The explicit
unknown-version rejection is retained.

## Regression evidence

The existing tests ran with Go 1.27.5, `-count=1`, `-timeout 5m`, JSON events, offline
unreplaced modules, and the same exact anchored root selection in both modes:

```text
TestWeeklyRefreshLockOrderInventory
TestWeeklyTypedNativeErrorContracts
TestWeeklyTypedNativeErrorFormatting
TestWeeklyTypedLocalLiteralOrigins
TestWeeklyTypedContextOrigins
TestWeeklyTypedErrorOrigins
TestWeeklyTypedImportedErrorOrigins
```

**Table 2. Independently received scoped results.**

| Build mode | Root passes | Subtest passes | Failed | Skipped | Natural exit |
|---|---:|---:|---:|---:|---:|
| default | 7 | 80 | 0 | 0 | 0 |
| `test_state_path_env` | 7 | 80 | 0 | 0 | 0 |

The existing negative fixtures include changed-source rejection, exact package
identity and native-type checks, hidden settings acquisitions through `Error`,
`Format` and `String`, unknown imported producers, opaque wrappers, and finite
origin budgets. The real production lock inventory passes under both build modes.
No test that merely repeats the version predicate was added.

The original native command owners reported natural zero exit, reaped direct
children, zero remaining job processes, closed handles, and no job termination.
The original stream readers reached EOF, closed their pipes and captures, and
joined. A separate receiver verified all capture hashes and byte counts, selected
root terminals, zero failures/skips, the actual SDK/module source fingerprints,
unchanged observed inputs, and the original controller's reaping and capture
closure. `gofmt -l` produced no output.

The independent receiving record SHA-256 is
`b2b61a190197020580621b1b94f67a979f6e353806dce1385da6c0e8727c6f47`.
The command receipt SHA-256 is
`167c45e1e45bd1d745b2f4576d33886ec46527d176abcb2e00691a60f5a57fce`.
The original controller closure receipt SHA-256 is
`14c28c7dbe5f3a0e2ac420536429e40a3981202fb18a325c9861cb2ba02298a4`.
Mode-specific event hashes, exact root names, and source identities are recorded
in [qualification.json](qualification.json); the full command outputs and
receiving records are retained with this change's evidence bundle.

## Scope and limits

This record qualifies the owner proof for the observed Windows Go 1.27.5 and
unreplaced x/sys v0.47.0 source bodies. The previous Go 1.27.4 sources were compared
through their retained capture; Go 1.27.4 was not executed again. The available
PATH compiler entries resolved to the installed Go 1.27.5.

The change is limited to the owner test gate and this qualification record.
The already-running immutable full-suite inputs were not edited, and no additional
full run was started for this qualification. These scoped passes do not claim a
new full-suite pass. Unknown SDK versions and altered reviewed bodies remain
unqualified.
