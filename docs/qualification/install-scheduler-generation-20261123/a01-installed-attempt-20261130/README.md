# A01 installed `setup --clean`: received failure, 2026-11-30

## Contents

1. [Outcome and applicability](#1-outcome-and-applicability)
2. [The five distinct phases](#2-the-five-distinct-phases)
3. [Admission and preserved preimage](#3-admission-and-preserved-preimage)
4. [Actual failure and source bounds](#4-actual-failure-and-source-bounds)
5. [Independent after observation](#5-independent-after-observation)
6. [Current reservation data](#6-current-reservation-data)
7. [Remaining A–D work](#7-remaining-ad-work)
8. [Evidence map](#8-evidence-map)

## 1. Outcome and applicability

**A01 is FAILED. One actual ordinary `setup --clean` invocation exited 1; installed acceptance was not received.** Two earlier refusals occurred before Product launch. No Product retry, recovery action, automatic restore or termination was issued.

The attempted ordinary Windows bundle was built from C9 `c9e3be924f32a0e639ef0ac94234f9a586f0fa7a`, version `0.4.67+qa.20261130`, build date `2026-11-30T01:44:46Z`. Its expected build ID is `646d30cf19ae4959b1896911d2fde9d9`; the expected registry projection is `4b90539cb5458a4e2026ace9d736452b117f8a5a0c2fdbcabbcf78aaace81228`. The retained command is represented publicly as:

```text
<ordinary-built-entry> setup --clean
```

Exact entry, Product and identity-file hashes, private-path binding provenance and the ordinary getter hash are recorded in [qualification.json](qualification.json). The source composition and bundle identities apply to C9. They do not qualify the whole public #660 branch.

This packet preserves the actual failure and subsequent read-only DATA observation. It adds no source correction or functional rerun. The existing foreground caller and result getter remain in their previously published scope; the new result changes installed A01 from **NOT_RUN** to **FAILED**.

## 2. The five distinct phases

**Table 1 — execution and observation boundaries**

| Phase | Received outcome | Product invocations | Meaning |
| --- | --- | ---: | --- |
| First bootstrap | Original terminal exit 1 | 0 | Shell-carried JSON failed decoding before entry to the one-invocation driver. The intended Product output directory was absent at that observation. |
| First caller construction | Original terminal exit 1 | 0 | The unchanged constructor rejected inherited `MCPHUB_` overrides before the sole `operation.start` call. The failed directory containing only temporary state was retained. |
| Actual foreground | Original wait returned exit 1; caller context and both file captures closed | **1** | The corrected driver used a distinct output directory and removed inherited overrides before the unchanged constructor. This is the only Product invocation. |
| In-driver after reader | FAIL with **zero commands** | 0 | The original guard rejected the missing attached hidden console before it admitted a getter command. This receipt remains unchanged. |
| Independent after reader | Getter exit **1**, original native/stream receiving CLOSED | 0 | The later ordinary read received negative DATA. Its outer coordinator returned PASS because that expected failure and the original resources were received. |

The foreground stdout is zero bytes. Its stderr is 179 bytes, SHA-256 `7352275f92feb825b7915bf969d9b462bd05487f5b87a97b18108d09520c325f`. The 600-second work deadline was not exceeded. The original foreground receipt is `FOREGROUND_CLOSED` / `FOREGROUND_FAILED`; the composition remains `A01_OBSERVATIONS_FAILED`.

The foreground caller received its original `Popen` wait and exited the `Popen` context. **Its receipt explicitly has `native_process_handle_close_observed=false`.** Capture hashes cover the original file extent after receipt; absence of later descendant writers was not proved. The fully received native/stream closure of the independent getter is a separate fact and does not fill that foreground observation gap. Caller invocation IDs are not Product transaction IDs.

The composition retains earlier launch snapshots together with the final foreground observation. The earlier `PENDING` snapshot is history within the same invocation, not an additional launch.

## 3. Admission and preserved preimage

The root disposition admitted one attempt after reviewing current control data and retained originals. Its `READY_FOR_ONE_A01_INVOCATION` state precedes the actual failure. It is not the current functional result.

**Table 2 — received prerequisites and their scope**

| Area | Received facts | Applicability |
| --- | --- | --- |
| Saved application intents | 39 application rows: 37 actual public Stop commands each exited 0; the outer run received 39 commands / 78 streams CLOSED. Two active user-disabled records were preserved. | These are intent controls, not a claim that 37 processes were killed. The route-front and legacy weekly-refresh roles were retained separately. |
| Legacy stop watermarks | 27 old entries became 1; 26 removed keys were the targeted stops; the retained route-front record was equal in full | Accepted source rule: old `LegacyStopWatermarks` excluding keys now present in `Stops`. The earlier raw-equality failure remains recorded. |
| Current workspace registry | 9 workspace rows, zero with `weekly_refresh=true`; no backend run hold in the admitted control | Exact intent, registry and preference hashes are retained in the root disposition and public JSON. |
| Canonical path metadata | Seven saved workspace endpoints against 27 B role operands; 189 comparisons had no equality or ancestor relation; two sequential snapshots matched | Selected endpoints and 50 lexical path/ancestor entries only. This did not establish complete fleet admission, future alias absence or a release of B HELD scopes. |
| Historical backup and current comparison | Original full backup preserved; 199 selected current records compared, with 32 historical deltas and no changes between the two current passes | Thirty-one deltas were directory write-time changes. One was the actual current Codex target and its chain metadata. Task XML, security metadata and selected registry data were part of the comparison. |
| Current Codex supplement | 20 files / 54,138 bytes received for the changed content and exact link/provider metadata; current target 48,537 bytes | A separate scoped supplement. The historical backup and first failed comparison are retained. Full backup cohorts were neither recopied nor rehashed for this comparison. |
| Quiet observation | Original reservations were held for their own absence observation and then released | Their authority did not transfer to Product. Product still had to acquire its own lease and validate its complete aggregate prerequisites. |

The current comparison excludes access times from equivalence because reads may update them. It adds no twelve-hour expiry or full-host-equality gate. The Codex supplement is recovery data; it does not authorize overwriting later user changes or replaying opaque provider metadata. No automatic restore occurred.

The stopped-intent readback and watermark normalization are grounded in `normalizeAbsentOnlyStopWatermarks` and `mutateStopSubBlockWithPrearm`. This is a received normalization rule, not a decision to ignore changed bytes. The exact current control hashes and original prerequisite receipt hashes are in `qualification.json` under `admission`.

## 4. Actual failure and source bounds

The original stderr says:

```text
error: reserve absent prior aggregate before Product transfer: original aggregate GUI reservation unavailable
E_WINDOWS_PRODUCT_RECOVERY_PENDING: prior GUI settlement unconfirmed
```

The exact failing reservation step, inner prerequisite, lock contention and individual reservation-release outcome remain **UNKNOWN**.

**Table 3 — C9 source interpretation**

| Source location | Supported conclusion |
| --- | --- |
| `internal/cli/install_migration_wiring_windows.go:2033–2040` | The observed aggregate pre-transfer return supplies the outer message. New Product Prepare, promotion, stop and start entry points are later in this control flow. |
| `internal/cli/windows_product_aggregate_qualification_windows.go:42–114` | Both default reservation callbacks are supplied. The observed message is joined with the original cause and original close result. |
| `internal/cli/install_migration_wiring_windows.go:1129–1153, 1300–1321` | First absence proof, exact acquisition and second absence proof share a typed carrier. Its ordinary error string hides their discriminating fields and private cause. |
| `internal/gui/gui_owner_lifecycle.go:47–60` and `install_migration_wiring_windows.go:1158–1177` | A valid terminal tombstone with port zero is already supported. The source has no blanket rejection of such a record merely because its port is zero; this does not establish the actual earlier GUI record. |
| `internal/cli/upgrade_committed_recovery_windows.go:84–128, 209–228` | An existing closed-field diagnostic projection can expose the retained classified fields, but the actual return bypasses it. |

Product's proof covers more than the earlier quiet callback: it includes prior runtime, GUI/tray inventory, the bound namespace, restart state, original Hub endpoint, port occupancy and reload-token conditions. The generic stderr does not select one of those causes.

Source order also bounds the effects claim. Before this return, clean retirement of a valid old rolled-back transaction, owned untransferred staging, task rollback-store/lock acquisition and fixed prerequisite lock-leaf creation can occur. Registered closure follows. **This report does not infer that the whole installed host was unchanged**, that every individual reservation lease closed, or that the final installed entry/Product/identity bytes were rehashed afterward.

The separate source diagnosis retains an unapplied diagnostic candidate that reuses the existing `ordinaryWindowsProductRecoveryError` projection. The 624-byte patch has SHA-256 `9196ec495d668363fe1dfd5d2754b96384dedd12c329722a8aa096972b005a42`; the JSON records its preimage and proposed-file hashes. It preserves the outer context and adds the helper's historical `v0.5 upgrade: recover Windows product pair:` prefix. It was not functionally executed, did not resolve this cause and is not included as a production change in this DATA packet. Its report, source pins and preparation receipt are bound in the JSON evidence map.

## 5. Independent after observation

The ordinary getter ran once after the original foreground exit. It reused the retained before binding and baseline; it did not invoke Product, stop, recovery or a new before observation. Its original command exit remains **1** and `data_accepted=false`.

**Table 4 — after DATA**

| Observation | Result |
| --- | --- |
| Receipt | The same 1,473-byte receipt as before, SHA-256 `987a62fa146c865c5588e8e0a0f35d3dadbdfbba59d62db3e33ca3218853b832`; transaction `40f3a26d38c601b3ff3471e3ad1cbe5c` already existed. |
| Receipt artifact | Historical version `0.4.67`, commit `b01b4969940bf3a3d8cc36f39e35de0043857081`, build date `2026-11-24T19:32:51Z`; it differs from the expected C9 bundle. |
| Recovery leaves | `windows-product-recovery-v3.json`, `windows-product-pair-recovery-v1.json` and `windows-product-aggregate-rollback-pending-v1.json` were policy-qualified absent in both after snapshots, matching the baseline absences. |
| Event carriers | Active and rotated logs were present; the expected pending leaf was absent. No exact complete receipt event was found; no incomplete tail was observed. |
| Current peer | Supervisor interprocess communication (IPC) was unavailable. The first owner observation finalized its resources; no accepted native peer identity or final owner readback was received. |
| Getter file resources | All 11 file observations finalized; all **30 acquired owned resources** had confirmed close results and no cleanup errors. |

The receipt and recovery snapshots were stable, but the transaction was not fresh and no new installed generation was proved. Three observed recovery-leaf absences do not recover the private reservation cause from the earlier process.

The original getter process was reaped with active job count zero and native handles closed. Both output readers reached EOF and closed pipe/capture resources; its 2,005-byte input was fully written, and the original input writer and input handles closed. Getter stdout was 25,368 bytes; stderr was empty. The two-command outer receiver also closed its four streams. These observations establish the stated DATA receiving scope while preserving the failed functional result.

## 6. Current reservation data

### 6.1. Five fixed control leaves

A separate read-only observer received current file DATA at `2026-11-30T17:55:29Z`, after the failed Product invocation and the independent after getter. It used the original qualified reader twice per leaf and the existing production byte decoders. All five files were present, and each pair of observed byte hashes matched. This removes a missing-leaf explanation for these current observations; it does not reconstruct the earlier failing reservation phase.

**Table 5 — current fixed-leaf DATA**

| Logical leaf | Bytes in each read | Selected production decode |
| --- | ---: | --- |
| `gui.pidport` | 180 | GUI owner record version 2; terminal `tombstone`; port 0. |
| `gui-restart.json` | 574 | Restart marker version `3.1`; phase `committed`. |
| `hub-mcp.endpoint.json` | 224 | Hub endpoint accepted by its byte decoder; recorded port 10275. This file observation alone does not establish a listener. |
| `hub-mcp-control.token` | 65 | Present; the token body remains opaque. |
| `hub-mcp.lock` | 0 | Present empty file; presence does not establish lock ownership or write access. |

All **10 file observations** were policy-qualified and finalized; all **40 acquired owned resources** had confirmed close results, with no primary or cleanup errors. The outer run received five commands and ten streams CLOSED, all command exits 0, with original native handles, readers and capture sinks closed and no job termination. Its PASS is the outcome of this DATA observer, not installed Product acceptance.

The observer executable was 11,714,048 bytes, SHA-256 `5cd0293530bebf7e9a46eea7048fb40921a50e7c634f424b3ea35c5d57c34f9c`. Its original build and invocation bound the same 28 input hashes across four admitted steps, including the observer, decoder bridges, reused qualified getter bridge, C9 source leaves and unchanged transport. The public JSON records those logical input roles, the exact artifact measurement, configuration hash, file limits and complete leaf hashes. The original receipt is `4ba50972d6d66f13f6d88c8ff9ca61ef329a8fe4ddf8c6cacfd4b209bbc8e4e7`; its 24,197-byte DATA output is `f0be8c015b149a24f6eee90750d5576ca330c20e0ecc5d20a67b225a15261a8b`.

This observer acquired no namespace, GUI, restart or Hub reservation; it queried no process or socket and invoked no Product or recovery. It proves neither read/write-open capability nor lock ownership. Equal sequential snapshots do not exclude concurrent or intervening writers. `full_reservation_accepted=false` and `historical_failed_phase_reconstructed=false`; A01 remains FAILED.

### 6.2. Endpoint/token observations around one port-owner query

A later observer called the unchanged `api.LoopbackPortOwnerPIDContext` **once** for the decoded endpoint port 10275. The query returned during `2026-11-30T18:08:26.4760009Z–18:08:26.5147107Z` with PID 0, `bound=false` and no error. Its Windows parser found no `LISTENING` row for the exact IPv4-loopback address `127.0.0.1:10275` with a nonzero owning PID. This is the existing API's scope; it does not establish IPv6, wildcard-address or all-interface vacancy.

Qualified reads before and after that query found the endpoint and opaque reload-token leaf present and byte-equal: respectively 224 and 65 bytes, with the same hashes as Table 5. All **four file observations** finalized and all **16 acquired owned resources** closed without read or cleanup errors. The five-command outer run received ten streams CLOSED, all exits 0, original processes reaped, active job counts zero and native handles closed. No timeout, deadline failure or job termination occurred.

The source implication is conditional and specific. In C9 `internal/cli/windows_product_aggregate_qualification_windows.go:81–94`, a bound port takes the serving observation; an unbound result requires `CheckReloadTokenAbsent`. `internal/api/hub_mcp_route_qualification.go:282–286` delegates that check to the held Hub namespace; `hub_mcp_route_qualification_windows.go:317–329` rejects any successfully opened token leaf because it is present. **If Product receives these same facts within its own held Hub scope, that absence prerequisite rejects the present token.** This observer did not call `CheckReloadTokenAbsent`, acquire that scope or reconstruct the historical Product failure. It made no target-process control or socket dial, and no IPC, Product or recovery call.

The existing native lookup still uses `exec.CommandContext` and `cmd.Output` without configuring `WaitDelay` in `internal/api/serena_port_owner_windows.go:51–67`. Its shared 35,000-ms context budget is not a proof that every future output-pipe drain is bounded. The actual original outer Job/input-output receiving completed here; this DATA run did not fix or qualify general netstat completion behavior.

The port observer executable was 9,637,888 bytes, SHA-256 `0486d18d4ab6d463223b156f48307c76986115b9a376cab71a5bc02ea4628bed`. The same 34 inputs were bound at four admitted steps. Its original receipt is `363297da780b9246738e1071f1804e8a55d792a4934d69ba75d5be43fe729e2d`; its 10,290-byte DATA output is `692ef7ebc59d41dcdd0ebafd8cf87c04f3107711009a18d7503813f419608a2a`. The JSON retains the input, artifact and source-rule hashes. Equal file observations do not prove Hub-lock continuity or exclude intervening writers. The exact earlier GUI-reservation step, inner cause and individual release outcome remain UNKNOWN; A01 remains FAILED.

## 7. Remaining A–D work

**A.** A01 is now FAILED. Establish the exact reservation prerequisite and release disposition before a separately admitted next action. Complete applicable installed legacy cleanup, stop-by-port, dry-run, setup/watchdog, strict autostart and recovery, `WeeklyRefreshSet`, explicit removals and autorun OFF. Receive real calendar fields, Windows task actions, journals, XML branches and restoration in the full installed scenario.

**B.** Historical original completion and each HELD scope remain separate. In the later read-only control observation, r15 retained its original after the deadline without terminal receipt or physical completion; r16 does not release r14/r15. Recover exact historical receiver, preimage plus patch, template9315 identity and manifest. Resolve Source13, catalog materialization, Test-map/TestSource, Git controls, P2, images/private inputs, late return, readers and remaining negative cases. The closed Source16 standard/tagged full runs remain FAIL; their [published diagnosis in #627](https://github.com/applicate2628/mcp-local-hub/blob/f8a40d56c22f2b864e19583b926a000e557d2c46/docs/qualification/source16-r16-20261130/README.md) keeps its own source applicability. Complete full API/CLI and mandatory roots after applicable corrections without automatically repeating accepted scopes.

**B platforms.** Establish Windows-to-WSL route ownership and a suitable existing Linux scope, then finish Unix/ARM64 and installation, update, cancellation and recovery within an authorized area. A previously closed POSIX scope is not reopened without a new applicability reason.

**C.** Preserve the exact scope of current #631 and Reader evidence. Historical v6 originals, unresolved stop/exit-code contract differences, remaining applicable a217 remarks, real error combinations and cross-platform compatibility require their own closure. The separate A01 diagnostic candidate remains unapplied and functionally untested.

**D.** Preserve original failures, recovery data and the source-applicability map in the existing Draft PRs. External review of current commits follows mandatory functional acceptance. No merge or overall A–D readiness is claimed.

## 8. Evidence map

[qualification.json](qualification.json) contains the selected observations, exact prerequisite receipt hashes, four decisive source-file identities and all 25 newly measured record/helper pins. Its `current_reservation_file_data` section separately binds the later five-file observer, artifact, 28 inputs and original DATA output. Its `current_hub_port_data` section binds the single port query, 34 inputs, source predicate and separate original receiving. [artifact-manifest.json](artifact-manifest.json) binds this report and that JSON; it excludes its own digest.

**Table 6 — decisive original receipts**

| Role | SHA-256 |
| --- | --- |
| Foreground receipt | `147521fa2b167533c39e556ca77078f30f3205162dba36e26bb9b57a4505672b` |
| Composition receipt | `466033d8dcc180c1656e0aaf91295796b71dceba1acf5b768a69a6b14e2a1ffb` |
| Original zero-command after failure | `fb91f968e50008301f853d582970cc86b12fe5cb4283905c0c5e2d05032b0419` |
| Independent getter receipt | `0cecce95c5442ca11afee9f76ffa3717124a6d194e0e1426d62efd18134e4f5c` |
| Independent after outer receipt | `4fb531b99fb79a795aee38d79f6d10b5ee5eb10a004708baf52db1ba9ed55785` |
| Source diagnosis DATA preparation | `8a74380f82b91e321ccaab404bae38b07a8787f93c6139dc0dd76b949ef34694` |
| Current five-file DATA observer | `4ba50972d6d66f13f6d88c8ff9ca61ef329a8fe4ddf8c6cacfd4b209bbc8e4e7` |
| Current endpoint/port/token DATA observer | `363297da780b9246738e1071f1804e8a55d792a4934d69ba75d5be43fe729e2d` |
| Bounded original-record byte census | `30d4d5162f19c14551ed5e37b599a38b64eaefd2457cf15917bfc6a6b7c34e61` |

The byte census received 25 named small records/helpers totaling **196,704 bytes**, with two original commands and four streams CLOSED. It read no full backup cohort or private configuration payload and launched no Product or functional test. Native absolute paths, account identifiers, complete private configurations and original binary backup data are retained privately; they are not published here. Logical roles and hashes locate the preserved evidence without changing its contents.
