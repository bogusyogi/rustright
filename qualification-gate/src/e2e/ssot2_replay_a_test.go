package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// SSOT round 2, batch replay-a: the clauses round 1 left "still not observed".

// ssot2ReplayASpan is one real interval of a step, from the ledger the step program wrote itself.
type ssot2ReplayASpan struct {
	label      string
	start, end float64
}

func ssot2ReplayASpans(b *envBox) []ssot2ReplayASpan {
	var spans []ssot2ReplayASpan
	for _, e := range b.ledgerEvents("step") {
		spans = append(spans, ssot2ReplayASpan{fmt.Sprint(e["label"]), e["start"].(float64), e["end"].(float64)})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	return spans
}

// L24 (0.6.64): every compile command of one workspace was sent to the broker at once, so `clippy` and
// `check --all-features` of one crate ran side by side on one output folder. The engine has no path that sends two
// commands of a workspace at once (a job's steps run one after another in one runner and the broker starts one job
// at a time), so what must hold is the observation itself: the real intervals of every compile command of one
// workspace, across the commands of a job and across jobs asked for at the same moment, never overlap.
func TestL24TheCommandsOfOneWorkspaceAskedForAtOnceNeverRunSideBySide(t *testing.T) {
	b := newBox(t)
	b.write("ws/src.txt", "one\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"},
			"b":     []string{stepCmd("step", b.ledger, "clippy", "src.txt", "0.6"), stepCmd("step", b.ledger, "check-all-features", "src.txt", "0.6")},
			"build": []string{stepCmd("step", b.ledger, "build-all", "src.txt", "0.6")}}},
	})
	first := b.commit("first")
	b.startServices()
	// three jobs of the one workspace are asked for before any of them has finished: two commits, two commands
	_, one := b.runJSON("b", "--workspace", "ws")
	b.write("ws/src.txt", "two\n")
	second := b.commit("second")
	_, two := b.runJSON("b", "--workspace", "ws")
	_, three := b.runJSON("build", "--workspace", "ws")
	if len(jobIDs(one)) != 1 || len(jobIDs(two)) != 1 || len(jobIDs(three)) != 1 {
		t.Fatalf("the three requests: %v %v %v", one, two, three)
	}
	if first == second {
		t.Fatal("no second commit")
	}
	var jobs []map[string]any
	for _, reply := range []map[string]any{one, two, three} {
		_, results := b.waitJobs(reply)
		jobs = append(jobs, results[0])
	}
	// the jobs themselves took turns: the broker held each until the one before it ended
	sorted := append([]map[string]any(nil), jobs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i]["started"].(float64) < sorted[j]["started"].(float64) })
	for i := 1; i < len(sorted); i++ {
		if sorted[i]["started"].(float64) < sorted[i-1]["ended"].(float64) {
			t.Fatalf("job %v (%v-%v) and job %v (%v-%v) of one workspace ran at the same time", sorted[i-1]["id"], sorted[i-1]["started"], sorted[i-1]["ended"], sorted[i]["id"], sorted[i]["started"], sorted[i]["ended"])
		}
	}
	// no two commands of the workspace overlap, whatever else happened
	spans := ssot2ReplayASpans(b)
	for i := 1; i < len(spans); i++ {
		if spans[i].start < spans[i-1].end {
			t.Fatalf("commands %s (%v-%v) and %s (%v-%v) of one workspace ran at the same time", spans[i-1].label, spans[i-1].start, spans[i-1].end, spans[i].label, spans[i].start, spans[i].end)
		}
	}
	// the good control: every job passed and every command really ran, once per job (2 + 2 + 1)
	for _, job := range jobs {
		if job["status"] != "pass" {
			t.Fatalf("a job of the workspace: %v", job["status"])
		}
	}
	if len(spans) != 5 {
		t.Fatalf("the workspace's compile commands ran %d times, not 5: %v", len(spans), spans)
	}
	for _, s := range spans {
		if s.end-s.start < 0.5 {
			t.Fatalf("command %s did not take its time (%v-%v)", s.label, s.start, s.end)
		}
	}
}

// ssot2ReplayACargoTauri builds the stand-in for the Tauri command line and puts it first on the box's PATH.
func ssot2ReplayACargoTauri(t *testing.T, b *envBox) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(b.tmp, "tauri-bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(dir, "cargo-tauri"+exeExt), filepath.Join(wd, "testdata", "ssot2-replay-a", "cargotauri", "main.go"))
	c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
	if raw, err := c.CombinedOutput(); err != nil {
		t.Fatalf("the cargo-tauri stand-in could not be built: %v\n%s", err, raw)
	}
	b.env["PATH"] = dir + string(os.PathListSeparator) + b.env["PATH"]
}

// L139: CodeRight's release test ran the Tauri build from a Rust test, and that started a rebuild of the app
// outside the compile lane. A Rust test that runs `cargo tauri build` (which compiles the app through Cargo and the
// compiler) is refused in the test lane, with the reason named; the app's other tests, prebuilt, still run.
// ssot2ReplayAAsk asks for a job and returns how the wait ended and the job's result, without the standard
// check for leases left behind: a test of a refusal looks at the refusal.
func ssot2ReplayAAsk(t *testing.T, s *standinBox, to string) (int, map[string]any) {
	t.Helper()
	_, reply := s.runJSON(to)
	if reply["status"] != "queued" {
		t.Fatalf("the request: %v", reply)
	}
	code, results := s.waitJobs(reply)
	return code, results[0]
}

func TestL139ARustTestThatRunsTheTauriBuildIsRefusedOutsideTheCompileLane(t *testing.T) {
	s := newStandinBox(t)
	ssot2ReplayACargoTauri(t, s.envBox)
	s.write("app/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[features]\ncustom-protocol = []\n\n[dependencies]\ncore_lib = { path = \"../core\" }\n")
	s.write("app/tests/prebuilt.rs", "#[test]\nfn the_app_still_adds() {\n    assert_eq!(core_lib::two() + 1, 3);\n}\n")
	s.ws()["b"] = []any{"cargo test --workspace --locked --release --no-run"}
	s.ws()["tests"] = []any{"cargo test --workspace --locked --release --lib --bins --tests"}
	s.recommit("an ordinary test of the app")
	s.startServices()
	// the control: the prebuilt test runs in the test lane and passes
	code, result := ssot2ReplayAAsk(t, s, "b")
	last := lastStep(result)
	if log, _ := os.ReadFile(fmt.Sprint(last["log"])); code != 0 || result["status"] != "pass" || last["name"] != "test:1" || !strings.Contains(string(log), "the_app_still_adds ... ok") {
		t.Fatalf("the ordinary test did not run and pass in the test lane: %d %v\n%s", code, result["status"], log)
	}
	// the incident: a release test that runs the Tauri build
	s.write("app/tests/release.rs", `use std::process::Command;

#[test]
fn the_release_build_of_the_app_works() {
    let out = Command::new("cargo")
        .args(["tauri", "build"])
        .output()
        .unwrap();
    let said = format!(
        "{}{}",
        String::from_utf8_lossy(&out.stdout),
        String::from_utf8_lossy(&out.stderr)
    );
    assert!(out.status.success(), "cargo tauri build failed:\n{}", said);
}
`)
	s.recommit("a release test that runs the Tauri build")
	code, result = ssot2ReplayAAsk(t, s, "b")
	last = lastStep(result)
	if code != 1 || result["status"] != "fail" || last["name"] != "test:1" || last["status"] != "fail" ||
		!strings.Contains(fmt.Sprint(last["tail"]), "this test step tried to compile Rust") {
		t.Fatalf("a Rust test that ran the Tauri build was not refused in the test lane: %d %v %v", code, result["status"], last)
	}
	if lines := strings.Join(s.logLines("refused.log"), " "); !strings.Contains(lines, "crate=app") || !strings.Contains(lines, "lane=test") {
		t.Fatalf("the refusal log does not name the app and the test lane: %s", lines)
	}
}

// L128: separate targets built the common crates over and over. Two apps (two repositories) on one machine, each with
// a gate home of its own: the gate's layout is counted once, which is one shared intermediate directory for the machine
// and a final target for each app, and the second app reuses what the first compiled of the crate both use.
func TestL128TwoAppsOnOneMachineShareOneIntermediateFolderAndTheSecondReusesTheCommonCrate(t *testing.T) {
	one := registryRepo(t, [2]string{"one", "vend_a"})
	two := newBox(t)
	two.env["XDG_CACHE_HOME"], two.env["LOCALAPPDATA"] = one.env["XDG_CACHE_HOME"], one.env["LOCALAPPDATA"]
	if runtime.GOOS == "darwin" {
		two.env["HOME"] = one.env["HOME"]
	}
	if code, out, errOut := two.gate("standin", "install"); code != 0 {
		t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
	}
	// the second app uses the registry the first app's machine has: one folder, the same crates at the same place
	registry := filepath.ToSlash(filepath.Join(one.tmp, "registry"))
	two.write(".cargo/config.toml", "[source.crates-io]\nreplace-with = \"vendored\"\n\n[source.vendored]\ndirectory = \""+registry+"\"\n")
	workspaceOn(two, "two", "vend_a")
	two.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "two", "dir": "two", "reads": []string{"two", ".cargo"}, "b": []string{"cargo build --locked --offline --release"}}}})
	two.commit("a second app on the same registry crate")
	one.startServices()
	two.startServices()

	if one.home == two.home || one.repo == two.repo {
		t.Fatal("the two apps are not two gate homes")
	}
	if one.buildDir() != two.buildDir() || strings.HasPrefix(one.buildDir(), one.home) || strings.HasPrefix(one.buildDir(), two.home) {
		t.Fatalf("the intermediate folder is counted more than once: %s and %s (homes %s and %s)", one.buildDir(), two.buildDir(), one.home, two.home)
	}
	firstTarget, compiled := cargoBuilt(t, one, "one")
	if sorted(compiled) != "[one vend_a]" {
		t.Fatalf("the first app compiled: %v", compiled)
	}
	units := unitsOf(one, "vend_a")
	if len(units) == 0 {
		t.Fatalf("vend_a is not in the machine's one intermediate folder %s", one.buildDir())
	}
	secondTarget, compiled := cargoBuilt(t, two, "two")
	if fmt.Sprint(compiled) != "[two]" {
		t.Fatalf("the crate the first app compiled was compiled again for the second app: %v", compiled)
	}
	if again := unitsOf(two, "vend_a"); fmt.Sprint(again) != fmt.Sprint(units) {
		t.Fatalf("the second app added units of vend_a to the intermediate folder: %v then %v", units, again)
	}
	// the final targets stay apart: each app's own, under its own gate home
	if firstTarget == secondTarget || !strings.HasPrefix(firstTarget, one.home) || !strings.HasPrefix(secondTarget, two.home) {
		t.Fatalf("the final targets are not distinct: %s and %s", firstTarget, secondTarget)
	}
	for _, out := range []string{firstTarget, secondTarget} {
		if found, _ := filepath.Glob(filepath.Join(out, "release", "build")); len(found) != 0 {
			t.Fatalf("Cargo's working files are in the final target %s: %v", out, found)
		}
	}
}

// ssot2ReplayATwoRoots writes an app of two Cargo workspaces, alpha and beta, laid out as the standard says; each
// workspace names what it reads, or the whole repository when wide.
func ssot2ReplayATwoRoots(b *envBox, wide bool) {
	b.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\ncomponents = [\"rustfmt\", \"clippy\"]\n")
	var workspaces []map[string]any
	for _, name := range []string{"alpha", "beta"} {
		b.write(name+"/Cargo.toml", "[package]\nname = \""+name+"\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[workspace]\n"+ssotReplayARelease)
		b.write(name+"/Cargo.lock", "version = 4\n")
		b.write(name+"/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
		reads := []string{name}
		if wide {
			reads = []string{"."}
		}
		workspaces = append(workspaces, map[string]any{"id": name, "dir": name, "reads": reads, "tests": []string{},
			"b": []string{"cargo clippy --workspace --locked --offline --release --all-targets -- -D warnings", "cargo test --workspace --locked --offline --release --no-run"}})
	}
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "app-check", "cmd": stepCmd("check", b.ledger, "app-check", "alpha/src/lib.rs"), "reads": []string{"alpha", "beta"}}},
		"workspaces": workspaces,
	})
}

// L137: Pulse declared the whole repository as the read of every workspace, so an edit anywhere invalidated the
// work of all of them. The real standard refuses a step list in which every workspace reads the whole repository,
// naming each workspace; the narrow list passes; and with narrow reads an edit in one workspace leaves the other's
// work as it was, where with wide reads (the incident) it runs again.
func TestL137EveryWorkspaceReadingTheWholeRepositoryIsRefusedAndNarrowReadsKeepTheOthersWork(t *testing.T) {
	std := newBox(t)
	ssotReplayAPinStandard(t, std)
	ssot2ReplayATwoRoots(std, true)
	std.commit("every workspace reads the repository")
	code, reply := std.ciJSON("check")
	said := ssotReplayAStandardSaid(reply)
	if code == 0 || reply["status"] != "refused" || !strings.Contains(said, "S1 workspace alpha: 'reads' must name what it reads, and not the whole repository") ||
		!strings.Contains(said, "S1 workspace beta: 'reads' must name what it reads, and not the whole repository") {
		t.Fatalf("every workspace reading the whole repository: %d %v\n%s", code, reply["status"], said)
	}
	if len(std.ledgerEvents("")) != 0 || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("app code ran or a job was queued for a refused step list: %v", std.ledgerEvents(""))
	}
	ssot2ReplayATwoRoots(std, false)
	std.commit("each workspace reads its own folder")
	if code, reply := std.ciJSON("check"); code != 0 || reply["status"] != "pass" {
		t.Fatalf("each workspace reading its own folder: %d %v\n%s", code, reply["status"], ssotReplayAStandardSaid(reply))
	}

	ran := func(b *envBox) string {
		t.Helper()
		_, reply := b.runJSON("b")
		var names []string
		for _, j := range reply["jobs"].([]any) {
			names = append(names, fmt.Sprint(j.(map[string]any)["workspace"]))
		}
		b.waitJobs(reply)
		sort.Strings(names)
		return fmt.Sprint(names)
	}
	work := func(wide bool) (string, string) {
		b := newBox(t)
		for _, name := range []string{"alpha", "beta"} {
			b.write(name+"/src.txt", "one\n")
		}
		var workspaces []map[string]any
		for _, name := range []string{"alpha", "beta"} {
			reads := []string{name}
			if wide {
				reads = []string{"."}
			}
			workspaces = append(workspaces, map[string]any{"id": name, "dir": name, "reads": reads, "b": []string{stepCmd("step", b.ledger, name+"-b", "src.txt", "0.05")}})
		}
		b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}}, "workspaces": workspaces})
		b.commit("two workspaces")
		b.startServices()
		first := ran(b)
		b.write("beta/src.txt", "two\n")
		b.commit("an edit in beta alone")
		return first, ran(b)
	}
	if first, after := work(false); first != "[alpha beta]" || after != "[beta]" {
		t.Fatalf("narrow reads: the first request ran %s and an edit in beta ran %s, not [beta]", first, after)
	}
	if first, after := work(true); first != "[alpha beta]" || after != "[alpha beta]" {
		t.Fatalf("whole-repository reads (the incident): the first request ran %s and an edit in beta ran %s", first, after)
	}
}

// ssot2ReplayAOverflowMain prints whether the release profile it was built with checks overflow.
const ssot2ReplayAOverflowMain = `fn main() {
    let x: u8 = std::hint::black_box(255);
    let one: u8 = std::hint::black_box(1);
    let sum = std::panic::catch_unwind(|| x + one);
    println!("{}", if sum.is_err() { "checked" } else { "wrapped" });
}
`

// L134: RightKit and app release profiles differed from the intended one. A release profile counts only in a Cargo
// root: real Cargo takes overflow-checks from the root's profile and ignores the one in a member's manifest. The
// real standard holds exactly the Cargo roots of the step list's workspaces to the one profile: a changed profile
// in one is refused by name, and a profile in a member's manifest, which changes nothing that is built, is not.
func TestL134OnlyAProfileInACargoRootCountsAndTheStandardRefusesItByName(t *testing.T) {
	// real Cargo: where a profile counts
	b, _ := twoCrates(t, false)
	built := func() string {
		t.Helper()
		cargoIn(b, b.repo, "build", "--release", "--offline")
		out, err := exec.Command(filepath.Join(b.repo, "target", "release", "app"+exeExt)).Output()
		if err != nil {
			t.Fatalf("the app did not run: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	b.write("app/src/main.rs", ssot2ReplayAOverflowMain)
	b.write("app/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ncore_lib = { path = \"../core\" }\n\n[profile.release]\noverflow-checks = true\n")
	if got := built(); got != "wrapped" {
		t.Fatalf("a profile in a member's manifest took effect: the app says %q", got)
	}
	root, _ := os.ReadFile(filepath.Join(b.repo, "Cargo.toml"))
	b.write("Cargo.toml", string(root)+"\n[profile.release]\noverflow-checks = true\n")
	if got := built(); got != "checked" {
		t.Fatalf("the same profile in the Cargo root did not take effect: the app says %q", got)
	}

	// the real standard, over an app laid out as it says
	std := newBox(t)
	ssotReplayAPinStandard(t, std)
	ssotReplayAApp(std, []string{"app"})
	std.commit("an app as the standard says")
	if code, reply := std.ciJSON("check"); code != 0 || reply["status"] != "pass" {
		t.Fatalf("the app as the standard says: %d %v\n%s", code, reply["status"], ssotReplayAStandardSaid(reply))
	}
	member, _ := os.ReadFile(filepath.Join(std.repo, "app", "crates", "core", "Cargo.toml"))
	std.write("app/crates/core/Cargo.toml", string(member)+"\n[profile.release]\noverflow-checks = true\n")
	std.commit("a profile in a member's manifest")
	if code, reply := std.ciJSON("check"); code != 0 || reply["status"] != "pass" {
		t.Fatalf("a profile in a member's manifest, which Cargo ignores, was refused: %d %v\n%s", code, reply["status"], ssotReplayAStandardSaid(reply))
	}
	before := len(std.ledgerEvents(""))
	std.write("app/Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"crates/core\"]\n"+ssotReplayARelease+"overflow-checks = true\n")
	std.commit("the same profile in the Cargo root")
	code, reply := std.ciJSON("check")
	if said := ssotReplayAStandardSaid(reply); code == 0 || reply["status"] != "refused" || !strings.Contains(said, "P1 app/Cargo.toml: [profile.release] sets overflow-checks = true") ||
		!strings.Contains(said, "nothing the app supplies was run") {
		t.Fatalf("a profile changed in the Cargo root: %d %v\n%s", code, reply["status"], said)
	}
	if len(std.ledgerEvents("")) != before || before != 2 {
		t.Fatalf("app code ran for a refused commit, or the two good commits did not run their check: %v", std.ledgerEvents(""))
	}
}

// L115 (what the status of a started job reads): a job the broker has taken up has a folder of its own, and a job
// that is in no lane and has no result is a started job, which always ends in a result: `gate status` says it is
// running, never unknown. The state is the one a handover leaves between the two lanes.
func TestL115AStartedJobInNoLaneIsReadAsRunningNeverUnknown(t *testing.T) {
	b := newBox(t)
	b.write("ws/src.txt", "x\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": []string{stepCmd("step", b.ledger, "ws-b", "src.txt", "0.1")}}},
	})
	b.commit("a workspace")
	b.startService("serve")
	_, reply := b.runJSON("b", "--workspace", "ws")
	job := jobIDs(reply)[0]
	status := func() string {
		t.Helper()
		code, out, errOut := b.gate("status", job, "--json")
		var state map[string]any
		if err := json.Unmarshal([]byte(out), &state); code != 0 || err != nil {
			t.Fatalf("gate status %s: %d %s%s", job, code, out, errOut)
		}
		return fmt.Sprint(state["status"])
	}
	if got := status(); got != "queued" {
		t.Fatalf("a job waiting in the queue reads %q", got)
	}
	// the job is taken up: its folder and record are written and its queue file is gone, and nothing else yet
	queue := filepath.Join(b.home, "queue", job+".json")
	raw, err := os.ReadFile(queue)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(b.home, "jobs", job), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.home, "jobs", job, "job.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(queue); err != nil {
		t.Fatal(err)
	}
	if got := status(); got != "running" {
		t.Fatalf("a started job that is in no lane and has no result yet reads %q, not running", got)
	}
	// a job the gate never heard of is the one that is unknown
	if code, out, _ := b.gate("status", "0000-never-asked", "--json"); code != 0 || !strings.Contains(out, `"unknown"`) {
		t.Fatalf("a job never asked for: %d %s", code, out)
	}
}
