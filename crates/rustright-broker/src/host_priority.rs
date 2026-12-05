//! The broker's own scheduling priority on Windows (D1, 2026-10-29).
//!
//! Task Scheduler starts `\RustRightBroker` at the task's priority. At the default 7 that is CPU class BelowNormal, I/O
//! priority low and memory priority 2, and every process the broker starts inherits all three: every compile and test
//! a job runs. Under load that starved timing-bound tests (timeout kills, teardown) while the same command passed over
//! ssh. The installer now registers the task at a normal priority; the broker also sets its own priorities to normal at
//! start, so a task
//! registered by an older installer, or any other launcher, cannot lower what it spawns. No job runs lowered
//! (Adrian, 2026-11-25: "nothing should drop to below normal"; BROKER-CONTRACT BR14).
//!
//! Normalizing never fails the broker. Each setting is attempted on its own; the outcome and a readback taken afterwards
//! are recorded ([`normalize_and_record`]) for health's `priority` object, and a failure becomes one
//! `BROKER_PRIORITY_NOT_NORMAL` lifecycle event once the logger exists.

use serde_json::{json, Value};
use std::sync::OnceLock;

/// `NORMAL_PRIORITY_CLASS`.
#[cfg(windows)]
const NORMAL_PRIORITY_CLASS: u32 = 0x0000_0020;
/// `ProcessIoPriority` for `NtSetInformationProcess` and `NtQueryInformationProcess`; 2 is `IoPriorityNormal`.
#[cfg(windows)]
const PROCESS_IO_PRIORITY: u32 = 33;
#[cfg(windows)]
const IO_PRIORITY_NORMAL: u32 = 2;
/// `MEMORY_PRIORITY_NORMAL`.
#[cfg(windows)]
const MEMORY_PRIORITY_NORMAL: u32 = 5;

#[cfg(windows)]
#[link(name = "ntdll")]
extern "system" {
    fn NtSetInformationProcess(process: windows_sys::Win32::Foundation::HANDLE, class: u32, information: *const core::ffi::c_void, length: u32) -> i32;
    fn NtQueryInformationProcess(process: windows_sys::Win32::Foundation::HANDLE, class: u32, information: *mut core::ffi::c_void, length: u32, returned: *mut u32) -> i32;
}

/// `Priority::cpu` where the platform has no such setting (every host but Windows). `io` and `memory` read 0 there, and
/// nothing is checked against them.
pub const NOT_APPLICABLE: &str = "not-applicable";

/// One of the three priorities the broker normalizes.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Setting {
    Cpu,
    Io,
    Memory,
}

impl Setting {
    pub const ALL: [Setting; 3] = [Setting::Cpu, Setting::Io, Setting::Memory];

    /// The name health and the event report the setting under.
    pub fn name(self) -> &'static str {
        match self {
            Setting::Cpu => "cpu",
            Setting::Io => "io",
            Setting::Memory => "memory",
        }
    }
}

/// One setting that could not be set, or that did not read back as normal. `setting` is `cpu`, `io`, `memory`, or
/// `readback` when the priorities could not be read at all.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SettingError {
    pub setting: &'static str,
    pub error: String,
}

impl SettingError {
    fn json(&self) -> Value {
        json!({ "setting": self.setting, "error": self.error })
    }
}

/// This process's priorities as the OS reports them. `cpu` is `normal`, `below-normal`, `idle`, `above-normal`,
/// `high`, `realtime` or `unknown`; `io` is the I/O priority (2 is normal) and `memory` the memory priority (5 is
/// normal). Off Windows: `cpu` is [`NOT_APPLICABLE`] and `io` and `memory` are 0.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Priority {
    pub cpu: &'static str,
    pub io: u32,
    pub memory: u32,
}

impl Priority {
    /// What each setting reads as when it is normal.
    pub const NORMAL: Priority = Priority { cpu: "normal", io: 2, memory: 5 };

    /// The settings that do not read as normal. Empty where priorities do not apply.
    fn mismatches(&self) -> Vec<SettingError> {
        if self.cpu == NOT_APPLICABLE {
            return Vec::new();
        }
        let mut out = Vec::new();
        if self.cpu != Self::NORMAL.cpu {
            out.push(SettingError { setting: "cpu", error: format!("reads back {}, expected {}", self.cpu, Self::NORMAL.cpu) });
        }
        if self.io != Self::NORMAL.io {
            out.push(SettingError { setting: "io", error: format!("reads back {}, expected {}", self.io, Self::NORMAL.io) });
        }
        if self.memory != Self::NORMAL.memory {
            out.push(SettingError { setting: "memory", error: format!("reads back {}, expected {}", self.memory, Self::NORMAL.memory) });
        }
        out
    }
}

/// The outcome of normalizing this process's priorities, with the readback taken afterwards. Health's `priority` object
/// and the `BROKER_PRIORITY_NOT_NORMAL` event are both built from it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct PriorityState {
    /// `None` when the priorities could not be read back.
    pub priority: Option<Priority>,
    /// No setting failed, and the readback is normal.
    pub normalized: bool,
    pub errors: Vec<SettingError>,
}

impl PriorityState {
    /// Combines the per-setting set failures with the readback taken after them. A setting the readback shows not
    /// normal without having failed to set is reported too; one that already failed is not repeated.
    pub fn evaluate(mut errors: Vec<SettingError>, readback: Result<Priority, String>) -> Self {
        let priority = match readback {
            Ok(priority) => {
                for mismatch in priority.mismatches() {
                    if !errors.iter().any(|error| error.setting == mismatch.setting) {
                        errors.push(mismatch);
                    }
                }
                Some(priority)
            }
            Err(error) => {
                errors.push(SettingError { setting: "readback", error });
                None
            }
        };
        Self { priority, normalized: errors.is_empty(), errors }
    }

    fn readback_json(&self) -> Value {
        match &self.priority {
            Some(priority) => json!({ "cpu": priority.cpu, "io": priority.io, "memory": priority.memory }),
            None => json!({ "cpu": "unknown", "io": null, "memory": null }),
        }
    }

    /// Health's `priority`: `{cpu, io, memory, normalized, errors: [{setting, error}]}`.
    pub fn health_json(&self) -> Value {
        let mut body = self.readback_json();
        body["normalized"] = json!(self.normalized);
        body["errors"] = Value::Array(self.errors.iter().map(SettingError::json).collect());
        body
    }

    /// The structured event for a failed normalization; `None` when it succeeded.
    pub fn failure_event(&self) -> Option<Value> {
        if self.normalized {
            return None;
        }
        Some(json!({
            "type": "BROKER_PRIORITY_NOT_NORMAL",
            "failedSettings": self.errors.iter().map(|error| error.setting).collect::<Vec<_>>(),
            "errors": self.errors.iter().map(SettingError::json).collect::<Vec<_>>(),
            "readback": self.readback_json(),
        }))
    }

    /// The errors as one line, for stderr.
    pub fn describe(&self) -> String {
        self.errors.iter().map(|error| format!("{}: {}", error.setting, error.error)).collect::<Vec<_>>().join("; ")
    }
}

/// Sets one setting to normal. Always succeeds elsewhere than Windows.
fn apply(setting: Setting) -> Result<(), String> {
    #[cfg(windows)]
    {
        use windows_sys::Win32::System::Threading::{GetCurrentProcess, ProcessMemoryPriority, SetPriorityClass, SetProcessInformation, MEMORY_PRIORITY_INFORMATION};
        // SAFETY: the pseudo handle needs no closing; every pointer refers to a live local of the stated size.
        unsafe {
            let process = GetCurrentProcess();
            match setting {
                Setting::Cpu => {
                    if SetPriorityClass(process, NORMAL_PRIORITY_CLASS) == 0 {
                        return Err(format!("SetPriorityClass failed: {}", std::io::Error::last_os_error()));
                    }
                }
                Setting::Io => {
                    let io = IO_PRIORITY_NORMAL;
                    let status = NtSetInformationProcess(process, PROCESS_IO_PRIORITY, (&io as *const u32).cast(), std::mem::size_of::<u32>() as u32);
                    if status < 0 {
                        return Err(format!("NtSetInformationProcess(ProcessIoPriority) failed: 0x{status:08x}"));
                    }
                }
                Setting::Memory => {
                    let memory = MEMORY_PRIORITY_INFORMATION { MemoryPriority: MEMORY_PRIORITY_NORMAL };
                    if SetProcessInformation(process, ProcessMemoryPriority, (&memory as *const MEMORY_PRIORITY_INFORMATION).cast(), std::mem::size_of::<MEMORY_PRIORITY_INFORMATION>() as u32) == 0 {
                        return Err(format!("SetProcessInformation(ProcessMemoryPriority) failed: {}", std::io::Error::last_os_error()));
                    }
                }
            }
        }
        Ok(())
    }
    #[cfg(not(windows))]
    {
        let _ = setting;
        Ok(())
    }
}

/// Attempts every setting through `set` and returns each failure; one failing never stops the others. `set` is
/// [`apply`] in production and a faulting wrapper in tests.
fn normalize_with(set: impl Fn(Setting) -> Result<(), String>) -> Vec<SettingError> {
    Setting::ALL.into_iter().filter_map(|setting| set(setting).err().map(|error| SettingError { setting: setting.name(), error })).collect()
}

/// Sets this process's CPU class, I/O priority and memory priority to normal. Each setting is attempted; the failures
/// are returned together, after all were tried. A no-op elsewhere (the macOS LaunchAgent is `ProcessType Standard`).
pub fn normalize_own_priority() -> std::io::Result<()> {
    let errors = normalize_with(apply);
    if errors.is_empty() {
        return Ok(());
    }
    Err(std::io::Error::other(errors.iter().map(|error| format!("{}: {}", error.setting, error.error)).collect::<Vec<_>>().join("; ")))
}

/// Reads this process's current CPU class, I/O priority and memory priority. Off Windows this is the
/// [`NOT_APPLICABLE`] shape. On Windows, any query that fails makes the whole read an error naming each failed query.
pub fn read_own_priority() -> Result<Priority, String> {
    #[cfg(windows)]
    {
        use windows_sys::Win32::System::Threading::{GetCurrentProcess, GetPriorityClass, GetProcessInformation, ProcessMemoryPriority, MEMORY_PRIORITY_INFORMATION};
        let mut failures: Vec<String> = Vec::new();
        // SAFETY: the pseudo handle needs no closing; every pointer refers to a live local of the stated size.
        let (class, io, memory) = unsafe {
            let process = GetCurrentProcess();
            let class = GetPriorityClass(process);
            if class == 0 {
                failures.push(format!("GetPriorityClass failed: {}", std::io::Error::last_os_error()));
            }
            let mut io = 0u32;
            let mut returned = 0u32;
            let status = NtQueryInformationProcess(process, PROCESS_IO_PRIORITY, (&mut io as *mut u32).cast(), std::mem::size_of::<u32>() as u32, &mut returned);
            if status < 0 {
                failures.push(format!("NtQueryInformationProcess(ProcessIoPriority) failed: 0x{status:08x}"));
            }
            let mut memory = MEMORY_PRIORITY_INFORMATION { MemoryPriority: 0 };
            if GetProcessInformation(process, ProcessMemoryPriority, (&mut memory as *mut MEMORY_PRIORITY_INFORMATION).cast(), std::mem::size_of::<MEMORY_PRIORITY_INFORMATION>() as u32) == 0 {
                failures.push(format!("GetProcessInformation(ProcessMemoryPriority) failed: {}", std::io::Error::last_os_error()));
            }
            (class, io, memory.MemoryPriority)
        };
        if !failures.is_empty() {
            return Err(failures.join("; "));
        }
        Ok(Priority { cpu: cpu_class_name(class), io, memory })
    }
    #[cfg(not(windows))]
    {
        Ok(Priority { cpu: NOT_APPLICABLE, io: 0, memory: 0 })
    }
}

/// The name of a Windows priority class.
#[cfg(windows)]
fn cpu_class_name(class: u32) -> &'static str {
    match class {
        0x0000_0020 => "normal",
        0x0000_4000 => "below-normal",
        0x0000_0040 => "idle",
        0x0000_8000 => "above-normal",
        0x0000_0080 => "high",
        0x0000_0100 => "realtime",
        _ => "unknown",
    }
}

static RECORDED: OnceLock<PriorityState> = OnceLock::new();

/// Normalizes this process's priorities once, reads them back, and records the outcome for health and the lifecycle
/// event. Later calls return the first outcome without touching the process again.
pub fn normalize_and_record() -> &'static PriorityState {
    RECORDED.get_or_init(|| {
        let errors = normalize_with(apply);
        PriorityState::evaluate(errors, read_own_priority())
    })
}

/// The outcome [`normalize_and_record`] recorded; `None` before it ran (a test, or an embedder that never calls it).
pub fn recorded() -> Option<&'static PriorityState> {
    RECORDED.get()
}
