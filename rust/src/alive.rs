//! The liveness check SPEC.md asks of a host: a pid counts only when its
//! process started no later than the run line, so a reused pid does not.

use chrono::{DateTime, FixedOffset, TimeZone, Utc};

/// Allows for a process start time and a run line's `t` being read from
/// clocks of different resolution.
const CLOCK_SLACK_MS: i64 = 1000;

/// Whether a process with `pid` runs and started no later than `since`. It
/// returns false when the start time cannot be read, so an unverifiable run
/// reads as lost rather than running. It reads start times on macOS, Linux and
/// Windows. [`crate::Here::this_host`] uses it.
pub fn alive(pid: i64, since: DateTime<FixedOffset>) -> bool {
    if pid <= 0 || pid > i64::from(i32::MAX) {
        return false;
    }
    match process_start(pid as i32) {
        Some(started) => started.timestamp_millis() <= since.timestamp_millis() + CLOCK_SLACK_MS,
        None => false,
    }
}

#[cfg(target_os = "macos")]
fn process_start(pid: i32) -> Option<DateTime<Utc>> {
    // SAFETY: proc_bsdinfo is plain data; zeroed is a valid value for it.
    let mut info: libc::proc_bsdinfo = unsafe { std::mem::zeroed() };
    let size = std::mem::size_of::<libc::proc_bsdinfo>() as libc::c_int;
    // SAFETY: info is a proc_bsdinfo of size bytes, as PROC_PIDTBSDINFO fills.
    let n = unsafe {
        libc::proc_pidinfo(
            pid,
            libc::PROC_PIDTBSDINFO,
            0,
            (&mut info as *mut libc::proc_bsdinfo).cast(),
            size,
        )
    };
    if n != size || info.pbi_pid != pid as u32 {
        return None;
    }
    Utc.timestamp_opt(
        info.pbi_start_tvsec as i64,
        (info.pbi_start_tvusec as u32) * 1000,
    )
    .single()
}

#[cfg(target_os = "linux")]
fn process_start(pid: i32) -> Option<DateTime<Utc>> {
    // /proc's process times are in USER_HZ, fixed at 100 on Linux.
    const USER_HZ: i64 = 100;
    let stat = std::fs::read_to_string(format!("/proc/{pid}/stat")).ok()?;
    // The command name, in parentheses, may hold spaces; fields follow the
    // last ')'. starttime is field 22, the 20th after it.
    let rest = &stat[stat.rfind(')')? + 1..];
    let ticks: i64 = rest.split_whitespace().nth(19)?.parse().ok()?;
    let boot: i64 = std::fs::read_to_string("/proc/stat")
        .ok()?
        .lines()
        .find_map(|l| l.strip_prefix("btime "))?
        .trim()
        .parse()
        .ok()?;
    Utc.timestamp_millis_opt(boot * 1000 + ticks * 1000 / USER_HZ)
        .single()
}

#[cfg(windows)]
fn process_start(pid: i32) -> Option<DateTime<Utc>> {
    use windows_sys::Win32::Foundation::{CloseHandle, FILETIME, HANDLE, STILL_ACTIVE};
    use windows_sys::Win32::System::Threading::{
        GetExitCodeProcess, GetProcessTimes, OpenProcess, PROCESS_QUERY_LIMITED_INFORMATION,
    };

    struct Handle(HANDLE);
    impl Drop for Handle {
        fn drop(&mut self) {
            // SAFETY: the handle came from OpenProcess and is closed once.
            unsafe { CloseHandle(self.0) };
        }
    }
    // SAFETY: OpenProcess takes plain values and returns null on failure.
    let h = unsafe { OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, 0, pid as u32) };
    if h.is_null() {
        return None;
    }
    let h = Handle(h);
    let mut code = 0u32;
    // SAFETY: h is an open process handle and code a valid out pointer.
    if unsafe { GetExitCodeProcess(h.0, &mut code) } == 0 || code != STILL_ACTIVE as u32 {
        return None;
    }
    let zero = FILETIME {
        dwLowDateTime: 0,
        dwHighDateTime: 0,
    };
    let (mut created, mut exited, mut kernel, mut user) = (zero, zero, zero, zero);
    // SAFETY: h is an open process handle and each FILETIME a valid out pointer.
    if unsafe { GetProcessTimes(h.0, &mut created, &mut exited, &mut kernel, &mut user) } == 0 {
        return None;
    }
    // FILETIME counts 100 ns intervals since 1601-01-01.
    let ticks =
        ((u64::from(created.dwHighDateTime) << 32) | u64::from(created.dwLowDateTime)) as i64;
    let since_epoch = ticks - 116_444_736_000_000_000;
    Utc.timestamp_opt(
        since_epoch.div_euclid(10_000_000),
        (since_epoch.rem_euclid(10_000_000) * 100) as u32,
    )
    .single()
}

#[cfg(not(any(target_os = "macos", target_os = "linux", windows)))]
fn process_start(_pid: i32) -> Option<DateTime<Utc>> {
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn checks_the_start_time() {
        if !cfg!(any(target_os = "macos", target_os = "linux", windows)) {
            return; // no start-time reader here: every run reads as lost
        }
        let me = i64::from(std::process::id());
        let now = Utc::now().fixed_offset();
        assert!(alive(me, now), "this process reads as not alive");
        assert!(
            !alive(me, now - chrono::Duration::hours(24)),
            "a process started after the run line is another process"
        );
        assert!(!alive(0, now) && !alive(-1, now));
    }

    #[test]
    fn an_ended_process_is_not_alive() {
        if !cfg!(any(target_os = "macos", target_os = "linux", windows)) {
            return;
        }
        let mut child = std::process::Command::new(std::env::current_exe().unwrap())
            .arg("--list")
            .stdout(std::process::Stdio::null())
            .spawn()
            .unwrap();
        let pid = i64::from(child.id());
        child.wait().unwrap();
        assert!(
            !alive(pid, Utc::now().fixed_offset()),
            "pid {pid} ended but reads alive"
        );
    }
}
