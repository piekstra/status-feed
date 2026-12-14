//! Opening a feed file the way SPEC.md's Security section asks a host to.

use std::fs::File;
use std::io;
use std::path::Path;

/// Why a path was not opened.
pub(crate) enum OpenError {
    /// A path SPEC.md has hosts ignore: a symbolic link, something other than
    /// a regular file, or (on Unix-like systems) another user's file.
    Refused(&'static str),
    Io(io::Error),
}

/// Opens a feed file without following a symbolic link, refuses anything
/// but a regular file its own user owns, and opens non-blocking so a FIFO put
/// in its place cannot hang the reader.
#[cfg(unix)]
pub(crate) fn open_no_follow(path: &Path) -> Result<File, OpenError> {
    use std::fs::OpenOptions;
    use std::os::unix::fs::{MetadataExt, OpenOptionsExt};

    let file = match OpenOptions::new()
        .read(true)
        .custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK)
        .open(path)
    {
        Ok(f) => f,
        Err(e) if e.raw_os_error() == Some(libc::ELOOP) => {
            return Err(OpenError::Refused("a symbolic link"))
        }
        Err(e) => return Err(OpenError::Io(e)),
    };
    let meta = file.metadata().map_err(OpenError::Io)?;
    if !meta.is_file() {
        return Err(OpenError::Refused("not a regular file"));
    }
    // SAFETY: getuid has no preconditions and cannot fail.
    if meta.uid() != unsafe { libc::getuid() } {
        return Err(OpenError::Refused("another user's file"));
    }
    Ok(file)
}

/// Opens a feed file without following a symbolic link or other name
/// surrogate (a junction), and refuses anything but a regular file. Every
/// check is on the opened handle, so nothing can be swapped in between.
/// Owners are not checked here.
#[cfg(windows)]
pub(crate) fn open_no_follow(path: &Path) -> Result<File, OpenError> {
    use std::fs::OpenOptions;
    use std::os::windows::fs::OpenOptionsExt;
    use windows_sys::Win32::Storage::FileSystem::{
        FILE_FLAG_BACKUP_SEMANTICS, FILE_FLAG_OPEN_REPARSE_POINT,
    };

    // FILE_FLAG_BACKUP_SEMANTICS lets a directory open too, so it is refused
    // below rather than failing as an access error.
    let file = OpenOptions::new()
        .read(true)
        .custom_flags(FILE_FLAG_OPEN_REPARSE_POINT | FILE_FLAG_BACKUP_SEMANTICS)
        .open(path)
        .map_err(OpenError::Io)?;
    let meta = file.metadata().map_err(OpenError::Io)?;
    if meta.file_type().is_symlink() {
        return Err(OpenError::Refused("a symbolic link"));
    }
    if !meta.is_file() {
        return Err(OpenError::Refused("not a regular file"));
    }
    Ok(file)
}

/// Opens a feed file, refusing a symbolic link and anything but a regular
/// file, and refusing the opened file when its size or modification time
/// differ from the path's, as a swap in between would. Owners are not
/// checked here.
#[cfg(not(any(unix, windows)))]
pub(crate) fn open_no_follow(path: &Path) -> Result<File, OpenError> {
    let before = std::fs::symlink_metadata(path).map_err(OpenError::Io)?;
    if !before.file_type().is_file() {
        return Err(OpenError::Refused("not a regular file"));
    }
    let file = File::open(path).map_err(OpenError::Io)?;
    let after = file.metadata().map_err(OpenError::Io)?;
    if !after.is_file()
        || after.len() < before.len()
        || after.modified().ok() < before.modified().ok()
    {
        return Err(OpenError::Refused("the file changed while it was opened"));
    }
    Ok(file)
}
