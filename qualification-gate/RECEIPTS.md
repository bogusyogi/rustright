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

Unless the install sets a key folder, the key and the enrolment mark are in
the gate's home, which the same account can write. The owner's decision is a key
folder set at install time, outside the home and writable only by an
administrator, with `gate enrol` run once per machine, elevated (`DECISIONS.md`
G6): there the machine always counts as enrolled, and the gate does not sign
while it can write the folder (`PROTECTION.md`, section 4).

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

**Test key: never pin it.** Those vectors are signed with a fixed, published
private key (32 bytes of `0x07`): key id
`c8f193e678e762f9c4b28fc9e11a6e43d5cd792d2e1e376e56b80a76f22744ac`, host
`host-1`, gate build `bbbb…`. Anyone can sign with it. It exists only to show that
the bytes are the same; a receipt that verifies under it proves nothing. A
consumer pins only the `keyId` and `publicKey` that `gate enrol` printed on the
real machine, recorded by the owner (`DECISIONS.md` G6), and refuses that test
key id wherever it appears. The keys the acceptance tests enrol are made fresh in
each test's own home and thrown away with it; never copy one, or a receipt made by
a test, to a machine or a consumer's configuration.

| Statement | Schema | Domain line | Holds |
| --- | --- | --- | --- |
| `provenance` | `rustright.provenance.v1` | `rustright-provenance-v1` | Everything below. It holds host paths in step results, so it stays on the host |
| `publication` | `rustright.publication-claim.v1` | `rustright-publication-claim-v1` | Key, host, gate build, job, nonce, `gate` as commit and tree only, status and exit code, stage, and the SHA-256 of the canonical provenance payload. No path, no command, no environment. It can be published |

The provenance payload:

| Field | Meaning |
| --- | --- |
| `keyId`, `host`, `broker.brokerDigest`, `broker.version` | Who signed: the key, the machine, the gate build |
| `jobId`, `nonce`, `requestDigest` | Which request this answers |
| `gate.commit`, `gate.tree` | The exact commit and its tree |
| `gate.snapshot`, `gate.snapshotUnchanged` | The gate's copy of the commit the steps ran in, and whether every step that ran left it as the commit (the gate compares them after each step) |
| `gate.classA`, `gate.classASha256` | The Class A verdict the job was admitted on, and the SHA-256 of its bytes. `gate.classA` is `<GATE_HOME>/verdicts/<repoKey>/<commit>/<classASha256>.json`, written once when the job ends and never rewritten. `gate trim` keeps it as long as a kept receipt names it (`DECISIONS.md` G4) |
| `repoKey`, `workspace`, `to` | Repository, workspace and how far it went |
| `policy.digest` | The step list in force (the digest the job was queued with) |
| `policy.toolchain` | Digest of the toolchain fingerprints and declared environment the steps were keyed on |
| `result.status`, `result.outcome`, `result.exitCode`, `result.reason` | The ending (below): `status` in the contract's words, `outcome` in the gate's |
| `result.steps[]` | Each step's `name`, `status` (`pass`, `fail`, `cached`, `not-run`) and `inputs` (its cache key). A `cached` step also has `passedIn`: the job that last ran and passed that key on this machine, and `passedBy`: the SHA-256 of the gate program that ran it (empty for a pass stored before 9 December 2026). A pass stays reusable when the gate changes; this names which gate made it. The gate checks no signature itself (SSOT D10): admission follows `passedIn` to that job's own receipt. A pass stored by a run that signed nothing leads to no receipt |
| `contained` | How the steps' processes were owned: on Linux `process group, and the runner as subreaper`; on macOS `process group: a process that leaves it and outlives its parent is not ended`; on Windows `job object` |
| `startedMs`, `endedMs` | Times, in integer milliseconds |

The open fields of `result.json` that repeat signed ones (`id` and `job`,
`status`, `outcome`, `commit`, `workspace`) are compared by the verifier; a
difference refuses the receipt.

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

| `status` | Signed `result.status` | `outcome` | Meaning |
| --- | --- | --- | --- |
| `pass` | `SUCCEEDED` | `pass` | Every step passed or was validly reused |
| `fail` | `FAILED` | `code-failure` | A step of the code failed |
| `fail` | `FAILED` | `infrastructure` | Setup failed, a rebuild nothing accounts for was stopped, or the result could not be signed |
| `refused` | `REJECTED` | `refused` | Nothing ran: a bad step list, a missing commit, no process ownership, no receipt key |
| `cancelled` | `CANCELLED` | `cancelled` | Cancelled by name, or by `gate ci` closing out what a killed run left in the queue |
| `interrupted` | `FAILED` | `infrastructure` | Its runner stopped while it ran |

The signed word is the receipt contract's, the one its consumers compare;
the gate's own word is signed beside it as `result.outcome`.

Before it has a result a job reads as `queued`, `running`, `testing`, or (for a
request still in Class A) `checking`. None of those is an ending. `gate wait`
never ends on a job that has been started and has no result.

For a consumer:

- correlate by `jobId` and `nonce`, never by commit or time;
- take one ending per job: the signed one. A job is never given a second result;
- read a pass only from a verified receipt whose `result.status` is `SUCCEEDED`. An
  exit code of 0 from `gate run` means "answered", not "passed";
- `gate ci --json` prints one document when every job has ended, with `final`
  (`pass`, `fail`, `refused`, `timeout`) and every job's result. It never answers
  `queued`.

## Authority inside a job

`gate authorize --operation compile|sign`, asked by a process inside a running
step, answers with the job, workspace, commit and stage it is bound to, or
refuses. An operation is allowed only to a process inside the process tree of the
step the gate started, for the operation that step was given, while the step
runs. A package step may sign only if its step list pins, by absolute
path and SHA-256, every program the gate starts for it: `"signs": {"program",
"sha256"}` for a program run directly, or `"signs": [{"program", "sha256"},
{"program", "sha256"}]` for an interpreter and then its sealed script, named in
that order as the command's first words. The gate checks every digest before the
step starts, and starts the step without a shell, so the process it starts is the
pinned program. Only that process may sign: a process
it starts, such as a bundler or a build script from the repository, is refused
even though it is inside the authorised step. The signing program asks
`gate authorize` directly, not through a shell.

## RightKit's consumers

Proven on every push, on Linux, Windows and macOS
(`AcceptedByRightKit` in `acceptance/test_fixes.py`): a real job, on an
enrolled machine and asked for with a nonce, gives a `result.json` that
RightKit's own `packages/release/receipt-signature.mjs` accepts as both
statements (`verifyProvenanceSignature`, `verifyPublicationClaim`), with
RightKit's commit pinned in the workflow. The same test then checks, from
the verified payloads, what RightKit's consumers compare: `SUCCEEDED` and
exit 0 in both, the exact commit and tree in both, `snapshotUnchanged` with
a snapshot named, the Class A verdict by its digest and for this commit, the
nonce in both, the request digest recomputed from what was asked, and the
claim tied to the payload. A claim whose ending was changed after signing,
and a receipt offered for another job, are refused.

That is the signature layer and the facts; it is not RightKit's higher
consumers, which were written for the previous broker and are on HOLD in the
R2.2 file map. At RightKit `ad21508f` they differ from this contract in these
ways, which the migration settles on RightKit's side (R2.2: "no old-style
receipt is made up from a new job"):

| Consumer | Expects | This gate signs |
| --- | --- | --- |
| `qualification-verify.mjs` | One job per stage command, matched by `payload.request.requestedArgv`, `request.workspace` and `request.workspaceRoot` | One job per request, its steps in `result.steps`; the request is `requestDigest` over repository, commit, workspace, stage and nonce, and the commands are fixed by `policy.digest` |
| `qualification-verify.mjs` | A Class A verdict file named `class-a-<sha12>-…` | `verdicts/<repoKey>/<commit>/<classASha256>.json`, by path and digest; written once (`gate verdict-path` prints the commit's latest verdict, which is rewritten) |
| `gate-release-admission.mjs`, `app-acceptance-admission.mjs` | `command` one of `clippy`, `test`, `build`, `check`, `doc` (the previous broker's one Cargo command per job) | `command` is the stage the request went to: `check`, `b`, `build` or `package` |
| `gate-release-admission.mjs` | The nonce `contractJobNonce({runId, sealedSha256, step, call})` per job | Whatever nonce the request carried: the door passes that value with `--nonce` |

Fixed on this side to meet the contract (7 December): the result carries
`id`; the signed `result.status` uses the contract's words; the provenance
payload signs the snapshot and its integrity and the Class A verdict; the
claim's `gate` is commit and tree only.

## Cross-check against RightKit's shadow consumer (7 December 2026)

Read only. RightKit branch `qualification/release-gate-r22` at `bcb050c89`
("Verify consolidated signed jobs and claims in shadow"):
`verifyConsolidatedQualificationJob` in `qualification-verify.mjs`, and
`verifyConsolidatedPublicationClaim` in `receipt-signature.mjs`. The latter is
re-exported as the release and app-acceptance claim checks. The legacy
consumers are unchanged until checkpoint 6. The consumer's verdicts are shadow
only.

Evidence: RightKit's own proof (`scripts/ci/r22-receipt-proof.mjs`, which pins
our `5ea2a58`) also passes against our `7cfd820`. A scratch script, kept
outside both repositories, ran two real jobs (`--to build`, then `--to b`) on
one commit with the gate at `7cfd820`, and fed their receipts and claims to
those functions. It ran on Linux only; RightKit's proof workflow runs on
Linux, Windows and macOS.

| Row | Consumer at `bcb050c89` | Producer | Result |
| --- | --- | --- | --- |
| One receipt per job, not per cargo command | Verifies one job against the retained request, the sealed policy digest and the expected step names in order (`b:1`, `build:1`), each `pass` or `cached` with a 64-hex `inputs` | One job per request, `result.steps[]` by name, `policy.digest` | Matches |
| Class A file name | Path must end `/verdicts/<repoKey>/<commit>.json`; bytes read by path, SHA-256 compared to `gate.classASha256`, then schema, commit, tree, repoKey, workspace `.`, status, policy digest and checks compared | `gate.classA` = that path, `gate.classASha256` = digest of the file when the job ended Mismatch at `7cfd820`, fixed on the producer side (below). The consumer's path check must now accept `/verdicts/<repoKey>/<commit>/<classASha256>.json` |
| Stage names in the claim's `command` | `command` must equal the retained `to` (`check`, `b`, `build`, `package`) | `command` = the request's `to` | Matches (a claim for `b` offered as `build` refused, `request`) |
| Nonce bound to the request | The retained nonce, any non-empty string, inside the recomputed request digest and compared in payload and claim; no per-job `contractJobNonce` | Signs the `--nonce` the request carried | Matches (wrong nonce refused in job and claim) |
| Exact commit | Compared in the signed payload, the open fields and the claim | Signed in both | Matches (refused: `job answers a different request`; claim: `evidence`) |
| Exact tree | Compared in payload and claim, 40-hex required | Signed in both | Matches (refused in job and claim) |
| Signed snapshot | `snapshotUnchanged` must be `true`; `snapshot` must be an absolute path. The path is not compared with anything | Signed | Matches. The path is shape-checked only, which is what this document asks (compare snapshots only across one qualification). Altering either is refused (`signature`) |
| Class A digest | Recomputed from the file and compared | Signed | Matches (other bytes refused: `Class A evidence digest differs`; altered digest refused: `signature`) |
| Request digest | Recomputed from the retained `{repoKey, commit, workspace, to, nonce}` and compared | Signed | Matches (another workspace refused) |
| Claim bound to the payload | `payloadSha256` must equal the digest of the payload verified just before | Signed | Matches (another digest refused: `evidence`) |
| Negative: tampered claim | Signature checked first | — | Matches: an ending or a commit changed after signing is refused (`signature`) |
| Negative: receipt or claim of another job | `id` and `jobId` compared with the retained job id | — | Matches: refused (`job`) |
| Endings other than success | Only `SUCCEEDED`, exit 0, outcome `pass` is accepted | All five endings signed | Not checked: the shadow consumer admits successes only; refused endings are not yet read |

**The mismatch.** The gate writes the verdict file again on every request for
a commit, with a new `written_at`, and `gate trim` deletes it. The consumer
reads the file when it verifies. So a valid receipt is refused (`Class A
evidence digest differs`) as soon as any later request has been made for the
same commit, or after a trim. In the scratch run, the first job verified,
then a second request on the same commit was made, and the first job's receipt
was refused. The producer binds a file that does not stay as it was. The
consumer needs it to stay. Either the producer keeps the bytes a receipt names
unchanged, or the consumer verifies at job end only. **Resolved on the producer side** (`DECISIONS.md` G4, commit `9aeb601`). A receipt
now names a copy of the verdict at a path keyed by its digest,
`verdicts/<repoKey>/<commit>/<classASha256>.json`. The copy is written once and
never rewritten, and `gate trim` keeps every verdict a kept receipt names. The
commit's own `verdicts/<repoKey>/<commit>.json` is still rewritten on each
request; it is the gate's admission record and what `gate verdict-path` prints,
and no receipt names it.

Regression: `SignedReceipts.test_a_receipt_still_verifies_after_another_request_and_a_trim`
verifies job 1, makes a second request on the same commit, trims (job 2 and
every unnamed verdict removed), and verifies job 1 again. Mutations
`receipt-names-the-rewritten-verdict` and `trim-removes-a-kept-receipts-verdict`.

**What the consumer must change, and only this.** At `bcb050c89` it requires the
path to end `/verdicts/<repoKey>/<commit>.json`, so it now refuses every new
receipt (`Class A verdict is not the requested repository and commit`). With that
one check changed to end `/verdicts/<repoKey>/<commit>/<classASha256>.json`, in a
scratch copy outside RightKit, the scratch run above passes every row. That
includes the first job verified again after a second request on the same commit.
RightKit itself was not changed.

## Legion

The handoff names Legion's C04, C05 and C08 and its evidence rungs R0 to R3. Their
definitions are not in this repository or its history, so this page does not map
fields to them; the agent working on Legion holds that mapping. What this page
fixes is the producer side: the statements, their bytes, the pins, the endings and
how to correlate them. The Class A verdict (`verdicts/<repoKey>/<commit>/<sha256>.json` as a receipt
names it, `rightkit.class-a-verdict/1`) is still unsigned; its digest is signed.
