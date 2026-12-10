//! RightApp's native QA helpers. Every journey drives the installed app through the owner door of its
//! rightkit-control service (ADR-0005): eyes (DOM, accessibility, screenshot) and hands (pointer, keys) only, no
//! script and no private command. State the window cannot show is read from the app's data folder, which
//! rightkit-qa's snapshot covers and restores.
use std::ops::{Deref, DerefMut};
use std::path::PathBuf;
use std::time::{Duration, Instant};

use rightkit_qa::config::QaConfig;
use rightkit_qa::harness::{Harness, Scenario};
use rightkit_qa::owner::{ClickOpts, WaitState, WaitTarget};
use rightkit_qa::owner_launch::{OwnerLaunch, QuitReport, RunningApp};

pub use rightkit_qa::owner::{Locator, WaitSpec};

pub type Step<T> = Result<T, String>;

pub fn must<T, E: std::fmt::Display>(what: &str, result: Result<T, E>) -> Step<T> {
    result.map_err(|e| format!("{what}: {e}"))
}

pub fn check(outcome: Step<()>) {
    assert!(outcome.is_ok(), "{}", outcome.err().unwrap_or_default());
}

pub const UI: Duration = Duration::from_secs(30);

#[cfg(target_os = "macos")]
pub const PLATFORM: &str = "platform:darwin";
#[cfg(not(target_os = "macos"))]
pub const PLATFORM: &str = "platform:windows";

/// The app id the owner door reports (`rightkit_control::builder("rightapp")`).
const APP: &str = "rightapp";
const LOCK_FILE: &str = "rightapp-native-e2e.lock";
const ROOT: &str = "#root";
const POLL: u64 = 120;

pub const LEGAL_GATE: &str = "[data-testid=\"onboarding-legal\"]";
pub const LEGAL_AGREE: &str = "[data-testid=\"onboarding-legal\"] .rk-legal-gate__agree";
pub const LEGAL_INDIVIDUAL: &str =
    "input[name=\"rk-legal-gate-eligibility\"][value=\"individual\"]";
pub const LEGAL_CHECKBOX: &str = ".rk-legal-gate__checkbox-row input";
pub const SETUP_FINISH: &str = "[data-testid=\"onboarding\"] footer button:last-child";
pub const PLATFORM_TEXT: &str = "[data-testid=\"platform\"]";
pub const RUN_DOCTOR: &str = "[data-testid=\"run-doctor\"]";
pub const DOCTOR_TEXT: &str = "[data-testid=\"doctor\"]";

pub fn repo_root() -> PathBuf {
    let manifest = PathBuf::from(env!("CARGO_MANIFEST_DIR"));
    manifest
        .parent()
        .map_or(manifest.clone(), |p| p.to_path_buf())
}

fn qa_config() -> Step<QaConfig> {
    QaConfig::load(&repo_root().join("rightkit-qa.toml"))
        .map_err(|error| format!("load the QA config: {error:?}"))
}

pub fn harness() -> Step<Harness> {
    let harness = Harness::new(APP, repo_root())
        .map_err(|error| format!("the rightkit-qa harness: {error}"))?;
    let harness = if rightkit_qa::snapshot::require_armed().is_err() {
        let config = qa_config()?;
        let snapshot = config
            .require_snapshot()
            .map_err(|error| format!("the QA config declares no [snapshot]: {error}"))?;
        harness.with_snapshot(snapshot)
    } else {
        harness
    };
    Ok(harness.with_run_lock(
        std::env::temp_dir().join(LOCK_FILE),
        Duration::from_secs(60 * 60),
    ))
}

pub fn wait_until<T>(
    what: &str,
    timeout: Duration,
    mut probe: impl FnMut() -> Step<Option<T>>,
) -> Step<T> {
    let deadline = Instant::now() + timeout;
    let mut last = String::from("no reading");
    loop {
        match probe() {
            Ok(Some(value)) => return Ok(value),
            Ok(None) => {}
            Err(error) => last = error,
        }
        if Instant::now() > deadline {
            return Err(format!("{what}: timed out after {timeout:?}; last: {last}"));
        }
        rightkit_qa::util::sleep_ms(POLL);
    }
}

/// The app's private data root, `<app folder>/data` (`rightapp_protocol::app_data_root`), under the folder the
/// `[snapshot]` resolves.
pub fn data_root() -> Step<PathBuf> {
    let folder = qa_config()?
        .real_data_dir()
        .map_err(|error| format!("resolve the app's data folder: {error:?}"))?;
    let nested = folder.join("data");
    Ok(if nested.is_dir() { nested } else { folder })
}

/// The text of a file in the app's data root, or `None` when it does not exist.
pub fn data_file(name: &str) -> Step<Option<String>> {
    let path = data_root()?.join(name);
    match std::fs::read_to_string(&path) {
        Ok(text) => Ok(Some(text)),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(None),
        Err(error) => Err(format!("read {}: {error}", path.display())),
    }
}

pub struct App {
    running: RunningApp,
}

impl Deref for App {
    type Target = RunningApp;

    fn deref(&self) -> &RunningApp {
        &self.running
    }
}

impl DerefMut for App {
    fn deref_mut(&mut self) -> &mut RunningApp {
        &mut self.running
    }
}

impl App {
    /// The installed app, hidden and muted, ready once `#root` has content.
    pub fn launch(sc: &Scenario) -> Step<App> {
        let config = qa_config()?;
        let spec = OwnerLaunch::from_config(&config, sc.scratch("run"))
            .map_err(|error| format!("resolve the installed app: {error}"))?
            .hidden(true)
            .mute(true)
            .fresh_start(false)
            .ready(Locator::css("#root *"));
        let running = RunningApp::launch(spec, sc.tracker())
            .map_err(|error| format!("launch the app: {error}"))?;
        Ok(App { running })
    }

    pub fn page_text(&self) -> String {
        match self.running.dom(&Locator::css("body"), false, None) {
            Ok(reply) => reply
                .matches
                .into_iter()
                .next()
                .map_or_else(String::new, |found| found.text),
            Err(error) => format!("<page unreadable: {error}>"),
        }
    }

    pub fn text_of(&self, css: &str) -> Step<String> {
        let locator = Locator::css(css);
        self.running
            .dom(&locator, false, None)
            .map_err(|error| format!("read {}: {error}", locator.describe()))?
            .matches
            .into_iter()
            .next()
            .map(|found| found.text)
            .ok_or_else(|| format!("{} is not on the page", locator.describe()))
    }

    pub fn count(&self, css: &str) -> Step<u64> {
        let locator = Locator::css(css);
        self.running
            .dom(&locator, false, None)
            .map(|reply| reply.count)
            .map_err(|error| format!("read {}: {error}", locator.describe()))
    }

    pub fn press(&self, css: &str) -> Step<()> {
        let locator = Locator::css(css);
        self.running
            .click(&locator, &ClickOpts::default(), None)
            .map_err(|error| format!("click {}: {error}", locator.describe()))
    }

    pub fn wait_present(&self, css: &str) -> Step<()> {
        self.wait_ui(WaitSpec::new(
            WaitTarget::One(Locator::css(css)),
            WaitState::Present,
        ))
    }

    pub fn wait_state(&self, css: &str, state: WaitState) -> Step<()> {
        self.wait_ui(WaitSpec::new(WaitTarget::One(Locator::css(css)), state))
    }

    pub fn wait_ui(&self, spec: WaitSpec) -> Step<()> {
        let spec = spec.timeout(UI);
        self.running
            .wait_for(&spec, None)
            .map(|_| ())
            .map_err(|error| {
                format!(
                    "{error}; page text: {}",
                    rightkit_qa::util::tail(&self.page_text(), 600)
                )
            })
    }

    pub fn wait_root_text(&self) -> Step<()> {
        self.wait_ui(WaitSpec::text_non_empty(Locator::css(ROOT)))
    }

    fn is_checked(&self, css: &str) -> Step<bool> {
        let locator = Locator::css(css);
        let found = self
            .running
            .dom_one(&locator, None)
            .map_err(|error| format!("read {}: {error}", locator.describe()))?;
        Ok(found.state.checked == Some(true))
    }

    /// Choose the individual basis, tick the agreement and agree; returns once the gate has closed.
    pub fn accept_legal_gate(&self) -> Step<()> {
        self.wait_present(LEGAL_AGREE)?;
        for css in [LEGAL_INDIVIDUAL, LEGAL_CHECKBOX] {
            for _ in 0..5 {
                if self.is_checked(css)? {
                    break;
                }
                self.press(css)?;
            }
            self.wait_state(css, WaitState::Checked)?;
        }
        self.wait_state(LEGAL_AGREE, WaitState::Enabled)?;
        self.press(LEGAL_AGREE)?;
        wait_until("the legal gate to close", UI, || {
            Ok((self.count(LEGAL_GATE)? == 0).then_some(()))
        })
    }

    /// The first-run path: the legal gate (if shown), then setup's finish step, then the main view.
    pub fn enter_main_view(&self) -> Step<()> {
        self.wait_ui(WaitSpec::any_of(
            vec![Locator::css(LEGAL_AGREE), Locator::css(PLATFORM_TEXT)],
            WaitState::Present,
        ))?;
        if self.count(LEGAL_GATE)? > 0 {
            self.accept_legal_gate()?;
            self.wait_present(SETUP_FINISH)?;
            self.press(SETUP_FINISH)?;
        }
        self.wait_present(PLATFORM_TEXT)
    }

    pub fn assert_healthy(&self) -> Step<()> {
        let health = self
            .running
            .health(None)
            .map_err(|error| format!("owner door health: {error}"))?;
        if !health.owner_session {
            return Err("the owner door did not report an owner session".to_owned());
        }
        if health.app != APP {
            return Err(format!(
                "the owner door answers for `{}`, not `{APP}`",
                health.app
            ));
        }
        Ok(())
    }

    pub fn stop_checked(&mut self) -> Step<QuitReport> {
        let report = self
            .running
            .quit()
            .map_err(|error| format!("stop the app: {error}"))?;
        if !(report.process_gone && report.endpoint_closed) {
            return Err(format!(
                "app pid {} not fully stopped (process_gone={}, endpoint_closed={})",
                report.pid, report.process_gone, report.endpoint_closed
            ));
        }
        Ok(report)
    }
}
