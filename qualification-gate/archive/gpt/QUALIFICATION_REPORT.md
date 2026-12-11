# GPT qualification ledger (in progress)

Status: INCOMPLETE — NOT QUALIFIED. This is a working ledger, not evidence that the exit gate is satisfied. Candidate branch: `qualification/gpt`.

| Requirement / source | Scenario and independent outcome | Evidence | Result |
| --- | --- | --- | --- |
| P0 native Go tests, vet and Linux race | Handoff commit; Linux, macOS and Windows tests and vet; Linux race | [run 48320956711](https://github.com/bogusyogi/rustright/actions/runs/48320956711), `684bbc3062f40c980a24b82d063c1e0e76f16878` | Pass; macOS/Windows race steps skipped by workflow |
| P0 full inherited acceptance | Existing workflow enabled on GPT branch without changing assertions | [run 48321646402](https://github.com/bogusyogi/rustright/actions/runs/48321646402), `fdd0deb0c2468a6a2ed3d7d4f62095767fdafc92` | In progress; Linux native and sample on all three platforms passed, remaining jobs pending as last observed |
| P1 probe timeout and descendants | Unix shell starts a child that writes after one second; deadline 100 ms; child must not survive | [run 48322189479](https://github.com/bogusyogi/rustright/actions/runs/48322189479), `ffee184601afc0d2ff8432879d927fd8dabb5602` | Reproduced failure: returned in 1.0027 s, child wrote marker |
| P1 probe timeout and descendants | Own probe tree and end it on completion or timeout; regression | [run 48322523806](https://github.com/bogusyogi/rustright/actions/runs/48322523806), `1e36b67c931a62efe94d217a18d3c3f64b68d6e9` | Regression passed on Linux; Linux and Windows jobs failed old scope-count assertion. Updated assertion at `01fbc709d9bea590dada5ca58554802a59a07f2b`; [rerun](https://github.com/bogusyogi/rustright/actions/runs/48323067340) pending |
| G7 scope cap | Count production Go file newline counts from Git tree at fix SHA | `1e36b67c931a62efe94d217a18d3c3f64b68d6e9` | 7,098 / 7,100 lines; unchanged cap |

Pending: entire historical regression map and replay; trustworthy cross-platform external process observers; full input, setup, target and receipt audits; broker fault injection and resource model; randomized tests; real-app and performance qualification; ten consecutive green native runs on a frozen commit; final report and freeze. Pinned private app baselines, owner configurations, original SSOT/Master V6 and an approved private execution context are needed for application acceptance. No physical machine use authorized. Current shell has no working Go toolchain or Cargo and GitHub clone fails through the configured proxy; CI is being used while checkout access is investigated. Do not infer a pass from an unfinished or skipped job.

Update: Linux native tests, vet and race and the differential job passed at `01fbc709d9bea590dada5ca58554802a59a07f2b` in run 48323067340; Windows native tests and vet passed and macOS was queued at last observation. Historical archive main resolved to `e305605fa8f4ddea050c3a5edf605187e13e426a`; the regression CSV is under `docs/audits/loop-2026-11-10/ssot-data/`. Mapping and replay remain undone. Code review found `pipelineRun` resolves configuration and executes declared fingerprint probes before rejecting unknown workspace IDs; this is uncorrected and untested.

An attempted branch-specific opt-in for full qualification jobs was rejected by automatic review because it would suppress ordinary GPT-branch qualification jobs. No change was made; don't bypass that rejection.

## Subsequent observations

- Probe repair and its updated scope assertion passed all four jobs in [run 48323067340](https://github.com/bogusyogi/rustright/actions/runs/48323067340) on `01fbc709d9bea590dada5ca58554802a59a07f2b`. Race ran on Linux; the macOS and Windows race steps were skipped.
- A local independent Git witness showed that a valid Unix filename beginning `:(exclude)` was interpreted as pathspec magic by `git ls-tree` and refused, while a literal pathspec read it. Literal path handling and a Unix regression were committed at `941f3f553ca2314bb5c9f53fcf378e3f90d9187c`, then refined within the production line cap at `e8ce7c7e7db27aabd5e9ea7eaca63a255410abce`. Its [laboratory](https://github.com/bogusyogi/rustright/actions/runs/48324578541) and [full suite](https://github.com/bogusyogi/rustright/actions/runs/48324578642) were queued when recorded. This witness demonstrates a compatibility defect, not a false pass.
- The archived historical source's main snapshot was resolved to `e305605fa8f4ddea050c3a5edf605187e13e426a`; its regression ledger is under `docs/audits/loop-2026-11-10/ssot-data/`. Mapping and replay remain outstanding.


### Follow-up CI verification

- The targeted macOS rerun for `316882c2` succeeded. All four jobs in [48317192107](https://github.com/bogusyogi/rustright/actions/runs/48317192107) now show success.
- The inherited acceptance suite on `fdd0deb0` passed all seven jobs in [48321646402](https://github.com/bogusyogi/rustright/actions/runs/48321646402).
- On code SHA `e8ce7c7e7db27aabd5e9ea7eaca63a255410abce`, the laboratory differential and Linux and Windows jobs passed. The full suite's native jobs on all three platforms, Linux and Windows sample jobs, and mutation job passed. The macOS laboratory and macOS sample jobs were cancelled. GitHub accepted targeted rerun requests for both, and both were queued when checked. These runs do not yet meet the frozen-candidate exit criterion.

### Workspace validation and CI follow-up

- The macOS sample rerun on `e8ce7c7` passed, completing all seven inherited jobs in [48324578642](https://github.com/bogusyogi/rustright/actions/runs/48324578642). The macOS laboratory job in [48324578541](https://github.com/bogusyogi/rustright/actions/runs/48324578541) was cancelled again after the targeted rerun.
- The pipeline now rejects unknown workspace IDs before collecting fingerprint context. The new regression supplies a failing probe and verifies the request returns the unknown-workspace error. Existing configuration callers still refuse failed probes, and valid pipeline requests still check probes before Class A. Verification is pending on this commit; the production Go line count increased from 7,098 to 7,100.

### Setup, evidence and model follow-up

- The prior workspace-validation finding was fixed at `0373f546eebaee23325ece2ae46ac15740997991`; its regression checks that an unknown workspace is refused before running a failing fingerprint.
- Linux [run 48403811767](https://github.com/bogusyogi/rustright/actions/runs/48403811767) on `4690a769818ac9ea65a279f96bd100b8f0948a17` reproduced stale Class A setup: a declared environment value changed from first to second while the generated output remained first. `e62e384b0d75cfccb9aeca951e2c806c8af68a42` incorporates resolved context into setup keys for both Class A and workspace paths. Its Linux native/vet/race and differential and Windows native jobs passed; macOS and the inherited suite remained in progress when recorded.
- The Linux strace observer now records compiler argv, process exit events, host and source-tree identity, command outcomes and product hashes, and rejects unparsed successful or truncated invocations. Its differential and Linux, macOS and Windows native jobs passed in [run 48404457402](https://github.com/bogusyogi/rustright/actions/runs/48404457402) on `4c2aab540d7140bd99edcaa78589a79883a089d6`. This is not a cross-platform external observer or a real-application result.
- Linux [run 48404720640](https://github.com/bogusyogi/rustright/actions/runs/48404720640) on `fe98be98dbefd0fdc2a1076ad1c0d5b51448022e` reproduced acceptance of an unreadable product and legacy empty digest, and blocking on a FIFO. `ccebea645a55ff58a93482496eb880aac6997a6e` rejects unreadable and nonregular evidence; validation is pending. The product-digest mutation was adapted at `3c870f0d7e0425dcf6d01b8b6e3a2594de5bc7c0` to exercise the same assertion after refactoring.
- Seeded tests exercise queue selection against a logical model and claim persistence under filesystem faults. These cover neither subprocess crashes nor resource recovery; platform execution and full fault qualification remain pending.

### Continuation checkpoint — independent branch

- Scope-cap assertion removed at `33ee6078` following owner authorization; substantive scope assertions remain. Earlier scheduler fault work is in the branch history. CI for the newest commits has not yet been verified.
- `732ad049`: refresh retention metadata on verified cache passes, per-file hits, stored outputs and target hits. The differential laboratory ages the active target and pass files, reuses them, trims, then requires the target to survive and no compilation on the following request. [Laboratory](https://github.com/bogusyogi/rustright/actions/runs/48410689071) and [inherited](https://github.com/bogusyogi/rustright/actions/runs/48410690025) were queued at last check; no pass claimed.
- `577901bf`: queued admission now checks exact immutable Class A verdict bytes, scope and policy, and a digest of resolved context and pinned Blueprint tool identity. Later Class A setup replacement must not revoke earlier admission; legacy unsigned descriptors still require current cached checks. Existing mutable-verdict tampering refusal is retained. Added three acceptance cases: queue two revisions then replace the check setup on a third; reject changed admission context; reject changed immutable bytes. [Laboratory](https://github.com/bogusyogi/rustright/actions/runs/48411237457) and [inherited](https://github.com/bogusyogi/rustright/actions/runs/48411237571) were queued. This is a candidate repair, not a proven result. Validate schema compatibility with both pinned shadow receipt consumers and all inherited tests.
- This checkpoint adds the literal .git/HEAD sample witness (generated source and generator agree) and a native Cargo frontend-root/nested-manifest acceptance test. The latter requires a cold build, identical warm reuse, preservation of unchanged frontend output across Rust-only edit, correct rebuild on a frontend input edit and another warm no-op. It is a diagnostic fixture, not qualification of an actual Tauri application. Neither new witness has run yet.
- Immediate continuation: inspect current CI on the exact latest SHA; repair any failures without dropping assertions. Complete the pending resource pool/cancellation audit (including lost native-tool tokens and Cargo implicit slots), setup generation/rebuild accounting, product integrity, target reuse/performance and remaining historical replay. No frozen ten-run sequence or real-app qualification has been completed. No private source was copied here. The local chat container cannot resolve GitHub and has Go 1.23.2, no Cargo; branch writes and CI use connector access. Do not infer a locally reproduced test result from a queued CI job.

### CI correction and next resource finding
- The trim-retention candidate `732ad049` passed Linux strace differential, Windows configured-compiler differential, and Linux and Windows native laboratory jobs in run 48410689071; macOS jobs had not completed. Full inherited verification remains open.
- On `2bfb16e7` Linux and Windows build/vet failed because the read-only CLI inspection caller still used the old Class A admission signature. Corrected that caller and retargeted the existing changed-output mutation to the equivalent refactored check; neither assertion was weakened. Also reject nonfinite core-share values (a NaN otherwise survives the clamp and can collapse the CPU budget), with unit regression. Verification is pending.
- Resource audit: the inherited two-Cargo-job test permits three simultaneous compiler processes for a nominal budget of two. The broker's shared pool has budget-minus-one explicit tokens but every independent Cargo root can contribute an implicit slot. Native wrappers also defer token return in the process that may be killed. Both are unresolved; do not claim a strict common allowance or crash-safe token recovery. A correct repair must account for all root implicit slots and prove cancellation/restart behavior, not blindly replenish unowned FIFO/semaphore tokens.

### Resource-accounting candidate and CI follow-up
- Linux/Windows cheap native checks passed on `e2afd67c` in 48417737815, but cold differential/sample runs refused every queued job. The immutable admission reader used a receipt decoder whose JSON numbers were incompatible with the verdict validator; decode the verdict using the same numeric representation as the existing file reader. Add an exact write/read/admit unit witness and retain changed-context and tamper refusals. The Windows live-lane fault test now uses a deterministic malformed descriptor and asserts it is actually unreadable; the separate sharing-violation retry test remains.
- The existing shared jobserver had N-1 explicit tokens plus one implicit slot per Cargo root. This candidate reserves each admitted runner's implicit root from the same N-token pool before launch, and returns it after the compiling lane and its lock are released. Reserve already-ready peers before starting the first. Tighten real-Cargo peak concurrency from three to two at a budget of two. Native roots can now use their already-reserved slot; remove the former test's serialization assumption while retaining overlap, nested-tool and budget-of-one tests. Native wrappers no longer directly own borrowed tokens: their step runner retains grants until completion or process-tree termination. Added witnesses for abandoned explicit token recovery and root reservation recovery while another reservation remains held. Updated the existing budget-of-one mutation to remove the new root-slot path; retained the per-file-version mutation by explicitly testing an older commit's cached check after a newer check.
- This is an unverified candidate, not completed resource qualification. Broker/runner hard-kill recovery of arbitrary Cargo-owned tokens, multiple independent Cargo roots inside one opaque shell command, native-tool internal fanout and actual utilization/fairness remain to be measured or repaired. No unsafe token replenishment on guessed owner death. Verify the new implementation on all native runners and finish the fault matrix before freezing.

### Setup integrity and scope follow-up
- On `b666bc12`, independent Linux and Windows Cargo differentials passed (48419721132), as did the inherited Linux sample (48419721319). Linux/Windows cheap native and inherited Linux native failed the exact scope-setting allowlist, which had not accounted for the new internal grant path. The updated assertion lists only that internal variable and a new test rejects caller injection. No CLI or owner policy field has been added. The pool tests also close their OS handles; Windows pool names use random generation identity to avoid aliasing two live pools in the same process.
- Setup evidence now uses the content-mode walk without Cargo-specific exclusions; nonregular/unreadable files fail closed. The setup key binds preceding setup keys and output declarations so an install change cannot leave a cached render consuming old generated inputs. Each successful setup must leave the commit unchanged and provide all declared outputs before a pass marker is written; failure to persist the marker fails the setup. Replaying a predecessor with changed/unproven output forces downstream setup to rerun. New witnesses cover same-size/time changes in nested generated folders, a dependent setup after an upstream edit, missing declared outputs, and setup editing tracked files before Class B. Existing setup marks will intentionally invalidate once for the changed evidence semantics. Performance of very large frontend output trees still needs real-app measurement. All new assertions and the full inherited mutation suite need verification on this commit.

- CI 48420726150 and 48420726114 failed before qualification: setup.go retained an unused os import after the content-evidence refactor. Removed the unused import. No behavioral verification claimed from those runs. This was a preventable cheap preflight failure; no expensive build should be launched on a failed Go compile.

### Warm workspace retention

- At `a876b2e7`, all six laboratory jobs in [48447405540](https://github.com/bogusyogi/rustright/actions/runs/48447405540) passed. [Inherited run 48447405413](https://github.com/bogusyogi/rustright/actions/runs/48447405413) passed all three sample jobs, but failed native acceptance and mutation. Linux native had errors in forged-job/result coverage and an overlapping-workspace assertion failed. Mutation reported three moved source patterns: setup output size, stored output mode and Cargo link evidence. These need repair and rerun.
- The warm-retention regression backdates only a known successful target marker, proves an identical request is a true cache hit, runs trim, and requires the workspace to remain warm. The repair renews the marker on verified fully cached admission and coordinates workspace planning and enqueue with trim through an OS lock. Verification is pending. The lock can briefly serialize workspace planning; Class A execution remains outside it.

- Compatibility follow-up at `8927ac8`: broker derives a missing repository key for a readable, structurally valid queued descriptor, then keeps normal admission and refusal in the runner. Corrupt descriptors stay queued without blocking healthy entries. The three stale mutation substitutions were moved to the equivalent current checks. CI verification is pending.
- The literal HEAD scenario passed the standalone sample jobs but failed the Linux service sample because that fixture copies the Cargo workspace into a shallower repository. Both the generator and checked-in build script now find the nearest ancestor with a Git entry, then still require the literal `.git/HEAD` file. This preserves the negative control for a Git-directory link file. Native validation is pending.

### Equivalent Gate replacement witness

- All six laboratory jobs passed on `f5d83227` in [48452506124](https://github.com/bogusyogi/rustright/actions/runs/48452506124). All three sample jobs passed in the inherited run [48452506096](https://github.com/bogusyogi/rustright/actions/runs/48452506096); native acceptance and mutation were still running when checked.
- The Linux laboratory now also builds an equivalent Gate binary with a distinct embedded version. The same warm fixture must retain functional output with zero compiler invocations, and the installed stand-in hash must match the replacement. This tests a same-behavior binary upgrade, not a changed compiler toolchain. CI verification is pending.

### Queued revisions and replacement evidence

- [48453410539](https://github.com/bogusyogi/rustright/actions/runs/48453410539) passed all six laboratory jobs on `1b66261`; the Linux differential log explicitly reports the equivalent-replacement case passing with its installed binary hash, no-compiler and functional-output assertions. The inherited workflow remained in progress when checked.
- Added an acceptance case that queues two different revisions, checks a third, and only then starts the broker. It requires a passing terminal result for each queued revision and reads the last built artifact to verify the second revision's bytes. Native execution is pending. Full application qualification and the frozen ten-run requirement remain open.

### Windows replacement and mutation reachability

- Laboratory run [48454729907](https://github.com/bogusyogi/rustright/actions/runs/48454729907) on `cc7098cc` failed only Windows native unit tests. The held replacement test reported a missing JSON state during 332 reads under concurrent replacement. This repair adds a Windows-only 15 ms retry window for missing or invalid JSON bytes, without retrying schema mismatches or expanding the existing sharing-violation policy. Verification is pending.
- Inherited [48453410651](https://github.com/bogusyogi/rustright/actions/runs/48453410651) reported four missed mutations. The queue transition witness now supplies a valid descriptor and asserts it was persisted before checking that a failed running-state write preserves the queue. The two native-token and setup-copy mutation witnesses still need review. These observations do not qualify the candidate.

### Scheduler descriptor and mutation follow-up

- All six jobs passed [48456234434](https://github.com/bogusyogi/rustright/actions/runs/48456234434) on `f89bc12c`, including Windows native. The inherited run remained in progress when checked.
- The prior inherited run [48454729989](https://github.com/bogusyogi/rustright/actions/runs/48454729989) reproduced missing terminal results because scheduler root-slot reservation reread the raw descriptor and rejected a missing derived repository key. The scheduler now uses the normalized descriptor reader, as queue selection and dispatch already did. Native acceptance verification is pending.
- The product-digest mutation now retains read-failure handling and disregards only the digest value, avoiding an unused Go variable. The Class A setup witness now observes that no second setup command runs after an edit to tracked inputs; the mutation targets the immediate post-setup copy verification. Native-token mutation witnesses are still outstanding.

### Native-tool accounting mutation witness

- All six jobs passed in [48457601034](https://github.com/bogusyogi/rustright/actions/runs/48457601034) on `81b93746`; the inherited suite was in progress when checked.
- Added a one-slot acceptance fixture with two parallel native roots in the same step and one nested compiler. The roots must serialize, the child must run within its parent's interval, and all tools must finish. The existing independent two-job overlap assertion remains. The no-count and double-count mutations now target the one-slot fixture, where skipping all grants and requiring a second grant for a nested tool have distinct observable failures. Python syntax passed; native and mutation execution remain pending.

### Native mutation and fixture results

- [48458840506](https://github.com/bogusyogi/rustright/actions/runs/48458840506) passed all six laboratory jobs on `1acd453`. In [48458840293](https://github.com/bogusyogi/rustright/actions/runs/48458840293) the Linux native job and all three sample jobs passed. The Linux acceptance log explicitly passed the parallel native roots, queued revisions, and cache-hit retention cases. The mutation job caught both native token mutations and passed. Windows and macOS native acceptance remained in progress at readback.
- Linux differential timings on this commit, gate/native in seconds: cold 1.553/0.724, identical warm 0.159/0.102, warm after trim 0.156/0.104, leaf 1.246/0.490, declared environment 1.264/0.377, replacement 0.159/0.102. Class A rejection took 0.332 seconds with no compiler invocation. This is a single two-crate fixture run. Application measurements and statistical distributions are still needed.
- Remaining qualification includes real app differential runs in an approved private environment with owner step lists, full historical replay and resource fault coverage, and the frozen ten-run requirement. The heartbeat remains enabled.

### Scheduler retry and acceptance follow-up

- macOS native acceptance subsequently passed in [48458840293](https://github.com/bogusyogi/rustright/actions/runs/48458840293) on `1acd453`; Windows native acceptance was still running at readback.
- A dispatch that cannot persist or claim its descriptor now reports no progress, so the resident broker takes its ordinary retry delay instead of immediately trying the same work again. The existing descriptor fault witness now asserts the no-progress result. When another job in the same reservation batch does launch, the scheduler still reports progress. Unreadable active lanes also defer admission before scanning queued descriptors. Native verification is pending; preserving the oldest valid descriptor still means it can wait for storage recovery.

### Linux resource witness

- The inherited suite finished green on [1acd453](https://github.com/bogusyogi/rustright/actions/runs/48458840293). Both workflows also passed on documentation checkpoint `933c519`. The scheduler retry commit `f3efcfb` passed the laboratory; its inherited run was still in progress at readback. These are separate SHAs and do not count as ten runs on a frozen candidate.
- The Linux differential now records GNU time user and system CPU, its reported maximum RSS, page faults and filesystem I/O events per native and gated invocation alongside compiler and process observations. The numbers cover the traced command including observation overhead. Maximum RSS from GNU time is not a simultaneous process-tree memory total. Native CI execution of the new measurement is pending.

### Declared output publication integrity

- At `3b6ebe41` on [48462669848](https://github.com/bogusyogi/rustright/actions/runs/48462669848), Linux native and all three sample jobs passed. Windows and macOS native and mutation were still running at readback.
- A declared output storage failure previously removed prior verified outputs before copying replacements. This change stages and validates the complete replacement first, backs up a prior set during publication, and restores it if the new set or digest record cannot be committed. The new test fails a replacement with a missing second output and requires the previous bytes and digest record to remain valid. Native validation is pending. This does not change the policy for undeclared top-level Cargo copies.

### Publication rollback verification

- [48462669848](https://github.com/bogusyogi/rustright/actions/runs/48462669848) finished green on all seven inherited jobs at `3b6ebe41`. The artifact-staging change `5867af03` passed [all six laboratory jobs](https://github.com/bogusyogi/rustright/actions/runs/48464016438) and the mutation, Linux native, macOS native and all sample jobs in [48464016431](https://github.com/bogusyogi/rustright/actions/runs/48464016431). Windows native remained in progress at readback.
- A second publication fault fixture blocks the digest pathname after creating a valid old output set, lets the replacement reach the publication path, and verifies that its failure restores the previous bytes. After clearing the injected obstruction, the original digest must validate the restored set. Verification is pending.

### Generated target input witness

- The digest-write rollback change `58b03f4b` passed [all six laboratory jobs](https://github.com/bogusyogi/rustright/actions/runs/48466070533). Its inherited suite was still running. The previous artifact-staging commit `5867af03` finished [all seven inherited jobs](https://github.com/bogusyogi/rustright/actions/runs/48464016431) successfully.
- Added a real offline Cargo fixture whose command writes a target-local input from a declared tracked seed before Cargo runs. It requires the changed seed to build successfully on the first attempt, checks executable output, and requires identical warm reuse. The fixture does not edit tracked files at runtime. Python syntax passed; the behavior remains to be verified by native CI.

### Compiler unit identity

- The generated target-input test passed Linux native acceptance in [48466518214](https://github.com/bogusyogi/rustright/actions/runs/48466518214) at `576cfbd1`. The fixture compiled the changed input successfully on its first attempt and executed the expected product. Other native and mutation jobs remained in progress at readback; no audit-rule change is justified from this passing case.
- Differential comparisons now require equal compiler unit identities as well as recording crate counts. The comparison binds crate type, edition, target, cfg/features, emit mode and named code-generation options while preserving complete raw argv for review. Local controls verified flag spelling and output-directory normalization, target and codegen sensitivity, and multiplicity. Native CI remains pending.

### Cargo feature transition

- The compiler-identity comparison passed all six jobs in [48467821728](https://github.com/bogusyogi/rustright/actions/runs/48467821728) on `aac5e369`. Full inherited acceptance remained in progress at readback.
- Added a feature-only manifest change to the native and gated fixture. It requires a compiler event with the expected feature, matching normalized compiler-unit identity across both executions, and a different executable output. The next identical feature-enabled request must compile nothing. Both generated manifests parsed with the intended feature sets. Native CI verification is pending.

### Shared dependency baseline

- The Cargo feature transition passed [all six laboratory jobs](https://github.com/bogusyogi/rustright/actions/runs/48469049627) at `ca0676d6`. The inherited suite was still running at readback.
- Added a Linux baseline with two independent Cargo workspaces, separate lockfiles and targets, and one shared path dependency. The test independently records compiler argv and shared-crate invocations across first and warm requests, verifies both executables, and requires zero warm invocations. It measures the existing behavior without making shared compiler-cache policy changes. Python syntax passed; live CI and actual application data remain pending.

### Shared dependency baseline readback

- [48470320059](https://github.com/bogusyogi/rustright/actions/runs/48470320059) passed on `e07c665e`. Both isolated targets produced the correct executable. The first requests each ran four compiler invocations, two for the shared crate, with different rustc metadata identifiers for the two workspaces. Both warm requests compiled zero units. Observed Gate times were 1.240/0.135 s first/warm for alpha and 1.124/0.130 s for beta. This is a two-workspace fixture with path dependencies.
- Added an independently traced native Cargo reference using a separate target per workload. It compares actual output and normalized compiler units, and records raw shared-crate args for both sides. This isolates whether duplicate work also occurs in native Cargo with separate targets. Python syntax passed; live CI is pending. Do not infer that the targets can safely be merged or that a shared compiler cache will hit merely from a crate name.

### Native Cargo target comparison

- [48471669771](https://github.com/bogusyogi/rustright/actions/runs/48471669771) passed on `da435ae9`. With separate targets, both Gate and native Cargo compiled the shared crate twice per first workspace request and zero times warm. Native Cargo's shared crate had the same metadata identifiers across workspaces because it used one canonical dependency source, while Gate's separate source copies produced different identifiers. This distinction rules out counting the crate name alone as a reusable compiler unit.
- Added a separate native Cargo shared-target control with alpha, beta, then alpha again. It verifies both executable outputs and records whether the shared dependency is recompiled across workspaces. Gate continues using separate targets; native CI verification of this additional control is pending.

### Compatible and incompatible shared compiler units

- [48472768722](https://github.com/bogusyogi/rustright/actions/runs/48472768722) passed on `42fa42ab`. The native shared target compiled its dependency twice for alpha's first check/build, zero times for beta, and zero times when returning to alpha. Both products ran correctly. This demonstrates compatible Cargo reuse in the fixture with one canonical dependency source.
- Extended the native control with beta enabling a feature on the shared dependency. It must compile the feature-bearing unit, produce a different result, and leave alpha's original variant warm and correct. Gate targets remain isolated. Python syntax passed; native CI is pending.

### Idle token pool identity

- The shared-target incompatible-feature control passed [48474151398](https://github.com/bogusyogi/rustright/actions/runs/48474151398) on `323bbfbe`. The prior inherited run [48472768725](https://github.com/bogusyogi/rustright/actions/runs/48472768725) failed the Windows common-pool assertion with two pool identifiers and separately missed the test-compile mutation. The latter remains under investigation.
- The scheduler previously recreated the semaphore or FIFO whenever the compiling lanes became briefly idle, even with all tokens accounted for. It now retains the pool if it can reserve and return the entire allowance while idle, and still recreates a depleted or unavailable pool. A new platform-neutral test checks that full and depleted probes return every token examined. Native validation is pending.

### Go language compatibility and test-lane evidence

- The idle-pool change failed to compile everywhere on `e254e71b`: the module uses Go language version 1.21, and the new loop ranged over an integer. Replaced it with a Go 1.21-compatible indexed loop. The pool behavior has yet to be verified.
- The existing forbidden test-lane Cargo build still must produce a refusal and no executable. The test now first observes that the actual test step runs with no compile lease in its environment. This makes the inherited mutation that retains the lease observable even when redundant checks would still refuse the later compiler invocation.
- An earlier Windows native job in [48474151262](https://github.com/bogusyogi/rustright/actions/runs/48474151262) failed because trim left an aged job directory. That intermittent failure is still open; no trim behavior was changed here.

### Trim retries on Windows

- [48476616014](https://github.com/bogusyogi/rustright/actions/runs/48476616014) passed all six laboratory jobs on `39122d38`. Inherited acceptance was pending at readback.
- Trim previously attempted each aged removal once and returned success even if an open file prevented deletion. It now uses the existing bounded filesystem retry and reports nonzero when a removal still fails. A Windows fault test holds a no-sharing handle to an aged job's result, releases it after 150 ms, and requires trim to remove the job. This tests one concrete cause of missed deletion; the original intermittent CI failure did not log its underlying filesystem error. Native CI verification is pending.

### Frozen-run verification tooling

- `39122d38` completed both [laboratory](https://github.com/bogusyogi/rustright/actions/runs/48476616014) and [inherited qualification](https://github.com/bogusyogi/rustright/actions/runs/48476616051) successfully. The Windows open-handle trim regression passed the [laboratory](https://github.com/bogusyogi/rustright/actions/runs/48477930679) on `5a551ee1`; its inherited workflow was still running at readback.
- Added `gate-lab/verify_frozen_runs.py` to audit saved GitHub workflow and job evidence for a single frozen SHA. It checks branch, full job inventory, first-attempt success, and streak resets, and rejects incomplete API evidence. Local positive, missing-job, cancellation and rerun controls passed. This is verification tooling only; no candidate has been declared frozen or counted as qualified.

### Testing-lane marker integrity

- The frozen-run checker commit `dc124a29` passed [all six laboratory jobs](https://github.com/bogusyogi/rustright/actions/runs/48479153915). Current inherited results included Linux native acceptance, mutation and all sample jobs passing; Windows and macOS native acceptance were in progress.
- A testing marker now occupies an unresolved lane when its embedded job ID disagrees with its filename or it lacks a repository/workspace identity. The broker preserves the marker instead of attributing its terminal state to an unverified job. A new test covers both malformed cases and requires independent work to resume after the marker becomes readable and correctly identified. CI verification is pending.

### Lane directory errors and test fixture correction

- [48480491042](https://github.com/bogusyogi/rustright/actions/runs/48480491042) failed seeded queue selection on all three platforms because its synthetic testing marker omitted its ID. Added the expected ID to that fixture without weakening the new validation or the scheduler model assertions.
- Running and testing lane enumeration now distinguishes an unreadable directory from a successful empty listing. When the lane cannot be read, the broker preserves the unresolved occupancy and defers dispatch. A new fault test replaces each lane directory with a regular file and requires dispatch to stop until the directory is restored. Native verification is pending. The previous checkpoint `dc124a29` passed both workflows.

### Windows lane directory classification

- [48481769048](https://github.com/bogusyogi/rustright/actions/runs/48481769048) reproduced incorrect admission on Windows when either lane pathname was a regular file. Windows reported a missing-directory-style error for that existing path. Before treating a missing lane as empty, the broker now checks whether the pathname itself is absent.
- Trim also checks the testing lane's enumeration result and refuses cleanup when either active lane cannot be read. The fault fixture now asserts that trim refuses independently of queued jobs. The inherited trim mutation was repointed to the same active-lane count check. Native verification is pending.

- At `11e1dc0fcff703358c3d359c3cda8cb1a34df5a1`, all six [laboratory jobs](https://github.com/bogusyogi/rustright/actions/runs/48482960105) and all seven [inherited qualification jobs](https://github.com/bogusyogi/rustright/actions/runs/48482960050) passed, including both Windows jobs that cover native unit tests and inherited acceptance respectively. This verifies the lane-directory regression and inherited trim mutation on the corrected code. The candidate remains unfrozen. Continue historical regression replay and resource fault coverage while private application qualification awaits an approved isolated execution environment and owner step lists.

### Queue directory faults during trim

- Trim now refuses cleanup when queue enumeration fails instead of treating an unreadable queue as empty. The regression at `84525e7d62042179baf44144c2ea6f9c9e396691` checks refusal with a regular file in place of the queue directory, then verifies cleanup succeeds after restoring an empty directory.
- All six [laboratory jobs](https://github.com/bogusyogi/rustright/actions/runs/48495084842) passed. The [inherited suite](https://github.com/bogusyogi/rustright/actions/runs/48495084876) passed six jobs including the mutation check, with the Windows native job still pending at evidence capture.

### Unix jobserver adoption

- The inherited Windows job for the queue trim regression finished successfully, bringing that run to seven green jobs.
- Unix jobserver adoption now validates the opened inode before accepting the pool. At `02dae31cef928a0c69977c5578c5b94951dc059f`, the regression covers regular-file refusal and successful adoption of a live FIFO. All six [laboratory jobs](https://github.com/bogusyogi/rustright/actions/runs/48498092292) passed. The [inherited suite](https://github.com/bogusyogi/rustright/actions/runs/48498092342) was still running when this evidence was captured.
- Continue resource fault coverage with native token-loss and recovery tests during and after active work. Full historical replay, private application qualification and the frozen run streak remain open.

### One-door contract checkpoint
See ONE_DOOR_CONTINUATION.md for the source-audited delta and ordered work. This documentation-only checkpoint deliberately starts no CI and is not a new qualified code SHA. The older acceptance target is superseded where the amended owner contract applies; no implementation or rollout claimed here.

### Token allowance recovery at idle

- The [inherited run for FIFO adoption](https://github.com/bogusyogi/rustright/actions/runs/48498092342) finished with all seven jobs green.
- At `21d8027f29cea02fe195dc3a1063762249ff7395`, the scheduler regression holds a real FIFO reservation, observes the same depleted inode while a job is marked active, and requires a fresh inode and the full allowance after the scheduler becomes idle. All six [laboratory jobs](https://github.com/bogusyogi/rustright/actions/runs/48501050060) passed. The [inherited workflow](https://github.com/bogusyogi/rustright/actions/runs/48501050076) was still running at evidence capture.
- The next resource fault witness must cover actual native child termination and verify the same behavior with live process ownership. Neither this result nor the preceding adoption result counts toward the frozen streak. This evidence-only update starts no CI.

### Unix token loss after child termination

- The [inherited run for the earlier reservation fixture](https://github.com/bogusyogi/rustright/actions/runs/48501050076) completed with seven passing jobs.
- At `8644d8b8dcc10b629208f28fc160a23a1388775e`, a real child takes a FIFO token and is killed. The test observes that the token remains missing and that the scheduler restores the full allowance once idle. All six [independent laboratory jobs](https://github.com/bogusyogi/rustright/actions/runs/48504122673) passed, including Linux and macOS native unit tests. The [inherited workflow](https://github.com/bogusyogi/rustright/actions/runs/48504122801) had five green jobs and two pending native jobs at evidence capture.
- The test uses a synthetic active-job marker. End-to-end runner or broker death with Cargo descendants, historical replay, private application qualification and the frozen streak remain open. This documentation update starts no CI.

### Dead-runner cleanup audit

- The [inherited run for native FIFO token loss](https://github.com/bogusyogi/rustright/actions/runs/48504122801) finished with all seven jobs passing on `8644d8b8dcc10b629208f28fc160a23a1388775e`.
- Source review identified an open timing question in Unix runner recovery. `settle` sends SIGKILL to the recorded process group and can publish interruption and remove the running marker in the same pass. Signal delivery alone does not establish that every process has exited. Add a native process-lifetime witness for this transition before changing reclamation, including a control for exited but unreaped processes so a liveness wait cannot permanently block the lane. This audit establishes the ordering in source. It does not establish a reproduced over-allocation.

- Linux control in an isolated shell: start a disposable child in a new session, send SIGKILL, then confirm signal exit with `waitid(P_PID, pid, WEXITED | WNOWAIT)`. The subsequent `killpg(pid, 0)` still reported the group present. After reaping the child, the same probe returned ESRCH. This reproduces the false-liveness case for a wait based solely on the existing group probe. It does not reproduce premature compiler overlap. The next broker witness must observe executable descendants separately from unreaped process records and cover both outcomes before a cross-platform reclamation change.

- A second isolated Linux control started a session leader that spawned a disposable child and exited. After reaping the leader, its PID was absent from procfs, but the child's process-group field still matched the original group and the child was neither dead nor a zombie. The harness terminated only that isolated group. Together the controls rule out both a leader-PID-only check and treating raw group existence as executable work. A broker-specific test still needs to connect process exit observation to lane and token release. No candidate code or CI configuration changed.

- At `87afceebece5f796703432795cbf6bcd5be15bf4`, the broker-level fixture starts a disposable native step in a separate process group, writes a dead-runner marker, and invokes settlement. It requires termination by SIGKILL, an interrupted result, and removal of the lane marker. All six [laboratory jobs](https://github.com/bogusyogi/rustright/actions/runs/48512170692) passed, including Linux and macOS native unit coverage. The [inherited run](https://github.com/bogusyogi/rustright/actions/runs/48512170580) remained pending. This verifies eventual termination; release ordering still needs a deterministic control that keeps the step observable after a kill request.

- At `67e860a33fe33199dc76fc32abf2f7c785291a36`, the same fixture first holds the runner lock while the native step is alive, then requires settlement to preserve the lane and omit a result until the lock is released. Linux and macOS cheap-native jobs passed in the [laboratory](https://github.com/bogusyogi/rustright/actions/runs/48515553032). The macOS differential and three [inherited jobs](https://github.com/bogusyogi/rustright/actions/runs/48515552973) remained pending. The assertion covers ownership before cleanup, not process-exit ordering after the kill request. No CI was started for this report-only commit.

- The runner-lock [laboratory](https://github.com/bogusyogi/rustright/actions/runs/48515553032) completed with all six jobs green. The [inherited run](https://github.com/bogusyogi/rustright/actions/runs/48515552973) had five passes and two pending native jobs at readback.
- Isolated Linux timing probe: immediately after successful group SIGKILL, nonblocking `waitid(WEXITED | WNOHANG | WNOWAIT)` returned no exit event for 64 of 64 fresh child sessions. All children were subsequently reaped and confirmed SIGKILL exits. This independently verifies the signal-to-exit window. It does not show actual compiler overlap. The broker still needs to keep the reservation through confirmed executable-process exit while allowing recovery from zombie-only groups.

### One-shot queue readiness

- Primary checkout reconciled the One-door checkpoint `4067e310` with remote `qualification/gpt` at `303fb2dd0c2d61dada8a688b59c649ba368276d4`. A branch-only Git clone was verified. The approved revision 3 source and board work order were unavailable at readback.
- One-shot CI now refuses an unreadable queue both before stale-entry cancellation and before admitting work. The regular-file fault test requires the infrastructure status and verifies the compiler guard was never installed. Against the baseline CLI, the same test reached request processing and failed with exit 2 instead of exit 3. The corrected test and Linux Go unit suite passed using Go 1.24.11.
- This is a local source checkpoint. Revised admission, managed-signing removal, CI dispatch, native qualification, historical replay and private-app execution remain open. No hosted workflow was triggered for this checkpoint.

### Reservation recovery with an unreadable running lane

- The scheduler now preserves all reservations when the running-lane scan reports unknown occupancy. A fixture with an unreadable-lane sentinel and an absent per-job path failed before the fix because reclamation returned the token. It passed after the fix and verified exactly one return when the lane recovered. The related lane-directory dispatch test also passed locally on Linux.
- This is a local source checkpoint. No hosted workflow was triggered. Native process-exit ordering and revision 3 qualification remain open.

- Full Linux Go tests (34.068 seconds), Go vet, diff whitespace checks, and Windows amd64 test-binary cross-compilation passed locally at `120f4c607c2a90a78342ec2aeff37268f84860e2`. The Windows binary was built only. Both hosted workflows for the older runner-lock checkpoint `67e860a3` finished green. This does not qualify either unpushed fix on a native Windows host.

- Linux race preflight passed five repetitions of the lane-directory, unknown reservation, FIFO token-loss, and dead-runner settlement tests using Go 1.24.11. Hosted qualification was not started.

### Retain occupancy when dead-runner requeue fails

- A Linux regression replaced the queue directory with a regular file while an unstarted job had a running marker. Before the fix, settlement returned an empty running lane despite the failed durable requeue. Settlement now retains occupancy until both the queue write and running-marker removal succeed. After restoring the directory, the fixture verifies the job is requeued with the retry flag and the old lane marker is removed.
- The new regression and the reservation-recovery test passed five repetitions locally. The preceding checkpoint `99830fa` also cross-compiled a macOS arm64 test binary. No hosted workflow was started.

- Full Linux Go tests (35.674 seconds), Go vet, and Windows amd64 test-binary cross-compilation passed on `e06b20bff7a899ef48d0d1f9da87cf9835d55e5c`. The Windows binary was not executed. Remote `303fb2dd` is a noncompute report commit. Next recovery audit: verify that a delayed runner cannot start after settlement requeues its claim. This checkpoint starts no hosted CI.

### Delayed runner after requeue

- The delayed-runner fixture reproduced a runner recreating a removed claim and processing a job whose queue entry was already restored. Runner startup now requires a matching unstarted claim and no queue entry, and refuses to execute if recording runner ownership fails. The fixture passed five repetitions on Linux. The inherited result-write failure fixture now supplies the claim the broker normally creates and still requires the failed result to leave the running marker intact.
- This guard covers the interval while a job is queued. A delayed launch racing a later claim for the same job ID still needs attempt binding. No hosted workflow started.

### Bind runner launch to its claim

- Dispatch records a fresh attempt identifier in each running claim and passes it to the runner. Startup compares it while holding the runner lock, so a delayed launch cannot claim a newly dispatched retry with the same job ID. This is a retry identity, not an admission credential.
- The stale-attempt test failed with the comparison removed and passed with it present. Both delayed-runner tests passed five local Linux repetitions and Go vet passed. Scope is limited to launch identity. Atomic settlement versus a concurrent runner start and native qualification remain open.

- Settlement now acquires the runner lock and rereads the durable claim under that lock before requeue or interruption. This closes the gap between probing lock ownership and mutating the claim. Delayed-runner, failed-requeue and native dead-runner tests passed five Linux repetitions with Go vet. A synchronized interleaving test and native process-exit ordering remain open.

### Settlement preflight and readiness inventory

- At `ec7aaa5`, the full Linux Go suite passed in 34.447 seconds and the targeted runner and recovery race tests passed five repetitions. The local checkout has Go 1.24.11, GitHub CLI, Python, Node and strace available. Cargo, rustc and shellcheck were not on PATH. Availability here does not establish approved host, proxy actor or hook readiness.
- The branch-scoped 100-run sample included 50 inherited qualification runs (24 successful, 26 failed) and 50 independent laboratory runs (37 successful, 13 failed). This is a bounded inventory, not a root-cause audit or a frozen streak. Continue by classifying failed steps and checking the newest candidate against unresolved causes. No hosted compute was started.

- Read-only triage of the 12 most recent failed runs on `qualification/gpt` found one macOS sample cancellation, six runs failing native Go/build checks (including the known Go 1.21 and lane-marker regressions), five runs with mutation failures (three also failed native build or acceptance), and one further Windows-only Cargo acceptance failure. Counts are by run and overlap where a run had multiple failure types. The latest mutation failure is run 48492282302; GitHub returned the failed step but no log text for its job, so its exact mutation remains unclassified. Later runner-lock checkpoint 67e860a3 passed both workflows. Local changes remain unqualified on native hosts. No reruns were dispatched.

### Recovery mutation coverage

- Applying each of the 142 inherited sed expressions changed its intended source file on the local candidate. This was an anchor check, not execution of the inherited acceptance suite.
- Added two unit-backed mutations to the inherited script. Both mutant binaries built and their tests caught premature reservation release and stale runner takeover respectively. Ran only these two cases locally using the existing harness and Go 1.24.11. Full native mutation replay remains pending under the revised execution policy.

- At `81313e0`, Windows amd64 and macOS arm64 Go test binaries cross-compiled. Neither binary was executed. Six Linux inherited process-lifecycle acceptance tests passed in 26.247 seconds: `AStateFileThatCouldNotBeRemoved`, `AfterAKilledRun`, and `OverWhenTheRunnerHasLetGo`. These fixtures exercise the actual Go binary and spawned runners without Cargo. Native Cargo, process-group exit ordering, and the full revised execution gate remain open.

- The mutation harness now requires a failure of the named Go unit test for unit-backed mutations. The two recovery mutants still built and were caught. A control that returned an infrastructure error from the test invocation without a named failure was rejected for both cases. Shell syntax and diff checks passed. Full mutation replay is still pending.

- All 46 unit-backed mutation cases passed the stricter named-failure check on local Linux at `0dd0388`. The remaining integration and Cargo mutation cases were outside this subset. No hosted CI was started.

### Local cache and source integrity replay

- Seven inherited Linux cases passed using the real gate and isolated fixtures. They cover tampered stored output, source edits and HEAD movement by a build step, deleted target and output, same-size target replacement, and product replacement preserving size, time and mode. The native executable restoration test was skipped because Cargo was unavailable.
- Closed file handles in the integrity fixtures without changing their assertions. That three-test class passed again with Python ResourceWarning enabled as an error. No hosted CI was started.

### Confirm process exit before dead-runner release

- On Unix, compilation-lane settlement now keeps the marker and lease after sending group SIGKILL while the process observer still sees a live group member. Zombie-only groups can settle. The observer uses a bounded system ps call and retains occupancy on observation errors.
- The native cleanup fixture now permits an intermediate occupied state and requires interruption and marker removal after exit. A separate test verified that the observer detects a running step and stops counting it after exit even before reap. Both tests passed five Linux race-detector repetitions; Go vet and Windows amd64/macOS arm64 test cross-compilation passed. Native macOS observer behavior and actual Cargo descendant coverage still require approved native execution. The inherited cleanup mutation remains anchored. No hosted CI started.

- At `0103487`, the full Linux Go tests passed in 35.070 seconds. The inherited killed-runner test and both killed one-shot restart tests passed with the real gate. Added a live process-group witness that reaps its leader before checking the surviving member. Both observer tests passed five Linux race-detector repetitions. No hosted CI was started.

- Extended the process-exit check to test-lane cleanup. The broker retains that workspace's busy marker if its killed test group still has live members, while other workspaces remain eligible. The inherited killed-test-runner acceptance case passed on Linux. Observer and scheduler unit tests passed five repetitions, and Go vet passed. Native macOS, Cargo descendants, and revised qualification remain pending.

- At `01e4bb1`, all three `TestsOutsideTheBroker` acceptance cases passed on Linux. The inherited `tests-hold-the-broker`, `tests-may-compile`, and `runner-leftovers-not-ended` mutations also built and were caught by the existing harness. The current report still needs actual Cargo cases and native macOS/Windows replay. No hosted compute started.

- Test-lane settlement now uses the runner's test lock while reading and modifying an unowned marker. If the marker disappears between enumeration and read, it no longer blocks unrelated work. A marker still present but unreadable continues to defer admission. Five inherited lifecycle cases passed on Linux, and targeted race tests passed five repetitions with Go vet. No hosted compute started.

- Full Linux Go race tests passed in 35.754 seconds at `4ac45ec6102856fd26fa11835de7f57386163958`. Windows amd64 and macOS arm64 test binaries cross-compiled at that same checkpoint. These binaries were not run. No hosted CI was started.

### Local setup replay

- Three setup regressions passed on Linux at `575a10f`: a changed generated input invalidates its consumer, an omitted setup output refuses Class B, and a setup that edits committed files refuses Class B. The nested Cargo manifest/frontend reuse case was skipped because Cargo is unavailable. No hosted or cold-cache Cargo work ran.

### Branch-scoped 30-day CI inventory

- GitHub returned 163 runs created on or after 2026-11-10 for `qualification/gpt`: 86 successful and 77 failed. Failed runs were 46 inherited, 30 independent laboratory, and one integrity diagnostic. Job metadata was available for all 77.
- Failed step occurrences included 99 Go vet/test or toolchain/static steps, 12 candidate-build steps, 14 sample steps, 31 native acceptance steps, 34 mutation steps, five differential/product witness steps, and 12 evidence-retention steps. Another 20 jobs in failed runs were cancelled. Multiple steps and jobs can belong to one run. These categories are based on reported step names and do not by themselves identify root causes.

### Full local fixture acceptance

- At `f235b11ee20308335e339966917552e10a6a0bdf`, Linux acceptance discovery ran 159 cases in 209.926 seconds. 119 passed, 38 Cargo-dependent cases skipped, and two RightKit-dependent cases skipped because their external fixture prerequisites were unavailable. No failures or errors occurred. The subsequent branch-inventory commit changed the report only. Qualification of real Cargo workloads, RightKit integration and approved native platforms remains open.

### Historical witness cross-check

- The isolated historical triage contains 152 entries. Seventy-one have candidate test references and every referenced test name exists in the checkout. Fifty-two entries have at least one named pass in the local Python acceptance transcript, and 23 have at least one named skip. These groups overlap. A named pass is witness evidence only; applicability, full ruling coverage, and exact historical replay are still unverified. Eighty-one entries lack candidate test references. The private row-level cross-check stays in the isolated workspace.

### One-door implementation checkpoint
- Added a managed `run --to compile` outcome through the existing pipeline, with nonempty compile scope, durable request ID, explicit waiting/unverified/refused/fail/pass states and exact terminal job identity/lock checks. The existing build stage is reused; there is no new compiler or dispatch entry. A started managed request is not replayed after an interruption. Existing legacy commands retain their behavior. Tests cover a queued request progressing to terminal success and warm reuse, check-only scope refusal, missing/mismatched job results and active runner ownership. This is execution tracking only, not a protected admission boundary or a CI dispatch authorization. Cancellation by run ID, protected internal admission, signed-proof retirement and actual dispatch still need implementation. Code checkpoint is deliberately noncompute while the previous authorized inherited suite runs; full native verification has not yet occurred.

### Managed run recovery and cancellation
- Bind managed compile jobs/results to the originating run ID and tree; persist the complete run-to-job plan before publishing any queue entries. `gate status`, `wait` and `cancel` accept the same run ID. Cancellation is recorded before execution and observed by queued and active runners through the existing process cancellation path. Interrupted service publication is not replayed. Added exact identity and run cancellation regressions, including actual queued-run refusal. Managed mailbox records are retained pending coordinated 14-day trim integration, so an active cancellation is never lost to the old one-hour request pruning. This is still not protected admission or a CI dispatch credential. Tests added, not executed at this checkpoint; no compute started.

- Follow-up: a failed/interrupted managed publication remains waitable while admitted jobs drain; a result cannot be terminal while its queue marker still exists. Canonical run/job IDs are checked before managed path lookup. Added matching regressions. Local Git transport was probed and still fails DNS resolution for github.com; no complete Go build/test execution is claimed for these source checkpoints.

### Live gate admission, rather than imported pass authority
- The inherited forged-queue fixture explicitly expected execution after a stored Class A pass. That assertion conflicts with the revised one-door contract. It now copies an actual admitted descriptor and verdict to a new job ID, requires refusal and zero additional steps, then verifies a fresh gate request succeeds. Added a restart refusal witness and an admission-bypass mutation; retained the historic test name and all unrelated checks.
- The resident and isolated one-shot gate now publish an exact job identity into a process-local ledger only from enqueue after Class A. The existing gate serves a bounded loopback consume-only exchange; no registration RPC or new daemon/host. Runner checks still verify the existing immutable verdict and current configuration, then consume the exact live admission with the current attempt and runner lock before any workspace setup, lease or compile. Gate restart invalidates unused admission; a fresh request begins at Class A. Ordinary evidence digests are not signed credentials. Same-account/root manipulation of the endpoint/OS remains a residual limitation; this is not a privilege boundary against deliberate root bypass.
- The new admission source and its three tests passed five repetitions in an isolated extracted Linux Go harness (15 executions), then five more under the race detector. The harness used extracted filesystem/lock/ID helpers, not a full candidate checkout. Full integration, red-first actual gate witness, native platforms and B00 are not yet verified. Signing retirement and gate-internal CI dispatch remain open. No hosted compute started for this checkpoint.

### Unsigned managed compile and interrupted test identity
- Managed compile now refuses the obsolete signing nonce and no longer reads or requires the legacy build receipt key or emits signed provenance/publication. It records ordinary exact run, tree, policy, runtime and immutable Class A evidence. A successful job with missing or changed evidence cannot be reported as a pass. Trim preserves the immutable verdict named by retained unsigned managed records as well as historical signed records. The test-lane recovery marker retains the run identity and immutable verdict so interrupted test execution cannot lose its scope at handoff. Legacy signing commands remain transitional for the existing pinned RightKit consumer/fixtures; they are not approved managed admission and still require coordinated retirement before rollout. A real-gate acceptance witness covers a missing legacy key, nonce refusal, unsigned result, digest and trim; mutation anchor included. Restored the failed-queue unit test to start the real admission ledger before injecting its write fault. This checkpoint has not run the full candidate or new acceptance tests.

- Isolated Linux unit evidence: the three new admission tests and `TestManagedEvidenceBindsExactCommitPolicyAndVerdict` ran with the actual new functions, extracted filesystem/locking helpers and real Git commit/tree resolution. Five race-detector repetitions passed (20 test executions); `go vet` passed in this extracted witness. A mutant removing live registration failed the forged-descriptor assertion, and a mutant removing the failed-Class-A check failed the named evidence test. Restoring both implementations passed all 20 again. This is not a whole-candidate compilation, native qualification or proof of actual dispatch. Current unsigned path is tested in isolation, with end-to-end regression and mutation anchors added for the admitted native qualification environment.
