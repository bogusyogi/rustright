# RustRight (`gate` 0.6.7)

Read [desktop release decisions](DESKTOP-RELEASE-DECISIONS.md) before changing qualification or reuse.


RustRight is the local build gate and compile queue for Rust, Go, and Node/Tauri repositories. It is a single Go binary (`gate`) using only the Go standard library — **zero daemons, zero compiler shims, zero `gate.json` files, and zero signing inside the gate**.

**Status: Production (`v0.6.7`).**

## Install & Update (One Command)

Install or update `gate` directly from GitHub Releases (packaged via `@rightkit/release direct-release` with atomic versioned swap, health verification, rollback, and host `PATH` binary placement):

**macOS (`arm64` / `x86_64`) & Linux (`x86_64` / `arm64`):**
```sh
curl -fsSL https://github.com/bogusyogi/rustright/releases/latest/download/install.sh | sh
```
*(Installs under `~/Library/Application Support/RustRight/release` on macOS or `~/.local/share/RustRight/release` on Linux, verifies Apple Developer ID `6KLGD3LLKF` / signed release manifest + SHA-256, and activates `~/Library/RustRight/bin/gate` on macOS or `~/.local/bin/gate` on Linux.)*

**Windows (`x86_64`, PowerShell):**
```powershell
irm https://github.com/bogusyogi/rustright/releases/latest/download/install.ps1 | iex
```
*(Verifies Microsoft Artifact Signing catalog + Authenticode signature + SHA-256, installs under `%LOCALAPPDATA%\RustRight\release`, and activates `%LOCALAPPDATA%\RustRight\bin\gate.exe`.)*

To pin a specific tag in place of `latest`:
`curl -fsSL https://github.com/bogusyogi/rustright/releases/download/v0.6.7/install.sh | sh -s -- --version 0.6.7 --non-interactive`

## What It Does (Four Stages)

1. **Stage 0 & 1 (`gate preflight`):** Reads the exact Git commit (never the dirty working tree), discovers workspaces natively from `Cargo.toml`, `go.mod`, and `package.json` plus optional `.gate.toml` overrides (`gate.json` is retired and refused), runs `gate standard`, and executes compile-free Class A checks with a `GATE_TRIPWIRE` guard ensuring zero compilers run during preflight.
2. **Stage 2 (`gate build` — compile lane):** Holds one account-wide file lock (`compile.lock`) at ~80% CPU capacity (`max(1, floor(0.8 * cores))`), sharing one warm `CARGO_BUILD_BUILD_DIR` while isolating per-workspace `CARGO_TARGET_DIR` and compiling Rust tests with `--no-run`.
3. **Stage 3 (`gate build` — test execution):** Releases the compile lock immediately and runs compiled test binaries and Go tests outside the compile lane.
4. **Stage 4 (`gate ci` / `gate remote`):** Dispatches and watches the commit-bound GitHub Actions workflow to conclusion.

## Machine settings

Set both once in the account's environment (shell profile), on the disk you build on:

- `GATE_HOME`: the gate's own results, runs, stored passes and source snapshots (default `~/.simple-gate`).
- `GATE_CACHE_DIR`: the machine's one shared folder: compile lane, shared Cargo build folder, member registry. Without it the gate uses the folder `gate doctor --set-cache PATH` recorded for the machine, else `RustRight` in the account's cache folder, which follows `$HOME`. `gate doctor` prints the folder in use.

## Commands

```sh
gate preflight [repo] [--commit SHA] [--dry-run] [--detach] [--json]
gate build [repo] [--commit SHA] --workspace ID... [--to package] [--detach] [--json]
gate ci [repo] [--commit SHA] --workspace ID... [--detach] [--json]
gate remote [repo] [--commit SHA] [--detach] [--json]
gate lock [repo] [--workspace ID]... [--offline] [--json]
gate fetch [repo] [--commit SHA] [--workspace ID]... [--json]
gate stored [repo] --commit SHA [--to preflight|compile|build|package] [--workspace ID]
gate standard [repo]
gate doctor [repo]
gate wait <run_id>... [--timeout S]
gate status <run_id> [--json]
gate cancel <run_id>
gate standin unblock|status
gate version [--json] [--install-bin [--to PATH]]
```

`gate build` and `gate ci` build only the workspaces named with `--workspace`. Naming none builds nothing: the gate
refuses and lists the repository's workspaces. There is no build-all; to build every workspace, name every one.

Every crate of a Cargo workspace is its own gate workspace, named by its package (`gate build . --workspace rightkit-fs`).
Its preflight format check is its own too (`fmt-<crate>`: `cargo fmt -p <crate> -- --check`, since 0.6.6), so a large
workspace stays under Windows' command-line limit; the lock check stays one per `Cargo.lock`.
It runs in its Cargo workspace with `-p <crate>` and is keyed on the crate, what it reaches by path, and the workspace's
`Cargo.toml`, `Cargo.lock` and tool configs, so a change to one crate builds and tests that crate and the crates that
depend on it, never the rest. A package at the Cargo workspace's own root keeps the folder's id (`root` at the
repository root). `gate fetch` and `gate lock` run once for each `Cargo.lock`. `doc_tests = true` at the top of
`.gate.toml` adds each library crate's `cargo test -p <crate> --doc` to its compile.

## Where Things Are

| Path | Description |
| --- | --- |
| `qualification-gate/src/` | The `gate` Go binary (~8,330 non-test lines, Go stdlib only, pinned by `scope_test.go`). |
| `qualification-gate/src/internal/discover/` | Native compile-free manifest discovery + `.gate.toml` loader. |
| `qualification-gate/src/e2e/` | Black-box Go E2E suite against real Git repos and real Cargo. |
| `qualification-gate/ARCHITECTURE.md` | Four-stage architecture, cache keys, capacity, and storage layout. |
| `qualification-gate/V06-EVIDENCE.md` | Old (`0.5.0`) vs. new (`0.6.3`) comparison, four-stage contract, and verification evidence ledger. |
| `right-release.config.mjs` | Declarative `@rightkit/release` `direct-release` packaging & bootstrap contract. |
| `.github/workflows/release.yml` | Cross-OS Go build, `@rightkit/release` macOS + Windows CI signing/notarization, and GitHub Release publication. |

## Build & Test From Source

```sh
cd qualification-gate/src
go build -trimpath -o gate .
go vet ./... && go test -count=1 . ./internal/...
```
