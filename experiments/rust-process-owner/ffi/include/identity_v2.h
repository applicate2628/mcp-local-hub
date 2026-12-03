#ifndef MCPHUB_IDENTITY_V2_H
#define MCPHUB_IDENTITY_V2_H
#include "identity_v1.h"

/* Additive lossless error report. mh_identity and its callbacks remain the
 * version-1 120-byte schema; only the request/report revision here is 2.
 * mh_admit_identity2 and mh_query_identity2 are independently optional exports.
 * All original owner, view, callback, lifetime and disjoint-output obligations
 * in owner_v1.h/identity_v1.h apply. Existing exports/layouts remain unchanged. */
enum { MH_ID_REPORT2_VERSION=2 };
typedef struct {
    uint32_t size, version, stage, query_error_kind;
    int32_t query_native_error, token_close_error;
    uint32_t token_close_failed;
} mh_identity_report2;

/* Error presence is independent of raw numeric codes:
 * - query_error_kind NATIVE carries query_native_error verbatim, including zero.
 *   Other kinds require query_native_error==0.
 * - token_close_failed is exactly 0 or 1. One means a token close failed, even
 *   when token_close_error==0. Zero requires token_close_error==0.
 * - A close failure is valid only at TOKEN. It never uses mh_out.cleanup_mask.
 * - NONE/COMPLETE have no query or close failure.
 * - PID..TOKEN requires a query failure, or TOKEN with a close-only failure.
 * Unknown stage/kind/presence values are invalid, not success or retry authority.
 * Query failure and close failure remain distinct even when both raw codes zero.
 *
 * Collection failure returns MH_STATE and no callback; admission is consumed
 * only by an actual admission attempt, never by a read-only query. Successful
 * observation requires successful token close. COMPLETE does not imply policy
 * approval or successful resume. No native operation is repeated to format a
 * report, and no synthetic nonzero error code replaces raw zero.
 *
 * Request version is MH_ID_REPORT2_VERSION; report is exactly 28 bytes, aligned,
 * writable and disjoint from Outcome/owner/callback data. Valid report storage
 * is initialized before processing. Wrong version/size or null callback rejects
 * before admission. The callback still receives version 1 and exactly 120 bytes.
 * A missing v2 export is unsupported before the native call; do not fall back to
 * the limited legacy report or replay through another admission export. */
typedef uint32_t (*mh_admit_identity2_fn)(mh_owner*, uint32_t,
    mh_identity_check_fn, uintptr_t, mh_identity_report2*, uint32_t,
    mh_out*, uint32_t);
typedef uint32_t (*mh_query_identity2_fn)(mh_owner*, uint32_t,
    mh_identity_receive_fn, uintptr_t, mh_identity_report2*, uint32_t,
    mh_out*, uint32_t);

#if UINTPTR_MAX == UINT64_MAX
_Static_assert(sizeof(mh_identity_report2)==28 &&
    offsetof(mh_identity_report2,query_native_error)==16 &&
    offsetof(mh_identity_report2,token_close_error)==20 &&
    offsetof(mh_identity_report2,token_close_failed)==24, "identity report2 layout");
#endif
#endif
