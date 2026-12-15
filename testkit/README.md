# RustRight E2E qualification kit

This kit qualifies one RustRight candidate through ten explicit user journeys and 63 named phases. Nine process journeys cover admission, the four public routes, direct Go QA, output reuse, enforcement, failure, cancellation, and recovery. Two phases of one native journey use real Node, Cargo, Rust executables and Go QA to check selective invalidation, compiler authority and cross-workspace reuse. The same native bodies can traverse the actual packaged RightKit launcher; see [PACKAGED-ENTRY.md](PACKAGED-ENTRY.md).

Each journey owns one coherent lifecycle and reuses its state across named phases. Independent process and native journeys may run concurrently, with a single package-level limit. Gate, alternate-version gate, and the independent probe are built once per source/toolchain/flags identity, outside individual fixtures. There are no benchmark loops, mutation sweeps, recurring Cargo speed comparisons, recursive self-qualification, or real remote CI dispatches in this runner.

[ACCEPTANCE-MAP.md](ACCEPTANCE-MAP.md) reconciles the 53 design groups and all 215 historical observations with actual source assertions, retained legacy/packaged checks and remaining evidence. The qualifier validates this mapping before building and binds its digest in the summary. Set `RR_RIGHTKIT_SOURCE_ROOT` to the paired RightKit checkout to verify its canonical design and source anchors too. A complete selected-manifest pass does not by itself establish historical-suite equivalence or publication eligibility.

## Running the journeys

RightKit declares the gate-journeys Go workspace in gate.json. After admission and vet it runs the process journeys with plain Go tests on the admitted copy. The managed process command excludes the single native journey, `TestNativeCargo`, during test selection. Every selected test must run and pass. Standalone qualification with `-lanes all` still requires that native journey and every process journey. Its parallel phases use separate repositories and ledgers. Their parent owns one gate service, broker, stand-in, Cargo home and intermediate directory. The broker schedules compiles under the account lock. Each workspace keeps its own outputs.

The standalone runner records a terminal outcome for every selected journey and phase in manifest.json. Use it for qualification evidence. Historic tests remain available while unmapped obligations in [COVERAGE.md](COVERAGE.md) are migrated. [Go cache behavior](GO-QA-CACHE-FIX.md) and [mixed inputs](MIXED-LANGUAGE-REUSE.md) describe the source fixes. The original archive patches are historical references, already addressed in this checkout.

From the checkout's `testkit` directory:

```sh
go run ./cmd/qualify -repo .. -lanes process -parallel 4 -out ../qualification-results
```

If `go` in the shell is a wrapper or a different program, invoke the actual compiler and pass the same path explicitly:

```sh
/absolute/path/to/go run ./cmd/qualify \
  -go /absolute/path/to/go \
  -repo .. -lanes process -parallel 4 -out ../qualification-results
```

The runner checks the selected executable's `go env` result and puts its directory first on the test subprocess PATH. A command named `go` is not accepted as evidence that a Go compiler exists.

Process-only qualification is deliberately reported as `partial_pass`. It proves the selected process contracts; it does not prove Rust compiler behavior. The native journey remains excluded until explicitly selected. To qualify the complete declared manifest when native execution is authorized:

```sh
go run ./cmd/qualify -repo .. -lanes all -parallel 4 -out ../qualification-results
```

`-lanes native` runs only the native journey and its two phases and is also partial qualification. An explicitly selected lane cannot pass by skipping a required case. Missing native prerequisites are failures, not green skips.

### Options

| Option | Default | Meaning |
| --- | --- | --- |
| `-repo` | `.` | RustRight checkout containing `qualification-gate/src` and this `testkit` directory. |
| `-lanes` | `process` | Exactly `process`, `native`, or `all`. |
| `-parallel` | `4` | Maximum concurrent journeys and harness Go compiler packages, between 1 and 64. Process and native journeys share this cap; phases within each journey retain dependency order. |
| `-out` | OS temporary directory / `rustright-testkit-results` | Parent of a newly created, unique result directory. Existing runs are retained. |
| `-cache` | OS user cache / `rustright-testkit/binaries` | Persistent cache for the three shared executables. |
| `-go` | Runner toolchain's `GOROOT/bin/go` | Explicit Go compiler executable, with PATH fallback only if that default is unavailable. |
| `-gate` | Build the candidate | Optional prebuilt gate for development validation. Its binary hash is recorded, but its correspondence to checkout source is unverified, so the run cannot claim full qualification. |
| `-rightkit-entry` | Direct engine requests | Actual unpacked `bin/rightkit-gate.mjs` used by the existing native journey; requires the native lane and `-rightkit-archive`. |
| `-rightkit-archive` | None | Exact `.tgz` launcher archive. Every unpacked regular file is checked against it before and after the journeys. |
| `-node` | PATH Node | Real Node executable for the packaged launcher. Its bytes are recorded with the archive and entry. |
| `-timeout` | `15m` | Go test deadline and bound for each preparation command. The outer test command has one extra minute for final termination. |

Exit code 0 means every selected requirement completed successfully. Read `status`, `scope`, `selected_lanes`, `excluded_lanes`, and `full_qualification` in the summary to distinguish partial validation from a complete declared-manifest run. Exit code 1 is a qualification failure; 2 is invalid invocation or failure to create the result directory.

Sequential subtests are dependent phases of their parent journey. They share state established by earlier phases and are not supported as standalone selectable tests. Run the complete parent journey when diagnosing it; selecting only `TestJourney/later-phase` can omit its prerequisites. Qualification always runs the complete selected manifest and does not expose a `-run` or `-skip` filter.

## Execution order and reuse

1. Resolve the candidate, toolchain, selected lanes, manifest, and source identity. The manifest is checked against actual Go test function declarations using the Go parser, so a test name inside a string or a comment is not counted as coverage.
2. Check formatting with `gofmt -l`, then run `go vet ./...` once for the candidate module and once for the kit. A failure stops before candidate/probe builds or any journey execution.
3. Reuse verified binary-cache entries or build the candidate gate, alternate-version gate, and probe once. Cache keys include source content, compiler executable digest, effective Go build environment, and build flags. A binary is reused only after its stored digest matches its current bytes. Candidate source is rechecked before a newly built gate is published.
4. Run the root test package once with `go test -vet=off -json -count=1 -parallel N -timeout D .`. Vet is disabled only for this command because Class A has already run it. `-count=1` prevents a cached test result from replacing execution; compiled packages still use Go's normal compilation cache.
5. Require a terminal outcome for every manifest journey, fail any selected case that skips, record excluded lanes separately, and recheck source identities before reporting success.

`GOCACHE` and `GOMODCACHE` are resolved once and preserved as absolute paths outside the run's fixture directory. Top-level fixtures receive isolated repositories, gate homes, Cargo homes, logs, and independent ledgers while sharing immutable executables and compilation caches. The runner does not delete external caches or existing result directories.

For its own Class A, build, and test commands, the runner sets `GOFLAGS=-p=N` from `-parallel`. This explicitly replaces ambient or Go environment-file flags, preventing hidden test filters and extra race/benchmark work from changing qualification. The setting bounds the harness's Go package compilation. RustRight retains its own workload admission, lease, and scheduling policy.

The binary cache is an optimization, not an outcome cache. Every selected journey executes on every invocation. There is no claim of a fixed number of seconds: `summary.json` reports actual command and journey durations, allowing slow setup, compilation, service readiness, execution, and cleanup to be examined from the associated logs. Its wall clock starts when the runner starts; initial compilation of the runner by `go run` happens before that clock. Measure the outer command separately when reporting total first-launch latency.

## Declared journeys

The machine-readable allowlist is `manifest.json`. Adding or renaming a top-level test requires changing the manifest; an unlisted test fails qualification rather than silently growing the suite.

| Journey | Lane | Contract |
| --- | --- | --- |
| `TestCommittedSourceAndClassA` | process | Reject before work, correct selected inputs, verify committed artifacts, reuse warm/unrelated inputs, ignore dirty working-copy input, and restart with an alternate gate version. |
| `TestGoQAIndependentAfterClassA` | process | Execute real Go QA after Class A and independently observe direct test outcomes. |
| `TestGoQAProducerIntegrity` | process | Consume a declared producer artifact only after verified production. |
| `TestRecoveryFailureRepairAndStatusContract` | process | Fail, repair, reuse, and inspect status through one lifecycle. |
| `TestRecoveryCancellationQueueProgressAndRestart` | process | Cancel owned work, allow queued work to progress, verify descendant exit, and restart services. |
| `TestEnforcementFloorAdmissionAndTamper` | process | Refuse a fresh home, admit an explicit floor, and reject tampering. |
| `TestEnforcementLeaseAuthority` | process | Reject external processes claiming another request's compilation authority. |
| `TestMixedStepSelectionAndArtifactReuse` | process | Select frontend, Rust-declared, and packaging steps using input changes and independently verified output bytes. |
| `TestMixedWorkspaceSetupInvalidation` | process | Diagnose broad setup invalidation, then prove the configuration correction in the same fixture. |
| `TestNativeCargo/frontend` | native | Use real Cargo artifact events and actual executables to distinguish independent frontend changes, Rust source changes, and frontend data embedded by Rust. |
| `TestNativeCargo/reuse` | native | Use real Cargo to verify reuse of an identical shared dependency across independent workspaces. |
| `TestNativeCargo/rustup-progress` | native | The Rustup observer records installer progress as Rustup 1.28 and 1.29 word it, passes every byte through, and keeps other installer output out of its ledger. |

Process probes show which commands ran and which bytes they produced. They do not substitute for native compiler evidence. The workspace-setup witness describes an existing invalidation limitation; passing that witness does not mean arbitrary frontend setup configurations avoid Rust work.

The ten journeys are this kit's explicit scope. Passing them does not assert that every test in the historical suite has been migrated, that every operating system has been exercised, or that RustRight is free from all defects. Results identify the actual host OS and architecture.

## Evidence in each result directory

- `summary.json`: machine-readable status, scope, candidate commit and dirty state, tracked diff hash, source file hashes, kit source/manifest hashes, toolchain/environment, executable hashes and cache use, selected/excluded lanes, command durations, and every terminal test/subcase outcome.
- `summary.txt`: concise outcome, counts, actual wall time, failure reasons, and evidence directory.
- `candidate.patch`: tracked changes under the candidate source/configuration/workflow paths against HEAD. Known untracked Go build inputs are represented by their source hashes; arbitrary untracked files are not read into this artifact.
- `class-a-*.log`: formatting, vet and mutation catalogue validation output.
- `build-*.log`: one log for each actual build; a cache hit is recorded in the summary instead of rebuilding.
- `tests.jsonl`: the unmodified `go test -json` event stream, including named phases and assertion output.
- `tests.stderr.log`: Go test command stderr.
- `observations/`: retained actual Git/fingerprint call ledgers, finite cold/warm/edit counts, and measured interval-union reports. These survive successful fixture cleanup; unobserved engine time remains explicit.
- `fixtures/`: failing fixture repositories, gate state, independent probe events, service logs, and any recorded process ownership evidence retained for diagnosis. Successful fixtures normally remove only their own temporary directory after cleanup.

Source and binary hashes bind the report to the working candidate actually used, including recorded dirty source inputs. A prebuilt `-gate` is always labeled unverified. The runner records the actual compiler binary, not just a requested version string. Source changes detected during qualification make the run fail rather than produce a misleading success.

## Cleanup boundaries

Ordinary fixture cleanup cancels jobs owned by that fixture and stops its own service processes. Runner cancellation targets the newly created command process group on Unix, or uses a bounded Windows `taskkill /T` fallback for the exact command PID. There is no image-name kill and no global process sweep.

A Go test timeout is a panic and may bypass normal fixture cleanup. Gate jobs deliberately create independent sessions, so the runner process group alone cannot guarantee cleanup of all detached jobs after an abrupt test failure. Failed runs retain fixture paths and recorded PID evidence for diagnosis. A saved numeric PID is not sufficient authority to kill a process later because it may have been reused; the runner never does that automatically.

## Extending the kit

Prefer another sequential phase in an existing journey when it uses the same state and tests the next meaningful transition. Create a separate journey only when it needs independent initial state or a distinct concurrency boundary. Make initialization explicit, put `RequireLane` before `t.Parallel`, and use the independent probe ledger plus actual artifacts for observable claims.

Keep build tooling out of per-case setup. Do not build the gate in a test, recursively run the entire suite from a gate fixture, clear shared compilation caches, or infer compiler reuse solely from a gate-reported cache flag. Native evidence belongs in a native journey and must fail if its selected prerequisites are unavailable.
