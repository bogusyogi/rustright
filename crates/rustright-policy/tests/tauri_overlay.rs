//! Native Tauri bundle overlays pass the production managed-request boundary without granting Cargo/config/path redirects.

use rustright_policy::adapter::{check_argv, AdapterSpec};
use rustright_policy::error::RK_REDIRECT_REFUSED;
use rustright_policy::{normalize_managed_agent_request, BuildRequestInput};
use serde_json::{json, Value};

const HR_OVERLAY: &str = r#"{"bundle":{"createUpdaterArtifacts":false,"macOS":{"signingIdentity":"-"}}}"#;

fn workspace() -> String {
    if cfg!(windows) {
        r"C:\work\app".into()
    } else {
        "/work/app".into()
    }
}

fn input(frontend: &str, argv: &[&str]) -> BuildRequestInput {
    BuildRequestInput { frontend: frontend.into(), argv: argv.iter().map(|arg| (*arg).into()).collect(), workspace: workspace(), ..Default::default() }
}

fn assert_refused(frontend: &str, argv: &[&str]) {
    let error = normalize_managed_agent_request(input(frontend, argv)).err().unwrap_or_else(|| panic!("{frontend}: {argv:?}: expected refusal"));
    assert_eq!(error.node_code, Some(RK_REDIRECT_REFUSED), "{frontend}: {argv:?}: {error}");
}

#[test]
fn real_hr_argv_passes_normalization_and_registered_adapter_grammar_unchanged() {
    let argv = ["exec", "tauri", "build", "--target", "aarch64-apple-darwin", "--bundles", "app", "--no-sign", "--config", HR_OVERLAY, "--features", "qa-native", "--", "--locked"];
    let fixtures: Value = serde_json::from_str(include_str!("../../../docs/contracts/adapter-argv.fixtures.json")).unwrap();
    let mut spec: AdapterSpec = serde_json::from_value(fixtures["adapter"].clone()).unwrap();
    for frontend in ["adapter", "node-pnpm"] {
        let original = input(frontend, &argv);
        let normalized = normalize_managed_agent_request(original.clone()).unwrap();
        assert_eq!(normalized.argv, original.argv);
        check_argv(&spec, &normalized.argv).expect("actual registered pnpm grammar admits HR");
    }
    // An exemption never replaces the registration's target allowlist.
    spec.opaque_targets.insert("exec".into(), vec!["node".into()]);
    let normalized = normalize_managed_agent_request(input("adapter", &argv)).unwrap();
    assert!(check_argv(&spec, &normalized.argv).is_err());
}

#[test]
fn only_typed_inline_bundle_fields_are_exempt_in_build_and_bundle() {
    for frontend in ["adapter", "node-pnpm"] {
        for command in ["build", "bundle"] {
            for overlay in [
                HR_OVERLAY,
                r#"{"bundle":{"createUpdaterArtifacts":false,"windows":{"signCommand":null}}}"#,
                r#"{"bundle":{"createUpdaterArtifacts":false,"windows":{"nsis":{"installMode":"currentUser"}}}}"#,
                r#"{"bundle":{"createUpdaterArtifacts":false,"windows":{"nsis":{"installMode":"perMachine"}}}}"#,
                r#"{"bundle":{"createUpdaterArtifacts":false,"macOS":{"signingIdentity":null}}}"#,
                r#"{"bundle":{"createUpdaterArtifacts":false}}"#,
                r#"{"bundle":{"createUpdaterArtifacts":true}}"#,
            ] {
                assert!(normalize_managed_agent_request(input(frontend, &["exec", "tauri", command, "--config", overlay])).is_ok());
                let attached = format!("--config={overlay}");
                assert!(normalize_managed_agent_request(input(frontend, &["exec", "tauri", command, &attached])).is_ok());
            }
        }
    }
    assert!(normalize_managed_agent_request(input("adapter", &["exec", "tauri", "build", "--no-bundle"])).is_ok());
}

#[test]
fn malformed_paths_unknown_fields_and_duplicate_json_keys_stay_refused() {
    let overlays = [
        " {\"bundle\":{\"createUpdaterArtifacts\":false}}",
        "\t{\"bundle\":{\"createUpdaterArtifacts\":false}}",
        "\n{\"bundle\":{\"createUpdaterArtifacts\":false}}",
        "tauri.conf.json",
        "../tauri.conf.json",
        "/tmp/tauri.conf.json",
        r"C:\tmp\tauri.conf.json",
        "{",
        "null",
        "[]",
        "true",
        "{}",
        r#"{"bundle":{"createUpdaterArtifacts":false,"windows":null}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false,"windows":{"nsis":{"installMode":"both"}}}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false,"windows":{"nsis":{"installMode":"currentUser","template":"/tmp/template"}}}}"#,
        r#"{"bundle":null}"#,
        r#"{"bundle":[]}"#,
        r#"{"bundle":{"createUpdaterArtifacts":null}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":"v1Compatible"}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false,"macOS":null}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false,"macOS":{}}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false,"macOS":{"signingIdentity":42}}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false,"macOS":{"signingIdentity":"Developer ID Application: Other"}}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false,"macOS":{"signingIdentity":"-","entitlements":"/tmp/extra.plist"}}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false,"externalBin":["/tmp/tool"]}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false,"resources":["/tmp/resource"]}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false,"windows":{"signCommand":"/tmp/sign"}}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false},"build":{"targetDir":"/tmp/target"}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false},"build":{"beforeBuildCommand":"/tmp/tool"}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false},"plugins":{"shell":{}}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false},"version":"/tmp/version.txt"}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false},"bundle":{"createUpdaterArtifacts":false}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":true,"createUpdaterArtifacts":false}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false,"macOS":{"signingIdentity":"/tmp/key","signingIdentity":"-"}}}"#,
        r#"{"bundle":{"createUpdaterArtifacts":false}} trailing"#,
    ];
    for frontend in ["adapter", "node-pnpm"] {
        assert!(normalize_managed_agent_request(input(frontend, &["exec", "tauri", "build", "--config", ""])).is_err());
        for overlay in overlays {
            assert_refused(frontend, &["exec", "tauri", "build", "--config", overlay]);
        }
    }
}

#[test]
fn only_leading_native_tauri_grammar_gets_the_exemption() {
    for frontend in ["cargo", "swiftpm", "node-gyp", "cmake", "make", "raw-compiler"] {
        assert_refused(frontend, &["exec", "tauri", "build", "--config", HR_OVERLAY]);
    }
    for argv in [
        vec!["tauri", "build", "--config", HR_OVERLAY],
        vec!["run", "tauri", "build", "--config", HR_OVERLAY],
        vec!["exec", "cargo", "tauri", "build", "--config", HR_OVERLAY],
        vec!["--filter", "exec", "tauri", "build", "--config", HR_OVERLAY],
        vec!["--dir", "exec", "tauri", "build", "--config", HR_OVERLAY],
        vec!["--dir", "app", "exec", "tauri", "build", "--config", HR_OVERLAY],
        vec!["exec", "tauri", "dev", "--config", HR_OVERLAY],
        vec!["exec", "tauri", "info", "--config", HR_OVERLAY],
    ] {
        assert_refused("adapter", &argv);
        assert_refused("node-pnpm", &argv);
    }
    assert_refused("cargo", &["tauri", "build", "--config", HR_OVERLAY]);
    assert_refused("cargo", &["build", "--config", "build.target-dir='/tmp/target'"]);
}

#[test]
fn missing_duplicate_and_short_config_options_stay_refused() {
    for frontend in ["adapter", "node-pnpm"] {
        for command in ["build", "bundle"] {
            for tail in [
                vec!["--config"],
                vec!["--config="],
                vec!["--config", "--"],
                vec!["--config", HR_OVERLAY, "--config", HR_OVERLAY],
                vec!["--config", HR_OVERLAY, "--config={}"],
                vec!["-c", HR_OVERLAY],
                vec!["-c{}"],
                vec!["-c={}"],
                vec!["-vc", HR_OVERLAY],
                vec!["--config", HR_OVERLAY, "-c", HR_OVERLAY],
            ] {
                let mut argv = vec!["exec", "tauri", command];
                argv.extend(tail);
                assert_refused(frontend, &argv);
            }
        }
    }
}

#[test]
fn other_argument_environment_and_configuration_redirect_checks_remain_active() {
    for redirect in ["--target-dir=/tmp/target", "--build-dir=/tmp/build", "--cache-dir=/tmp/cache", "--temp-dir=/tmp/temp", "--toolchain=nightly", "-Zconfig=/tmp/config", "-Zbuild-std", "+nightly"] {
        assert_refused("adapter", &["exec", "tauri", "build", "--config", HR_OVERLAY, redirect]);
    }
    let tool = if cfg!(windows) { r"C:\outside\cargo.exe" } else { "/outside/cargo" };
    assert_refused("adapter", &["exec", "tauri", "build", "--config", HR_OVERLAY, tool]);
    for key in ["CARGO_HOME", "CARGO_TARGET_DIR", "RUSTC", "NPM_CONFIG_CACHE", "TMPDIR"] {
        let mut request = input("adapter", &["exec", "tauri", "build", "--config", HR_OVERLAY]);
        request.environment.push((key.into(), "/tmp/redirect".into()));
        let error = normalize_managed_agent_request(request).expect_err(key);
        assert_eq!(error.node_code, Some(RK_REDIRECT_REFUSED));
    }
    let mut request = input("adapter", &["exec", "tauri", "build", "--config", HR_OVERLAY]);
    request.configuration = Some(json!({ "build": { "target-dir": "/tmp/target" } }));
    assert!(normalize_managed_agent_request(request).is_err());
}

#[test]
fn cmake_configuration_and_nested_cargo_separator_rules_are_unchanged() {
    for frontend in ["cmake", "adapter"] {
        assert!(normalize_managed_agent_request(input(frontend, &["--build", "--config", "Debug"])).is_ok());
    }
    assert_refused("cargo", &["build", "--config", "Debug"]);
    // Outer normalization stops at the existing separator; the nested Cargo request applies Cargo's redirect refusal itself.
    let argv = ["exec", "tauri", "build", "--config", HR_OVERLAY, "--", "--config", "build.target-dir='/tmp/target'"];
    assert!(normalize_managed_agent_request(input("adapter", &argv)).is_ok());
    assert_refused("cargo", &["build", "--config", "build.target-dir='/tmp/target'"]);
    assert_refused("adapter", &["exec", "tauri", "build", "--config", "tauri.conf.json", "--", "--config", HR_OVERLAY]);
    assert!(normalize_managed_agent_request(input("cargo", &["build", "--", "--config", "literal-application-argument"])).is_ok());
}
