//! Every case of `docs/contracts/managed-roots.fixtures.json` is resolved by the production `resolve_managed_roots`, so the
//! implementation and the shared fixtures cannot drift: every case must pass.

use rustright_config::managed_roots::{resolve_managed_roots, RootOptions, RootsLayout, WindowsControlDefault};
use rustright_config::Platform;
use serde_json::Value;
use std::collections::BTreeMap;

#[test]
fn every_managed_roots_case_resolves_as_the_fixtures_say() {
    let fixtures: Value = serde_json::from_str(include_str!("../../../docs/contracts/managed-roots.fixtures.json")).unwrap();
    assert_eq!(fixtures["schema"], "rustright.managed-roots.fixtures.v2");
    let cases = fixtures["cases"].as_array().unwrap();
    assert!(cases.len() >= 30, "the corpus must keep covering every platform, override and both layouts");
    let mut legacy_cases = 0;
    let mut current_cases = 0;
    for case in cases {
        let name = case["name"].as_str().unwrap();
        let input = &case["input"];
        let env: BTreeMap<String, String> = input["env"].as_object().unwrap().iter().map(|(key, value)| (key.clone(), value.as_str().unwrap().to_owned())).collect();
        let mut options = RootOptions::new(Platform::from_node(input["platform"].as_str().unwrap()), input["home"].as_str().unwrap(), env);
        options.windows_control_default = match input["windowsControlDefault"].as_str().unwrap() {
            "legacy" => WindowsControlDefault::Legacy,
            "localappdata" => WindowsControlDefault::LocalAppData,
            other => panic!("{name}: unknown windowsControlDefault {other}"),
        };
        options.layout = match input["layout"].as_str().unwrap() {
            "legacy" => {
                legacy_cases += 1;
                RootsLayout::Legacy
            }
            "rustright" => {
                current_cases += 1;
                RootsLayout::RustRight
            }
            other => panic!("{name}: unknown layout {other}"),
        };
        let roots = resolve_managed_roots(&options);
        let expected = &case["expected"];
        let got = [
            ("controlRoot", Some(roots.control_root.as_str())),
            ("dataRoot", Some(roots.data_root.as_str())),
            ("gateRoot", Some(roots.gate_root.as_str())),
            ("legacyRoot", Some(roots.legacy_root.as_str())),
            ("buildControl", Some(roots.build_control.as_str())),
            ("runtimeCurrent", Some(roots.runtime_current.as_str())),
            ("configPath", Some(roots.config_path.as_str())),
            ("socket", roots.socket.as_deref()),
            ("logs", Some(roots.logs.as_str())),
            ("agentBin", Some(roots.agent_bin.as_str())),
            ("sharedAgentBin", Some(roots.shared_agent_bin.as_str())),
            ("forwardedAgentBin", Some(roots.forwarded_agent_bin.as_str())),
            ("agentPolicy", Some(roots.agent_policy.as_str())),
            ("ownershipInstall", Some(roots.ownership_install.as_str())),
            ("signingAgent", Some(roots.signing_agent.as_str())),
        ];
        assert_eq!(expected.as_object().unwrap().len(), got.len(), "{name}: the case pins every root the contract names");
        for (field, value) in got {
            assert_eq!(value, expected[field].as_str(), "{name}: {field}");
        }
    }
    assert!(legacy_cases >= 15 && current_cases >= 15, "both layouts are pinned: {legacy_cases} legacy, {current_cases} rustright");
}

/// The layout fallback reads the file system through the injected probe: the RustRight layout when its build directory exists, the legacy one while
/// only the legacy build directory exists, and the RustRight layout on a fresh host.
#[test]
fn the_layout_follows_the_build_directory_that_exists() {
    let options = RootOptions::new(Platform::Darwin, "/Users/test", BTreeMap::new());
    let on = |present: &'static [&'static str]| rustright_config::detect_layout(&options, &|path| present.contains(&path));
    assert_eq!(on(&[]), RootsLayout::RustRight, "a fresh host starts on the new layout");
    assert_eq!(on(&["/Volumes/D/.rightkit-managed/rightkit-build-control"]), RootsLayout::Legacy, "only the old build directory exists");
    assert_eq!(on(&["/Volumes/D/.rustright/build-control"]), RootsLayout::RustRight);
    assert_eq!(on(&["/Volumes/D/.rustright/build-control", "/Volumes/D/.rightkit-managed/rightkit-build-control"]), RootsLayout::RustRight, "the new layout wins when both exist");
}
