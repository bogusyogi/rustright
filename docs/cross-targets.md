# Cross-target checks

Adrian, 2026-11-02: every gate run, on every host, checks every crate for Linux, macOS and Windows. The host builds and tests its own OS; for the other
two the gate sends `cargo clippy --target <triple> -p <crate> --no-deps --all-targets <features> --locked -- -D warnings` through the broker.

| Host | Native (`defaults.targetTriple`) | Cross targets the gate sends |
|---|---|---|
| Mac | `aarch64-apple-darwin` | `x86_64-unknown-linux-gnu`, `x86_64-pc-windows-gnu` |
| Dell | `x86_64-pc-windows-msvc` | `x86_64-unknown-linux-gnu`, `aarch64-apple-darwin` |

## What the broker does (`rustright-policy` `cross_target`)

- A cross target is one of `x86_64-unknown-linux-gnu`, `aarch64-apple-darwin`, `x86_64-pc-windows-gnu` other than `defaults.targetTriple`. It must be
  in `defaults.targetTriples` like any target, and it only checks: `cargo check` or `cargo clippy`. A build, test or run for it is refused
  (`RK_TARGET_NOT_REGISTERED`), and so is any cross request on a broker without `defaults.crossCcDir`.
- The broker sets `CC_<triple>`, `CXX_<triple>` and `AR_<triple>` (triple lower-case, `-` as `_`, as the `cc` crate reads them) in a cross job's
  environment, naming `cc-<triple>`, `cxx-<triple>` and `ar-<triple>` (`.cmd` on Windows) in `defaults.crossCcDir`. The request never names a compiler.
- `HANDSHAKE.capabilities` carries `cross-target-check-v1` only when both cross targets of the host are registered and all six wrappers are regular
  files. Otherwise the broker logs `CROSS_TARGETS_UNAVAILABLE` (with the reason) at start, and the gate plans no cross scans on that host.

## Provisioning a host

1. The zig cross C toolchain (0.14.1, sha256-pinned in RightKit `ci/zig.json`), into the data root's tools:
   - Mac: `node /Volumes/D/claude/rightkit/scripts/ci/provision-zig.mjs /Volumes/D/.rightkit-managed/tools/zig`
   - Dell: `node D:\Claude\rightkit\scripts\ci\provision-zig.mjs D:\.rightkit-managed\tools\zig`

   It prints the wrapper directory (`RIGHTKIT_CROSS_CC_DIR`); that path is `defaults.crossCcDir`.
2. The two Rust targets, through the broker: `rustright rustup target add <triple>` for each cross target of the host.
3. The config, at the next cutover, with `--config-next` (release migration `cross-targets`): `defaults.targetTriples` gains the two cross targets
   and `defaults.crossCcDir` names the wrapper directory.
4. Check: the broker's `HANDSHAKE` lists `cross-target-check-v1`; if not, the event log's `CROSS_TARGETS_UNAVAILABLE` line says what is missing. Then
   tell the gate owner (rkn), who turns cross scans on for broker hosts.
