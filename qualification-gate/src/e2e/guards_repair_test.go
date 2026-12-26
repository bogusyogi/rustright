package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// P037 (guard, 26 December 2026): a Go step uses the Go cache its caller names, and is built with -trimpath. The test's own file
// compares the cache and the flags it sees with the ones the caller set. Break that turns it red: broker.go:422, `if value := os.Getenv(key); value != "" {`
// becomes `if value := os.Getenv(key); value != "" && false {`, so the caller's cache is not used.
func TestP037GoCacheIsTheCallersOne(t *testing.T) {
	version := goToolchain(t)
	j := newJourney(t)
	j.placed = true
	want := filepath.Join(j.tmp, "caller-cache")
	j.env["GOCACHE"] = want
	name := "example.org/" + filepath.Base(j.tmp)
	j.step("a Go step uses the cache its caller names, and is built with -trimpath", func(t *testing.T) {
		j.write("go.mod", "module "+name+"\n\ngo "+strings.TrimPrefix(version, "go")+"\n")
		j.write("main.go", "package main\n\nfunc main() {}\n")
		j.write("main_test.go", "package main\n\nimport (\n\t\"os\"\n\t\"strings\"\n\t\"testing\"\n)\n\n"+
			"func TestCacheAndFlags(t *testing.T) {\n\tif got := os.Getenv(\"GOCACHE\"); got != "+fmt.Sprintf("%q", want)+" {\n\t\tt.Fatalf(\"GOCACHE is %q\", got)\n\t}\n"+
			"\tif !strings.Contains(os.Getenv(\"GOFLAGS\"), \"-trimpath\") {\n\t\tt.Fatalf(\"GOFLAGS is %q\", os.Getenv(\"GOFLAGS\"))\n\t}\n}\n")
		j.plan(planOf(nil, map[string]any{"id": "tool", "dir": ".", "kind": "go", "toolchain": version, "reads": []string{"go.mod", "main.go", "main_test.go"}}))
		j.commit("a Go module")
		j.say(0, "build", "--workspace", "tool")
	})
}

// P128 (guard, 26 December 2026): inspecting the steps twice gives the same bytes, with no GATE_HOME set. Break that turns it red:
// cli.go:633, `printJSON(M{"commit": sha, ...` becomes `printJSON(M{"printed_at": now(), "commit": sha, ...`.
func TestP128InspectGivesTheSameOutputTwice(t *testing.T) {
	j := newJourney(t)
	j.step("preflight --dry-run prints the same bytes twice, with no gate home", func(t *testing.T) {
		j.clear()
		j.plan(planOf(nil, space("ws", map[string]any{"b": []string{j.note("b")}, "build": []string{j.note("build")}})))
		j.commit("two steps")
		var env []string
		for _, kv := range j.envList() {
			if !strings.HasPrefix(kv, "GATE_HOME=") {
				env = append(env, kv)
			}
		}
		run := func() []byte {
			c := exec.Command(gateBin, "preflight", "--dry-run")
			c.Dir, c.Env = j.repo, env
			out, err := c.Output()
			if err != nil {
				t.Fatalf("preflight --dry-run: %v\n%s", err, out)
			}
			return out
		}
		first, second := run(), run()
		if string(first) != string(second) || len(first) == 0 {
			t.Errorf("two runs print different output:\n%s\n---\n%s", first, second)
		}
	})
}

// P137 (guard, 26 December 2026): a copy of the installed gate, moved to another folder, reuses the standard check's pass for the same
// commit: the gate's own part of the fingerprint is its bytes, not its place. Break that turns it red: classa.go:480, `return fileDigest(exe)`
// becomes `return sha256Hex([]byte(exe + fileDigest(exe)))`, so a moved copy has another fingerprint and its standard check runs again.
func TestP137MovedGateKeepsItsStandardPass(t *testing.T) {
	j := newJourney(t)
	j.step("a moved copy of the installed gate asks the same commit and reuses the standard check's pass", func(t *testing.T) {
		j.clear()
		j.write("src.txt", "x\n")
		j.plan(planOf(nil, space("ws", map[string]any{"b": []string{j.note("b")}})))
		j.commit("a commit")
		// A preflight row reports a cached check as "pass" with "cached": true (stages.go:153-160): the flag is what is read here.
		first := checkRows(j.ask(0, "preflight", "--workspace", "ws"))["standard"]
		if first == nil || first["status"] != "pass" || first["cached"] == true {
			t.Fatalf("the first preflight's standard check is %v, want a pass that was run", first)
		}
		if again := checkRows(j.ask(0, "preflight", "--workspace", "ws"))["standard"]; again == nil || again["cached"] != true {
			t.Fatalf("the same gate asked again did not reuse the standard check's pass: %v", again)
		}
		raw, err := os.ReadFile(gateBin)
		if err != nil {
			t.Fatal(err)
		}
		moved := filepath.Join(j.tmp, "moved", "gate"+exeExt)
		if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(moved, raw, 0o755); err != nil {
			t.Fatal(err)
		}
		c := exec.Command(moved, "preflight", "--workspace", "ws", "--json")
		c.Dir, c.Env = j.repo, j.envList()
		out, _ := c.Output()
		var doc map[string]any
		if err := json.Unmarshal(out, &doc); err != nil {
			t.Fatalf("the moved gate printed no preflight: %v\n%s", err, out)
		}
		if cached := checkRows(doc)["standard"]["cached"]; cached != true {
			t.Errorf("the moved gate ran the standard check again: cached=%v (its output: %s)", cached, out)
		}
	})
}

// P142 (guard, 26 December 2026): a setup step keys on what it declares. A change to a declared read reruns it; a change to a file it does not
// declare does not. A setup with no reads declared keys on the whole repository (reads "."), so any change reruns it. Break that turns it red:
// setup.go:102, `objectIDs(repo, sha, step.Reads)` becomes `objectIDs(repo, sha, nil)`, so a declared read no longer reruns the setup.
func TestP142SetupRerunsForItsDeclaredReads(t *testing.T) {
	j := newJourney(t)
	j.step("a setup step reruns for its declared reads only, and for any file when it declares none", func(t *testing.T) {
		j.clear()
		j.write("lock.txt", "1\n")
		j.write("src.txt", "a\n")
		j.write(".gitignore", "dep-installed.txt\n")
		setup := makes(stepCmd("setup", j.ledger, "dep", "src.txt"), "dep-installed.txt")
		setup["reads"] = []string{"lock.txt"}
		j.plan(planOf(nil, space("ws", map[string]any{"setup": []any{setup}, "b": []string{j.note("built")}})))
		j.commit("the lock and the source")
		j.say(0, "build", "--workspace", "ws")
		j.write("src.txt", "b\n")
		j.commit("source only")
		j.say(0, "build", "--workspace", "ws")
		if got := j.noted(); got != "dep,built,built" {
			t.Errorf("a change to a file the setup does not declare reran it: %s", got)
		}
		j.write("lock.txt", "2\n")
		j.commit("the declared lock")
		j.say(0, "build", "--workspace", "ws")
		if got := j.noted(); !strings.HasPrefix(got, "dep,built,built,dep") {
			t.Errorf("a change to the declared lock did not rerun the setup: %s", got)
		}
	})
	j.step("a setup with no reads declared reruns for a change to any file", func(t *testing.T) {
		j.clear()
		j.write("src.txt", "a\n")
		j.write(".gitignore", "dep-installed.txt\n")
		setup := makes(stepCmd("setup", j.ledger, "dep", "src.txt"), "dep-installed.txt")
		j.plan(planOf(nil, space("ws", map[string]any{"setup": []any{setup}, "b": []string{j.note("built")}})))
		j.commit("the source")
		j.say(0, "build", "--workspace", "ws")
		j.write("src.txt", "b\n")
		j.commit("the source again")
		j.say(0, "build", "--workspace", "ws")
		if got := j.noted(); got != "dep,built,dep,built" {
			t.Errorf("a setup with no reads declared did not rerun for a changed file: %s", got)
		}
	})
}

// P155 (guard, 26 December 2026): a one_pass workspace's step has its own key, so turning one_pass on reruns it. Break that turns it red:
// pipeline.go:108 and :133, `keyedCmd(step.Cmd, ws.OnePass)` becomes `keyedCmd(step.Cmd, false)`, so the key ignores the flag.
func TestP155OnePassKeyRerunsTheStep(t *testing.T) {
	j := newJourney(t)
	j.step("turning one_pass on reruns the step", func(t *testing.T) {
		requireCargo(t)
		j.clear()
		writeThreeCrates(j)
		plan := func(onePass bool) {
			j.plan(planOf(nil, space("app", map[string]any{"kind": "cargo", "one_pass": onePass,
				"reads": []string{"core", "mid", "top", "Cargo.toml", "Cargo.lock"},
				"b":     []string{clippyLint},
				"build": []map[string]any{makes("cargo build --release --locked --offline", "release/libjrn_top.rlib")},
			})))
		}
		plan(false)
		j.commit("one_pass off")
		j.say(0, "build", "--workspace", "app")
		plan(true)
		j.commit("one_pass on")
		said := j.say(0, "build", "--workspace", "app")
		if !regexp.MustCompile(`(?m)^\s*pass\s+b:1\b`).MatchString(said) {
			t.Errorf("the clippy step did not run again when one_pass changed:\n%s", said)
		}
	})
}
