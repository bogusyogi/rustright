use std::collections::BTreeMap;

fn main() {
    // Gate-trampoline mode is decided by the executable's own directory alone and takes the raw OS arguments (rustright#215).
    {
        let environment: BTreeMap<String, String> = std::env::vars_os().map(|(key, value)| (key.to_string_lossy().into_owned(), value.to_string_lossy().into_owned())).collect();
        let raw: Vec<std::ffi::OsString> = std::env::args_os().skip(1).collect();
        if let Some(code) = rustright_cli::trampoline::run_if_selected(&environment, &raw) {
            std::process::exit(code);
        }
    }
    let mut args = std::env::args_os().map(|value| value.to_string_lossy().into_owned());
    let argv0 = args.next().unwrap_or_default();
    let rest: Vec<String> = args.collect();
    // The installer's pre-stop self-test runs the staged client with `--version`; it must answer without a broker.
    // Only for the client itself: `cargo --version` through a tool shim still goes to the broker.
    let stem = std::path::Path::new(&argv0).file_stem().map(|s| s.to_string_lossy().to_ascii_lowercase()).unwrap_or_default();
    let environment: BTreeMap<String, String> = std::env::vars_os().map(|(key, value)| (key.to_string_lossy().into_owned(), value.to_string_lossy().into_owned())).collect();
    // Unix shims exec the client as `rustright` and name the tool in RUSTRIGHT_MANAGED_AGENT_SHIM; those go to the broker too.
    // legacy RightKit spelling: removed by task L-1 (`env_var` falls back to RIGHTKIT_MANAGED_AGENT_SHIM)
    let shimmed = rustright_cli::shims::env_var(&environment, rustright_cli::cli::ENV_MANAGED_AGENT_SHIM).is_some_and(|tool| !tool.is_empty());
    if rest.len() == 1 && rest[0] == "--version" && stem == "rustright" && !shimmed {
        println!("rustright {}", env!("CARGO_PKG_VERSION"));
        return;
    }
    std::process::exit(rustright_cli::cli::run_main(&argv0, &rest, &environment));
}
