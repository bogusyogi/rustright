# Cargo and toolchain matrix

Tracks bogusyogi/rustright#59. This page states only what the repository shows. Where the repository is silent, it says so.

## Declared Rust version

| Item | Value | Source |
| --- | --- | --- |
| Minimum supported Rust (`rust-version`) | `1.85` | `Cargo.toml` line 8, `[workspace.package]` |
| Edition | `2021` | `Cargo.toml` line 7 |
| Crates inheriting the version | all 15 crates under `crates/` (`rust-version.workspace = true`) | each `crates/*/Cargo.toml` |

`rust-version` is the declared MSRV. No check runs it: RustRight has no CI (removed in `3876b12`), and no local check does either. The architecture doc lists `cargo metadata --locked` and a shared `rust-version` as planned work, not done (`docs/architecture.md`, around line 405).

## Toolchain pin

- No `rust-toolchain` or `rust-toolchain.toml` exists at the repository root. The repo therefore does not pin a channel or version.
- The broker reads `rust-toolchain.toml` or `rust-toolchain` from primary checkouts when deciding what to prune (`docs/using-the-broker.md`, retention section). That is a read for retention, not an enforcement of a version.

## Former CI toolchain install (removed)

Until `3876b12` the repository had a GitHub Actions workflow, `.github/workflows/ci.yml`. It installed the toolchain with `dtolnay/rust-toolchain` pinned to commit `f8be11a05b1d4f3fcebe6410cc16743212b999b0`, with no `toolchain:` input (the main job set `components: rustfmt, clippy` only), and cached with `Swatinem/rust-cache` pinned to `6323deb102c322ba6fcbdcafc7e3dddab59af2b6` (v2.9.2). That workflow is gone. Builds now run locally through the broker on each host, with the toolchain that host has.

The channel and version that workflow resolved to were never stated in the repository and are not verified here.

## Targets

- The repository names no build target. The only target-specific material in the repo is test fixtures: `stable-aarch64-apple-darwin` (`crates/rustright-config/src/config_tests.rs`, `crates/rustright-broker/tests/end_to_end.rs`) and `stable-1.98` (`crates/rustright-cache/src/telemetry.rs`, a test value).
- `docs/using-the-broker.md` says a managed toolchain for Android needs `aarch64-linux-android` and `x86_64-linux-android` `rust-std` targets, added with `rustright rustup target add`; the broker does not install them.

Supported host targets: the host default for macOS and Windows. A full target list is not in the repo.

## One pinned toolchain per broker

`docs/architecture.md` (Multi-toolchain, around line 475) records the current model: one pinned toolchain per broker and `rustup run` denied.

A repository that pins another channel in `rust-toolchain(.toml)` builds on the broker's pin: the broker sets `RUSTUP_TOOLCHAIN` from its pin for every job (`job_service/service.rs`, the job environment), and rustup's environment override wins over the file. The repository's pin is not honoured and not refused (rustright#59).

## Not verified

- The Rust release and channel the former CI resolved to. The repo has no pin, and the action is not run here.
- The Xcode release behind the former `xcode-27` runner label.
- Any `cargo` or `rustc` version output from a runner. Nothing was built or run for this document.
- Whether `rustright-state` or other crates have additional MSRV-sensitive dependencies. Not checked against the lockfile.
- A discrepancy noticed, not resolved: `docs/using-the-broker.md` says `pruneToolchains` defaults to true, while `crates/rustright-config/src/config.rs` (line 185) sets `prune_toolchains: false` in its default. The JS/config default may differ; this was not traced.
