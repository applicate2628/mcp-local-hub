# Reader #627: controlled native close failures

**All 22 native library tests passed, with zero failed, ignored, or filtered tests.** One new test exercises seven real `CloseHandle` failure schedules on explicitly owned, close-protected handles. The production reader, public API, Cargo inputs, and dependencies are unchanged. Go remains the product implementation.

## Contents

1. [Contract and change](#contract-and-change)
2. [Native execution](#native-execution)
3. [Original ownership and public representations](#original-ownership-and-public-representations)
4. [Scope and remaining work](#scope-and-remaining-work)
5. [Retained evidence and disposition](#retained-evidence-and-disposition)

## Contract and change

The reviewed base is [`f8a40d56c22f2b864e19583b926a000e557d2c46`](https://github.com/applicate2628/mcp-local-hub/commit/f8a40d56c22f2b864e19583b926a000e557d2c46). The [previous 21-test record](../reader-read-cleanup-20261126/README.md) already qualifies a genuine partial `ReadFile` failure combined with substituted cleanup statuses. Those older cases retain that interpretation.

The two-file delta reuses the existing per-call operation fixture and process-handle counter. A private `ProtectedReaderHandle` receives the original sole owning handle and sets `HANDLE_FLAG_PROTECT_FROM_CLOSE`. The unchanged production `close_once` consumes that owner and calls the real `CloseHandle`. The fixture records the actual result and verifies that the same handle remains protected before clearing its own bit and releasing the fixture. There is no second owning alias and no production retry of a failed numeric close.

The fixture's release is checked against the process-handle count before result assertions. During unwinding its guard attempts the same protected-handle recovery. If protection has been lost, it refuses numeric-handle cleanup; it cannot report successful recovery merely because another handle happens to have the same number. `GetHandleInformation` here checks protection flags, not file metadata.

**Table 1. Seven schedules inside the new test root; all completed.**

| Input and protected close | Required result |
|---|---|
| Valid input, early root/parent close | `close-parent` is primary; the later retained handle is also consumed. |
| Valid input, final close | No byte result; exact actual final-close error retained. |
| Valid input, retained-parent close | No byte result; exact actual parent-close error retained. |
| Valid input, final and retained-parent closes | Both actual cleanup errors retained in final → parent order. |
| Genuine partial-read failure, final close | Original `read-final / ERROR_LOCK_VIOLATION` remains primary, with separate cleanup error. |
| Genuine partial-read failure, retained-parent close | Same primary error and separate parent cleanup error. |
| Genuine partial-read failure, both closes | Same primary error and both ordered cleanup errors. |

The three read-error combinations reuse the existing independent one-byte lock and assert the `[4096, 2]` request sequence. Close error codes are captured from the actual calls and compared without substituting a guessed numeric value. Existing synthetic metadata/cleanup permutations remain separate.

## Native execution

The exact eight crate files were materialized from already present Git objects in one sparse worktree. No clone, fetch, toolchain installation, or persistent runtime environment was needed. The 13 dependency archives already in the installed Cargo cache matched the current lockfile's hashes. The existing verified preparer extracted 797 archive files, 24,348,685 bytes, and generated their checksum manifests in the private scope.

Preparation original **77176** closed with exit 0. `rustfmt --edition 2021` and its check completed through the existing native owner. The formatter changed only the layout of `failure_tests.rs`; its final SHA-256 is `b64480c81875942fbecd0fb7b2c7cc703f7a42c5a678ea929e3ff0a7c725e2eb`. The final `read_tests.rs` hash is `c19260b230f34f5314906f1c46a3061e9ad9551a13967509e7d0c73513769074`.

The one full library invocation was:

```text
cargo test --manifest-path <exact sparse worktree>/experiments/rust-anchored-read/Cargo.toml --offline --locked --lib --target x86_64-pc-windows-msvc -- --test-threads=1
```

[run.json](run.json) is an explicitly declared logical-path-role projection of the actual argv, time limits, and environment. It is DATA, not an executable configuration: native paths must be bound and admitted before any new run. Exact original bytes remain privately retained. Cargo used the already prepared private vendor and empty target, two compilation jobs, and one test thread. The admitted Rust/MSVC/SDK inputs were hashed before execution. Profile, temporary, and test-fixture data stayed inside the new run scope. No focused replay, Cargo check, Clippy run, network access, or installation was added.

Native original **37204** closed with exit 0. Cargo reported compilation in 2.06 seconds; the 22 tests reported 0.03 seconds. The native controller took 2.89486 seconds. These are execution durations, not comparative performance measurements. The original controller receipt was last written on **4 December 2026 at 14:32:05 Moscow time (UTC+03:00)**; its UTC file timestamp is retained in [PUBLIC.json](PUBLIC.json).

## Original ownership and public representations

The existing `run_wave_commands_v2.py` command owner and its pinned Windows Job guard were unchanged. A Job is the Windows process-containment object. The privately retained data-only admission helper rebinds the previous Reader snapshot mechanism to this actual preparation and source; it starts no process. Its original hash is recorded in [PUBLIC.json](PUBLIC.json); a redundant projected script is not included. All 13 vendor manifests and their 797 files are checked before and after Cargo. The old missing preparation receipt is neither recreated nor used as a claim about a new run.

The four original commands—Git identity, admission, Cargo test, and final admission—closed with exit 0. Their original processes were reaped, Jobs were empty, native handles closed, and all eight stdout/stderr reader threads joined. Each stream reached EOF and closed its pipe and capture. No command timed out or terminated its Job. The controller was reaped and its capture handles closed; both controller captures were empty.

The unchanged receiver checked all eight original captures, totaling 2,949 bytes, three complete maps of 48 input hashes, and a fresh physical read of the same 48 files. All eight crate source files matched before and after Cargo. Root independently received the exact 22 test names and native closure in [root-full-crate-acceptance.json](root-full-crate-acceptance.json). [cargo-test.stdout.txt](cargo-test.stdout.txt) is an exact original capture. [cargo-test.stderr.txt](cargo-test.stderr.txt) is a declared literal-role projection: original and public byte identities are separate in [artifact-index.json](artifact-index.json). All eight exact original captures remain privately retained.

**Table 2. Principal native original identities.** The linked receipt and admission are public DATA projections. This table retains original hashes; [artifact-index.json](artifact-index.json) separately identifies the public files. Root receiving, source-after, and Root acceptance contain no private paths and remain byte-exact originals.

| Record | Original SHA-256 |
|---|---|
| [receipt.json](receipt.json) | `604e3897058903ae6274b98ea186e1f0b3f3de522075c7fdbdfbe63e2539e850` |
| [root-receiving.json](root-receiving.json) | `2c5c8afdf7062a3cd0211291039b0d17fcbc4a017ce90ef1f7ecbe20ddd27b4f` |
| [admission.json](admission.json) | `715a188be16b2f93620adf3974408f0d22fd8965c0da9ab9aa7634795526b658` |
| [source-after.json](source-after.json) | `6cfb1dea5732a8d48abf509d1ce88425b049c4e7f3dec04db276b0d00708cc60` |
| [Root acceptance](root-full-crate-acceptance.json) | `fddf453eeda4fab49abc9edf486d9b3af191564344e521a0b2128c83fc44ce64` |

The public packet uses the existing #627 [logical-role representation contract](../../../qualification/go-reader-custody-20261130/README.md#4-получение-результатов-и-закрытие-ресурсов) and [artifact index pattern](../../../qualification/source16-r16-20261130/artifact-index.json). Physical prefixes are replaced in JSON keys and string values, followed by declared LF serialization. Other JSON values, closure fields, results, original hashes, and original byte counts remain unchanged. Consequently, a hash or capture byte count inside a projected receipt still describes the native original; it is not the public file's identity. The projected stderr changes only declared path literals and preserves its other bytes. Exact original/public derivation was checked privately, including reverse projection; public readers cannot recover private prefixes without the retained private map. No scanner, gate, exception, or publication authorization is supplied by this representation.

[PUBLIC.json](PUBLIC.json) retains source, tool, preparation, cleanup, and publication-scope facts, with private artifact identities labeled as such. Attributes preserve the declared public bytes. This documentation and the crate README were updated after the test. The two compiled test files and all production/Cargo files were not changed after acceptance; the documentation update is not presented as another test run.

For a deliberate new run, use an already available compatible Windows toolchain and the existing native owner. Verify the eight historical source hashes in [source-after.json](source-after.json), the 13 lock-pinned dependency packages, and the admitted tool hashes in [admission.json](admission.json). Restore the closed private vendor from trash or use the existing verified preparer against the already cached, lock-matching archives; no download or installation is implied. Supply a fresh owned fixture/profile/temporary scope and target, keep Cargo offline, clear Rust flags/wrappers, and run the one command above serially. Receive the original process/Job/stream closure and all 22 exact names from [Root acceptance](root-full-crate-acceptance.json). Record new source and dependency identities for any changed input; a later run cannot inherit the old PASS. The published role-bearing argv/config must not be executed without actual bindings.

## Scope and remaining work

This qualifies controlled native `CloseHandle` failures on the owned protected handles in Table 1, including a genuine primary read error combined with native cleanup errors. It does not qualify every naturally occurring close failure, more filesystems, or more Windows versions.

The native runs used ordinary files on a local Windows filesystem. The Reader accepts drive-absolute roots and retains the regular-file handle it opens. We found no documented way on the qualified filesystem to make `GetFileInformationByHandle` fail after acquisition while the retained handle still identifies that file. Invalidating the handle breaks ownership, a named pipe changes the object type, and a UNC root falls outside the accepted path syntax. Microsoft documents that a network filesystem or server can return an error or partial information. [GetFileInformationByHandle](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-getfileinformationbyhandle)

**Native metadata failure and its combination with cleanup failure remain unqualified.** The existing metadata tests substitute an error after successful inspection. The confirmed native read and close failures are listed in Table 1.

There is no Go adapter, product integration, installed release, or product-lifecycle acceptance in this change. The production API, dependencies, and version are unchanged by this test-only qualification.

**Publication readiness has not been reached.** The exact base [CLAUDE.md mandatory PR workflow](../../../../CLAUDE.md#pr-review--merge-workflow-mandatory) requires the following before push, without a Rust-only exception:

```text
go build ./...
go vet ./...
go test -count=1 -timeout 5m ./...
go test -tags=test_state_path_env -count=1 -timeout 5m ./internal/api/ ./internal/cli/
```

Those whole-repository build/vet checks and both Go test commands are **NOT_RUN for this Reader change**. The source remains a sparse Reader-only worktree; it was not expanded into another full runtime. The accepted 22-test native library result is separate. A supported admitted git-push carrier is also unavailable in this session. This record supplies no Reader push handoff and does not claim code publication.

## Retained evidence and disposition

This directory follows the existing Reader verification layout and the current #627 public role-projection convention. [artifact-index.json](artifact-index.json) distinguishes exact original files from projected JSON/captures and a derived public summary. The exact native originals, input/config/helper data, private role map, and complete receipts remain in the private control scope. Vendor contents, build products, caches, and generated fixture payloads are not committed.

After acceptance, five completed scopes were moved to trash and read back: 1,106 regular files, 72,750,096 bytes, and four reparse entries. Vendor, target and two empty temporary directories moved to disposable trash; the small fixture/runtime directory moved within its original volume so its links were preserved without traversal. All source paths are absent and all destinations present. The four links target only paths inside the original closed runtime, whose original target entries are now absent; no link points into an active or unknown scope. [PUBLIC.json](PUBLIC.json) retains the disposition and original cleanup-receipt identity. The common Cargo archive cache was untouched. No purge was performed.
