# Attested runs: adapters, signed provenance, input boundary

Status: contract, 12 October 2026. Source written against it is UNCOMPILED and UNTESTED until a local build and test run
it (builds and installs were paused when it was written). Nothing here is installed. A consumer
must treat the capability as absent until a receipt carrying a valid `provenance` envelope from a
pinned key is observed on that host.

Asked for by the Legion audit (consumer: `legion/engine/crates/legion-audit/src/native_providers/
legacy_checks/disposable_copy.rs`) under Adrian's instruction of 12 October 2026, 12:11 UTC.

## 1. What an attested request is

Any root request that carries an `attestation` object. It may be a Cargo request (`MANAGED_AGENT`,
shim `cargo`) or an adapter request (`MANAGED_AGENT`, shim `adapter`, field `adapter`). Requests
without `attestation` behave exactly as before and never carry a signed envelope.

```json
"attestation": {
  "nonce": "<64 to 128 lowercase hex characters, fresh per request>",
  "inputManifest": {
    "root": "<absolute path of the copied source root>",
    "entries": [ { "path": "<relative, '/'-separated>", "kind": "file|symlink|directory", "sha256": "<hex>", "mode": 420, "size": 1234 } ]
  },
  "outputs": [ "<absolute path of an approved writable output root>" ]
}
```

- `inputManifest` and `outputs` are optional together; without them the receipt's boundary is
  `{"status": "unrequested"}`.
- A symlink entry's `sha256` is the SHA-256 of its target text; `mode` is the permission bits
  (`st_mode & 0o7777` on Unix, `0` on Windows). A `directory` entry has `size: 0`, the SHA-256 of
  empty bytes, and its directory permission bits. Directory entries may have descendants; file and
  symlink entries may not. Legacy manifests may omit directories implied by entries beneath them;
  empty directories must be explicitly listed or they are extras and fail the pre-spawn check.
  Declared directories are compared for kind and mode, including deletion or replacement by a file
  or link. Names must be valid UTF-8. Outputs must not equal, contain, or sit beneath any declared
  input, including a directory; omit implicit parent directories when an output must sit below one.
- An attested request is never merged with another request (coalescing is off for it).

### Refusals (all before spawn, typed)

| Code | When |
|---|---|
| `RK_ATTESTATION_UNAVAILABLE` | the broker holds no attestation key |
| `RK_ATTESTATION_INVALID` | malformed nonce, manifest or outputs |
| `RK_INPUT_BOUNDARY_SPEC_INVALID` | a manifest path is absolute, has `..` or `.` components, repeats, or contains NUL; an output is relative, equals or contains the root, contains a manifest entry, overlaps another output, or resolves through a symlink or reparse point |
| `RK_INPUT_MANIFEST_MISMATCH` | the pre-spawn walk of the root differs from the manifest (missing, extra outside outputs, different kind, bytes or mode) |
| `RK_INPUT_BOUNDARY_INCOMPLETE` | the pre-spawn walk could not complete (unreadable entry, entry or byte bound exceeded, deadline) |
| `RK_OUTPUT_ROOT_INVALID` | an output root could not be pinned at START: a component of its declared path is a symlink, junction or reparse point (`output root <declared> goes through a link at <component>; declare its real path`), the root is a special file, a missing component could not be created, or the root is not fresh (`not empty at START`, `already exists as a file at START`) |

## 2. Adapters (non-Cargo test runners)

An adapter is a broker-owned registry entry in the broker config, `adapters.<id>`:

```json
"adapters": {
  "pytest": {
    "tool": "<tool id in the existing digest-pinned tool registry: the interpreter or native binary>",
    "script": { "path": "<absolute path of the launcher script, e.g. a venv's bin/pytest>", "sha256": "<hex>" },
    "lane": "TEST",
    "subcommands": null,
    "flags": [ { "name": "-k", "value": "any" }, { "name": "--maxfail", "value": "int" }, { "name": "-q", "value": "none" } ],
    "positionals": "relpath",
    "env": ["PYTHONHASHSEED"],
    "timeoutMs": 3600000
  }
}
```

- The client names only the adapter id and its arguments; it can never name an executable, an
  interpreter, a script or a shell string.
- Before spawn the broker verifies the tool's digest (existing registry) and, when `script` is set,
  the script's SHA-256. A mismatch refuses with `RK_ADAPTER_DIGEST_MISMATCH`.
- A pinned script is the interpreter's first argument: `script` and `argsPrefix` cannot be combined
  (a prefix such as `-m pytest` or `-c` would run code other than the pinned file). A native
  launcher (no `script`) may take a fixed `argsPrefix`; it is recorded in `executable.argsPrefix`
  with `prefixAttested: false`, since only the launcher binary is attested.
- Arguments are checked against the entry: the first argument must be one of `subcommands` when
  that list is set; every `-x`/`--name` must be a listed flag; `--name=value` and `--name value` are
  both accepted for a flag whose `value` is not `none`; `value` is `none`, `any`, `int`, `relpath`
  (relative, no `..`, no NUL) or a scratch kind (below); after `--` everything is a positional; positionals follow
  `positionals` (`none`, `relpath` or `any`). Anything else refuses with `RK_ADAPTER_ARGV_DENIED`.
  An unknown adapter refuses with `RK_ADAPTER_UNKNOWN`.
- The environment is cleared. The child gets the broker's injections (the broker's own `PATH` and
  locale, `HOME`, a per-job `TMPDIR`/`TMP`/`TEMP` on the data volume, `RIGHTKIT_JOB_ID`,
  `RIGHTKIT_UNDER_TEST=1` for `TEST` adapters; no `CARGO*`, `RUST*` or loader variables) plus only
  the request's environment keys listed in `env`; any other requested key
  refuses with `RK_ADAPTER_ENV_DENIED`. Broker-controlled and loader keys (`PATH`, `HOME`, the
  temporary directories, `RIGHTKIT_*`, `LD_*`, `DYLD_*`, `CARGO*`, `RUST*`, `SCCACHE*`, interpreter
  start-up and path variables such as `PYTHONPATH` or `NODE_OPTIONS`) are refused from a request and
  cannot be listed in `env`. `timeoutMs` is enforced: the run is cancelled as `TIMED_OUT` at the
  smaller of it and the broker-wide job deadline. A caller cannot raise it.
- Scratch value kinds (rightkit#1241). `scratchPath`, `relpathOrScratchPath` and `scratchPackDir` accept an absolute path; they need the entry's
  `scratchRoot` (absolute, config only, never from a request). The path must have no `..`, exist, and with every component resolved
  (symlinks; junctions and reparse points on Windows) lie strictly inside a child of the canonical `scratchRoot` named `rk-local-publish-*`:
  the root, the child itself, a sibling of the child and anything resolving elsewhere are refused. `scratchPackDir` also requires a directory
  holding no `*.tgz`, so a pack never overwrites. The shape is checked with the other kinds; the canonical check reads the filesystem and runs in
  `check_argv`. A `subcommands` entry that is also a registered flag (`--dir`, `-r`) is read as that flag, so its value is checked by the flag's
  kind and is not a free positional. Keep absolute paths out of `positionals` (use `relpath`): only the scratch kinds on flags take one.
- `scriptPositional: true` (an interpreter such as `node`, no pinned `script`): the caller's first positional must be a relative path that, in
  the broker, resolves with symlinks followed to a file inside the job's working directory (`..`, absolute, missing or escaping paths refuse
  with `RK_ADAPTER_ARGV_DENIED`); it is checked against the request's `workspace` and again against the directory the job runs in. Every
  argument after the script is the script's own. The entry cannot register code-loading flags (`-e`, `--eval`, `-p`, `-r`, `--require`,
  `--import`, `--loader`, `--env-file`, ...).
- `compile: true` makes the adapter a compile for admission: a Build-lane job with write access to the workspace, so it takes what a root Cargo
  build takes, unchanged: the primary-checkout rule, the CI-only refusal, the per-repository claim, class A check admission with its START
  freshness check, `compileInPlace` freeze, bind and verify, the scheduler ticket, cache admission, the storage floor and the receipt's
  `compilerRequired: true`. Rules that read Cargo's argv (profile, pipeline effect, local-build grant, forecast, concurrent slots, the
  Cargo target rewrite) do not apply to an adapter. The request's workspace must resolve to a Cargo workspace (the managed workspace is the
  claim's key). Not valid with lane `ANALYSIS`, nor under the ids `check`, `clippy`, `test`, `bench`, `nextest`. A nested request for a compile
  adapter, or for `cargo`, made from a running compiling Build job runs inside that job's admission and claim (no second check, ticket or
  claim; the parent's capability token is still required, and an adapter's cwd must stay inside the parent's checkout); a compile adapter
  nested under a job that does not compile is `RK_NESTED_HEAVY_REJECTED`, and an adapter without `compile` never nests.
- The working directory is the request's `workspace` (absolute, existing, not a symlink).
- The public-repository rule applies: an adapter run inside a repository marked
  `"compile": "github-actions-only"` is refused, as for Cargo.
- Containment, admission (memory guard, internal-disk floor, exclusive classes), cancel, the
  survivor scan and the output log are the same as for Cargo jobs.
- Identity: the receipt names the authenticated launcher (`executable`, and `script` when set).
  Descendants are not authenticated. The signed `descendants` claim is `{"status": "tree-contained"}`
  only when the tree was confirmed reaped and nothing of the job is known alive (macOS: a clean marker
  scan on every attempt; Windows: the job object). A known survivor makes it
  `{"status": "escaped", "reason", "survivors": [...]}`; an incomplete scan (the process list or any
  live process of the user could not be read), an impossible scan, or an unconfirmed
  reap makes it `{"status": "unverified", "reason"}`. Either one makes `inputBoundary` `unverified`.
  Imported project code is part of neither.

The seven protocol frontend names (`cargo`, `swiftpm`, `node-pnpm`, `node-gyp`, `cmake`, `make`,
`raw-compiler`) remain accepted by the protocol, but the broker admits only Cargo (`cargo`,
`rustup`, `rustc`, `rustdoc`) and registered adapters; every other shim is refused with
`RK_UNKNOWN_COMMAND`, as today.

## 3. Receipt fields

Every root receipt (attested or not) gains, unsigned:

- `requestedArgv`: the argument vector exactly as the request carried it. The `rustright` client
  rewrites `--manifest-path` to an absolute path before sending, so an attested request carrying
  `--manifest-path` (or any other client rewrite) is refused by the client: run from the manifest's
  directory without it. Only `cargo` and `adapter` requests can be attested; the broker refuses
  others with `RK_ATTESTATION_INVALID`.
- `effectiveArgv`: the argument vector the broker ran. `argv` (and `command`) keep their old meaning:
  the same value, unless a transformation changed what ran (an adapter, or `quiet-off`), in which
  case only `effectiveArgv` is what ran.
- `transformations`: `[{"kind": "cargo-target" | "cargo-target-dir" | "quiet-off", "reason": "...", "added": [...]}]`.
  `quiet-off` (ADR-0002) is the broker's `--config term.quiet=false`, put first in Cargo's arguments
  for a root whose test-run start must be seen. `effectiveArgv` includes it.

An attested receipt also carries `provenance`:

```json
"provenance": {
  "schema": "rustright.provenance.v1",
  "payload": {
    "host": "<hostname>",
    "broker": { "version": "rustright-<sha>", "brokerDigest": "<hex>", "clientDigest": "<hex>" },
    "keyId": "<hex: SHA-256 of the SEC1 uncompressed public key>",
    "jobId": "<request id>",
    "nonce": "<as submitted>",
    "requestDigest": "<hex: SHA-256 of the canonical request core, section 4>",
    "request": {
      "kind": "cargo|adapter", "shim": "cargo|adapter", "adapter": "<id>|null",
      "requestedArgv": [], "effectiveArgv": [], "transformations": [],
      "workspace": "<cwd as submitted>", "workspaceRoot": "<the workspace the broker resolved>", "envDigest": "<hex>", "manifestDigest": "<hex>|null",
      "outputs": [], "timeoutMs": null
    },
    "executable": { "path": "<abs>", "sha256": "<hex>", "kind": "native|interpreter",
                    "script": { "path": "<abs>", "sha256": "<hex>" } },
    "descendants": { "status": "tree-contained|escaped|unverified", "reason": "<unless contained>",
                     "survivors": "<rows, when escaped>" },
    "result": { "status": "SUCCEEDED|FAILED|CANCELLED|...", "exitCode": 0, "signal": null,
                "reap": { "reaped": true, "status": "REAPED" } },
    "inputBoundary": {
      "status": "intact|violated|unverified|unrequested",
      "reason": "<when unverified>",
      "changed": [], "deleted": [], "added": [],
      "unobserved": [ "paths outside the manifest root", "changes reverted before the post-exit walk" ]
    },
    "outputDigest": "<hex: SHA-256 of all stdout and stderr bytes>",
    "outputs": [ { "root": "<declared output root, exactly as in request.outputs>", "path": "<relative to that root, '/'-separated>",
                   "sha256": "<hex: SHA-256 of the file's bytes>", "size": 0 } ],
    "outputsError": "<only when outputs is null: why the files could not be listed>",
    "stageEvidence": { "freshness": "<the receipt's freshness>", "attribution": "<the receipt's attribution>",
                       "toolchain": "<the receipt's toolchain>" },
    "resultEvidence": { "verdict": "<the receipt's verdict>", "refreshed": "<the receipt's refreshed>", "exit": "<the receipt's exit>",
                        "signal": "<the receipt's signal>", "timingsMs": "<the receipt's timingsMs>",
                        "diagnosticsPath": "<the receipt's diagnosticsPath>" },
    "startedAt": "<iso>", "terminalAt": "<iso>"
  },
  "signature": { "alg": "ES256", "keyId": "<hex>", "value": "<hex: 64-byte r||s>" }
}
```

- `stageEvidence` repeats, as signed, the stage evidence a gate reads from the receipt (BROKER-CONTRACT §3,
  §5): `freshness` (`unitsAtStart`, `fresh`, `notFresh` and `invalidationReasons`, Cargo's own reasons read
  from its fingerprint log, since Cargo keeps none on disk; `coldCause` `"generation-change"` with
  `generationChange{from, to, reason}`, and `cause` on each reason, for the first compile after a generation
  change, else `coldCause` null), `attribution` (per package and target counts of
  the JSON stream) and `toolchain` (`<toolchain>|cargo:<sha256>|rustc:<sha256>`). A field the root's receipt
  lacks is absent here too. `verify_receipt` refuses with `evidence` when the receipt's copy of any of the
  three differs from the signed one, or one is present on only one side.
- `resultEvidence` repeats, as signed, the result fields the contract names (BROKER-CONTRACT §3, gate contract §1),
  which every root receipt carries: `verdict` (the Class A result the job was admitted on: `status`, `exitCode`,
  `treeId`, `cached`, `durationMs` and `reusedFrom`; null when the job had no check), `refreshed` (a top-level field only, never inside `verdict`: the live
  remote scans re-run before a reused verdict was accepted; `[]` when nothing was reused), `exit` (the process's exit
  code, the same value as `exitCode`; a top-level integer), `signal` (a sibling top-level field, null unless a signal ended it), `timingsMs`
  (`{admission, queue, bind, cargo, afterExitBind, diagnostics}` in ms: submission to the scheduler request, the
  scheduler wait, the snapshot START bind, the run, the after-exit snapshot re-verification, and the completion phases
  up to signing; a phase that did not run is null) and `diagnosticsPath` (the receipt's `output.log.path` when an output
  log exists, otherwise null). `verify_receipt` refuses with `evidence` when the receipt's copy of any of them differs from
  the signed one, or one is present on only one side.
- `inputBoundary.status` is `intact` only when both walks completed and every frozen entry is
  unchanged and no persistent addition exists outside the approved outputs. It means observed
  equality at two points (after admission, before spawn; and after the job's process tree is
  confirmed reaped), not continuous immutability. Frozen entries are never hidden by an output.
- `outputs` lists the regular files the job left in its declared output roots, read after the job's
  process tree is confirmed reaped, sorted by (`root`, `path`) in byte order. It is `[]` when the request
  declared no output roots. Output roots are pinned at START, before the job's process is spawned: the
  declared path must be absolute with no `.` or `..` and must not pass through a link, junction or reparse
  point at any component (it is not canonicalised; a macOS `/var/...` path is refused, declare
  `/private/var/...`), so it equals its real path. The broker records the identity of every component from
  the file system root down to the root itself (Unix device and inode; Windows volume serial and file index).
  Missing components, including an absent root, are created as directories one at a time through held no-follow
  parents (never through a link) and then pinned, so an absent root holds nothing until the job writes to it.
  The post-exit walk re-opens that chain component by component without following a link and compares every
  component with its pin; if any component (an ancestor or the root), or the root's kind, differs, or the root
  is gone, `outputs` is `null` and `outputsError` is `output root <declared> changed since START (<component>)`.
  This includes a job that removes and recreates its own output root or an ancestor. A root that is itself a
  regular file lists its own name as `path`, and the bytes hashed are those of the pinned file. The list is complete or absent: it is `null`, with
  `outputsError` giving the reason, when the tree was not confirmed reaped or contained, the walk hit
  a bound (10,000 files, 8 GiB hashed, or the walk deadline), or any entry could not be read. A symbolic
  link (or reparse point) anywhere under an output root, a root reached through a link, and any special
  file also make it `null`: a link is never followed and its target is never signed as the job's output.
  Fresh roots only: a declared root must be absent (created by the pin) or an empty directory at START, and a
  file root that already exists is refused; otherwise the job is refused before spawn with `RK_OUTPUT_ROOT_INVALID`
  (`... is not empty at START`, `... already exists as a file at START`). **What is guaranteed:** every listed file
  appeared under the pinned root after the job started and is the byte content found there by the post-exit,
  no-follow walk of the unchanged pinned chain. **What is not:** that the job's process wrote it. Any process of the
  same user can write into the root while the job runs, and a swap of the root or an ancestor that is restored before
  the walk (A-B-A) is not seen; separating the job's writes from other writers needs OS-level isolation of the job,
  which attested runs do not have (the same trust scope as the signing key, above). Hosted publication should treat
  `outputs` as "bytes the broker found in a fresh root after this attested run", which is what binding
  `artifactSha256` to the package job needs as long as nothing else writes into that root during the run.
  It records content at the post-exit read, not what was written when; a verifier that needs a file
  compares its own SHA-256 with the signed entry (the hosted admission check `qualification.artifactSha256`
  against the package job's `outputs`). It lives inside the signed payload, so editing it breaks the signature.
  The payload schema string stays `rustright.provenance.v1`: `outputs` and `outputsError` are additive
  fields a v1 verifier does not read, and the signed bytes of a payload are whatever it contains.
- `status`, `attach` and `cancel` return the persisted receipt, so the same envelope.

### The publication claim

Beside `provenance`, every signed receipt carries `publication`: a second, small signed object for a verifier that must not be handed the host's
paths, arguments or environment names (BROKER-CONTRACT GB-104). Its payload is `schema` (`rustright.publication-claim.v1`), `keyId`, `host`,
`broker {brokerDigest, version}`, `jobId`, `nonce`, `gate {commit, tree}` or null, `result {status, exitCode}`, `command` and `payloadSha256` (of the
canonical full payload). Signed bytes: `rustright-publication-claim-v1`, a line feed, the canonical JSON of that payload; same key, ES256.

## 4. Canonical forms and verification

- **Canonical JSON:** UTF-8, object keys sorted by byte order, no whitespace, integers without
  exponent, strings with only the escapes JSON requires (`\"`, `\\`, control characters as `\u00XX`).
- **Request core** (what `requestDigest` covers, recomputable by the caller from what it sent):
  `{"adapter": <id|null>, "env": <object>, "inputManifest": <as submitted|null>, "nonce": <nonce>,
  "observedEnv": <object>, "outputs": <as submitted, [] when none>, "requestedArgv": [...],
  "shim": "cargo"|"adapter", "workspace": <the client's working directory, absolute>}`.
  - `env`: for `rustright run`, exactly the variables named by `RIGHTKIT_ADAPTER_ENV` with their
    values; for Cargo, always `{}`.
  - `observedEnv`: for Cargo, the managed Rust variables present in the caller's environment when it
    ran the client (`RUSTFLAGS`, `RUSTDOCFLAGS`, `CARGO_TARGET_DIR`, `CARGO_BUILD_*`, `CARGO_ENCODED_RUSTFLAGS`,
    `CARGO_INSTALL_ROOT`, `CARGO_HOME`, `RUSTUP_HOME`, `RUSTC`, `RUSTDOC`, `RUSTC_WRAPPER` and the other keys
    in `MANAGED_RUST_ENVIRONMENT_KEYS`, rustright-cli/src/shims.rs); `{}` for adapters. Run the client
    with none of them set and it is `{}`.
  - `rustright request-digest --core <file|->` prints `{"requestDigest", "canonical"}` for a core the
    caller built, using the same canonical form, so the caller need not reimplement it.
- **Signed bytes:** the ASCII string `rustright-provenance-v1` followed by one `0x0A` byte, then the
  canonical JSON of `payload`.
- **Signature:** ECDSA P-256 over SHA-256 of the signed bytes; `value` is r||s, 32 bytes each, hex.
- **Verifier rules (consumer side):** take the expected `host` and `keyId` (and the public key)
  from the consumer's own enrollment of that host's installed runtime, never from the receipt,
  request or project. Then check, and fail closed on any miss: `schema`; `keyId` equals the pinned
  one; the signature; `host`; `jobId` is the id this invocation was given; `nonce` is the one this
  invocation sent; `requestDigest` equals the digest the caller computes from what it sent.
  A receipt without `provenance` is legacy and is never trusted as attested.

## 5. The key

- Generated once per host by `rustright-broker --generate-attestation-key <control root>` (both hosts
  hold one; installed key ids, read back 2 November 2026, are below), which
  writes `<control root>/attestation/key.json` (`{"keyId", "publicKey": "<hex SEC1 uncompressed>",
  "secretKey": "<hex>", "createdAt"}`, mode 0600 on Unix; on Windows the `attestation` directory and the file are restricted to the broker user and SYSTEM with inheritance removed, before the secret is written) and refuses to overwrite one. It prints
  the public key and key id for enrollment.
- Installed keys, public metadata only (read back 2 November 2026): Mac key id
  `325f2a62844637131c2678eec6f1c15215863d540fbba0a823329e5e26e4f4d6`, created 29 October 2026,
  `~/Library/Application Support/RightKit/build-control/attestation/key.json`; Dell key id
  `5feb907f576bf36569e336f025623f6710759ee3571da9bd30e6af8be370a0c6`, created 12 October 2026,
  `D:\.rightkit-managed\attestation\key.json`. The consumer pins each host's enrollment in RightKit's verifier.
- The broker reads it at start. No key, no attestation: attested requests are refused.
- Rotation: generate after moving the old file aside; enroll the new key id; old receipts verify
  only against the old key, which the consumer keeps in its own enrollment.
- **Scope, stated plainly:** this is trusted local-key provenance. The key file is readable only by
  the user the broker runs as, which is also the user jobs run as, so a job that sets out to read it
  can. It protects against substitution, replay and tampering by anything that cannot read that
  file; it is not a boundary against a hostile job. No stronger isolation exists here.

## 6. CLI

### Verifying a receipt

`rustright verify-receipt --receipt <file|-> --public-key <hex> --key-id <hex> --host <name>
--broker-digest <hex> --nonce <hex> --request-digest <hex> --job-id <id>`

- Offline: reads the file (a bare receipt, or a `STATUS` reply holding one under `receipt`), never
  the broker, and takes every pin from its flags, never from the receipt.
- Prints one JSON line and exits 0: `{"ok":true,"payload":{...the signed payload...}}`; or exits 1:
  `{"ok":false,"code":"legacy|schema|malformed|alg|pin|key|signature|host|runtime|job|nonce|request","message":"..."}`.
  A usage error exits 1 with a message on stderr.
- It checks schema, algorithm, that the pinned key id is the SHA-256 of the pinned public key, that
  the receipt was signed by that key, the signature over the domain-separated canonical payload, host,
  broker digest, job id (in the payload and the receipt), nonce and request digest. What the payload
  then says (boundary status, exit, argv) is the caller's to judge.

### Submitting

- A gate request (`RUSTRIGHT_GATE_COMMIT` and `RUSTRIGHT_CLASS_A` set) is always signed, with a nonce the client makes fresh, or with
  `RUSTRIGHT_RECEIPT_NONCE=<hex>` when the caller names one (BROKER-CONTRACT GB-101). The three variables below are not read for a gate
  request since the gate reset; the client's code is the authority (`rustright-cli/src/shims.rs`).
- Cargo, attested: the existing `rustright cargo <args>` with
  - `RIGHTKIT_ATTEST_NONCE=<hex>`
  - `RIGHTKIT_INPUT_MANIFEST=<path of a JSON file holding {root, entries}>`
  - `RIGHTKIT_OUTPUT_ROOTS=<absolute paths separated by the platform path separator>`
- Adapter: `rustright run <adapter id> -- <args>` run from the working directory, the same three
  variables for attestation, and `RIGHTKIT_ADAPTER_ENV=<KEY,KEY>` naming which of the caller's
  environment variables to forward (each must be in the adapter's `env` list).
- Both print `rustright: request <id>` first, stream output, and exit with the job's exit code.
  `rustright status <id>` returns the receipt with the envelope.
