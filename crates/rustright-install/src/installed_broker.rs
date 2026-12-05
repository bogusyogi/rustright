//! The broker installed and running on this host, established from three reads that must agree (BROKER-CONTRACT GB-98): the runtime on disk (its
//! manifest, and every file the manifest names), the record the install wrote (`install-readback.json`), and the running broker's own handshake.
//! `trusted-gate promote` compares a contract-test receipt with it. Nothing is taken from an argument or from a `RUSTRIGHT_` or `RIGHTKIT_`
//! environment override: the roots are the host's own. Reads only; the one request sent is `DRAIN_STATUS`, the census the cutover's dry run asks for.

use crate::readback::{READBACK_FILE, READBACK_SCHEMA};
use crate::runtime::{read_manifest, verify_bundle};
use crate::tooling::Exit;
use crate::transport::BrokerTransport;
use rustright_config::managed_roots::{
    account_home, detect_layout, discover_broker_socket, managed_control_candidates, process_home, resolve_managed_roots, with_account_folders, with_installed_windows_roots, RootOptions,
};
use rustright_config::Platform;
use rustright_protocol::attestation::TrustPins;
use rustright_protocol::{BrokerRequest, EnvelopeRequest, INSTALLED_BROKER_PROTOCOL};
use serde_json::Value;
use std::path::{Path, PathBuf};
use std::time::Duration;

const WHO: &str = "installed-broker";

/// Where the installed broker's facts are read.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BrokerPlace {
    pub control_root: PathBuf,
    pub live_runtime: PathBuf,
    pub endpoint: String,
}

/// This host's own broker: its control root, live runtime and endpoint by the installer's defaults, with every `RUSTRIGHT_` and `RIGHTKIT_` override dropped.
pub fn host_broker_place() -> Result<BrokerPlace, String> {
    let platform = Platform::host();
    let overrides = |key: &str| key.to_ascii_uppercase().starts_with("RUSTRIGHT_") || key.to_ascii_uppercase().starts_with("RIGHTKIT_");
    let env = std::env::vars().filter(|(key, _)| !overrides(key.as_str())).collect();
    // On Windows the home and the profile folders come from the account, not from the session: an agent chat's are redirected (H4). Without the
    // account's folder there is no telling whose broker would be found, so nothing is.
    let (home, env) = if platform.is_windows() {
        let home = account_home().ok_or("Windows did not name the profile folder of this account, so its installed broker cannot be located")?;
        let env = with_account_folders(env, &home);
        (home, env)
    } else {
        (process_home(platform), env)
    };
    let mut options = RootOptions::new(platform, home, env);
    options.layout = detect_layout(&options, &|path| Path::new(path).is_dir());
    let (control_root, runtime_root) = if platform.is_windows() {
        windows_installed_roots(&options, &|path| Path::new(path).is_file())?
    } else {
        let roots = resolve_managed_roots(&options);
        (roots.control_root, roots.runtime_root)
    };
    let endpoint = discover_broker_socket(&options, &|path| Path::new(path).exists()).ok_or_else(|| format!("no broker endpoint is installed under {control_root}"))?;
    let live_runtime = rustright_service::cutover::live_runtime_dir(Path::new(&runtime_root), Path::new(&control_root));
    Ok(BrokerPlace { control_root: PathBuf::from(control_root), live_runtime, endpoint })
}

/// The control root and the runtime root of the broker installed on a Windows host: the shared rule for a host the defaults do not describe
/// (`installed_windows_roots`: the first candidate root that holds `config.json`), and a refusal when no `config.json` is found at all.
fn windows_installed_roots(options: &RootOptions, is_file: &dyn Fn(&str) -> bool) -> Result<(String, String), String> {
    let options = with_installed_windows_roots(options.clone(), is_file);
    let roots = resolve_managed_roots(&options);
    if is_file(&roots.config_path) {
        Ok((roots.control_root, roots.runtime_root))
    } else {
        Err(format!("no installed broker config.json under any of: {}", managed_control_candidates(&options).join(", ")))
    }
}

fn is_handshake(event: &Value) -> bool {
    event.get("type").and_then(Value::as_str) == Some("HANDSHAKE")
}

/// Whether the install's record and the running broker's answer both name `installed`, the broker digest of the runtime on disk.
fn agree(installed: &str, record: &Value, record_file: &Path, events: &[Value], endpoint: &str) -> Result<(), String> {
    if record["schema"].as_str() != Some(READBACK_SCHEMA) {
        return Err(format!("{} is not a {READBACK_SCHEMA}", record_file.display()));
    }
    let recorded = record["brokerDigest"].as_str().unwrap_or("none");
    if recorded != installed {
        return Err(format!("the install record {} names broker {recorded}; the runtime on disk is broker {installed}", record_file.display()));
    }
    match events.iter().find(|event| is_handshake(event)).and_then(|event| event["runtime"]["brokerDigest"].as_str()) {
        Some(live) if live == installed => Ok(()),
        Some(live) => Err(format!("the running broker is {live}; the runtime installed on disk is broker {installed}")),
        None => Err(format!("the broker at {endpoint} answered without a handshake, so which broker is running is not known")),
    }
}

/// The digest of the broker that is installed and answering at `place`, or why it cannot be established.
pub fn running_broker_digest(place: &BrokerPlace, transport: &dyn BrokerTransport) -> Result<String, String> {
    running_broker_pins(place, transport).map(|pins| pins.broker_digest)
}

/// What a verifier on this host trusts a broker-signed receipt against: the digest of the broker that is installed and answering at `place`, and the
/// host name and public key the install recorded for it (`install-readback.json`; the secret half is never read).
pub fn running_broker_pins(place: &BrokerPlace, transport: &dyn BrokerTransport) -> Result<TrustPins, String> {
    let runtime = place.live_runtime.display();
    let manifest = read_manifest(&place.live_runtime).map_err(|error| format!("the installed runtime {runtime} cannot be read: {}", error.message))?;
    verify_bundle(&place.live_runtime, &manifest).map_err(|error| format!("the installed runtime {runtime} is not what its manifest names: {}", error.message))?;
    let identity = manifest.identity().map_err(|error| format!("the installed runtime {runtime} declares no valid identity: {}", error.message))?;
    let record_file = place.control_root.join(READBACK_FILE);
    let text = std::fs::read_to_string(&record_file).map_err(|error| format!("the install record {} cannot be read: {error}", record_file.display()))?;
    let record: Value = serde_json::from_str(&text).map_err(|error| format!("the install record {} is not valid JSON: {error}", record_file.display()))?;
    let request = BrokerRequest::DrainStatus(EnvelopeRequest { protocol: INSTALLED_BROKER_PROTOCOL.to_owned(), runtime: identity.for_installed_broker() });
    let wire = serde_json::to_value(&request).map_err(|error| error.to_string())?;
    let events = transport
        .exchange(&place.endpoint, &wire, Duration::from_millis(10_000), &|events| events.iter().any(is_handshake))
        .map_err(|error| format!("no running broker answered at {}: {}", place.endpoint, error.message))?;
    agree(&identity.broker_digest, &record, &record_file, &events, &place.endpoint)?;
    let recorded = |field: &str| record[field].as_str().filter(|value| !value.is_empty()).map(str::to_owned).ok_or_else(|| format!("the install record {} names no {field}", record_file.display()));
    Ok(TrustPins { public_key: recorded("publicKey")?, key_id: recorded("keyId")?, host: recorded("host")?, broker_digest: identity.broker_digest })
}

/// `rustright-install installed-broker`: prints the broker installed and running on this host as one JSON line (`brokerDigest`, `controlRoot`,
/// `liveRuntime`, `endpoint`), established the way `trusted-gate promote` establishes it, so a caller outside the installer compares with the same
/// value. Exit 1 with the reason when the three reads do not agree or the broker does not answer. Takes no argument.
pub fn run(args: &[String]) -> Exit {
    if !args.is_empty() {
        return Exit::failed(WHO, "takes no argument: the roots are the host's own", String::new());
    }
    let found = host_broker_place().and_then(|place| running_broker_digest(&place, &crate::transport::SocketTransport).map(|digest| (place, digest)));
    match found {
        Ok((place, digest)) => {
            let printed = serde_json::json!({"brokerDigest": digest, "controlRoot": place.control_root, "liveRuntime": place.live_runtime, "endpoint": place.endpoint});
            Exit::ok(format!("{printed}\n"))
        }
        Err(why) => Exit::failed(WHO, &why, String::new()),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    /// A Windows host whose chat session redirects `USERPROFILE` and `LOCALAPPDATA` to a profile folder, as the Dell's agent chats do.
    fn redirected_windows() -> RootOptions {
        let home = r"C:\Users\adrds\ClaudeProfiles\claude-b\home";
        let env = [("LOCALAPPDATA".to_owned(), format!(r"{home}\AppData\Local"))].into_iter().collect();
        RootOptions::new(Platform::Windows, home, env)
    }

    #[test]
    fn a_windows_host_from_before_the_internal_drive_layout_is_found_on_its_data_drive() {
        // The Dell, read on 2026-11-17: the only config.json is D:\.rightkit-managed\config.json; the runtime is D:\.rustright\runtime.
        let found = windows_installed_roots(&redirected_windows(), &|path| path == r"D:\.rightkit-managed\config.json").expect("found");
        assert_eq!(found, (r"D:\.rightkit-managed".to_owned(), r"D:\.rustright".to_owned()));
    }

    #[test]
    fn a_windows_host_on_the_internal_drive_layout_keeps_the_default_runtime_root() {
        let options = redirected_windows();
        let defaults = resolve_managed_roots(&options);
        let config = format!(r"{}\config.json", defaults.control_root);
        let found = windows_installed_roots(&options, &|path| path == config).expect("found");
        assert_eq!(found, (defaults.control_root, defaults.runtime_root));
    }

    #[test]
    fn a_windows_host_with_no_broker_config_names_where_it_looked() {
        let error = windows_installed_roots(&redirected_windows(), &|_| false).expect_err("nothing installed");
        assert!(error.starts_with("no installed broker config.json under any of: ") && error.contains(r"D:\.rightkit-managed"), "{error}");
    }

    #[test]
    fn the_command_takes_no_argument() {
        let exit = run(&["--control-root".to_owned()]);
        assert_eq!((exit.code, exit.stderr.as_str()), (1, "installed-broker: takes no argument: the roots are the host's own\n"));
    }

    fn handshake(digest: &str) -> Value {
        json!({"type": "HANDSHAKE", "runtime": {"schema": "s", "version": "v", "clientDigest": "c", "brokerDigest": digest}})
    }

    #[test]
    fn the_three_reads_must_name_one_broker() {
        let file = Path::new("/control/install-readback.json");
        let record = |digest: &str| json!({"schema": READBACK_SCHEMA, "brokerDigest": digest});
        assert_eq!(agree("aa", &record("aa"), file, &[handshake("aa"), json!({"type": "DRAIN_STATUS"})], "sock"), Ok(()));
        let other_record = agree("aa", &record("bb"), file, &[handshake("aa")], "sock").expect_err("the record is of another broker");
        assert_eq!(other_record, "the install record /control/install-readback.json names broker bb; the runtime on disk is broker aa");
        let other_schema = agree("aa", &json!({"schema": "x", "brokerDigest": "aa"}), file, &[handshake("aa")], "sock").expect_err("not a readback");
        assert!(other_schema.ends_with("is not a rustright.install-readback.v1"), "{other_schema}");
        assert_eq!(agree("aa", &record("aa"), file, &[handshake("cc")], "sock").expect_err("another broker runs"), "the running broker is cc; the runtime installed on disk is broker aa");
        let silent = agree("aa", &record("aa"), file, &[json!({"type": "DRAIN_STATUS"})], "sock").expect_err("no handshake");
        assert_eq!(silent, "the broker at sock answered without a handshake, so which broker is running is not known");
    }
}
