//! Where a pid means something: this machine's boot session and, on Linux,
//! this process's pid namespace, as the same one-way fingerprints the Go
//! package writes, so readers and writers in either language agree.

use std::sync::OnceLock;

use chrono::{DateTime, FixedOffset, Utc};
use sha2::{Digest, Sha256};

use crate::RunInfo;

/// The host reading feeds, as [`crate::Feed::condition`] needs it: the boot
/// session and pid namespace its pids are relative to (as fingerprints, the
/// form a run line carries), how it checks a pid, and the time.
#[derive(Clone, Copy, Default)]
pub struct Here<'a> {
    pub boot: &'a str,
    pub pidns: &'a str,
    /// Whether a process with pid runs and started no later than since;
    /// `None` means [`crate::alive`], the crate's own check.
    pub alive: Option<&'a dyn Fn(i64, DateTime<FixedOffset>) -> bool>,
    /// The time every liveness rule is judged at; `None` means the current
    /// time at each call.
    pub now: Option<DateTime<Utc>>,
}

impl Here<'static> {
    /// The machine and process this runs in, at `now`.
    pub fn this_host(now: DateTime<Utc>) -> Here<'static> {
        let (boot, pidns) = host_identity();
        Here {
            boot,
            pidns,
            alive: None,
            now: Some(now),
        }
    }

    /// A host judged at `now` that names no boot session or pid namespace
    /// and checks pids with [`crate::alive`].
    pub fn at(now: DateTime<Utc>) -> Here<'static> {
        Here {
            now: Some(now),
            ..Here::default()
        }
    }
}

impl Here<'_> {
    /// The time this host judges at.
    pub(crate) fn time(&self) -> DateTime<Utc> {
        self.now.unwrap_or_else(Utc::now)
    }

    /// Whether a pid in `r` can be checked from here: a run that names a boot
    /// session or pid namespace other than this host's, or one this host
    /// cannot read, was written where its pid means another process.
    pub(crate) fn same_host(&self, r: &RunInfo) -> bool {
        r.boot.as_deref().is_none_or(|b| b == self.boot)
            && r.pidns.as_deref().is_none_or(|p| p == self.pidns)
    }
}

/// This host's (boot, pidns) fingerprints; empty when they cannot be read.
pub(crate) fn host_identity() -> &'static (String, String) {
    static ID: OnceLock<(String, String)> = OnceLock::new();
    ID.get_or_init(read_host_identity)
}

/// A short, one-way form of a machine identity: enough to tell two apart,
/// without putting the raw boot id in a file a host may keep.
#[cfg_attr(not(any(target_os = "macos", target_os = "linux")), allow(dead_code))]
pub(crate) fn fingerprint(kind: &str, raw: &str) -> String {
    if raw.is_empty() {
        return String::new();
    }
    let sum = Sha256::digest(format!("status-feed/{kind}/{raw}").as_bytes());
    sum[..8].iter().map(|b| format!("{b:02x}")).collect()
}

#[cfg(target_os = "macos")]
fn read_host_identity() -> (String, String) {
    (
        fingerprint("boot", sysctl_string("kern.bootsessionuuid").trim()),
        String::new(),
    )
}

#[cfg(target_os = "macos")]
fn sysctl_string(name: &str) -> String {
    let Ok(cname) = std::ffi::CString::new(name) else {
        return String::new();
    };
    let mut len: libc::size_t = 0;
    // SAFETY: a null buffer asks sysctlbyname for the value's length only.
    if unsafe {
        libc::sysctlbyname(
            cname.as_ptr(),
            std::ptr::null_mut(),
            &mut len,
            std::ptr::null_mut(),
            0,
        )
    } != 0
        || len == 0
    {
        return String::new();
    }
    let mut buf = vec![0u8; len];
    // SAFETY: buf holds len bytes, the length sysctlbyname reported.
    if unsafe {
        libc::sysctlbyname(
            cname.as_ptr(),
            buf.as_mut_ptr().cast(),
            &mut len,
            std::ptr::null_mut(),
            0,
        )
    } != 0
    {
        return String::new();
    }
    buf.truncate(len);
    while buf.last() == Some(&0) {
        buf.pop();
    }
    String::from_utf8(buf).unwrap_or_default()
}

#[cfg(target_os = "linux")]
fn read_host_identity() -> (String, String) {
    let boot = std::fs::read_to_string("/proc/sys/kernel/random/boot_id")
        .map(|b| fingerprint("boot", b.trim()))
        .unwrap_or_default();
    let pidns = std::fs::read_link("/proc/self/ns/pid")
        .map(|ns| fingerprint("pidns", &ns.to_string_lossy()))
        .unwrap_or_default();
    (boot, pidns)
}

#[cfg(not(any(target_os = "macos", target_os = "linux")))]
fn read_host_identity() -> (String, String) {
    (String::new(), String::new())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn fingerprints_match_the_go_package() {
        // sha256("status-feed/boot/abc")[:8] in hex, as Go's fingerprint gives.
        assert_eq!(fingerprint("boot", "abc"), {
            let sum = Sha256::digest(b"status-feed/boot/abc");
            sum[..8]
                .iter()
                .map(|b| format!("{b:02x}"))
                .collect::<String>()
        });
        assert_eq!(fingerprint("boot", "abc").len(), 16);
        assert_eq!(fingerprint("boot", ""), "");
    }

    #[test]
    fn this_host_names_itself() {
        let h = Here::this_host(Utc::now());
        // A container or sandbox may hide its boot session or pid namespace;
        // what this host can read is a fingerprint.
        if !cfg!(any(target_os = "macos", target_os = "linux")) || h.boot.is_empty() {
            return;
        }
        assert_eq!(h.boot.len(), 16, "boot {:?}", h.boot);
        if cfg!(target_os = "linux") && !h.pidns.is_empty() {
            assert_eq!(h.pidns.len(), 16, "pidns {:?}", h.pidns);
        }
    }
}
