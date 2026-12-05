//! The broker watchdog's service definition and lifecycle: the LaunchAgent plist and the scheduled task it is registered from (label or name, interval,
//! arguments, no visible window), and the calls the cutover and uninstall make for it. Every effect goes through a scripted runner; nothing is registered.

use rustright_config::Platform;
use rustright_core::RkResult;
use rustright_install::launchd::{plist_has_label, plist_program_arguments, render_watchdog_plist, watchdog_label, watchdog_plist_path, WatchdogPlist};
use rustright_install::runner::{CommandOutput, ScriptedRunner};
use rustright_install::task::{render_watchdog_launcher_vbs, render_watchdog_task_definition, watchdog_task_name, WatchdogTaskArgs, WSCRIPT_PATH};
use rustright_install::uninstall::{plan_uninstall, UninstallInput};
use rustright_install::watchdog::{finish_cutover, record_in_readback, start_boundary, LaunchdWatchdog, TaskWatchdog, WatchdogControl, WatchdogInstall, WATCHDOG_INTERVAL_SECS};
use std::path::Path;

fn touch(path: &Path) {
    std::fs::create_dir_all(path.parent().expect("parent")).expect("create directories");
    std::fs::write(path, b"x").expect("write file");
}

fn plist_spec<'a>(uid: Option<u32>) -> WatchdogPlist<'a> {
    WatchdogPlist {
        label: "dev.rustright.broker.watchdog",
        broker_label: "dev.rustright.broker",
        uid,
        executable: "/Users/me/Library/Application Support/RustRight/runtime/rustright-watchdog",
        endpoint: "/Users/me/Library/Application Support/RustRight/broker.sock",
        lifecycle: "/Users/me/Library/Application Support/RustRight/logs/lifecycle.ndjson",
        state: "/Users/me/Library/Application Support/RustRight/watchdog-cooldown.json",
        logs: "/Users/me/Library/Application Support/RustRight/logs",
    }
}

fn task_args<'a>() -> WatchdogTaskArgs<'a> {
    WatchdogTaskArgs {
        endpoint: r"\\.\pipe\rustright-broker",
        lifecycle: r"C:\Users\me\AppData\Local\RustRight\logs\lifecycle.ndjson",
        state: r"C:\Users\me\AppData\Local\RustRight\watchdog-cooldown.json",
        task: "RustRightBroker",
        runtime_manifest: r"D:\.rustright\runtime\runtime-manifest.json",
    }
}

fn registered_runner(registered: bool) -> ScriptedRunner {
    ScriptedRunner::new(move |program, args| {
        let query = matches!((program, args.first().copied()), ("launchctl", Some("print")) | ("schtasks", Some("/Query")));
        Ok(if query && !registered { CommandOutput::failed(1, "not found") } else { CommandOutput::ok() })
    })
}

fn mac_watchdog(root: &Path, uid: Option<u32>) -> LaunchdWatchdog {
    let plist = root.join("LaunchAgents").join("dev.rustright.broker.plist");
    LaunchdWatchdog::new("dev.rustright.broker", uid, &plist, &root.join("runtime-root"), &root.join("control"), "/tmp/broker.sock").expect("watchdog")
}

fn windows_watchdog(root: &Path) -> TaskWatchdog {
    TaskWatchdog::new("RustRightBroker", &root.join("runtime-root"), &root.join("control"), r"\\.\pipe\rustright-broker", "RustRight", r"HOST\me")
}

#[test]
fn the_plist_is_labelled_for_the_broker_plus_watchdog_and_runs_every_minute() {
    let text = render_watchdog_plist(&plist_spec(Some(501)));
    assert_eq!(watchdog_label("dev.rustright.broker"), "dev.rustright.broker.watchdog");
    assert!(plist_has_label(&text, "dev.rustright.broker.watchdog"), "{text}");
    assert_eq!(WATCHDOG_INTERVAL_SECS, 60);
    assert!(text.contains("<key>StartInterval</key>\n\t<integer>60</integer>"), "{text}");
    // One short pass per start: no keep-alive, and no run at load, so the first pass waits out the broker's first heartbeat.
    assert!(!text.contains("KeepAlive"), "{text}");
    assert!(!text.contains("RunAtLoad"), "{text}");
}

#[test]
fn the_plist_passes_the_unix_flags_from_the_brokers_own_values() {
    let text = render_watchdog_plist(&plist_spec(Some(501)));
    let arguments = plist_program_arguments(&text).expect("program arguments");
    let spec = plist_spec(Some(501));
    let expected: Vec<String> =
        [spec.executable, "--endpoint", spec.endpoint, "--lifecycle", spec.lifecycle, "--state", spec.state, "--label", "dev.rustright.broker", "--domain", "gui", "--uid", "501"]
            .iter()
            .map(|part| (*part).to_owned())
            .collect();
    assert_eq!(arguments, expected);
}

#[test]
fn without_a_uid_the_plist_names_the_system_domain() {
    let arguments = plist_program_arguments(&render_watchdog_plist(&plist_spec(None))).expect("program arguments");
    assert_eq!(&arguments[arguments.len() - 2..], ["--domain".to_owned(), "system".to_owned()]);
    assert!(!arguments.contains(&"--uid".to_owned()));
}

#[test]
fn the_plist_logs_to_the_brokers_log_directory() {
    let text = render_watchdog_plist(&plist_spec(Some(501)));
    assert!(text.contains("<string>/Users/me/Library/Application Support/RustRight/logs/watchdog.stdout.log</string>"), "{text}");
    assert!(text.contains("<string>/Users/me/Library/Application Support/RustRight/logs/watchdog.stderr.log</string>"), "{text}");
}

#[test]
fn the_plist_sits_beside_the_brokers() {
    let path = watchdog_plist_path(Path::new("/Users/me/Library/LaunchAgents/dev.rustright.broker.plist"), "dev.rustright.broker.watchdog");
    assert_eq!(path.file_name().and_then(|name| name.to_str()), Some("dev.rustright.broker.watchdog.plist"));
    assert_eq!(path.parent(), Some(Path::new("/Users/me/Library/LaunchAgents")));
}

#[test]
fn the_task_is_named_for_the_broker_task_plus_watchdog() {
    assert_eq!(watchdog_task_name("RustRightBroker"), "RustRightBrokerWatchdog");
}

#[test]
fn the_task_repeats_every_minute_with_no_end_as_the_current_user_without_a_password() {
    let xml = render_watchdog_task_definition("RustRight", r"HOST\me", r"D:\.rustright\watchdog-launch.vbs", WSCRIPT_PATH, "2026-11-04T10:02:00Z");
    assert!(xml.contains("<Interval>PT1M</Interval>"), "{xml}");
    assert!(!xml.contains("<Duration>"), "a repetition with no duration never ends: {xml}");
    assert!(!xml.contains("<EndBoundary>"), "{xml}");
    assert!(xml.contains("<StartBoundary>2026-11-04T10:02:00Z</StartBoundary>"), "{xml}");
    assert!(xml.contains("<UserId>HOST\\me</UserId>"), "{xml}");
    assert!(xml.contains("<LogonType>InteractiveToken</LogonType>"), "{xml}");
    assert!(xml.contains("<RunLevel>LeastPrivilege</RunLevel>"), "{xml}");
    assert!(!xml.contains("Password"), "no stored password: {xml}");
    // A pass that overruns its minute is not started twice.
    assert!(xml.contains("<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>"), "{xml}");
}

#[test]
fn the_task_starts_no_visible_console() {
    let xml = render_watchdog_task_definition("RustRight", r"HOST\me", r"D:\.rustright\watchdog-launch.vbs", WSCRIPT_PATH, "2026-11-04T10:02:00Z");
    // The broker task's own way: wscript in batch mode runs the launcher, which starts the watchdog with window style 0.
    assert!(xml.contains(&format!("<Command>{WSCRIPT_PATH}</Command>")), "{xml}");
    assert!(xml.contains("<Arguments>//B //NoLogo &quot;D:\\.rustright\\watchdog-launch.vbs&quot;</Arguments>"), "{xml}");
    assert!(xml.contains("<Hidden>true</Hidden>"), "{xml}");
    let launcher = render_watchdog_launcher_vbs(r"D:\.rustright\runtime\rustright-watchdog.exe", &task_args());
    assert!(launcher.contains(", 0, True)"), "window style 0, waited for: {launcher}");
}

#[test]
fn the_launcher_passes_the_windows_flags_from_the_installers_own_values() {
    let launcher = render_watchdog_launcher_vbs(r"D:\.rustright\runtime\rustright-watchdog.exe", &task_args());
    let run = launcher.lines().find(|line| line.starts_with("rc = shell.Run(")).expect("run line");
    let expected = [
        r#"""D:\.rustright\runtime\rustright-watchdog.exe"""#,
        r#"--endpoint ""\\.\pipe\rustright-broker"""#,
        r#"--lifecycle ""C:\Users\me\AppData\Local\RustRight\logs\lifecycle.ndjson"""#,
        r#"--state ""C:\Users\me\AppData\Local\RustRight\watchdog-cooldown.json"""#,
        r#"--task ""RustRightBroker"""#,
        r#"--runtime-manifest ""D:\.rustright\runtime\runtime-manifest.json"""#,
    ]
    .join(" ");
    assert_eq!(run, format!("rc = shell.Run(\"{expected}\", 0, True)"));
    assert!(launcher.ends_with("WScript.Quit rc\r\n"), "{launcher:?}");
}

#[test]
fn the_first_windows_pass_is_two_minutes_after_registration() {
    assert_eq!(start_boundary(0), "1970-01-01T00:02:00Z");
    assert_eq!(start_boundary(1_793_786_400_999), "2026-11-04T10:02:00Z");
}

#[test]
fn install_writes_the_plist_and_loads_it_from_the_file_just_written() {
    let dir = tempfile::tempdir().expect("tempdir");
    let watchdog = mac_watchdog(dir.path(), Some(501));
    touch(&watchdog.executable);
    let runner = registered_runner(false);
    assert_eq!(watchdog.install(&runner, 0).expect("install"), WatchdogInstall::Registered);
    assert_eq!(std::fs::read_to_string(&watchdog.target.plist).expect("plist"), watchdog.plist());
    let plist = watchdog.target.plist.to_string_lossy().into_owned();
    assert_eq!(
        runner.calls_to("launchctl"),
        vec![
            vec!["enable".to_owned(), "gui/501/dev.rustright.broker.watchdog".to_owned()],
            vec!["bootout".to_owned(), "gui/501".to_owned(), plist.clone()],
            vec!["bootstrap".to_owned(), "gui/501".to_owned(), plist],
        ]
    );
}

#[test]
fn install_registers_nothing_when_the_runtime_has_no_watchdog_and_drops_a_stale_definition() {
    let dir = tempfile::tempdir().expect("tempdir");
    let watchdog = mac_watchdog(dir.path(), Some(501));
    touch(&watchdog.target.plist);
    let runner = registered_runner(false);
    let outcome = watchdog.install(&runner, 0).expect("install");
    assert!(matches!(&outcome, WatchdogInstall::Skipped(reason) if reason.contains("not in the installed runtime")), "{outcome:?}");
    assert!(!watchdog.target.plist.exists(), "a definition that cannot start is removed");
    assert!(runner.calls_to("launchctl").iter().all(|call| call[0] != "bootstrap"));
}

#[test]
fn pause_stops_only_a_registered_watchdog() {
    let dir = tempfile::tempdir().expect("tempdir");
    let watchdog = mac_watchdog(dir.path(), Some(501));
    let absent = registered_runner(false);
    watchdog.pause(&absent).expect("pause");
    assert_eq!(absent.calls_to("launchctl").len(), 1, "only the registration query ran");
    let present = registered_runner(true);
    watchdog.pause(&present).expect("pause");
    let calls = present.calls_to("launchctl");
    assert_eq!(calls[1], vec!["disable".to_owned(), "gui/501/dev.rustright.broker.watchdog".to_owned()]);
    assert_eq!(calls[2][0], "bootout");
}

#[test]
fn resume_registers_again_only_when_a_definition_was_there() {
    let dir = tempfile::tempdir().expect("tempdir");
    let watchdog = mac_watchdog(dir.path(), Some(501));
    touch(&watchdog.executable);
    let runner = registered_runner(false);
    assert!(matches!(watchdog.resume(&runner, 0).expect("resume"), WatchdogInstall::Skipped(_)));
    assert!(runner.calls().is_empty());
    touch(&watchdog.target.plist);
    assert_eq!(watchdog.resume(&runner, 0).expect("resume"), WatchdogInstall::Registered);
}

#[test]
fn the_windows_install_writes_the_launcher_and_the_task_and_registers_it_from_the_xml() {
    let dir = tempfile::tempdir().expect("tempdir");
    let watchdog = windows_watchdog(dir.path());
    touch(&watchdog.executable);
    let runner = registered_runner(false);
    assert_eq!(watchdog.install(&runner, 0).expect("install"), WatchdogInstall::Registered);
    assert_eq!(std::fs::read_to_string(watchdog.launcher_path()).expect("launcher"), watchdog.launcher());
    let bytes = std::fs::read(watchdog.task_xml_path()).expect("task xml");
    assert_eq!(&bytes[..2], [0xff, 0xfe], "UTF-16LE with a byte-order mark, as schtasks /XML expects");
    let xml = watchdog.task_xml(0);
    assert!(xml.contains("<StartBoundary>1970-01-01T00:02:00Z</StartBoundary>"), "{xml}");
    assert_eq!(
        runner.calls_to("schtasks"),
        vec![vec!["/Create".to_owned(), "/TN".to_owned(), "RustRightBrokerWatchdog".to_owned(), "/XML".to_owned(), watchdog.task_xml_path().to_string_lossy().into_owned(), "/F".to_owned()]]
    );
}

#[test]
fn the_windows_pause_ends_and_disables_a_registered_task_and_never_touches_the_broker_task() {
    let dir = tempfile::tempdir().expect("tempdir");
    let watchdog = windows_watchdog(dir.path());
    let runner = registered_runner(true);
    watchdog.pause(&runner).expect("pause");
    let calls = runner.calls_to("schtasks");
    assert_eq!(calls[1], vec!["/End".to_owned(), "/TN".to_owned(), "RustRightBrokerWatchdog".to_owned()]);
    assert_eq!(calls[2], vec!["/Change".to_owned(), "/TN".to_owned(), "RustRightBrokerWatchdog".to_owned(), "/DISABLE".to_owned()]);
    assert!(calls.iter().all(|call| !call.contains(&"RustRightBroker".to_owned())));
}

#[test]
fn the_windows_remove_deletes_the_task_and_its_files() {
    let dir = tempfile::tempdir().expect("tempdir");
    let watchdog = windows_watchdog(dir.path());
    touch(&watchdog.launcher_path());
    touch(&watchdog.task_xml_path());
    let runner = registered_runner(true);
    watchdog.remove(&runner).expect("remove");
    assert!(!watchdog.launcher_path().exists() && !watchdog.task_xml_path().exists());
    assert!(runner.calls_to("schtasks").iter().any(|call| call == &vec!["/Delete".to_owned(), "/TN".to_owned(), "RustRightBrokerWatchdog".to_owned(), "/F".to_owned()]));
}

fn uninstall_plan(platform: Platform) -> RkResult<rustright_install::uninstall::UninstallPlan> {
    let (control, data, home) = (Path::new("/c/control"), Path::new("/c/data"), Path::new("/c/home"));
    let plist = Path::new("/c/home/Library/LaunchAgents/dev.rustright.broker.plist");
    let agent_bin = Path::new("/c/control/agent-bin-absent");
    plan_uninstall(&UninstallInput {
        platform,
        control_root: control,
        data_root: data,
        home,
        label: "dev.rustright.broker",
        uid: Some(501),
        plist,
        task_name: "RustRightBroker",
        agent_bin,
        remove_data: false,
        drained: true,
    })
}

#[test]
fn uninstall_removes_the_watchdog_before_the_broker_on_macos() {
    let plan = uninstall_plan(Platform::Darwin).expect("plan");
    let commands: Vec<String> = plan.service_commands.iter().map(|command| command.join(" ")).collect();
    assert!(commands[0].contains("disable gui/501/dev.rustright.broker.watchdog"), "{commands:?}");
    assert!(commands[1].starts_with("launchctl bootout gui/501") && commands[1].ends_with("dev.rustright.broker.watchdog.plist"), "{commands:?}");
    assert!(plan.definition_files.iter().any(|path| path.ends_with("dev.rustright.broker.watchdog.plist")));
}

#[test]
fn uninstall_removes_both_alternating_entries_and_both_watchdogs_on_macos_watchdogs_first() {
    let plan = uninstall_plan(Platform::Darwin).expect("plan");
    let commands: Vec<String> = plan.service_commands.iter().map(|command| command.join(" ")).collect();
    assert_eq!(commands.len(), 8, "{commands:?}");
    // Every watchdog before any broker, so none restarts a broker the uninstall is stopping.
    assert_eq!(commands[0], "launchctl disable gui/501/dev.rustright.broker.watchdog");
    assert_eq!(commands[2], "launchctl disable gui/501/dev.rustright.broker.b.watchdog");
    assert!(commands[3].starts_with("launchctl bootout gui/501") && commands[3].ends_with("dev.rustright.broker.b.watchdog.plist"), "{commands:?}");
    assert_eq!(commands[4], "launchctl disable gui/501/dev.rustright.broker");
    assert_eq!(commands[6], "launchctl disable gui/501/dev.rustright.broker.b");
    assert!(commands[7].starts_with("launchctl bootout gui/501") && commands[7].ends_with("dev.rustright.broker.b.plist"), "{commands:?}");
    for definition in ["dev.rustright.broker.plist", "dev.rustright.broker.b.plist", "dev.rustright.broker.watchdog.plist", "dev.rustright.broker.b.watchdog.plist", "watchdog-cooldown.json"] {
        assert!(plan.definition_files.iter().any(|path| path.ends_with(definition)), "{definition}: {:?}", plan.definition_files);
    }
}

#[test]
fn uninstall_removes_the_watchdog_tasks_before_the_broker_tasks_on_windows() {
    let plan = uninstall_plan(Platform::Windows).expect("plan");
    let commands: Vec<String> = plan.service_commands.iter().map(|command| command.join(" ")).collect();
    assert_eq!(
        commands,
        [
            "schtasks /End /TN RustRightBrokerWatchdog",
            "schtasks /Delete /TN RustRightBrokerWatchdog /F",
            "schtasks /End /TN RustRightBrokerBWatchdog",
            "schtasks /Delete /TN RustRightBrokerBWatchdog /F",
            "schtasks /End /TN RustRightBroker",
            "schtasks /Delete /TN RustRightBroker /F",
            "schtasks /End /TN RustRightBrokerB",
            "schtasks /Delete /TN RustRightBrokerB /F",
        ]
    );
    for file in ["watchdog-launch.vbs", "rustright-watchdog-task.xml", "watchdog-cooldown.json"] {
        assert!(plan.definition_files.iter().any(|path| path.ends_with(file)), "{file}: {:?}", plan.definition_files);
    }
}

#[test]
fn naming_the_second_entry_plans_the_same_removal() {
    let (control, data, home) = (Path::new("/c/control"), Path::new("/c/data"), Path::new("/c/home"));
    let agent_bin = Path::new("/c/control/agent-bin-absent");
    let plan = |label: &str, plist: &str, task: &str, platform| {
        plan_uninstall(&UninstallInput {
            platform,
            control_root: control,
            data_root: data,
            home,
            label,
            uid: Some(501),
            plist: Path::new(plist),
            task_name: task,
            agent_bin,
            remove_data: false,
            drained: true,
        })
        .expect("plan")
    };
    let first = plan("dev.rustright.broker", "/c/home/Library/LaunchAgents/dev.rustright.broker.plist", "RustRightBroker", Platform::Darwin);
    let second = plan("dev.rustright.broker.b", "/c/home/Library/LaunchAgents/dev.rustright.broker.b.plist", "RustRightBrokerB", Platform::Darwin);
    // Separators aside (a plist derived for the other entry is joined with the host's separator when this runs on Windows), both plans are one.
    let unified = |commands: &Vec<Vec<String>>| commands.iter().map(|c| c.iter().map(|a| a.replace('\\', "/")).collect::<Vec<_>>()).collect::<Vec<_>>();
    assert_eq!(unified(&first.service_commands), unified(&second.service_commands));
    let files = |plan: &rustright_install::uninstall::UninstallPlan| {
        let mut files: Vec<String> = plan.definition_files.iter().map(|f| f.to_string_lossy().replace('\\', "/")).collect();
        files.sort();
        files
    };
    assert_eq!(files(&first), files(&second));
    let windows_second = plan("dev.rustright.broker", "", "RustRightBrokerB", Platform::Windows);
    assert_eq!(windows_second.service_commands, uninstall_plan(Platform::Windows).expect("plan").service_commands);
}

#[test]
fn a_committed_cutover_records_the_watchdog_in_the_install_readback() {
    let dir = tempfile::tempdir().expect("tempdir");
    let control = dir.path().join("control");
    std::fs::create_dir_all(&control).expect("control root");
    std::fs::write(control.join("install-readback.json"), "{\"schema\":\"rustright.install-readback.v1\",\"version\":\"1\"}\n").expect("readback");
    let watchdog = mac_watchdog(dir.path(), Some(501));
    touch(&watchdog.executable);
    let runner = registered_runner(true);
    let note = finish_cutover(&watchdog, &runner, &control, true, 0).expect("note");
    assert!(note.contains("dev.rustright.broker.watchdog registered"), "{note}");
    let body: serde_json::Value = serde_json::from_str(&std::fs::read_to_string(control.join("install-readback.json")).expect("read")).expect("json");
    assert_eq!(body["version"], "1", "the other fields are kept");
    assert_eq!(body["watchdog"]["registered"], true);
    assert_eq!(body["watchdog"]["name"], "dev.rustright.broker.watchdog");
    assert_eq!(body["watchdog"]["intervalSecs"], 60);
}

#[test]
fn a_runtime_without_a_watchdog_is_reported_not_registered() {
    let dir = tempfile::tempdir().expect("tempdir");
    let control = dir.path().join("control");
    std::fs::create_dir_all(&control).expect("control root");
    std::fs::write(control.join("install-readback.json"), "{\"schema\":\"rustright.install-readback.v1\"}\n").expect("readback");
    let watchdog = windows_watchdog(dir.path());
    let runner = registered_runner(false);
    let note = finish_cutover(&watchdog, &runner, &control, true, 0).expect("note");
    assert!(note.contains("RustRightBrokerWatchdog not registered"), "{note}");
    let body: serde_json::Value = serde_json::from_str(&std::fs::read_to_string(control.join("install-readback.json")).expect("read")).expect("json");
    assert_eq!(body["watchdog"]["registered"], false);
}

#[test]
fn a_cutover_that_did_not_commit_leaves_the_readback_alone_and_says_nothing_when_nothing_was_registered() {
    let dir = tempfile::tempdir().expect("tempdir");
    let control = dir.path().join("control");
    std::fs::create_dir_all(&control).expect("control root");
    std::fs::write(control.join("install-readback.json"), "{\"schema\":\"rustright.install-readback.v1\"}\n").expect("readback");
    let watchdog = windows_watchdog(dir.path());
    let runner = registered_runner(false);
    assert_eq!(finish_cutover(&watchdog, &runner, &control, false, 0), None);
    let body: serde_json::Value = serde_json::from_str(&std::fs::read_to_string(control.join("install-readback.json")).expect("read")).expect("json");
    assert!(body.get("watchdog").is_none());
}

#[test]
fn a_control_root_with_no_readback_has_nothing_to_record_in() {
    let dir = tempfile::tempdir().expect("tempdir");
    record_in_readback(dir.path(), &serde_json::json!({"registered": true})).expect("no readback is not an error");
    assert!(!dir.path().join("install-readback.json").exists());
}
