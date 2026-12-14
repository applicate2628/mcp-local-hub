# Independent actual-diff review — C Reader custody v2

**Verdict: SCOPED ACTUAL-DIFF PASS.** No remaining blocker was found in the five-file frozen candidate. It may proceed to the parent-owned format, build and native acceptance gates. This verdict is not a claim that those gates passed or that the PR is ready to merge.

Reviewer: `/root/c_go_reader_independent_review`. Candidate files were only read; no candidate, native, Git, PR or policy mutation was performed. Only this review and its initial input observation were written in the separate review directory.

## 1. Exact reviewed inputs

Before reading v2 code, the reviewer recorded all three preimages and five postimages in `before-read-pins.json` at `2026-11-29T23:33:31.959753+00:00`. That observation's SHA-256 is `576cfac33cd122fae32371dd051d9b74549a056b87c87999f2e37aa69a60ad40`.

The final frozen manifest was received afterward. All eight code files still match the initial observation by byte count, SHA-256 and Git blob. All manifest artifacts match their declared sizes and SHA-256. Independently applying every unified-diff hunk in memory to the exact preimages reconstructs all five postimages byte-for-byte; this did not invoke Git or alter files.

**Table 1. Frozen packet bindings.**

| Input | Bytes | SHA-256 |
|---|---:|---|
| `candidate-v2/candidate-manifest.json` | 4,659 | `a96e5df6eb8629c3c150a4f5d393604fcba676164f6530d3dc5a410efc0d3924` |
| `candidate-v2/reader-custody.patch` | 36,035 | `a358dbbed36fe836cfd0aa653f070242a830281d68c4e0de246ed7bb2dc15f5e` |
| `after/internal/api/managed_backend_install.go` | 39,475 | `e7ab125b36a16dbef8ce94e0562db93717c800573e8176b4efc9a0269a30b75f` |
| `after/internal/api/state_read_beneath_root_common.go` | 7,224 | `d59e1110a6f0c69778cbce2f04b1ee23c625cd2fd386959e518b2931b70fee74` |
| `after/internal/api/state_read_beneath_root_custody_windows.go` | 2,468 | `0b909f0bf8687698d345a21602e4090a1fff8a27deed926b078809486943b6c9` |
| `after/internal/api/state_read_beneath_root_custody_windows_test.go` | 23,010 | `f5186e60cc1cb6fe619167e46915806334b066fa4f7153acc6efda8f0d201bd8` |
| `after/internal/api/state_read_beneath_root_windows.go` | 10,575 | `85b63fe67334c29583f51430f58ac803ca206319effc1fc7ea74bbe47c4a4977` |

The additional existing type used by the new default-route regression was checked in `reference-pr627/internal/api/managed_registration_types.go`: 14,197 bytes, SHA-256 `b331ec73df1dcb1119d398b4ab48d395b3a00f4a08cd1f3550bd327c8089e18e`, Git blob `6dc63d56294953b08ed03c1465bda86ff2fa0f86`. Its actual private `managedRegistrationFailureError.id` declaration matches the test.

This review checks local packet contents and source logic. It does not replace the parent's fresh native preimage/new-file-absence checks at PR #627 head `1edc1eed990990f73e6a3bc586f7e9449a4c5a13`.

## 2. Previous findings resolved

**P1 — production empty-digest regression: resolved in source.** The default compensation wrapper now passes `ReadClientConfigBackupBeneathRootNoFollow` directly, preserving the original `[]string{leaf}` and empty-digest policy. Its Create function is the original `(managedRegistrationBackupIO{}).Create`. The strict backup adapter is unchanged. The two small private function ports preserve the actual production effect branch without forcing it through the incompatible adapter.

`TestStateReadCustodyCompensationDefaultRoute` calls the real wrapper without fake read/create implementations. It checks that the strict adapter rejects empty digest, a missing inverse is actually created, a pending inverse is refused without rewriting, and a settled inverse is read successfully without rewriting. The protected-missing test still reaches the same real absence/Create branch through isolated fault read and create callbacks.

**P2 — incomplete close-count oracle: resolved in source.** `requireAttempts` now asserts both total and distinct original-owner counts, exactly one mediated attempt per owner, and successful first-close outcomes for every unprotected owner. Call sites require two attempts for ordinary Reader faults, four for the combined concurrent case, and one for each missing-file control. Losing the successful close of the second, unprotected handle no longer silently satisfies this oracle.

**Concurrent join precision: resolved.** The main test explicitly waits for `joined` with a bounded wait before combining fixture state or performing recovery. Recovery remains separate from the immutable original Reader result.

**Missing x/sys test symbols: addressed.** The unavailable `windows.GetHandleInformation` and named protection flag are no longer referenced. The fixture uses one test-local kernel32 procedure and bit `0x2`; it treats a false BOOL as an error even when the native error code is zero. The pointer argument remains live through the call. No production native wrapper was introduced. Actual symbol linking/execution remains a compiler/native gate.

## 3. Retained conclusions on the Reader implementation

The Reader, common error and custody helper are byte-identical to the already examined v1 versions. Their initial immediate adoption, two invocation-owned slots, close-once routing, immutable failed-owner publication under the receiver mutex, and process-lifetime admission barrier remain consistent with the accepted design.

All direct `CloseHandle` calls remain absent from the Reader and custody helper. The single raw close in the fixture is separate, witnessed recovery. Attempt counts remain wrapper-mediated observations combined with this source audit; they are not an independent operating-system call counter.

The mixed cleanup cause has no generic unwrap path. It suppresses aggregate `os.ErrNotExist` while preserving the primary typed fields and underlying diagnostic `Is/As`. Ordinary errors with no cleanup failure keep their original object. Failed owners are retained independently of caller error preservation; equal native errors do not collapse different owners.

## 4. Gates and limits still open

- Gofmt and full package compilation: **NOT_RUN** by this reviewer. Formatting changes require new postimage pins before execution is attributed to them.
- Standard and `test_state_path_env` native profiles, actual default-route effects, protected-original outcomes/recovery, existing Reader regressions and the selected CLI regressions: **NOT_RUN** by this reviewer.
- Race detector and original enclosing process/reader closure: **NOT_RUN / parent-owned evidence required**.
- The proposed seven new roots, twenty leaf cases, twenty-three protected originals/recoveries and thirty-five mediated attempts per mode are expectations, not measured results.
- The revised profile's CLI execution and environment isolation remain subject to the parent's source/environment admission; this local code review does not grant authority over installed Product state.
- No real original-file metadata API failure, Rust compatibility, historical v6 zero-timing closure, performance claim, whole-tree A/C equivalence or external PR review follows from this verdict.

Target the exact PR #627 inputs. The different Source3ebe compensation file is not an approved whole-file overlay. Candidate-v1 and its failed review remain historical failed evidence.
