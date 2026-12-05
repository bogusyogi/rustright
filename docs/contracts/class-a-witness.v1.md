> **Superseded, not to be built (Adrian, 2026-11-04: "no, it just needs to have some receipts from class A").** The broker does not launch or supervise Class A. It checks the gate's Class A receipt at admission: BROKER-CONTRACT interface item 24. Kept for the record.

# Class A witness, broker side (`rustright.class-a-witness.v1`)

Status: proposed for BROKER-CONTRACT interface item 24; not built. Rollout stays disabled (`admission.requireClassACompletion` off) until the gate and the
broker both implement this document and share its vectors. Gate side: Bottlenecks' brief (`/Volumes/D/scratch/rk-hr-performance-sweep/class-a-witness-interface.md`).

Adrian, 2026-11-04T11:16:05Z: "class a outside broker, needs completion before admitting to broker. enforced by broker. class a enforved by gate".

## Trust boundary

The existing per-user boundary. The broker witnesses that the pinned gate worker ran the whole check path on the bound snapshot and ended cleanly. It does
not protect against a hostile process with the same UID (which can read the broker's own key), and no gate signing key, credential store or new crypto
primitive is added. HMAC-SHA256 and SHA-256 below are the ones the broker already uses.

## 1. `CLASS_A_RUN` (client → broker)

A control request on the broker endpoint, beside `SUBMIT`. It takes no compile slot, no token and no admission lock; it does not block a quiet-lease
acquire. Exact members, `deny_unknown_fields`:

```
{ "type": "CLASS_A_RUN", "protocol": <broker protocol>, "runtime": <client runtime identity>,
  "nonce": <32 random bytes, hex>,
  "repository": <canonical repository key>,
  "carrier": <absolute snapshot carrier path, as for a compile>,
  "commit": <40 hex>, "tree": <40 hex>,
  "owner": { "handle": <ownership handle>, "record": <absolute owner record path>, "pid": <u32>, "startTimeMs": <u64> },
  "tier": "full-a",
  "requestedScope": <scope, section 4; a claim the worker checks, never proof>,
  "policyDigest": <sha256 hex>,
  "ledgerBefore": <the parent's existing stage ledger, the object itself, serialized as canonical JSON>,
  "expectedWorker": <closure digest, section 3> }
```

Before launch the broker refuses (`RK_CLASS_A_REFUSED`, typed reason) unless: the carrier passes `admit_compile`'s checks (a real directory holding exactly
the commit's tree, declared inputs hashing as captured) and its realpath is the one the record names; the owner record parses, names the same handle,
repository and snapshot realpath, and its `pid` + `startTimeMs` is a live process (`identity_state` = `Same`); the `expectedWorker` equals the pinned
closure digest; no other `CLASS_A_RUN` with the same nonce exists. At most `bounds.classAConcurrency` (default 2) workers run at once; one more queues on
the Class A lane only, bounded by `bounds.classAQueueMs`.

## 2. The worker and its private channel

The broker spawns the pinned interpreter (`node`) with the pinned entry and fixed arguments `--class-a-worker --repo <the checkout the broker validated
for the request's repository: its git top level and object database> --snapshot <carrier realpath>` (the worker reads the prepared snapshot and never
infers the checkout from its cwd), cwd = the carrier realpath, a cleared
environment plus exactly: `PATH` (the host's tool path from config), `HOME`, `LC_ALL=C`, the ownership variables that let the worker join the live owner
(`RIGHTKIT_BUILD_OWNERSHIP`, `RIGHTKIT_BUILD_OWNERSHIP_FILE`, as `ownership-mark.mjs` names them), and the tool/store paths the gate's offline preparation needs, from config
(`admission.classAWorker.env`, a fixed list). Nothing else from the request reaches it. It is contained and reaped like a job (process group on Unix, a
Job Object on Windows), with `bounds.classATimeoutMs`.

Transport, the same on macOS and Windows (no inherited descriptor beyond stdio):

- **stdin** carries exactly one frame and is then closed by the broker: `{"schema": "rustright.class-a-witness.v1", "phase": "start", "ticket": <32
  random bytes, hex>, "nonce": <request nonce>, "brokerEpoch": <id>, "manifestPath": <absolute path of the broker-created manifest file>, "deadlineMs": <epoch ms>, "horizonExpiresAtMs": <epoch ms>, "request": <the validated request>}` (one line, section 9). The worker reads it first, keeps the
  ticket in memory only, and closes its own stdin before it spawns any child; the original stdin descriptor is never inherited. A child that needs
  input (`git check-attr --stdin` in `app-check.mjs`) gets a fresh pipe the worker creates for it; every other child gets `stdin: ignore`, including
  the self-rules that inherit stdio today. The ticket never appears in argv, the environment, a log or a child's input.
- **stdout** is log text, except the worker's last line, which must be the result frame: `RUSTRIGHT-CLASS-A-RESULT <base64url(canonical JSON of the
  result)> <hex HMAC-SHA256(ticket, canonical JSON)>`. Children may write to stdout too, but cannot know the ticket, so they cannot produce a valid
  frame. The worker waits for every child and drains its output before it writes the frame. A frame over 64 KiB, a second frame, or any bytes after
  the frame make the run a failure.
- **The manifest.** The full plan, coverage and ledger can exceed any frame, so they travel as a file: the broker creates an empty owner-only file in
  its own directory, names it in the start frame (`manifestPath`), and the worker writes the canonical JSON manifest there. The frame carries the
  manifest's `sha256` and `bytes`; the broker reads at most `bounds.classAManifestBytes` (default 16 MiB), refuses a mismatch, and treats the frame plus
  the verified manifest as the result. A child could write the file, but not a frame naming its digest.
- **stderr** is log text only.

## 3. Worker pin closure

Host config `admission.classAWorker = { interpreter: {path, sha256}, entry: {path, sha256}, package: {root, closureDigest}, tools: [{name, path, sha256}] }`.
`closureDigest` is SHA-256 over the sorted lines of the fully resolved graph under `package.root` (the installed trusted-gate package and its
`node_modules`, pnpm's links included): a regular file is `<relative path>\tfile\t<sha256>\n`; a link is `<relative path>\tlink\t<relative path of its
resolved target>\n`, and its target is hashed once as part of the graph. A link that resolves outside `package.root`, a cycle, or a special file
refuses. So pnpm's layout is allowed, and its link structure is part of the digest. The broker recomputes the whole closure before every launch,
with no cache (a root's identity and newest mtime would miss an edit deep inside it; launches are rare, so the cost is paid once per Class A run),
and refuses when it differs. `interpreter`, `entry` and every `tools[]` binary are hashed before launch the same
way. The worker identity carried in the result and the receipt is
the SHA-256 of the canonical JSON (section 9) of `{"closure": closureDigest, "entry": entry.sha256, "interpreter": interpreter.sha256, "tools": {name: sha256}}`.

## 4. Scope

Canonical, derived by the worker from the snapshot and the pinned policy, never copied from `requestedScope`:

```
"scope": [ { "route": "cargo" | "adapter" | "swift" | "sidecar",
             "workspace": <the workspace root relative to the carrier, "/"-separated; exactly "." for the carrier root itself; no other "." or "..">,
             "commands": [ <command_kind, as item 20 defines it: the argv without -j/--jobs> ],
             "profile": <the exact profile name; "dev" for Cargo's default, never null>, "target": <the exact triple; the host's own triple
             written out, never null>,
             "env": { <name>: <sha256 of the exact value> } } ]
```

`env` binds values, not names: a later compile may carry exactly those names with values that hash to those digests (`RUSTFLAGS`, `PATH` and the like
change what a build means), and any other caller-controlled name refuses. A route the worker has no complete check plan for (an adapter, a Swift
package, an app sidecar it cannot cover) is not put in `scope`, so a compile on it refuses; it is never covered by default.

The result also carries `plan` (every check the policy requires for that scope, with its id) and `coverage` (each id with `passed` or
`cached:<input digest>`), their digests, `ledger` (the verified stage-close ledger and its digest), and `earliestExpiryMs`, the soonest expiry among
required checks, advisories and caches. The worker derives it, along with each cache hit's input digest; it is never `null` and never assumed
unbounded. The boundaries follow the gate's own rules: a cache keyed to a UTC day (pnpm audit, Cargo advisories in `buildCacheDigest`) expires at the
next 00:00 UTC; an advisory exception with `reviewBy` day D expires at the start of the UTC day after D, as `advisory-exceptions.mjs` does. The
worker judges each boundary at completion, not at the run's start, so a run that crosses one is judged against the later clock. An unknown expiry is
unknown, not "none". A check whose expiry the worker cannot derive fails the run, so no completion is
minted. Completion requires: `verdict` = `pass`; every `plan` id present in `coverage`
with `passed` or an input-bound cache hit; no partial, `--only` or list run; the snapshot, ledger and environment verification passed; `requestedScope`
is a subset of `scope` (narrowing only). The broker checks all of these on the frame.

## 5. Minting

After the frame validates, the process exits 0 and the whole tree is confirmed reaped, the broker mints `completionId` (32 random bytes, hex) and
keeps in memory only:
`{id, brokerEpoch, repository, carrierRealpath, commit, tree, owner {handle, record, pid, startTimeMs}, scope, scopeDigest, planDigest, coverageDigest,
ledgerDigest, policyDigest, workerIdentity, inputsDigest (the carrier's declared-input digest), issuedAtMs, expiresAtMs}`.
`expiresAtMs` = min(issued + `bounds.classACompletionTtlMs` (default 30 min), `earliestExpiryMs`). The answer is
`CLASS_A_COMPLETE {completionId, expiresAtMs, scope, scopeDigest, ledger}`; any other outcome is `CLASS_A_FAILED {reason, log}` and mints nothing.

## 6. SUBMIT and START

Besides the identities of section 5, the completion holds what the worker verified about the build's inputs: `ledgerDigest` (the stage-close ledger
the parent adopts), `environmentDigest` (the Class A environment digest the gate records), and `inputs` = `{declaredInputsDigest, preparedDependenciesDigest,
toolDigests: {name: sha256}, cacheInputsDigest}` (the declared and generated inputs the carrier holds, the dependencies offline preparation put in
place, each pinned tool, and the inputs its cache hits were bound to). The broker re-verifies each at SUBMIT and START; where it cannot (no digest
recorded for a binding it needs), it refuses rather than assume it unchanged.

A snapshot compile, when `admission.requireClassACompletion` is on, carries `classACompletion: <id>` and the `ledgerDigest` the parent holds, both inside
the request digest the gate authenticates. At SUBMIT, before the job exists, and again just before START, the broker refuses with `RK_CLASS_A_REQUIRED`
(typed reason) unless: the id is in this broker's memory and unexpired; the owner is still live with the same identity; repository, carrier realpath,
commit and tree equal the request's carrier, and the carrier is verified again (`admit_compile`: its tree, and its declared inputs re-hashed to
`declaredInputsDigest`); the request's `ledgerDigest` equals the completion's; each pinned tool hashes to its `toolDigests` entry (re-hashed in full,
no identity cache); the request's (route, workspace, `command_kind`, profile, target) is in `scope`; every caller-controlled name in the environment the
broker will give the compile is in that entry's `env` with a value hashing to its digest, and the environment's Class A part digests to
`environmentDigest`; the pinned worker identity and `policyDigest` are unchanged. A config reload that changes the worker pin or the policy,
owner loss, a restart and a handover drop every completion. Nested children present no id and are admitted only inside their authenticated parent.

## 7. Receipt

`payload.result.classA = {completionId, scopeDigest, coverageDigest, ledgerDigest, policyDigest, workerIdentity, commit, tree, issuedAtMs, expiresAtMs}`,
signed beside `postChecks`, with the receipt's copy; `null` when the rollout switch is off.

## 8. Vectors

`docs/contracts/class-a-witness-vectors.v1.json` (to write with the gate): valid and refused `CLASS_A_RUN` requests, result frames (good, bad HMAC,
second frame, trailing bytes, over-size, missing plan row, a `cached` row without an input digest, a widened scope), and SUBMIT checks (expired,
out-of-scope command, extra env name, other tree, dead owner).

## 9. Wire encoding, manifest, carrier and mapping (resolving the gate's review of 3e59f8a2)

Where this section is more exact than sections 1–8, it governs.

**Bytes.** Every frame, manifest and digest input is UTF-8 without a BOM. A string that is not valid UTF-8 refuses.

**Canonical JSON.** Exactly the algorithm the receipts already sign with (`rustright_protocol::attestation::canonical_json`, which the gate's
`provenance-verify.mjs` `canonicalJson` matches): object keys sorted by their UTF-8 bytes, no whitespace, minimal string escapes (`\"`, `\`, and
`\u00XX` in lowercase hex for U+0000–U+001F, other characters literal), `true`/`false`/`null`. Numbers are integers in −(2^53−1)…2^53−1 written in
decimal with no sign on zero, no exponent and no fraction; any other number refuses. Duplicate keys refuse. A received document must re-encode to
exactly the bytes received; one that does not refuses.

**Hex and base64.** Hex is lowercase. base64url is RFC 4648 §5, with no padding; a padded or non-alphabet input refuses.

**Lines.** A frame is one line ending in a single LF; a CR anywhere in a frame line refuses. The start frame is `<canonical JSON>\n` on stdin. The
result frame is the ASCII line `RUSTRIGHT-CLASS-A-RESULT <base64url(R)> <hex HMAC-SHA256(key = the 32 ticket bytes, message = R)>\n`, where R is the
canonical JSON bytes of the result object; it must be the last line of stdout, at most 64 KiB, with nothing after its LF. Every SHA-256 named here is
over the canonical JSON bytes of the object it names, unless it names a file.

**Start frame, exactly:** `{brokerEpoch, deadlineMs, horizonExpiresAtMs, manifestPath, nonce, request, schema: "rustright.class-a-witness.v1", phase: "start", ticket}`.
`horizonExpiresAtMs` is issued by the broker: at most the broker's start-of-run clock plus `bounds.classACompletionTtlMs`.
**Result object, exactly:** `{schema: "rustright.class-a-witness.v1", phase: "result", nonce, brokerEpoch, verdict: "pass"|"fail", manifest: {sha256, bytes}, workerIdentity,
reason (null on pass)}`. Unknown members refuse in both.

**Manifest file.** The broker creates it before launch, exclusively (`O_CREAT|O_EXCL`, mode 0600; on Windows `CREATE_NEW` with an owner-only DACL) in
its own state directory, never at a client-chosen path, and records its file identity (device + inode; volume serial + file id). After the worker has
exited and its tree is confirmed reaped, the broker opens it without following links (`O_NOFOLLOW`; `FILE_FLAG_OPEN_REPARSE_POINT`), checks the same
identity and a size equal to `manifest.bytes` (at most `bounds.classAManifestBytes`), reads exactly those bytes, checks their SHA-256, and parses
them as canonical JSON. Then it deletes the file. Anything else refuses. The manifest, exactly:
`{schema: "rustright.class-a-manifest.v1", nonce, repository, checkout {topLevel, commit}, snapshot {realpath, tree}, ledger {before: <sha256 of the canonical JSON of the request's `ledgerBefore`>, after: <the verified stage-close ledger object>}, scope,
plan [{id, kind: "app-rule"|"class-a-scan"|"direct-check"|"self-rule", required: true}], rows [{id, status: "passed"|"cached", cacheKey, inputsDigest,
expiry}], inputs {declaredInputsDigest, preparedDependenciesDigest, cacheInputsDigest, toolDigests}, environmentDigest, policyDigest, earliestExpiryMs}`.
Each row's `expiry` is `{kind: "at", ms}`, `{kind: "none-within-horizon"}` (a policy row with no deadline: bounded by the TTL, and stated as such), or
`{kind: "unknown"}`, which refuses the run. Every `plan` id has exactly one row, and a `cached` row must have its `cacheKey` and `inputsDigest`.
`earliestExpiryMs` = min(`horizonExpiresAtMs`, every `at` row's `ms`), recomputed by the worker at completion; a `none-within-horizon` row contributes the horizon. The broker refuses to mint when `earliestExpiryMs` is at or before its own clock at completion, and when the manifest's `ledger.before` differs from the SHA-256 it computes over the request's `ledgerBefore`. A run that crossed a required deadline fails.

**Carrier and handles.** `CLASS_A_RUN` is its own control request with its own nonce and no compile handle. It never spends a compile's per-call
handle, and every later SUBMIT keeps its own argv-bound, nonce-bearing carrier. The broker validates the checkout (`--repo`: the primary checkout
whose git top level and object database hold `commit`), the prepared snapshot (`admit_compile`'s tree and declared-input checks) and the owner record
before launch. The worker joins that live owner (`RIGHTKIT_BUILD_OWNERSHIP`, `RIGHTKIT_BUILD_OWNERSHIP_FILE`); it does not sync, re-acquire or
release it. The request carries `ledgerBefore` (the object), the manifest names its digest as `ledger.before` and the verified object as `ledger.after`, and the completion holds the SHA-256 of `ledger.after`,
the ledger later SUBMITs must name.

**Closure.** `package.root` is the installed trusted-gate directory (`trusted-gates/<content digest>`), which holds the entry and its `node_modules`
with every pnpm link target inside it; a target outside it refuses. Paths in closure lines are relative, `/`-separated, the exact UTF-8 of the
directory entries (no normalization), and two entries in one directory that differ only by case refuse on macOS and Windows. A hard link is hashed as
the file it is. The broker hashes the closure before launch and again after the worker exits; a difference means no completion (a change during the
run). A replacement between hashing and execution by a same-UID process is outside the trust boundary and claimed as nothing. A tool a script
invokes that is not in `tools[]` is not in the closure, so the route it serves refuses.

**Digest inputs, so gate and broker produce identical bytes.**
- `environmentDigest`: the SHA-256 of the canonical JSON `{name: hex sha256(UTF-8 value)}` over exactly the names in host config `admission.classAWorker.environmentNames` (a sorted list the broker passes to the worker, and the same list it sets in the worker's environment from `admission.classAWorker.env`); a name in the list that is unset is a refusal, not an empty value. It is distinct from the gate's own `classAEnvironmentDigest`, which also measures files, tools and caches and keeps its own start and end guards.
- A scope entry's `env`: the same map shape, over the names a compile may carry.
- `declaredInputsDigest`: the digest `admit_compile` computes over the carrier's declared inputs (`.rustright/compile-inputs.json`), the algorithm in
  `check_admission.rs`, reproduced in the shared vectors.
- `preparedDependenciesDigest` and `cacheInputsDigest`: SHA-256 of canonical JSON lists, `[{path, sha256}]` sorted by path and `[{id, inputsDigest}]`
  sorted by id.

**Scope algebra.** An entry is `{route, workspace, commands, profile, target, env}`, with every member exact (no null). A requested entry is covered
when some scope entry has the same route, workspace, profile and target, its `commands` contain every requested command kind, and its `env` holds
every requested name with the same digest. A compile is admitted when its own (route, workspace, command kind, profile, target, env) is a covered
entry. Any value of a type the map does not define (a route, an input kind) refuses.

**Vectors.** `class-a-witness-vectors.v1.json` holds byte-exact cases for each item above: canonical JSON, frames, HMAC, manifest, closure lines,
digests and the scope algebra. Gate and broker each pass all of them before the rollout switch can be turned on.

**Client interface.** `rustright class-a-run --request <file>`: the client reads `<file>` (at most 1 MiB), requires it to be the canonical JSON of a
`CLASS_A_RUN` request (section 1; it re-encodes identically, or the client refuses before connecting), sends it, and prints the broker's single answer,
`CLASS_A_COMPLETE {completionId, expiresAtMs, scope, scopeDigest, ledger}` or `CLASS_A_FAILED {reason, log}`, as one canonical JSON line on stdout.
Exit 0 on `CLASS_A_COMPLETE`, 1 on `CLASS_A_FAILED`, 2 on a usage or transport error. The client never sees the ticket or the manifest file.
