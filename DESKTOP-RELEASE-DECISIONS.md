# Desktop release decisions

Owner-authorized local iteration (2 January 2027) may build the committed
Gate with tools/build-local.py and a distinct development version. Verify
the source stamp, sign on each host, verify publisher and digest, drain
Gate, then use version --install-bin and check default selection. Keep the
published installation separate. Real app builds qualify this iteration.
Hosted qualification still governs public releases. No local Gate test suite.

This is the local operating contract for RustRight agents. It records required behavior. Verify implementation against real targets before claiming qualification. Owner source [OD-05, OD-10 & OD-18](https://github.com/bogusyogi/orthic/blob/9bea8ba99760b4058928c607274fd7f4c16c84aa/OWNER-DECISIONS.md#L49), [E2E standard D1–D11](https://github.com/bogusyogi/rightkit/blob/main/docs/E2E-TESTING-STANDARD.md) & [control ADR](https://github.com/bogusyogi/rightkit/blob/main/docs/design/ADR-0005-one-control-service-in-every-app.md).

For public release Gate is CI-only. Outside authorized iteration use compile-free preflight,
`gate remote` & evidence verification. Outside that exception never build, test, benchmark or replay
Gate locally. Linux builds all targets. GitHub-hosted Linux, macOS & Windows
test with fixtures. Signing uses the attested CI products.

## Gate boundary

Keep a single Go Gate. Return the selected build and its verified inputs, exact stored hashes & complete test outcomes. Reject wrong-platform, missing, failed, pending, cancelled or stale results before reuse. Keep signing, packaging, QA evidence & publication in RightKit. Never reintroduce local cryptographic Gate receipts under OD-05. Do not rebuild to support QA or upload. Preserve diagnostics for redirected profiles, SSH & unavailable storage. No manual environment workaround is a qualification result.

## QA architecture direction of 21 December 2026

Adrian set a new desktop QA architecture on 21 December 2026. The authority is RightKit [`docs/design/SUITE-QA-ARCHITECTURE.md`](https://github.com/bogusyogi/rightkit/blob/main/docs/design/SUITE-QA-ARCHITECTURE.md), recorded as the OD-10 amendment in [`OWNER-DECISIONS.md`](https://github.com/bogusyogi/orthic/blob/master/OWNER-DECISIONS.md). It takes effect per app once the HeardRight pilot validates it. Until an app migrates, the sections below still govern that app.

- Updated 2 January 2027. Gate selects one entry per desktop build. Default to the private `<app>-dev` entry. Select production with `--release`. Preserve separate artifact identities & reuse unchanged dependencies. Gate never admits, runs or judges QA.
- The shipped app carries no QA code. An agent tests the dev entry point through `right-ctl` & judges the result. The app never grades itself.
- QA & publication are independent. For a migrated app this replaces "Use the same production binary for personal use & background QA", the automatic PASS a publish needs & "Owner approval of each exact runner" below. Publication keeps Adrian's explicit approval & every signing, provenance & integrity check.
- Production signing, notarization & every upload route refuse a build that contains the QA entry point.

## Build once, test independently, publish separately

- RustRight Gate builds from the selected commit. Check repository, commit, platform, target, lockfiles, required test outcomes & artifact hashes before reuse. RightKit owns signing, packaging, installed QA & distribution. Apps consume published packages and own their journeys, state inventory & composition.
- Use the same production binary for personal use & background QA. Keep the public CLI limited to declared operations. Owner control enables headless driving without stealing focus. It grants no release authority. Linux cloud development access grants no production approval.
- Allow standalone QA, a pause for personal testing, then a separate explicit request to publish. QA alone never uploads. Keep upload free of compiles, packaging, signing & journey reruns. A requested combined operation may orchestrate these steps.
- Automatically record PASS or FAIL against exact signed installer SHA-256, app, platform & sealed outputs. Retain the runner, journey definitions, executed binaries & actual results. Reuse valid PASS indefinitely for those bytes, even across sessions, retries, later checkout changes or newly added journeys. Changed bytes need new QA even at the same version. Verify original release inputs independently. Reject a mismatched, incomplete or falsified result before any R2 or GitHub write.
- Use standard pipeline enforcement. No agent writes a PASS by hand, supplies a receipt key via environment or approves a runner by typing an owner's name. Owner approval of each exact runner is separate from unattended QA & publication. No per-release prompt. Local integrity checks alone cannot establish historical execution against a hostile same-account process with equivalent access. Keep direct provider permissions separate from this guarantee.

## Real journeys & preservation

- Exercise all applicable journeys for each new installer. Measure before optimizing. Focused development checks cannot qualify a release. Exercise success, cancellation, failure, recovery & persistence. Include HeardRight dictation through paste, audio & history, and CodeRight session workflows. Enforce EN1–EN7. Each regression test sits at the lowest layer that can reproduce the bug, with a journey when the bug depends on wiring, packaging, the OS or what the user sees (OD-44, 23 December 2026, which lifted the ban on unit tests). Preserve D9 evidence before deleting tests.
- Run on the owner's real tool & data. No fake, seeded or redirected profiles. Snapshot before the first mutation, including setup & smoke. Inventory preferences outside folders (including UserDefaults and registry when used), databases, history, files, accounts & shared helpers. Never expose private data in evidence.
- Restore every QA change and verify by reading effective state after relaunch. Cover success, failure, cancellation, timeout & crash recovery. Retain recovery material until verified. Incomplete restoration blocks PASS. Preserve unrelated concurrent work. Document each exclusion, writers, scope & reason. Require coverage-owner review on change. Refuse before mutation if an excluded store could be affected or safe restoration is impossible.
- Test the actual customer upgrade from the live installer. Verify existing choices & data after migration, first launch & restart **before QA cleanup**. Verify interrupted update & rollback leave a usable previous state. A staged payload alone cannot prove upgrade safety.
- HeardRight first, then ViewRight, on Mac & Dell. These four historical cells anchor qualification. Apply the standard to remaining owned desktop apps including RightPass & PlayRight, with per-app acceptance. Exclude third-party repositories, SellRight & WorkRight from this rollout. Legion follows its separate Go route. Preserve OD-18 sequencing.

Turn every failure into a regression assertion. Keep frozen suites immutable. Require an independent challenge of the exact integrated pair. Report unrun native cases explicitly.

## Builds on disk (22 December 2026, orthic OD-20 to OD-24)

- Gate checks and builds in the repository's own folder. It makes no copy. A run is of the files on disk, committed or not, and its results are filed under those files, so committing the same files later finds the pass. Only a package, a push and CI need the commit.
- An edit during a build does not stop it. Gate blocks no write, never undoes an edit and puts nothing in an agent's settings. The build ends, names the files that changed, exits 5 and stores no pass, so it can be used and is no release; the next build compiles what changed. Files that change before anything was compiled are checked and built as they are now, in the same place in line. `gate status --folder PATH` names the runs. See [ADR 0001](docs/adr/0001-edits-during-a-build.md).
- `gate build` and `gate ci` run only in the repository's own folder: the one of its name directly under `/Volumes/D/claude` or `D:\Claude`, or that workspace itself (Adrian, 24 December 2026: "who authorized anyone to build from scratch or anywher other than the main repo's dir"; "document it and enforce it"). A clone in scratch, a second clone beside the first, a linked folder, a repository with no origin and a worktree are refused by name, Go included. The folder is fixed in Gate: no variable, flag or setting changes it. A machine without that disk, such as a runner, has no such limit. `gate preflight` runs anywhere. Worktrees are for swarms: they edit and run `gate preflight`; the agent that merges their branch removes them.
- The compile lock is for Cargo. Preflights, tests and Go steps never wait for it, and compiles are served in the order they came.
- Preflight compiles nothing. Every lint and type check opens the build, Class B, before the build joins the line, and no app lists it (orthic OD-36, 23 December 2026). Clippy then runs for every part before any part compiles, so one build names every lint error; the first part that does not compile ends it and gives the line back. A crate must compile with its standalone features (25 December 2026). For resolver 3 workspaces with parallel tests, Gate can name compatible packages together for lint, build & test compilation when their individual production & test feature graphs match the joint resolution. Unknown or widened graphs require separate commands. Each package retains its own outputs, tests & verdict. Gate runs each `package.json`'s `lint` script, else Biome or ESLint where its settings lie beside a `package.json` that has it, and RightKit's shared rules where there is a `rightkit-lint.json`. It installs once for each lockfile first. `lint-*` ids are Gate's own.
- TypeScript type checks are found the same way: a `package.json`'s `typecheck` script, else `tsc --noEmit` where TypeScript is a dependency and a `tsconfig.json` lies beside it. A package with a `workspace:` dependency is left to its own build: a sibling has no types until it is built. Every app has the same baseline (format, lint, types, lockfile, config) with nothing of it in `.gate.toml`.
- A `[[check]]` may name one `workspace` and then runs only when that one is asked for; a name the repository does not have is refused. A check that did not pass says why in `reason`: `timed-out`, `tool-missing`, `setup-failed`, `files-changed`, or nothing when the check itself failed. A dry run that cannot read the step list ends with exit 2.
- A step the request's hour left no time to start is reported as not run, never as failed; the run is still no pass (CodeRight, 22 December 2026). A run in the line says its place again whenever it changes.
- What `build-app` or `package` would refuse is asked in preflight: the locked version, the machine's tools, signing and credentials, disk space, the app's declared checks and changed lockfiles (Adrian, 22 December 2026: "we shouldn't have to get that far to fail"). RightKit owns the check, `right-release before-compile`; Gate runs it.
- Crates of one folder with the same setup share one preparation, so the second does not rebuild the web files the first was compiled from.
- Every repository builds here, RightKit included (Adrian, 23 December 2026; orthic OD-35 as corrected). When the line is busy with app builds, an agent with RightKit work uses CI or a cloud chat on Linux, whichever is faster, and does not wait. Gate refuses nothing for it: 0.6.18 to 0.6.20 did, wrongly.
- The builds that Gate's own tests start keep the place in line of the run that tests, so they wait one turn and not one for each crate.
- Every failure gets a test at the lowest layer that reproduces it (OD-44) and a row in `src/e2e/testdata/failures.csv` that names the test.
- One build of a kind at a time: a `gate build` or `gate ci` is refused with `same-build:` when another run of the same command, queued or running, has one of its workspaces of that repository, in any folder and of any commit. The owner waits for that run or stops it with `gate cancel <run_id>`, which also stops one that waits in line. Preflights are never refused. A `gate remote` compiles nothing here and is refused only while another one of the same commit is going, so the tips of several branches go to CI side by side.
- A compile runs at normal priority. Lowered priority was tried on 22 December 2026 and removed: on the busy Dell a below-normal process had not finished `whoami` after 15 seconds, so any other load, such as another app's tests, would have stopped the compile everyone waits for.
- On the Mac and Linux, Rust and web tests run at a lower priority, so they do not fight a compile for the processor (Adrian, 23 December 2026). On Windows they run at normal priority: it gives a lower one no time while a compile wants every core, and on the busy Dell a test step of a few milliseconds was stopped at its 15 s limit (24 December 2026). Go's tests are left out: they may start builds, and what those compile would be lowered with them.
- [Rust test admission](docs/rust-test-policy.md) applies to all existing & new Rust tests before any build. Only owner-approved Rust tests are compiled after everything an app needs, one such compile at a time, at the back of the machine's line. An app's build waits for one of them at most. A compile of tests that has let others go first for 30 minutes takes its run's own place.
- A build of Go alone waits for no Rust build of its repository. Two builds of the same Go workspace wait for each other: they share its outputs folder.
- A stored compile counts only while its test programs exist; when they are gone it is compiled again.

### Local iteration telemetry

Use observed_utc and monotonic_ns within one clock_domain. A gate.wait.open
and gate.wait.close with acquired=true pair with a gate.input.observed of
input_kind lane_release by occurrence. A declared_package input uses role
for the Cargo package name and input_count for declarations in that workspace.
Use selection and workspace_count for request and effective workspace rows.
Command inputs pair by command_id and event start/end under stage_id. Count
shared commands once. Command elapsed time nests inside the logical stage.
Cargo artifact occurrences take precedence over text lines. Missing values
are unknown. A cached stage did not itself run a compiler.

### Local recovery and work budgets

A tripwire-guarded Go test or vet step receives a fresh private Cargo
intermediate directory. Its product paths stay unchanged. On failure
`cargo_recovery.status=isolated` leaves any older shared marker untouched.
Other failures request conservative recovery. Interrupted compiles still
require the shared fingerprint sweep under the sole compile lease.

Join `command_budget` to the logical step by stage_id. Its started_at is
the budget decision, role is request or workspace, reported_ms is the cap
offered to the selected handler and work_ms is request work already charged.
A delegated step can reuse a shared command. Count real process launches from
command events only. Queue credit ends at acquisition, before reaping.
The 590 second work budget and workspace caps still apply.

### Development dependency preparation

An implicit local development build prepares dependencies before the compile lane.
Stage compatible RightKit crate & npm changes and local Cargo lock drift together.
Recheck the resolved graph before replacement and again on the effective tree.
Explicit commits, CI, --release and packages must use committed inputs unchanged.
Keep existing cache keys. Record dependency_file events with path identity &
before/after hashes and dependency_change events with cause, hashed package identity,
old version (basis) & new version (step) where available. Never log raw specifiers.
