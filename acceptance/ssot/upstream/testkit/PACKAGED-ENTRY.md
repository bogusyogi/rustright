# One native lifecycle through the distributed entry

The optional packaged mode changes the request transport of the existing
`TestNativeCargo/frontend` and `TestNativeCargo/reuse` bodies. It does not create
another application fixture or replace the real engine with a scripted reply.

From `testkit`:

```sh
go run ./cmd/qualify -repo .. -lanes all \
  -rightkit-entry /unpacked/package/bin/rightkit-gate.mjs \
  -rightkit-archive /qualified/rightkit-release.tgz \
  -node /absolute/path/to/node \
  -out /qualification-evidence
```

The equivalent inputs are `RR_RIGHTKIT_ENTRY`, `RR_RIGHTKIT_ARCHIVE` and
`RR_NODE_BIN`. Supplying an archive without its actual entry, or selecting only
process tests with packaged mode, is an error.

## Source and byte binding

The runner builds or reuses its source-bound gate once, then verifies and stages
those same bytes under `RUNNER_TEMP/gate-bin`. This is the directory the real
hosted launcher admits. The summary's `artifacts` entry named `gate` names that
actual staged executable and retains the original build source hash, key and
digest. Supplying `-gate` still means unverified source correspondence; no
commit-shaped version string upgrades that input into full qualification.

The runner records the archive, entry and Node executable digests. TestMain
compares the entire unpacked package file set and each file's bytes with the
archive before and after the run. Missing, added, substituted, duplicate or
unsupported linked archive members fail acceptance. A source checkout named
like a package is not accepted in place of matching archived bytes.

Each request invokes the archive's real JavaScript entry with `--json`. Its one
response must contain the underlying gate fields plus the door's selected stage,
engine path, engine commit, engine digest and exit code. The harness does not
submit a second gate request to manufacture a matching result. Actual request
commands, output, error output, exit code, elapsed time and archive identity are
retained under `packaged-entry/` in the result directory even when successful
fixture working directories are removed.

## Reuse and parallelism

The production hosted door uses one-shot `gate ci`, which owns its GATE_HOME
until that request finishes. Packaged mode therefore serializes only individual
requests sharing the native owner's home. The two existing native scenarios may
interleave their dependency phases. They keep the same shared Cargo build
directory and their separate final-output directories. No resident services are
started in that home in packaged mode.

The direct engine mode retains the resident owner and parallel native clients.
The existing process journeys retain their resident scheduling, cancellation,
lane-release and ownership assertions in both modes. The adapter does not use a
private product transport override or claim that hosted one-shot requests prove
resident concurrency by themselves.

The native frontend sequence now builds an actual Node module, runs actual
Cargo through a Node wrapper declared as Cargo-capable, executes the Rust
binary, executes the frontend module, and runs real Go QA on the verified Rust
and frontend products. It carries the same warm state through frontend-only,
Rust-only and genuinely embedded frontend changes. Native tool observers delegate
to the actual programs and record calls independently of gate status and Cargo
JSON. Compiler-event duplicates and explicit freshness remain checked.

The same lifecycle supplies an authorized real compiler positive, an undeclared
test-phase compile whose child error is swallowed, a non-Rust Node workspace
under a valid Cargo ancestor, a Node wrapper attempting undeclared Cargo, and a
Go test attempting Cargo despite its narrowly scoped Go-native capability. These
failures must come from the actual admission boundary and leave no successful
undeclared compiler output. No Cargo elapsed-time race is added.

## Four routes and strict preflight

The existing failure/repair journey now also requires these named phases:

- `preflight_admits_without_local_compilation`
- `ci_only_dispatches_without_local_build_or_go_qa`
- `ci_only_reuses_its_bound_dispatch`
- `compile_runs_local_work_without_dispatch`
- `ci_runs_local_work_before_dispatch`
- `declared_go_compilation_has_a_real_authorized_positive`
- `preflight_refuses_hidden_go_compilation_even_if_the_child_error_is_swallowed`

These use the real gate, valid committed workflow prerequisites, real local
workloads and real Go. A controlled external `gh` transport records the actual
dispatch and create-only binding commands without sending remote mutations.
That positive is dispatch-boundary evidence, not a hosted workflow conclusion.
The real RightKit qualification must still join successful native host results
and bind the final package consumed by the publisher.

The Go observation is outside the test body's success report: a Go test may fail
before its body, so an absent test witness alone cannot prove no local compile
was attempted. The strict-preflight negative additionally reaches the real
Go compiler admission guard from an indirect child command. Its positive compiles
one actual leaf Go object without rebuilding a cold standard library. A command
that swallows its child's error must still fail through the gate's per-command
refusal witness.

Direct Go QA's narrowly scoped native-tool capability is not a Rust compile
lease. Go witnesses call the actual gate authorization endpoint and require
Rust/native compile authority to be denied, with no inherited Rust lane budget
or target directories. They do not confuse an opaque nonempty capability token
with permission to compile arbitrary native code.

## Evidence limits and retained assertions

The manifest requires all ten journeys and 56 declared phase outcomes. Selected
skips, missing phases, duplicate terminal outcomes and unlisted executions fail
the runner. Dirty candidate sources and an unverified prebuilt gate remain
partial results. The combined workflow must separately require the actual
Windows and macOS results; a Linux run does not stand for either host.

This strengthening does not establish complete equivalence with every historical
assertion or retire the 243 legacy mutation witnesses. In particular, existing
path-alias/escape component tests, standard output-reference parsing tests and
RightKit planner self-selection tests retain distinct assertions. Production
signing, interactive Windows no-visible-console observation, hosted cache
restore/advance, once-under-lock preparation and real external publication need
their respective concrete witnesses. A design row or a passing compact manifest
alone is not proof that these external boundaries ran.

The current RightKit packed native journey remains a required companion. It
uses the real standard, repairs a stale nested Cargo lock through the shipped
maintenance command, verifies the actual stored/recipe reader, and rejects an
output-free failed required test with intact build bytes. The adapter's explicit
controlled floor isolates engine behavior and does not replace those assertions.
PR31's same-tree/new-parent cache test and complete required-outcome checks are
retained as well. See [ACCEPTANCE-MAP.md](ACCEPTANCE-MAP.md) for the exact scope of
the source crosswalk and outstanding candidate evidence.
