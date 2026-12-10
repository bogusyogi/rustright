# The app standard

What an app does so that the gate gives it its three results (`DECISIONS.md`
G13): less compile time, no compile spent finding what a check can find, and
the most work at once inside the machine's limit. Apps are fitted to the gate,
not the gate to apps (G14). An app that breaks a rule still builds through the
gate; it loses what the rule is worth, and the fix is in the app.

Each rule says what breaking it costs. Where the cost was measured, the number
is from the race on the qualification app (`bench/`), the app being built with
the rule broken and nothing else changed. "Seconds" are for the whole request
through `gate ci` on a two-core Linux machine; the full tables are in
`QUALIFICATION-CLAUDE.md`.

The qualification app follows every rule here, and is the example to copy:
`bench/qualapp.py` writes it, its step list included.

**The check.** `standard/check.py` reads an app's committed files and names
each rule here it breaks (S1, S2, S4, P1, P2, P3, P5, B1, R1), without
compiling. An app keeps a copy and runs it as a check in its step list, so
Class A refuses a commit that breaks the standard before anything compiles;
the qualification app does (`gate-standard/check.py`). Where a machine pins
the standard check as its floor (`ARCHITECTURE.md`, "Step lists"; Rev 5, F3),
the list names it as `{"id": "standard", "standard": true}` instead, and the
gate runs the pinned check over the whole commit; S1 does not apply to that
entry. The race pins this check that way.
`standard/test_check.py` holds that it passes that app and names each rule
broken. T1 and R2 are for review.

## 1. The step list (`gate.json` in the commit, G10)

**S1. Every check, workspace and setup step declares `reads`: the folders and
files it reads, and nothing wider. Never `"."`.**
A step is reused only while nothing it reads changes. With `reads: ["."]` a
commit that changes only documents ran every step of every workspace again:
2.3 s against 0.06 s. Every other request took 1 to 1.7 s longer. A shared
library folder another workspace uses by path is named in that workspace's
`reads` too.

**S2. A setup step declares `reads` and `outputs`.** A setup step with no
`reads` is keyed on the whole repository (the gate fails closed), so it runs on
every commit, rewrites its output, and the crate that embeds that output
recompiles. Its `outputs` (for example `dist`) are kept when the gate's copy
moves to another commit.

**S3. A Tauri app, or any app whose Rust crate sits below the folder its
frontend is built in: the workspace's `dir` is the frontend's folder, and each
Cargo command names `--manifest-path src-tauri/Cargo.toml`.** The setup
step's outputs are then inside the workspace's folder, as the gate requires.
On the qualification app (`desk/`): an edit to the frontend ran its setup
step and rebuilt the crate in 2.2 s, against 2.8 s under plain Cargo; a commit
that touches nothing it reads runs nothing.

**S4. Every compile is `--release --locked`.** Release only (D7). The gate
refuses any other profile.

**S5. Steps in this order and shape:**

```json
"b":     ["cargo clippy --workspace --locked --release --all-targets -- -D warnings",
          "cargo test --workspace --locked --release --no-run"],
"build": ["cargo build --workspace --locked --release"],
"tests": ["cargo test --workspace --locked --release --no-fail-fast --lib --bins --tests"]
```

The test step runs what `b` compiled and compiles nothing (D3, G11). Leave out
`--lib` in a workspace with no library. Doctests compile, so `cargo test --doc`
is a `b` step if the app has any.

**S6. A variable a build reads is named in the step list's `env`.** A step is
given the machine's own variables (paths, home, proxy, certificates) and the
ones named there, and nothing else from the shell that asked. Two machines and
a CI runner then build the same thing.

## 2. Cargo settings

**P1. Cargo's default release profile, in every workspace of every app: no
`[profile.release]` table** (the owner's choice of 10 December, orthic #32).
Measured on the qualification app, any LTO made a cold build 1.4 to 2 times
as long and an edit 5 to 8 times (`QUALIFICATION-CLAUDE.md`). And the gate
gives a build folder that has compiled nothing the registry crates other
build folders hold (`ARCHITECTURE.md`, "Compiled once for the machine"): a
crate built under another profile is another unit, compiled again. A second
workspace with a release profile of its own (only `codegen-units` differed)
made the first build take 109.1 s against 95.9 s.

**P2. One toolchain for every app on a machine, pinned in
`rust-toolchain.toml`.** Units built by another compiler are not used either.

**P3. Dependencies come from crates.io or a git repository, through
`Cargo.lock`, and are not vendored into the repository.** Cargo compiles a
crate again when the path to its source differs, and each workspace's copy of
the commit is at a path of its own, so a crate vendored inside the repository
is compiled once for each workspace.

**P4. Crates several workspaces use ask for the same features where they
can.** A dependency built with other features is another unit.

**P5. No `[profile.dev]`, `[profile.test]` or custom profiles** (D7).

## 3. Build scripts

**B1. A build script does not watch the commit or the git folder, and does not
embed a commit.** No `rerun-if-changed` on `.git` or anything in it, no
`git rev-parse` or `git describe`, no reading `GATE_COMMIT`. The crate and
everything built from it recompiles on every commit, under the gate as under
plain Cargo. A version comes from `Cargo.toml`; a binary is tied to its commit
by the gate's job result, which names the commit.

**B2. A build script watches only files of its own package and writes only
into `OUT_DIR`.** A file generated into the source changes the commit, and the
step fails for editing it.

## 4. Tests

**T1. A test writes scratch files under `CARGO_TARGET_TMPDIR` or a temporary
folder, never elsewhere in the build folder or the repository.**

## 5. The repository

**R1. `Cargo.lock` is committed for every workspace**, and the lock check
(`cargo metadata --locked --offline --no-deps`) is a check in the step list.

**R2. What a check can find is found by a check** (G13, D1): `cargo fmt
--check` and the lint and audit rules the app needs run as checks, before any
compile.
