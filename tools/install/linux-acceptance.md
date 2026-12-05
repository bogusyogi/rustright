# Linux acceptance harness (container only)

`linux-acceptance.sh` installs the real, already-compiled `rustright-broker` and `rustright` binaries under one owned
prefix inside a disposable container, starts the real broker from that prefix, reads it back, runs a real command (the
real RightKit gate, or a real HeardRight build) through it, stops it and removes the prefix.

It is **not** the production Linux installer. Production Linux builds go through the gate with no broker
(BROKER-CONTRACT BR20, R2; "Linux normally does not need a broker" is not "a broker is not allowed on Linux"). This
harness exists so the box owner can satisfy the mandatory acceptance of a real gate, installed broker and complete
HeardRight build before publication. It uses no Mac/Dell service manager, does not call `rustright-install` with a
`--platform linux` it does not support, holds no production credentials, copies no production key, and installs no
fake binary, fake service, mock broker or toy app. A script run here proves nothing about Mac or Dell.

Authored as source only. Nothing in this file or the script has been run, syntax-checked or accepted. Root alone
executes it after the candidate is frozen and records the evidence.

## What it needs (all supplied by root, none invented here)

| Input | Where it comes from |
|---|---|
| `--broker-bin`, `--client-bin` | Absolute paths of real compiled ELF binaries from the frozen RR candidate (regular files, symlinks refused). |
| `--broker-sha256`, `--client-sha256` | The frozen candidate's digests. The install refuses any byte difference, before and after the copy. |
| `--source-revision` | The full 40-digit RR commit the binaries were built from. Recorded, not guessed. |
| `--source-tree-clean` (optional) | Pass only if the candidate receipt says the build tree was clean; recorded in `runtime-manifest.json` as `sourceTreeClean` (absent means `false`). |
| `--config` | A real broker `config.json` for this container (see "Config" below). The harness never writes or edits broker config. |
| `--prefix` | Absolute, canonical, at most 60 characters, directory name `rustright-acc-*`, parent without symlinks. |
| `--gate-entry` (readback) | The installed gate entry file, which must equal the config's `admission.trustedEntry` path and sha256. |

## Layout (everything below the prefix; nothing outside)

The runtime directory has the same shape the real installer stages (`runtime.rs` `write_binary` 0555, `write_manifest` 0444):

```
<prefix>/.prefix-marker                 ownership marker; required for every command and for removal
<prefix>/runtime/rustright-broker       copied bytes, digest-checked, mode 0555
<prefix>/runtime/rustright              copied bytes, digest-checked, mode 0555 (first on PATH for every installed-runtime process)
<prefix>/runtime/runtime-manifest.json  schema rustright.build-control.runtime.v2: version, clientDigest, brokerDigest,
                                        sourceRevision, sourceTreeClean, contentDigest, clientBinary, brokerBinary
<prefix>/control/config.json            the supplied config, mode 0600 (broker.controlRoot is this directory)
<prefix>/control/attestation/key.json   container-local key written by the broker itself, mode 0600
<prefix>/data/                          broker.externalRoot.path (the config's receipts directory lies inside it)
<prefix>/data/agent-bin/                the broker's job PATH prefix (<externalRoot>/agent-bin): cargo, rustc, rustdoc, rustup,
                                        rustright (all mode 0755, #!/bin/sh) and .rightkit-managed-agent-shims.json (0644)
<prefix>/run/broker.json                live-process record written by `start`
<prefix>/logs/                          broker.stdout.log, broker.stderr.log
<prefix>/evidence/                      enrollment (public), data-root probe, doctor, list, readback, run, stop records
<prefix>/install-manifest.json          persisted install manifest (+ install-manifest.sha256), mode 0444
```

Every installed-runtime process (broker, client, the command given to `run`) starts under `env -i` with
`PATH=<prefix>/runtime:/usr/local/bin:/usr/bin:/bin`, `RUSTRIGHT_RUNTIME_ROOT=<prefix>`, `RUSTRIGHT_CONTROL_ROOT=<prefix>/control`,
`RUSTRIGHT_DATA_ROOT=<externalRoot.path>` and `RUSTRIGHT_BUILD_BROKER_SOCKET=<config unixSocket>`.

## Agent shims (`<externalRoot>/agent-bin`)

The broker builds every job's PATH as `<externalRoot>/agent-bin:<registered toolchain bin>:<ambient PATH>`
(`job_service/service.rs` `agent_bin` at 822, `path_value` at 1820) and strips every `CARGO*` and `RUST*` variable except
`RUSTRIGHT_*` from adapter jobs. A `cargo` that `tauri build` spawns inside a broker job therefore resolves through that
PATH. With no `agent-bin`, it is the real toolchain `cargo`: it runs outside the broker, in the snapshot's default target
directory, with no sccache, and a broker-owned build cannot be shown. Production creates `agent-bin` in
`rustright-install` (`shims.rs`, called from the cutover). That crate supports only `darwin` and `win32` (its
`node_platform` maps every non-Windows platform to `darwin`, which would omit the endpoint line) and is not part of this
harness, so `install` writes the shims itself, after the data-root probe:

- **Text.** Exactly what `rustright_cli::install::plan_shim_install` plans for a POSIX platform other than darwin
  (`rustright-cli/src/install.rs:203-225`): `#!/bin/sh`, the marker line `# rustright.build-control.agent-shims.install.v1`,
  `if [ -z "$RUSTRIGHT_BUILD_BROKER_SOCKET" ]; then export RUSTRIGHT_BUILD_BROKER_SOCKET='<socket>'; fi`,
  `export RUSTRIGHT_MANAGED_AGENT_SHIM='<name>'` (the `rustright` entry instead runs
  `unset RUSTRIGHT_MANAGED_AGENT_SHIM RIGHTKIT_MANAGED_AGENT_SHIM`), then `exec '<prefix>/runtime/rustright' "$@"`, with the
  same POSIX single-quote escaping. The ownership manifest `.rightkit-managed-agent-shims.json` is written last, with the
  product's field order, from `shim_manifest` (`schema`, `installRoot`, `executable`, `pathPrecedence`, `links`,
  `guarantee`, `marker`, `platform` = `linux`, `runtimeCurrent`, `nodePath`).
- **Names.** The manifest's links: `cargo`, `rustc`, `rustdoc` (the three the broker config's `shims` registers and the
  nested build needs), `rustup` (an `INSTALLED_MANAGED_SHIMS` member; the managed client refuses what it must not run, so a
  `rustup` on the job PATH cannot reach a real toolchain, which is the product's guarantee), and `rustright` (the client
  entry the product also installs next to the tool shims). Nothing else is written: the product's `NATIVE_WINDOWS_SHIMS`
  `.exe`/`.cmd` forms do not apply.
- **One deliberate difference.** The product's default endpoint is `<agent-bin>/../broker.sock`. Here `agent-bin` sits in the
  data root, so that is `<prefix>/data/broker.sock`, not the socket. The harness writes the config's `unixSocket`. The line
  is only a fallback: the broker always sets `RUSTRIGHT_BUILD_BROKER_SOCKET` in a job's environment (`service.rs:6245-6246`)
  and the adapter environment keeps `RUSTRIGHT_*`.
- **Recorded and re-checked.** The install manifest's `agentBin` object holds the directory, runner, endpoint, the sha256 of
  every shim and of the ownership manifest, and the source note. Every command that loads the install (`start`, `readback`,
  `run`, `stop`, `status`) refuses unless the directory holds exactly those entries, as regular files with those modes and
  those bytes; an extra file would sit first on every job PATH. `readback` copies the digests into its evidence record.

What the nested client finds without `RUSTRIGHT_RUNTIME_ROOT`, `RUSTRIGHT_CONTROL_ROOT` or `RUSTRIGHT_DATA_ROOT` (O8):

- **Socket:** the broker's injected `RUSTRIGHT_BUILD_BROKER_SOCKET`; if absent, the shim's fallback line. No root variable is needed.
- **Runtime identity:** the client reads `runtime-manifest.json` beside its own executable (`runtime.rs` `default_manifest_path`).
  The shim execs `<prefix>/runtime/rustright`, so this is the installed manifest whatever the environment holds.
- **Cutover fence:** `client_root` is then the parent of that directory, `<prefix>`, so the fence search covers `<prefix>`
  but not `<prefix>/control` (the control-root candidates are listed only from the root variables). A Linux host has no
  cutover, so no fence file is ever written and this changes nothing here; it is not a harness matter.
- **`doctor`** run by a client with `RUSTRIGHT_CONTROL_ROOT` set reports `<prefix>/control/agent-bin` (the client's idea of the
  directory), not `<prefix>/data/agent-bin` (the broker's). The line reads "unreadable" or empty; healthy is only `reachable`
  and READY, so readback is unaffected. The two directories are two different product defaults (see the report to root).

The install manifest (`rustright.linux-acceptance-install/1`) records: source revision, both binaries' path, sha256 and
size, the client's `--version`, the config's path and sha256, socket, external root and pinned `trustedEntry`, the
public attestation enrollment digest, the agent shims (see above), the actual process owner (uid, gid, user), host kernel, whether container markers
exist, and the sha256 of the harness script itself. It states `nonProduction: true`. The broker binary has no version
flag, so its identity is `sourceRevision` plus sha256; the harness never runs the broker with an unknown argument
(it would be read as the config path).

## Config

The config must already be the real candidate config for this container (the harness never writes or edits broker
config; generating a valid one, with tools, defaults and the rest, is the real installer's or root's job). The
install refuses unless, at these exact JSON paths:

- `schemaVersion`, when present, is 2;
- `broker.controlRoot` is present and equals `<prefix>/control`;
- `broker.externalRoot.path` is `<prefix>/data` or inside it;
- `unixSocket` is inside `<prefix>/control` and at most 100 characters;
- `broker.activationFencePath` (required by schemaVersion 2) and `broker.stateFile` are inside `<prefix>/control`;
- `broker.receiptsDir` is inside `broker.externalRoot.path`; `broker.tempRoot`, when present, is inside the prefix;
- none of those paths contains `..`.

`admission.trustedEntry`, when present, is recorded in the manifest. Without it, `readback --gate-entry` refuses
(the gate cannot be admitted); without `--gate-entry`, readback prints `GATE PIN NOT CHECKED` and records
`gatePinChecked=false`. Nothing is silently skipped. The broker itself validates everything else at start and refuses a bad config.

## Procedure

```sh
H=tools/install/linux-acceptance.sh
P=/opt/rustright-acc-1                      # any canonical path named rustright-acc-*

bash $H install  --prefix $P --broker-bin <abs> --client-bin <abs> \
     --broker-sha256 <64 hex> --client-sha256 <64 hex> --source-revision <40 hex> --config <abs config.json>
bash $H start    --prefix $P [--toolchain-path <dir>]... [--env RUSTUP_HOME=<dir>] [--env CARGO_HOME=<dir>]
bash $H readback --prefix $P --gate-entry <abs gate entry>
bash $H run      --prefix $P [--path-append <dir>]... [--pass NAME]... -- <the real gate or build command>
bash $H readback --prefix $P --gate-entry <abs gate entry>      # same pid and start time as before
bash $H run      --prefix $P ... -- <the same command again>    # warm repeat
bash $H readback --prefix $P --gate-entry <abs gate entry>
bash $H stop     --prefix $P
bash $H uninstall --prefix $P --archive-evidence <new abs dir outside the prefix>
```

What each step proves, and no more:

- `install`: bytes in `<prefix>/runtime` equal the frozen digests; the broker's own `--generate-attestation-key` ran for the
  container control root (key id and public key only; output refused if it carries a secret-looking field; nothing under
  the control root is group or world accessible); the broker's own `--probe-data-root` passed on the external root; the
  installed client answered `--version`; the agent shims were written and their digests recorded; the manifest and its
  digest were written. It starts nothing.
- `start`: launches `<prefix>/runtime/rustright-broker <prefix>/control/config.json` in its own session under the
  environment above plus explicit `--toolchain-path` entries. The only other variables it can add are `RUSTUP_HOME`,
  `CARGO_HOME`, `RUSTUP_TOOLCHAIN`.
  It waits (bounded, default 60 s) until the configured socket is bound **and held by that pid**, then records pid,
  session id, process start ticks, uid, the digest of the executing image (`/proc/<pid>/exe`) and argv in
  `run/broker.json`. It refuses unless the running image digest equals the manifest digest.
- `readback`: re-proves, from `/proc`, that the recorded pid is the same process (start ticks), runs the installed
  image whose digest equals the manifest, and holds the socket; the runtime manifest digests and `contentDigest` still
  equal the files on disk; the agent-bin directory still holds exactly the recorded shims; runs the installed client's `--version`,
  `doctor --json` (must show `broker.reachable` true, `broker.phase` READY and `broker.capabilities` listing
  `snapshot-readonly-v1`, `stage-grant-v1`, `snapshot-adapter-v1`) and
  `list` through a clean environment; with `--gate-entry`, checks path and sha256 against `admission.trustedEntry`.
  Writes `evidence/readback-*.json`.
- `run`: refuses unless the broker identity checks pass, runs the command with `env -i` (PATH starting at
  `<prefix>/runtime`, the root variables above, plus only variables named by `--pass`; names containing KEY, TOKEN, SECRET,
  PASSWORD, CREDENTIAL, SIGN or CERT are refused), then re-checks that the same broker process (same pid and start
  ticks) is still serving. It returns the command's exit code and writes `evidence/run-*.json`. The gate is expected to
  reach the broker through the installed client found first on `PATH` (`RUSTRIGHT_BUILD_BROKER_SOCKET` points it at the
  config's socket); no build-tree path is ever on `PATH`.
- `stop`: verifies identity, sends SIGTERM only to the recorded broker, waits up to 45 s (a broker that does not exit
  is reported and left running, which is a BR2 finding; `--force-kill` is an explicit, recorded operator choice),
  then proves no process of the broker's session survives.
- `uninstall`: refuses without the marker, if the broker or any of its session survives, or if the prefix is not owned
  by the current user; `rm -rf --one-file-system` on the prefix only; optional evidence archive to a new directory.

All waits are bounded, `set -euo pipefail` and `umask 077` apply throughout, install failure removes only the prefix
that this same command created, and there is no `sudo`, no root-evasion flag and no option to skip a check. The
process owner is whoever runs the script; it is recorded, not changed.

Container requirement: run the container with an init process (for example `docker run --init`) so a killed broker is
reaped; otherwise its zombie remains until the container ends. Zombies are treated as not running.

## What root still has to do (not done by this harness, not claimed)

1. Freeze the RR candidate, build the real binaries, and supply their digests and the 40-digit revision.
2. Supply a real container config and the real gate entry (the RightKit lane's candidate gate), pinned in
   `admission.trustedEntry`; the pin is acceptance-scoped, not production trust or a published qualification (BR30).
3. Run the sequence above; keep the evidence directory; run the real, complete HeardRight build through
   `run` using the root-owned runbook. A direct `rustright cargo` call without the gate's `callingGate` is refused on
   a host with a trusted entry, so it is not an acceptance substitute.
4. Native Mac and Dell runs remain required for any platform-specific claim.

## Source evidence for the harness's assumptions

Read at the committed base `e043a5e42026de71ca369fcc24435cc5cab7ef71` (`git show`), not the working copy, because other lanes are
editing `config.rs`, `runtime.rs` and `bootstrap.rs`. The first draft of this harness had three of four wrong; corrected here.

1. **Config keys (corrected).** `crates/rustright-config/src/config.rs`: top-level keys at 49-72 (`unixSocket`, `broker`, `admission`);
   `validate_broker_config` 1377-1452: `broker.externalRoot.path` 1399, `broker.controlRoot` optional and defaulting to the external
   root 1400-1403, `broker.stateFile` and `broker.activationFencePath` inside the control root 1412-1419 (the fence is required),
   `broker.receiptsDir` inside the external root 1413, `unixSocket` inside the control root 1452; `admission.trustedEntry`
   `{path, sha256}` 1726-1750. The draft put the socket in `run/` and searched keys anywhere in the JSON; both were wrong.
2. **Client discovery (corrected).** The client finds the broker through `RUSTRIGHT_BUILD_BROKER_SOCKET`
   (`rustright-cli/src/client.rs:155-157`, `rustright-config/src/managed_roots.rs:200-215`), else `<control root>/broker.sock`
   where the control root is `RUSTRIGHT_CONTROL_ROOT` (`managed_roots.rs:127`; on non-Mac/Windows it defaults to the data root).
   `RUSTRIGHT_BUILD_BROKER_CONFIG` is not referenced in `cli.rs`, `client.rs` or `doctor.rs`. `doctor --json` carries
   `broker.reachable`, `broker.phase`, `broker.capabilities` (`doctor.rs:362-371`); healthy means reachable and READY (`doctor.rs:103-105`).
3. **Attestation (confirmed, with a limit).** The key is `<control root>/attestation/key.json`, generated owner-only, never
   overwritten; the enrollment record printed is `{keyId, publicKey, path, createdAt}` (`rustright-broker/src/job_service/attestation.rs:15,
   62-85`); the broker loads it from its configured control root (`job_service/service.rs:814`). `bootstrap.rs` writes no
   enrollment and no trust record, so nothing broker-side enrolls this key anywhere. Making the gate trust `keyId`/`publicKey` is the
   RightKit lane's step; the harness only records the public record in `evidence/attestation-enrollment.json`.
4. **Runtime identity (corrected).** The broker reads `runtime-manifest.json` beside its own executable
   (`rustright-broker/src/server/broker.rs:94,312-315`) and the client beside its own (`rustright-cli/src/runtime.rs:29-35`); a missing
   file silently yields the unpackaged `source` identity (`server/identity.rs` and `rustright-protocol/src/identity.rs:91-97`), which would
   not prove the candidate digests. The harness therefore writes the manifest the installer writes (`rustright-install/src/runtime.rs:194-210`,
   `contentDigest` by `digest_tree` 398-412). The client re-execs onto `<runtime root>/runtime/rustright` after a runtime change
   (`rustright-cli/src/cli.rs:202,520`, `managed_roots.rs:147-150`); with `RUSTRIGHT_RUNTIME_ROOT=<prefix>` that is the installed client itself.

5. **Agent shims (added).** Text and names: `rustright-cli/src/install.rs:60-69` (`shim_manifest`), `146-232` (`plan_shim_install`),
   `rustright-cli/src/shims.rs:23` (`INSTALLED_MANAGED_SHIMS`). Writer: `rustright-install/src/shims.rs` (`plan_for`, `apply`), with
   `node_platform` mapping non-Windows to `darwin`. Broker side: `service.rs:822` (`agent_bin`), `1820` (`path_value`), `6245-6258`
   (socket injection; `CARGO` for external jobs), `2901-2912` (`adapter_environment`). Client side: `cli.rs:55-70` (`select_mode`:
   the shim environment variable selects managed mode), `686-693` (`managed_flow`), `runtime.rs:29-35`. A change to
   `plan_shim_install` is not seen by the harness: after any such change the Python `agent-shims` block in the script must be
   compared with it by hand.

Remaining unverified (fail-closed or root's step): that the shims, run as a nested client inside a real broker job, are
admitted and run the registered cargo (proposed check: `env -i PATH=<prefix>/data/agent-bin:/usr/bin:/bin <prefix>/data/agent-bin/cargo --version`
from a directory the broker accepts as a workspace, once with and once without `RUSTRIGHT_BUILD_BROKER_SOCKET`, which also
exercises the fallback line; and a nested `cargo` inside a real adapter job must show a broker job id, not a real-cargo child); that the real config validates and the broker reaches READY on this
container (the broker decides at start); the RightKit gate's enrollment of the attestation key; and how the real gate sets
`callingGate` and reaches the installed client, which is the RightKit lane's call edge.
