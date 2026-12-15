package e2e_test

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Round 2 of the compile batch of the failure register (SSOT): the clauses the first round could not observe.
// Helpers are named ssot2Compile*; the first round's helpers (ssotCompile*) are used as they are.

// ssot2CompileUnpack extracts a .crate (a gzip-compressed tar) into dest and returns the folder it made.
func ssot2CompileUnpack(t *testing.T, crate, dest string) string {
	t.Helper()
	f, err := os.Open(crate)
	if err != nil {
		t.Fatalf("the package step left no archive: %v", err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	root := ""
	for {
		head, err := tr.Next()
		if err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if head.Typeflag != tar.TypeReg {
			continue
		}
		target := filepath.Join(dest, filepath.FromSlash(head.Name))
		if root == "" {
			root = filepath.Join(dest, strings.SplitN(head.Name, "/", 2)[0])
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		out, err := os.Create(target)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(out, tr); err != nil {
			t.Fatal(err)
		}
		out.Close()
	}
	if root == "" {
		t.Fatalf("%s holds no files", crate)
	}
	return root
}

// L131 (SSOT 18975, round 2): the first round showed that verification in Cargo's own profile (debug) is refused,
// because `cargo package` has no --release. What is left is the case the register's required observation is
// about: a verification compile in the RELEASE profile, of the package as Cargo unpacks it, which is the same
// profile at another source path. The package is really made (`cargo package --no-verify`), unpacked into the
// commit under another folder, and built in release by a workspace of its own. Only the unit whose identity
// differs (the package's own, another source path) is compiled again; the registry crate it uses, the same unit
// as the build's, is not; and asking again compiles nothing.
func TestL131AReleaseProfileVerificationOfTheUnpackedPackageCompilesOnlyItsOwnUnit(t *testing.T) {
	ssotCompileNeedsCargo(t)
	b := registryRepo(t, [2]string{"one", "vend_a"})
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "one", "dir": "one", "reads": []string{"one", ".cargo"},
			"b":       []string{"cargo build --locked --offline --release"},
			"package": []string{"cargo package --locked --offline --allow-dirty --no-verify"}}},
	})
	b.commit("a build and a package step")
	b.startServices()
	_, reply := b.runJSON("package")
	code, results := b.waitJobs(reply)
	if code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("build then package --no-verify: %d %v", code, results)
	}
	vendBuilt := len(unitsOf(b, "vend_a"))
	oneBuilt := len(unitsOf(b, "one"))
	if vendBuilt == 0 || oneBuilt != 1 {
		t.Fatalf("after the build there must be compiled units of vend_a and one unit of one, found %d and %d", vendBuilt, oneBuilt)
	}

	// The verification: the package Cargo made, unpacked at another path of the commit, built in release.
	crate := filepath.Join(results[0]["target"].(string), "package", "one-0.1.0.crate")
	unpacked := ssot2CompileUnpack(t, crate, filepath.Join(b.repo, "verify"))
	if filepath.Base(unpacked) != "one-0.1.0" {
		t.Fatalf("the unpacked package is in %s", unpacked)
	}
	rel, _ := filepath.Rel(b.repo, unpacked)
	rel = filepath.ToSlash(rel)
	b.write(rel+"/.cargo/config.toml", ssot2CompileRead(t, filepath.Join(b.repo, ".cargo", "config.toml"))) // the registry, as the repository has it
	cargoIn(b, unpacked, "generate-lockfile", "--offline")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{
			{"id": "one", "dir": "one", "reads": []string{"one", ".cargo"}, "b": []string{"cargo build --locked --offline --release"}},
			{"id": "verify", "dir": rel, "reads": []string{rel}, "b": []string{"cargo build --locked --offline --release"}},
		},
	})
	b.commit("the unpacked package")
	b.stopServices()
	b.startServices()

	// Equal inputs (the same package identity, one@0.1.0, in the same release profile) from a second source path
	// are the duplicate: refused by name before anything is compiled, and no second set of units is made.
	_, reply = b.runJSON("b", "--workspace", "verify")
	code, results = b.waitJobs(reply)
	identity := stepNamed(results[0], "identity")
	if code != 1 || results[0]["status"] != "fail" || identity == nil || identity["status"] != "fail" ||
		!strings.Contains(fmt.Sprint(identity["tail"]), "local-identity: one@0.1.0 at . is built from ") ||
		!strings.Contains(fmt.Sprint(identity["tail"]), "Cargo would give both the same units in the shared build folder. Rename or version one of them") {
		t.Fatalf("the verification of the same package identity from another path: %d %v", code, results)
	}
	if build := stepNamed(results[0], "b:1"); build == nil || build["status"] != "not-run" {
		t.Fatalf("the refused verification compiled: %v", results[0]["steps"])
	}
	if len(unitsOf(b, "vend_a")) != vendBuilt || len(unitsOf(b, "one")) != oneBuilt {
		t.Fatalf("the refused verification left units behind: vend_a %d (was %d), one %d (was %d)", len(unitsOf(b, "vend_a")), vendBuilt, len(unitsOf(b, "one")), oneBuilt)
	}

	// Different inputs (a version of its own) are not the duplicate: only that unit is compiled, the registry crate
	// the build already compiled is not compiled again.
	manifest := filepath.Join(unpacked, "Cargo.toml")
	b.write(rel+"/Cargo.toml", strings.Replace(ssot2CompileRead(t, manifest), `version = "0.1.0"`, `version = "0.1.1"`, 1))
	if err := os.Remove(filepath.Join(unpacked, "Cargo.lock")); err != nil {
		t.Fatal(err)
	}
	cargoIn(b, unpacked, "generate-lockfile", "--offline")
	b.commit("the unpacked package under a version of its own")
	b.stopServices()
	b.startServices()
	_, reply = b.runJSON("b", "--workspace", "verify")
	code, results = b.waitJobs(reply)
	if code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("the verification build of a unit of its own: %d %v", code, results)
	}
	if got := compiledIn(t, results[0]); ssotCompileList(got) != "[one]" {
		t.Fatalf("the verification compiled %v: only the package's own unit may be compiled", got)
	}
	if n := len(unitsOf(b, "vend_a")); n != vendBuilt {
		t.Fatalf("the verification added units of vend_a (the same registry crate, the same profile): %d then %d", vendBuilt, n)
	}
	// The same requests again compile nothing: each is answered from what is stored.
	for _, ws := range []string{"verify", "one"} {
		_, again := b.runJSON("b", "--workspace", ws)
		if again["status"] != "pass" || len(again["jobs"].([]any)) != 0 {
			t.Fatalf("asking again for %s: %v", ws, again)
		}
	}
}

func ssot2CompileRead(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// ssot2CompileBuilt asks for the dev plan of ssotCompilePlans and returns the reply, the job's result (nil when
// the gate answered from what it had stored) and what Cargo compiled for it.
func ssot2CompileBuilt(t *testing.T, b *envBox) (map[string]any, map[string]any, []string) {
	t.Helper()
	_, reply := b.runJSON("b", "--workspace", "dev")
	jobs, _ := reply["jobs"].([]any)
	if len(jobs) == 0 {
		return reply, nil, nil
	}
	code, results := b.waitJobs(reply)
	if code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("building dev: %d %v", code, results)
	}
	return reply, results[0], compiledIn(t, results[0])
}

// L95 (SSOT 9328), control 1: cache-rule fixes were taken back within the hour. The rule that must hold, as its
// own test, is that an input that did not change is reused: the same commit again, and a new commit that changes
// only a file the plan does not read, are answered with nothing to run and Cargo compiles nothing. The first
// build proves the work was real (core_lib and app were compiled, the program exists).
func TestL95UnchangedInputsAreReusedByARealCargoBuild(t *testing.T) {
	b := ssotCompilePlans(t)
	_, first, compiled := ssot2CompileBuilt(t, b)
	if first == nil || sorted(compiled) != "[app core_lib]" {
		t.Fatalf("the first build compiled %v (result %v)", compiled, first)
	}
	if _, err := os.Stat(filepath.Join(first["target"].(string), "release", "app"+exeExt)); err != nil {
		t.Fatalf("the first build made no program: %v", err)
	}
	reply, again, _ := ssot2CompileBuilt(t, b)
	if again != nil || reply["status"] != "pass" {
		t.Fatalf("the same commit again was not answered from what is stored: %v", reply)
	}
	b.write("docs/note.txt", "a file no plan reads\n")
	b.commit("a file the plan does not read")
	reply, again, _ = ssot2CompileBuilt(t, b)
	if again != nil || reply["status"] != "pass" {
		t.Fatalf("a new commit that changed only an unread file ran the build again: %v", reply)
	}
}

// L95 (SSOT 9328), control 2: the other rule, held separately, is that a changed input invalidates what it
// reaches and says so: an edit to core_lib's source runs the build again, compiles core_lib and app (the unit that
// uses it) and the run says which input changed; asking again is a reuse again.
func TestL95AChangedInputInvalidatesExactlyWhatItReachesInARealCargoBuild(t *testing.T) {
	b := ssotCompilePlans(t)
	if _, first, compiled := ssot2CompileBuilt(t, b); first == nil || sorted(compiled) != "[app core_lib]" {
		t.Fatalf("the first build compiled %v", compiled)
	}
	b.write("core/src/lib.rs", "pub fn two() -> u32 {\n    2 + 0\n}\n")
	b.commit("core_lib changed")
	reply, second, compiled := ssot2CompileBuilt(t, b)
	if second == nil || sorted(compiled) != "[app core_lib]" {
		t.Fatalf("the edit to core_lib compiled %v (reply %v)", compiled, reply)
	}
	why := fmt.Sprint(stepNamed(second, "b:1")["why"])
	if !strings.HasPrefix(why, "changed: ") {
		t.Fatalf("the rerun does not say which input changed: %q", why)
	}
	if reply, again, _ := ssot2CompileBuilt(t, b); again != nil || reply["status"] != "pass" {
		t.Fatalf("the rebuilt commit is not reused: %v", reply)
	}
}

// ssot2CompileThirtyTwo is one Cargo workspace of a shared crate and thirty-two one-crate members (c00 to c31, each
// using the shared crate) whose step list has one gate workspace per member: thirty-two one-crate requests of one
// repository, as CodeRight's third run asked. Each builds its own member only.
func ssot2CompileThirtyTwo(t *testing.T, firstStep func(b *envBox) string) *envBox {
	t.Helper()
	ssotCompileNeedsCargo(t)
	b := newBox(t)
	members := []string{`"shared"`}
	var workspaces []map[string]any
	reads := []string{"shared", "Cargo.toml", "Cargo.lock"}
	b.write("shared/Cargo.toml", "[package]\nname = \"shared\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("shared/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	for i := 0; i < 32; i++ {
		name := fmt.Sprintf("c%02d", i)
		members = append(members, `"`+name+`"`)
		b.write(name+"/Cargo.toml", "[package]\nname = \""+name+"\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nshared = { path = \"../shared\" }\n")
		b.write(name+"/src/lib.rs", "pub fn f() -> u32 {\n    shared::one() + "+fmt.Sprint(i)+"\n}\n")
		build := "cargo build --locked --offline --release -p " + name
		if i == 0 && firstStep != nil {
			build = firstStep(b)
		}
		workspaces = append(workspaces, map[string]any{"id": "w" + name[1:], "dir": ".", "reads": append([]string{name}, reads...), "b": []string{build}})
	}
	b.write("Cargo.toml", "[workspace]\nmembers = ["+strings.Join(members, ", ")+"]\nresolver = \"2\"\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}}, "workspaces": workspaces})
	b.commit("thirty-two one-crate plans of one repository")
	b.startServices()
	return b
}

// L67 (SSOT 9173), at the scale of the incident: the broker took the thirty-two compile jobs of one repository one
// after another and each did the work of the whole repository, so the run took two hours and the queue's deadline cut
// twenty-nine of them. Thirty-two one-crate jobs asked together, with the same time a request is given, all pass
// and none is cut by the deadline; the crate they share is compiled once across all of them and each member once;
// and no two compile at the same time (the machine's one compile owner).
func TestL67ThirtyTwoOneCrateJobsOfARepositoryAllFinishInsideTheirTimeAndCompileEachUnitOnce(t *testing.T) {
	b := ssot2CompileThirtyTwo(t, nil)
	code, reply := b.runJSON("b", "--timeout", "600")
	if code != 0 || reply["status"] != "queued" || len(jobIDs(reply)) != 32 {
		t.Fatalf("the request of thirty-two jobs: %d %v", code, reply)
	}
	code, results := b.waitJobs(reply)
	if code != 0 || len(results) != 32 {
		t.Fatalf("waiting for the thirty-two jobs: %d, %d results", code, len(results))
	}
	total := map[string]int{}
	for _, result := range results {
		if result["status"] != "pass" {
			t.Fatalf("%v did not pass: %v (reason %v)", result["workspace"], result["status"], result["reason"])
		}
		for crate, n := range ssotCompileCompiledByJob(t, result) {
			total[crate] += n
		}
	}
	if len(total) != 33 || total["shared"] != 1 {
		t.Fatalf("across the thirty-two jobs Cargo compiled %v: the shared crate must be compiled once and each of the 32 members once", total)
	}
	for crate, n := range total {
		if n != 1 {
			t.Fatalf("%s was compiled %d times across the thirty-two jobs", crate, n)
		}
	}
	inLane := func(result map[string]any) float64 {
		var seconds float64
		for _, raw := range result["steps"].([]any) {
			if step := raw.(map[string]any); !strings.HasPrefix(fmt.Sprint(step["name"]), "test:") {
				s, _ := step["seconds"].(float64)
				seconds += s
			}
		}
		return seconds
	}
	for _, first := range results {
		for _, next := range results {
			from, then := first["started"].(float64), next["started"].(float64)
			if from < then && then < from+inLane(first) {
				t.Fatalf("two jobs compiled at the same time: %v started at %v and compiled for %vs, and %v started at %v",
					first["workspace"], from, inLane(first), next["workspace"], then)
			}
		}
	}
}

// L67, the deadline itself: the 60 minutes (G16) any request may take is accounted when the request is made, not
// found out two hours later. One request of thirty-two jobs whose steps the machine has seen take 100 s each (3,200 s)
// is queued, and every job passes; the same request with 120 s each (3,840 s) is refused whole, naming why, with
// nothing queued, instead of being queued and cut by the deadline, as twenty-nine of CodeRight's were.
func TestL67AThirtyTwoJobRequestThatCannotFitTheHourIsRefusedWholeAndOneThatFitsRuns(t *testing.T) {
	fits := ssot2CompileThirtyTwo(t, nil)
	fits.timed("b", 100)
	code, reply := fits.runJSON("b")
	if code != 0 || reply["status"] != "queued" || len(jobIDs(reply)) != 32 {
		t.Fatalf("thirty-two jobs of 100 s each (3,200 s): %d %v", code, reply)
	}
	code, results := fits.waitJobs(reply)
	if code != 0 || len(results) != 32 {
		t.Fatalf("the accepted request: %d, %d results", code, len(results))
	}
	for _, result := range results {
		if result["status"] != "pass" {
			t.Fatalf("an accepted job was cut or failed: %v %v", result["workspace"], result["reason"])
		}
	}

	over := ssot2CompileThirtyTwo(t, nil)
	over.timed("b", 120)
	code, reply = over.runJSON("b")
	if code == 0 || reply["status"] != "refused" || !strings.Contains(fmt.Sprint(reply["error"]), "over-60m: this request is estimated at") ||
		!strings.Contains(fmt.Sprint(reply["error"]), "over the 3600 s any request may take (G16); nothing was queued") {
		t.Fatalf("thirty-two jobs of 120 s each (3,840 s): %d %v", code, reply)
	}
	if left := ssotLifecycleGlob(filepath.Join(over.home, "queue", "*.json")); len(left) != 0 {
		t.Fatalf("the refused request left jobs in the queue: %v", left)
	}
}

// ssot2CompileOldGate builds the gate as it was before a change of its cache keys: a copy of the product source
// (no tests, no tools) with the one change the key change was, built into a program of its own. A store made by
// that program is a store made under an older schema, which the current program has never seen.
func ssot2CompileOldGate(t *testing.T, name string, changes [][2]string) string {
	t.Helper()
	srcDir, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	copyDir := t.TempDir()
	err = filepath.Walk(srcDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(srcDir, path)
		top := strings.SplitN(filepath.ToSlash(rel), "/", 2)[0]
		if info.IsDir() {
			if top == "e2e" || top == "selfcheck" || top == "lab" || top == "bench" || top == "testdata" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(copyDir, rel), 0o755)
		}
		if !strings.HasSuffix(path, ".go") && filepath.Base(path) != "go.mod" || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(copyDir, rel), raw, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(copyDir, "cache.go")
	text, err := os.ReadFile(cache)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.ReplaceAll(string(text), "\r\n", "\n") // a checkout with Windows line ends
	for _, c := range changes {
		if !strings.Contains(changed, c[0]) {
			t.Fatalf("cache.go no longer has %q: the old key scheme %s cannot be made from it", c[0], name)
		}
		changed = strings.Replace(changed, c[0], c[1], 1)
	}
	if err := os.WriteFile(cache, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "gate-old-"+name+exeExt)
	c := exec.Command("go", "build", "-trimpath", "-o", out, ".")
	c.Dir = copyDir
	c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
	if raw, err := c.CombinedOutput(); err != nil {
		t.Fatalf("building the gate of the old key scheme %s: %v\n%s", name, err, raw)
	}
	return out
}

// L94 (SSOT 9327), round 2: the key of the gate's cache changed three times in two days, and each change stopped runs
// one store at a time, the third after the fix for the second, because the carry-over of the old rows covered only
// Class A (the checks) and not Class B (the build steps). The gate has no carry-over to rely on: the rule is that a
// store written under an earlier key scheme is a safe miss, for the class whose key changed, whichever class that
// is. For each of three key changes (the checks' keys; the build steps' keys, the one the third stop was; both) a
// store is really made by a program of the old scheme, and the current gate, asked for the same commit, runs again
// exactly the rows whose keys no longer match (the ledger shows which ran), answers the others from the store,
// says why each rerun row ran, stops no request, and the store it leaves answers the same commit with nothing to run.
func TestL94AStoreMadeUnderAnyEarlierKeySchemeIsASafeMissForChecksAndStepsAlike(t *testing.T) {
	schemes := []struct {
		name                string
		changes             [][2]string
		checksRun, stepsRun bool
	}{
		{"the-checks-keys", [][2]string{{"\t\tschema = 5 //", "\t\tschema = 4 //"}}, true, false},
		{"the-build-steps-keys", [][2]string{{"const keySchema = 3\n", "const keySchema = 1\n"}}, false, true},
		{"every-key", [][2]string{{"Schema int         `json:\"schema\"`", "Schema int         `json:\"keyScheme\"`"}}, true, true},
	}
	checks, steps := []string{"ws1-clean", "ws2-clean", "docs"}, []string{"ws1-b", "ws2-b"}
	for _, scheme := range schemes {
		old := ssot2CompileOldGate(t, scheme.name, scheme.changes)
		b := newBox(t)
		seedToyRepo(b)
		b.bin = old
		b.startServices()
		_, reply := b.runJSON("b")
		if code, results := b.waitJobs(reply); reply["status"] != "queued" || code != 0 || len(results) != 2 {
			t.Fatalf("%s: the old gate's first request: %v %v", scheme.name, reply, results)
		}
		// Good control: the old store is a real, usable store for the program that made it.
		if _, again := b.runJSON("b"); again["status"] != "pass" || len(again["jobs"].([]any)) != 0 {
			t.Fatalf("%s: the old gate does not answer its own store: %v", scheme.name, again)
		}

		// The current gate, on the old store.
		b.stopServices()
		b.bin = gateBin
		b.startServices()
		emptied(b)
		code, reply := b.runJSON("b")
		rows, counts := classA(reply)
		wantRan := map[bool]float64{true: 3, false: 0}[scheme.checksRun]
		wantStatus, wantJobs := "pass", 0
		if scheme.stepsRun {
			wantStatus, wantJobs = "queued", 2
		}
		if code != 0 || reply["status"] != wantStatus || len(reply["jobs"].([]any)) != wantJobs || len(rows) != 3 || counts["ran"].(float64) != wantRan || counts["failed"].(float64) != 0 {
			t.Fatalf("%s: the old store was trusted where its keys do not match, or stopped the run: %d %v", scheme.name, code, reply)
		}
		whyChecks, whySteps := ssotCompileWhys(t, b, reply)
		if (len(whyChecks) != 0) != scheme.checksRun || (len(whySteps) != 0) != scheme.stepsRun {
			t.Fatalf("%s: rows that said why they ran: checks %v, steps %v", scheme.name, whyChecks, whySteps)
		}
		for _, why := range append(append([]string{}, whyChecks...), whySteps...) {
			if i := strings.Index(why, ": "); i < 0 || strings.TrimSpace(why[i+2:]) == "" {
				t.Fatalf("%s: a row that ran again does not say why: %q", scheme.name, why)
			}
		}
		for _, name := range checks {
			if got := ran(b, "check", name); (got == 1) != scheme.checksRun || got > 1 {
				t.Fatalf("%s: check %s ran %d times, want %v", scheme.name, name, got, scheme.checksRun)
			}
		}
		for _, name := range steps {
			if got := ran(b, "step", name); (got == 1) != scheme.stepsRun || got > 1 {
				t.Fatalf("%s: step %s ran %d times, want %v", scheme.name, name, got, scheme.stepsRun)
			}
		}
		if _, again := b.runJSON("b"); again["status"] != "pass" || len(again["jobs"].([]any)) != 0 {
			t.Fatalf("%s: the rebuilt store does not answer the same commit: %v", scheme.name, again)
		}
		b.stopServices()
	}
}

// L71 (SSOT 9177), round 2: the build-together path was wired only for RightKit's unit lists; an app's runs kept
// per-crate rows of their own and compiled again what the packages had compiled. RightKit's compileTogether is
// gone (bin/rightkit-gate.mjs is a door now); what replaced it is the step list `right-release steps` generates, one
// gate workspace per crate, for an app and for a package alike and in the same words, and the gate's one build
// folder. testdata/ssot2-compile/rk-steps-workspaces.json is that list as the real command printed it for this
// repository (the RightKit test gate-ssot-r2-compile-e2e.test.mjs runs the command and holds its output to the
// same words), less the host's --target. The gate takes it as it is: the app (crate-app) and the package that
// uses core_lib (crate-pack_b) and core_lib itself are asked together, and core_lib, which all three need, is
// compiled once, and each crate once, for the clippy and test rows of every plan.
func TestL71TheGeneratedPlansOfAnAppAndOfPackagesCompileTheCrateTheyShareOnce(t *testing.T) {
	compiled := func(b *envBox, extra ...string) map[string][]string {
		code, reply := b.runJSON("b", extra...)
		if code != 0 || reply["status"] != "queued" {
			t.Fatalf("the generated plans asked: %d %v", code, reply)
		}
		code, results := b.waitJobs(reply)
		if code != 0 {
			t.Fatalf("the generated plans: %d %v", code, results)
		}
		by := map[string][]string{}
		for _, result := range results {
			if result["status"] != "pass" {
				t.Fatalf("%v: %v %v", result["workspace"], result["status"], result["steps"])
			}
			var crates []string
			for crate, n := range ssotCompileCompiledByJob(t, result) {
				for i := 0; i < n; i++ {
					crates = append(crates, crate)
				}
			}
			by[fmt.Sprint(result["workspace"])] = crates
		}
		return by
	}
	// The plans asked together, on one machine: the app's and the package's own units are compiled once each, and
	// core_lib, the library both use, is compiled once for them (the plan of core_lib itself compiles its test
	// harness, which is another unit, and nothing else).
	together := ssot2CompileGenerated(t)
	by := compiled(together)
	if sorted(by["crate-app"]) != "[app core_lib]" || sorted(by["crate-pack_b"]) != "[pack_b]" || sorted(by["crate-core_lib"]) != "[core_lib]" {
		t.Fatalf("compiled by the generated plans of an app (crate-app), a package that uses core_lib (crate-pack_b) and core_lib itself: %v", by)
	}
	// Control: the same package's plan on a machine that has compiled nothing compiles core_lib too: what the
	// shared build folder saved is real, and what the test counts would show a plan that did not share it.
	alone := compiled(ssot2CompileGenerated(t), "--workspace", "crate-pack_b")
	if sorted(alone["crate-pack_b"]) != "[core_lib pack_b]" {
		t.Fatalf("the package's plan alone on a fresh machine compiled %v", alone)
	}
}

// ssot2CompileGenerated is the repository of the test above with its step list: what right-release printed for it.
func ssot2CompileGenerated(t *testing.T) *envBox {
	t.Helper()
	ssotCompileNeedsCargo(t)
	raw, err := os.ReadFile(filepath.Join("testdata", "ssot2-compile", "rk-steps-workspaces.json"))
	if err != nil {
		t.Fatal(err)
	}
	var workspaces []any
	if err := json.Unmarshal(raw, &workspaces); err != nil {
		t.Fatal(err)
	}
	b := newBox(t)
	b.write("Cargo.toml", "[workspace]\nmembers = [\"crates/*\"]\nresolver = \"2\"\n")
	b.write("crates/core_lib/Cargo.toml", "[package]\nname = \"core_lib\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	b.write("crates/core_lib/src/lib.rs", "pub fn two() -> u32 {\n    2\n}\n")
	b.write("crates/app/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ncore_lib = { path = \"../core_lib\" }\n")
	b.write("crates/app/src/main.rs", "fn main() {\n    print!(\"{}\", core_lib::two());\n}\n")
	b.write("crates/pack_b/Cargo.toml", "[package]\nname = \"pack_b\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ncore_lib = { path = \"../core_lib\" }\n")
	b.write("crates/pack_b/src/lib.rs", "pub fn three() -> u32 {\n    core_lib::two() + 1\n}\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}}, "workspaces": workspaces})
	b.commit("the step list as right-release generates it")
	b.startServices()
	return b
}
