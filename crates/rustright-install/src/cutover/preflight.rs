//! Everything a cutover checks before it stops anything: the config gate, the pinned tools, the candidate state, the cutover inputs.

use super::*;

/// The explicit release migrations this installer names for a cutover's config change, beyond what `rustright_config::config` already declares
/// (`NAMED_MIGRATIONS`, `REMOVED_KEYS`, `RENAMED_KEYS`, `RELEASE_ADDITIONS`, retired defaults): the candidate never names its own change.
/// Release migrations are added per release and removed once applied on every host: an applied one pre-authorizes its keys for every later
/// cutover. Kept until both hosts are confirmed: `cheap-pool` is not applied on the Dell's live config (`analysisConcurrency` 2 there on 2026-11-30, which queued every check and clippy two at a time; the copy's config sets 10), and the Mac's state of the
/// swift and deletion-hold migrations is not confirmed.
const RELEASE_MIGRATIONS: &[ReleaseMigration<'static>] = &[
    ReleaseMigration { id: "swift-disable-automatic-resolution", keys: &["adapters.rightkit-swift.flags"] },
    ReleaseMigration { id: "cheap-pool", keys: &["bounds.analysisConcurrency"] },
    ReleaseMigration { id: "stop-survivors", keys: &["buildRules.stopSurvivors"] },
    ReleaseMigration { id: "release-deletion-hold", keys: &["buildRules.holdDeletions"] },
    ReleaseMigration { id: "cross-targets", keys: &["defaults.targetTriples", "defaults.crossCcDir"] },
    ReleaseMigration { id: "rust-1.99.1", keys: &["defaults.toolchain"] },
];

/// The one config gate of a cutover (RR-CONFIG `gate_config_change`), run before anything is stopped and again, with the live bytes re-read, when the
/// config is replaced in the stop window: the candidate is `--config-next`, else the live config itself (its removed and renamed keys migrated). The
/// live bytes are read exactly and only have to parse as JSON; the candidate is migrated, validated by this build's validator, and every key it changes
/// against the live config must be named by a release migration (BR3). The plan carries the typed candidate, the exact bytes to install, the exact
/// prior bytes a rollback restores, and the complete semantic diff with the prior-byte digest. `deadline_ms` is the cutover's absolute switch deadline.
pub fn gate_cutover_config(request: &CutoverRequest, now_ms: u64, deadline_ms: Option<u64>) -> RkResult<ConfigChangePlan> {
    if let Some(next) = &request.config_next {
        if next.path == request.config_path {
            return Err(RkError::new("--config-next must be a different file from --config"));
        }
    }
    let prior = std::fs::read(&request.config_path).map_err(|error| RkError::new(format!("cannot read {}: {error}", request.config_path.display())))?;
    let candidate: &[u8] = match &request.config_next {
        Some(next) => &next.bytes,
        None => &prior,
    };
    let label = request.config_next.as_ref().map(|next| format!("--config-next {}: ", next.path.display())).unwrap_or_default();
    // The trusted gate's pins change with every published @rightkit/release that `rustright-install trusted-gate` installs: `admission.trustedEntry`
    // and the `script` pin of each adapter the live config already registers. The installer names them from the live config, never from the
    // candidate; nothing else of an adapter, and no other key, is named here.
    let pin_keys: Vec<String> = std::iter::once("admission.trustedEntry".to_owned())
        .chain(
            serde_json::from_slice::<Value>(&prior)
                .ok()
                .and_then(|config| config.get("adapters").and_then(Value::as_object).map(|adapters| adapters.keys().map(|id| format!("adapters.{id}.script")).collect::<Vec<_>>()))
                .unwrap_or_default(),
        )
        .collect();
    let pin_refs: Vec<&str> = pin_keys.iter().map(String::as_str).collect();
    let mut migrations: Vec<ReleaseMigration<'_>> = RELEASE_MIGRATIONS.to_vec();
    migrations.push(ReleaseMigration { id: "trusted-gate-pins", keys: &pin_refs });
    gate_config_change(&ConfigGateInput { prior_bytes: &prior, candidate_bytes: candidate, migrations: &migrations, context: ChangeContext::Installer, now_ms, deadline_ms })
        .map_err(|refusal: ConfigRefusal| RkError::new(format!("{label}{}", refusal.message)))
}

/// The `--config-next` gate, run before anything is stopped (see [`gate_cutover_config`]): the candidate passes the new validator, and the live config
/// (which the running, older broker reads, and which the new validator may refuse) only has to parse as JSON. No key the live file states may change
/// unless a migration names it (BR3). Returns the validated candidate, which the cutover checks (data root, endpoint, fence path) in place of the
/// live config. `None` without `--config-next`.
pub fn check_config_next(request: &CutoverRequest) -> RkResult<Option<BrokerConfig>> {
    if request.config_next.is_none() {
        return Ok(None);
    }
    gate_cutover_config(request, rustright_core::SystemClock.now_ms(), None).map(|plan| Some(plan.candidate))
}

/// The key's presence marks a gate-managed host and enables RK_CARRIER_REQUIRED, so a candidate that drops `admission.trustedEntry` while the live config
/// pins one is refused before anything stops. The pin itself is not verified here: the broker no longer checks it.
pub fn preflight_trusted_entry(gated: &ConfigChangePlan) -> RkResult<()> {
    let live_pins = serde_json::from_slice::<Value>(strip_bom(&gated.prior_bytes)).is_ok_and(|live| live.pointer("/admission/trustedEntry").is_some_and(|pin| !pin.is_null()));
    if live_pins && gated.candidate.admission.trusted_entry.is_none() {
        return Err(RkError::new("the candidate config drops admission.trustedEntry, which the live config pins: that marks a gate-managed host, so the cutover was refused before anything was stopped and the live broker was left untouched"));
    }
    Ok(())
}

/// Every preflight of a cutover, in one place for the in-place and the migrating path: the `--config-next` gate, the one config gate, the pinned tools, the
/// trusted entry, the cutover inputs and the state the candidate will read. Nothing is stopped or written. `request` names the layout the live broker
/// runs from now (the legacy layout for a migrating cutover); `deps.config` is the config of that layout. Returns the config gate's plan.
pub(super) fn preflight_cutover(request: &CutoverRequest, deps: &CutoverDeps<'_>, deadline_ms: Option<u64>) -> RkResult<ConfigChangePlan> {
    check_config_next(request)?;
    // The one config gate runs up front (and again, with the live bytes re-read, after the drain): a change no migration names refuses before a drain that
    // can wait for hours, with nothing drained, fenced or stopped.
    let gated = gate_cutover_config(request, deps.clock.now_ms(), deadline_ms)?;
    // The tools the installed broker will verify first are the candidate's, checked before anything stops.
    preflight_tool_pins(&gated.candidate)?;
    preflight_trusted_entry(&gated)?;
    check_cutover_inputs(request, &deps.config)?;
    // GB-36: the exact candidate config was validated above (`check_config_next`); the state it will read is checked here, offline, before anything stops.
    preflight_candidate_state(&deps.config)?;
    Ok(gated)
}

/// What the candidate will read of the state the live broker left, checked offline before the stop (GB-36): every workspace `state.json` under the
/// candidate config's data root must be readable by this build's own state schema (the installer ships with the candidate, so its parser is the
/// candidate's). A state record that cannot be parsed, as JSON or as a state this build can read, refuses the cutover (BR1, B21: "an unparseable state
/// record" refuses before the live broker stops), naming the file; the live broker is left serving. Returns how many state files were read. Reads only.
pub fn preflight_candidate_state(config: &BrokerConfig) -> RkResult<usize> {
    let workspaces = rustright_core::layout::build_dir(Path::new(&config.broker.external_root.path)).join("ws");
    let entries = match std::fs::read_dir(&workspaces) {
        Ok(entries) => entries,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(0),
        Err(error) => return Err(RkError::new(format!("the candidate's state directory {} cannot be read ({error}); the live broker was left untouched", workspaces.display()))),
    };
    let mut read = 0usize;
    for entry in entries.flatten() {
        // Only a workspace directory holds a state record; a stray file under `ws` is not one.
        if !entry.file_type().is_ok_and(|kind| kind.is_dir()) {
            continue;
        }
        let path = entry.path().join("state.json");
        let text = match std::fs::read_to_string(&path) {
            Ok(text) => text,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => continue,
            Err(error) => return Err(RkError::new(format!("the candidate's state file {} cannot be read ({error}); the live broker was left untouched", path.display()))),
        };
        let value = serde_json::from_str::<Value>(text.trim_start_matches('\u{feff}')).map_err(|error| {
            RkError::new(format!(
                "the candidate cannot parse the existing state {} ({error}); the cutover was refused before anything was stopped and the live broker was left untouched",
                path.display()
            ))
        })?;
        serde_json::from_value::<rustright_state::State>(value).map_err(|error| {
            RkError::new(format!(
                "the candidate cannot read the existing state {} ({error}); the cutover was refused before anything was stopped and the live broker was left untouched",
                path.display()
            ))
        })?;
        read += 1;
    }
    Ok(read)
}

/// The pinned tools whose bytes no longer match: what the candidate broker's tool registry checks first at startup (each `tools[]` file's sha256 against its
/// pin). Each entry names the tool, its path and why. Empty when every pin holds.
pub fn stale_tool_pins(tools: &[rustright_config::config::Tool]) -> Vec<String> {
    let short = |digest: &str| digest[..digest.len().min(12)].to_owned();
    tools
        .iter()
        .filter_map(|tool| match std::fs::read(&tool.path) {
            Ok(bytes) if sha256_hex(&bytes) == tool.sha256 => None,
            Ok(bytes) => Some(format!("{} ({}: pinned {}, on disk {})", tool.id, tool.path, short(&tool.sha256), short(&sha256_hex(&bytes)))),
            Err(error) => Some(format!("{} ({}: {error})", tool.id, tool.path)),
        })
        .collect()
}

/// Refuses, before the live broker stops, a candidate config that pins a tool whose file changed or is gone. A broker started on it stops at its tool check
/// and never reaches READY, and the rollback restarts the prior broker on the same pins, which fails the same way (seen on the Mac on 2026-11-01: pnpm
/// updated and cmake moved after the running broker started).
pub fn preflight_tool_pins(config: &BrokerConfig) -> RkResult<()> {
    let stale = stale_tool_pins(&config.tools);
    if stale.is_empty() {
        return Ok(());
    }
    Err(RkError::new(format!(
        "the candidate config pins tools whose files changed: {}; a broker started on it never reaches READY, and a rollback could not restart the prior broker \
         either. Re-pin them (in --config-next, or the live config when there is none) and run the cutover again; the live broker was left untouched",
        stale.join("; ")
    )))
}

/// Config and plist checks that must pass before the service is touched.
fn check_candidate(request: &CutoverRequest, config: &BrokerConfig) -> RkResult<()> {
    let data = normalize(&request.data_root);
    if normalize(Path::new(&config.broker.external_root.path)) != data {
        return Err(RkError::new("config broker.externalRoot.path differs from --external-root"));
    }
    if request.platform == Platform::Windows {
        if config.windows_pipe.as_deref().unwrap_or("") != request.endpoint {
            return Err(RkError::new("config windowsPipe differs from --endpoint"));
        }
    } else {
        if config.unix_socket.as_deref() != Some(request.endpoint.as_str()) {
            return Err(RkError::new("config unixSocket differs from --endpoint"));
        }
        if !request.config_path.starts_with(&request.control_root) {
            return Err(RkError::new("cutover config must be installed under control root; run control-migration first"));
        }
    }
    let fence = config.broker.activation_fence_path.as_deref().map(Path::new).filter(|path| path.is_absolute() && path.starts_with(&request.control_root));
    if fence.is_none() {
        return Err(RkError::new("config broker.activationFencePath must be an absolute path contained by control root"));
    }
    if request.platform != Platform::Windows {
        let contents = request.plist_contents.as_deref().ok_or_else(|| RkError::new("plist contents are required"))?;
        let label = request.label.as_deref().unwrap_or_default();
        if !plist_has_label(contents, label) {
            return Err(RkError::new("plist Label differs from --label"));
        }
        let arguments = plist_program_arguments(contents)?;
        let runtime_broker = live_broker_path(&request.runtime_root, request.platform, request.broker_bundle.is_some());
        // Either already the Rust form, or a prior (Node) definition that ends in this config. The
        // cutover rewrites a prior one after it has snapshotted it.
        let rust_form = arguments.len() == 2 && Path::new(&arguments[0]) == runtime_broker && Path::new(&arguments[1]) == request.config_path;
        let prior_form = arguments.last().is_some_and(|last| Path::new(last) == request.config_path);
        if !rust_form && !prior_form {
            return Err(RkError::new("plist ProgramArguments must be the fixed runtime broker & config paths, or a prior definition that runs this config"));
        }
    }
    Ok(())
}

/// The pipe the new service listens on is fixed; anything else (a pipe name mangled in transit) would leave clients
/// unable to reach it. Checked on the request that is installed, never the old layout a migrating cutover gates.
pub fn require_windows_pipe(request: &CutoverRequest) -> RkResult<()> {
    if request.platform == Platform::Windows && request.endpoint != identity::WINDOWS_PIPE {
        return Err(RkError::new(format!("--endpoint {} is not the RustRight pipe {}", request.endpoint, identity::WINDOWS_PIPE)));
    }
    Ok(())
}

/// Bounds below which the broker is known to misbehave. A cutover refuses them rather than install a config that fails
/// builds under load; the operator raises the value (or removes it for the default) and reruns.
fn check_config_floors(config: &BrokerConfig) -> RkResult<()> {
    if let Some(timeout) = config.bounds.workspace_discovery_timeout_ms.filter(|ms| *ms < WORKSPACE_DISCOVERY_TIMEOUT_MS) {
        return Err(RkError::new(format!(
            "config bounds.workspaceDiscoveryTimeoutMs {timeout} is below {WORKSPACE_DISCOVERY_TIMEOUT_MS}; discovery times out under load (rustright#4). Raise it or remove it"
        )));
    }
    Ok(())
}

/// What the cutover does to the config in the stop window (BR3): the removed and renamed keys (`REMOVED_KEYS`,
/// `RENAMED_KEYS`) are applied, and nothing else in the file changes.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ConfigPlan {
    /// The bytes to install in place of the config, or `None` when the config is kept as it is.
    pub bytes: Option<Vec<u8>>,
    /// Each key removed or moved, with its old value. Empty when the config named none of them.
    pub changes: Vec<KeyChange>,
}

/// The config migration of this cutover, read before anything is stopped. The source is the `--config-next` candidate
/// when there is one (its replacement is always installed), else the live config (replaced only when a key changes).
/// A live config that is not JSON is left to the validation that reports it; a conflict (a key named twice, or a rename
/// whose target is already set) is an error, so the operator decides before a working broker is stopped.
pub fn config_plan(request: &CutoverRequest) -> RkResult<ConfigPlan> {
    if let Some(next) = &request.config_next {
        let (bytes, changes) = next.installed()?;
        return Ok(ConfigPlan { bytes: Some(bytes), changes });
    }
    let Ok(live) = std::fs::read(&request.config_path) else { return Ok(ConfigPlan { bytes: None, changes: Vec::new() }) };
    if serde_json::from_slice::<Value>(strip_bom(&live)).is_err() {
        return Ok(ConfigPlan { bytes: None, changes: Vec::new() });
    }
    let (bytes, changes) = migrate_key_bytes(&live)?;
    Ok(ConfigPlan { bytes: (!changes.is_empty()).then_some(bytes), changes })
}

/// The bytes without a leading byte-order mark.
fn strip_bom(bytes: &[u8]) -> &[u8] {
    bytes.strip_prefix("\u{feff}".as_bytes()).unwrap_or(bytes)
}

/// Lexical normalisation for comparing two roots that were given the same way.
pub(super) fn normalize(path: &Path) -> PathBuf {
    path.components().collect()
}

/// Every read-only gate that runs before the service is touched: approval for the exact commit
/// and binaries, a clean checkout at that commit, and the candidate's config and plist identity.
/// A dry run reports these; `run_cutover` enforces them first.
pub fn check_cutover_inputs(request: &CutoverRequest, config: &BrokerConfig) -> RkResult<ApprovalRecord> {
    let approval = check_approval(&request.control_root, &request.source_revision)?;
    require_approved_binaries(&approval, &request.broker_sha256, &request.client_sha256, request.watchdog_sha256.as_deref())?;
    require_provenance(&request.provenance, &request.source_revision)?;
    check_candidate(request, config)?;
    check_config_floors(config)?;
    config_plan(request)?;
    shim_plan(request)?;
    if !request.health_workspace.join("Cargo.toml").is_file() {
        return Err(RkError::new("health workspace Cargo.toml must be a regular file"));
    }
    Ok(approval)
}
