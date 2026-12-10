# RustRight Gate — Build-Chain Benchmarks, Cache/Linker Research, Private Build VMs & Public-Repo CI Audit

**Date:** 10 December 2026  
**Branch:** `qualification/gemini` (`6f4b722b`, 3/3 OS CI green — [Run 48579907394](https://github.com/bogusyogi/rustright/actions/runs/48579907394))  
**Host Benchmarked:** `Bogus-Dell` (Windows 11, 20 cores, Rust `1.97.1`, Cargo `1.97.1`, `sccache`, `lld-link.exe`)

---

## 1. Confirmed Operating Contract (Three Commands, Zero Signing, Script 3 First)

Yes — this contract is already implemented on `qualification/gemini` (`6,593 / 7,100` non-test Go lines, zero external dependencies, zero build/CI signing):

1. **Class A only:** `gate run --to check`
2. **Class A → local compile:** `gate run --to compile` (alias for `build`)
3. **Class A → local compile → CI:** `gate run --to ci`

- Each command is a **single gate run** handled by the resident `gate serve` service ([service.go](src/service.go)). An agent cannot reach local compile or CI dispatch without a green Class A in that exact run.
- **Migration ordering rule:** Script 3 (`gate run --to ci` + `workflow_dispatch` accepting `expected_sha`, `expected_tree`, `gate_run_id`) must be live and verified on a repository **before** removing its `push:`/`pull_request:` CI triggers, so CI is never unreachable.
- **Cache anomaly policy:** Normal cache misses are never logged as issues. Only unexpected/unexplained rebuilds are recorded in `result.json` (`cache.unexpected`) and appended as structured JSONL to `GATE_HOME/logs/cache-anomalies.jsonl` without failing valid builds. Downstream issue filing targets **`bogusyogi/rustright`** (the gate itself), never `orthic`.
- **Cloud build boundary:** Live-site Hetzner Linux hosts remain off-limits for builds; the cloud build rules apply across all cloud environments.

---

## 2. Empirical Dell Benchmarks: Duplication, Linkers & `sccache`

All timings were measured in isolated temp directories on `Bogus-Dell` (`CARGO_BUILD_JOBS=16`, isolated `CARGO_HOME`, live Dell gate untouched) against the 33-crate `qualification-gate/sample-app` workspace (which includes a `proc-macro` crate `macros` and `build.rs` crates `codegen` and `envcfg`, mirroring real Tauri/Serde/Tokio workspaces).

### 2.1 `cargo check` vs `cargo clippy` vs `cargo build` Duplication

| Pipeline | Cold Time | vs Build-Only | 1-Line Leaf Edit | vs Build-Only |
|---|---:|---:|---:|---:|
| **`cargo build --release` ONLY** | **6.68 s** | baseline | **1.37 s** | baseline |
| `cargo check --release` (4.44 s) → `cargo build --release` (4.63 s) | **9.07 s** | **+36%** | **1.84 s** (0.75 + 1.09) | **+34%** |
| `cargo clippy --release` (5.27 s) → `cargo build --release` (7.61 s) | **12.88 s** | **+93%** | **2.17 s** (0.92 + 1.25) | **+58%** |

**Why this happens & what to standardize:**
- **Never run `cargo check` AND `cargo clippy` AND `cargo build`:** `cargo clippy` is a strict superset of `cargo check`. Running `check` before `clippy` or `build` pays `rustc` twice for type-checking without speeding up subsequent LLVM codegen.
- **`clippy` does not warm `build`:** `clippy-driver` produces clippy-specific `.rmeta` hashes that `rustc` cannot reuse during `cargo build` (cold `build` after `clippy` took `7.61 s` vs `6.68 s` cold alone).
- **Recommended standard:**
  - **Drop standalone `cargo check`** wherever `clippy` or `build` runs.
  - Keep `cargo clippy --workspace --all-targets --locked --release -- -D warnings` (and `cargo doc --no-deps`, `cargo test --no-run`) in Class B **only** as lint/doc/test-compile verification — never duplicate `cargo build` inside Class B (`b`) AND `build` (as `playright/gate.json` currently does).
  - Never compile during `tests`: pass `--lib --bins --tests` (after `cargo test --no-run` + `cargo test --doc` in `b`).

### 2.2 Why `sccache` Isn't Used & Why SSOT Saw ~0.2% Hit Rate

Measured directly on `Bogus-Dell` with `sccache` (`CARGO_INCREMENTAL=0`, 35 total `rustc` invocations: 23 cacheable + 12 non-cacheable `proc-macro`/`build.rs`/bin-link calls):

| `sccache` Scenario | Wall Time | Cache Hits | Hit Rate | Verdict |
|---|---:|---:|---:|---|
| Plain `cargo build --release` (no `sccache`, `lld-link.exe`) | **5.91–6.25 s** | — | — | Faster than every `sccache` run below |
| `sccache` COLD `app1` (`CARGO_INCREMENTAL=0`) | **10.18 s** | 0 / 23 | **0.00%** | +52% daemon/hash overhead |
| `sccache` WARM `app2` (different workspace path, no remap) | **7.73 s** | 0 / 23 | **0.00%** | Zero cross-app hits |
| `sccache` WARM `app1` (same path, fresh `CARGO_TARGET_DIR`) | **9.34 s** | 0 / 23 | **0.00%** | Fresh `OUT_DIR` busts every key |
| `sccache` WARM `app2` (with `--remap-path-prefix`) | **9.92 s** | 0 / 23 | **0.00%** | Varying `RUSTFLAGS` string itself busts keys |
| `sccache` WARM `app1` after `cargo clean` (**exact same path & `CARGO_TARGET_DIR`**) | **9.81 s** | 3 / 23 | **13.04%** | Still slower than plain cold build (6.68 s) |

**Root causes (why SSOT's 0.2% was structural, not just a typo):**
1. **`proc-macro` and `build.rs` are never cached by `sccache`:** On Windows/MSVC, every clean build recompiles `proc-macro` DLLs (e.g. `serde_derive`, `tokio-macros`, `tauri-macros`, `macros.dll`) with a fresh PE timestamp/GUID. That changes the SHA-256 of `--extern` inputs for every downstream crate (~85–99% of a real Tauri/Rust dependency tree).
2. **`OUT_DIR` path sensitivity:** Changing `CARGO_TARGET_DIR` across apps changes `OUT_DIR` for every crate with a `build.rs`, busting cache keys even with identical source bytes.
3. **`CARGO_INCREMENTAL=1` (default in dev/test):** `sccache` bypasses caching completely when incremental compilation is enabled.
4. **Feature & `Cargo.lock` drift across apps:** Different `-C metadata` hashes when App A enables `serde/rc` or a minor patch version differs from App B.
5. **`RUSTC_WRAPPER` collision with `gate-rustc`:** Cargo only has one `RUSTC_WRAPPER`. Passing `RUSTC_WRAPPER=sccache` into `gate` directly collides with `gate-rustc` (seen live in `rightpass` and `playright` CI).

**What actually maximizes multi-app cache reuse on Dell & Mac:**
- **Keep permanent `GATE_HOME/builds/<repo>/target/<ws>` per workspace** (already built into the gate — 0 crates recompiled on warm repeat, 1 crate in ~1.4 s on leaf edit).
- **Keep cross-workspace `seed()` in [broker.go](src/broker.go)** — unlike `sccache`, `seed()` copies compiled registry `.fingerprint`, `build` (`build.rs` outputs), and `deps` (including `proc-macro` DLLs) from the warmest idle workspace on the machine into a cold workspace.
- **Align dependency versions + add `cargo-hakari` (`workspace-hack`):** Unifies third-party feature sets across apps/workspaces so Cargo's `-C metadata` hashes match and `seed()` hits dramatically higher across repos on the same host.
- **Do NOT share raw `CARGO_TARGET_DIR` across unrelated workspaces:** Causes Cargo lock serialization, fingerprint thrashing on feature drift, and local crate name collisions.

### 2.3 Fast Linkers (Windows, macOS, Linux)

Measured on `Bogus-Dell` (`sample-app`, 33 crates):

| Linker | Cold Build | 1-Line Leaf Edit | Notes |
|---|---:|---:|---|
| MSVC `link.exe` (default) | 10.67–37.24 s (OS cold vs warm) | 1.88 s | Slowest, highest peak RAM |
| **`lld-link.exe`** (already on Dell!) | **5.91–8.19 s** | **1.49–2.07 s** | **20–40% faster cold**, lower RAM; 2–5× faster link on large Tauri/C++ binaries |

**Exact safe configuration per OS (no `LNK4044`, no `RUSTFLAGS` clobbering):**
- **Windows (`x86_64-pc-windows-msvc`):** `rust-lld` is **not** default on Windows MSVC yet (`rust-lang/rust#39915`). Do **not** pass `-C link-arg=-fuse-ld=lld` (emits MSVC `LNK4044` and falls back to `link.exe`) and do **not** inject `CARGO_ENCODED_RUSTFLAGS`. Put this directly in host `~/.cargo/config.toml` (where `lld-link.exe` is on `PATH` via LLVM or Swift toolchain):
  ```toml
  [target.x86_64-pc-windows-msvc]
  linker = "lld-link.exe"
  ```
  *(Note: `radlink` from Epic's `raddebugger` is ~50% faster on multi-GB C++ PDBs, but still hits `rustc` flag/LTO edge cases — stick with `lld-link.exe` for production Rust.)*
- **Linux (`x86_64-unknown-linux-gnu`):** `rust-lld` became the **official Rust default in Rust 1.90.0** (zero config). For even faster linking on huge Linux targets, `mold` (3.0 rewritten in Rust) or `wild` cuts linking to ~1% of rebuild time.
- **macOS (`aarch64-apple-darwin`):** Apple's **`ld_prime`** (default since Xcode 15/16) is already a ground-up parallel linker (~5× faster than legacy `ld64`). `zld` is archived/obsolete, and `lld` is fragile with Apple frameworks. Leave linker unset on macOS.

### 2.4 Build Systems (Blaze / Bazel / Buck2) & Other High-Leverage Optimizations

| Tool / Lever | ROI Verdict for Your Stack (Rust + TS + Swift + Tauri) |
|---|---|
| **Bazel (`rules_rust`) / Google Blaze** | **Negative ROI.** True polyglot CAS caching across Rust/TS/Swift, *but* 3–6 months migration tax + Tauri (`tauri-build`, `generate_context!()`, Windows `.rc`, macOS `.app`/`.dmg`) actively fights Starlark. Only worth it with dedicated build engineers. |
| **Meta Buck2 (`reindeer`)** | **Worse ROI than Bazel.** Requires AOT `BUCK` generation; open-source Swift & TS rules lag behind Bazel; same Tauri friction. |
| **Windows 11 Dev Drive (ReFS)** | **Very High ROI (quick win).** Putting `GATE_HOME` and `CARGO_HOME` on a Dev Drive + Defender exclusions cuts antivirus scanning on thousands of small `.rlib`/`.d`/`.pdb` writes. |
| **macOS Gatekeeper dev-mode** | **Very High ROI (1 command).** `sudo spctl developer-mode enable-terminal` removes XProtect stalls on freshly linked test binaries. |
| **Debuginfo & LTO split** | **High ROI.** `[profile.dev] debug = "line-tables-only"`, `[profile.dev.package."*"] debug = false` (huge Windows `.pdb` win); `lto = "thin"` + `codegen-units = 16` for release qualification (~85% of fat-LTO speed at ~half compile time); `split-debuginfo = "unpacked"` on macOS dev (periodically trimmed for `.rcgu.o` buildup). |
| **`cargo-nextest`** | **High ROI** for large Rust test suites (process-per-test parallel scheduling, retries, timeouts). |
| **`cargo-hakari`** | **High ROI** for maximizing cross-workspace Cargo/`seed()` cache hits by unifying dependency features. |

### 2.5 Evaluation of Newer Cargo Accelerators (`indexable-inc/blaze`, `Hurry`, `epicenter`) & Nightly/Diagnostic Checklist

| Tool / Technique | What It Actually Does | Fit With RustRight Gate (`--release`, Stable Toolchain, Win11 Dell + Mac + CI) | Verdict |
|---|---|---|---|
| **`indexable-inc/blaze`** *(distinct from Google Blaze/Bazel)* | Persistent in-RAM daemon that does function-level rebuilds + binary splicing (`blaze build`/`blaze test`) for millisecond inner-loop dev iteration. | **Incompatible with release qualification gate:** requires its own **pinned nightly toolchain**, targets **macOS/Linux** (not Windows MSVC), high RAM footprint, and binary-spliced dev binaries cannot qualify shipped `--release` artifacts. | **Skip for gate**; optional future watch for macOS dev-only inner loop. |
| **`Hurry`** (`attunehq/hurry`, Apache 2.0) | Drop-in `hurry cargo build` performing **package-level streaming cache restore** (parallel tarball decompression) across runs; self-hostable or `hurry.build`. No `RUSTC_WRAPPER` needed. | **Strong CI candidate (not needed locally over `seed()`):** Locally, permanent `target/` + `seed()` already keep warm builds instant. On **ephemeral GitHub Actions runners**, Hurry avoids `Swatinem/rust-cache` coarse tarball invalidation *and* does **not** collide with `gate-rustc`. Verify Windows MSVC parity before adopting. | **Benchmark in Phase 3 CI** as a replacement for `Swatinem/rust-cache` (not `sccache`). |
| **`epicenter`** (Rust 1.91+ shared vault) | Three-tier cache (durable global Vault → shared pool → isolated per-job sandboxes seeded via hard links; no `RUSTC_WRAPPER`). Verified on Linux/Windows; macOS limited. | **Validates our `seed()` design directly:** `seed()` in [broker.go](src/broker.go) solves the exact same problem (sharing compiled registry crates + `build.rs` + `proc-macro` outputs across workspaces without `CARGO_TARGET_DIR` lock contention or `RUSTC_WRAPPER` conflicts). *(Note: raw hard links on `.fingerprint` risk cross-workspace mutation if Cargo truncates in-place; copy-on-write via Windows 11 ReFS Dev Drive / macOS APFS `clonefile` gives the same zero-copy speed safely.)* | **Keep `seed()`** (already built in, works on all 3 OSes); consider CoW clone optimization on ReFS/APFS later. |
| **Cranelift (`rustc_codegen_cranelift`) & `-Zthreads=N`** | Faster dev codegen backend & parallel rustc frontend. | Both require **nightly Rust** (`-Z` flags), and Cranelift produces unoptimized dev binaries. Incompatible with pinned stable `--release`-only qualification. | **Skip** (until stabilized on stable + compatible with release qualification). |
| **`cargo build --timings`** | Built-in stable Cargo HTML timeline of crate compile & link bottlenecks. | Zero risk; our gate already excludes `target/cargo-timings` from `fileEvidence()`. | **Use ad-hoc** whenever a workspace compile feels slow. |
| **`cargo-machete` & `cargo-llvm-lines`** | `cargo-machete` finds unused deps (compile-free, fast); `cargo-llvm-lines` profiles generic/monomorphization bloat. | `cargo-machete` fits cleanly into **Class A** (cuts compile time by pruning dead crates); `cargo-llvm-lines` is a great periodic profiling tool. | **Adopt `cargo-machete` in Class A**; use `cargo-llvm-lines` periodically. |
| **`cargo-chef` & `cargo-llvm-cov`** | `cargo-chef`: Docker dependency layer caching. `cargo-llvm-cov`: single-pass test + coverage. | `cargo-chef` is Docker-only (N/A for native Win/Mac desktop builds). `cargo-llvm-cov` only matters if/when coverage is required. | **Use only where Docker or coverage applies.** |

---

## 3. Lightweight VMs & Non-GHA Build Options for Private Repos (macOS & Windows)

- **GitHub-Hosted Private Repo Rates (2026):** Linux `$0.006/min`, Windows `$0.010/min`, macOS `$0.062/min` (~10× Linux). Self-hosted GitHub Actions runners remain **`$0/min`** from GitHub (the proposed control-plane fee was postponed). BuildJet and Cirrus CI shut down in 2026.
- **macOS Legal Constraint (Apple EULA):** macOS VMs may legally run **only on Apple-branded hardware** (never on Hetzner/x86 KVM), max **2 macOS VMs per physical Mac**, and cloud leases require a **24-hour minimum allocation**.

| Option | Est. Cost | Ops Effort | Recommendation |
|---|---:|---|---|
| **Your Own Dell Win11 + Mac Apple Silicon (+ `Tart` APFS ephemeral VMs) as Self-Hosted GHA Runners** | **$0/mo** | Low–Med | **Best primary setup for private repos.** Legal, fast, local NVMe caches, zero GHA minute burn. Use `cirruslabs/tart` on Mac for clean APFS copy-on-write ephemeral VMs. *(Private repos only — never attach persistent self-hosted runners to untrusted public PRs.)* |
| **Blacksmith (`blacksmith.sh`) PAYG** | **$0–$30/mo** (3,000 free min/mo; Win `$0.008/m`, Linux `$0.004/m`, macOS supported) | Very Low | **Best zero-ops cloud burst** when local Dell/Mac are offline/busy. One-line `runs-on` swap. |
| **Scaleway Apple Silicon M4** (24h min, official Tart/Cilicon guides) | **~€149–€335/mo** ($164–$369/mo) | High | Best cloud Mac option if you ever need 24/7 cloud macOS (MacStadium/MacMiniVault start ~$109–$149/mo). |
| **Hetzner Dedicated + KVM Windows Server** | **~€70–€150/mo** (root server + Windows Server core license) | High | Only if you need 24/7 cloud Windows separate from your live-site Hetzner boxes. *(Hetzner Cloud VPS has no Windows license; BYOL Win10/11 violates MS multi-tenant terms.)* |
| **AWS EC2 Mac (`mac-m4.metal`, 24h min)** | **~$900+/mo** continuous (~$29.50/day min) | High | Avoid except rare 24h release bursts. |

---

## 4. Full Historical CI & Workflow Audit Across All Public Repos (`bogusyogi` & `Orthic-Labs`)

Read-only audit via `gh` CLI across all **28 public non-archived repositories** (`20` in `bogusyogi`, `8` in `Orthic-Labs`). **18 repos** had Actions workflows/runs (`14,300+` total historical runs); the other 10 had zero workflows and zero runs.

### 4.1 Historical Run Summary (All 18 Active Public Repos)

| Repository | Fork | Workflows | Total Runs | Sampled (Last 100) | Fail Rate (All-Time Fails) | Cancelled | Event Split (Sampled) | Median / Max Duration |
|---|---|---:|---:|---:|---:|---:|---|---|
| **bogusyogi/rightkit** | No | 26 | **7,293** | 100 | 13% (2,327) | 7% | 51 PR, 24 dispatch, 17 push, 7 wf_run, 1 sched | 20m / 116m |
| **Orthic-Labs/legion** | No | 7 | **2,238** | 100 | **43%** (918) | 6% | 45 push, 45 Pages, 8 PR, 2 dispatch | 1.2m / 77m |
| **Orthic-Labs/sellright** | No | 1* | **2,236** | 100 | 18% (367) | 15% | 59 Dependabot, 41 push | 3.2m / 61m |
| **Orthic-Labs/swiftright** | No | 8 | **1,181** | 100 | 18% (217) | 8% | **91 push**, 8 dispatch, 1 PR | 2.0m / 94m |
| **Orthic-Labs/ember** | Yes | 1* | **597** | 100 | **53%** (237) | 21% | 65 push, 24 PR, 11 dispatch | 23m / 113m |
| **bogusyogi/rustright** | No | 7 | **339** | 100 | 22% (144) | 8% | **86 push**, 14 dispatch | 16m / 34m |
| **bogusyogi/SEO** | No | 7 | **226** | 100 | 9% | 0% | 82 push, 18 PR | 18s / 2.3m |
| **bogusyogi/rightpass** | No | 4† | **137** | 100 | **40%** (63) | 9% | 100 PR | 2.0m / 61m |
| **Orthic-Labs/playright** | No | 3† | **34** | 34 | **44%** (15) | **26%** | 23 PR, 9 push, 2 dispatch | 10m / 27m |
| bogusyogi/thiserror | Yes | 2 | 26 | 26 | 23% (6) | 27% | 26 push | 1m / 14m |
| bogusyogi/FreeCAD | Yes | 24 | 16 | 16 | 75% (12) | 19% | 16 dispatch | 11m / 156m |
| Orthic-Labs/orthic-labs.github.io | No | 2 | 4 | 4 | 0% | 0% | 3 push, 1 Pages | 43s / 45s |
| bogusyogi/zapfast | Yes | 8 | 2 | 2 | 0% | 0% | 2 dispatch | 55m / 55m |
| bogusyogi/photocraft | Yes | 7 | 2 | 2 | 0% | 0% | 2 push | 71m / 71m |
| bogusyogi/swift-bundler | Yes | 5 | 2 | 2 | 100% (2) | 0% | 1 push, 1 dispatch | 10m / 10m |
| bogusyogi/gridcraft | Yes | 6 | 1 | 1 | 0% | 0% | 1 push | 20m / 20m |
| bogusyogi/swift-cross-ui | Yes | 3 | 1 | 1 | 0% | 100% | 1 dispatch | 15m / 15m |
| bogusyogi/genright-mockup | No | 1 | 1 | 1 | 0% | 0% | 1 Pages | 61s / 61s |

*\*`sellright` and `ember` removed `.github/workflows/ci.yml` from `main` HEAD (leaving Dependabot failing weekly on `sellright`). †`rightpass` and `playright` workflows live on active PR branches (`f158ea6b`, `b255c83f`), not default branches.*

### 4.2 Missed Class A Checks
1. **`Orthic-Labs/swiftright`**: Zero Class A `check` job; no `actionlint`, `shellcheck`, `cargo fmt`, `cargo deny`, or `cargo audit` anywhere.
2. **`bogusyogi/rightpass`** (PR `f158ea6b`): No `gate.json` at all; `dev-build.yml`, `extension.yml`, and `web.yml` run even when `ci.yml`'s `check` job fails; `ci.yml` watches `push: [main]` while the default branch is `master`.
3. **`Orthic-Labs/playright`** (`gate.json` at `b255c83f`): `checks` only has `fmt-root` and `fmt-qa-e2e` — misses `cargo audit`, `cargo deny`, `tsc --noEmit`, and `brand:check`; `dev-build.yml` skips Class A completely.
4. **`bogusyogi/rightkit`**: `scripts/preflight.mjs` runs only on CI (`plan` job — *"No local git hook runs it"*), causing repeated CI failures in `plan` (`48579317013`, `48512700186`, `48445907502`).
5. **`bogusyogi/rustright`**: `consolidated-gate-qualification.yml` lacks standalone `gofmt`/`actionlint`/`shellcheck` Class A before the 3-OS test matrix (only runs `go vet` inside each OS job).
6. **`bogusyogi/zapfast` / `photocraft` / `gridcraft`**: Missing `cargo deny` (`photocraft`/`gridcraft` also miss `cargo audit`); `zapfast` builds `cargo-audit` from source via `cargo install` every run; `photocraft`/`gridcraft` call unpinned `@main` reusable workflow for packaging lint.
7. **`Orthic-Labs/ember`**: Missing `check` (Class A) job entirely.

### 4.3 Missed or Duplicated Class B Checks
1. **`Orthic-Labs/playright`**: **`root.b` and `root.build` run the exact same `cargo build --locked --release -p playright-engine -p playright-stream-server` + `stage-sidecars.mjs` twice**; misses `cargo doc`; `root.tests` omits `--lib --bins --tests` (recompiling doctests during `tests`); `dev-build.yml` duplicates the build on every PR alongside `ci.yml`.
2. **`bogusyogi/rightpass`**: `scripts/dev-app.sh` runs `cargo clippy --release` *after* two `cargo build --release` invocations, duplicating `ci.yml`'s `rightkit-gate --to compile` on every PR.
3. **`Orthic-Labs/legion`**: `engine.b` misses `cargo doc --no-deps`; `ci.yml` hardcodes `if [[ "true" == "true" ]]` forcing full Rust builds on non-Rust commits (same hardcoded bug in `rightpass`, `playright`, `ember`).
4. **`Orthic-Labs/swiftright`**: Zero Class B checks (`clippy`, `doc`, `fmt`) anywhere; `render-windows.yml` runs `cargo test --release` then `cargo build --release`.
5. **`bogusyogi/rustright` (`sample-app/steps.json`)**: `tools` and `hub` place `cargo clippy` inside `build` instead of `b`; `main.tests` runs `cargo build --examples` even though `main.build` already ran `--all-targets`.
6. **`bogusyogi/photocraft` / `gridcraft` / `zapfast`**: `photocraft` runs `cargo test` 3× before `clippy` and mixes dev/release profiles; `gridcraft` omits `--locked` and `cargo doc`; `zapfast` runs `clippy` twice + `test` twice per OS.

### 4.4 Checks in the Wrong Stage (What Needs Moving)
1. **20-minute Python test suite inside Class A:** `Orthic-Labs/legion/gate.json` puts `core-tests` (`timeout_s: 1200`, skipped on Windows) inside `checks` — move to `tests` or a dedicated workspace test step.
2. **Release compile inside Class B:** `Orthic-Labs/playright/gate.json` puts `cargo build --release` inside `b` — move to `build` (remove duplication).
3. **Windows-only NSIS packaging without OS filter:** `Orthic-Labs/playright/gate.json` `root.package` runs `--bundles nsis` without `"systems": ["windows"]`.
4. **Redundant Class A tool install inside Windows/macOS compile jobs:** `legion/ci.yml`, `rightpass/ci.yml`, and `playright/ci.yml` all re-download and enroll `cargo-deny`/`cargo-audit`/`shellcheck`/`actionlint` on Windows/macOS *after* Ubuntu `check` already ran them — directly caused Windows CI failures (`legion` run `48556037663`).
5. **Static Class A checks buried inside slow build/test jobs:** `photocraft` (`fmt`/`layers`/`scorecard` inside `test`), `gridcraft` (`fmt`/`assets`/`layers`/`parity`/`keytips` after compiling `xtask` + `clippy` + `test`), `zapfast` (`fmt` inside `quality` after apt installs), `rightkit` (`hygiene` installs Rust+Zig+Go and cold-compiles Go `cache: false` just to run Class A).
6. **`push:`-triggered CI still active everywhere** (`swiftright` 91% push, `rustright` `main` 86% push, `legion` 45% push, `rightkit`/`playright`/`rightpass`/`zapfast`/`photocraft`/`gridcraft`): must be retired **only after** Script 3 (`gate run --to ci`) + `workflow_dispatch` inputs are live on each repo.

### 4.5 Critical Cache Misconfigurations Found
1. **`sccache` colliding with `gate-rustc`:** `rightpass/ci.yml` and `playright/ci.yml` pass `RUSTC_WRAPPER=sccache` directly into `rightkit-gate --to compile` (contributing to `playright-ci`'s repeated failures). `legion/ci.yml` and `ember/ci.yml` install `sccache-action` then set `RUSTC_WRAPPER=""` (wasted install); `legion/release-candidate.yml` still sets `RUSTC_WRAPPER=sccache`.
2. **Conditional push cache-disablement:** `rightkit/ci.yml` (5 jobs) explicitly disables cache on pushes (`restore-cache: ${{ github.event_name != 'push' }}`, `save-cache: ${{ github.event_name == 'workflow_dispatch' }}`).
3. **`cache-workspace-crates: false`:** Set in `rightpass/ci.yml` (3 jobs), `playright/ci.yml`, `swiftright/{ci,release-candidate}.yml`, and `legion/release-candidate.yml` (conflicting with `legion/ci.yml`'s `true` on the same `shared-key`).
4. **Uncached `GATE_HOME` + overly broad `"reads": ["."]`:** `GATE_HOME` is uncached in `legion`, `rightpass`, `playright`, and most `rightkit` workflows (`rightkit/ci.yml` saves `GATE_HOME` only on `push`, never `workflow_dispatch`). Meanwhile `legion/gate.json` and `playright/gate.json` use `"reads": ["."]` on nearly every check, invalidating Class A cache on every single commit anywhere in the repo.
5. **Completely uncached builds:** `rightkit/ci.yml` (`setup-go` `cache: false`, cold-compiling Go every run), `rightpass/{dev-build,web}.yml` and `playright/dev-build.yml` (zero Rust cache), and `package-manager-cache: false` across `legion`/`rightpass`/`playright`/`swiftright`/`ember` without a compensating pnpm store cache.

---

## 5. Prioritized Execution Plan & Realistic ETA to "Done"

| Phase | Scope | Status / ETA |
|---|---|---|
| **Phase 1 — Gate Binary (`bogusyogi/rustright`)** | Rev 5 3-command gate, 6 GPT fail-closed fixes, service-owned `--to ci`, observe-and-log `cache-anomalies.jsonl`, pure Go tests, 3/3 OS CI green (`6f4b722b`). | **DONE** |
| **Phase 2 — Dell + Mac Local Qualification & Cutover** | Add `linker = "lld-link.exe"` to Dell `~/.cargo/config.toml` (and `cargo-hakari` where shared), soak new binary in isolated `GATE_HOME` against one real app (`rightkit` or `legion`) on Dell & Mac, verify zero flashing windows & real `gh workflow run`, then cut over `C:\Program Files\RustRight\gate.exe` and `D:\RustRightGate\hooks\pre-push`. | **~1–2 hours** (once you approve host cutover) |
| **Phase 3 — Downstream Repo CI Standardization (Script 3 First!)** | Fix `gate.json` + `ci.yml` on `rightkit`, `legion`, `swiftright`, `rightpass`, `playright`: (a) wire `workflow_dispatch` with `expected_sha`/`expected_tree`/`gate_run_id`, (b) remove `sccache` collision & `cache: false` / `restore-cache != push` / `reads: ["."]` traps, (c) move misplaced checks (`core-tests`, duplicate `playright` build, `rightkit` preflight, redundant Windows Class A installs), (d) verify live `gate run --to ci`, **then** remove `push:` CI triggers. | **~4–6 hours** (1 focused session across the 5 core repos) |
| **Phase 4 — Anomaly Issue Filer + Cleanup** | Small standalone consumer (in Legion or scheduled script) that tails `GATE_HOME/logs/cache-anomalies.jsonl` and files deduplicated issues on **`bogusyogi/rustright`**; clean stale `.github/workflows` on `rustright` `main` and `sellright` Dependabot noise. | **~1–2 hours** |

**Total realistic ETA from right now to full end-to-end "done" across gate + Dell/Mac cutover + all core repos:** **~1 focused working day (~6–10 hours of execution, with zero blockers on the gate itself).**

---

## 6. Actionable Improvements Checklist & Branch Scope Status

*Everything scoped to `qualification/gemini` is completed directly on this branch. All host-level changes, cross-branch `main` cleanups, and downstream repository edits are intentionally marked **TBD** pending collective weigh-in across branches before touching shared machines or other repos.*

### Bucket 1: Inside `bogusyogi/rustright` (`qualification/gemini`)
- **[DONE]** **Anomaly deduplication & issue target ([audit.go](src/audit.go)):** Every record appended to `GATE_HOME/logs/cache-anomalies.jsonl` now carries `"issue_repo": "bogusyogi/rustright"` and a deterministic 16-hex `"anomaly_key"` (order-independent hash of workspace, step, and unexpected crate/reason pairs).
- **[DONE]** **Host-health hints in `gate doctor` ([cli.go](src/cli.go)):** Reports whether `lld-link.exe` is on `PATH` and configured in Cargo's config on Windows, and notes when caller `RUSTC_WRAPPER` is set (automatically scrubbed from gate steps by `stepEnv()`).
- **[DONE]** **Clean up `sample-app/steps.json` ([steps.json](sample-app/steps.json)):** Moved `tools`'s `cargo clippy` from `build` into `b`, and removed the redundant `cargo build --examples` from `main.tests` (`main.build` already compiles `--all-targets`).
- **[DONE]** **Fast Class A gate job in CI ([consolidated-gate-qualification.yml](../.github/workflows/consolidated-gate-qualification.yml)):** Added a fast `class-a` job (`gofmt`, `go vet`, `shellcheck`) gating the 3-OS `native` matrix (`needs: class-a`).
- **[TBD — on merge to `main`]** Delete the 6 stale lab workflows living on other branches (`before-the-fix.yml`, `gpt-*.yml`, `install-commands.yml`, `scratch.yml`) and make `main` `workflow_dispatch`-only.

### Bucket 2: Dell & Mac Host Speed + Live Cutover *(TBD — outside this branch, pending collective weigh-in)*
- **[TBD]** Enable `lld-link.exe` in Dell `~/.cargo/config.toml` (`[target.x86_64-pc-windows-msvc]\nlinker = "lld-link.exe"`).
- **[TBD]** Place `GATE_HOME` and `CARGO_HOME` on a Windows 11 Dev Drive (ReFS) + Defender exclusions.
- **[TBD]** On Mac Apple Silicon: keep built-in `ld_prime` (unset linker) and run `sudo spctl developer-mode enable-terminal`.
- **[TBD]** Soak the new binary in an isolated `GATE_HOME` against one real production app (`rightkit` or `legion`) on Dell & Mac, verify zero flashing windows + one live `gh workflow run`, then cut over `C:\Program Files\RustRight\gate.exe` and `D:\RustRightGate\hooks\pre-push`.
- **[TBD]** Optional `$0/mo` private-repo CI: self-hosted GHA runners on Dell Win11 + Mac Apple Silicon (`cirruslabs/tart` APFS ephemeral VMs), with Blacksmith PAYG (`$0–$30/mo`) for overflow.

### Bucket 3: Downstream Repo `gate.json` & CI Workflows *(TBD — outside this branch, pending collective weigh-in)*
*Strict migration rule: land **Script 3 (`gate run --to ci` + `workflow_dispatch` inputs `expected_sha`, `expected_tree`, `gate_run_id`) FIRST**, verify live, **then** remove `push:`/`pull_request:` CI triggers.*

- **[TBD]** **Caching fixes across `rightkit`, `legion`, `swiftright`, `rightpass`, `playright`:**
  - Remove `restore-cache: ${{ github.event_name != 'push' }}` / `save-cache: ${{ github.event_name == 'workflow_dispatch' }}` in `rightkit/ci.yml` (5 jobs).
  - Remove `sccache-action`, `SCCACHE_GHA_ENABLED`, and `RUSTC_WRAPPER=sccache` across `legion`, `rightpass`, `playright`, `swiftright`, `ember`.
  - Flip `cache-workspace-crates: false` → `true` (`rightpass`, `playright`, `legion/release-candidate.yml`, `swiftright`).
  - Cache `GATE_HOME`, pnpm store, and Go build cache cleanly; replace `"reads": ["."]` in `legion/gate.json` and `playright/gate.json` with narrow paths.
  - Benchmark **`Hurry`** (`attunehq/hurry`) on one ephemeral CI runner as a package-level upgrade over `Swatinem/rust-cache` (no `RUSTC_WRAPPER` conflict).
- **[TBD]** **Missed / duplicated / misplaced checks across core repos:**
  - `rightkit`: add `scripts/preflight.mjs` to local Class A; stop installing Rust+Zig+Go & cold-compiling Go (`cache: false`) inside `hygiene` Class A.
  - `legion`: move 20-min Python `core-tests` out of Class A into `tests`; remove hardcoded `if [[ "true" == "true" ]]`; stop re-installing Class A scan tools inside Windows/macOS compile jobs; add `cargo doc --no-deps`; switch from `rightkit-gate` to RustRight `gate`.
  - `playright`: remove duplicated `cargo build --release -p playright-engine -p playright-stream-server` + `stage-sidecars.mjs` from `b`; add `"systems": ["windows"]` to NSIS `package`; add `cargo audit`/`deny`/`tsc`/`brand:check` to Class A; pass `--lib --bins --tests` to `tests`; gate & cache `dev-build.yml`.
  - `rightpass`: add `gate.json`; fix `push: [main]` → `master`; remove duplicate `clippy` from `scripts/dev-app.sh`; gate & cache `dev-build.yml`/`web.yml`/`extension.yml` behind Class A.
  - `swiftright`: add Class A (`actionlint`, `shellcheck`, `cargo fmt`, `cargo deny`, `cargo audit`) and Class B (`clippy`, `doc`); avoid re-downloading Swift 6.4.0 MSI on every Windows run.
  - Shared Rust optimizations: drop standalone `cargo check` wherever `clippy` or `build` runs; add `cargo-machete` to Class A; add `cargo-hakari` (`workspace-hack`) + align shared `Cargo.lock` versions to maximize `seed()` hit rates; add `[profile.dev.package."*"] debug = false` & `lto = "thin"`; evaluate `cargo-nextest`.
  - App forks (`zapfast`, `photocraft`, `gridcraft`) & `sellright`: move `fmt`/static checks into fast Class A; stop compiling `cargo-audit` from source every run (`zapfast`); pin reusable workflows instead of `@main`; stop weekly Dependabot `github_actions` failures on `sellright`.

### Bucket 4: Automated Cache-Anomaly Issue Filer *(TBD — outside the gate binary)*
- **[TBD]** Standalone consumer (in Legion or a scheduled script) that tails `GATE_HOME/logs/cache-anomalies.jsonl` and files deduplicated GitHub issues against **`bogusyogi/rustright`** using `anomaly_key`.

