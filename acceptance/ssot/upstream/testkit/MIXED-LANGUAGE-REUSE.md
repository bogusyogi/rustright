# Mixed frontend/Rust reuse: what is supported and what must change

Reviewed production source: [`88407aabfd35e36a0c3b1d59622ce12b910d6e04`](https://github.com/bogusyogi/rustright/tree/88407aabfd35e36a0c3b1d59622ce12b910d6e04).

**The gate can reuse Rust after an independent frontend source edit, but the configuration must describe the actual dependency boundary. That is not a promise that every file called “frontend” can change without recompiling Rust.** Shared setup, global context, and compile-time embedded assets are distinct cases.

## 1. What the planner actually keys

[`workspacePlan`](https://github.com/bogusyogi/rustright/blob/88407aabfd35e36a0c3b1d59622ce12b910d6e04/qualification-gate/src/pipeline.go#L36-L120) uses a step's explicit `reads`; otherwise it inherits the workspace's `reads`. It hashes the committed objects for those paths, the command, workspace identity, and extra context. Therefore a frontend-only edit can leave a Rust step's key unchanged even within the same workspace.

There are two additional dependencies that narrow `reads` does not remove:

| Dependency | Current behavior | Consequence |
|---|---|---|
| Workspace setup | Every step includes the full list of workspace setup keys. Setup integrity also gates reuse. | A frontend-only setup change, or missing setup output, can invalidate Rust even if Rust's own reads are narrow. |
| Workspace context | Every step receives the context for its workspace directory. Global declared environment and fingerprints are included in that context. | A frontend-specific global variable or tool fingerprint can invalidate Rust. |

The setup dependency is explicit in [`pipeline.go:40–52,101–108`](https://github.com/bogusyogi/rustright/blob/88407aabfd35e36a0c3b1d59622ce12b910d6e04/qualification-gate/src/pipeline.go#L40-L108). Setup keys themselves include the command, reads, declared outputs, context, and preceding setup keys: [`setup.go:114–123`](https://github.com/bogusyogi/rustright/blob/88407aabfd35e36a0c3b1d59622ce12b910d6e04/qualification-gate/src/setup.go#L114-L123).

This is conservative dependency handling. Deleting setup or context from all keys would make genuine generated-input changes eligible for stale reuse.

## 2. Safe configuration correction for independent frontend assets

Independent frontend work belongs in an ordinary step with frontend-only reads. Its outputs should be published under `GATE_TARGET_DIR` and declared as outputs. Rust gets its real compiler inputs. Packaging reads every committed input affecting the bundle, including frontend and Rust inputs where it consumes both.

The following are example **workspace sections**, using application-supplied scripts with these explicit contracts:

- `tools/frontend-check.mjs` validates frontend sources.
- `tools/frontend-build.mjs --out generated/web` writes a source-copy-relative setup output; `--out-target web` instead writes under `GATE_TARGET_DIR/web`.
- `tools/package.mjs` consumes the admitted frontend and Rust outputs and writes `GATE_TARGET_DIR/bundle` without hidden compilation.

The executable test fixtures in `mixed_reuse_test.go` implement the same boundary using the shipped probe, so the process lane does not require Node or a full application.

### Before: unrelated frontend generation is shared workspace setup

```json
{
  "id": "desktop",
  "dir": ".",
  "reads": ["frontend", "Cargo.toml", "Cargo.lock", "rust-toolchain.toml", "crates", "tools", "packaging"],
  "setup": [
    {
      "cmd": "node tools/frontend-build.mjs --out generated/web",
      "reads": ["frontend", "tools/frontend-build.mjs"],
      "outputs": ["generated/web"]
    }
  ],
  "b": [
    {
      "cmd": "node tools/frontend-check.mjs",
      "reads": ["frontend", "tools/frontend-check.mjs"]
    }
  ],
  "build": [
    {
      "cmd": "cargo build --workspace --offline --locked --release",
      "reads": ["Cargo.toml", "Cargo.lock", "rust-toolchain.toml", "crates"],
      "outputs": ["release/desktop{exe}"]
    }
  ],
  "package": [
    {
      "cmd": "node tools/package.mjs",
      "reads": ["frontend", "Cargo.toml", "Cargo.lock", "rust-toolchain.toml", "crates", "tools", "packaging"],
      "outputs": ["bundle"]
    }
  ]
}
```

Here frontend changes alter a setup key included in the Rust key. Narrow Rust reads alone cannot prevent that rebuild.

### After: independent frontend generation is an ordinary step

```json
{
  "id": "desktop",
  "dir": ".",
  "reads": ["frontend", "Cargo.toml", "Cargo.lock", "rust-toolchain.toml", "crates", "tools", "packaging"],
  "b": [
    {
      "cmd": "node tools/frontend-check.mjs",
      "reads": ["frontend", "tools/frontend-check.mjs"]
    },
    {
      "cmd": "node tools/frontend-build.mjs --out-target web",
      "reads": ["frontend", "tools/frontend-build.mjs"],
      "outputs": ["web"]
    }
  ],
  "build": [
    {
      "cmd": "cargo build --workspace --offline --locked --release",
      "reads": ["Cargo.toml", "Cargo.lock", "rust-toolchain.toml", "crates"],
      "outputs": ["release/desktop{exe}"]
    }
  ],
  "package": [
    {
      "cmd": "node tools/package.mjs",
      "reads": ["frontend", "Cargo.toml", "Cargo.lock", "rust-toolchain.toml", "crates", "tools", "packaging"],
      "outputs": ["bundle"]
    }
  ]
}
```

With intact outputs and unchanged context, a frontend-only change runs the affected frontend and packaging steps while retaining Rust. A packaging-only change runs packaging. A Rust source change runs Rust and its affected packaging work. Every generator, configuration file, lockfile, build script, and compile-time included file must appear in the relevant declared input set; this example's directory layout is not a universal input list.

If frontend dependencies require their own setup, a separate frontend workspace can keep that setup out of the Rust workspace's key. Generated values actually consumed by Rust remain Rust dependencies. The current schema does not provide a general per-step setup-dependency list.

## 3. A concrete missing-input defect in the repository's application fixture

The published application fixture already places the frontend build in `b` and assigns narrow Rust reads: [`fixture-app/gate.json:64–90`](https://github.com/bogusyogi/rustright/blob/88407aabfd35e36a0c3b1d59622ce12b910d6e04/qualification-gate/fixture-app/gate.json#L64-L90). The shared-setup example above explains a different problematic configuration; it is not a claim that this fixture currently declares frontend setup.

Its Rust source explicitly compiles in two files outside that Rust read set:

```rust
const LEGAL_MANIFEST_JSON: &str = include_str!("../../legal/legal-manifest.json");
const LEGAL_CONTRACT_JSON: &str = include_str!("../../src/generated/legal-contract.json");
```

Source: [`src-tauri/src/services.rs:56–59`](https://github.com/bogusyogi/rustright/blob/88407aabfd35e36a0c3b1d59622ce12b910d6e04/qualification-gate/fixture-app/src-tauri/src/services.rs#L56-L59).

The Rust reads are currently `Cargo.toml`, `Cargo.lock`, `rust-toolchain.toml`, `crates`, and `src-tauri`. A change to either embedded file can therefore leave the gate's Rust key unchanged. Packaging includes `src` and `legal`, but rerunning packaging does not repair an executable compiled with old embedded values. This is a source-established invalidation risk; it has not been reproduced by compiling the full application during the Rust hold.

**The targeted correction is to add these two paths to the Rust build step's reads:**

```json
"reads": [
  "Cargo.toml",
  "Cargo.lock",
  "rust-toolchain.toml",
  "crates",
  "src-tauri",
  "legal/legal-manifest.json",
  "src/generated/legal-contract.json"
]
```

The proposed change is supplied as [`patches/fixture-app-embedded-inputs.patch`](patches/fixture-app-embedded-inputs.patch). Both paths are declared in this checkout. This two-path correction addresses the explicit `include_str!` inputs identified here; it is not a complete audit of every application generator or macro input.

### The actual Tauri fixture is different from the independent-assets toy

The fixture sets `frontendDist` to `../dist` and names `pnpm build` as `beforeBuildCommand`: [`tauri.conf.json:7–10`](https://github.com/bogusyogi/rustright/blob/88407aabfd35e36a0c3b1d59622ce12b910d6e04/qualification-gate/fixture-app/src-tauri/tauri.conf.json#L7-L10). It also uses [`tauri::generate_context!()`](https://github.com/bogusyogi/rustright/blob/88407aabfd35e36a0c3b1d59622ce12b910d6e04/qualification-gate/fixture-app/src-tauri/src/lib.rs#L165-L171).

Those declarations require inspection of the generated/embedded asset dependency before promising that arbitrary UI edits can retain the Rust binary. The two explicit legal includes already prove that some files shared with the renderer are Rust inputs. The native toy first uses an independent frontend file, then deliberately embeds it with `include_str!`; it demonstrates both sides of the contract without pretending to qualify the full Tauri application.

If a product requirement demands a permanently unchanged Rust binary after every UI edit, the application must load those changing assets independently of Rust compilation. That is an application architecture requirement, not something a cache key should hide.

## 4. Global environment and fingerprint limitation

[`Config.context`](https://github.com/bogusyogi/rustright/blob/88407aabfd35e36a0c3b1d59622ce12b910d6e04/qualification-gate/src/config.go#L620-L667) adds all top-level `fingerprints` and all declared `env` values to each directory's context. It also records the Rust toolchain and machine Cargo configuration. Splitting frontend and Rust workspaces does not by itself scope global variables or fingerprint declarations.

For example, a global declared frontend theme variable or Node-version fingerprint can invalidate Rust although its source bytes have not changed. Avoiding that while preserving correctness requires scoped declarations and matching execution environments: workspace/step inputs must describe exactly which variable/tool identities are allowed to influence the step. The old global declaration should remain the default until explicitly narrowed. A key-only deletion would allow an observable environment change without invalidation.

This kit makes no production schema change. It tests narrow source-file reuse and records this limitation explicitly.

## 5. What the new journeys prove

| Journey | Proof and boundary |
|---|---|
| `TestMixedStepSelectionAndArtifactReuse` | Real CLI and services, exact independent probe counts, actual files and hashes. Proves selective step execution and artifact reuse. Its Rust-labelled probe does not invoke a Rust compiler. |
| `TestMixedWorkspaceSetupInvalidation` | Diagnoses the unwanted setup-driven rebuild, then changes the same fixture to an ordinary frontend step and checks that a subsequent frontend-only edit preserves Rust. Reproducing the first half is not counted as satisfying frontend isolation. |
| `TestNativeFrontendRustInvalidation` | Real Cargo artifact records and executed binaries; independent frontend edit must not execute the Rust build step or rewrite the executable; Rust edit must change executable behavior; embedded frontend edit must compile Rust and change its output. |
| `TestNativeCrossWorkspaceReuse` | Two small Cargo roots share a path dependency. Captures the step environment, checks one shared build directory and separate final outputs, verifies the same unchanged reused library, then changes the shared source and checks both real executables. |

The native commands use `cargo build --offline --locked --release --message-format=json-render-diagnostics`. The fixtures contain only local packages and explicit version-4 lockfiles, so they need no package download or full application build. All compilation is requested through the actual gate. Cargo's emitted artifact records are combined with independent file evidence and executed outputs; the assertions do not rely solely on the gate's cache counters.

These are functional reuse/correctness journeys. They do not compare elapsed time against unguarded Cargo, run an archive benchmark, or impose a speed-race threshold.

**Native execution remains pending while the Rust hold is active.** Selecting the native lane requires its tools and fails if they are unavailable. Running only the process lane produces partial qualification. The runner's recorded summary is authoritative for which journeys actually executed and passed; compiling the Go test binary or passing the probe journeys is not native qualification.
