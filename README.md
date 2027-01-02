# RustRight (`gate` 0.6.38)

Read [desktop release decisions](DESKTOP-RELEASE-DECISIONS.md) before changing qualification or reuse.


RustRight is the local build gate and compile lane for Rust, Go, and Node/Tauri repositories. It runs on your own machine. It is a single Go binary (`gate`) using only the Go standard library. It runs no daemon or resident service, and it does no signing: release signing belongs to `@rightkit/release`.

**Status: `v0.6.38`, the latest release (published 25 December 2026).**

## Install & Update (One Command)

Install or update `gate` directly from GitHub Releases (packaged via `@rightkit/release direct-release`; the installer activates the `gate` binary on the `PATH`):

**macOS (`arm64` / `x86_64`) & Linux (`x86_64` / `arm64`):**
```sh
curl -fsSL --connect-timeout 5 https://github.com/bogusyogi/rustright/releases/latest/download/install.sh | sh
```
*(Installs under `~/Library/Application Support/RustRight/release` on macOS or `~/.local/share/RustRight/release` on Linux, verifies Apple Developer ID `6KLGD3LLKF` / signed release manifest + SHA-256, and activates `~/Library/RustRight/bin/gate` on macOS or `~/.local/bin/gate` on Linux.)*

**Windows (`x86_64`, PowerShell):**
```powershell
irm https://github.com/bogusyogi/rustright/releases/latest/download/install.ps1 | iex
```
*(Verifies Microsoft Artifact Signing catalog + Authenticode signature + SHA-256, installs under `%LOCALAPPDATA%\RustRight\release`, and activates `%LOCALAPPDATA%\RustRight\bin\gate.exe`.)*

To pin a specific tag in place of `latest`:
`curl -fsSL --connect-timeout 5 https://github.com/bogusyogi/rustright/releases/download/v0.6.38/install.sh | sh -s -- --version 0.6.38 --non-interactive`

## What It Does (Four Stages)

1. **Stage 0 & 1 (`gate preflight`):** Checks the files on disk, committed or not (only a package, a push and CI need a commit), discovers workspaces natively from `Cargo.toml` and `go.mod`, reads `package.json` for pnpm steps and release apps, and applies optional `.gate.toml` overrides (`gate.json` is retired and refused). It runs `gate standard` and the compile-free checks, with a `GATE_TRIPWIRE` guard that makes any compile during preflight fail. Live RightKit checks run before a cached pass can qualify a new build.
2. **Stage 2 (`gate build`, compile lane):** Takes one account-wide lock (`compile-lane.lock`) in the shared build folder, so one compile lane runs at a time. Cargo gets `max(1, cores*8/10)` jobs. Workspaces share one warm `CARGO_BUILD_BUILD_DIR` while each keeps its own `CARGO_TARGET_DIR`, and Rust tests are compiled with `--no-run`.
3. **Stage 3 (`gate build`, test execution):** Runs the compiled Rust test programs and the Go tests from what Stage 2 kept. Go workspaces take no compile lane.
4. **Stage 4 (`gate ci` / `gate remote`):** Dispatches and watches the commit-bound GitHub Actions workflow to conclusion.

## Keeping RightKit current

An ordinary local `gate build` refreshes compatible RightKit crate & npm pins and stale Cargo workspace lock versions before entering the compile queue. No separate refresh script is needed. Automatic updates stop at a breaking release boundary. If dependencies are behind, Gate updates their declarations & native locks together, leaves the edits in the checkout for review & builds that new tree. Run `gate lock --rightkit --dry-run` to preview the changes or `gate lock --rightkit` to apply them without compiling.

`gate preflight`, explicit commits, `--release`, packages, CI builds, `gate ci` & `gate remote` reject stale, withdrawn or unverified inputs without rewriting them. A failed check names the dependency & its file. A network failure or incompatible dependency stops the build. A preview of the step list with `gate preflight --dry-run` does not qualify anything. `gate stored` reports past results only.

Gate compares Cargo, pnpm, SwiftPM, XcodeGen, Xcode, Go modules & pinned Go commands in `.gate.toml` against crates.io, npm, release tags & the Go module proxy. Gate queries registries in parallel under one ten-second deadline. When updating a package already named in an exact pnpm release-age exception, Gate adds only its verified version. It leaves trust policy, wildcard selectors & unrelated packages unchanged. The `pins` field in `--json` reports the observation separately from stored receipts. Its `registry_seconds` values show elapsed time to the last response from each source. These intervals overlap. Verified links & bootstrap dependencies inside RightKit appear as `producer_locked`. Independent patch tags stay within their release series. The retired npm publisher must be removed from active consumers.

## Machine settings

- `GATE_HOME` (optional): the gate's own results, runs and stored passes. The default is the home recorded by `gate doctor --set-home`, else `~/.simple-gate`.
- The shared build folder is not a setting: the gate uses one folder per machine. `gate doctor` prints that folder and reports the toolchain, the disk and the home this gate needs.

## Commands

```sh
gate preflight [repo] [--commit SHA] --workspace ID... [--dry-run] [--detach] [--json]
gate build [repo] [--commit SHA] [--workspace ID...] [--release] [--to package] [--detach] [--json]
gate ci [repo] [--commit SHA] --workspace ID... [--detach] [--json]
gate remote [repo] [--commit SHA] [--detach] [--json]
gate lock [repo] [--workspace ID]... [--offline] [--json]
gate fetch [repo] [--commit SHA] [--workspace ID]... [--json]
gate stored [repo] --commit SHA [--to preflight|compile|build|package] [--workspace ID]
gate standard [repo]
gate doctor [repo | --set-home PATH]
gate wait <run_id>... [--timeout S]
gate status <run_id> [--json]
gate status --folder PATH [--json]
gate cancel <run_id>
gate standin block FOLDER...|unblock|status
gate version [--json] [--install-bin [--to PATH]]
```

Gate records a diagnostic `requester` with each build. Both forms of `gate status` and the duplicate-build refusal show it.
The label gives the Codex thread or Claude Code session ID when available. Otherwise it shows up to five parent PIDs with
recognized launcher names. It carries no authority to cancel a build. Older receipts show `unknown`. Gate never reads
command arguments for attribution.

On macOS & Windows, `gate build .` selects the sole paired desktop app's private QA entry.
Naming the app with `--workspace ID` makes the same selection. Gate discovers the unpublished
`<app>-dev` Cargo binary from its direct QA host & Tauri app dependencies. Keep custom
sidecar, setup & input requirements. Omit duplicate dev selectors and standard build recipes.
Use `gate build . --release` for the production entry. Desktop packaging requires
`--release --to package` and the package workspace if ambiguous. Neither command publishes.
Gate stores the effective workspace. Use that exact ID for `stored`, preflight & CI.
Components, CLI builds & repositories without a unique desktop pair still require explicit
workspace selection. Name each desired workspace. There is no build-all.

Every crate of a Cargo workspace is its own gate workspace, named by its package (`gate build . --workspace rightkit-fs`).
Its preflight format check is its own too (`fmt-<crate>`: `cargo fmt -p <crate> -- --check`), so a large
workspace stays under Windows' command-line limit; the lock check stays one per `Cargo.lock`.
It runs in its Cargo workspace with `-p <crate>` and is keyed on the crate, what it reaches by path, and the workspace's
`Cargo.toml`, `Cargo.lock` and tool configs, so a change to one crate builds and tests that crate and the crates that
depend on it, never the rest. A package at the Cargo workspace's own root keeps the folder's id (`root` at the
repository root). The crates of one Cargo workspace share its `Cargo.lock`, which `gate fetch` fetches once. `doc_tests = true` at the top of
`.gate.toml` adds each library crate's doc tests (`cargo test … --doc`) to its compile.

## Where Things Are

| Path | Description |
| --- | --- |
| `qualification-gate/src/` | The `gate` Go binary (the non-test line count is capped by `scope_test.go`; Go standard library only, `go.mod` has no requirements). |
| `qualification-gate/src/internal/discover/` | Native compile-free manifest discovery + `.gate.toml` loader. |
| `qualification-gate/src/e2e/` | Black-box Go E2E suite against real Git repos and real Cargo. |
| `qualification-gate/ARCHITECTURE.md` | Four-stage architecture, step lists, capacity, and what the gate writes. |
| `qualification-gate/V06-EVIDENCE.md` | Old (`0.5.0`) vs. new (`0.6.3`) comparison, four-stage contract, and verification evidence ledger. |
| `RELEASING.md` | Hosted builds & qualification, followed by signing & publication. |
| `right-direct.json` | RightKit Go direct-release packaging and bootstrap contract. |
| `tools/release-local.py` | Sign & package verified CI products using RightKit. |

## Working on Gate

Gate itself builds, tests & replays only on GitHub-hosted runners. From the
checkout, use the installed release for compile-free preflight, then dispatch
the pushed commit. Do not run local self-builds, tests, benchmarks or replays.

```sh
gate preflight . --commit HEAD --workspace qualification-gate-src
# After pushing the preflighted commit
gate remote . --commit "$(git rev-parse HEAD)"
python3 -B tools/qualification/hosted.py "$(git rev-parse HEAD)"
```

The last command only verifies hosted evidence. Linux builds all five targets
& test programs. Linux, macOS & Windows run the native suites with fixtures.
See [RELEASING.md](RELEASING.md) for the retained binary comparison & handoff.

### Recovering completion notifications

A hosted request keeps its submission identity, workflow attempt & terminal
receipt under Gate home in `events/pending`, `events/receipts` &
`events/completion`. Multiple requests for the same commit keep separate
receipts. Run `gate status REQUEST_ID --json` after a lost dispatch response
or interrupted watch. Recovery reads the original attempt. It never sends
another dispatch. Missing or ambiguous provider evidence remains unresolved.
A local watcher exiting does not determine the hosted result. Chat delivery
requires a registered recipient on the consuming host.
