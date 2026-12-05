//! SIGINT/SIGTERM turn into one `CANCEL` with source `CLIENT_SIGNAL`.
//!
//! Each signal is armed once. The handler records the signal and resets that
//! signal to its default disposition, so a second Ctrl-C terminates the process.
//! The handler does only
//! async-signal-safe work: an atomic store and `signal(2)`. A watcher thread does
//! the I/O.

use std::sync::atomic::{AtomicBool, AtomicI32, Ordering};
use std::sync::Arc;
use std::thread::JoinHandle;
use std::time::Duration;

static PENDING_SIGNAL: AtomicI32 = AtomicI32::new(0);

/// The name of a cancel signal.
pub fn signal_name(signal: i32) -> &'static str {
    #[cfg(unix)]
    {
        match signal {
            libc::SIGINT => "SIGINT",
            libc::SIGTERM => "SIGTERM",
            _ => "signal",
        }
    }
    #[cfg(not(unix))]
    {
        let _ = signal;
        "signal"
    }
}

#[cfg(unix)]
extern "C" fn on_cancel_signal(signal: libc::c_int) {
    PENDING_SIGNAL.store(signal, Ordering::SeqCst);
    // SAFETY: signal(2) is async-signal-safe. Resetting to SIG_DFL makes the next delivery
    // take the default action.
    unsafe {
        libc::signal(signal, libc::SIG_DFL);
    }
}

/// Arms SIGINT and SIGTERM for one cancel each. Call only after the job has been submitted,
/// so a Ctrl-C before submit keeps its default behaviour.
#[cfg(unix)]
pub fn arm_cancel_signals() {
    for signal in [libc::SIGINT, libc::SIGTERM] {
        // SAFETY: installs a handler that is async-signal-safe (see `on_cancel_signal`).
        unsafe {
            libc::signal(signal, on_cancel_signal as *const () as libc::sighandler_t);
        }
    }
}

/// Windows: CTRL-C and CTRL-BREAK cancel the job once, like SIGINT on Unix. The first one is recorded and
/// reported as handled, so the client stays alive to send the `CANCEL` and print its receipt; a second one is
/// passed on to the default handler, which ends the process (the Unix handler resets to `SIG_DFL` the same way).
#[cfg(windows)]
pub fn arm_cancel_signals() {
    windows_ctrl::arm();
}

/// Hosts with neither Unix signals nor a Windows console have no cancel wiring.
#[cfg(not(any(unix, windows)))]
pub fn arm_cancel_signals() {}

/// The Windows console control handler. `SetConsoleCtrlHandler` is declared directly (kernel32 is always
/// linked), so this needs no extra crate.
#[cfg(windows)]
mod windows_ctrl {
    use super::PENDING_SIGNAL;
    use std::sync::atomic::{AtomicBool, Ordering};

    const CTRL_C_EVENT: u32 = 0;
    const CTRL_BREAK_EVENT: u32 = 1;
    /// The value recorded for a console cancel; [`super::signal_name`] reports it as a plain `signal`.
    pub(super) const CANCEL_SIGNAL: i32 = 2;

    type HandlerRoutine = unsafe extern "system" fn(u32) -> i32;

    #[link(name = "kernel32")]
    extern "system" {
        fn SetConsoleCtrlHandler(handler: Option<HandlerRoutine>, add: i32) -> i32;
    }

    pub(super) static ARMED: AtomicBool = AtomicBool::new(false);
    pub(super) static FIRED: AtomicBool = AtomicBool::new(false);

    /// Runs on a thread the system creates. It only stores to atomics.
    pub(super) unsafe extern "system" fn on_ctrl(kind: u32) -> i32 {
        if kind != CTRL_C_EVENT && kind != CTRL_BREAK_EVENT {
            return 0;
        }
        if FIRED.swap(true, Ordering::SeqCst) {
            return 0;
        }
        PENDING_SIGNAL.store(CANCEL_SIGNAL, Ordering::SeqCst);
        1
    }

    pub(super) fn arm() {
        if ARMED.swap(true, Ordering::SeqCst) {
            return;
        }
        // SAFETY: `on_ctrl` matches the HandlerRoutine signature and does only atomic stores.
        unsafe {
            SetConsoleCtrlHandler(Some(on_ctrl), 1);
        }
    }
}

/// Runs `on_signal` once on a watcher thread after the first cancel signal arrives.
/// Dropping the watcher stops it and waits for any cancel in flight.
pub struct CancelWatcher {
    done: Arc<AtomicBool>,
    handle: Option<JoinHandle<()>>,
}

impl CancelWatcher {
    pub fn spawn<F>(on_signal: F) -> Self
    where
        F: FnOnce(i32) + Send + 'static,
    {
        let done = Arc::new(AtomicBool::new(false));
        let stop = Arc::clone(&done);
        let handle = std::thread::spawn(move || loop {
            let signal = PENDING_SIGNAL.swap(0, Ordering::SeqCst);
            if signal != 0 {
                on_signal(signal);
                return;
            }
            if stop.load(Ordering::SeqCst) {
                return;
            }
            std::thread::sleep(Duration::from_millis(10));
        });
        Self { done, handle: Some(handle) }
    }
}

impl Drop for CancelWatcher {
    fn drop(&mut self) {
        self.done.store(true, Ordering::SeqCst);
        if let Some(handle) = self.handle.take() {
            let _ = handle.join();
        }
    }
}
