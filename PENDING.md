Last updated: 2026-10-12T09:35:17+05:30

**Summary:** Resumed 12 Oct 09:20 IST (Adrian exempted this chat from the pause). 78 items: 49 done or installed, 28 open, 1 deferred by Adrian. Mac and XPS both serve `rustright-e1de426` (read back 2 Nov 2026; see STATUS.md). Open issues are tracked on GitHub (Orthic-Labs/rustright); the 2 Nov triage is `docs/results/2026-11-02-open-issues-triage.md`. Open: A13, A14, A15, A18, A20, A21, A23, A24, A25, A26, A27, B3, C9, C10, D2, D3, D5, D7, E1, E5, E7, E8, E9, E14, F1, F2, F3, F4. Waiting on others: the survivor-kill decision (H3) and E1 (RightKit side).

# RustRight pending

Every open item between today and a finished broker. Items last edited 11 October 14:30 IST; the first line is re-stamped by `tools/status-refresh.py` when it checks the brokers. Current state is in [STATUS.md](STATUS.md). Every open item below has a GitHub issue in Orthic-Labs/rustright; its number is in the Status cell as (#NN). Items that need Adrian carry the label needs-adrian. Rows already marked installed or done have no issue.

Status words: **written, not compiled** (code done by an agent that may not build; the lead compiles), **written** (code done, not installed), **open** (not started), **deferred** (Adrian's decision).

## A. Audit findings (first reviewer; second reviewer running)

| # | Item | Status |
|---|---|---|
| A1 | A crash inside a job leaves it RUNNING forever; no terminal-state guard. Known crash on non-ASCII resident output. | written; tests pass in CI; **installed on both hosts (29e3499)** |
| A2 | One cache lock held across untimed cache calls; a stuck probe stalls preparing and finishing jobs. | written; tests pass in CI; **installed on both hosts (29e3499)** |
| A3 | Cache health timer never started. | written; tests pass in CI; **installed on both hosts (29e3499)** |
| A4 | Input hashing: serial, no git timeout, whole-tree walk without `.git`, not cancellable after the build. | written; tests pass in CI; **installed on both hosts (29e3499)** |
| A5 | Free space not implemented on Windows; keep-free floor never applies on the XPS. | written; tests pass in CI; **installed on both hosts (29e3499)** |
| A6 | Workspace lookup has no time limit, cache or concurrency limit. | written; tests pass in CI; **installed on both hosts (29e3499)** |
| A7 | Resource sampling every 250 ms per job on the async worker; no periodic RUNNING sample logged. | written; tests pass in CI; **installed on both hosts (29e3499)** |
| A8 | No queue-position heartbeat to the waiting client. | written; tests pass in CI; **installed on both hosts (29e3499)** |
| A9 | Output reader threads leak when a child process holds the pipes. | written; tests pass in CI; **installed on both hosts (29e3499)** |
| A10 | No cancel check immediately before spawn; native prepare and census not cancellable. | written; tests pass in CI; **installed on both hosts (29e3499)** |
| A11 | Root requests not validated against the managed environment; an ambient `RUSTFLAGS` is silently dropped. | written; tests pass in CI; **installed on both hosts (29e3499)** |
| A12 | Cache profile ignores `--profile X` and release-iterate. | written; tests pass in CI; **installed on both hosts (29e3499)** |
| A13 | Receipt lacks `cacheCohort`, `compilerIdentity`, `resources`. | open (#10) |
| A14 | Ownership scan awaited before the permit in report mode (Node ran it in the background). | open (#11) |
| A15 | Remote coordinator and worker not yet audited line by line. | removed: remote execution does not exist (BROKER-CONTRACT.md §3) |
| A16 | Second reviewer's findings (Codex Astra). | done: its findings are A17 to A28 below |

### Second reviewer (Codex Astra): added findings that can hang or lose work

It checked all 66 Node files and at least 93 equivalent call sites, and confirmed A1–A12. New:

| # | Item | Status |
|---|---|---|
| A17 | Cache admission is not released when a job errors or is cancelled; attribution stays contaminated and data-root restoration can stay blocked. | written in `c7ba543` (`release_job_resources` on every abnormal end, with leak tests that pass in CI); installed on both hosts |
| A18 | Request normalisation is not counted as admitting work, so an install drain can report idle and interrupt it. | open (#13) |
| A19 | With coalescing on, requests with different environments merge (environment not in the key). Coalescing is off by default. | written (environment added to the key; covered only by the existing identical-request test, no test of the differing case); green in CI; installed on both hosts in `32caa34` (#14) |
| A20 | Restart reaping on Unix lacks the saved user and session, so it returns "reap pending" at once. | open (#15) |
| A21 | Recovery safety pins are never released, so retired generations accumulate permanently. | open. Read 11 Oct: pins are created only by restart recovery and rechecked per workspace at the next restart; `release_verified_pins` has no production caller. Releasing them runs the process reaper, which can kill a process, so this needs a careful change, not a quick one. Effect today is small: 5 pinned generations on the Mac, skipped by eviction (#16) |
| A22 | A dry-run GC purges pending trash. Nothing was lost by the old build: that directory only ever holds generations already retired and renamed in for deletion, so a dry run finished deletions that were already decided; the fault was a dry run changing disk at all. | written with a test; passes in CI; installed on both hosts in `32caa34` |
| A23 | Windows start gate is a no-op: a failed ownership write can leave a running, unrecorded build. | open (#17) |
| A24 | Unbounded output and watcher channels: a slow client can exhaust broker memory. | open (#18) |
| A25 | The installer's self-test broker keeps an explicit temp root and can unlink the live cache socket. | open (#19) |
| A26 | Windows clients always treat an install fence as live; a crashed installer traps submissions. | open (#20) |
| A27 | Remote worker: a crash during lock recovery blocks the slot; a failed cancel blocks the deadline; queued-for-slot requests have no waiting deadline. | removed: remote execution does not exist (BROKER-CONTRACT.md §3) |
| A28 | Resource measurements are sampled four times a second and discarded; receipts hold no memory data (268 recent receipts, 0 with resources). | written; tests pass in CI; **installed on both hosts (29e3499)** |

About 45 further differences are P2 or P3 (bootstrap, migration, class-1, remote protocol details, diagnostics). They are listed in the audit report and will be added here as they are triaged.

## B. Unknown causes

| # | Item | Status |
|---|---|---|
| B1 | Job RUNNING with no process, ignores cancel. OBSERVED 11 Oct 14:55 on the Mac (scraperight 42d8df44): after the kill the broker was in the post-run input re-hash (A4), which ignores cancel; also explained by A1 (Mac, `rightkit-process` test). Supported causes: A1, A2, A4. Not proven. | installed on both hosts (fixes A1, A2, A4); no recurrence since 11 Oct 16:45; not proven (#22) |
| B2 | Job QUEUED/PREPARING for 40+ minutes (XPS). **Cause found live 11 Oct 16:32 on the Mac**: a cleanup pass ran synchronously on a scheduler thread; the "admit next" task it spawned was parked behind it, so no queued job was admitted until the pass ended (6m40s on the Mac, sampled in `ThinState::gc`). | fixed in `ff209cb` (pass runs on the blocking pool); **installed on both hosts 11 Oct** (Mac 16:45, XPS 16:50). After it: the Mac check job was admitted during startup recovery, the XPS one in 0 s (27 s on the build before) |

| B3 | sccache "Failed to list rustc sysroot" failed a ViewRight build after 45 minutes (Mac, 14:41). The directory is readable and the gateway alive. Lead: 327 "Failed to bind socket: frame size too big" lines in the sccache log, three just before the failure; swap at 11.6 of 13.3 GB. Cause not found. ViewRight's retry (451bd0ea, 14:42–15:13) passed with no sccache error, so the failure is intermittent. Checked again 11 Oct 21:10 under the new broker: the log has 371 such lines (44 added since the afternoon), still arriving in bursts while e2e test runs are active; no new sysroot failure. The broker's own gateway probe only connects and closes and sends no bytes, so the lines come from some client sending a first frame that is not a valid sccache request or is over the size limit. Which client is not identified. Correlated 12 Oct against the broker's event log (177 errors since 11 Oct 09:00Z, 501 in total): a Tauri app checkout (`src-tauri`, mostly ViewRight's) was building in 106 of the 177 (60%) while such builds were 10% of all job time, and 7 errors came when a `src-tauri` build was the only job running; PostRight alone accounts for 3 more. So Tauri app builds are the main trigger, and the one failed build was ViewRight's. What in those builds sends the bad frame is still unknown. Next step: when a `src-tauri` build runs, measure the size of the arguments and environment of its compiler calls against sccache's frame limit. | open (narrowed to Tauri app builds; cause not found) (#23) |

## C. Broker behaviour

| # | Item | Status |
|---|---|---|
| C1 | `rustright list` and `status`: position, blocker, preparing step, broker phase with recovery progress. | written; tests pass in CI; **installed on both hosts (29e3499)** |
| C2 | Restart rereads about 4,300 workspace records before serving. | written; tests pass in CI; **installed on both hosts (29e3499)** |
| C3 | About 4,000 dead test-folder workspace records never collected. | installed on both hosts |
| C4 | Admission on measured peak memory per build, not a 1 GB-per-job estimate. Installed 11 Oct; first real load on the Mac: measured peaks are 0.1 to 2 GiB against the old 6 GiB guess, three test runs in parallel. Gap found in that data: admission used the weighted average, which sat well under the worst case (0.5 against 1.65 GiB); now it uses the highest peak seen. | installed (weighted); highest-peak change installed on both hosts in `32caa34` (11 Oct) |
| C5 | Eviction to the cap. | live on both hosts; Mac first pass 11 Oct: 280 → 127 GB (cap 150), 45 generations evicted |
| C6 | Build temp on the data drive and temp sweep. | written; live on the XPS, not on the Mac |
| C7 | Broker raises its own open-file limit. | installed on both hosts (10,240 to 65,536 on the Mac at each start) |
| C8 | Broker finds its version file from inside the app bundle. | installed on both hosts (every bundled install since `29e3499` starts from the bundle) |
| C11 | Starvation under the memory guard: a 6-unit root waited 62 minutes while 3–4 unit roots were admitted past it (reservation holds budget, not memory). | written; tests pass in CI; **installed on both hosts (29e3499)** |
| C12 | Startup cleanup pass skipped: since lazy recovery it fires while restart recovery is running, is answered BUSY and never retried, so eviction waits for the next finished build. Found by CI on macOS. | written (startup pass now waits for recovery); tests pass in CI; not installed |
| C9 | Environment forwarding for test libraries (`RIGHTKIT_ORT_TEST_DYLIB`, `RIGHTKIT_ORT_TEST_DLL_DIR`). | open (#24) |
| C10 | LNK4099 warning from the prebuilt OpenSSL (missing PDB). | open (#25) |

## H. Memory incident of 11 October (two heavy-model runs overlapped on the Mac)

Two jobs each started a 10 GB model server; the Mac swapped to 22 GB. Facts read from the code and live state; nothing built yet, awaiting the RightKit lead's choice.

| # | Item | Status |
|---|---|---|
| H1 | No exclusive job class exists. Lanes, one writer per checkout, toolchain-exclusive, the compile budget and an admission-time memory guard are all there is. Proposal: `RIGHTKIT_EXCLUSIVE=<name>` on submit; a second job naming the same class queues with blocker `exclusive:<name>` and the holder's id, visible in `status` and `list`. Order of work set by the RightKit lead: H1, H2, H3 (report-only first), H4, H5. | green in CI; in build `1f16bee`: **live on both hosts (Mac 12 Oct 00:51, XPS 01:10 IST)** |
| H2 | The memory guard never learned these runs are heavy: highest measured peak is 1.65 GiB for GenRight tests and 1.35 GiB for PostRight tests. Peaks are stored only for jobs that succeed, and a child outside the job's process group is not sampled. Proposal: store the peak of failed and cancelled jobs too. | green in CI; in build `1f16bee`: **live on both hosts (Mac 12 Oct 00:51, XPS 01:10 IST)** |
| H3 | Mac: the broker TERMs then KILLs every member of the job's process group on cancel, on timeout and after a normal exit, and verifies none is left. A descendant that leaves the group (setsid, own process group, double fork) is neither killed nor measured. Proposal: stamp each job with `RIGHTKIT_JOB_ID` and sweep survivors carrying it at job end; cheaper partial step, kill by session as well as group. | green in CI; in build `1f16bee`: **live on both hosts (Mac 12 Oct 00:51, XPS 01:10 IST)**. Report-only for processes that left the session; a child that only changed process group now dies with the job on the Mac (#42) |
| H4 | XPS: jobs run in a Job Object terminated at job end. Verified in the `rightkit-process` source (0.3.4 checkout, three creation sites): limit flags are `KILL_ON_JOB_CLOSE` only (plus an optional active-process cap); `BREAKAWAY_OK` and `SILENT_BREAKAWAY_OK` have never appeared in the crate's history, so a descendant cannot leave the job and all die when the job handle closes. Caveat: the broker locks 0.3.1 from the registry; I read the current source and its history, not that tarball. | verified by reading; no change needed |
| H5 | A job outlives its submitting client by design (it detaches and can be re-joined or cancelled by id). Proposal: opt-in `RIGHTKIT_CANCEL_ON_DISCONNECT=1`. | green in CI with two tests; in build `1f16bee`: **live on both hosts (Mac 12 Oct 00:51, XPS 01:10 IST)** |

| H6 | Internal-disk floor (ordered by the RightKit lead 12 Oct): builds and workspace writes queue with blocker `host-internal-disk` while less than 10 GiB is physically free on the Mac's internal volume, and are admitted by themselves when space returns. Read at admission and every 5 s while held. Read-only requests are not held. | green on both runners in build `c0d47ce` (test covers both edges); **live on the Mac since 12 Oct 02:31 IST**; same build on the XPS since 02:32 IST 12 Oct (macOS-only feature; installed there for parity) |

| H7 | `RIGHTKIT_UNDER_TEST=1` in the environment of test roots only (`cargo test`, `nextest`, `bench`), so resolvers can refuse real per-user folders under test (asked by the RightKit lead 12 Oct; five apps had tests touching real user data). Composed in the broker's own job environment; no pinned file involved. | green on both runners in build `99fe6e7`; **live on the Mac since 12 Oct 03:11 IST**, verified with a real test and build (`tools/install/mac-verify-under-test.sh`: build saw it unset, test and a child of the test saw `1`); on the XPS since 04:40 IST |

## I. Attested runs for Legion (12 October, under Adrian's instruction to Legion of 12:11 UTC)

Contract: `docs/contracts/attested-runs.md`. Source written, UNCOMPILED and UNTESTED: builds, CI and pushes are paused, so it is committed locally only. Not installed.

| # | Item | Status |
|---|---|---|
| I1 | Generic test dispatch: broker-registered adapters (`adapters.<id>` in config), `rustright run <id> -- args`, digest-pinned launcher and script, argv and env checked against the entry, cleared environment. | CI green at `01d3cd5`; installed and natively qualified on Mac and Dell 12 Oct |
| I2 | Signed provenance: `requestedArgv`/`effectiveArgv`/`transformations` on every root receipt; attested receipts carry an ES256 envelope bound to nonce, job id and request digest; per-host key from `rustright-broker --generate-attestation-key`; shared offline verifier `rustright verify-receipt`, digest helper `rustright request-digest`. Attested requests never coalesce. | CI green at `01d3cd5`; installed and natively qualified on Mac and Dell 12 Oct |
| I3 | Copied-input boundary: whole-root walk before spawn (refuses a mismatch) and after confirmed reap; `inputBoundary` intact / violated / unverified, unobserved stated. | CI green at `01d3cd5`; installed and natively qualified on Mac and Dell 12 Oct |
| I4 | Lockfile: `p256` and `getrandom 0.2` edges added to Cargo.lock by hand (both packages already locked). CI's `--locked` will reject it if the hand edit is wrong. | done: CI `--locked` passed at `01d3cd5` |
| I5 | Oracle findings on `6ef9779`, fixed in `ffbde98`, `2aa1486` and `7e77a0c`: adapter timeout enforced, reserved env keys refused, a pinned script takes no prefix, honest `descendants`, workspace as submitted, only cargo and adapter attest, boundary root pinned, an incomplete survivor scan is never read as clean. | independent Oracle source recheck PASS at `7e77a0c` (12 Oct); source-only, unrun |
| I6 | Risk for first run: if macOS refuses `KERN_PROCARGS2` for some same-uid processes, every Mac scan is incomplete and attested receipts always say `unverified`. | did not occur: Mac scans complete (pass runs `tree-contained`); the one `unverified` cancel (15:57Z) fell inside the /Volumes/D stall, where a killed process cannot finish exiting; three attested cancels on 13 Oct: REAPED, `tree-contained`, `intact`, verified. No code change. |
| I7 | Windows key generation inherited the data drive's ACL (Users read, Authenticated Users modify). Dell key rotated and locked by hand; generation now restricts the ACL itself. | fixed in `736933b` + `eb767dd` (SID from `whoami /user`; `USERDOMAIN` reads WORKGROUP under sshd); CI green at `a29362f`; checked natively on the Dell with the CI binary (dir and file: adrds + SYSTEM only); installed with `bf6ea2b` on 14 Oct |
| I9 | Coalescing test `config_true_attaches_identical_queued_compile_request_to_one_execution` fails intermittently on the macOS runner even with a 10 s build (not timing). Diagnostics added: on failure it prints the first job's state. | open; green at `a29362f` (#44) |
| I10 | The npm adapter attests only the launcher (node + npm-cli.js). The package script's `node` resolves on the broker PATH and is not pinned (Dell: v26.8.1 from `C:\nvm4w\nodejs`). Stated in both enrollment exports. | open (design limit) (#45) |
| I8 | Rehearsal broker does not exit within 30 s of SIGTERM (live build `8ed9b8e` does the same). | open (#43) |

## D. Installer and rehearsal

| # | Item | Status |
|---|---|---|
| D1 | Rehearsal broker: candidate on a side endpoint and side data root, restarted against a copy of the real state, before any install. Script written (`tools/rehearse.py`); isolation re-read 11 Oct: socket, control root, state, fence, receipts, data and temp roots are all side paths. | **passed 11 Oct 16:19**: CI-signed `29e3499` (staged unselected as `runtime-298eca74`) on a copy of 4,293 workspace records: READY in 2.1 s, job exit 0, clean stop, no permission prompt |
| D2 | Hard rule: a failed candidate never touches or restarts the live broker. | open (#26) |
| D3 | Installer cannot proceed past a job that will not cancel. | open (#27) |
| D4 | Pre-check reports any slowness as "macOS permission required". Now reports a timeout naming both causes; default wait 120 s (was 20 s). | installed on both hosts; not exercised (no pre-check has timed out since) (#28) |
| D5 | Drain refuses work for minutes; hand queued work to the new broker instead. | open (#29) |
| D6 | `bootstrap` and `migrate` still write the bare (non-bundle) service path. | installed on both hosts; only first-time setup and migration use these paths |
| D7 | Recorded-load replay as the gate after the rehearsal broker. | open (#30) |
| D8 | Mac install of the current build (app bundle, eviction, temp move). | done (see D1 and the installs in STATUS.md) |

| D9 | Builds and tests in CI: right-git `ci` lane on macOS and Windows runners (`Orthic-Labs/rustright`, branch `main`). Actions enabled 11 Oct. | done: CI qualifies `main` (green at `99fe6e7`); builds are made by the local compile through the gate, and CI does not replace it (gate contract §1) |
| D10 | Install binaries from CI artifacts instead of local broker builds. right-git `devArtifact` added: `dev-windows-<sha>` (broker, client, installer) and `dev-mac-unsigned-<sha>` (broker bundle with client and installer inside). The Mac install needs the Developer ID-signed artifact, which needs the `release` environment and its signing secrets on this repository (asked of Right Mac). | written. Mac lane set to `sign`; the `release` environment exists (main only) but now holds the 3 certificate secrets (set by Right Mac on Adrian's instruction). Run 5 uploaded `dev-windows-6c110b2` and `dev-mac-unsigned-6c110b2`. | artifacts work (Windows and unsigned Mac uploaded twice). The signed Mac build needs a green macOS gate first: the b15cb2d run hung on a test race (cancelled after 30 min, cause found and fixed in the tests). | done: run 38132811576 green at `29e3499` with `dev-mac-29e3499` signed in CI (Developer ID, identifier `dev.rightkit.rustright-broker`, team 6KLGD3LLKF, `codesign --verify --deep --strict` clean) and `dev-windows-29e3499` |

## E. Clients and tooling

| # | Item | Status |
|---|---|---|
| E1 | `right-release dev` and `doctor` must wait through a runtime update. | open (RightKit side; coordinate) (#31) |
| E2 | Clients cannot tell queued, refused, restarting and lost apart. | covered by C1 |
| E11 | GenRight: uplifted debug binaries replaced by release-iterate copies (11 Oct 18:35). Broker ruled out by reading its job code and comparing the files; likely cause is the Tauri sidecar copy. Advice sent: take the executable path from `--message-format=json`. | answered; GenRight to confirm (#36) |
| E3 | `rustright attach` after a killed client: document as the recovery path. | done: `docs/using-the-broker.md` (list, status, attach, cancel, what each step means, when to report) |
| E4 | Windows storage CLI: one prune test fails on the XPS. Cause: the test built its expected path with forward slashes; the product output is correct. | fixed (test fault); passes in CI |
| E10 | `rustright storage xcode-args` times out (devicectl output over 64 KB is read only after exit, so it never exits). Blocks CodeRight iOS builds; workaround `--devices-json <file>`. | written; tests pass in CI; **installed on both hosts (29e3499)** |
| E5 | `rustright storage run` deadlocks after about ten iOS runs a day (20 GB cap, 24 h minimum age, fresh build folder per run). | open (#32) |
| E6 | `--trash-kind unowned` for leftover folders. | written; live on the XPS |
| E7 | Remote slots: a queued remote build starts only on the next poll. | removed: remote execution does not exist (BROKER-CONTRACT.md §3) |
| E8 | Remote status reports `REMOTE_HOST_UNREACHABLE` on an ssh timeout while the job is merely queued. | removed: remote execution does not exist (BROKER-CONTRACT.md §3) |
| E9 | Declared, checksum-verified asset sets for remote Windows jobs (ffmpeg, models, fixtures). | removed: remote execution does not exist (BROKER-CONTRACT.md §3) |

| E12 | `rustright remote status` showed `QUEUED` for a job that had been running on the XPS for 53 minutes (PostRight, 12 Oct): `state` is the request's lifecycle word and the live broker state was not sent. The reply now carries `brokerId` and `brokerState`. | installed on both hosts in build `14f2acf` (Mac 06:04, XPS 07:24 IST 12 Oct); read back live on the same request: `brokerState` shown |

| E13 | Remote cargo refused `--locked` (ScrapeRight, 12 Oct), so a Windows run could not prove the committed lockfile resolves unchanged. Allowed now: it can only prevent a lockfile rewrite. `--offline` stays denied. A deliberate difference from the Node list. | **half installed**: live on the Mac since 12 Oct 08:31 IST; staged, approved and armed on the XPS; until it lands the flag is still refused by the XPS side |
| E14 | Remote receipts keep only the first and last 16 KB of output; a failing run with many errors loses the middle (ScrapeRight, 12 Oct). Wanted: the full output kept on the XPS with its path or a fetch command in the receipt. | written with a test: every root job writes its whole output to `<data root>/rightkit-build-control/logs/jobs/<id>.log` (capped at 256 MB, kept 7 days) and the receipt names it at `output.log.path`; in CI, not installed |

## F. Not built from the original plan

| # | Item | Status |
|---|---|---|
| F1 | Measured optimisation proof (RR4). | open (#37) |
| F2 | Dependency and profile reports, doctor. | open (#38) |
| F3 | Short alias root for Windows target paths (3 characters of headroom today). | open (#39) |

| F4 | No generic `rustright run -- <command>`: the broker wraps cargo, rustc and rustdoc only. Stop-gap in use since 12 Oct: `tools/heavy-run`, a runner crate that starts any command as the child of a `cargo run` job (tested: output streams, exit code returned, class held). A first-class command would not need the crate or a compile. | open (stop-gap documented) (#40) |

## H. Foundation plan: shipped-on defaults and the check in front of the compile (24 October 2026)

| # | Item | Status |
|---|---|---|
| H1 | Test run cap on by default: `bounds.testRunCapMs` 600000 and `buildRules.testRunCapRepos` `["*"]`; the stop note and the receipt's `testRun.advice` point at `rightkit-qa run-tests`; `!owner/name` takes a repository out. Plan 0.1, gap A-14. | written; tests pass on the cloud host; **not installed** |
| H2 | Lock-wait lending on by default: `scheduler.lockWaitLendMaxUnits` absent means `bounds.buildCostUnits` (else `compileBudgetUnits`); 0 turns it off. Plan 0.2, gap A-14. | written; tests pass on the cloud host; **not installed** |
| H3 | Check admission: `buildRules.checkAdmission` (`mode` enforce by default, `repositories` `["*"]`, `timeoutMs` 120000). `check_admission.rs` runs `rightkit-gate check --commit <HEAD or tree id> --repo <root>` once per tree id before a root compile; red is `RK_CHECK_FAILED` with the gate's output, no verdict is `RK_CHECK_ERROR`, no gate is admitted with `check: not-available`. The receipt has a `check` block. Plan 0.3, gap A-12, rustright#106 and #119 (check admission plug point). | written; tests pass on the cloud host; **not installed** |
| H4 | Windows: the capped-test fixture with a grandchild process (ADR-0002 D-9) and the gate run (`.cmd` shims, no process group) have never run on the Dell. No Windows host takes H1 or H3 until they have. | open |
| H5 | `rightkit-gate check --commit` must accept a tree id as well as a commit (the broker passes the id of an edited working tree), and its exit code must be 0 green, non-zero red, nothing else for "could not run" (RightKit lane Q). | open, RightKit side |
| H6 | The gate that runs is the checkout's own `node_modules` copy, so an agent that rewrites it passes its own check; the receipt records its sha256. A root-owned, digest-pinned gate through the adapter registry (lane A's design) is the stronger form. The typed PIPELINE request (rustright#119 item 3) is not built. | open |
| H7 | Plan 3.5: move the E2E runs of GenRight, ScrapeRight, HeardRight, CodeRight, CutRight and MailRight out of the broker (`rightkit-qa run-tests`, ADR-0001 journeys), then drop each one's `!owner/name` from `testRunCapRepos`. Commit the missing ADR-0002 text. | open (apps) |

## G. Deferred by Adrian

| # | Item | Status |
|---|---|---|
| G1 | Drive-disconnect recovery (V1). | deferred (#41) |
