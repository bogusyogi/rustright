//! Lab broker config derived from the live broker config. See docs/parity-suite.md, "Lab".
//!
//! The derived config keeps the live tools, digests, shims, external commands,
//! defaults, bounds and output policy. Every path, socket, pipe, singleton and
//! sccache gateway port is replaced with a lab-private value. The result must pass
//! [`rustright_config::validate_broker_config`], and [`derive_config`] checks that
//! before returning.

use crate::lab::{write_atomic, Lab};
use rustright_config::strip_bom;
use rustright_config::validate_broker_config;
use rustright_config::volume_discovery::{discover_managed_volume, SystemVolumes};
use rustright_config::{resolve_managed_roots, Platform, RootOptions};
use rustright_core::{RkError, RkResult};
use serde_json::{json, Value};
use std::net::TcpListener;
use std::path::{Path, PathBuf};

/// The live sccache gateway port. A lab must never use it.
pub const LIVE_GATEWAY_PORT: u16 = 4_227;

/// Volume facts for the lab data root.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct VolumeFacts {
    pub volume_id: String,
    pub capacity_bytes: u64,
}

/// Options for [`derive_config`].
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct DeriveOptions {
    /// Write the lab config with sccache disabled. No gateway is started.
    pub sccache_disabled: bool,
    /// Gateway port for managed sccache. `None` picks a free loopback port.
    pub gateway_port: Option<u16>,
    /// Volume facts for the lab data root. `None` discovers them on this host.
    pub volume: Option<VolumeFacts>,
}

/// Derives a lab broker config from `live`, the parsed live `config.json`.
///
/// Replaced: `broker.externalRoot` (path, volume identity, mounted, writable),
/// `broker.capacityBytes`, `broker.controlRoot`, `broker.stateFile`,
/// `broker.activationFencePath`, `broker.receiptsDir`, `broker.tempRoot`, `unixSocket`,
/// `windowsPipe` (a unique pipe name), and the sccache gateway port.
///
/// Dropped: `nodePath` (legacy) and `class1`, whose paths name live roots.
///
/// Fails if the live config is not an object, if the requested gateway port is
/// the live one, or if the result does not validate.
pub fn derive_config(live: &Value, lab: &Lab, opts: &DeriveOptions) -> RkResult<Value> {
    let mut config = live.as_object().cloned().ok_or_else(|| RkError::new("live broker config must be a JSON object"))?;
    config.remove("nodePath");
    config.remove("class1");

    let live_broker = config.get("broker").and_then(Value::as_object).ok_or_else(|| RkError::new("live broker config has no broker section"))?;
    let internal = live_broker.get("externalRoot").and_then(|root| root.get("internal")).and_then(Value::as_bool).unwrap_or(false);
    let state_name = file_name_of(live_broker.get("stateFile"), "state.json");
    let fence_name = file_name_of(live_broker.get("activationFencePath"), "activation-fence.json");

    let volume = match &opts.volume {
        Some(facts) => facts.clone(),
        None => discover_volume(lab)?,
    };
    let control = lab.control_root();
    let broker = json!({
        "externalRoot": {
            "path": path_string(lab.data_root())?,
            "volumeId": volume.volume_id,
            "mounted": true,
            "writable": true,
            "internal": internal,
        },
        "capacityBytes": volume.capacity_bytes,
        "controlRoot": path_string(control)?,
        "stateFile": path_string(&control.join(state_name))?,
        "activationFencePath": path_string(&control.join(fence_name))?,
        "receiptsDir": path_string(&lab.data_root().join(rustright_core::layout::BUILD_DIR).join("receipts"))?,
        // Lab temp lives under the short control root on the managed volume, with a gateway socket path that fits.
        "tempRoot": path_string(&lab_temp_root(lab))?,
    });
    config.insert("broker".into(), broker);
    config.insert("unixSocket".into(), json!(path_string(&control.join("broker.sock"))?));
    config.insert("windowsPipe".into(), json!(format!(r"\\.\pipe\rightkit-lab-{}", lab.short_id())));

    let mut sccache = config.get("sccache").and_then(Value::as_object).cloned().unwrap_or_default();
    let mut defaults = config.get("defaults").and_then(Value::as_object).cloned().unwrap_or_default();
    if opts.sccache_disabled {
        for key in ["clientSide", "lifecycleOwner", "requireOwnershipProof", "expectedVersion"] {
            sccache.remove(key);
        }
        sccache.insert("mode".into(), json!("disabled"));
        defaults.insert("cacheMode".into(), json!("disabled"));
    }
    let port = match opts.gateway_port {
        Some(port) => port,
        None => free_port()?,
    };
    if port == 0 || port == LIVE_GATEWAY_PORT {
        return Err(RkError::new(format!("lab sccache gateway port {port} is not allowed")));
    }
    sccache.insert("gatewayPort".into(), json!(port));
    config.insert("sccache".into(), Value::Object(sccache));
    config.insert("defaults".into(), Value::Object(defaults));

    let mut rules = config.get("buildRules").and_then(Value::as_object).cloned().unwrap_or_default();
    rules.insert("primaryCheckoutRoots".into(), json!([path_string(lab.src_dir())?]));
    config.insert("buildRules".into(), Value::Object(rules));
    let value = Value::Object(config);
    validate_broker_config(&value)?;
    Ok(value)
}

/// The lab's temporary root, beside the control root so it never touches the live temp root.
pub fn lab_temp_root(lab: &Lab) -> PathBuf {
    lab.control_root().join("tmp")
}

/// Validates `config` and writes it to the lab's `config.json`. Returns the path written.
pub fn write_lab_config(lab: &Lab, config: &Value) -> RkResult<PathBuf> {
    validate_broker_config(config)?;
    let mut text = serde_json::to_string_pretty(config).map_err(|error| RkError::new(format!("cannot encode lab config: {error}")))?;
    text.push('\n');
    write_atomic(lab.config_path(), text.as_bytes())?;
    Ok(lab.config_path().to_path_buf())
}

/// The live config path on this host, resolved from the managed roots (`rustright_config::resolve_managed_roots`, so `RUSTRIGHT_*` keys and the account's
/// home apply): `<control root>/config.json`. A Windows host not yet migrated to the internal-drive layout (rustright#54) still keeps its config at the
/// root of its data root, so that one is used while the control root holds none.
pub fn default_live_config() -> RkResult<PathBuf> {
    let platform = Platform::host();
    if !matches!(platform, Platform::Darwin | Platform::Windows) {
        return Err(RkError::new("no default live config on this platform"));
    }
    let roots = resolve_managed_roots(&RootOptions::from_process(platform));
    let config = PathBuf::from(&roots.config_path);
    if platform == Platform::Windows && !config.exists() {
        let unmigrated = Path::new(&roots.data_root).join("config.json");
        if unmigrated.exists() {
            return Ok(unmigrated);
        }
    }
    Ok(config)
}

/// Reads and parses a live config file, tolerating a byte-order mark.
pub fn read_live_config(path: &Path) -> RkResult<Value> {
    let text = std::fs::read_to_string(path).map_err(|error| RkError::new(format!("cannot read live config {}: {error}", path.display())))?;
    serde_json::from_str(strip_bom(&text)).map_err(|error| RkError::new(format!("live config is not JSON: {error}")))
}

/// A free loopback TCP port other than the live sccache gateway port.
pub fn free_port() -> RkResult<u16> {
    for _ in 0..16 {
        let listener = TcpListener::bind(("127.0.0.1", 0)).map_err(|error| RkError::new(format!("cannot probe a free port: {error}")))?;
        let port = listener.local_addr().map_err(|error| RkError::new(format!("cannot read probed port: {error}")))?.port();
        drop(listener);
        if port != LIVE_GATEWAY_PORT {
            return Ok(port);
        }
    }
    Err(RkError::new("no free sccache gateway port was found"))
}

fn discover_volume(lab: &Lab) -> RkResult<VolumeFacts> {
    let path = path_string(lab.data_root())?;
    let volume = discover_managed_volume(&path, lab.host().platform, &SystemVolumes)?;
    let volume_id = volume.volume_id.ok_or_else(|| RkError::new("lab data volume identity is unavailable"))?;
    Ok(VolumeFacts { volume_id, capacity_bytes: volume.capacity_bytes })
}

fn file_name_of(value: Option<&Value>, default: &str) -> String {
    value.and_then(Value::as_str).and_then(|text| Path::new(text).file_name()).and_then(|name| name.to_str()).unwrap_or(default).to_string()
}

fn path_string(path: &Path) -> RkResult<String> {
    path.to_str().map(str::to_string).ok_or_else(|| RkError::new(format!("path is not valid UTF-8: {}", path.display())))
}
