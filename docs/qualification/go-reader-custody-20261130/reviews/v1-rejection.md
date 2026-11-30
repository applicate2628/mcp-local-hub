# Actual candidate-v1 rejection and v2 resolution

This is a retrospective compact record of the independent actual-diff review, separate from the earlier design PASS. Candidate v1 was rejected before native execution. Its original patch and frozen inputs were preserved; v2 did not replace them. No native FAIL is invented for unexecuted v1.

## Exact rejected input

| Input | Bytes | SHA-256 |
|---|---:|---|
| [v1 patch](../inputs/candidate-v1-rejected.patch) | 32,444 | `7c4a7cf7dfc953be2725b8405e08eee5a34ea49b3221ce221fc886741059f24b` |
| v1 frozen manifest | 4,430 | `e1bcc7eb02e32e032273bd5f78f08b6649c28851aee5cd861ab8a7cece93a7e0` |

## Findings and conditions

| Finding | Location and triggering condition | Consequence in v1 | V2 correction and evidence |
|---|---|---|---|
| P1 production regression | `managed_backend_install.go`: default compensation replaced the direct backup Reader with `managedRegistrationBackupIO.Read(..., "")`. The unchanged strict adapter requires a digest. | Actual compensation fails with FingerprintInvalid before its Read/Create route. A fake adapter in the proposed test concealed this mismatch. | Restore direct `ReadClientConfigBackupBeneathRootNoFollow` with original signature and empty-digest policy. Keep the original Create method and strict adapter. Two narrow function parameters expose the same effect branch. Real default-route regression now exercises missing/Create, pending/refusal and settled/read. |
| P2 incomplete close oracle | Windows custody test `requireAndRecover`: checking only observed counts of one without an expected total. | A missing successful close of another unprotected owner could pass the proposed oracle. | Assert expected total and distinct owner counts, one mediated attempt per owner, and successful outcomes for all unprotected owners. Ordinary cases require 2, combined concurrency 4, clean missing 1. |
| Concurrent join precision | Main concurrent test could consume a result before explicit worker join, then combine/recover fixture state. | Completion wording and recovery ordering were stronger than the established synchronization. | Bounded wait for `joined` before combining fixture observations and separate recovery. |
| Unavailable test API symbols | Author confirmed pinned `golang.org/x/sys v0.47.0` has `SetHandleInformation` but lacks `windows.GetHandleInformation` and the named protection constant used by v1. | Candidate test source cannot compile against the pinned dependency. | One test-local kernel32 probe plus flag bit `0x2`; false BOOL is an error even with native error code zero. No production API wrapper. Subsequent native v2 runs compiled and executed it. |

The first two findings came from independent actual-code review. The API-symbol defect was confirmed by the author while resolving the same rejected candidate; the final reviewer checked its correction. The concurrent issue is retained with its precise condition rather than recast as an observed native race.

## Scope of v2 acceptance

The Reader, common mixed-error implementation and private custody helper are unchanged from v1; v2 corrects the compensation seam and acceptance tests. Review re-pinned three preimages and five postimages before reading, matched the final manifest, and reconstructed all five postimages from the frozen patch. The [v2 review](v2-diff-review.md) gave SCOPED ACTUAL-DIFF PASS, retaining native/format/compile gates as NOT_RUN at that time.

Those gates were later performed by the original root owner. The [current report](../README.md) binds the successful native runs to the exact v2 bytes. That subsequent evidence does not retroactively make candidate v1 correct, and it does not convert internal review into external PR review.
