//! Directory traversal that never follows a link and never trusts a pathname after checking it.
//!
//! Both the input-boundary walk and the output-root hashing read bytes that end up in signed provenance, so
//! an independent same-user writer must not be able to swap a checked directory or file for a link between
//! the check and the read. A `Dir` is an open directory; its children are examined and opened relative to it.
//!
//! Unix: the root is opened with `O_NOFOLLOW | O_DIRECTORY`. Children are listed through a duplicated
//! descriptor (`fdopendir`), typed with `fstatat(AT_SYMLINK_NOFOLLOW)`, and opened with `openat` and
//! `O_NOFOLLOW`; the opened descriptor is `fstat`ed and must have the type and (device, inode) the listing
//! recorded. Every read therefore comes from a descriptor whose identity was verified, reached only through
//! the parent descriptor, never through a pathname. Residual: a regular file replaced by a hard link to a
//! file outside the root before it is listed is indistinguishable from an in-root file; ancestors of the
//! root itself are pinned only by the caller comparing the root's (device, inode) with `Dir::identity`.
//!
//! Windows: directories are opened without `FILE_SHARE_DELETE`, so while a `Dir` is held it and its
//! ancestors held by the walk cannot be renamed, replaced or deleted. Every handle is opened with
//! `FILE_FLAG_OPEN_REPARSE_POINT | FILE_FLAG_BACKUP_SEMANTICS` and must not carry
//! `FILE_ATTRIBUTE_REPARSE_POINT`; a child reopened by path through a held parent must match the volume
//! serial and file index recorded by the listing. A directory is listed by pathname and, after listing, the
//! path is opened again and must still match the held handle. Residual: ancestors above the root are not
//! held by `Dir::open_root`, and the listing itself is by pathname, so a child created or replaced during the
//! listing is caught only by the per-child identity and reparse checks, not prevented; hard links are not
//! detected.
//!
//! Pinned roots: `pin_chain` walks the declared absolute path (creating missing directories through held parents)
//! and records the identity of every component, from the file system root down to the root itself, refusing a link
//! anywhere on it; `open_pinned` re-opens that chain component by component with
//! no-follow opens, comparing each identity with the pin (Unix: `openat(O_NOFOLLOW)` from `/`; Windows: a
//! no-follow handle per prefix, held without `FILE_SHARE_DELETE` until the walk ends). A swapped ancestor or
//! root is an error, never a read of the replacement.

use std::fs;
use std::io;
use std::path::{Path, PathBuf};

/// What a pinned root is.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum RootKind {
    Dir,
    File,
}

/// One component of a pinned path: the path up to and including it, and its (device or volume, inode or file index).
pub type ChainLink = (String, (u64, u64));

/// What a pinned chain opened to.
pub(crate) enum Target {
    Dir(Dir),
    File(fs::File),
}

/// A re-opened pinned root and the ancestor handles that must stay open while it is read.
pub(crate) struct Pinned {
    pub(crate) target: Target,
    pub(crate) held: Vec<fs::File>,
}

/// What an entry is, as the no-follow type check saw it.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Kind {
    File,
    Dir,
    /// A symbolic link; never followed.
    Symlink,
    /// A Windows reparse point that is not a symbolic link (junction, mount point); never followed.
    #[cfg_attr(unix, allow(dead_code))]
    Reparse,
    /// A socket, FIFO, device, or other non-regular entry.
    #[cfg_attr(windows, allow(dead_code))]
    Other,
}

/// One child as listed: its name, type, permission bits and the identity later opens must match.
#[derive(Debug, Clone)]
pub(crate) struct Entry {
    pub name: String,
    pub kind: Kind,
    pub mode: u32,
    ident: (u64, u64),
}

/// Why an open failed.
#[derive(Debug)]
pub(crate) enum OpenError {
    /// The entry is a link or is no longer the entry that was listed: a swap by another writer.
    Replaced(PathBuf),
    Io(String),
}

impl std::fmt::Display for OpenError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::Replaced(path) => write!(f, "{} is a link or was replaced by another entry while it was read", path.display()),
            Self::Io(message) => f.write_str(message),
        }
    }
}

fn io_error(path: &Path, error: &io::Error) -> OpenError {
    OpenError::Io(format!("{} cannot be read: {error}", path.display()))
}

#[cfg(unix)]
pub(crate) use unix::{open_pinned, pin_chain, Dir};
#[cfg(windows)]
pub(crate) use windows::{open_pinned, pin_chain, Dir};

// `st_mode` and the `S_IF*` constants are u32 on Linux and u16 on macOS, so the `as u32` casts are needed on some targets only.
#[cfg(unix)]
#[allow(clippy::unnecessary_cast)]
mod unix {
    use super::{io_error, ChainLink, Entry, Kind, OpenError, Pinned, RootKind, Target};
    use std::ffi::{CStr, CString};
    use std::fs::{self, File};
    use std::io;
    use std::mem::MaybeUninit;
    use std::os::fd::{AsRawFd, FromRawFd, IntoRawFd, RawFd};
    use std::os::unix::ffi::OsStrExt;
    use std::os::unix::fs::OpenOptionsExt;
    use std::path::{Component, Path, PathBuf};

    /// An open directory, reached without following a link.
    pub(crate) struct Dir {
        file: File,
        path: PathBuf,
        ident: (u64, u64),
    }

    struct DirStream(*mut libc::DIR);

    impl Drop for DirStream {
        fn drop(&mut self) {
            // SAFETY: the pointer came from a successful fdopendir and is closed exactly once here; closedir also closes the descriptor it owns.
            unsafe { libc::closedir(self.0) };
        }
    }

    fn fstat(fd: RawFd) -> io::Result<libc::stat> {
        let mut st = MaybeUninit::<libc::stat>::zeroed();
        // SAFETY: `st` is a valid, writable stat buffer and `fd` is an open descriptor owned by the caller for the duration of the call.
        if unsafe { libc::fstat(fd, st.as_mut_ptr()) } != 0 {
            return Err(io::Error::last_os_error());
        }
        // SAFETY: fstat succeeded, so the buffer is initialised (and it was zeroed before).
        Ok(unsafe { st.assume_init() })
    }

    // `st_dev`/`st_ino` are u64 on some targets and narrower on others (macOS `st_dev` is i32).
    #[allow(clippy::unnecessary_cast)]
    fn ident_of(st: &libc::stat) -> (u64, u64) {
        // The same casts std's MetadataExt::{dev, ino} apply, so identities compare with those std reports.
        (st.st_dev as u64, st.st_ino as u64)
    }

    fn type_bits(st: &libc::stat) -> u32 {
        (st.st_mode as u32) & (libc::S_IFMT as u32)
    }

    fn kind_of(st: &libc::stat) -> Kind {
        let bits = type_bits(st);
        if bits == libc::S_IFREG as u32 {
            Kind::File
        } else if bits == libc::S_IFDIR as u32 {
            Kind::Dir
        } else if bits == libc::S_IFLNK as u32 {
            Kind::Symlink
        } else {
            Kind::Other
        }
    }

    /// A swap shows up as ELOOP or ENOTDIR when `O_NOFOLLOW` meets a link or a different type.
    fn classify(path: &Path, error: io::Error) -> OpenError {
        match error.raw_os_error() {
            Some(code) if code == libc::ELOOP || code == libc::ENOTDIR => OpenError::Replaced(path.to_path_buf()),
            _ => io_error(path, &error),
        }
    }

    #[cfg(any(target_os = "linux", target_os = "android"))]
    fn clear_errno() {
        // SAFETY: __errno_location returns this thread's valid errno slot.
        unsafe { *libc::__errno_location() = 0 };
    }

    #[cfg(any(target_os = "macos", target_os = "ios", target_os = "freebsd", target_os = "dragonfly"))]
    fn clear_errno() {
        // SAFETY: __error returns this thread's valid errno slot.
        unsafe { *libc::__error() = 0 };
    }

    #[cfg(not(any(target_os = "linux", target_os = "android", target_os = "macos", target_os = "ios", target_os = "freebsd", target_os = "dragonfly")))]
    fn clear_errno() {}

    impl Dir {
        /// Opens `path` as a directory, refusing a link in the final component.
        pub(crate) fn open_root(path: &Path) -> Result<Dir, OpenError> {
            let file = fs::OpenOptions::new().read(true).custom_flags(libc::O_DIRECTORY | libc::O_NOFOLLOW).open(path).map_err(|e| classify(path, e))?;
            let st = fstat(file.as_raw_fd()).map_err(|e| io_error(path, &e))?;
            if type_bits(&st) != libc::S_IFDIR as u32 {
                return Err(OpenError::Replaced(path.to_path_buf()));
            }
            Ok(Dir { file, path: path.to_path_buf(), ident: ident_of(&st) })
        }

        /// The (device, inode) of the directory that was actually opened.
        pub(crate) fn identity(&self) -> (u64, u64) {
            self.ident
        }

        pub(crate) fn child_path(&self, entry: &Entry) -> PathBuf {
            self.path.join(&entry.name)
        }

        /// Lists every child, typed without following links. Names must be UTF-8.
        pub(crate) fn entries(&self) -> Result<Vec<Entry>, String> {
            let listing_error = |e: &dyn std::fmt::Display| format!("{} cannot be listed: {e}", self.path.display());
            let fd = self.file.try_clone().map_err(|e| listing_error(&e))?.into_raw_fd();
            // SAFETY: `fd` is a freshly duplicated descriptor that nothing else owns; on success the DIR stream owns it.
            let stream = unsafe { libc::fdopendir(fd) };
            if stream.is_null() {
                let error = io::Error::last_os_error();
                // SAFETY: fdopendir failed, so it did not take ownership and `fd` must still be closed here.
                unsafe { libc::close(fd) };
                return Err(listing_error(&error));
            }
            let stream = DirStream(stream);
            // The duplicate shares its offset with the original descriptor; start from the beginning.
            // SAFETY: the stream is valid for the lifetime of `stream`.
            unsafe { libc::rewinddir(stream.0) };
            let mut entries = Vec::new();
            loop {
                clear_errno();
                // SAFETY: the stream is valid; the returned dirent is read before the next readdir call.
                let item = unsafe { libc::readdir(stream.0) };
                if item.is_null() {
                    let error = io::Error::last_os_error();
                    if error.raw_os_error().is_some_and(|code| code != 0) {
                        return Err(listing_error(&error));
                    }
                    break;
                }
                // SAFETY: d_name of a dirent returned by readdir is a NUL-terminated string.
                let raw = unsafe { CStr::from_ptr((*item).d_name.as_ptr()) }.to_owned();
                if raw.as_bytes() == b"." || raw.as_bytes() == b".." {
                    continue;
                }
                let name = raw.to_str().map_err(|_| format!("a name under {} is not valid UTF-8", self.path.display()))?.to_owned();
                let mut st = MaybeUninit::<libc::stat>::zeroed();
                // SAFETY: the directory descriptor is open, `raw` is NUL-terminated and `st` is a writable stat buffer.
                let status = unsafe { libc::fstatat(self.file.as_raw_fd(), raw.as_ptr(), st.as_mut_ptr(), libc::AT_SYMLINK_NOFOLLOW) };
                if status != 0 {
                    return Err(format!("{} cannot be read: {}", self.path.join(&name).display(), io::Error::last_os_error()));
                }
                // SAFETY: fstatat succeeded, so the buffer is initialised.
                let st = unsafe { st.assume_init() };
                entries.push(Entry { name, kind: kind_of(&st), mode: (st.st_mode as u32) & 0o7777, ident: ident_of(&st) });
            }
            Ok(entries)
        }

        fn open_child(&self, entry: &Entry, flags: libc::c_int, want: u32) -> Result<File, OpenError> {
            let path = self.child_path(entry);
            let name = CString::new(entry.name.as_bytes()).map_err(|_| OpenError::Io(format!("{} has a NUL in its name", path.display())))?;
            // SAFETY: the directory descriptor is open and `name` is NUL-terminated; openat reads no other memory.
            let fd = unsafe { libc::openat(self.file.as_raw_fd(), name.as_ptr(), flags | libc::O_RDONLY | libc::O_NOFOLLOW | libc::O_CLOEXEC) };
            if fd < 0 {
                return Err(classify(&path, io::Error::last_os_error()));
            }
            // SAFETY: openat returned a fresh descriptor that nothing else owns.
            let file = unsafe { File::from_raw_fd(fd) };
            let st = fstat(file.as_raw_fd()).map_err(|e| io_error(&path, &e))?;
            if type_bits(&st) != want || ident_of(&st) != entry.ident {
                return Err(OpenError::Replaced(path));
            }
            Ok(file)
        }

        /// Opens a listed directory entry through this directory; refuses anything that is no longer that directory.
        pub(crate) fn open_dir(&self, entry: &Entry) -> Result<Dir, OpenError> {
            let file = self.open_child(entry, libc::O_DIRECTORY, libc::S_IFDIR as u32)?;
            Ok(Dir { file, path: self.child_path(entry), ident: entry.ident })
        }

        /// Opens a listed regular file through this directory; refuses anything that is no longer that file.
        pub(crate) fn open_file(&self, entry: &Entry) -> Result<File, OpenError> {
            // O_NONBLOCK so a FIFO swapped in cannot hang the open; the type check then refuses it.
            self.open_child(entry, libc::O_NONBLOCK, libc::S_IFREG as u32)
        }

        /// The text of a listed link's target, or empty when it cannot be read.
        pub(crate) fn read_link(&self, entry: &Entry) -> String {
            let Ok(name) = CString::new(entry.name.as_bytes()) else { return String::new() };
            let mut buffer = vec![0u8; 8192];
            // SAFETY: the directory descriptor is open, `name` is NUL-terminated and the buffer is writable for its stated length.
            let read = unsafe { libc::readlinkat(self.file.as_raw_fd(), name.as_ptr(), buffer.as_mut_ptr().cast::<libc::c_char>(), buffer.len()) };
            if read < 0 {
                return String::new();
            }
            buffer.truncate(read as usize);
            String::from_utf8_lossy(&buffer).into_owned()
        }
    }

    /// True when `name` under the open directory `parent` is a symbolic link (not followed).
    fn is_symlink_at(parent: RawFd, name: &CStr) -> bool {
        let mut st = MaybeUninit::<libc::stat>::zeroed();
        // SAFETY: `parent` is an open directory descriptor, `name` is NUL-terminated and `st` is a writable stat buffer.
        if unsafe { libc::fstatat(parent, name.as_ptr(), st.as_mut_ptr(), libc::AT_SYMLINK_NOFOLLOW) } != 0 {
            return false;
        }
        // SAFETY: fstatat succeeded, so the buffer is initialised.
        type_bits(&unsafe { st.assume_init() }) == libc::S_IFLNK as u32
    }

    /// Descends an absolute path from `/` one component at a time: every component is opened relative to its
    /// already-open parent with `O_NOFOLLOW` and fstat-ed, so a link anywhere on the path is refused (`link at <path>`).
    /// With `create`, a missing component is made with `mkdirat` through the held parent and then re-opened no-follow.
    /// With `expect`, every component must have the pinned identity; the last must be a `kind` entry. Returns the kind
    /// and identities seen and the last component's descriptor.
    fn walk_chain(root: &Path, kind: Option<RootKind>, expect: Option<&[ChainLink]>, create: bool) -> Result<(RootKind, Vec<ChainLink>, File), String> {
        let mut components = root.components();
        if components.next() != Some(Component::RootDir) {
            return Err(format!("{} is not an absolute path", root.display()));
        }
        let mut names = Vec::new();
        for component in components {
            match component {
                Component::Normal(name) => names.push(name),
                _ => return Err(format!("{} is not a normalised path", root.display())),
            }
        }
        if expect.is_some_and(|links| links.len() != names.len() + 1) {
            return Err(format!("{} has a different number of components", root.display()));
        }
        let mismatch = |label: &Path, index: usize, ident: (u64, u64)| expect.is_some_and(|links| links[index].1 != ident).then(|| format!("{} is not the entry it was", label.display()));
        let mut label = PathBuf::from("/");
        let mut current = fs::OpenOptions::new().read(true).custom_flags(libc::O_DIRECTORY).open("/").map_err(|e| format!("/ cannot be opened: {e}"))?;
        let mut chain: Vec<ChainLink> = Vec::with_capacity(names.len() + 1);
        let st = fstat(current.as_raw_fd()).map_err(|e| format!("/ cannot be read: {e}"))?;
        if let Some(message) = mismatch(&label, 0, ident_of(&st)) {
            return Err(message);
        }
        chain.push(("/".to_owned(), ident_of(&st)));
        let mut found = RootKind::Dir;
        for (i, name) in names.iter().enumerate() {
            let last = i + 1 == names.len();
            label.push(name);
            let cname = CString::new(name.as_bytes()).map_err(|_| format!("{} has a NUL in its name", label.display()))?;
            let mut made = false;
            let next = loop {
                // A directory is required for every ancestor, for a pinned directory and for one just made; an unknown or
                // file root is opened non-blocking so a FIFO cannot hang the open, and the type check below refuses it.
                let flags = if last && kind != Some(RootKind::Dir) && !made { libc::O_NONBLOCK } else { libc::O_DIRECTORY };
                // SAFETY: the parent descriptor is open and `cname` is NUL-terminated; openat reads no other memory.
                let fd = unsafe { libc::openat(current.as_raw_fd(), cname.as_ptr(), flags | libc::O_RDONLY | libc::O_NOFOLLOW | libc::O_CLOEXEC) };
                if fd >= 0 {
                    // SAFETY: openat returned a fresh descriptor that nothing else owns.
                    break unsafe { File::from_raw_fd(fd) };
                }
                let error = io::Error::last_os_error();
                let code = error.raw_os_error();
                if create && !made && code == Some(libc::ENOENT) {
                    // SAFETY: the parent descriptor is open and `cname` is NUL-terminated; mkdirat reads no other memory.
                    if unsafe { libc::mkdirat(current.as_raw_fd(), cname.as_ptr(), 0o777) } != 0 {
                        let failure = io::Error::last_os_error();
                        // Someone else made it first: it is re-opened no-follow below and must be a directory.
                        if failure.raw_os_error() != Some(libc::EEXIST) {
                            return Err(format!("{} cannot be created: {failure}", label.display()));
                        }
                    }
                    made = true;
                    continue;
                }
                return Err(match code {
                    Some(c) if c == libc::ELOOP => format!("link at {}", label.display()),
                    Some(c) if c == libc::ENOTDIR && is_symlink_at(current.as_raw_fd(), &cname) => format!("link at {}", label.display()),
                    Some(c) if c == libc::ENOTDIR => format!("{} is not a directory", label.display()),
                    _ => format!("{} cannot be opened: {error}", label.display()),
                });
            };
            let st = fstat(next.as_raw_fd()).map_err(|e| format!("{} cannot be read: {e}", label.display()))?;
            let bits = type_bits(&st);
            if last {
                found = if bits == libc::S_IFDIR as u32 {
                    RootKind::Dir
                } else if bits == libc::S_IFREG as u32 {
                    RootKind::File
                } else {
                    return Err(format!("{} is neither a directory nor a regular file", label.display()));
                };
                if kind.is_some_and(|wanted| wanted != found) {
                    return Err(format!("{} is no longer the kind of entry it was", label.display()));
                }
            } else if bits != libc::S_IFDIR as u32 {
                return Err(format!("{} is not a directory", label.display()));
            }
            if let Some(message) = mismatch(&label, i + 1, ident_of(&st)) {
                return Err(message);
            }
            chain.push((label.to_string_lossy().into_owned(), ident_of(&st)));
            current = next;
        }
        Ok((found, chain, current))
    }

    /// Records the kind of the root at `root` and the identity of every component down to it, creating missing
    /// components through held parents and refusing a link anywhere on the path.
    pub(crate) fn pin_chain(root: &Path) -> Result<(RootKind, Vec<ChainLink>), String> {
        walk_chain(root, None, None, true).map(|(kind, chain, _)| (kind, chain))
    }

    /// Re-opens a pinned chain without following a link; any component whose identity or kind differs is an error.
    pub(crate) fn open_pinned(root: &Path, kind: RootKind, chain: &[ChainLink]) -> Result<Pinned, String> {
        let (_, _, file) = walk_chain(root, Some(kind), Some(chain), false)?;
        let target = match kind {
            RootKind::Dir => {
                let ident = chain.last().map(|link| link.1).ok_or_else(|| "the pin holds no components".to_owned())?;
                Target::Dir(Dir { file, path: root.to_path_buf(), ident })
            }
            RootKind::File => Target::File(file),
        };
        Ok(Pinned { target, held: Vec::new() })
    }
}

#[cfg(windows)]
mod windows {
    use super::{io_error, ChainLink, Entry, Kind, OpenError, Pinned, RootKind, Target};
    use std::ffi::c_void;
    use std::fs::{self, File};
    use std::io;
    use std::os::windows::fs::OpenOptionsExt;
    use std::os::windows::io::AsRawHandle;
    use std::path::{Component, Path, PathBuf};

    const FILE_READ_ATTRIBUTES: u32 = 0x80;
    const FILE_FLAG_BACKUP_SEMANTICS: u32 = 0x0200_0000;
    const FILE_FLAG_OPEN_REPARSE_POINT: u32 = 0x0020_0000;
    const FILE_ATTRIBUTE_DIRECTORY: u32 = 0x10;
    const FILE_ATTRIBUTE_REPARSE_POINT: u32 = 0x400;
    const FILE_SHARE_READ: u32 = 0x1;
    const FILE_SHARE_WRITE: u32 = 0x2;
    const FILE_SHARE_ALL: u32 = 0x7;

    #[repr(C)]
    struct FileTime {
        low: u32,
        high: u32,
    }

    #[repr(C)]
    struct ByHandleFileInformation {
        attributes: u32,
        created: FileTime,
        accessed: FileTime,
        written: FileTime,
        volume_serial: u32,
        size_high: u32,
        size_low: u32,
        links: u32,
        index_high: u32,
        index_low: u32,
    }

    #[link(name = "kernel32")]
    unsafe extern "system" {
        fn GetFileInformationByHandle(file: *mut c_void, information: *mut ByHandleFileInformation) -> i32;
    }

    /// File attributes and (volume serial, file index) of an open handle.
    fn information(file: &File) -> io::Result<(u32, (u64, u64))> {
        let mut info = ByHandleFileInformation {
            attributes: 0,
            created: FileTime { low: 0, high: 0 },
            accessed: FileTime { low: 0, high: 0 },
            written: FileTime { low: 0, high: 0 },
            volume_serial: 0,
            size_high: 0,
            size_low: 0,
            links: 0,
            index_high: 0,
            index_low: 0,
        };
        // SAFETY: the handle is open for the duration of the call and `info` matches the layout of BY_HANDLE_FILE_INFORMATION.
        if unsafe { GetFileInformationByHandle(file.as_raw_handle(), &mut info) } == 0 {
            return Err(io::Error::last_os_error());
        }
        Ok((info.attributes, (u64::from(info.volume_serial), (u64::from(info.index_high) << 32) | u64::from(info.index_low))))
    }

    fn open_no_follow(path: &Path, share: u32) -> io::Result<File> {
        fs::OpenOptions::new().read(true).share_mode(share).custom_flags(FILE_FLAG_BACKUP_SEMANTICS | FILE_FLAG_OPEN_REPARSE_POINT).open(path)
    }

    /// An open directory, reached without following a reparse point and held without delete sharing.
    pub(crate) struct Dir {
        // Held for its sharing mode: keeps the directory from being renamed or deleted while it is walked.
        file: File,
        path: PathBuf,
        ident: (u64, u64),
    }

    impl Dir {
        /// Opens `path` as a directory, refusing a reparse point in the final component.
        pub(crate) fn open_root(path: &Path) -> Result<Dir, OpenError> {
            let file = open_no_follow(path, FILE_SHARE_READ | FILE_SHARE_WRITE).map_err(|e| io_error(path, &e))?;
            let (attributes, ident) = information(&file).map_err(|e| io_error(path, &e))?;
            if attributes & FILE_ATTRIBUTE_REPARSE_POINT != 0 || attributes & FILE_ATTRIBUTE_DIRECTORY == 0 {
                return Err(OpenError::Replaced(path.to_path_buf()));
            }
            Ok(Dir { file, path: path.to_path_buf(), ident })
        }

        pub(crate) fn identity(&self) -> (u64, u64) {
            self.ident
        }

        pub(crate) fn child_path(&self, entry: &Entry) -> PathBuf {
            self.path.join(&entry.name)
        }

        /// Lists every child by pathname, types each one from its own no-follow handle, then verifies the
        /// directory path still names the held handle. Names must be UTF-8.
        pub(crate) fn entries(&self) -> Result<Vec<Entry>, String> {
            let _held = &self.file;
            let listing_error = |e: &dyn std::fmt::Display| format!("{} cannot be listed: {e}", self.path.display());
            let mut entries = Vec::new();
            for item in fs::read_dir(&self.path).map_err(|e| listing_error(&e))? {
                let item = item.map_err(|e| listing_error(&e))?;
                let name = item.file_name().into_string().map_err(|_| format!("a name under {} is not valid UTF-8", self.path.display()))?;
                let path = self.path.join(&name);
                let handle = open_no_follow(&path, FILE_SHARE_ALL).map_err(|e| format!("{} cannot be read: {e}", path.display()))?;
                let (attributes, ident) = information(&handle).map_err(|e| format!("{} cannot be read: {e}", path.display()))?;
                let kind = if attributes & FILE_ATTRIBUTE_REPARSE_POINT != 0 {
                    // Both are refused; the label keeps the recorded kind of a symbolic link distinct from other reparse points.
                    if fs::symlink_metadata(&path).is_ok_and(|m| m.file_type().is_symlink()) {
                        Kind::Symlink
                    } else {
                        Kind::Reparse
                    }
                } else if attributes & FILE_ATTRIBUTE_DIRECTORY != 0 {
                    Kind::Dir
                } else {
                    Kind::File
                };
                entries.push(Entry { name, kind, mode: 0, ident });
            }
            let again = open_no_follow(&self.path, FILE_SHARE_ALL).map_err(|e| listing_error(&e))?;
            let (attributes, ident) = information(&again).map_err(|e| listing_error(&e))?;
            if attributes & FILE_ATTRIBUTE_REPARSE_POINT != 0 || ident != self.ident {
                return Err(format!("{} was replaced while it was listed", self.path.display()));
            }
            Ok(entries)
        }

        fn open_child(&self, entry: &Entry, share: u32, directory: bool) -> Result<File, OpenError> {
            let path = self.child_path(entry);
            let file = open_no_follow(&path, share).map_err(|e| io_error(&path, &e))?;
            let (attributes, ident) = information(&file).map_err(|e| io_error(&path, &e))?;
            if attributes & FILE_ATTRIBUTE_REPARSE_POINT != 0 || (attributes & FILE_ATTRIBUTE_DIRECTORY != 0) != directory || ident != entry.ident {
                return Err(OpenError::Replaced(path));
            }
            Ok(file)
        }

        /// Opens a listed directory entry through this held directory; refuses anything that is no longer that directory.
        pub(crate) fn open_dir(&self, entry: &Entry) -> Result<Dir, OpenError> {
            let file = self.open_child(entry, FILE_SHARE_READ | FILE_SHARE_WRITE, true)?;
            Ok(Dir { file, path: self.child_path(entry), ident: entry.ident })
        }

        /// Opens a listed regular file; refuses anything that is no longer that file.
        pub(crate) fn open_file(&self, entry: &Entry) -> Result<File, OpenError> {
            self.open_child(entry, FILE_SHARE_ALL, false)
        }

        /// The text of a listed link's target, or empty when it cannot be read.
        pub(crate) fn read_link(&self, entry: &Entry) -> String {
            fs::read_link(self.child_path(entry)).map(|t| t.to_string_lossy().into_owned()).unwrap_or_default()
        }
    }

    /// A handle that can only read attributes, for an ancestor: it needs no list access on the directory.
    fn open_ancestor(path: &Path, share: u32) -> io::Result<File> {
        fs::OpenOptions::new().access_mode(FILE_READ_ATTRIBUTES).share_mode(share).custom_flags(FILE_FLAG_BACKUP_SEMANTICS | FILE_FLAG_OPEN_REPARSE_POINT).open(path)
    }

    /// Opens an absolute path prefix by prefix, each with a no-follow handle that must not be a reparse point (`link at
    /// <path>`). Every ancestor is opened without `FILE_SHARE_DELETE` and returned, so none can be renamed or replaced
    /// while the handles are open; each later prefix is opened through ancestors that are held. With `create`, a missing
    /// component is made with `CreateDirectoryW` (std `create_dir`) while its parent is held, opened no-follow, and the
    /// parent is re-opened no-follow and must still have the held handle's identity. With `expect` every component must
    /// have the pinned (volume serial, file index); the last must be a `kind` entry.
    fn walk_chain(root: &Path, kind: Option<RootKind>, expect: Option<&[ChainLink]>, create: bool) -> Result<(RootKind, Vec<ChainLink>, Vec<File>, File), String> {
        let components: Vec<Component> = root.components().collect();
        if !matches!(components.first(), Some(Component::Prefix(_))) {
            return Err(format!("{} is not an absolute path with a drive or share", root.display()));
        }
        let total = components.iter().filter(|c| matches!(c, Component::RootDir | Component::Normal(_))).count();
        if total == 0 || components.iter().any(|c| matches!(c, Component::CurDir | Component::ParentDir)) {
            return Err(format!("{} is not a normalised path", root.display()));
        }
        if expect.is_some_and(|links| links.len() != total) {
            return Err(format!("{} has a different number of components", root.display()));
        }
        let mut path = PathBuf::new();
        let mut chain: Vec<ChainLink> = Vec::with_capacity(total);
        let mut held: Vec<File> = Vec::new();
        let mut last_file: Option<File> = None;
        let mut found = RootKind::Dir;
        for component in &components {
            match component {
                Component::Prefix(_) => {
                    path.push(component.as_os_str());
                    continue;
                }
                _ => path.push(component.as_os_str()),
            }
            let index = chain.len();
            let last = index + 1 == total;
            let label = path.display().to_string();
            let open = |path: &Path| {
                if last {
                    open_no_follow(path, if kind == Some(RootKind::Dir) { FILE_SHARE_READ | FILE_SHARE_WRITE } else { FILE_SHARE_ALL })
                } else {
                    open_ancestor(path, FILE_SHARE_READ | FILE_SHARE_WRITE)
                }
            };
            let mut opened = open(&path);
            let mut made = false;
            if create && expect.is_none() && index > 0 && opened.as_ref().is_err_and(|e| e.kind() == io::ErrorKind::NotFound) {
                // The parent is held (no delete sharing), so it cannot be renamed while the child is made.
                if let Err(error) = fs::create_dir(&path) {
                    if error.kind() != io::ErrorKind::AlreadyExists {
                        return Err(format!("{label} cannot be created: {error}"));
                    }
                }
                made = true;
                opened = open(&path);
            }
            let file = opened.map_err(|e| format!("{label} cannot be opened: {e}"))?;
            let (attributes, ident) = information(&file).map_err(|e| format!("{label} cannot be read: {e}"))?;
            if attributes & FILE_ATTRIBUTE_REPARSE_POINT != 0 {
                return Err(format!("link at {label}"));
            }
            let is_dir = attributes & FILE_ATTRIBUTE_DIRECTORY != 0;
            if last {
                found = if is_dir { RootKind::Dir } else { RootKind::File };
                if kind.is_some_and(|wanted| wanted != found) {
                    return Err(format!("{label} is no longer the kind of entry it was"));
                }
                if made && !is_dir {
                    return Err(format!("{label} is not a directory"));
                }
            } else if !is_dir {
                return Err(format!("{label} is not a directory"));
            }
            if expect.is_some_and(|links| links[index].1 != ident) {
                return Err(format!("{label} is not the entry it was"));
            }
            if made {
                // The parent path must still name the parent handle that was held while the child was made.
                let parent_path = path.parent().ok_or_else(|| format!("{label} has no parent"))?;
                let parent = open_ancestor(parent_path, FILE_SHARE_ALL).map_err(|e| format!("{} cannot be re-opened: {e}", parent_path.display()))?;
                let (parent_attributes, parent_ident) = information(&parent).map_err(|e| format!("{} cannot be read: {e}", parent_path.display()))?;
                if parent_attributes & FILE_ATTRIBUTE_REPARSE_POINT != 0 || chain.last().is_none_or(|link| link.1 != parent_ident) {
                    return Err(format!("{} was replaced while {label} was made", parent_path.display()));
                }
            }
            chain.push((label, ident));
            if last {
                last_file = Some(file);
            } else {
                held.push(file);
            }
        }
        let last_file = last_file.ok_or_else(|| format!("{} has no components to open", root.display()))?;
        Ok((found, chain, held, last_file))
    }

    /// Records the kind of the root at `root` and the identity of every component down to it, creating missing
    /// components through held parents and refusing a reparse point anywhere on the path.
    pub(crate) fn pin_chain(root: &Path) -> Result<(RootKind, Vec<ChainLink>), String> {
        walk_chain(root, None, None, true).map(|(kind, chain, _, _)| (kind, chain))
    }

    /// Re-opens a pinned chain without following a reparse point and holds every ancestor without delete sharing;
    /// any component whose identity or kind differs is an error.
    pub(crate) fn open_pinned(root: &Path, kind: RootKind, chain: &[ChainLink]) -> Result<Pinned, String> {
        let (_, _, held, file) = walk_chain(root, Some(kind), Some(chain), false)?;
        let target = match kind {
            RootKind::Dir => {
                let ident = chain.last().map(|link| link.1).ok_or_else(|| "the pin holds no components".to_owned())?;
                Target::Dir(Dir { file, path: root.to_path_buf(), ident })
            }
            RootKind::File => Target::File(file),
        };
        Ok(Pinned { target, held })
    }
}
