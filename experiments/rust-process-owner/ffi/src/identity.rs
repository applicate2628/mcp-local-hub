//! Versioned identity queries and one-shot admission over the same retained owner.
use super::{call, failure, Outcome, Owner, ABI, ARGUMENT, OK, STATE, U16};
use mcphub_process_owner_spike::{ProcessView, RootWait, TokenUserError};
use std::{io, mem::size_of, os::windows::ffi::OsStrExt};

const VERSION: u32 = 1;
const REPORT2_VERSION: u32 = 2;
const SID_CAPACITY: usize = 68;
const STAGE_NONE: u32 = 0;
const STAGE_PID: u32 = 1;
const STAGE_IMAGE: u32 = 2;
const STAGE_CREATION: u32 = 3;
const STAGE_JOB: u32 = 4;
const STAGE_WAIT: u32 = 5;
const STAGE_TOKEN: u32 = 6;
const STAGE_COMPLETE: u32 = 7;
const ERROR_NONE: u32 = 0;
const ERROR_NATIVE: u32 = 1;
const ERROR_INVALID_DATA: u32 = 2;
const ERROR_NO_MEMORY: u32 = 3;
const ERROR_OTHER: u32 = 4;
const JOB_MEMBER: u32 = 1;
const JOB_NOT_MEMBER: u32 = 2;
const WAIT_NOT_SIGNALED: u32 = 1;
const WAIT_SIGNALED: u32 = 2;

#[repr(C)]
pub struct Identity {
    size: u32,
    version: u32,
    pid: u32,
    job_membership: u32,
    creation_time_100ns: u64,
    wait_state: u32,
    sid_len: u32,
    image: U16,
    sid: [u8; SID_CAPACITY],
    reserved: u32,
}

#[repr(C)]
#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub struct IdentityReport {
    size: u32,
    version: u32,
    stage: u32,
    query_error_kind: u32,
    query_native_error: i32,
    token_close_error: i32,
}

#[repr(C)]
#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub struct IdentityReport2 {
    base: IdentityReport,
    token_close_failed: u32,
}

impl IdentityReport2 {
    fn empty() -> Self {
        Self {
            base: IdentityReport {
                size: size_of::<Self>() as u32,
                version: REPORT2_VERSION,
                ..IdentityReport::default()
            },
            token_close_failed: 0,
        }
    }

    fn legacy(self) -> IdentityReport {
        // ABI1 has no independent token-close presence bit. Preserve its exact
        // layout and legacy projection; callers needing lossless errors use v2.
        IdentityReport {
            size: size_of::<IdentityReport>() as u32,
            version: VERSION,
            ..self.base
        }
    }
}

pub type IdentityCheck = unsafe extern "C" fn(*const Identity, u32, usize) -> u32;
pub type IdentityReceiver = unsafe extern "C" fn(*const Identity, u32, usize);

// Keep the image allocation alive alongside the raw view throughout the callback.
struct OwnedObservation {
    value: Identity,
    _image: Vec<u16>,
}

unsafe fn report_output<'a>(
    raw: *mut IdentityReport,
    bytes: u32,
) -> Result<&'a mut IdentityReport, u32> {
    if raw.is_null() || !raw.is_aligned() || bytes as usize != size_of::<IdentityReport>() {
        return Err(ARGUMENT);
    }
    // SAFETY: caller supplies exclusive initialized/writable report storage,
    // disjoint from owner, Outcome and all callback inputs; size/alignment checked.
    unsafe {
        raw.write(IdentityReport {
            size: size_of::<IdentityReport>() as u32,
            version: VERSION,
            stage: STAGE_NONE,
            query_error_kind: ERROR_NONE,
            ..IdentityReport::default()
        })
    };
    // SAFETY: the complete report was initialized above and remains exclusive.
    Ok(unsafe { &mut *raw })
}

unsafe fn report2_output<'a>(
    raw: *mut IdentityReport2,
    bytes: u32,
) -> Result<&'a mut IdentityReport2, u32> {
    if raw.is_null() || !raw.is_aligned() || bytes as usize != size_of::<IdentityReport2>() {
        return Err(ARGUMENT);
    }
    // SAFETY: valid exclusive report storage, disjoint from owner/Outcome and
    // callback inputs; complete size and alignment were checked before access.
    unsafe { raw.write(IdentityReport2::empty()) };
    // SAFETY: every field was initialized above and the caller retains storage.
    Ok(unsafe { &mut *raw })
}

fn record_query_error(report: &mut IdentityReport2, stage: u32, error: &io::Error) {
    report.base.stage = stage;
    report.base.query_native_error = error.raw_os_error().unwrap_or_default();
    report.base.query_error_kind = if error.raw_os_error().is_some() {
        ERROR_NATIVE
    } else {
        match error.kind() {
            io::ErrorKind::InvalidData => ERROR_INVALID_DATA,
            io::ErrorKind::OutOfMemory => ERROR_NO_MEMORY,
            _ => ERROR_OTHER,
        }
    };
}

fn query<T>(
    report: &mut IdentityReport2,
    stage: u32,
    action: impl FnOnce() -> io::Result<T>,
) -> Result<T, ()> {
    report.base.stage = stage;
    action().map_err(|error| record_query_error(report, stage, &error))
}

fn record_token_error(report: &mut IdentityReport2, error: TokenUserError) {
    report.base.stage = STAGE_TOKEN;
    match error {
        TokenUserError::Observation(error) => record_query_error(report, STAGE_TOKEN, &error),
        TokenUserError::Cleanup {
            observation,
            failure,
        } => {
            if let Some(error) = observation {
                record_query_error(report, STAGE_TOKEN, &error);
            }
            // The native TokenUserError::Cleanup contract names this operation
            // CloseToken. It is separate from the owner's three cleanup slots.
            report.token_close_failed = 1;
            report.base.token_close_error = failure.code;
        }
    }
}

fn observe(view: ProcessView<'_>, report: &mut IdentityReport2) -> Result<OwnedObservation, ()> {
    let pid = query(report, STAGE_PID, || view.process_id())?;
    let image = query(report, STAGE_IMAGE, || {
        let path = view.image_path()?;
        let count = path.as_os_str().encode_wide().count();
        if count == 0 || count > 32768 {
            return Err(io::ErrorKind::InvalidData.into());
        }
        let mut image = Vec::new();
        image
            .try_reserve_exact(count)
            .map_err(|_| io::Error::from(io::ErrorKind::OutOfMemory))?;
        image.extend(path.as_os_str().encode_wide());
        if image.contains(&0) {
            return Err(io::ErrorKind::InvalidData.into());
        }
        Ok(image)
    })?;
    let creation_time_100ns = query(report, STAGE_CREATION, || view.creation_time_100ns())?;
    let job_membership = if query(report, STAGE_JOB, || view.is_in_original_job())? {
        JOB_MEMBER
    } else {
        JOB_NOT_MEMBER
    };
    let wait_state = match query(report, STAGE_WAIT, || view.wait_state())? {
        RootWait::NotSignaled => WAIT_NOT_SIGNALED,
        RootWait::Signaled => WAIT_SIGNALED,
    };
    report.base.stage = STAGE_TOKEN;
    let sid = view
        .token_user_sid()
        .map_err(|error| record_token_error(report, error))?;
    if !(8..=SID_CAPACITY).contains(&sid.len()) {
        record_query_error(
            report,
            STAGE_TOKEN,
            &io::Error::from(io::ErrorKind::InvalidData),
        );
        return Err(());
    }
    let mut value = Identity {
        size: size_of::<Identity>() as u32,
        version: VERSION,
        pid,
        job_membership,
        creation_time_100ns,
        wait_state,
        sid_len: sid.len() as u32,
        image: U16 {
            data: image.as_ptr(),
            len: image.len(),
        },
        sid: [0; SID_CAPACITY],
        reserved: 0,
    };
    value.sid[..sid.len()].copy_from_slice(&sid);
    report.base.stage = STAGE_COMPLETE;
    Ok(OwnedObservation {
        value,
        _image: image,
    })
}

// Both wire revisions use these same admission/query actions. The legacy
// wrappers only project the completed report; no native operation is replayed.
unsafe fn admit_identity(
    owner: &mut Owner,
    out: &mut Outcome,
    check: IdentityCheck,
    token: usize,
    report: &mut IdentityReport2,
) -> u32 {
    let mut invalid_decision = false;
    let result = owner.inner.admit_and_resume(|view| {
        let observation = observe(view, report).map_err(|()| io::ErrorKind::Other)?;
        // SAFETY: the complete immutable version-1 identity and owned image
        // live through this synchronous caller-provided callback.
        match unsafe { check(&observation.value, size_of::<Identity>() as u32, token) } {
            1 => Ok(()),
            0 => Err(io::ErrorKind::PermissionDenied.into()),
            _ => {
                invalid_decision = true;
                Err(io::ErrorKind::InvalidInput.into())
            }
        }
    });
    if report.base.stage != STAGE_NONE && report.base.stage != STAGE_COMPLETE {
        return STATE;
    }
    if invalid_decision {
        return ARGUMENT;
    }
    match result {
        Ok(()) => OK,
        Err(error) => failure(out, error),
    }
}

unsafe fn query_identity(
    owner: &mut Owner,
    out: &mut Outcome,
    receive: IdentityReceiver,
    token: usize,
    report: &mut IdentityReport2,
) -> u32 {
    let view = match owner.inner.process_view() {
        Ok(view) => view,
        Err(error) => return failure(out, error),
    };
    let observation = match observe(view, report) {
        Ok(observation) => observation,
        Err(()) => return STATE,
    };
    // SAFETY: the complete immutable version-1 identity and its owned image
    // remain live through this synchronous copying receiver.
    unsafe { receive(&observation.value, size_of::<Identity>() as u32, token) };
    OK
}

/// Legacy identity admission with the original 24-byte report projection.
/// # Safety
/// Follow include/identity_v1.h: live exclusive owner, valid disjoint outputs,
/// and a synchronous callback that contains unwinding and retains no views.
#[no_mangle]
pub unsafe extern "C" fn mh_admit_identity1(
    raw: *mut Owner,
    version: u32,
    check: Option<IdentityCheck>,
    token: usize,
    report: *mut IdentityReport,
    report_bytes: u32,
    out: *mut Outcome,
    out_bytes: u32,
) -> u32 {
    // SAFETY: the caller supplies the legacy exclusive disjoint report storage.
    let report = unsafe { report_output(report, report_bytes) };
    // SAFETY: existing owner/Outcome validation; every preflight precedes admission.
    unsafe {
        call(raw, out, out_bytes, |owner, out| {
            let report = match report {
                Ok(report) => report,
                Err(status) => return status,
            };
            if version != VERSION {
                return ABI;
            }
            let Some(check) = check else {
                return ARGUMENT;
            };
            let mut full = IdentityReport2::empty();
            let status = admit_identity(owner, out, check, token, &mut full);
            *report = full.legacy();
            status
        })
    }
}

/// Legacy read-only identity query with the original report projection.
/// # Safety
/// Follow include/identity_v1.h: the same live owner/output/view obligations as
/// admission, with a synchronous copying receiver that makes no policy decision.
#[no_mangle]
pub unsafe extern "C" fn mh_query_identity1(
    raw: *mut Owner,
    version: u32,
    receive: Option<IdentityReceiver>,
    token: usize,
    report: *mut IdentityReport,
    report_bytes: u32,
    out: *mut Outcome,
    out_bytes: u32,
) -> u32 {
    // SAFETY: caller owns a valid disjoint legacy report buffer.
    let report = unsafe { report_output(report, report_bytes) };
    // SAFETY: same owner/Outcome validation; the common query never consumes admission.
    unsafe {
        call(raw, out, out_bytes, |owner, out| {
            let report = match report {
                Ok(report) => report,
                Err(status) => return status,
            };
            if version != VERSION {
                return ABI;
            }
            let Some(receive) = receive else {
                return ARGUMENT;
            };
            let mut full = IdentityReport2::empty();
            let status = query_identity(owner, out, receive, token, &mut full);
            *report = full.legacy();
            status
        })
    }
}

/// Identity admission with explicit token-close failure presence, including code zero.
/// # Safety
/// Follow include/identity_v2.h. Report2 is exactly 28 bytes and disjoint from
/// Outcome; callback identity storage remains the immutable version-1 layout.
#[no_mangle]
pub unsafe extern "C" fn mh_admit_identity2(
    raw: *mut Owner,
    version: u32,
    check: Option<IdentityCheck>,
    token: usize,
    report: *mut IdentityReport2,
    report_bytes: u32,
    out: *mut Outcome,
    out_bytes: u32,
) -> u32 {
    // SAFETY: caller supplies valid exclusive disjoint Report2 storage.
    let report = unsafe { report2_output(report, report_bytes) };
    // SAFETY: retain the original owner and snapshot boundary; no admission on preflight failure.
    unsafe {
        call(raw, out, out_bytes, |owner, out| {
            let report = match report {
                Ok(report) => report,
                Err(status) => return status,
            };
            if version != REPORT2_VERSION {
                return ABI;
            }
            let Some(check) = check else {
                return ARGUMENT;
            };
            admit_identity(owner, out, check, token, report)
        })
    }
}

/// Read-only identity query with an independent token-close failure presence bit.
/// # Safety
/// Follow include/identity_v2.h: live exclusive owner, exact disjoint output
/// storage and a synchronous copying receiver for the version-1 identity.
#[no_mangle]
pub unsafe extern "C" fn mh_query_identity2(
    raw: *mut Owner,
    version: u32,
    receive: Option<IdentityReceiver>,
    token: usize,
    report: *mut IdentityReport2,
    report_bytes: u32,
    out: *mut Outcome,
    out_bytes: u32,
) -> u32 {
    // SAFETY: caller owns valid exclusive disjoint Report2 storage.
    let report = unsafe { report2_output(report, report_bytes) };
    // SAFETY: common read-only query action; no alternate lifecycle or fallback.
    unsafe {
        call(raw, out, out_bytes, |owner, out| {
            let report = match report {
                Ok(report) => report,
                Err(status) => return status,
            };
            if version != REPORT2_VERSION {
                return ABI;
            }
            let Some(receive) = receive else {
                return ARGUMENT;
            };
            query_identity(owner, out, receive, token, report)
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::DENIED;
    use mcphub_process_owner_spike::{NativeFailure, NativeOwner, Settlement};
    use std::{
        mem::{align_of, offset_of},
        time::Duration,
    };

    #[test]
    fn identity_layout_is_separate_from_abi1_outcome() {
        assert_eq!(size_of::<Identity>(), 120);
        assert_eq!(align_of::<Identity>(), 8);
        assert_eq!(offset_of!(Identity, creation_time_100ns), 16);
        assert_eq!(offset_of!(Identity, image), 32);
        assert_eq!(offset_of!(Identity, sid), 48);
        assert_eq!(offset_of!(Identity, reserved), 116);
        assert_eq!(size_of::<IdentityReport>(), 24);
        assert_eq!(offset_of!(IdentityReport, query_native_error), 16);
        assert_eq!(offset_of!(IdentityReport, token_close_error), 20);
        assert_eq!(size_of::<IdentityReport2>(), 28);
        assert_eq!(align_of::<IdentityReport2>(), 4);
        assert_eq!(offset_of!(IdentityReport2, base), 0);
        assert_eq!(offset_of!(IdentityReport2, token_close_failed), 24);
        assert_eq!(size_of::<Outcome>(), 48);
    }

    #[test]
    fn report_storage_is_initialized_and_bad_metadata_is_not_dereferenced() {
        let mut report = IdentityReport {
            stage: 99,
            query_error_kind: 99,
            query_native_error: 87,
            token_close_error: 6,
            ..IdentityReport::default()
        };
        // SAFETY: exclusive complete report buffer for the exact supplied size.
        let initialized =
            unsafe { report_output(&mut report, size_of::<IdentityReport>() as u32).unwrap() };
        assert_eq!(
            *initialized,
            IdentityReport {
                size: 24,
                version: 1,
                ..IdentityReport::default()
            }
        );
        let mut storage = [0x5555_5555u32; 7];
        let before = storage;
        // SAFETY: deliberately malformed metadata must be rejected before any
        // pointer access. The backing array remains live for these calls.
        unsafe {
            assert_eq!(
                report_output(std::ptr::null_mut(), 24).unwrap_err(),
                ARGUMENT
            );
            assert_eq!(
                report_output(storage.as_mut_ptr().cast(), 23).unwrap_err(),
                ARGUMENT
            );
            assert_eq!(
                report_output(storage.as_mut_ptr().cast(), 25).unwrap_err(),
                ARGUMENT
            );
            assert_eq!(
                report_output(storage.as_mut_ptr().cast::<u8>().add(1).cast(), 24).unwrap_err(),
                ARGUMENT
            );
        }
        assert_eq!(storage, before);
    }

    #[test]
    fn query_error_classification_preserves_stage_native_code_and_non_native_kind() {
        for (stage, error, kind, native) in [
            (STAGE_PID, io::Error::from_raw_os_error(5), ERROR_NATIVE, 5),
            (STAGE_PID, io::Error::from_raw_os_error(0), ERROR_NATIVE, 0),
            (
                STAGE_CREATION,
                io::ErrorKind::InvalidData.into(),
                ERROR_INVALID_DATA,
                0,
            ),
            (
                STAGE_IMAGE,
                io::ErrorKind::OutOfMemory.into(),
                ERROR_NO_MEMORY,
                0,
            ),
            (STAGE_WAIT, io::ErrorKind::Other.into(), ERROR_OTHER, 0),
        ] {
            let mut report = IdentityReport2::default();
            let result: Result<(), ()> = query(&mut report, stage, || Err(error));
            assert!(result.is_err());
            assert_eq!(report.base.stage, stage);
            assert_eq!(report.base.query_error_kind, kind);
            assert_eq!(report.base.query_native_error, native);
            assert_eq!(report.base.token_close_error, 0);
            assert_eq!(report.token_close_failed, 0);
        }
    }

    #[test]
    fn token_query_and_close_failures_remain_independent() {
        let cases = [
            (Some(5), None, ERROR_NATIVE, 5, 0, 0),
            (None, Some(6), ERROR_NONE, 0, 6, 1),
            (Some(5), Some(6), ERROR_NATIVE, 5, 6, 1),
            (Some(0), None, ERROR_NATIVE, 0, 0, 0),
            (None, Some(0), ERROR_NONE, 0, 0, 1),
            (Some(5), Some(0), ERROR_NATIVE, 5, 0, 1),
            (Some(0), Some(0), ERROR_NATIVE, 0, 0, 1),
        ];
        for (query_code, close_code, kind, native, close, present) in cases {
            let observation = query_code.map(io::Error::from_raw_os_error);
            let error = match close_code {
                Some(code) => TokenUserError::Cleanup {
                    observation,
                    failure: NativeFailure {
                        operation: "CloseToken",
                        code,
                    },
                },
                None => TokenUserError::Observation(observation.unwrap()),
            };
            let mut report = IdentityReport2::empty();
            record_token_error(&mut report, error);
            assert_eq!(report.base.stage, STAGE_TOKEN);
            assert_eq!(report.base.query_error_kind, kind);
            assert_eq!(report.base.query_native_error, native);
            assert_eq!(report.base.token_close_error, close);
            assert_eq!(report.token_close_failed, present);
        }
        for code in [6, 0] {
            let mut report = IdentityReport2::empty();
            record_token_error(
                &mut report,
                TokenUserError::Cleanup {
                    observation: Some(io::ErrorKind::InvalidData.into()),
                    failure: NativeFailure {
                        operation: "CloseToken",
                        code,
                    },
                },
            );
            assert_eq!(report.base.query_error_kind, ERROR_INVALID_DATA);
            assert_eq!(report.base.query_native_error, 0);
            assert_eq!(report.token_close_failed, 1);
            assert_eq!(report.base.token_close_error, code);
        }
    }

    #[test]
    fn native_preflight_preserves_admission_then_deny_is_single_use() {
        unsafe extern "C" fn deny(_identity: *const Identity, _bytes: u32, token: usize) -> u32 {
            // SAFETY: this test supplies its exclusive live call counter for
            // the synchronous callback; the producer never dereferences it.
            unsafe { *(token as *mut usize) += 1 };
            0
        }

        let executable = std::env::current_exe().unwrap();
        let inner = NativeOwner::create_suspended(&executable, &["--list".into()]).unwrap();
        // The Box remains owned by this test. The export only borrows its
        // pointer; mh_release1 is not used on this caller-owned allocation.
        let mut owner = Box::new(Owner {
            inner,
            terminal: false,
        });
        let raw = &mut *owner as *mut Owner;
        let mut calls = 0usize;
        let token = &mut calls as *mut usize as usize;
        let check: Option<IdentityCheck> = Some(deny);
        let report_bytes = size_of::<IdentityReport>() as u32;
        let out_bytes = size_of::<Outcome>() as u32;
        let mut report = IdentityReport::default();
        let mut out = Outcome::default();
        for (version, callback, report_size, out_size, expected) in [
            (2, check, report_bytes, out_bytes, ABI),
            (1, check, report_bytes - 1, out_bytes, ARGUMENT),
            (1, None, report_bytes, out_bytes, ARGUMENT),
            (1, check, report_bytes, out_bytes - 1, ARGUMENT),
        ] {
            // SAFETY: live caller-owned Owner and disjoint full output storage.
            // Deliberately bad metadata must reject before native admission.
            let status = unsafe {
                mh_admit_identity1(
                    raw,
                    version,
                    callback,
                    token,
                    &mut report,
                    report_size,
                    &mut out,
                    out_size,
                )
            };
            assert_eq!(status, expected);
            assert_eq!(calls, 0, "preflight invoked the identity callback");
        }

        // SAFETY: the same complete owner/outputs/token remain live and exclusive.
        let status = unsafe {
            mh_admit_identity1(
                raw,
                VERSION,
                check,
                token,
                &mut report,
                report_bytes,
                &mut out,
                out_bytes,
            )
        };
        assert_eq!(status, DENIED);
        assert_eq!(calls, 1, "preflight consumed the original admission");
        assert_eq!(report.stage, STAGE_COMPLETE);
        assert_eq!(report.query_error_kind, ERROR_NONE);
        assert_eq!(report.query_native_error, 0);
        assert_eq!(report.token_close_error, 0);

        // SAFETY: same retained owner; the consumed admission must reject.
        let status = unsafe {
            mh_admit_identity1(
                raw,
                VERSION,
                check,
                token,
                &mut report,
                report_bytes,
                &mut out,
                out_bytes,
            )
        };
        assert_eq!(status, STATE);
        assert_eq!(calls, 1, "identity policy was replayed");
        assert_eq!(report.stage, STAGE_NONE);
        owner.inner.terminate(81).unwrap();
        assert_eq!(
            owner.inner.finish(Duration::from_secs(3)).unwrap(),
            Settlement::Complete { root_exit: 81 }
        );
        drop(owner);
    }
    #[test]
    fn read_only_query_preflight_repetition_and_state_do_not_consume_admission() {
        unsafe extern "C" fn receive(identity: *const Identity, bytes: u32, token: usize) {
            assert_eq!(bytes as usize, size_of::<Identity>());
            // SAFETY: producer supplies the live complete immutable identity;
            // this test supplies a live exclusive synchronous call counter.
            unsafe {
                assert_ne!((*identity).pid, 0);
                assert_eq!((*identity).wait_state, WAIT_NOT_SIGNALED);
                *(token as *mut usize) += 1;
            }
        }
        let executable = std::env::current_exe().unwrap();
        let inner = NativeOwner::create_suspended(&executable, &["--list".into()]).unwrap();
        let mut owner = Box::new(Owner {
            inner,
            terminal: false,
        });
        let raw = &mut *owner as *mut Owner;
        let mut calls = 0usize;
        let token = &mut calls as *mut usize as usize;
        let receive: Option<IdentityReceiver> = Some(receive);
        let report_bytes = size_of::<IdentityReport>() as u32;
        let out_bytes = size_of::<Outcome>() as u32;
        let mut report = IdentityReport::default();
        let mut out = Outcome::default();
        for (version, receiver, report_size, out_size, expected) in [
            (2, receive, report_bytes, out_bytes, ABI),
            (1, None, report_bytes, out_bytes, ARGUMENT),
            (1, receive, report_bytes - 1, out_bytes, ARGUMENT),
            (1, receive, report_bytes, out_bytes - 1, ARGUMENT),
        ] {
            // SAFETY: live caller-owned owner and disjoint complete outputs;
            // malformed metadata must reject before the receiver is invoked.
            let status = unsafe {
                mh_query_identity1(
                    raw,
                    version,
                    receiver,
                    token,
                    &mut report,
                    report_size,
                    &mut out,
                    out_size,
                )
            };
            assert_eq!(status, expected);
            assert_eq!(calls, 0);
        }
        for expected in 1..=2 {
            // SAFETY: the same owner, counter and output buffers stay exclusive.
            let status = unsafe {
                mh_query_identity1(
                    raw,
                    VERSION,
                    receive,
                    token,
                    &mut report,
                    report_bytes,
                    &mut out,
                    out_bytes,
                )
            };
            assert_eq!(status, OK);
            assert_eq!(report.stage, STAGE_COMPLETE);
            assert_eq!(calls, expected);
            assert_eq!(out.pid, owner.inner.root_pid());
            assert_eq!(out.state, 0);
            assert_eq!(out.flags, 0);
            assert_eq!(owner.inner.root_exit(), None);
        }
        // A policy refusal proves the original admission is still available.
        // It does not resume the child and must not prohibit subsequent query.
        let error = owner
            .inner
            .admit_and_resume(|_| Err(io::ErrorKind::PermissionDenied.into()))
            .unwrap_err();
        assert_eq!(error.kind(), io::ErrorKind::PermissionDenied);
        // SAFETY: same live owner; query is independent of consumed admission.
        assert_eq!(
            unsafe {
                mh_query_identity1(
                    raw,
                    VERSION,
                    receive,
                    token,
                    &mut report,
                    report_bytes,
                    &mut out,
                    out_bytes,
                )
            },
            OK
        );
        assert_eq!(calls, 3);
        assert!(owner.inner.admit_and_resume(|_| Ok(())).is_err());
        owner.inner.terminate(87).unwrap();
        // SAFETY: the retained owner is live; stop forbids new observations.
        assert_eq!(
            unsafe {
                mh_query_identity1(
                    raw,
                    VERSION,
                    receive,
                    token,
                    &mut report,
                    report_bytes,
                    &mut out,
                    out_bytes,
                )
            },
            STATE
        );
        assert_eq!(report.stage, STAGE_NONE);
        assert_eq!(calls, 3);
        assert_eq!(
            owner.inner.finish(Duration::from_secs(3)).unwrap(),
            Settlement::Complete { root_exit: 87 }
        );
        // SAFETY: terminal Owner allocation remains live, although handles closed.
        assert_eq!(
            unsafe {
                mh_query_identity1(
                    raw,
                    VERSION,
                    receive,
                    token,
                    &mut report,
                    report_bytes,
                    &mut out,
                    out_bytes,
                )
            },
            STATE
        );
        assert_eq!(report.stage, STAGE_NONE);
        assert_eq!(calls, 3);
        assert_eq!(out.state, 0);
        assert_eq!(out.root_exit, 87);
    }

    #[test]
    fn report2_storage_requires_its_own_exact_layout() {
        let mut report = IdentityReport2 {
            base: IdentityReport {
                stage: 99,
                query_error_kind: 99,
                query_native_error: 87,
                token_close_error: 6,
                ..IdentityReport::default()
            },
            token_close_failed: 99,
        };
        // SAFETY: complete exclusive Report2 storage; initialization clears all fields.
        let initialized =
            unsafe { report2_output(&mut report, size_of::<IdentityReport2>() as u32).unwrap() };
        assert_eq!(*initialized, IdentityReport2::empty());
        assert_eq!(initialized.base.size, 28);
        assert_eq!(initialized.base.version, 2);
        let mut storage = [0x5555_5555u32; 8];
        let before = storage;
        // SAFETY: malformed metadata must reject before dereferencing; backing storage lives.
        unsafe {
            assert_eq!(
                report2_output(std::ptr::null_mut(), 28).unwrap_err(),
                ARGUMENT
            );
            for bytes in [24, 27, 29] {
                assert_eq!(
                    report2_output(storage.as_mut_ptr().cast(), bytes).unwrap_err(),
                    ARGUMENT
                );
            }
            assert_eq!(
                report2_output(storage.as_mut_ptr().cast::<u8>().add(1).cast(), 28).unwrap_err(),
                ARGUMENT
            );
        }
        assert_eq!(storage, before);
    }

    #[test]
    fn legacy_projection_is_explicitly_unable_to_preserve_zero_close_presence() {
        let mut query_only = IdentityReport2::empty();
        record_token_error(
            &mut query_only,
            TokenUserError::Observation(io::Error::from_raw_os_error(5)),
        );
        let mut query_and_close = IdentityReport2::empty();
        record_token_error(
            &mut query_and_close,
            TokenUserError::Cleanup {
                observation: Some(io::Error::from_raw_os_error(5)),
                failure: NativeFailure {
                    operation: "CloseToken",
                    code: 0,
                },
            },
        );
        assert_ne!(query_only, query_and_close);
        assert_eq!(query_only.token_close_failed, 0);
        assert_eq!(query_and_close.token_close_failed, 1);
        assert_eq!(query_only.legacy(), query_and_close.legacy());
        assert_eq!(query_and_close.legacy().size, 24);
        assert_eq!(query_and_close.legacy().version, 1);
        assert_eq!(query_and_close.base.size, 28);
        assert_eq!(query_and_close.base.version, 2);
    }

    #[test]
    fn report2_preflight_and_query_share_the_original_single_use_admission() {
        unsafe extern "C" fn receive(identity: *const Identity, bytes: u32, token: usize) {
            assert_eq!(bytes as usize, size_of::<Identity>());
            // SAFETY: live immutable callback view and exclusive synchronous test counter.
            unsafe {
                assert_eq!((*identity).size, 120);
                assert_eq!((*identity).version, VERSION);
                assert_ne!((*identity).pid, 0);
                assert_eq!((*identity).wait_state, WAIT_NOT_SIGNALED);
                *(token as *mut usize) += 1;
            }
        }
        unsafe extern "C" fn deny(identity: *const Identity, bytes: u32, token: usize) -> u32 {
            // SAFETY: forward the same live callback view and synchronous test counter.
            unsafe { receive(identity, bytes, token) };
            0
        }
        let executable = std::env::current_exe().unwrap();
        let inner = NativeOwner::create_suspended(&executable, &["--list".into()]).unwrap();
        let mut owner = Box::new(Owner {
            inner,
            terminal: false,
        });
        let raw = &mut *owner as *mut Owner;
        let mut calls = 0usize;
        let token = &mut calls as *mut usize as usize;
        let check: Option<IdentityCheck> = Some(deny);
        let receiver: Option<IdentityReceiver> = Some(receive);
        let report_bytes = size_of::<IdentityReport2>() as u32;
        let out_bytes = size_of::<Outcome>() as u32;
        let mut report = IdentityReport2::default();
        let mut out = Outcome::default();
        for (version, callback, report_size, out_size, expected) in [
            (1, check, report_bytes, out_bytes, ABI),
            (2, check, report_bytes - 1, out_bytes, ARGUMENT),
            (2, None, report_bytes, out_bytes, ARGUMENT),
            (2, check, report_bytes, out_bytes - 1, ARGUMENT),
        ] {
            // SAFETY: complete disjoint storage; bad metadata rejects before admission.
            assert_eq!(
                unsafe {
                    mh_admit_identity2(
                        raw,
                        version,
                        callback,
                        token,
                        &mut report,
                        report_size,
                        &mut out,
                        out_size,
                    )
                },
                expected
            );
            assert_eq!(calls, 0);
        }
        for (version, callback, report_size, out_size, expected) in [
            (1, receiver, report_bytes, out_bytes, ABI),
            (2, receiver, report_bytes - 1, out_bytes, ARGUMENT),
            (2, None, report_bytes, out_bytes, ARGUMENT),
            (2, receiver, report_bytes, out_bytes - 1, ARGUMENT),
        ] {
            // SAFETY: same buffers; query preflight must not call the receiver or consume admission.
            assert_eq!(
                unsafe {
                    mh_query_identity2(
                        raw,
                        version,
                        callback,
                        token,
                        &mut report,
                        report_size,
                        &mut out,
                        out_size,
                    )
                },
                expected
            );
            assert_eq!(calls, 0);
        }
        for expected in 1..=2 {
            // SAFETY: all storage remains live and exclusive for this synchronous query.
            assert_eq!(
                unsafe {
                    mh_query_identity2(
                        raw,
                        REPORT2_VERSION,
                        receiver,
                        token,
                        &mut report,
                        report_bytes,
                        &mut out,
                        out_bytes,
                    )
                },
                OK
            );
            assert_eq!(report.base.stage, STAGE_COMPLETE);
            assert_eq!(report.token_close_failed, 0);
            assert_eq!(calls, expected);
            assert_eq!(out.pid, owner.inner.root_pid());
            assert_eq!(out.state, 0);
            assert_eq!(out.flags, 0);
        }
        // SAFETY: the initial admission remains available after all preflights and queries.
        assert_eq!(
            unsafe {
                mh_admit_identity2(
                    raw,
                    REPORT2_VERSION,
                    check,
                    token,
                    &mut report,
                    report_bytes,
                    &mut out,
                    out_bytes,
                )
            },
            DENIED
        );
        assert_eq!(calls, 3);
        assert_eq!(report.base.stage, STAGE_COMPLETE);
        assert_eq!(report.token_close_failed, 0);
        // SAFETY: querying is independent of the now-consumed admission.
        assert_eq!(
            unsafe {
                mh_query_identity2(
                    raw,
                    REPORT2_VERSION,
                    receiver,
                    token,
                    &mut report,
                    report_bytes,
                    &mut out,
                    out_bytes,
                )
            },
            OK
        );
        assert_eq!(calls, 4);
        // SAFETY: replay must fail on the same live owner before invoking policy.
        assert_eq!(
            unsafe {
                mh_admit_identity2(
                    raw,
                    REPORT2_VERSION,
                    check,
                    token,
                    &mut report,
                    report_bytes,
                    &mut out,
                    out_bytes,
                )
            },
            STATE
        );
        assert_eq!(calls, 4);
        assert_eq!(report.base.stage, STAGE_NONE);
        owner.inner.terminate(87).unwrap();
        // SAFETY: stop prohibits new queries while this retained allocation remains live.
        assert_eq!(
            unsafe {
                mh_query_identity2(
                    raw,
                    REPORT2_VERSION,
                    receiver,
                    token,
                    &mut report,
                    report_bytes,
                    &mut out,
                    out_bytes,
                )
            },
            STATE
        );
        assert_eq!(report.base.stage, STAGE_NONE);
        assert_eq!(calls, 4);
        assert_eq!(
            owner.inner.finish(Duration::from_secs(3)).unwrap(),
            Settlement::Complete { root_exit: 87 }
        );
    }
}
