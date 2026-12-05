//! One compile-token pool per host (BROKER-CONTRACT interface item 21): a GNU make jobserver that every Cargo the broker starts
//! inherits through `CARGO_MAKEFLAGS`. Cargo, rustc and build scripts take a token for each job beyond their first and return it when
//! the job ends, so every compiler on the host draws from one count. A pipe on Unix, a named semaphore on Windows, as GNU make and the
//! `jobserver` crate Cargo uses expect.
//!
//! The broker takes tokens itself: one for each root before it starts (the root's implicit token, so compilers never exceed the pool)
//! and, under memory pressure, the ones it withholds.

use std::io;
use std::sync::atomic::{AtomicBool, AtomicU32, Ordering};
use std::sync::{Arc, Mutex, PoisonError, TryLockError};
use std::time::Duration;

/// The pool size for a host: 80% of its logical CPUs, at least one.
pub fn default_pool_size(logical_cpus: u32) -> u32 {
    (logical_cpus.saturating_mul(4) / 5).max(1)
}

pub struct TokenPool {
    size: u32,
    imp: imp::Pool,
    held: AtomicU32,
    withheld: AtomicU32,
    /// Tokens held back for the other broker of a handover (interface item 22). Apart from `withheld`, which is the memory throttle's: the
    /// throttle never returns these and a handover never returns those.
    reserved: AtomicU32,
    /// Once the old broker freezes its pool for handover, returning a throttled token reserves it instead of making it available again.
    retiring: AtomicBool,
    /// Serialises the broker's own takes with [`TokenPool::reconcile`], so a refill never races a root taking its token.
    takes: Mutex<()>,
}

/// A token a root holds while it runs. Returned to the pool when dropped.
pub struct Token {
    pool: Arc<TokenPool>,
    byte: u8,
}

impl Drop for Token {
    fn drop(&mut self) {
        // A token that cannot be written back is lost from the pool for the broker's life; the pool shrinks, nothing overruns.
        let _ = self.pool.imp.release(self.byte);
        self.pool.held.fetch_sub(1, Ordering::SeqCst);
    }
}

impl TokenPool {
    pub fn new(size: u32) -> io::Result<Arc<Self>> {
        let size = size.max(1);
        Ok(Arc::new(Self {
            size,
            imp: imp::Pool::new(size)?,
            held: AtomicU32::new(0),
            withheld: AtomicU32::new(0),
            reserved: AtomicU32::new(0),
            retiring: AtomicBool::new(false),
            takes: Mutex::new(()),
        }))
    }

    pub fn size(&self) -> u32 {
        self.size
    }

    /// Tokens roots hold as their implicit token.
    pub fn held(&self) -> u32 {
        self.held.load(Ordering::SeqCst)
    }

    /// Tokens the broker withholds under memory pressure.
    pub fn withheld(&self) -> u32 {
        self.withheld.load(Ordering::SeqCst)
    }

    /// Tokens held back for the other broker of a handover.
    pub fn reserved(&self) -> u32 {
        self.reserved.load(Ordering::SeqCst)
    }

    /// Tokens neither held back by the throttle nor reserved for a handover: what this pool's compilers can use at most.
    pub fn usable(&self) -> u32 {
        let _takes = self.takes.lock().unwrap_or_else(PoisonError::into_inner);
        self.usable_locked()
    }

    fn usable_locked(&self) -> u32 {
        self.size.saturating_sub(self.withheld()).saturating_sub(self.reserved())
    }

    /// `CARGO_MAKEFLAGS` for a child that joins the pool, in the form the `jobserver` crate writes itself.
    pub fn makeflags(&self) -> String {
        let auth = self.imp.auth();
        format!("-j --jobserver-fds={auth} --jobserver-auth={auth}")
    }

    /// Whether an environment's `CARGO_MAKEFLAGS` names this pool: Cargo hands the pool on to the rustc it runs under that name.
    pub fn named_by(&self, makeflags: &str) -> bool {
        makeflags.split_whitespace().any(|flag| flag.strip_prefix("--jobserver-auth=") == Some(self.imp.auth().as_str()))
    }

    /// The descriptors a child must inherit to use the pool (Unix); none on Windows, where the semaphore is opened by name.
    pub fn inherited_fds(&self) -> Vec<i32> {
        self.imp.inherited_fds()
    }

    /// Takes one token, waiting at most `wait`. `None` when none came free in time.
    pub fn acquire(self: &Arc<Self>, wait: Duration) -> io::Result<Option<Token>> {
        let _takes = self.takes.lock().unwrap_or_else(PoisonError::into_inner);
        Ok(self.imp.acquire(wait)?.map(|byte| {
            self.held.fetch_add(1, Ordering::SeqCst);
            Token { pool: Arc::clone(self), byte }
        }))
    }

    /// Attempts a root token without waiting for another broker-side take or for capacity.
    pub fn try_acquire(self: &Arc<Self>) -> io::Result<Option<Token>> {
        let _takes = match self.takes.try_lock() {
            Ok(guard) => guard,
            Err(TryLockError::WouldBlock) => return Ok(None),
            Err(TryLockError::Poisoned(error)) => error.into_inner(),
        };
        Ok(self.imp.try_acquire()?.map(|byte| {
            self.held.fetch_add(1, Ordering::SeqCst);
            Token { pool: Arc::clone(self), byte }
        }))
    }

    /// Withholds one free token, if one is free now; `false` when every token is in use or all but one are already withheld. One is
    /// never withheld, so a host that other programs keep busy still builds, one root at a time.
    pub fn withhold_one(&self) -> io::Result<bool> {
        let _takes = self.takes.lock().unwrap_or_else(PoisonError::into_inner);
        // A reservation counts with the withheld ones: the last token of the pool is never held back.
        if self.withheld() + self.reserved() >= self.size - 1 {
            return Ok(false);
        }
        match self.imp.acquire(Duration::ZERO)? {
            Some(_) => {
                self.withheld.fetch_add(1, Ordering::SeqCst);
                Ok(true)
            }
            None => Ok(false),
        }
    }

    /// Reserves up to `count` free tokens for the other broker of a handover (interface item 22), without waiting for any that are in use. Returns
    /// how many it took; the caller asks again for the rest as compilers return tokens. A reservation may take every token, so the two brokers
    /// never run more compilers than one pool allows.
    pub fn reserve(&self, count: u32) -> io::Result<u32> {
        let _takes = self.takes.lock().unwrap_or_else(PoisonError::into_inner);
        let mut taken = 0;
        while taken < count && self.imp.acquire(Duration::ZERO)?.is_some() {
            self.reserved.fetch_add(1, Ordering::SeqCst);
            taken += 1;
        }
        Ok(taken)
    }

    /// Reserves every token that is free right now. Returns how many it took. The retiring broker of a handover does this, so its jobs can only
    /// give tokens back, never take more.
    pub fn reserve_all_free(&self) -> io::Result<u32> {
        let _takes = self.takes.lock().unwrap_or_else(PoisonError::into_inner);
        self.retiring.store(true, Ordering::SeqCst);
        let mut taken = 0;
        while taken < self.size && self.imp.acquire(Duration::ZERO)?.is_some() {
            self.reserved.fetch_add(1, Ordering::SeqCst);
            taken += 1;
        }
        Ok(taken)
    }

    /// Releases the retiring broker's reservations after a failed handover. A failed release keeps the pool frozen for a later retry.
    pub fn resume_retired(&self) -> io::Result<()> {
        let _takes = self.takes.lock().unwrap_or_else(PoisonError::into_inner);
        while self.reserved() > 0 {
            self.imp.release(imp::TOKEN)?;
            self.reserved.fetch_sub(1, Ordering::SeqCst);
        }
        self.retiring.store(false, Ordering::SeqCst);
        Ok(())
    }

    /// Returns up to `count` reserved tokens to the pool. Returns how many it returned.
    pub fn release_reserved(&self, count: u32) -> io::Result<u32> {
        let _takes = self.takes.lock().unwrap_or_else(PoisonError::into_inner);
        let mut returned = 0;
        while returned < count {
            let reserved = self.reserved.load(Ordering::SeqCst);
            if reserved == 0 {
                break;
            }
            self.imp.release(imp::TOKEN)?;
            self.reserved.fetch_sub(1, Ordering::SeqCst);
            returned += 1;
        }
        Ok(returned)
    }

    /// Returns one withheld token to the pool; `false` when none is withheld.
    pub fn return_one(&self) -> io::Result<bool> {
        let _takes = self.takes.lock().unwrap_or_else(PoisonError::into_inner);
        if self.withheld() == 0 {
            return Ok(false);
        }
        if self.retiring.load(Ordering::SeqCst) {
            self.reserved.fetch_add(1, Ordering::SeqCst);
        } else {
            self.imp.release(imp::TOKEN)?;
        }
        self.withheld.fetch_sub(1, Ordering::SeqCst);
        Ok(true)
    }

    /// While no root holds a token, nothing else may hold one either, so the pool is reset to exactly `size - withheld` free tokens: a
    /// compiler killed while holding a token never returned it, and a straggler may have returned one twice. Returns how many free tokens
    /// were found, or `None` when a root holds a token and nothing was touched.
    pub fn reconcile(&self) -> io::Result<Option<u32>> {
        let _takes = self.takes.lock().unwrap_or_else(PoisonError::into_inner);
        if self.held() > 0 {
            return Ok(None);
        }
        let mut found = 0u32;
        while found <= self.size && self.imp.acquire(Duration::ZERO)?.is_some() {
            found += 1;
        }
        for _ in 0..self.usable_locked() {
            self.imp.release(imp::TOKEN)?;
        }
        Ok(Some(found))
    }
}

#[cfg(unix)]
mod imp {
    use std::fs::File;
    use std::io::{self, Read, Write};
    use std::os::fd::{AsRawFd, FromRawFd};
    use std::time::{Duration, Instant};

    /// The byte a token is written as (GNU make uses `+`; any byte works and is returned as read).
    pub(super) const TOKEN: u8 = b'+';

    pub(super) struct Pool {
        read: File,
        write: File,
    }

    impl Pool {
        pub(super) fn new(size: u32) -> io::Result<Self> {
            let mut fds = [0; 2];
            // SAFETY: `fds` has room for the two descriptors `pipe` writes.
            if unsafe { libc::pipe(fds.as_mut_ptr()) } != 0 {
                return Err(io::Error::last_os_error());
            }
            // SAFETY: both descriptors were just created and are owned here alone.
            let (read, write) = unsafe { (File::from_raw_fd(fds[0]), File::from_raw_fd(fds[1])) };
            for fd in [read.as_raw_fd(), write.as_raw_fd()] {
                // Close-on-exec, so only a spawn that names the pool inherits it, and non-blocking: Cargo's client polls on
                // `WouldBlock`, and the broker's own reads must never park.
                // SAFETY: plain fcntl on a descriptor owned above.
                unsafe {
                    let fd_flags = libc::fcntl(fd, libc::F_GETFD);
                    let status = libc::fcntl(fd, libc::F_GETFL);
                    if fd_flags < 0 || status < 0 || libc::fcntl(fd, libc::F_SETFD, fd_flags | libc::FD_CLOEXEC) < 0 || libc::fcntl(fd, libc::F_SETFL, status | libc::O_NONBLOCK) < 0 {
                        return Err(io::Error::last_os_error());
                    }
                }
            }
            let pool = Self { read, write };
            for _ in 0..size {
                pool.release(TOKEN)?;
            }
            Ok(pool)
        }

        pub(super) fn auth(&self) -> String {
            format!("{},{}", self.read.as_raw_fd(), self.write.as_raw_fd())
        }

        pub(super) fn inherited_fds(&self) -> Vec<i32> {
            vec![self.read.as_raw_fd(), self.write.as_raw_fd()]
        }

        pub(super) fn try_acquire(&self) -> io::Result<Option<u8>> {
            let mut byte = [0u8];
            match (&self.read).read(&mut byte) {
                Ok(1) => Ok(Some(byte[0])),
                Ok(_) => Err(io::Error::new(io::ErrorKind::UnexpectedEof, "token pool pipe closed")),
                Err(error) if matches!(error.kind(), io::ErrorKind::WouldBlock | io::ErrorKind::Interrupted) => Ok(None),
                Err(error) => Err(error),
            }
        }

        pub(super) fn acquire(&self, wait: Duration) -> io::Result<Option<u8>> {
            let deadline = Instant::now() + wait;
            loop {
                let mut byte = [0u8];
                match (&self.read).read(&mut byte) {
                    Ok(1) => return Ok(Some(byte[0])),
                    Ok(_) => return Err(io::Error::new(io::ErrorKind::UnexpectedEof, "token pool pipe closed")),
                    Err(error) if error.kind() == io::ErrorKind::Interrupted => continue,
                    Err(error) if error.kind() == io::ErrorKind::WouldBlock => {}
                    Err(error) => return Err(error),
                }
                let left = deadline.saturating_duration_since(Instant::now());
                if left.is_zero() {
                    return Ok(None);
                }
                let mut poll = libc::pollfd { fd: self.read.as_raw_fd(), events: libc::POLLIN, revents: 0 };
                let millis = libc::c_int::try_from(left.as_millis().max(1)).unwrap_or(libc::c_int::MAX);
                // SAFETY: one valid pollfd and a matching count.
                if unsafe { libc::poll(&mut poll, 1, millis) } < 0 {
                    let error = io::Error::last_os_error();
                    if error.kind() != io::ErrorKind::Interrupted {
                        return Err(error);
                    }
                }
            }
        }

        pub(super) fn release(&self, byte: u8) -> io::Result<()> {
            loop {
                match (&self.write).write(&[byte]) {
                    Ok(1) => return Ok(()),
                    Ok(_) => return Err(io::Error::new(io::ErrorKind::WriteZero, "token pool pipe refused a token")),
                    Err(error) if error.kind() == io::ErrorKind::Interrupted => continue,
                    Err(error) => return Err(error),
                }
            }
        }
    }
}

#[cfg(windows)]
mod imp {
    use std::io;
    use std::time::Duration;
    use windows_sys::Win32::Foundation::{CloseHandle, HANDLE, WAIT_OBJECT_0, WAIT_TIMEOUT};
    use windows_sys::Win32::System::Threading::{CreateSemaphoreW, ReleaseSemaphore, WaitForSingleObject};

    pub(super) const TOKEN: u8 = 0;

    pub(super) struct Pool {
        handle: HANDLE,
        name: String,
    }

    // SAFETY: a semaphore handle may be used from any thread.
    unsafe impl Send for Pool {}
    // SAFETY: as above; every operation on it is a single kernel call.
    unsafe impl Sync for Pool {}

    impl Pool {
        pub(super) fn new(size: u32) -> io::Result<Self> {
            let nanos = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map_or(0, |since| since.subsec_nanos());
            let name = format!("rustright_jobserver_{}_{nanos}", std::process::id());
            let wide: Vec<u16> = name.encode_utf16().chain(std::iter::once(0)).collect();
            let count = i32::try_from(size).unwrap_or(i32::MAX);
            // SAFETY: a NUL-terminated name, no security attributes; the handle is owned by the pool and closed on drop.
            let handle = unsafe { CreateSemaphoreW(std::ptr::null(), count, count, wide.as_ptr()) };
            if handle.is_null() {
                return Err(io::Error::last_os_error());
            }
            Ok(Self { handle, name })
        }

        pub(super) fn auth(&self) -> String {
            self.name.clone()
        }

        pub(super) fn inherited_fds(&self) -> Vec<i32> {
            Vec::new()
        }

        pub(super) fn try_acquire(&self) -> io::Result<Option<u8>> {
            self.acquire(Duration::ZERO)
        }

        pub(super) fn acquire(&self, wait: Duration) -> io::Result<Option<u8>> {
            let millis = u32::try_from(wait.as_millis()).unwrap_or(u32::MAX - 1);
            // SAFETY: a live semaphore handle.
            match unsafe { WaitForSingleObject(self.handle, millis) } {
                WAIT_OBJECT_0 => Ok(Some(TOKEN)),
                WAIT_TIMEOUT => Ok(None),
                _ => Err(io::Error::last_os_error()),
            }
        }

        pub(super) fn release(&self, _byte: u8) -> io::Result<()> {
            // SAFETY: a live semaphore handle; the previous count is not wanted.
            if unsafe { ReleaseSemaphore(self.handle, 1, std::ptr::null_mut()) } == 0 {
                return Err(io::Error::last_os_error());
            }
            Ok(())
        }
    }

    impl Drop for Pool {
        fn drop(&mut self) {
            // SAFETY: the handle is owned here and closed once.
            unsafe {
                CloseHandle(self.handle);
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::{default_pool_size, TokenPool};
    use std::time::Duration;

    #[test]
    fn the_pool_is_eighty_percent_of_the_logical_cpus() {
        assert_eq!(default_pool_size(20), 16);
        assert_eq!(default_pool_size(12), 9);
        assert_eq!(default_pool_size(1), 1);
        assert_eq!(default_pool_size(0), 1);
    }

    #[test]
    fn tokens_are_never_handed_out_beyond_the_size_and_come_back_on_drop() {
        let pool = TokenPool::new(2).unwrap();
        let first = pool.acquire(Duration::ZERO).unwrap().expect("first token");
        let second = pool.acquire(Duration::ZERO).unwrap().expect("second token");
        assert!(pool.acquire(Duration::from_millis(20)).unwrap().is_none());
        assert_eq!(pool.held(), 2);
        drop(first);
        assert_eq!(pool.held(), 1);
        assert!(pool.acquire(Duration::ZERO).unwrap().is_some());
        drop(second);
    }

    #[test]
    fn try_acquire_does_not_wait_for_a_busy_pool_and_preserves_capacity() {
        let pool = TokenPool::new(1).unwrap();
        let lock = pool.takes.lock().unwrap();
        assert!(pool.try_acquire().unwrap().is_none());
        drop(lock);
        let token = pool.try_acquire().unwrap().expect("available token");
        assert_eq!(pool.held(), 1);
        assert!(pool.try_acquire().unwrap().is_none());
        drop(token);
        assert_eq!(pool.held(), 0);
        assert!(pool.try_acquire().unwrap().is_some());
    }

    #[test]
    fn withheld_tokens_leave_the_pool_until_returned_and_one_always_stays() {
        let pool = TokenPool::new(3).unwrap();
        assert!(pool.withhold_one().unwrap());
        assert!(pool.withhold_one().unwrap());
        assert!(!pool.withhold_one().unwrap(), "the last token is never withheld");
        let last = pool.acquire(Duration::ZERO).unwrap().expect("one token stays free");
        assert!(pool.acquire(Duration::ZERO).unwrap().is_none());
        drop(last);
        assert!(pool.return_one().unwrap());
        assert_eq!(pool.withheld(), 1);
        assert!(pool.return_one().unwrap());
        assert!(!pool.return_one().unwrap());
    }

    #[test]
    fn a_reservation_leaves_the_pool_until_released_and_is_apart_from_the_throttle() {
        let pool = TokenPool::new(4).unwrap();
        assert_eq!(pool.reserve(3).unwrap(), 3);
        assert_eq!((pool.reserved(), pool.usable()), (3, 1));
        // The throttle never holds back the last token, and counts a reservation.
        assert!(!pool.withhold_one().unwrap());
        let last = pool.acquire(Duration::ZERO).unwrap().expect("one token stays free");
        assert!(pool.acquire(Duration::ZERO).unwrap().is_none());
        // Nothing free: a further reservation takes none, and asks again later.
        assert_eq!(pool.reserve(1).unwrap(), 0);
        drop(last);
        assert_eq!(pool.release_reserved(2).unwrap(), 2);
        assert_eq!((pool.reserved(), pool.usable()), (1, 3));
        assert_eq!(pool.release_reserved(5).unwrap(), 1);
        assert_eq!(pool.release_reserved(1).unwrap(), 0);
        let all: Vec<_> = (0..4).map(|_| pool.acquire(Duration::ZERO).unwrap().expect("full again")).collect();
        drop(all);
    }

    #[test]
    fn the_retiring_broker_reserves_every_free_token_and_sees_what_it_still_uses() {
        let pool = TokenPool::new(4).unwrap();
        let held = pool.acquire(Duration::ZERO).unwrap().expect("a root's token");
        assert_eq!(pool.reserve_all_free().unwrap(), 3);
        assert_eq!(pool.usable(), 1, "what the retiring broker still uses is what is not reserved or withheld");
        drop(held);
        assert_eq!(pool.reserve_all_free().unwrap(), 1);
        assert_eq!(pool.usable(), 0);
    }

    #[test]
    fn recovering_memory_during_retirement_cannot_return_capacity_to_old_cargo() {
        let pool = TokenPool::new(4).unwrap();
        let held = pool.acquire(Duration::ZERO).unwrap().expect("running root");
        assert!(pool.withhold_one().unwrap());
        assert_eq!(pool.reserve_all_free().unwrap(), 2);
        assert_eq!(pool.usable(), 1);
        assert!(pool.return_one().unwrap());
        assert_eq!((pool.withheld(), pool.reserved(), pool.usable()), (0, 3, 1));
        assert!(pool.acquire(Duration::ZERO).unwrap().is_none(), "memory recovery must not add capacity to the old broker");
        pool.resume_retired().unwrap();
        assert_eq!((pool.reserved(), pool.usable()), (0, 4));
        let returned: Vec<_> = (0..3).map(|_| pool.acquire(Duration::ZERO).unwrap().expect("rollback restored capacity")).collect();
        drop((returned, held));
    }

    #[test]
    fn reconcile_keeps_the_reservation_out_of_the_refill() {
        let pool = TokenPool::new(4).unwrap();
        assert_eq!(pool.reserve(2).unwrap(), 2);
        assert_eq!(pool.reconcile().unwrap(), Some(2));
        let taken: Vec<_> = (0..2).map(|_| pool.acquire(Duration::ZERO).unwrap().expect("refilled")).collect();
        assert!(pool.acquire(Duration::ZERO).unwrap().is_none(), "the two reserved tokens are not refilled");
        drop(taken);
    }

    #[test]
    fn reconcile_restores_tokens_a_killed_holder_never_returned() {
        let pool = TokenPool::new(3).unwrap();
        // A child that took two tokens and was killed: they are gone from the pool.
        assert!(pool.imp.acquire(Duration::ZERO).unwrap().is_some());
        assert!(pool.imp.acquire(Duration::ZERO).unwrap().is_some());
        let held = pool.acquire(Duration::ZERO).unwrap().expect("one left");
        assert_eq!(pool.reconcile().unwrap(), None, "a root holds a token: nothing is touched");
        drop(held);
        assert_eq!(pool.reconcile().unwrap(), Some(1));
        let taken: Vec<_> = (0..3).map(|_| pool.acquire(Duration::ZERO).unwrap().expect("refilled")).collect();
        assert!(pool.acquire(Duration::ZERO).unwrap().is_none());
        drop(taken);
    }

    #[test]
    fn the_makeflags_name_the_pool_in_the_form_cargo_reads() {
        let pool = TokenPool::new(1).unwrap();
        let flags = pool.makeflags();
        assert!(flags.starts_with("-j --jobserver-fds="));
        assert!(pool.named_by(&flags));
        // Descriptors no process holds: on Unix the pool's own pipe may well be 3 and 4 in a test process.
        assert!(!pool.named_by("-j --jobserver-auth=999998,999999"));
    }
}
