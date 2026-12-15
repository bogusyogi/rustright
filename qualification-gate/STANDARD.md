# The app standard

What an app does so that the gate gives it its three results (`DECISIONS.md`
G13): less compile time, no compile spent finding what a check can find, and
the most work at once inside the machine's limit. Apps are fitted to the gate,
not the gate to apps (G14). An app that breaks a rule still builds through the
gate; it loses what the rule is worth, and the fix is in the app.

Each rule says what breaking it costs. Where the cost was measured, the number
is from the race on the qualification app (`src/bench`), the app being built with
the rule broken and nothing else changed. "Seconds" are for the whole request
through `gate ci` on a two-core Linux machine; the full tables are in
`QUALIFICATION-CLAUDE.md`.

The qualification app follows every rule here, and is the example to copy:
`src/bench/qualapp.go` writes it, its step list included.

**The check, and how an app is kept to the standard.** `src/standard` is a
Go program, built as `gate-standard`, that reads an app's committed files and
names each rule here it breaks (S1, S2, S4, S7, W1, C1, P1, P2, P3, P5, B1,
R1), without compiling. It is the standard check a machine pins as its floor
(`ARCHITECTURE.md`, "Step lists"; Rev 5, F3): the app's list only names it,
`{"id": "standard", "standard": true}`, and the gate runs the pinned program
over the whole commit and refuses one whose SHA-256 is not the pinned one. So
no app holds the rules: there is one copy, an app cannot weaken it or fall
behind it, and a commit that breaks a rule fails Class A, which means it is
not compiled, is not given CI and cannot be released. Raising the standard is
one new version of the check and one changed pin on each machine; every app
is judged by it on its next run. It needs nothing on the machine but git: no
Python, no packages. `src/standard/main_test.go` holds that the check passes
an app laid out as the standard says and names each rule broken, and the race
(`src/bench`) takes the qualification app through it as the floor on
every run. T1 and R2 are for review. Not yet in the check: that an app's
workflow is the shared template byte for byte, and a least version of
`@rightkit/release`; both wait for RightKit to name them (`CROSS-REPO.md`).

## 1. The step list (`gate.json` in the commit, G10)

**S1. Every check, workspace and setup step declares `reads`: the folders and
files it reads, and nothing wider. Never `"."`.**
A step is reused only while nothing it reads changes. With `reads: ["."]` a
commit that changes only documents ran every step of every workspace again:
2.3 s against 0.06 s. Every other request took 1 to 1.7 s longer. A shared
library folder another workspace uses by path is named in that workspace's
`reads` too. `gate-standard` follows what a build reads (11 December, G1): the
crates of the workspace's Cargo root and its members, every crate they reach
by `path`, every file `include_str!`/`include_bytes!` names, every path a build
script watches, and a Tauri app's frontend and bundled files. Each is in the
workspace's `reads` (or made by its setup), or the step passes on stale
inputs.

**S2. A setup step declares `reads` and `outputs`.** A setup step with no
`reads` is keyed on the whole repository (the gate fails closed), so it runs on
every commit, rewrites its output, and the crate that embeds that output
recompiles. Its `outputs` (for example `dist`) are kept when the gate's copy
moves to another commit.

**S3. A Tauri app's inputs are made by its steps.** The frontend
(`frontendDist`) is a setup step's output, or committed. A sidecar
(`externalBin`) or resource the commit does not have is left out of `b` and
`build` (each command sets `TAURI_CONFIG` to clear it) and made by a `package`
step. The workspace's `dir` may be the frontend's folder, each Cargo command
naming `--manifest-path src-tauri/Cargo.toml`, or `src-tauri` itself: a setup
step's outputs may be above the workspace's folder, inside the repository
(G2, 11 December).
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
is a `b` step if the app has any. Every Rust workspace has a lint (or
`one_pass`), a `cargo test --no-run` and a tests step. An end-to-end harness
whose tests need the installed app writes `"tests": []`: compiled here, run
elsewhere, and said so; a workspace with no `tests` at all fails.

**S6. A variable a build reads is named in the step list's `env`.** A step is
given the machine's own variables (paths, home, proxy, certificates) and the
ones named there, and nothing else from the shell that asked. Two machines and
a CI runner then build the same thing. `gate-standard` reads `env!`,
`option_env!` and a build script's `env::var` for names Cargo does not set.

**S7. Nothing is compiled twice.** No `cargo check` in a workspace that runs
clippy or a build: clippy checks every crate, dependencies included, and
shares nothing with `cargo check` or with the build. No command in two
stages. Measured on the qualification app, clippy alone is 38% of a first
build (`QUALIFICATION-CLAUDE.md`, "The build chain, measured").

**S8. A workspace may lint while it compiles: `"one_pass": true`, and then no
clippy step.** The gate has Cargo compile every crate of the workspace with
clippy's own compiler, warnings refused, in every step of it. The lint is
not skipped: what clippy refuses fails the compile step. The switch is one
workspace's, so an app can turn it on one workspace at a time, and it is in
the steps' keys, so a workspace built one way is never taken for the other.
A clippy step beside it lints the same crates again and breaks S7. (The
owner, 10 December: check and compile, "one of them duplicates the other";
adopted behind a switch. Measured through the gate on the qualification
app, CI run 48671764721: the race's nine requests took 13% less time on
Windows and 21% less on macOS than with a lint step; the table is in
`QUALIFICATION-CLAUDE.md`, "One pass".)

**W1. The gate's stand-in is the only compiler wrapper.** No sccache, no
`RUSTC_WRAPPER`, no `rustc-wrapper` in the step list, in Cargo's config or in
a workflow. Cargo takes one wrapper and the gate's is it; sccache behind it
saved the least of the caches measured and is dropped (the owner, 10
December 2026).

**C1. The workflow named under `"ci"` is started only by the gate.** It is
committed, has `workflow_dispatch` as its only trigger (no push, no pull
request, no schedule), and takes the inputs the gate sends: `expected_sha`,
`expected_tree`, `request_id`. So CI runs for a commit only after Class A and
the local compile passed for it in the same gate run, and it runs the
commit's own `gate.json`: the checks that ran locally are the checks that run
in CI.

RightKit alone has an interim GC-T25 exception. Its reviewed `ci.yml` also
runs checks on pushes to `main`. The four native matrices require dispatch.
The floor verifies the workflow digest, the main ref, the package identity
and the operative GC-T25 row. Any workflow change needs review. When the
interim rule ends, remove the push trigger and this exception together.
A push never qualifies a release.

**C2. No other workflow compiles on a trigger of its own** (push, pull
request, schedule). Every compile goes through the gate.

## 2. Cargo settings

**P1. One release profile, in every workspace of every app: the Cargo root has
exactly `[profile.release]` with `strip = "symbols"`, and nothing else of its
own** (`panic = "unwind"`, Cargo's default, may stay). The owner, 11 December,
Option B: RightKit's template (orthic #35) and the 10 December ruling (orthic
#32, no table) disagreed; the table is kept and is the same everywhere, so every
build folder still compiles the same units. A workspace without it fails as one
with LTO does. Only the Cargo roots the step list's workspaces compile are held
to it: Cargo reads a profile nowhere else.
Measured on the qualification app, any LTO made a cold build 1.4 to 2 times
as long and an edit 5 to 8 times (`QUALIFICATION-CLAUDE.md`). And the gate
gives a build folder that has compiled nothing the registry crates other
build folders hold (`ARCHITECTURE.md`, "Compiled once for the machine"): a
crate built under another profile is another unit, compiled again. A second
workspace with a release profile of its own (only `codegen-units` differed)
made the first build take 109.1 s against 95.9 s.

**P2. One toolchain for every app on a machine, pinned in
`rust-toolchain.toml` to the exact release, 1.100.1, with the components
`rustfmt` and `clippy`; every such file in the repository says the same. A
repository with no Rust pins none.** Units built by another compiler are not used either.
The release is the latest, 1.100.1 on 11 December 2026. The gate reads the
build layout Cargo 1.100 introduced and the one before it, so an app still
on 1.99 builds too; a gate built before 11 December does not share
registry crates between build folders on 1.100 (`CROSS-CHECK.md`).

**P3. Dependencies come from crates.io or a git repository, through
`Cargo.lock`, and are not vendored into the repository.** Cargo compiles a
crate again when the path to its source differs, and each workspace's copy of
the commit is at a path of its own, so a crate vendored inside the repository
is compiled once for each workspace.

**P4. Crates several workspaces use ask for the same features where they
can.** A dependency built with other features is another unit. No compile uses
`--all-features`: it turns on every optional dependency, those no other
workspace asks for too (Pulse #16); name the features.

**P5. No `[profile.dev]`, `[profile.test]` or custom profiles** (D7). P1 and
P5 hold in every manifest the commit has, not only the step list's.

**P6. A committed Cargo configuration (`.cargo/config.toml`) sets no
`rustflags`, `rustdocflags` or profile.** What is compiled is the release
profile and nothing else; the machine's own configuration is in the gate's
keys (G5).

## 3. Build scripts

**B1. A build script does not watch the commit or the git folder, and does not
embed a commit.** No `rerun-if-changed` on `.git` or anything in it, no
`git rev-parse` or `git describe`, no reading `GATE_COMMIT`. The crate and
everything built from it recompiles on every commit, under the gate as under
plain Cargo. A version comes from `Cargo.toml`; a binary is tied to its commit
by the gate's job result, which names the commit.

RightKit G35 reviewed one host identity lookup in
`crates/rightkit-context-runtime/build.rs`. It requires an explicit
`RIGHTKIT_CONTEXT_ENGINE_ROOT`. Without that opt-in, it does not read Git.
Both the floor and the committed `ci/build-script-scope.json` must agree on
the exact script digest. A different script or an edited digest in the ledger
cannot grant itself this exception.

**B2. A build script watches only files of its own package and writes only
into `OUT_DIR`.** A file generated into the source changes the commit, and the
step fails for editing it. It downloads nothing, and it watches no path the
commit does not have: Cargo then runs it, and compiles the crate again, on
every build.

**B3. Production actions stay out of build commands.** A producer writes
owned outputs for a later, separately authorized handoff. The floor rejects
explicit deployment, publish, service restart and cache purge commands in
`b` and `build`, including named npm scripts and their lifecycle hooks.
The check recognizes explicit commands in a committed recipe. Opaque scripts
and external programs still require review for their actual effects.

## 4. Tests

**T1. A test writes scratch files under `CARGO_TARGET_TMPDIR` or a temporary
folder, never elsewhere in the build folder or the repository.**

## 5. The repository

**R1. `Cargo.lock` is committed for every workspace**, and the lock check
(`cargo metadata --locked --offline --format-version 1`) resolves dependencies
before compilation. Run it as a standalone check. List the lock, workspace, member and path dependency
manifests as inputs, including inherited manifests. A missing offline
dependency can also fail resolution. Read the Cargo error before diagnosing
a stale lock. `--no-deps` is for discovery only. It can succeed even if
Cargo.lock is missing or out of date.

**R3. Nothing names `target/release`.** The gate builds in its own folder; a
script finds what was built through `CARGO_TARGET_DIR` or the step's outputs.
Documents (`docs/`) and tests, where the words are a record or an assertion,
are not held to it. A fallback to the literal directory is a lookup even
when the line also mentions a target variable. G7's own diagnostic may
quote the forbidden path without exempting another lookup on the line.

**R2. What a check can find is found by a check** (G13, D1): `cargo fmt
--check` and the lint and audit rules the app needs run as checks, before any
compile.

## 6. Confirmed on the qualification app

The settings above are not a proposal: the qualification app (`src/bench`,
inside this repository) has every one of them, and each is held in one of
four ways on every run.

| Held by | Settings | Where |
|---|---|---|
| The standard's own check, pinned as the machine's floor, run by the gate in Class A before anything compiles | S1, S2, S4, S7, W1, C1, P1, P2, P3, P5, B1, R1, and that the check is named | Every race while the race was in CI (to 11 December: Windows and macOS, six green runs, the last 48689948626) and every ad hoc race since; `src/e2e/floor_test.go` holds the floor itself on every run |
| A Go test that writes the app, runs the check on it, and has the app break a rule | The app meets the standard, with a lint step and in one pass; `reads: ["."]` is refused as S1, a setup step with no `reads` as S2, a release profile of its own as P1 | `src/bench/bench_test.go`, in the gate's own build step on all three systems |
| The gate itself, whatever the app says | S4 (another profile is refused), S6 (a step gets only the declared variables), S8 (the switch is in the keys), B2 (a step that edits a committed file fails) | `src/e2e`, each with a mutation: `TestStandInAScriptCannotBuildAnotherProfile`, `TestFixesStepsDoNotInheritCompilerSettingsUnlessDeclared`, `TestStandInOnePassLintsWhileItCompiles`, `TestIntegrityABuildStepThatChangesTheCommitsFilesFails` |
| The race's times | S3 (the Tauri layout: `desk/`), S5 (the steps' order and shape), S8 (one pass), P1 and S1 (what breaking them costs) | `QUALIFICATION-CLAUDE.md` |

Left to review, because no program can see them from the committed files:
P4 (the same features across workspaces), T1 (where a test writes) and R2
(that what a check can find is a check).

HeardRight is the first real app fitted to these settings. The fitted
`gate.json` and Cargo settings exist as a patch, and the standard's check
says "app standard: met" on it. The patch is not pushed and HeardRight has
not been built through the gate: its own rules ask for the owner's express
approval for both (`CROSS-REPO.md`, A5).
