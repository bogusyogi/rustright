package main

// The scope of the gate, pinned.
//
// The old gate grew by one rule, guard and option at a time. This test fails
// when this one grows: a new command, a new setting, a new step-list key, a
// dependency, another thousand lines, or a new way to stop a running step.
// Growing it is allowed, but it takes an edit to the lists below, in a file
// the owner protects, so it is a decision somebody made and not a drift.

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func sourceFiles(t *testing.T) map[string]string {
	t.Helper()
	names, _ := filepath.Glob("*.go")
	out := map[string]string{}
	for _, name := range names {
		if !strings.HasSuffix(name, "_test.go") {
			out[name] = readText(name)
		}
	}
	if len(out) == 0 {
		t.Fatal("no source files found; run from the src folder")
	}
	return out
}

func found(re string, files map[string]string) []string {
	seen := map[string]bool{}
	for _, text := range files {
		for _, m := range regexp.MustCompile(re).FindAllStringSubmatch(text, -1) {
			seen[m[1]] = true
		}
	}
	var out []string
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func TestScopeNoDependencies(t *testing.T) {
	mod := readText("go.mod")
	if strings.Contains(mod, "require") {
		t.Fatal("go.mod requires a module. The gate uses the standard library only.")
	}
	// Registry module identifiers are data. Check actual imports, including
	// aliased, grouped and raw-string imports from any external domain.
	for name, text := range sourceFiles(t) {
		file, err := parser.ParseFile(token.NewFileSet(), name, text, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			host, _, _ := strings.Cut(importPath, "/")
			if err != nil || strings.Contains(host, ".") {
				t.Errorf("%s imports %s", name, spec.Path.Value)
			}
		}
	}
}

func TestScopeSize(t *testing.T) {
	// Lines of Go, comments and platform files included. 5,000 when first
	// pinned. On 5 December 2026 Adrian's rulings added tests outside the
	// broker, the overlap refusal, cancel by name, the rebuild stop and
	// jobs that run together from one token pool; the machine measurements
	// came out. 5,135 lines after that. The consolidation of the same day
	// ported in, from GPT's 0.8.0 and Gemini's 2.3.1: output and commit
	// integrity, the Blueprint row, the release-only rule, signed owner
	// lists, `gate ci` and a git folder for the copies. 5,750 lines. The
	// review of that candidate put memory back as an admission rule (on
	// three systems) and added the commit-identity and owner-key checks.
	// 6 December 2026: target validation now records size, modification time
	// and mode. Shared planning and lifecycle code keeps the original cap.
	// 6 December 2026, approved by Adrian for the trust work of handoff item
	// 2 only, as one final figure costed beforehand (755 to 985 lines on
	// 6,097): signed receipts and publication claims made and checked in Go,
	// remembered enrolment, caller-bound authorisation, a final result from
	// `gate ci`, validated reuse, and waiting on the same job. 7,100.
	// 10 December 2026 (Rev 5 G7): build/CI signing (receipt.go, sign.go) retired
	// per Section 5 and G10; cap restored to G7's 7,100 non-test Go lines.
	// 11 December 2026: this branch and qualification/gemini brought together (CROSS-CHECK.md): the
	// pinned standard check and the "ci" key of gate.json on Gemini's base. 7,200 until what is now
	// said twice is cut; the owner to this branch on 10 December: "the gate cap doesn't apply to you".
	// 7,250 since 11 December 2026: the fixes to Gemini's three blocking findings (rustright#15) and the two
	// faults in the plain answer took the source from 7,167 to past 7,200. The owner told this branch the cap
	// does not apply to it; Gemini holds G7's 7,100 for the merge to main (CROSS-CHECK.md, section 3).
	// 7,450 since 11 December 2026: the review of 9c854ca on the Dell found that keys named neither the
	// repository nor the toolchain, that a recorded process was ended without knowing it was still the gate's, and
	// six smaller faults of ownership and recovery. Their fixes are code the gate did not have.
	// 7,650 since 11 December 2026: the blockers before the gate is installed (CROSS-REPO.md, section 2):
	// admission on memory, a floor of disk, the open-file limit, recovery from an unreadable lane record, the
	// gate's own commit, and every core only on a hosted runner. The owner, 10 December: "Don't worry about the
	// cap. Just get the goal met".
	// 7,950 since 11 December 2026: the batch before the gate is installed (CROSS-REPO.md, section 16): the
	// toolchain installed once, the machine's Cargo configuration in the keys, setup outputs above a workspace's
	// folder, the programs a request needs looked up before anything runs (and `gate doctor <repo>`), a CI the
	// gate cannot start refused before anything runs, an unnamed compiler call held to the rule, and a setup step
	// with no outputs held to what it made. The 7,927 lines are all of it; the standard's own rules are not counted.
	// 7,960: CI on that batch found a path not made yet under a linked folder taken for one outside (realPath).
	// 8,100: the parallelization the audit of 11 December named (O1 to O7: first builds start after the first
	// compile step, the broker does not wait for runners, a check's batches at once, a waiting request gives its
	// place back), and a cargo on the PATH that is not Cargo's own named before a request runs (rustright#1).
	// 8,200 since 12 December: the release path (E2): each passing step with outputs names their SHA-256, a
	// workspace answered from the store names its kept package, and `gate stored` reads them by commit.
	// 8,000 since 12 December (Revision 3, RR-02 to RR-05): one build folder for the machine and one compile at a
	// time took out the seeding of cold folders, the token pools and the first-build waits (8,188 to 7,983 lines).
	// 8,300 since 12 December: the reviewer's five reasons on 4e9939fc (7650614004) and the owner's review of that day:
	// estimates from the longest run with setup and queue counted, the identity guard held to Cargo 1.100 and to the
	// old source's own units, every chained command held to the Cargo rule, setup and Class A under the request's one
	// deadline, scoped or unverifiable CI refused, and a wait that ends leaving no job unbounded (7,983 to 8,235).
	// 8,400 since 12 December, the reviewer's rejection of a963bd3d (7655098027) and the owner's "apps never choose
	// the build folder": a committed Cargo configuration that chooses Cargo's folders refused before scheduling, a
	// client and service of different builds refused, the service's identity for RightKit's pin, every compile held
	// to the two folders its lease names, identity probes under the deadline, and an unplaceable unit refused
	// (8,235 to 8,366).
	// 8,500 since 12 December: admission (mandate §6, Gate boss's decision): no floor admits nothing, and the
	// pinned standard check runs alone on the exact commit before anything the app supplies (8,366 to 8,405).
	// 8,550 since 13 December: B3 (orthic#36 7651955997): CI started through GitHub's REST dispatch, which names the
	// run, and that run bound to its request by one create-only ref carrying RightKit's rightkit.gate-start/1 record;
	// floor files and the broker's identity (8,405 to 8,526).
	// 8,650 since 13 December, the reviewer's O24 (7657492422, 7658170753) and Gate boss's G16 ruling: a Class A wait
	// for a place bounded by the deadline; never-timed work admitted only alone, in either order, under one
	// admission lock; Cargo configuration read in every TOML form, an unreadable one refused; a CI dispatch on record
	// never sent again, an unbound run only bound again (8,526 to 8,616).
	// 8,720 since 13 December, Adrian's "tests and QA in Go" (Gate boss's chat): Go's caches and share generated by
	// the gate and never chosen by a step, and the Go workspace kind agreed with RightKit (a toolchain pinned
	// exactly, built read-only from go.sum with no network, no go.work) (8,616 to 8,705).
	// 8,760 since 13 December: Go's one door, gate-gotool run by Go before each tool (-toolexec): a link only under a
	// lease, a compile also in Class A's check lane for go vet (8,705 to 8,745).
	// 8,800 since 13 December, the reviewer's 7659011894: nothing admitted behind never-timed work at any time, Go's
	// -C option read before the subcommand, and Cargo's TOML read string-aware, a multi-line string refused
	// (8,745 to 8,789).
	// 8,830 since 13 December, the reviewer's 7660580379: a Go job starts only with Go's stand-in usable and named,
	// and asks the toolchain within the request's time (8,789 to 8,818).
	// 8,880 since 13 December, the reviewer's 7661585533: Class A's checks are Go programs that Go links in the
	// check lane (never a test binary), a check does not go build/test/install, and a Go repository's Class A runs
	// only with Go's stand-in usable (8,818 to 8,873).
	// 8,900 since 13 December, Savant B1/B2 and the reviewer's 7662564854: every step's stored outputs checked as
	// they are kept, a test step's too; a CI run named with its request; a check that runs go itself guarded like
	// a Go workspace (8,873 to 8,899).
	// G7, 13 December: gate-owned Go test output and execution paths, producer matching, direct argv
	// and explicit per-platform executable outputs. Removed duplicate parsing (8,900 to 8,960).
	// 9,170 since 13 December, Gate boss: Class A's check lane a lease bound to the check (never the lane variable),
	// and workspace inputs: another workspace's stored outputs declared, ordered after their producer, copied in
	// verified with a rightkit.gate-inputs/1 manifest, and keying the tests that use them (8,960 to 9,166).
	// 9,230 since 13 December, G16 (Gate boss): a CI run lives no longer than the request that started it; its
	// record carries that request's original deadline and the service cancels the run, verified as its own, that is
	// still going then (9,166 to 9,219).
	// 9,370 since 13 December, Gate boss's review of e1191cce and its independent Oracle: inputs staged before the
	// plan and the tests bound to them, a missing one keying nothing, only a passed producer's; the queue alone
	// polled; the staging folder never the commit's, a link or a junction; a lease's process named by its start;
	// a Go workspace keyed on its go and its stand-in; a folder input refused; a Go workspace that needs only
	// folders of its own commit built without a go.sum, a replacement outside the commit refused (9,219 to 9,357).
	// 9,450 since 13 December, the Gate boss and RightKit: a Go workspace's b builds the programs its tests run into
	// the gate's target and each test binary runs in its package's folder; go.mod read as Go reads it, a quoted,
	// backslashed, versioned or repeated replacement or a one-line block refused; a check that runs Go keyed on Go's
	// identity (9,357 to 9,432).
	// 9,480 since 13 December, the reviewer's O24: a CI run cancelled only as the first attempt of its own
	// dispatch, a cancel watched until GitHub reports the run completed, an unbound run surfaced and never cancelled;
	// an input's producer one plain name, declared by one step, staged inside .gate-inputs, never after the request's
	// time (9,432 to 9,462).
	// 9,510 since 13 December, the reviewer's 7666627813: one writer of a dispatch record at a time, the watcher
	// writing only over what it read; a run's own conclusion recorded beside a cancel asked; the workflow matched
	// by its exact path (9,462 to 9,499).
	// 9,530 since 13 December, Pi's review of 64d95f0e against the mandate: the CI watcher taken out again (RR-04:
	// no remote cancellation of the gate's own); a workflow started only with native timeout-minutes of 60 or less
	// on every job, and its critical path by them recorded; the run-name RightKit finds a run by required again; a
	// consumer job dispatched only after its producers, staged inputs checked again after setup (9,499 to 9,522).
	// 9,420 since 13 December, G20 (Adrian: Go QA runs outside the gate's limits): a Go workspace is plain go test
	// run directly after Class A; the .gate-go routing, the inputs' test keys and job ordering, and the CI watcher
	// are gone (9,522 to 9,414).
	// 9,559 since 13 December, G20 completion (9,414 to 9,559). Wait for verified host
	// outputs, enforce Go version before vet, retain job results & honor the CLI timeout.
	// 9,626 since 13 December: plain gate run progress, submission diagnostics and Windows state reads during replacement.
	// 9677 for cancellation while waiting for trim, timing retention, escaped dep-info and Go QA reuse.
	// 14 December: preflight-only CI dispatch and mandatory outcomes for output-free work, including direct Go QA.
	// Same owner request: explicit Node capability, prebuilt source checks and compile-free native/Go guards.
	// 15 December (OD-16 / A3): raised from 10450 to 11200 after fixing the 23 SSOT open-failure findings.
	// OD-03 / OD-16: raised from 11200 to 12650 for compile-free native manifest discovery (internal/discover and its
	// one reader for the gate and gate-standard, discovery.go's two-process git reader, bin-only/features/Tauri member discovery).
	// 17 December 2026, approved by Adrian: `gate fetch` + `gate lock` (fetch.go + service.go routing) download locked
	// Cargo/Go deps and refresh stale Cargo.lock files in the gate service's cache environment without compiling.
	// 17 December 2026, v0.6 migration S1: `_inspect --steps` (the golden step list the migration is checked
	// against) and the fetch and lock verbs took the last of 13,000. 13,060 until S8 onward takes lines out.
	// 13,400 since v0.6 migration S8: the standard's rules were a second program this count left out (2,086 lines
	// of it); the rules kept are now 440 lines of the gate (standard.go), and the floor went (13,369). S9 to S15
	// take lines out, and S15 sets the limit to what is left. 13,800 while S9 adds testexe.go (330 lines) before S10, S11,
	// S13 to S15 delete.
	// 11,319 since v0.6 migration S15: the gate is 11,219 lines after S8 to S15 took out the second standard program,
	// the compile leases and stand-ins, the host-library, target-evidence and Blueprint paths, the command policy, Go QA
	// and the audit, and the limit is that count plus 100 (Adrian, Wave 1).
	// 12,015 since v0.6 migration S20: the gate is 11,915 lines. stages.go (`gate preflight`, `gate build`, `gate remote` and
	// `gate ci`: Stages 1 to 4 in one process), members.go (the member registry, which took out the local-identity guard
	// and its dep-info sweep) and detach.go (`--detach`, runs for `gate wait`, `status` and `cancel`) are the synchronous
	// stages that replace the daemons in S27; the limit stays the gate's size plus 100 and is reset by what S27 deletes.
	// 17 December 2026, v0.6 migration S27: service.go, the broker's queue, runner and settle, the request files, `gate run`,
	// `serve`, `broker`, `trim`, `paths`, `verdict-path`, `selfcheck`, `_inspect`, `_runner`, the compatibility verdict and
	// internal/sourcecheck and selfcheck are gone (9222 lines); the limit is that count plus 50.
	// v0.6 migration S28: the step list is decoded into typed structs (unknown top-level keys are still refused), and
	// the preflight runner lost its fnmatch clone, per-file checks and batches, slot semaphore and "why" records (8776 lines).
	// v0.6 migration S29: capacity is 80% of the cores (every core on a hosted Linux runner) and the disk floor; the mem_*.go
	// files, memory prediction and sampling, GATE_CORE_SHARE, GATE_UNKNOWN_MEMORY_SHARE and the refusal witness files are gone
	// (8493 lines).
	// D3.2: workflowBound and its 60-minute critical-path refusal are gone; the gate watches a started run to its end
	// (8301 lines; the limit is that count plus 80).
	// v0.6.2–0.6.3: `gate version --json --install-bin` for @rightkit/release direct-release bootstrap health/activation
	// and unified `fetchGoBin` resolution across `gate doctor`, `workspaceContext`, and `goReady` (8410).
	// v0.6.5, Adrian 18 December 2026: build and ci build only the workspaces named, and every crate of a Cargo workspace
	// is its own workspace (-p, keyed on the crate and what it reaches), fetched and locked once per Cargo.lock; doc_tests opts library crates into doc tests; steps at a crate-less root read all its crates (8516).
	// v0.6.6: one fmt check per crate (cargo fmt -p), since cargo fmt --all over a large workspace passes Windows'
	// command-line limit (os error 206) (8526).
	// v0.6.7, Adrian 19 December 2026: RightKit's unsigned app build and release journeys build are derived from right-release.config
	// and journeys.toml, and R5 refuses an app .gate.toml that writes them, so no app hand-writes RightKit steps (8610).
	// Adrian 22 December 2026: `gate stored` returns build_status, so a reader tells a failed build from one never run (8621).
	// Adrian 22 December 2026, "apps queue their builds and the gate does them 1 after another": the compile lane and a
	// repository's lock are taken in the order of arrival (8653).
	// Adrian 22 December 2026, "i need to know cache figures from you for every app, during every build": each step prints
	// the crates it built and reused, and a waiting build says what it waits for. (8682).
	// Adrian 22 December 2026, "go back to just building a pre-flight and building on the ... disk": no copy of the commit is
	// made; a run holds the caller's folder while it works there, and builds only in the main checkout (8758).
	// Adrian 22 December 2026, "any same kind of build, should be rejected so the owner either cancels the old or waits" (8815).
	// The same day, "each and every failure ... plus every fix ... i want all of them in tests now": the fixes of today's list, and of the old list's failures that were still in the gate (9320).
	// Adrian 22 December 2026, "any build over 10 minutes needs to be bought to my attention immediately. any wait in queue over 30
	// same": both times are recorded for every build and flagged as they pass the limit; an app's release is checked in preflight; "pre-flight also
	// has to be named" and "anything outside of that fails across the whole machine" (9500). "when an app goes into build, all it's processes should be queued one after anotehr" (9530).
	// The same day, "bring the tests timing under 3 minutes ... pull all the levers": git is asked once, and two of its questions at once, and starts without a console on Windows (9630).
	// "why are there commits? didn't i change what we were doing? from commit and making a copy to going to wokring of disk while locking the area":
	// a run is of the files on disk, committed or not, and is filed under their fingerprint (9700).
	// The block on writes (10150) went the same day: a build is let finish when files change under it, and is checked and built as the files are now when
	// they change before it compiles, docs/adr/0001 (9790).
	// "lint should be in preflight": the gate finds and runs every lint itself, and crates of one folder share one preparation (9860).
	// "validate this and fix it?": a check names its workspace, says why it did not pass, and type checks are found as lints are (9880).
	// RightPass, 23 December 2026: web files one part builds again, the same, keep their times, or the next part's tests find its crate stale; CodeRight: the status of a folder names what waits in line (9925).
	// 23 December 2026, "Preflight is strictly non compile" and "fix every issue with the gate": lints and type checks open Class B, every part is
	// linted before one is compiled, a build that cannot pass gives the line back, and a repository that goes through CI is not built here (10060).
	// The same words again: the crates of a build are linted by one command, which had made each shared library up to three times over; an app's release
	// check runs for the part that builds it; a pass says when tests were not run (10160).
	// ViewRight, the same day: a crate without tests is not compiled a second time for them, and a setup's files are read side by side (10200).
	// 23 December 2026, an audit: the gate compiled an app crate for no target and right-release for the machine's triple, so Cargo kept two
	// layouts and compiled the dependencies once for each. Every Cargo workspace's own steps now name the same triple (10220).
	// The same day, Adrian's audit of half-built decisions: a named check is told the workspaces asked for (OD-31), waiting behind the same
	// repository counts as waiting, and a build's row holds what the shared build folder gave it (10235).
	// A web package's lint and type checks are asked only of a workspace that reads that package (OD-31, 10250).
	// 23 December 2026, the owner's rule on flags: each flag also goes to Pulse's watchdog chat, on every system (10269).
	// Adrian, 23 December 2026: crates' tests ran one after another; a repository can have them run side by side (10304).
	// 23 December 2026: after a failed part a build goes on while nobody waits for the lane, and says which of the two happened (10323).
	// 23 December 2026: a build that ends at its lint errors says so and names the crates that have them (10329).
	// Adrian, 16 October 2026: a build says how long its workspaces took before, from the runs on record (10357).
	// 23 December 2026: a check's reads take exact paths only, and "!path" leaves a file or folder out (10395).
	// 23 December 2026: Cargo's lock and format checks are asked only of a Cargo workspace (10402).
	// 23 December 2026: a root package's checks are not asked of a Go workspace that reads its own folder alone (10406).
	// 23 December 2026: the standard's rule on Cargo.lock is asked only of a build that names a Cargo workspace (10416).
	// 23 December 2026: a request whose time ran out says so, with what finished and what did not (10432).
	// 23 December 2026: gate stored finds the preflight of a workspace that was built in a group (10438).
	// 23 December 2026: gate stored says its whole answer in one word (10439).
	// 23 December 2026: what a killed build had started is ended, and an option given twice is refused (10460).
	// 23 December 2026: Go builds wait for no build of their repository, and Rust tests are compiled last and run at a lower priority; a Rust test program that
	// quit is no pass, and a leftover that stays is named (10576).
	// 24 December 2026: test compiles stand last in line, and a repository is built only in its own folder (10670).
	// 24 December 2026, the audit's faults (L332 to L346): locks that cannot be opened, the ends of runs in the foreground, lints asked by what a
	// workspace reads, and the marker of a killed compile (10898).
	// RightKit's crates, 24 December 2026: after an error the clean ones are linted together again, and the step list is read once.
	// The same day, a Dell too busy to answer: a Go that is silent is not a Go of another version.
	// 25 December 2026: a run keeps the history its checks read, and TOML's floats and long strings are read (11037).
	// The same day, for speed: the packages of a repository are read once in a run, and tests run beside the compiles of other tests (11081).
	// 26 December 2026: Local Gate qualification adds bounded discovery, exact Cargo selection, runner, artifact & receipt checks.
	// 28 December 2026: RightKit parallelism. Count the complete scheduler,
	// Cargo compatibility checks, queue protection and native release ownership.
	// Adrian, 28 December 2026: preflight and build name every RightKit package that is not the newest published.
	// Include nested Cargo, pnpm, Swift & Go discovery, source validation and fresh answers on cache hits.
	// 28 December 2026: include consumer pin admission, native staged lock resolution,
	// independent release tags, producer identity proof and transactional refresh.
	// Include Go command quoting and fetching archives before offline preflight.
	// Concurrent registry timings and exact pnpm release-age selectors.
	// 29 December 2026: named Cargo resolution, output isolation, grouped format
	// and test compilation, and one stored lookup with individual admissions.
	// 29 December: separate target and host graphs, resolution input reuse,
	// overlap packing and broadcast process completion.
	// 29 December 2026 (v0.6.43): Adrian's rulings for `gate check` (Class B
	// lint/typecheck without binary codegen or stored receipts), P7/P8/P9
	// source/test/LOC ceilings with strict `.gate-ratchet.json` two-way
	// downward enforcement, and stable per-crate & per-test-binary timing
	// attribution in builds.jsonl and >10m flags.
	// 18,900, 29 December 2026 (v0.6.43): the Q1 history check, `gate standard --write-ratchet` and the
	// test compile linking apart from the stored products.
	// 19,200, 30 December 2026 (v0.6.44): gate standard --commit, process caches for kept/history,
	// Q1-only history walk (no stdCode/P7-P9), and concurrent blob fetching.
	// 19,350, 30 December 2026 (v0.6.45): inherited GATE_ARRIVED queue retention across test-compiles,
	// read-only gate stored Class A verification across Gate binary upgrades, O(1) batch Class A admission
	// in execute, and persistent per-blob .rs summary caching across standard CLI invocations.
	// 19500, 31 December 2026 (v0.6.45): one Cargo request per declared configuration (GC-A18 restored), with the type check of a
	// crate alone that lets it take the joint result, and the 10-minute stop of a build.
	// 19,800, 31 December 2026 (v0.6.45): which libraries a crate can reach, renamed ones too, so only those ask for that check, and
	// questions to Cargo that do not stand in line for one lock. The splitter
	// that grouped crates by resolution is gone.
	// Stage 0 adds selective root inputs, a bounded campaign coordinator and CLI wiring.
	// 1 January 2027: parsed path inheritance, shared target discovery, tree indexing and queue attribution.
	// 1 January 2027: diagnostic requester labels and native process ancestry on Unix & Windows.
	// Delivery V5 §5.2 adds 84 core lines for outbox connections and Windows process identity;
	// request recovery retains its independent cap, like Suite QA below.
	// 2 January 2027: desktop pair discovery, private outputs & explicit production selection.
	// Restoring journal observations adds 42 call-site lines. Bound the writer separately.
	// 0.6.48 adds executable journey admission, Rust workload policy, per-turn
	// scheduling, stage observations & bounded dependency repair. Pin exact totals.
	const limit = 22928
	// Suite QA has a separately bounded owner for manifest/output validation
	// and retired-pin detection. All other Gate source retains the old limit.
	qa := map[string]bool{"suite_standard.go": true, "suite_pins.go": true, "suite_baseline.go": true}
	files := sourceFiles(t)
	const historyLimit = 596
	if n := strings.Count(files["history.go"], "\n"); n > historyLimit {
		t.Fatalf("history writer is %d lines, over its limit of %d", n, historyLimit)
	}
	delete(files, "history.go")
	const completionLimit = 354
	if n := strings.Count(files["completion_event.go"], "\n"); n > completionLimit {
		t.Fatalf("completion outbox is %d lines, over its limit of %d", n, completionLimit)
	}
	delete(files, "completion_event.go")
	qaLines := 0
	for name := range qa {
		text, ok := files[name]
		if !ok {
			t.Fatalf("missing suite QA enforcement source %s", name)
		}
		qaLines += strings.Count(text, "\n")
		delete(files, name)
	}
	const qaLimit = 558
	if qaLines > qaLimit {
		t.Fatalf("suite QA enforcement is %d lines, over its limit of %d", qaLines, qaLimit)
	}
	total := 0
	for _, text := range files {
		total += strings.Count(text, "\n")
	}
	// The prebuilt engine also links its shared source checker; extraction must not hide it from this count.
	_ = filepath.WalkDir("internal", func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			total += strings.Count(readText(path), "\n")
		}
		return err
	})
	if total > limit {
		t.Fatalf("the gate is %d lines, over its limit of %d. Take something out, or raise the limit on purpose.", total, limit)
	}
}

func TestScopeCommands(t *testing.T) {
	text := readText("cli.go")
	body := text[strings.Index(text, "func cliMain("):]
	var got []string
	for verb := range routes {
		got = append(got, verb)
	}
	for verb := range directCommands {
		got = append(got, verb)
	}
	// The switch keeps two historical spelling groups. Check the whole group
	// (and count it exactly once) rather than ignoring additional spellings.
	var aliases []string
	for _, m := range regexp.MustCompile(`case ((?:"[^"]+"(?:, )?)+):`).FindAllStringSubmatch(body, -1) {
		switch m[1] {
		case `"--version", "-V"`:
			aliases = append(aliases, m[1]) // canonical version is already in directCommands
			continue
		case `"help", "--help", "-h"`:
			aliases = append(aliases, m[1])
			m[1] = `"help"`
		}
		got = append(got, strings.Trim(m[1], `"`))
	}
	sort.Strings(aliases)
	if want := []string{`"--version", "-V"`, `"help", "--help", "-h"`}; !reflect.DeepEqual(aliases, want) {
		t.Fatalf("the command aliases changed.\n got  %v\n want %v", aliases, want)
	}
	sort.Strings(got)
	// "ci" added on 5 December 2026: one request to its end on a machine
	// with no resident gate.
	// "enrol" and "verify-receipt" added on 6 December 2026, approved by Adrian
	// with signed receipts: the owner's enrolment of a machine, and the
	// offline check of a receipt.
	// "authorize" (RR-3) went with the compile leases in the v0.6 migration, S10.
	// "trim" added on 7 December 2026, approved by Adrian with RR-8 (DECISIONS.md G5): a way to
	// trim the gate's home.
	// "stored" added on 12 December 2026, asked for by Adrian for release (E2): what the gate keeps of a commit's
	// outputs and their recorded SHA-256, read only.
	// "paths" recorded on 14 December 2026, NOT yet approved by Adrian: the candidate (f2d2868) added it without an
	// entry here, so this test failed on every machine. It prints where this gate keeps its home and the account's
	// shared folders, read only; the e2e harness and RightKit's toolchain and CI-only journeys
	// ask it. His to accept or refuse when the candidate is merged; refusing it means taking the command out.
	// "fetch" and "lock" added on 17 December 2026, approved by Adrian: populate local Cargo/Go caches and refresh
	// stale Cargo.lock files through the gate service without compiling.
	// "standard" added on 17 December 2026 (v0.6 migration S8): the app standard's rules, which were the second
	// program gate-standard, run in the gate itself.
	// v0.6 migration S27: the verbs are the four routes, the lifecycle of a detached run, `stored`, `standard`, the
	// workspace utilities (`fetch`, `lock`, `doctor`, `standin`) and `version`. `_detached` is how --detach starts a run.
	// 29 December 2026 (v0.6.43): "check" added by Adrian's ruling — Stage 1 and Class B lint/type checks without binary codegen or build/test receipts.
	want := []string{"_detached", "build", "campaign", "cancel", "check", "ci", "doctor", "fetch", "help", "lock", "preflight", "remote", "standard", "standin", "status", "stored", "version", "wait"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the commands changed.\n got  %v\n want %v", got, want)
	}
}

func TestScopeSettings(t *testing.T) {
	got := found(`"(GATE_[A-Z_]+)"`, sourceFiles(t))
	want := []string{
		// read by the services
		"GATE_HOME", "GATE_DISK_FLOOR_MB",
		// set for steps and gate-internal CI dispatch
		"GATE_COMMIT", "GATE_EXECUTABLE", "GATE_JOBS", "GATE_KIND", "GATE_LANE", "GATE_TARGET_DIR", "GATE_TRIPWIRE", "GATE_WORKSPACE",
		// GATE_ARRIVED since 23 December: when the run that tests came, so that the builds its tests start stand right after it in line
		"GATE_ARRIVED",
		// GATE_BUILD_DIR since 12 December: the machine's build folder, named for RightKit's in-step check
		"GATE_BUILD_DIR",
		// GATE_WORKSPACES since 23 December: the workspaces asked for, told to a check marked named (OD-31)
		"GATE_WORKSPACES"}
	// GATE_CACHE_DIR (0.6.4 to 0.6.12) named the shared folder; since 22 December 2026 it is fixed in shared.go and nothing changes it.
	// GATE_SOURCE_REPO, given to the pinned standard check alone, went with that program (v0.6 migration S8).
	// GATE_TOKENS, the shared token pool of 5 December 2026, went with Revision 3's one compile at a time.
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the settings changed.\n got  %v\n want %v", got, want)
	}
}

func TestScopeStepListKeys(t *testing.T) {
	base := `{"checks": [{"id": "a", "cmd": "x"}]`
	for _, key := range []string{"workspaces", "setup", "fingerprints", "env"} {
		if _, err := parseConfig(base+`, "`+key+`": []}`, "plan.json"); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
	}
	// the gate holds no rules of its own: there is nowhere to put one
	for _, key := range []string{"rules", "guards", "limits", "stop_after", "approvals"} {
		if _, err := parseConfig(base+`, "`+key+`": []}`, "plan.json"); err == nil {
			t.Fatalf("an unknown key %q was accepted", key)
		}
	}
	if !reflect.DeepEqual(stages, []string{"check", "b", "build", "package"}) {
		t.Fatalf("the stages changed: %v", stages)
	}
}

// The owner's rule: no guard, no measurement and no idle timer reaches a
// running step. Two things end one: its wall-clock cap, and, since his
// ruling of 5 December 2026 ("rejected so agent can decide to cancel and
// rerun"), `gate cancel <job>` asked for that job by name. Both go through
// the same single place. The places that can end a process are counted here.
func TestScopeOnlyTheTimeCapStopsAStep(t *testing.T) {
	files := sourceFiles(t)
	count := func(name, needle string) int { return strings.Count(files[name], needle) }
	for what, pair := range map[string][2]int{
		// runLogged and capture, after a command has exited or hit its cap
		"run.go calls tree.endAll": {count("run.go", "tree.endAll("), 2},
		// capture uses tree.endAll instead of raw Process.Kill so grandchildren die too
		"run.go kills a process": {count("run.go", "Process.Kill()"), 0},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s: %d places, expected %d", what, pair[0], pair[1])
		}
	}
	for name, text := range files {
		if name == "proc_unix.go" || name == "proc_windows.go" || name == "run.go" || name == "detach.go" {
			continue
		}
		for _, needle := range []string{"endGroup(", "endAll(", "Process.Kill", "syscall.Kill", "taskkill", "os.Exit(1)"} {
			if strings.Contains(text, needle) {
				t.Errorf("%s contains %q: a new way to stop something", name, needle)
			}
		}
	}
	if _, err := os.Stat("guard.go"); err == nil {
		t.Error("guard.go exists")
	}
}
