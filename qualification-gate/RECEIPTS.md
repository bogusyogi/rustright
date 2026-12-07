# Signed receipts: the producer interface

What the gate produces for a consumer that must know, from evidence and not from
an exit code, what was built, by whom and with what result: RightKit's release
admission, and the separate agent working on Legion. This page describes the gate
as it is in `src/`; where they disagree, the source is right.

## Two kinds of result

| Kind | What it is | What it may be used for |
| --- | --- | --- |
| Unsigned `result.json` | Written on a machine that has not been enrolled | A local observation. It authenticates nothing and satisfies nothing protected |
| Signed `result.json` | The same file with `provenance` and `publication`, written on an enrolled machine | Evidence, once checked against pins the consumer holds itself |

A signed result is necessary and not sufficient for anything authoritative. The
R2.2 pack's rule stands: a stage becomes authoritative only after independent
protection is operating (handoff item 6).

## Enrolment

`gate enrol` is the owner's act. On a machine with no receipt key it makes one
(P-256, at `<GATE_HOME>/attestation/key.json`), marks the machine enrolled
(`<GATE_HOME>/attestation/enrolled`) and prints the pins a verifier needs:

```json
{"keyId": "<sha256 of the 65-byte SEC1 public key>", "publicKey": "<hex SEC1>", "host": "<host name>", "brokerDigest": "<sha256 of the gate program>"}
```

From then on:

- every job result is signed;
- if the key cannot be read, every job is refused (`no-receipt-key`) and no result
  is ever written unsigned; `gate enrol` does not make a new key in its place;
- `brokerDigest` changes with every build of the gate, so a verifier pins the
  build it installed.

Not done yet, and needed before anything is authoritative: the key and the
enrolment mark are in the gate's home, which the same account can write. Keeping
them where an agent cannot write is item 6.

## Asking for a receipt

`gate run` and `gate ci` take `--nonce <value>`. The nonce is the consumer's, and
it is signed. A request with a nonce:

- always becomes a job, even when every step can be reused, so that it has a
  receipt of its own (the steps are still reused; nothing is compiled twice);
- is refused (`no-receipt-key`) on a machine that cannot sign.

The request digest the consumer can compute again from what it asked:

```
sha256( canonical JSON of {"repoKey", "commit", "workspace", "to", "nonce"} )
```

`repoKey` is the gate's id for the repository: `gate _inspect` prints it as
`repo_key`, and the signed payload repeats it.

## The two signed statements

Both are `{"schema", "payload", "signature": {"alg": "ES256", "keyId", "value"}}`.
`value` is the raw 64-byte `r || s` in hex. The signature is over SHA-256 of a
domain line followed by the canonical JSON of the payload. Canonical JSON is the
previous broker's: object keys sorted by byte order, no whitespace, only `"`, `\`
and control characters escaped (as `\u00XX`), integers only. The 75 signed
vectors of the previous broker (`src/testdata/receipt-vectors.v1.json`) verify
under these bytes.

| Statement | Schema | Domain line | Holds |
| --- | --- | --- | --- |
| `provenance` | `rustright.provenance.v1` | `rustright-provenance-v1` | Everything below. It holds host paths in step results, so it stays on the host |
| `publication` | `rustright.publication-claim.v1` | `rustright-publication-claim-v1` | Key, host, gate build, job, nonce, commit and tree, status and exit code, stage, and the SHA-256 of the canonical provenance payload. No path, no command, no environment. It can be published |

The provenance payload:

| Field | Meaning |
| --- | --- |
| `keyId`, `host`, `broker.brokerDigest`, `broker.version` | Who signed: the key, the machine, the gate build |
| `jobId`, `nonce`, `requestDigest` | Which request this answers |
| `gate.commit`, `gate.tree` | The exact commit and its tree |
| `repoKey`, `workspace`, `to` | Repository, workspace and how far it went |
| `policy.digest` | The step list in force (the digest the job was queued with) |
| `policy.toolchain` | Digest of the toolchain fingerprints and declared environment the steps were keyed on |
| `result.status`, `result.outcome`, `result.exitCode`, `result.reason` | The ending (below) |
| `result.steps[]` | Each step's `name`, `status` (`pass`, `fail`, `cached`, `not-run`) and `inputs` (its cache key) |
| `contained` | How the steps' processes were owned: `process group`, or `job object` |
| `startedMs`, `endedMs` | Times, in integer milliseconds |

The open fields of `result.json` that repeat signed ones (`job`, `status`,
`outcome`, `commit`, `workspace`) are compared by the verifier; a difference
refuses the receipt.

## Checking a receipt

```
gate verify-receipt --receipt <result.json> --public-key <hex> --key-id <hex> --host <name> \
  --broker-digest <hex> --nonce <the nonce sent> --request-digest <computed> --job-id <id>
```

It reads only the file and the flags: every pin is the consumer's, never the
receipt's. It prints one JSON line, `{"ok": true, "payload": {...}}` with exit 0,
or `{"ok": false, "code": "<code>", "message": "..."}` with exit 1. The codes are
the previous verifier's:

| Code | Refused because |
| --- | --- |
| `legacy` | No signed statement: an unsigned result, or one without its publication claim |
| `schema` | Not the statement it should be (for example the claim offered as the full statement) |
| `alg` | Not ES256 |
| `pin` | The pinned key id is not the pinned key's |
| `key` | Signed by another key |
| `signature` | The signature does not verify: the payload was changed, or signed under another domain |
| `host`, `runtime` | Signed on another machine, or by another build of the gate |
| `job`, `nonce`, `request` | Not the job, nonce or request the consumer expects: a replay |
| `evidence` | The open fields, or the claim, differ from what was signed |

The nonce is compared. A receipt offered again for another request is refused.

## Endings, and correlating them

A job has one result file, written once, by the process that ends the job. The
job is over when that file is there and the runner has let go of its locks; `gate
wait` and `gate ci` answer only then.

| `status` | `outcome` | Meaning |
| --- | --- | --- |
| `pass` | `pass` | Every step passed or was validly reused |
| `fail` | `code-failure` | A step of the code failed |
| `fail` | `infrastructure` | Setup failed, a rebuild nothing accounts for was stopped, or the result could not be signed |
| `refused` | `refused` | Nothing ran: a bad step list, a missing commit, no process ownership, no receipt key |
| `cancelled` | `cancelled` | Cancelled by name, or by `gate ci` closing out what a killed run left in the queue |
| `interrupted` | `infrastructure` | Its runner stopped while it ran |

Before it has a result a job reads as `queued`, `running`, `testing`, or (for a
request still in Class A) `checking`. None of those is an ending. `gate wait`
never ends on a job that has been started and has no result.

For a consumer:

- correlate by `jobId` and `nonce`, never by commit or time;
- take one ending per job: the signed one. A job is never given a second result;
- read `pass` only from a verified receipt whose `result.status` is `pass`. An
  exit code of 0 from `gate run` means "answered", not "passed";
- `gate ci --json` prints one document when every job has ended, with `final`
  (`pass`, `fail`, `refused`, `timeout`) and every job's result. It never answers
  `queued`.

## Authority inside a job

`gate authorize --operation compile|sign`, asked by a process inside a running
step, answers with the job, workspace, commit and stage it is bound to, or
refuses. An operation is allowed only to a process inside the process tree of the
step the gate started, for the operation that step was given, while the step
runs. A package step may sign only if the owner's step list names its signing
program by absolute path and SHA-256 (`"signs": {"program", "sha256"}`); the gate
checks that digest before the step starts, and starts the step without a shell,
so the process it starts is that program. Only that process may sign: a process
it starts, such as a bundler or a build script from the repository, is refused
even though it is inside the authorised step. The signing program asks
`gate authorize` directly, not through a shell.

## Legion

The handoff names Legion's C04, C05 and C08 and its evidence rungs R0 to R3. Their
definitions are not in this repository or its history, so this page does not map
fields to them; the agent working on Legion holds that mapping. What this page
fixes is the producer side: the statements, their bytes, the pins, the endings and
how to correlate them. The Class A verdict (`verdicts/<repository>/<commit>.json`,
`rightkit.class-a-verdict/1`) is still unsigned.
