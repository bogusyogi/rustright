package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// ssot2NativeAQualify builds the real qualifier (testkit/cmd/qualify) once and runs it against a fixture checkout:
// a git repository with a tiny gate module, a tiny testkit module, a manifest, an acceptance map of the shape the
// qualifier requires, and the journeys the caller gives. What the real qualifier then says about those journeys is
// observed from its own exit code, its summary file and its output.
var (
	ssot2NativeAOnce sync.Once
	ssot2NativeABin  string
	ssot2NativeAErr  error
)

func ssot2NativeAQualifierBinary(t *testing.T) string {
	t.Helper()
	ssot2NativeAOnce.Do(func() {
		kit, err := filepath.Abs(filepath.Join("..", "..", "..", "testkit"))
		if err != nil {
			ssot2NativeAErr = err
			return
		}
		dir, err := os.MkdirTemp("", "gate-e2e-qualify-")
		if err != nil {
			ssot2NativeAErr = err
			return
		}
		ssot2NativeABin = filepath.Join(dir, "qualify"+exeExt)
		c := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-o", ssot2NativeABin, "./cmd/qualify")
		c.Dir = kit
		c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
		if raw, err := c.CombinedOutput(); err != nil {
			ssot2NativeAErr = fmt.Errorf("build qualify in %s: %v\n%s", kit, err, raw)
		}
	})
	if ssot2NativeAErr != nil {
		t.Fatal(ssot2NativeAErr)
	}
	return ssot2NativeABin
}

type ssot2NativeAJourney struct {
	Name, Lane string
	Phases     []string
	File, Body string // the file the Test function is in ("" is journeys_test.go) and the whole file text
}

func ssot2NativeAAcceptanceMap(t *testing.T) []byte {
	t.Helper()
	type group struct {
		ID           string   `json:"id"`
		Observations []string `json:"observations"`
		Remaining    string   `json:"remaining"`
	}
	type observation struct {
		ID       string   `json:"id"`
		Decision string   `json:"decision"`
		Groups   []string `json:"groups"`
		Proof    string   `json:"runtime_proof"`
	}
	var groups []group
	for letter, count := range map[string]int{"A": 8, "B": 7, "C": 7, "D": 8, "E": 5, "F": 4, "G": 3, "H": 5, "I": 4, "J": 2} {
		for n := 1; n <= count; n++ {
			groups = append(groups, group{ID: fmt.Sprintf("%s%02d", letter, n), Observations: []string{}, Remaining: "fixture"})
		}
	}
	var observations []observation
	for n := 0; n < 215; n++ {
		id := fmt.Sprintf("L%d", n)
		observations = append(observations, observation{ID: id, Decision: "Active", Groups: []string{"A01"}, Proof: "exact_candidate_execution_required"})
		for i := range groups {
			if groups[i].ID == "A01" {
				groups[i].Observations = append(groups[i].Observations, id)
			}
		}
	}
	raw, err := json.Marshal(map[string]any{"schema": "rustright.acceptance-map/1", "canonical": map[string]string{}, "groups": groups, "observations": observations})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// ssot2NativeAQualifyFixture runs the qualifier on a fixture whose journeys are as given, and returns its exit code,
// its output and its summary.
func ssot2NativeAQualifyFixture(t *testing.T, journeys []ssot2NativeAJourney) (int, string, map[string]any) {
	t.Helper()
	bin := ssot2NativeAQualifierBinary(t)
	b := newBox(t)
	// The fixture by its real path: on macOS the temporary folder is under /var, a link to /private/var, and Go names a
	// module's files by the real path, which testkit then reads as outside a candidate named by the link (15 December 2026).
	tmp, err := filepath.EvalSymlinks(b.tmp)
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(tmp, "fixture")
	put := func(rel, text string) {
		path := filepath.Join(repo, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	main := "package main\n\nfunc main() {}\n"
	put("qualification-gate/src/go.mod", "module gate\n\ngo 1.21\n")
	put("qualification-gate/src/main.go", main)
	put("qualification-gate/src/selfcheck/main.go", main)
	put("testkit/go.mod", "module fixturekit\n\ngo 1.21\n")
	put("testkit/cmd/probe/main.go", main)
	put("testkit/cmd/qualify/main.go", main)
	type manifestJourney struct {
		Phases   []string `json:"phases"`
		Name     string   `json:"name"`
		Lane     string   `json:"lane"`
		Contract string   `json:"contract"`
	}
	var listed []manifestJourney
	for _, j := range journeys {
		phases := j.Phases
		if phases == nil {
			phases = []string{}
		}
		listed = append(listed, manifestJourney{Phases: phases, Name: j.Name, Lane: j.Lane, Contract: "fixture"})
		file := j.File
		if file == "" {
			file = "journeys_test.go"
		}
		put("testkit/"+file, j.Body)
	}
	raw, err := json.Marshal(map[string]any{"schema": "rustright.testkit.manifest/1", "journeys": listed})
	if err != nil {
		t.Fatal(err)
	}
	put("testkit/manifest.json", string(raw))
	put("testkit/ACCEPTANCE-MAP.json", string(ssot2NativeAAcceptanceMap(t)))
	b.gitIn(repo, "init", "-q")
	for k, v := range map[string]string{"user.email": "e2e@orthic.local", "user.name": "E2E", "core.autocrlf": "false", "commit.gpgsign": "false"} {
		b.gitIn(repo, "config", k, v)
	}
	b.gitIn(repo, "add", "-A")
	b.gitIn(repo, "commit", "-qm", "fixture")
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(b.tmp, "results")
	c := exec.Command(bin, "-repo", repo, "-lanes", "process", "-out", out, "-cache", filepath.Join(b.tmp, "qcache"), "-go", goBin, "-parallel", "1", "-timeout", "5m")
	c.Dir = b.tmp
	c.Env = b.envList()
	text, runErr := c.CombinedOutput()
	code := 0
	if runErr != nil {
		ee, ok := runErr.(*exec.ExitError)
		if !ok {
			t.Fatalf("run qualify: %v", runErr)
		}
		code = ee.ExitCode()
	}
	runs, _ := filepath.Glob(filepath.Join(out, "run-*", "summary.json"))
	if len(runs) != 1 {
		t.Fatalf("the qualifier left %d summaries (exit %d):\n%s", len(runs), code, text)
	}
	body, err := os.ReadFile(runs[0])
	if err != nil {
		t.Fatal(err)
	}
	var summary map[string]any
	if err := json.Unmarshal(body, &summary); err != nil {
		t.Fatal(err)
	}
	return code, string(text), summary
}

func ssot2NativeAProblems(summary map[string]any) string {
	list, _ := summary["problems"].([]any)
	var parts []string
	for _, p := range list {
		parts = append(parts, fmt.Sprint(p))
	}
	return strings.Join(parts, " | ")
}

// ssot2NativeAJourneyFile is a testkit test file with the given Test functions.
func ssot2NativeAJourneyFile(constraint string, funcs ...string) string {
	head := ""
	if constraint != "" {
		head = "//go:build " + constraint + "\n\n"
	}
	return head + "package fixturekit\n\nimport \"testing\"\n\n" + strings.Join(funcs, "\n")
}

const ssot2NativeAPassing = "func TestRanHere(t *testing.T) {\n\tt.Log(\"ran\")\n}\n"

// L48: a required journey that has no test on this platform (counted zero), or that skips, or whose phase never
// ran, cannot make the qualification pass.
func TestL48AJourneyWithNoTestOnThisPlatformCannotSatisfyARequiredCase(t *testing.T) {
	good := []ssot2NativeAJourney{{Name: "TestRanHere", Lane: "process", Body: ssot2NativeAJourneyFile("", ssot2NativeAPassing)}}
	// good control: the same fixture with a journey that really runs is accepted, and the summary counts it passed
	code, text, summary := ssot2NativeAQualifyFixture(t, good)
	journeys, _ := summary["journey_counts"].(map[string]any)
	if code != 0 || summary["status"] != "partial_pass" || journeys["passed"] != float64(1) || journeys["skipped"] != float64(0) {
		t.Fatalf("the good fixture: exit %d status %v journeys %v problems %s\n%s", code, summary["status"], journeys, ssot2NativeAProblems(summary), text)
	}
	// defect arm 1: a journey whose only test belongs to another system, so this platform counts zero tests for it
	other := "windows"
	if runtime.GOOS == "windows" {
		other = "!windows"
	}
	zero := append([]ssot2NativeAJourney{}, good...)
	zero = append(zero, ssot2NativeAJourney{Name: "TestOnlyTheOtherSystem", Lane: "process", File: "other_test.go",
		Body: ssot2NativeAJourneyFile(other, "func TestOnlyTheOtherSystem(t *testing.T) {\n\tt.Log(\"ran\")\n}\n")})
	code, text, summary = ssot2NativeAQualifyFixture(t, zero)
	if code != 1 || summary["status"] != "failed" || !strings.Contains(ssot2NativeAProblems(summary), "journey produced no final outcome: TestOnlyTheOtherSystem") {
		t.Fatalf("a journey with no test here: exit %d status %v problems %s\n%s", code, summary["status"], ssot2NativeAProblems(summary), text)
	}
	// defect arm 2: a required journey that skips
	skipping := append([]ssot2NativeAJourney{}, good...)
	skipping = append(skipping, ssot2NativeAJourney{Name: "TestSkipsHere", Lane: "process", File: "skips_test.go",
		Body: ssot2NativeAJourneyFile("", "func TestSkipsHere(t *testing.T) {\n\tt.Sk"+"ip(\"not on this platform\")\n}\n")})
	code, text, summary = ssot2NativeAQualifyFixture(t, skipping)
	if code != 1 || summary["status"] != "failed" || !strings.Contains(ssot2NativeAProblems(summary), "required case skipped: TestSkipsHere") {
		t.Fatalf("a skipping journey: exit %d status %v problems %s\n%s", code, summary["status"], ssot2NativeAProblems(summary), text)
	}
	// defect arm 3: a declared phase of a selected journey that never ran
	phase := append([]ssot2NativeAJourney{}, good...)
	phase = append(phase, ssot2NativeAJourney{Name: "TestPhaseNeverRuns", Lane: "process", Phases: []string{"native-only"}, File: "phase_test.go",
		Body: ssot2NativeAJourneyFile("", "func TestPhaseNeverRuns(t *testing.T) {\n\tt.Log(\"no phase ran\")\n}\n")})
	code, text, summary = ssot2NativeAQualifyFixture(t, phase)
	if code != 1 || summary["status"] != "failed" || !strings.Contains(ssot2NativeAProblems(summary), "selected subcase produced no final outcome: TestPhaseNeverRuns/native-only") {
		t.Fatalf("a phase that never ran: exit %d status %v problems %s\n%s", code, summary["status"], ssot2NativeAProblems(summary), text)
	}
}

// ssot2NativeAToolOutput is what a tool says when it is run directly, outside the gate.
func ssot2NativeAToolOutput(t *testing.T, name string, args ...string) string {
	t.Helper()
	raw, err := exec.Command(name, args...).Output()
	if err != nil {
		t.Fatalf("%s %v: %v", name, args, err)
	}
	return strings.ReplaceAll(strings.TrimSpace(string(raw)), "\r\n", "\n")
}

// L59: the gate on this host builds for this host's own native target with this host's own tools, and the process
// evidence says so: the step's log keeps the tool versions the step saw (equal to the ones the person gets by asking
// the tools directly), and the program the gate built is for this operating system and processor.
func TestL59TheHostBuildsForItsOwnTargetWithItsOwnToolVersionsAndSaysSo(t *testing.T) {
	s := newStandinBox(t)
	rustc := ssot2NativeAToolOutput(t, "rustc", "-vV")
	triple := ""
	for _, line := range strings.Split(rustc, "\n") {
		if strings.HasPrefix(line, "host:") {
			triple = strings.TrimSpace(strings.TrimPrefix(line, "host:"))
		}
	}
	wantOS := map[string]string{"linux": "linux", "darwin": "macos", "windows": "windows"}[runtime.GOOS]
	wantArch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
	if triple == "" || wantOS == "" || wantArch == "" || !strings.HasPrefix(triple, wantArch+"-") {
		t.Fatalf("the host %s/%s and its Rust triple %q do not agree", runtime.GOOS, runtime.GOARCH, triple)
	}
	s.write("app/src/main.rs", "fn main() {\n    println!(\"{} {}\", std::env::consts::OS, std::env::consts::ARCH);\n}\n")
	s.ws()["build"] = []any{
		stepCmd("run", "rustc", "-vV"),
		stepCmd("run", "cargo", "--version"),
		"cargo build --workspace --locked --release --target " + triple,
	}
	s.recommit("a native build with its tool versions")
	s.startServices()
	result := s.build(t)
	read := func(name string) string {
		raw, err := os.ReadFile(stepNamed(result, name)["log"].(string))
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(raw), "\r\n", "\n")
	}
	// the tool versions the steps saw are the ones the host's own tools give
	if log := read("build:1"); !strings.Contains(log, rustc) || !strings.Contains(log, "host: "+triple) {
		t.Fatalf("the step's rustc is not the host's:\n%s\nwant\n%s", log, rustc)
	}
	if log := read("build:2"); !strings.Contains(log, ssot2NativeAToolOutput(t, "cargo", "--version")) {
		t.Fatalf("the step's cargo is not the host's:\n%s", log)
	}
	// the program is for this host's operating system and processor, in the native target's folder
	exe := filepath.Join(result["target"].(string), triple, "release", "app"+exeExt)
	if !exists(exe) {
		t.Fatalf("no program for %s at %s", triple, exe)
	}
	said, err := exec.Command(exe).Output()
	if want := wantOS + " " + wantArch; err != nil || strings.TrimSpace(string(said)) != want {
		t.Fatalf("the built program says %q (%v), want %q", said, err, want)
	}
}
