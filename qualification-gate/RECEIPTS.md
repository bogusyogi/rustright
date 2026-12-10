# Results: what the gate produces

What the gate gives a caller about a job: its result file, how a job ends, and
what a process inside a job may ask the gate. This page describes the gate as it
is in `src/`; where they disagree, the source is right.

## No signed receipts (10 December 2026)

The gate no longer signs its results. The owner's design of 10 December 2026
(`DECISIONS.md`, "Three commands, no signing") has three commands, run with no
manual step and no signing: Class A; Class A and the local compile; and those
two followed by CI. Signed receipts, `gate enrol`, `gate verify-receipt`, the
`--nonce` option, the receipt key folder and signed owner step lists were taken
out on that day. The history of this file up to commit `e3a2aed` describes them.

RightKit's release pipeline read those receipts (its R2.2 consumer). That
consumer has to be retired on RightKit's side; it is not this repository's.

Application release signing is separate and stays: a package step may sign an
application, under "Authority inside a job" below.

## Endings, and correlating them

A job has one result file, `<GATE_HOME>/jobs/<id>/result.json`, written once, by
the process that ends the job. The job is over when that file is there and the
runner has let go of its locks; `gate wait` and `gate ci` answer only then.

| `status` | `outcome` | Meaning |
| --- | --- | --- |
| `pass` | `pass` | Every step passed or was validly reused |
| `fail` | `code-failure` | A step of the code failed |
| `fail` | `infrastructure` | Setup failed, or a rebuild nothing accounts for was stopped |
| `refused` | `refused` | Nothing ran: a bad step list, a missing commit, no process ownership |
| `cancelled` | `cancelled` | Cancelled by name, or by `gate ci` closing out what a killed run left in the queue |
| `interrupted` | `infrastructure` | Its runner stopped while it ran |

Before it has a result a job reads as `queued`, `running`, `testing`, or (for a
request still in Class A) `checking`. None of those is an ending. `gate wait`
never ends on a job that has been started and has no result.

For a caller:

- correlate by job id, never by commit or time;
- take one ending per job. A job is never given a second result;
- an exit code of 0 from `gate run` means "answered", not "passed";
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

## The Class A verdict

The Class A result for a commit is written to
`<GATE_HOME>/verdicts/<repoKey>/<commit>.json` (`rightkit.class-a-verdict/1`)
and, once, to a copy keyed by its digest; each job admitted on it carries that
digest as `class_a_sha256`. A job whose verdict changed under it is refused.
