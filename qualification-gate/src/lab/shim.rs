// The lab's witness: a program named rustc that stands in front of the real
// compiler. It notes when each compile starts and ends, then runs the real
// compiler with the same arguments and returns its answer. The gate does not
// know it is there, and plain Cargo is run through it in the same way, so
// both are counted by the same hand.
//
// lab.conf beside this program holds two lines: the real rustc, and the log.
use std::env;
use std::fs::OpenOptions;
use std::io::Write;
use std::process::{exit, Command};
use std::time::{SystemTime, UNIX_EPOCH};

fn now() -> f64 {
    SystemTime::now().duration_since(UNIX_EPOCH).map(|d| d.as_secs_f64()).unwrap_or(0.0)
}

fn note(log: &str, line: String) {
    if let Ok(mut f) = OpenOptions::new().create(true).append(true).open(log) {
        let _ = f.write_all(line.as_bytes());
    }
}

fn main() {
    let me = env::current_exe().expect("the shim cannot find itself");
    let conf = std::fs::read_to_string(me.with_file_name("lab.conf")).expect("no lab.conf beside the shim");
    let mut lines = conf.lines();
    let real = lines.next().expect("lab.conf: no compiler").trim().to_string();
    let log = lines.next().expect("lab.conf: no log").trim().to_string();
    let args: Vec<String> = env::args().skip(1).collect();
    let (mut name, mut kind, mut test, mut source, mut unit) = (String::new(), String::new(), false, false, String::from("-"));
    let mut i = 0;
    while i < args.len() {
        match args[i].as_str() {
            "--crate-name" if i + 1 < args.len() => {
                name = args[i + 1].clone();
                i += 1;
            }
            "--crate-type" if i + 1 < args.len() => {
                kind = args[i + 1].clone();
                i += 1;
            }
            "--test" => test = true,
            a if a.starts_with("extra-filename=") => unit = a["extra-filename=".len()..].to_string(),
            a if a.ends_with(".rs") => source = true,
            _ => {}
        }
        i += 1;
    }
    // A question to the compiler (its version, what it supports) is not a compile.
    let compile = source && !name.is_empty() && name != "___";
    let pid = std::process::id();
    let lane = env::var("GATE_LANE").unwrap_or_default();
    if compile {
        let kind = if test { "test".to_string() } else if kind.is_empty() { "bin".to_string() } else { kind };
        let workspace = env::var("GATE_WORKSPACE").unwrap_or_default();
        note(&log, format!("S {} {:.6} {} {} {} {} {}\n", pid, now(), name, kind, if lane.is_empty() { "-" } else { &lane }, unit, workspace));
    }
    let code = match Command::new(&real).args(&args).status() {
        Ok(status) => status.code().unwrap_or(1),
        Err(e) => {
            eprintln!("lab shim: could not run {}: {}", real, e);
            127
        }
    };
    if compile {
        note(&log, format!("E {} {:.6} {}\n", pid, now(), code));
    }
    exit(code);
}
