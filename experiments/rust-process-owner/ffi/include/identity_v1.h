#ifndef MCPHUB_IDENTITY_V1_H
#define MCPHUB_IDENTITY_V1_H
#include "owner_v1.h"

/* Legacy Windows x64 identity schema. Existing ABI1 exports/layouts and
 * mh_version1() remain unchanged. mh_admit_identity1 and mh_query_identity1 are
 * independently optional exports. An absent export is unsupported, never
 * permission to fall back to a different admission or query operation.
 * All pointer validity, exclusive owner, loaded-DLL and callback obligations
 * from owner_v1.h also apply; this is not a hostile-memory sandbox. */
enum { MH_ID_VERSION=1, MH_ID_SID_CAPACITY=68 };
enum { MH_ID_STAGE_NONE=0, MH_ID_STAGE_PID=1, MH_ID_STAGE_IMAGE=2,
       MH_ID_STAGE_CREATION=3, MH_ID_STAGE_JOB=4, MH_ID_STAGE_WAIT=5,
       MH_ID_STAGE_TOKEN=6, MH_ID_STAGE_COMPLETE=7 };
enum { MH_ID_ERROR_NONE=0, MH_ID_ERROR_NATIVE=1, MH_ID_ERROR_INVALID_DATA=2,
       MH_ID_ERROR_NO_MEMORY=3, MH_ID_ERROR_OTHER=4 };
enum { MH_ID_JOB_MEMBER=1, MH_ID_JOB_NOT_MEMBER=2 };
enum { MH_ID_WAIT_NOT_SIGNALED=1, MH_ID_WAIT_SIGNALED=2 };

typedef struct {
    uint32_t size, version, pid, job_membership;
    uint64_t creation_time_100ns;
    uint32_t wait_state, sid_len;
    mh_u16 image;
    uint8_t sid[MH_ID_SID_CAPACITY];
    uint32_t reserved;
} mh_identity;
typedef struct {
    uint32_t size, version, stage, query_error_kind;
    int32_t query_native_error, token_close_error;
} mh_identity_report;

/* Every observation uses the original NativeOwner's retained process and
 * at-create Job. No process is reconstructed by PID. The values are separate
 * observations, not an atomic snapshot, ownership or a product capability.
 * pid/creation_time are nonzero; creation_time uses 100 ns since 1601-01-01 UTC.
 * Job/wait values are the known enums above: zero is unknown and is invalid in
 * a complete observation. NotSignaled includes suspended, not a promise of
 * future execution. image has 1..32768 UTF16 units without NUL. Preserve raw
 * units, including unpaired surrogates. sid_len is 8..68, containing only the
 * validated binary TokenUser SID; unused SID bytes and reserved are zero.
 * Success includes successful close of the temporary token. No raw native
 * handles or formatting/free receipt is exported.
 *
 * The identity pointer, its inline bytes and image view are read-only and live
 * ONLY until this synchronous callback returns. Copy before retaining. The
 * token is an opaque call-scoped integer, never a dereferenced pointer here.
 * No unwind/longjmp/Goexit, native pointer retention, owner reentry or waiting
 * for another thread to enter the same owner is allowed. */
typedef void (*mh_identity_receive_fn)(const mh_identity*, uint32_t, uintptr_t);

/* Admission alone collects before ResumeThread, then requests a policy decision.
 * Return exactly 1=allow or 0=deny. Other decisions reject and consume admission. */
typedef uint32_t (*mh_identity_check_fn)(const mh_identity*, uint32_t, uintptr_t);

/* Query or token-close failure consumes admission and does not invoke policy.
 * Return is MH_STATE. This legacy report preserves nonzero close codes but
 * cannot distinguish close failure with code zero from absence. No SID is
 * exposed on cleanup failure, even if its query/copy succeeded.
 * NONE means observation collection did not start, not general retry authority.
 * COMPLETE means observations completed, not policy approval/resume success;
 * it remains COMPLETE after policy denial or later native resume/wait failure.
 * Legacy report limitations: NATIVE with raw zero was previously rejected by
 * strict readers; a zero close error has no independent presence field. The
 * producer keeps this original projection. Use identity_v2.h and optional
 * identity2 exports for lossless zero-valued failures; do not reinterpret this
 * 24-byte layout as the 28-byte report2 or automatically replay admission.
 * Original strict-reader invariants:
 * - NONE/COMPLETE: all three error fields zero.
 * - PID..TOKEN: a query error is present, or TOKEN has a close-only failure.
 * - NATIVE iff query_native_error is nonzero; other kinds require zero there.
 * - token_close_error is nonzero only at TOKEN; never uses mh_out.cleanup_mask.
 *
 * report/out are valid aligned exclusive DISJOINT writable buffers. A valid
 * report is initialized before owner/admission processing. Exact version/byte
 * sizes and non-null callback are required; rejected preflight never consumes
 * admission. After any actual admission attempt, do not automatically replay
 * through another export. Existing mh_out settlement meanings are unchanged. */
typedef uint32_t (*mh_admit_identity_fn)(mh_owner*, uint32_t,
    mh_identity_check_fn, uintptr_t, mh_identity_report*, uint32_t,
    mh_out*, uint32_t);

/* Read-only lifecycle query: never consumes admission, resumes, stops, settles
 * or publishes root exit. Repeated explicit queries are allowed before/after
 * admission (including denial), and after a Pending finish with no stop request.
 * A previous query failure is preserved by its returned report; a later success
 * does not prove that an earlier ambiguous token close was repaired.
 * Once stop was attempted or terminal finish closed the resources, return
 * MH_STATE/NONE without a receiver. All pointer/report invariants above apply.
 *
 * The receiver only copies: it has no allow/deny result. Producer success is
 * MH_OK/COMPLETE with exactly one receiver; foreign copy/validation failures
 * belong to the receiver and must not yield an observation to its caller.
 * Preflight yields MH_ARGUMENT or MH_ABI with NONE; a state refusal yields
 * MH_STATE/NONE. Query/close failure yields MH_STATE/PID..TOKEN and no receiver.
 * No failure consumes admission. mh_out.state stays UNKNOWN; diagnostic PID
 * and previously known root exit may be present, without a new root wait.
 * Collection allocates memory and opens/closes a temporary token; read-only
 * describes process/owner lifecycle, not absence of temporary resource use. */
typedef uint32_t (*mh_query_identity_fn)(mh_owner*, uint32_t,
    mh_identity_receive_fn, uintptr_t, mh_identity_report*, uint32_t,
    mh_out*, uint32_t);

#if UINTPTR_MAX == UINT64_MAX
_Static_assert(sizeof(mh_identity)==120, "identity layout");
_Static_assert(offsetof(mh_identity,creation_time_100ns)==16 &&
    offsetof(mh_identity,image)==32 && offsetof(mh_identity,sid)==48 &&
    offsetof(mh_identity,reserved)==116, "identity offsets");
_Static_assert(sizeof(mh_identity_report)==24 &&
    offsetof(mh_identity_report,query_native_error)==16 &&
    offsetof(mh_identity_report,token_close_error)==20, "identity report layout");
#endif
#endif
