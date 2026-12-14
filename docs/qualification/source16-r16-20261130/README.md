# Source16 / r16 — diagnosis of the closed full-test failures

## Contents

1. [Result and scope](#1-result-and-scope)
2. [Original completion evidence](#2-original-completion-evidence)
3. [Failure groups](#3-failure-groups)
4. [Exact causes and bounded correction candidates](#4-exact-causes-and-bounded-correction-candidates)
5. [Limits and remaining work](#5-limits-and-remaining-work)
6. [Source and evidence index](#6-source-and-evidence-index)

## 1. Result and scope

**The two full commands remain FAIL. Their failing CLI invocations have received original native completion and closed captures.** This is a functional failure with completed custody, not a successful qualification and not a timeout inferred from an outer summary.

The source declared by both original CLI receivers is `12f001ed2120209bd6909431a62feb10767b7009` (Source16), tree `3334e64cc208b8e19a0e492656acc0a73bec68a7`. The source-freeze record identifies 4 changed files from Source15 and 4,888 unchanged files; its earlier pre-run status does not replace the later full-test results. [E1, E2, E3, E4, E7]

This review read the retained original records and relevant source. It started no native processes, repeated no tests, changed no source, and performed no installed action. It does not clear historical r14 or r15 holds. **Whether these failures are the same as or different from the unresolved Source13 cause is UNKNOWN.** No accepted exact Source13 diagnosis was available in this bounded task.

**Table 1 — full commands and CLI inventory results**

| Lane | Full command | Full exit | Received package records | CLI top-level tests | CLI terminal test/subtest records | Failed top-level / terminal | Mandatory CLI roots failed |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Default | `go test -count=1 -timeout 5m ./...` | 1 | 62 | 1,997 | 3,496 | 44 / 61 | 15 of 21 |
| Tagged | `go test -tags=test_state_path_env -count=1 -timeout 5m ./internal/api/ ./internal/cli/` | 1 | 2 | 2,000 | 3,506 | 44 / 61 | 15 of 21 |

The two CLI lanes have exactly the same failed root names and failed terminal names. Each has one package terminal outcome, `fail`. The original coverage ledger has no missing top-level tests, unexpected tests, duplicate starts or terminals, starts lacking a terminal, terminal without start, or missing/duplicate package terminal. The extra tagged inventory is not counted as default coverage. In each full command's received list, the only nonzero original replay is `mcp-local-hub/internal/cli`. [E2–E4]

The existing `go build ./...` and `go vet ./...` commands exited 0. Those results do not reclassify either test command.

## 2. Original completion evidence

The full run contains 11 command rows. Its custom test rows carry `literal-phase-original-settlement-v1`, with 62 and 2 original receiver records respectively. The selected CLI receiver records link the nonce, request hash, response hash, exact receiver hash and original foreground result. The receiver nonce and request hash agree with the phase's original replay record. The foreground proof embedded in each receiver was compared as JSON with the separately read original `suite/result.json`; both comparisons agree. This checks the actual child proof, not only the outer `commands_quiescent` flag. [E2–E6]

**Table 2 — original failing CLI receipt chain**

| Lane | Receiver suffix under `<r16>` | Bytes | SHA-256 |
| --- | --- | ---: | --- |
| Default | `x25c78e44abe3/receipt.json` | 1,380,581 | `1eef2c5e466d9a5050280c2fa44727fa37db9be60643db69dbc8a5c8da35e580` |
| Tagged | `x8618a366908e/receipt.json` | 1,383,292 | `17628a97c546c80a9ec592f9374d7a402af7f3e7d1de2d1c7e770d46da874a2d` |
| Default | `x25c78e44abe3/suite/result.json` | 15,960 | `888e40e5df4421c3557efc205c95ff21b653a21f11ac50e73c5c177164034872` |
| Tagged | `x8618a366908e/suite/result.json` | 15,960 | `90af5b51202ffa80a39a76dddf73b96dbf843dcca6c51f136f1ee945df053136` |

Both original foreground results report:

- An acquired original process and known original wait result, exit 1; no requested terminal action and no cancellation.
- Known job accounting, all original job members exited, final active count 0, and native handles closed without an error. Total accounted members were 495 in default and 484 in tagged.
- Original Job, Process, Thread and Wrapper close attempts with `ClosedKnown=true`, `Closed=true`, and no close error. The three inherited-handle close records and the attribute deletion/free record are also received.
- Four path-pin groups, 25 acquired pins and 25 confirmed closes per invocation.
- Both stream workers complete, both EOFs received, neither 16 MiB stream limit exceeded; every acquired stdin/pipe endpoint and both output sinks closed successfully.
- `native_complete`, `io_complete`, `sinks_finalized`, `settlement_complete`, `escaped_cleanup_proved`, `physical_complete` and `capture_access` true; `custody_retained=false`.
- Binary measured after the run and unchanged, while `qualification=FAIL` and the failure remains `whole CLI qualification failed`. [E5, E6]

These observations cover the result's declared `original-root-and-original-job-members` scope and its source-pinned test-owned original wait/release paths. They are not a census or release of unrelated process owners.

**Table 3 — original failing stdout and stderr**

| Lane | Stream suffix | Bytes | SHA-256 |
| --- | --- | ---: | --- |
| Default | `suite/stdout.raw` and identical `suite-owner.stdout.txt` | 751,844 | `9aef683fe4593f246a0049f08eba5190efcf0a515e93ae8ffff39ba82acbe77f` |
| Tagged | `suite/stdout.raw` and identical `suite-owner.stdout.txt` | 756,928 | `65a3156b0b1c69fe1766a98c89a7c33a5cc84082b5aa3a63acadcbadfd1fd314` |
| Default | `suite/stderr.txt` | 1,313 | `3f97d5dfe642db7c28faa82bd8f7b60890e2b8b736278463f9b0988877dae56b` |
| Tagged | `suite/stderr.txt` | 1,313 | `1c1e0f1de7c7dda8c2af035b30d8d55cdef2f14182bb6dfbe1f31e7013061b32` |

The replayed `suite-owner.stderr.txt` is 1,344 bytes in each lane: it also contains the foreground owner's final failure message. Its hashes are `b25b34556ff0bc6cf31359a96c123b9c60cfbe5e5f120cc05f5631f8d999d5a3` and `62c318959324392b1d91c1235af660738dda029666fdef8620441fd1da4e94d5`. The receiver correctly reports stderr as not forwarded identically. This difference is not treated as a lost capture or as an additional independent test failure. The original stderr contains expected synthetic maintenance diagnostics; the named failures and assertion messages are in stdout. [E3–E6]

Pins in Tables 2–3 come from the existing parent/receiver chain. This read-only review did not represent text normalized by the remote file reader as a new native byte-hashing run.

## 3. Failure groups

**Table 4 — all 44 failed roots and 61 failed terminal records, grouped once**

| Group | Failed roots | Failed terminal records | Confirmed observation | Classification |
| --- | ---: | ---: | --- | --- |
| Serena migration | 14 | 17 | Real preparation returns `Object Name not found` before cutover | Preparation prerequisite not received; exact native operand and product-versus-fixture cause remain unknown |
| Reconcile drift/apply | 20 | 22 | A generated `route-front` row adds an extra drift/action to narrowly scoped fixtures | Fixture expectations do not isolate the current built-in route convergence |
| Non-upgrade cold recovery | 2 | 10 | Direct rollback calls eventually use an unbound journal reader | Stale direct-call fixture composition; normal recovery entry binds the owner |
| PE canonicalize/replacement | 2 | 4 | Empty command binding is rejected before the intended PE assertion | Stale candidate/admission fixture |
| No-client dry-run | 1 | 2 | Hard-coded port 61234 is reported occupied or unverifiable | Host-dependent test prerequisite; actual port-owner reason not established |
| Corrupt-intent diagnostic | 1 | 1 | A real decode error names the intent file but differs from the expected message fragment | Over-specific diagnostic assertion |
| Pipe DACL | 1 | 1 | Whole-descriptor substring search matches owner `O:BA` | Confirmed false-positive assertion |
| GUI pair autorun OFF | 1 | 1 | Early projection clears the callback for the final command boundary | Confirmed code/contract divergence; retain as a possible production defect pending contract decision |
| Injected journal-read failure | 1 | 2 | Default-reader marker overwrites the late injected function | Stale injection composition |
| Native workspace producer | 1 | 1 | `workspace register --backend serena` rejects the absent flag | Confirmed stale command invocation |
| **Total** | **44** | **61** | | |

A failed terminal count includes the failed root and any failed subtests. It is not the number of independent defects.

## 4. Exact causes and bounded correction candidates

### 4.1 Serena migration: the current preparation prerequisite was never received

The first representative default failure is stdout line 3903; tagged line 3942. The 14 roots include the actual install/materialization tests and caller-ordering or post-commit tests. Their common first failure is preparation before reap/intent publication, at `migrate_serena.go:856–862`; late registry additions use the corresponding branch at 1084–1087. The default operation calls `PrepareSerenaParsedInstall` at 487 through `defaultMigrateSerenaRunDeps` at 512–522. [S1]

The current common fixture at `migrate_serena_test.go:240–341` isolates home, registry, state and clients and creates an inert canonical file. It is not a complete prepared package fixture. The positive tests at 749–795 and 924–968 still invoke the default preparation path and intend a real install. The current API preparation path has several unwrapped error returns from planning, effect admission and preparation; the saved message alone does not identify which native object was absent. No assertion here identifies the absent object or proves that the package install began. [S1, S2]

For caller-only tests, the file already has `callerMigrateSerenaInstallOperationForTest` at 470–478 and explicit dependency selection in several neighboring tests. Reuse that seam only where the test's intended boundary is a supplied caller outcome. For tests whose criterion is real preparation, materialization or publication, supply a properly admitted existing preparation fixture. Do not turn all 14 into no-op preparation tests, suppress the preparation requirement, or change package gates to obtain a green result. The precise native `Object Name not found` origin remains an evidence gap.

### 4.2 Reconcile: the generated route is outside the legacy fixture's expected set

Representative default/tagged stdout lines are 6816/6855. `handleReconcile` now calls generated-image convergence and `ensureBuiltinRouteDaemonAtStartup` at `supervise_reconcile_ipc.go:273–279`. The original failures consistently show the requested descriptor(s) plus `mcp-local-hub-route-front`; this explains extra drift/action counts and bystander assertions. [S3]

`newReconcileTestFixtureWithStateDir` at `supervise_reconcile_ipc_test.go:188–299` isolates paths and installs a recording event loop, but does not itself disable independent route seeding. Existing narrowly scoped tests already use `setBuiltinRouteSeedingDisabledForTest` (for example 1385, 1525 and 1672). A minimal correction can apply that existing restore-bound seam to only the tests whose declared descriptor set excludes the built-in route. Keep route-convergence coverage enabled in tests that actually accept that behavior. This observation does not prove a product defect in route generation.

### 4.3 Cold recovery: direct helper tests omit the journal binding

Default representative lines 10284 and following; tagged 10323 and following. Both failing roots directly call:

`rollbackCanonicalEntryRecovery(req, withWindowsProductRecoveryDefaults(req.Deps), ...)`

at `windows_canonical_entry_partial_prior_recovery_windows_test.go:95` and `windows_canonical_entry_runtime_recovery_windows_test.go:44`. The generic default binder receives no operation evidence owner. The source-preparation helper binds its own value copy of dependencies, but later rollback journal writes/reads still use the caller's dependency value, including at `windows_canonical_entry_recovery_windows.go:708–713`. The resulting reader rejects nil evidence at `windows_product_journal.go:186–195`. [S4]

The normal entry `reconcileWindowsProductRecovery` allocates one evidence owner and calls `boundWindowsProductRecoveryDefaults(req)` at `windows_product_pair_recovery_windows.go:148–175`. The existing bound helper is at 1139–1145. A minimal direct-call test correction is to retain one explicit request evidence owner and use that bound composition, or invoke the normal recovery entry if that is the intended test boundary. Do not relax the production evidence requirement. These two direct-call failures do not establish that the normal recovery entry lacks a binding.

### 4.4 PE tests: an arbitrary source path is no longer the command's admission input

Default lines 10668, 10672 and the replacement failure immediately after; tagged 10707 and following. `windows_pe_admission_test.go:151–188` calls the older source/target helper with synthetic single-image PE bytes. The Windows path now calls `installWindowsCanonicalEntrySet` with a zero `windowsCanonicalEntryCommandInput`, and the binding check at `canonicalize_product_windows.go:33–37` fails before those bytes can be the PE subject. The helper explicitly ignores its old source-path argument. [S5]

Move the negative PE and replacement cases to the current complete-entry admitted fixture/caller contract, preserving their no-destination-mutation assertions. Supplying invented build metadata or weakening the binding check would not test the real command boundary.

### 4.5 Dry-run: a fixed port is an uncontrolled external input

Default stdout lines 2590–2594; tagged 2597–2601. `install_no_client_config_test.go:109` declares port 61234, and the dry-run executes the real readiness check at 144–145. The reported blocker is “in use by another process, or ownership could not be verified.” The retained output does not distinguish those two cases. [S6]

This is a non-hermetic prerequisite in a test of read-only command behavior. Make the port observation deterministic within an existing suitable fixture, or provide an explicitly admitted free-port fixture with its ownership/race behavior accounted for. Do not change product readiness to accept an unverifiable port. No port census or new port-binding experiment was run here.

### 4.6 Corrupt intent: the cause is present, the required substring differs

Default/tagged stdout lines 2435/2442 report an actual `inspect supervisor-intent.json: decode ... invalid character` error. `install_migration_wiring_windows_test.go:414–415` requires the later-path fragment “supervisor-intent.json present but unreadable,” which also exists in a later production read at `install_migration_wiring_windows.go:1941–1944`. [S7]

The immediate failure is the diagnostic expectation, not a successful upgrade after corrupt input. An appropriate assertion should preserve the actual unreadable/decode cause and then reach the existing checks for zero runner calls and unchanged target/intent bytes. Those later checks were not reached after this fatal assertion; this review does not claim their success.

### 4.7 DACL: owner text is mistaken for an allowed trustee

Default/tagged stdout lines 6020/6059 contain a descriptor beginning `O:BAD:P(...user...)(...SY)`. The parsed DACL equality checks already passed, then `supervise_ipc_windows_test.go:67` applies `strings.Contains(sddl, "BA")` to the entire descriptor. It therefore matches owner text, not an administrator allow-entry in the DACL. [S8]

Remove that redundant whole-descriptor substring check or replace it with a check of the already parsed DACL trustees, keeping the exact expected ACE count and masks. This is a concrete false positive. It is not evidence that the live pipe DACL permits an extra administrator trustee.

### 4.8 Autorun OFF: the early callback consumes the final boundary callback

Default/tagged stdout lines 9838/9877 show `disableCalls=1`, no enable calls, and the fake backend absent. The test at `upgrade_gui_fence_windows_test.go:1607–1630` distinguishes the early projection from a second projection after task close; 1700–1701 requires two calls. [S9]

The exact source cause is `install_migration_wiring_windows.go:1990–1992`: the pair's post-GUI-forward path saves the callback, sets `projectOnFinish=nil`, then performs the early projection. The final boundary at 1612–1618 therefore has no callback to execute after transaction/task-close defers. This is stronger evidence than a generic counter mismatch: the final observation point is absent from this branch.

Keep this as a code/contract divergence until the required two observation points are resolved. If current policy must be projected again after task close, the minimal production candidate is to retain the final callback while performing the early pair projection. Do not merely change the assertion from two calls to one. If the intended contract permits only the earlier projection, the final-boundary documentation and test must be deliberately revised with the lost post-close observation understood. No fix or new acceptance was performed.

### 4.9 Journal-read injection: the default marker replaces the injected reader

Default/tagged stdout lines 11040/11079. The fixture factory calls `productTxnTestDeps` at `windows_product_pair_test.go:471`; that helper applies `withWindowsProductDefaults` at 710–746. It therefore already sets `journalReaderDefault=true`. The test later changes only `ReadRecoveryJournal` at 589, leaving the marker untouched. [S10]

During Prepare, dependencies are rebound at `windows_product_pair.go:732–733`. The defaulting condition at 2147–2149 replaces a reader whenever that marker is true, so the newly assigned failing function is not used. The V3 persistence routine does call its selected reader at 2619; it did not ignore a returned injected failure.

A small fixture correction must install the explicit failing reader together with the corresponding non-default marker, or inject it before defaulting. It should also assert that the injected function was reached. Preserve the production default rebinding, which attaches the current operation's evidence owner.

### 4.10 Workspace native producer: the test passes an absent register flag

Default/tagged stdout lines 11254/11293. `workspace_cmd_test.go:2095` invokes `register <workspace> --backend serena`. The current register constructor at `workspace_cmd.go:162–199` is already the Serena registration command and exposes `--default` and `--languages`. The `--backend` option belongs to unregister at 954–955. [S11]

The minimal correction is to remove `--backend serena` from that test invocation. This retains the intended original producer and its real preparation/receiver checks. Their positive behavior is still unqualified until the corrected invocation actually reaches them in an authorized run.

## 5. Limits and remaining work

The exact lower native cause of Serena's unadorned error and the fixed-port blocker remain unknown. The autorun final-boundary requirement must be resolved before accepting a change. The remaining groups have concrete fixture/assertion explanations, but no suggested correction has been edited or tested.

The source read was scoped to the failed CLI tests and their direct implementation/dependency files. No r15 payload was read, no historical PID was reopened, no environment was created, and no owner or task was stopped. Source13's exact cause stays open. The r16 closure does not change r14/r15 custody or the installed A admission state.

The whole 9.6 MB receipt was not needed as model output: the parent CONTROL projection was read, and the complete commands array was recovered from the original receipt's first 5,000 lines. An earlier large remote read returned `Transport closed`; that transport result was not treated as completion of the original read call. The selected child receipts and foreground results were subsequently read through their exact linked paths. Two guessed source filenames were absent; their actual command/implementation files were then found in the same scoped CLI directory.

## 6. Source and evidence index

Native roots are intentionally represented by roles below; the controller retains the exact private locators separately.

**Table 5 — original evidence**

| ID | Locator | Binding |
| --- | --- | --- |
| E1 | `<B-control>/full-final-v9-source16-parent.json` | 1,990 bytes; SHA-256 `cefbd858f294560aba572d92834ddb9989ea045e04879476b8102e1d287cf764` |
| E2 | `<r16>/full-final-v9-source16/receipt.json` | 9,636,496 bytes; SHA-256 `b031065444baf916ba5d14a3834806615d96f5d0b33695ccbfa6f1d3d87e92b1` |
| E3 | `<r16>/x25c78e44abe3/receipt.json` | Table 2; default CLI original replay and coverage |
| E4 | `<r16>/x8618a366908e/receipt.json` | Table 2; tagged CLI original replay and coverage |
| E5 | `<r16>/x25c78e44abe3/suite/result.json` | Table 2; original default foreground resource and I/O outcomes |
| E6 | `<r16>/x8618a366908e/suite/result.json` | Table 2; original tagged foreground resource and I/O outcomes |
| E7 | `<B-control>/inputs-successor33-v1/source-independent-final-binding-v8/root-source-final-freeze.json` | SHA-256 `29921d26a4608bc9b983f94c53890607f5c179b04306a29c787365a4a536e9e4`; source declaration before the later full run |
| E8 | `<route>/b-r16-control-details-20261130-root-v2.json` | Existing root CONTROL projection; parent receipt pin matches its observed original bytes |

**Table 6 — source references under the declared Source16 root**

| ID | Files and decisive locations |
| --- | --- |
| S1 | `internal/cli/migrate_serena.go`: 469–552, 856–862, 1084–1087; `migrate_serena_test.go`: 240–341, 470–478, 749–795, 924–968 |
| S2 | `internal/api/serena_parsed_preparation.go`: 31–108; `internal/cli/serena_preparation_assembly.go`: 21–79; `internal/api/serena_preparation_assembly.go`: 91–116 |
| S3 | `internal/cli/supervise_reconcile_ipc.go`: 273–279; `supervise_reconcile_ipc_test.go`: 188–299, 1385, 1525, 1672; `supervise_reconcile_descriptor_drift_test.go`: original assertions at 213 and 288 |
| S4 | `internal/cli/windows_canonical_entry_partial_prior_recovery_windows_test.go`: 95–97; `windows_canonical_entry_runtime_recovery_windows_test.go`: 44–46; `windows_canonical_entry_recovery_windows.go`: 187–194, 569–573, 708–713; `windows_product_journal.go`: 186–195; `windows_product_pair_recovery_windows.go`: 148–175, 1139–1145 |
| S5 | `internal/cli/windows_pe_admission_test.go`: 151–188; `canonicalize_product_windows.go`: 18–37 |
| S6 | `internal/cli/install_no_client_config_test.go`: 109, 132–154 |
| S7 | `internal/cli/install_migration_wiring_windows_test.go`: 388–425; `install_migration_wiring_windows.go`: 1941–1944 |
| S8 | `internal/cli/supervise_ipc_windows_test.go`: 44–69 |
| S9 | `internal/cli/install_migration_wiring_windows.go`: 1612–1618, 1702–1717, 1969–2008; `upgrade_gui_fence_windows_test.go`: 1607–1630, 1697–1707 |
| S10 | `internal/cli/windows_product_pair_test.go`: 455–475, 575–597, 710–746; `windows_product_pair.go`: 732–733, 2147–2149, 2612–2633 |
| S11 | `internal/cli/workspace_cmd_test.go`: 2095–2096; `workspace_cmd.go`: 162–199, 954–955 |

No source line reference in this report is a substitute for a later exact-source functional acceptance.
