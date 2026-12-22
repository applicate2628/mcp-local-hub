# A01 original foreground controller

**Implemented scope:** an executable caller which retains one original
`subprocess.Popen` object and its two original binary file captures through a
work deadline or interruption. Transaction, current supervisor peer, saved
fleet and recovery acceptance are separate, unevaluated inputs. No installed
Product invocation has been made by this implementation task.

Contents: [1. Files](#1-files), [2. Ownership and outcomes](#2-ownership-and-outcomes),
[3. Caller interface](#3-caller-interface), [4. Verification](#4-verification),
[5. Remaining integration](#5-remaining-integration), [6. Sources](#6-sources),
[7. Terms](#7-terms-and-abbreviations).

## 1. Files

**Table 1. Executable coverage.**

| File | Responsibility |
|---|---|
| `a01_foreground.py` | One original foreground operation; actual self Job observation; finite work/receiving windows; original file receiving and separate close outcomes |
| `test_a01_foreground.py` | Portable deterministic control-path tests, with explicitly substituted Job/process observations |
| `smoke_foreground.py` | Windows fixture driver, limited to three fixed harmless child-interpreter cases; no Product selector |

The caller uses only the Python standard library. It does not modify the
qualified ordinary command guard, production launcher, Product lifecycle, or
Windows Job flags. It does not inject a replacement `core.subprocess` facade
or manufacture a `GuardedRun` command row.

The existing guarded named command uses `subprocess.run`, whose timeout kills
and waits for its direct child. That interface cannot return the original
live `Popen` to an A01 receiver. This module owns the single missing caller
boundary directly; production still owns Product and successor settlement.

## 2. Ownership and outcomes

Before launch the controller creates a fresh exclusive output directory,
observes its own process using `IsProcessInJob`, and requires a successful
observation with `in_job=false`. A positive or failed observation prevents
launch. It gives no later authority over another process. No native process
sweep, PID reopening, outer Job, breakaway flag, terminate or retry path exists.

The two captures are opened exclusively as unbuffered, seekable binary files.
The child receives those exact handles. After the original `Popen.wait`
returns an integer, the caller receives the initially observed file extent
through each same original handle, then checks size, identity and modification
time. It never follows a moving end-of-file. A changed, short or unreadable
extent fails capture receiving. It independently attempts both original file
closes and the documented `Popen` context exit, retaining any still-owned
object for a subsequent receiving call.

**Table 2. Meaning of results.**

| Observation | Meaning |
|---|---|
| `PENDING_FOREGROUND` | The original foreground wait is not received; its `Popen` and capture objects remain retained |
| `PENDING_FINALIZATION` | Original terminal information may be present, but an original object or file still needs finalization |
| `FOREGROUND_CLOSED` | The foreground was received and this caller no longer retains its process context or open capture owners |
| `FOREGROUND_OK` | Exit zero was received within the work window; both original captures were received and closed; context exit succeeded; no recorded error or interruption occurred |
| `FOREGROUND_FAILED` | No successful foreground conclusion; earlier nonzero, deadline, interruption, persistence, receiving and close failures remain visible |

`FOREGROUND_CLOSED` does not assert that a successful Product transaction was
accepted or that no descendant writer exists. The capture claim is an original
file extent observed after foreground receipt. `popen_context_exited` describes
the public Python context operation; no unobserved native process-handle close
or pipe EOF/worker-join result is asserted.

Each deadline limits the corresponding wait. Process creation and synchronous
OS file operations do not acquire a hard real-time guarantee from a Python
timeout. Capture reading is bounded by the observed input extent, without an
arbitrary total-size ceiling. After a work deadline, late physical closure is
recorded without changing that attempt to `FOREGROUND_OK`.

The private `controller-receipt.json` preserves the original exit code, separate
errors and capture hashes. A failed receipt write cannot prevent receiving or
closing the original resources. Returned observations report whether the last
receipt write succeeded. A failed persistence attempt remains in the error
history even if a later write succeeds. An existing output directory is never
reused or overwritten.

## 3. Caller interface

The invoking code provides a fresh run-directory path, exact argv, explicit
working directory, ordinary environment and an admitted finite work budget:

```python
operation = A01Foreground(
    run_dir, exact_argv, cwd=working_directory,
    env=ordinary_environment, work_seconds=work_budget,
)
operation.start()
first = operation.wait_work()
# Keep this exact instance and its Python process alive while pending.
later = operation.receive_for(receiving_budget)
```

`receive_for` receives the same invocation. It neither starts a new process nor
resets its work deadline. `retains_original` refers to this caller's retained
objects, not a liveness inference from a PID. `is_settled` is also true for a
fully settled prelaunch failure; the result must still be examined.

The caller must preserve the instance and its Python process while
`retains_original` is true. An interruption between calls can be retained with
`note_interruption(exc)`. There is no restart-from-PID operation. A system
crash leaves historical completion unknown; this module cannot recreate lost
original handles or a terminal result.

The environment rejects `MCPHUB_` overrides for this ordinary A01 route. The
module does not choose installation paths, rewrite policy, or authorize
operations on the saved server fleet. The operation's invocation ID identifies
caller evidence only; it is not a Product transaction ID.

## 4. Verification

The portable suite passed **13 tests**. It covers successful binary receiving,
nonzero exit, deadline plus repeated late receiving, interrupted original wait,
Job rejection/API failure, receipt persistence failure, capture-read failure,
an already-closed unreceived capture, capture-close failure, a continuing writer,
process-context failure, existing-directory/duplicate-start refusal, and finite
interval/ordinary-environment validation. These substituted process/Job tests
are control-path evidence, not native Windows or installed Product acceptance.

The native fixture driver requires isolated Python flags and the exact reviewed
controller SHA-256. Its three cases are:

| Case | Fixed child behavior | Required caller result |
|---|---|---|
| `normal` | Write known binary stdout/stderr; exit 0 | `FOREGROUND_OK` |
| `nonzero` | Write the same bytes; exit 17 | `FOREGROUND_FAILED`, with exit 17 preserved |
| `late` | Write prefix, wait 0.25 seconds, write suffix/stderr; exit 0; work window 0.05 seconds | Initial `PENDING_FOREGROUND` with original objects retained; final `FOREGROUND_FAILED` with the same invocation/PID and deadline retained |

The driver saves `initial-observation.json` before later receiving, so the late
case proves retention at the deadline. It uses five-second receiving windows
and the existing retained-owner route's one-second idle cadence after an
immediate pending result. This prevents an immediate repeated wait/close error
from becoming a busy loop. Root subsequently executed all three fixed cases on
Windows with this exact controller and driver: all three oracles passed.
[Native evidence](../caller-native-evidence.json) preserves the separate final
outcomes, initial late observation, original receipt hashes and binary capture
hashes. This qualifies the caller fixtures only; Product was not invoked.

## 5. Remaining integration

The root's receiver still needs to combine the original caller result with the
exact new receipt/event, current native supervisor peer, recovery leaves,
source/build identity, current canonical paths, accepted backup and saved-fleet
disposition. These are the separate axes of the frozen A01 receiving contract.

The dedicated `upgrade --complete-committed-recovery` path does not accept the
headless A01 precondition. Ordinary `upgrade` can continue to fresh staging when
no journal is received inside its production fence. Therefore this controller
does not automatically issue either command, an inverse restore, or a second
`setup --clean` following a failure or unknown outcome.

## 6. Sources

1. Frozen `receiving-contract.json`, SHA-256
   `f67499f5ca5aae38671fc2610230d6b2e1434732f4903b604425acec39ba3628`:
   caller/transaction/peer/recovery axes and prohibition of an invented named
   guard receipt or automatic retry.
2. Frozen `README.md`, SHA-256
   `7a8f74fa33ed1570f0b655c083fa44df67a75c2296bbb1701f3d9f71d9fde27c`,
   sections 2–6: original foreground custody, current source-order inference,
   peer receiving and conditional recovery boundaries.
3. [Python 3.15 subprocess documentation](https://docs.python.org/3.15/library/subprocess.html):
   `Popen.wait`, context management and the difference from `run` timeout behavior.
4. [Microsoft IsProcessInJob](https://learn.microsoft.com/en-us/windows/win32/api/jobapi/nf-jobapi-isprocessinjob):
   observing current Job membership with the caller's process pseudo-handle.

## 7. Terms and Abbreviations

- **A01:** the selected first ordinary installed setup operation.
- **Job:** the Windows process-group resource object; this caller requires an
  observed launch route outside an ancestor Job.
- **Popen:** Python's retained process object, used here for the same original
  foreground wait and documented context exit.
- **PID:** a numeric process identifier; retained evidence, never a replacement
  for original custody.
- **SHA-256:** the digest used to bind exact source and received capture bytes.
- **EOF:** end-of-file; no pipe EOF or reader-worker completion is inferred here.
- **Root:** the integrating task owner, responsible for native execution and
  complete installed acceptance.
