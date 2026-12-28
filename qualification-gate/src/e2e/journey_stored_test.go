package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

// notStored is the steps of a workspace that `gate stored` names as not stored.
func notStored(doc map[string]any, ws string) string {
	raw, _ := json.Marshal(at(doc, "workspaces", ws, "not_stored"))
	return string(raw)
}

// What Gate keeps of a build, for which files it answers, and what makes it stop answering.
func TestJourneyWhatIsStored(t *testing.T) {
	j := newJourney(t)
	stored := func(t *testing.T, args ...string) (int, map[string]any) {
		t.Helper()
		return gateJSON(t, j.envBox, append([]string{"stored"}, args...)...)
	}
	build := func(to string, ids ...string) []string {
		args := []string{"build", "--to", to}
		for _, id := range ids {
			args = append(args, "--workspace", id)
		}
		return args
	}

	two := []any{makes(stepCmd("made", "a.txt", "A")+" && "+stepCmd("made", "b.txt", "B")+" && "+stepCmd("made", "a-old.txt", "stale"), "a.txt", "b.txt")}
	flagged := func(build []any) {
		j.plan(planOf(nil, map[string]any{"id": "app", "dir": ".", "reads": []string{"flag.txt"}, "build": build,
			"tests": []string{stepCmd("pass"), stepCmd("check", j.ledger, "tested", "flag.txt")}}))
	}
	var good, bad map[string]any

	j.step("checked, built and tested are told apart", func(t *testing.T) {
		j.clear()
		j.write("flag.txt", "good\n")
		flagged(two)
		j.ask(0, "preflight", "--workspace", "app")
		for _, to := range []string{"build", "compile"} {
			if code, doc := stored(t, "--to", to); code == 0 || doc["class_a"] != "pass" || doc["build_status"] != "missing" || doc["tests_status"] != "missing" {
				t.Errorf("files that were only checked, asked --to %s: %d %v", to, code, doc)
			}
		}
		good = j.ask(0, build("build", "app")...)
		if code, doc := stored(t, "--to", "compile"); code != 0 || doc["to"] != "build" || doc["build_status"] != "pass" || doc["tests_status"] != "pass" {
			t.Errorf("built and tested files, asked --to compile: %d %v", code, doc)
		}
	})

	j.step("an answer is for the files on disk and no others", func(t *testing.T) {
		if good == nil {
			t.Skip("nothing was built")
		}
		j.write("flag.txt", "BAD\n")
		if code, doc := stored(t, "--to", "build"); code == 0 || doc["tree"] == good["tree"] || doc["build_status"] != "missing" || at(doc, "workspaces", "app", "build_status") != "missing" || doc["build_digest"] != "" {
			t.Errorf("an older build answered for edited files: %d %v", code, doc)
		}
		bad = j.ask(1, build("build", "app")...)
		if code, doc := stored(t, "--to", "build"); code != 2 || doc["tests_status"] != "fail" {
			t.Errorf("built, and a test failed: %d %v", code, doc)
		}
		if kept, _ := filepath.Glob(filepath.Join(j.home, "artifacts", "*", "a.txt")); len(kept) == 0 {
			t.Error("what was built before the test failed was not kept")
		}
		j.write("flag.txt", "good again\n")
		j.ask(0, build("build", "app")...)
		if code, doc := stored(t, "--commit", bad["tree"].(string), "--to", "build"); code == 0 || doc["tests_status"] != "fail" {
			t.Errorf("a later pass cleared the failed files: %d %v", code, doc)
		}
		rows, _ := readResult(t, j.resultsOf(bad), "test")["outcomes"].([]any)
		if len(rows) != 2 || at(rows, 1, "status") != "fail" || !strings.Contains(readText(t, at(rows, 1, "log").(string)), "BAD found") {
			t.Errorf("the failed run's step log is not kept: %v", rows)
		}
		if code, doc := stored(t, "--commit", good["tree"].(string), "--to", "build"); code != 0 {
			t.Errorf("the first files are no longer a pass: %d %v", code, doc)
		}
	})

	j.step("a stored file that was changed, swapped or lost", func(t *testing.T) {
		j.write("flag.txt", "good again\n")
		code, doc := stored(t, "--to", "build")
		folder, _ := at(doc, "workspaces", "app", "stored", 0, "folder").(string)
		if code != 0 || folder == "" || strings.Contains(string(must(json.Marshal(doc))), "a-old.txt") {
			t.Fatalf("what is stored, and nothing beside it: %d %v", code, doc)
		}
		put := func(name, text string) {
			if err := os.WriteFile(filepath.Join(folder, name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for _, change := range []struct {
			what string
			do   func()
		}{
			{"one changed at the same size", func() { put("a.txt", "Z") }},
			{"two swapped", func() { put("a.txt", "B"); put("b.txt", "A") }},
			{"one lost", func() { _ = os.Remove(filepath.Join(folder, "b.txt")) }},
		} {
			change.do()
			if code, doc := stored(t, "--to", "build"); code == 0 || !strings.Contains(notStored(doc, "app"), "build:1") {
				t.Errorf("%s is still a pass: %d %v", change.what, code, doc)
			}
			put("a.txt", "A")
			put("b.txt", "B")
		}
		path := filepath.Join(j.resultsOf(doc), "test.json")
		record := []byte(readText(t, path))
		for name, change := range map[string]func(rows []any) []any{
			"one outcome twice, the other gone": func(rows []any) []any { rows[1].(map[string]any)["name"] = "test:1"; return rows },
			"a shorter list":                    func(rows []any) []any { return rows[:1] },
			"valid step name with the wrong executable input key": func(rows []any) []any {
				rows[0].(map[string]any)["key"] = strings.Repeat("0", 64)
				return rows
			},
			"valid step name with no executable input key": func(rows []any) []any {
				delete(rows[0].(map[string]any), "key")
				return rows
			},
		} {
			var doc map[string]any
			if err := json.Unmarshal(record, &doc); err != nil {
				t.Fatal(err)
			}
			doc["outcomes"] = change(doc["outcomes"].([]any))
			if err := os.WriteFile(path, must(json.Marshal(doc)), 0o644); err != nil {
				t.Fatal(err)
			}
			if code, got := stored(t, "--to", "build"); code != 2 || got["tests_status"] != "missing" {
				t.Errorf("%s: %d %v", name, code, got)
			}
		}
		if err := os.WriteFile(path, record, 0o644); err != nil {
			t.Fatal(err)
		}
		if code, doc := stored(t, "--to", "build"); code != 0 || doc["tests_status"] != "pass" {
			t.Errorf("everything put back: %d %v", code, doc)
		}
	})

	j.step("an output that was not made, or was made again, is no pass", func(t *testing.T) {
		flagged([]any{makes(j.note("made nothing"), "a.txt", "b.txt")}) // the files of the build before are still in the folder
		contains(t, "a step that makes nothing", j.say(1, build("build", "app")...), "workspace app: fail", "build:1", "declared output is missing: a.txt")
		if code, doc := stored(t, "--to", "build"); code == 0 || !strings.Contains(notStored(doc, "app"), "build:1") {
			t.Errorf("a file that was never written is reported as stored: %d %v", code, doc)
		}
		flagged([]any{makes(stepCmd("made", "a.txt", "A")+" && "+stepCmd("fail", "1"), "a.txt")})
		j.say(1, build("build", "app")...)
		flagged([]any{makes(stepCmd("made", "p.bin", "aaaa"), "p.bin"), stepCmd("made", "p.bin", "cccc")})
		code, out, errOut := j.gate(build("build", "app")...)
		if kept, _ := stored(t, "--to", "build"); code == 0 && kept == 0 {
			t.Errorf("build:1 stays a pass after build:2 rewrote its product: %s %s", out, errOut)
		}
		if runtime.GOOS != "windows" {
			outside := filepath.Join(j.tmp, "outside")
			_ = os.MkdirAll(outside, 0o755)
			flagged([]any{makes(`ln -s "`+outside+`" "$GATE_TARGET_DIR/out"`, "out")})
			contains(t, "an output that leads out of the folder", j.say(1, build("build", "app")...), "symbolic link")
		}
	})

	j.step("a result that cannot be written is no pass", func(t *testing.T) {
		j.clear()
		j.plan(planOf(nil, space("app", map[string]any{"b": []string{stepCmd("pass")}})))
		blocked := filepath.Join(j.resultsOf(j.ask(0, "preflight", "--workspace", "app")), "build.json")
		if err := os.MkdirAll(filepath.Join(blocked, "in-the-way"), 0o755); err != nil {
			t.Fatal(err)
		}
		if code, out, errOut := j.gate(build("build", "app")...); code == 0 {
			t.Errorf("a build whose result was never written is a pass: %s %s", out, errOut)
		}
		if err := os.RemoveAll(blocked); err != nil {
			t.Fatal(err)
		}
		j.say(0, build("build", "app")...)
	})

	j.step("builds of the same files add up to one record", func(t *testing.T) {
		j.clear()
		one := func(id, test string) map[string]any {
			return space(id, map[string]any{"b": []string{stepCmd("pass")}, "build": []string{stepCmd("pass")}, "tests": []string{test}})
		}
		j.plan(planOf(nil, one("alpha", stepCmd("pass")), one("beta", stepCmd("pass")), one("broken", stepCmd("fail", "1")), one("worse", stepCmd("fail", "1"))))
		j.commit("four workspaces")
		contains(t, "the first build", j.say(0, build("package", "alpha")...), "a release of this commit also needs, not named here and with no stored pass: beta, broken, worse")
		contains(t, "the second build", j.say(0, build("package", "beta")...), "no stored pass: broken, worse\n")
		for _, id := range []string{"alpha", "beta"} {
			if code, doc := stored(t, "--workspace", id, "--to", "build"); code != 0 || doc["tests_status"] != "pass" {
				t.Errorf("%s is not stored after two builds: %d %v", id, code, doc)
			}
		}
		failed := j.ask(1, build("build", "broken", "worse")...)
		record := readResult(t, j.resultsOf(failed), "test")
		fails := 0
		for _, row := range record["outcomes"].([]any) {
			if at(row, "status") == "fail" {
				fails++
				contains(t, "a failed test's log", readText(t, at(row, "log").(string)), "fail")
			}
		}
		if fails != 2 {
			t.Errorf("a run stopped at the first failure: %v", record)
		}
		again := j.ask(0, build("build", "alpha")...) // what failed before is not blamed on this build, nor taken for a pass
		spaces, _ := readResult(t, j.resultsOf(again), "build")["workspaces"].(map[string]any)
		if len(spaces) != 4 || readResult(t, j.resultsOf(again), "test")["status"] != "fail" {
			t.Errorf("a later pass hid an earlier failure, or wrote over it: %v", spaces)
		}
		if code, doc := stored(t, "--to", "build"); code == 0 || at(doc, "workspaces", "alpha", "build_status") != "pass" || doc["tests_status"] != "fail" {
			t.Errorf("files with a failed workspace are stored as passing: %d %v", code, doc)
		}
	})

	j.step("two workspaces with one setup", func(t *testing.T) {
		j.clear()
		install := []map[string]any{{"cmd": stepCmd("install", j.ledger, "setup"), "reads": []string{"lock.txt"}, "outputs": []string{"node_modules"}}}
		one := func(id string, more ...any) map[string]any {
			return map[string]any{"id": id, "dir": ".", "reads": []string{"lock.txt"}, "setup": install, "b": []string{stepCmd("pass")}, "build": more}
		}
		j.plan(planOf(nil, one("beside", stepCmd("pass")), one("root", makes(stepCmd("made", "out.txt", "built"), "out.txt"), j.note("compile"))))
		j.write(".gitignore", "node_modules\n") // setup makes it in the folder itself
		ran := func(what, want string, id string) map[string]any {
			t.Helper()
			_ = os.WriteFile(j.ledger, nil, 0o644)
			doc := j.ask(0, build("build", id)...)
			if j.noted() != want {
				t.Errorf("%s: %q ran, want %q", what, j.noted(), want)
			}
			return doc
		}
		j.write("lock.txt", "one\n")
		a := ran("the first files", "setup,compile", "root")
		j.write("lock.txt", "two\n") // a file setup and the build read
		b := ran("the next files", "setup,compile", "root")
		ran("the workspace beside it", "", "beside") // one folder is prepared once: made again, the web files had a new time and MailRight's tests found their crate stale
		ran("the same again", "", "root")            // the time of the last install, written into the folder both use, makes no setup stale
		for _, doc := range []map[string]any{a, b} {
			if code, doc := stored(t, "--commit", doc["tree"].(string), "--workspace", "root", "--to", "build"); code != 0 || notStored(doc, "root") != "[]" {
				t.Errorf("not both are stored after both were built: %d %v", code, doc)
			}
		}
		if j.noted() != "" {
			t.Errorf("asking what is stored ran %s", j.noted())
		}
		j.write("lock.txt", "one\n")
		ran("back to the first files", "setup,compile", "root") // the folder holds the other files' products
	})

	j.step("a setup product changed behind Gate's back is made again", func(t *testing.T) {
		j.clear()
		j.write("src.txt", "good\n")
		j.write(".gitignore", "dep-installed.txt\n")
		j.plan(planOf(nil, space("ws", map[string]any{"setup": []any{makes(stepCmd("setup", j.ledger, "dep", "src.txt"), "dep-installed.txt")}, "b": []string{j.note("built")}})))
		j.say(0, build("build", "ws")...)
		j.write("dep-installed.txt", "evil\n") // the same size, and its mark stays
		j.say(0, build("build", "ws")...)
		if got := readText(t, filepath.Join(j.repo, "dep-installed.txt")); got != "good\n" || j.noted() != "dep,built,dep,built" {
			t.Errorf("a changed setup product was trusted: %q, ran %s", got, j.noted())
		}
	})

	j.step("a setup command that fails for its code is no fault of the machine", func(t *testing.T) {
		j.clear()
		setup := func(cmd string) {
			j.plan(planOf(nil, space("ws", map[string]any{"setup": []string{cmd}, "b": []string{stepCmd("pass")}})))
		}
		setup(stepCmd("fail"))
		j.say(1, "build", "--workspace", "ws")
		rows := strings.Split(strings.TrimSpace(readText(t, filepath.Join(j.home, "logs", "builds.jsonl"))), "\n")
		contains(t, "the record of a failed setup", rows[len(rows)-1], `"status":"fail"`, `"machine_fault":""`)
		setup("echo getaddrinfo ENOTFOUND registry.npmjs.org && " + stepCmd("fail")) // one that could not fetch is the machine's
		j.say(2, "build", "--workspace", "ws")
	})

	j.step("web files a part in another folder builds again keep their time while they are the same", func(t *testing.T) {
		j.clear()
		j.write("src.txt", "good\n")
		j.write("sub/own.txt", "x\n")
		j.write(".gitignore", "web-installed.txt\n")
		web := filepath.Join(j.repo, "web-installed.txt")
		at := func() time.Time {
			info, err := os.Stat(web)
			if err != nil {
				t.Fatal(err)
			}
			return info.ModTime()
		}
		j.plan(planOf(nil, space("app", map[string]any{"setup": []any{makes(stepCmd("setup", j.ledger, "web", "src.txt"), "web-installed.txt")}, "b": []string{stepCmd("pass")}}),
			space("contracts", map[string]any{"dir": "sub", "setup": []any{makes(stepCmd("setup", j.ledger, "../web", "../src.txt"), "../web-installed.txt")}, "b": []string{stepCmd("pass")}})))
		j.say(0, build("build", "app")...)
		first := at()
		j.say(0, build("build", "contracts")...) // RightPass: a crate compiled before this was stale after it, and its tests were refused
		if j.noted() != "web,../web" || !at().Equal(first) {
			t.Errorf("ran %q; the same files are of %v, not of %v", j.noted(), at(), first)
		}
		j.write("src.txt", "next\n")
		j.say(0, build("build", "contracts")...)
		if got := readText(t, web); got != "next\n" || at().Equal(first) {
			t.Errorf("other files kept the old time: %q of %v", got, at())
		}
	})

	j.step("packaging takes the stored build and never follows a failure", func(t *testing.T) {
		j.clear()
		plan := func(check, pack, test string) {
			j.plan(planOf([]map[string]any{{"id": "ok", "cmd": check, "reads": []string{"src.txt"}}}, space("ws", map[string]any{
				"build":   []any{makes(stepCmd("made", "bin.txt", "built"), "bin.txt"), j.note("compiled")},
				"package": []string{stepCmd("wants", "bin.txt", "built") + " && " + j.note(pack)}, "tests": []string{test}})))
			j.commit(pack)
		}
		digest := func() any {
			_, doc := stored(t, "--workspace", "ws", "--to", "build")
			return at(doc, "workspaces", "ws", "stored", 0, "sha256", "bin.txt")
		}
		plan(stepCmd("pass"), "first", j.note("tested"))
		j.say(0, build("build", "ws")...)
		cold := digest()
		doc := j.ask(0, build("package", "ws")...)
		if j.noted() != "compiled,tested,first" || cold == nil || digest() != cold || at(doc, "build", "workspaces", "ws", "steps", 0, "sha256", "bin.txt") != cold {
			t.Errorf("packaging after a stored build ran %q; the product was %v and is %v", j.noted(), cold, digest())
		}
		plan(stepCmd("pass"), "second", j.note("tested"))
		doc = j.ask(0, build("package", "ws")...)
		if got := j.noted(); got != "compiled,tested,first,tested,second" || digest() != cold ||
			at(doc, "build", "workspaces", "ws", "steps", 0, "sha256", "bin.txt") != cold {
			t.Errorf("a new commit must run its test without rebuilding the verified product: steps %q; original %v, stored %v", got, cold, digest())
		}
		plan(stepCmd("pass"), "after a failed test", stepCmd("fail", "1"))
		j.say(1, build("package", "ws")...)
		if code, doc := stored(t, "--to", "package"); code == 0 {
			t.Errorf("a failing test did not keep the package back: %v", doc)
		}
		plan(stepCmd("fail", "1"), "after a failed check", j.note("tested"))
		if j.say(1, build("package", "ws")...); strings.Contains(j.noted(), "after") {
			t.Errorf("packing ran after a failure: %q", j.noted())
		}
	})

	j.step("a package is stored whole or not at all", func(t *testing.T) {
		j.clear()
		plan := func(cmd string) {
			j.plan(planOf(nil, space("app", map[string]any{"package": []any{makes(cmd, "app.zip", "app.sbom")}})))
			j.commit("a package of two files")
		}
		none := func(why string) {
			t.Helper()
			if code, doc := stored(t, "--to", "package"); code == 0 || !strings.Contains(notStored(doc, "app"), "package:1") {
				t.Errorf("%s is admitted as stored: %d %v", why, code, doc)
			}
		}
		plan(stepCmd("made", "app.zip", "packed") + " && " + stepCmd("made", "app.sbom", "listed"))
		none("a commit that was never packaged")
		j.say(0, build("package", "app")...)
		code, doc := stored(t, "--to", "package")
		folder, _ := at(doc, "workspaces", "app", "stored", 0, "folder").(string)
		if code != 0 || folder == "" {
			t.Fatalf("the package as built: %d %v", code, doc)
		}
		if err := os.WriteFile(filepath.Join(folder, "app.zip"), []byte("repacked"), 0o644); err != nil {
			t.Fatal(err)
		}
		none("a repacked archive")
		_ = os.WriteFile(filepath.Join(folder, "app.zip"), []byte("packed"), 0o644)
		_ = os.Remove(filepath.Join(folder, "app.sbom"))
		none("a package that lost a file")
		plan(stepCmd("made", "app.zip", "packed")) // the list of files is missing from what the step makes; an older one lies in the folder
		none("a changed commit")
		contains(t, "a package without a required file", j.say(1, build("package", "app")...), "declared output is missing: app.sbom")
		none("a package that failed")
	})

	j.step("only what reads a tag or a named variable runs again for it", func(t *testing.T) {
		j.clear()
		cfg := planOf(nil, space("tagged", map[string]any{"build": []string{"git describe --tags --always && " + j.note("tagged")}}), space("plain", map[string]any{"build": []string{j.note("plain")}}))
		cfg["env"] = []string{"SSOT_GLOBAL"}
		j.plan(cfg)
		j.commit("one workspace reads tags")
		j.env["SSOT_GLOBAL"] = "one"
		both := build("build", "tagged", "plain")
		j.say(0, both...)
		j.git("tag", "v1")
		j.say(0, both...)
		if n := strings.Count(j.noted(), "plain"); n != 1 || strings.Count(j.noted(), "tagged") != 2 {
			t.Errorf("after a new tag: %s", j.noted())
		}
		j.env["SSOT_GLOBAL"] = "two"
		j.say(0, both...)
		if n := strings.Count(j.noted(), "plain"); n != 2 || strings.Count(j.noted(), "tagged") != 3 {
			t.Errorf("after a changed variable every workspace is named: %s", j.noted())
		}
	})
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

var cancelNamed = regexp.MustCompile(`gate cancel (\S+)`)
