package testkit

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Extend the existing failure/repair lifecycle. The gate, request planner,
// local workload and Go test are real; only the external GitHub transport is
// controlled. These assertions do not claim a hosted workflow conclusion.
func entryContractPhases(t *testing.T, r *Rig) {
	t.Helper()
	realGo, err := exec.LookPath("go")
	Assert(t, err == nil, "locate real Go compiler: %v", err)
	realGo, err = filepath.Abs(realGo)
	Assert(t, err == nil, "resolve real Go compiler: %v", err)
	bin := filepath.Join(r.Root, "observed-tools")
	Assert(t, os.MkdirAll(bin, 0o755) == nil, "create owned transport tools")
	probe, err := os.ReadFile(ProbePath())
	Assert(t, err == nil, "read observed transport executable: %v", err)
	for _, name := range []string{"gh", "go"} {
		Assert(t, os.WriteFile(filepath.Join(bin, name+filepath.Ext(ProbePath())), probe, 0o755) == nil, "create %s observer", name)
	}
	r.Env["PATH"] = bin + string(os.PathListSeparator) + r.Env["PATH"]
	r.Env["RR_GH_LEDGER"], r.Env["RR_GH_SLUG"] = filepath.Join(r.Root, "github-calls.jsonl"), "example/fixture"
	r.Env["RR_GO_LEDGER"], r.Env["RR_REAL_GO"] = filepath.Join(r.Root, "go-calls.jsonl"), realGo
	r.Git("remote", "add", "origin", "https://github.com/example/fixture.git")
	qa := makeGoWorkload(r, false)
	r.Write("policy.txt", "admitted four-route policy\n")
	r.Write("app/build.txt", "cold four-route build\n")
	r.Write(".github/workflows/ci.yml", fixtureCIWorkflow)
	r.Config(M{
		"env":    []string{"RR_QA_WITNESS", "RR_QA_RELEASE", "RR_GO_LEDGER", "RR_REAL_GO", "GOCACHE", "GOMODCACHE"},
		"checks": append(r.FloorChecks(), r.Check("admission", "policy.txt")),
		"ci":     M{"workflow": "ci.yml", "ref": "main"},
		"workspaces": []any{qa, M{
			"id": "app", "dir": "app", "reads": []string{"app"},
			"b":     []any{M{"cmd": r.Step("contract-build", "build.txt", "app.out"), "reads": []string{"app/build.txt"}, "outputs": []string{"app.out"}}},
			"tests": []any{M{"cmd": r.Probe("check", r.Ledger, "contract-tests", "tests.txt"), "reads": []string{"app"}}},
		}},
	})
	sha := r.Commit("four public routes with valid local and CI prerequisites")
	tree := r.Git("rev-parse", "HEAD^{tree}")
	beforeBuild, beforeTests, beforeChecks := r.Count("contract-build"), r.Count("contract-tests"), r.Count("admission")
	noLocalWork := func(t *testing.T, reply M) {
		t.Helper()
		Assert(t, len(Rows(reply["jobs"])) == 0 && len(Rows(reply["results"])) == 0 && len(Rows(reply["go_qa"])) == 0,
			"noncompiling route admitted local jobs or Go QA: %v", reply)
		Assert(t, r.Count("contract-build") == beforeBuild && r.Count("contract-tests") == beforeTests && len(goWitnesses(t, r)) == 0,
			"noncompiling route ran a local workload")
		Assert(t, len(goCompileCalls(t, r)) == 0, "noncompiling route entered Go compilation before its test body: %v", goCompileCalls(t, r))
		Assert(t, Text(reply, "commit") == sha && Text(reply, "tree") == tree, "route lost exact selected source: %v", reply)
	}
	lifecyclePhase(t, r, "preflight_admits_without_local_compilation", func(t *testing.T) {
		code, reply := r.CI("preflight")
		AssertPass(t, code, reply)
		noLocalWork(t, reply)
		Assert(t, r.Count("admission") == beforeChecks+1, "preflight skipped its changed declared check")
		Assert(t, len(transportCalls(t, r.Env["RR_GH_LEDGER"])) == 0, "preflight contacted GitHub")
	})
	var dispatch M
	lifecyclePhase(t, r, "ci_only_dispatches_without_local_build_or_go_qa", func(t *testing.T) {
		code, reply := r.CI("ci-only")
		Assert(t, code == 0 && Text(reply, "final") == "dispatched", "ci-only did not reach the real dispatch boundary: %d %v", code, reply)
		noLocalWork(t, reply)
		dispatch, _ = reply["dispatch"].(map[string]any)
		assertDispatchWitness(t, r, dispatch, sha, tree, 0)
		Assert(t, Text(reply, "final") != "pass", "an accepted transport dispatch was labelled a hosted pass")
	})
	lifecyclePhase(t, r, "ci_only_reuses_its_bound_dispatch", func(t *testing.T) {
		before := len(transportCalls(t, r.Env["RR_GH_LEDGER"]))
		code, reply := r.CI("ci-only")
		Assert(t, code == 0 && Text(reply, "final") == "dispatched", "repeat ci-only lost its dispatch: %d %v", code, reply)
		noLocalWork(t, reply)
		again, _ := reply["dispatch"].(map[string]any)
		Assert(t, again["reused"] == true && Text(again, "run_id") == Text(dispatch, "run_id"), "repeat created a different CI identity: %v", again)
		for _, call := range transportCalls(t, r.Env["RR_GH_LEDGER"])[before:] {
			Assert(t, !containsWord(call, "POST"), "repeat dispatch performed a remote mutation: %v", call)
		}
	})
	lifecyclePhase(t, r, "compile_runs_local_work_without_dispatch", func(t *testing.T) {
		beforeRemote := len(transportCalls(t, r.Env["RR_GH_LEDGER"]))
		code, reply := r.CI("compile")
		AssertPass(t, code, reply)
		Assert(t, len(Rows(reply["jobs"])) == 1 && r.Count("contract-build") == beforeBuild+1 && r.Count("contract-tests") == beforeTests+1,
			"compile did not execute its cold local dependency path: %v", reply)
		Assert(t, len(goWitnesses(t, r)) == 1 && len(goCompileCalls(t, r)) > 0, "compile omitted real direct Go QA: %v", reply)
		Assert(t, reply["dispatch"] == nil && len(transportCalls(t, r.Env["RR_GH_LEDGER"])) == beforeRemote, "compile dispatched CI")
	})
	lifecyclePhase(t, r, "ci_runs_local_work_before_dispatch", func(t *testing.T) {
		r.Write("app/build.txt", "new compile before CI\n")
		sha = r.Commit("CI has genuinely new local work")
		tree = r.Git("rev-parse", "HEAD^{tree}")
		before := len(transportCalls(t, r.Env["RR_GH_LEDGER"]))
		code, reply := r.CI("ci")
		Assert(t, code == 0 && Text(reply, "final") == "dispatched", "ci did not complete local work before dispatch: %d %v", code, reply)
		Assert(t, len(Rows(reply["jobs"])) == 1 && r.Count("contract-build") == beforeBuild+2 && r.Count("contract-tests") == beforeTests+2 && len(goWitnesses(t, r)) == 2,
			"ci lost local compile/test/Go work: %v", reply)
		dispatched, _ := reply["dispatch"].(map[string]any)
		assertDispatchWitness(t, r, dispatched, sha, tree, before)
		var localEnd float64
		for _, label := range []string{"contract-build", "contract-tests"} {
			for _, event := range r.Events(label) {
				if Text(event, "kind") == "end" {
					if at, _ := event["time_ns"].(float64); at > localEnd {
						localEnd = at
					}
				}
			}
		}
		for _, event := range readWitnessRows(t, r.Env["RR_GH_LEDGER"])[before:] {
			if containsWord(words(event["args"]), "POST") {
				at, _ := event["time_ns"].(float64)
				Assert(t, at > localEnd, "CI mutation preceded local workload completion: %v", event)
			}
		}
	})
	entryPreflightCompileBoundary(t, r)
}

func entryPreflightCompileBoundary(t *testing.T, r *Rig) {
	t.Helper()
	fallback := filepath.Join(r.Root, "unadmitted-go-checker.a")
	r.Write("go-checker/go.mod", "module example.invalid/checker\n\ngo 1.21\n")
	r.Write("go-checker/main.go", "package checker\nfunc Value()string{return \"authorized checker\"}\n")
	child := func(label string) string { return r.Probe("indirect-go", r.Ledger, label, "same-real-go", fallback) }
	workspace := M{"id": "checker", "dir": "go-checker", "kind": "cargo", "reads": []string{"go-checker"},
		"b": []any{M{"cmd": child("authorized-go"), "reads": []string{"go-checker"}, "outputs": []string{"go-checker.a"}}}}
	config := func(checks []any) M {
		return M{"env": []string{"RR_GO_LEDGER", "RR_REAL_GO", "GOCACHE", "GOMODCACHE"}, "checks": checks,
			"ci": M{"workflow": "ci.yml", "ref": "main"}, "workspaces": []any{workspace}}
	}
	lifecyclePhase(t, r, "declared_go_compilation_has_a_real_authorized_positive", func(t *testing.T) {
		r.Config(config(r.FloorChecks()))
		r.Commit("real indirect Go compilation under declared admission")
		code, reply := r.CI("compile")
		AssertPass(t, code, reply)
		results := Rows(reply["results"])
		Assert(t, len(results) == 1 && Text(results[0], "status") == "pass", "authorized Go compile did not finish: %v", reply)
		object := r.Read(filepath.Join(Text(results[0], "target"), "go-checker.a"))
		Assert(t, strings.HasPrefix(object, "!<arch>\n") && strings.Contains(object, "go object"), "authorized real Go compiler produced no object archive")
	})
	lifecyclePhase(t, r, "preflight_refuses_hidden_go_compilation_even_if_the_child_error_is_swallowed", func(t *testing.T) {
		// A valid literal edit requires this module's compiler work; an already
		// warm package cannot accidentally bypass the admission guard.
		r.Write("go-checker/main.go", "package checker\nfunc Value()string{return \"unauthorized checker\"}\n")
		check := M{"id": "indirect-go", "dir": "go-checker", "kind": "go", "cmd": child("denied-preflight-go"), "reads": []string{"go-checker"}}
		r.Config(config(append(r.FloorChecks(), check)))
		r.Commit("Class A cannot hide a Go compiler behind an existing executable")
		beforeRemote := len(transportCalls(t, r.Env["RR_GH_LEDGER"]))
		code, reply := r.CI("ci-only")
		Assert(t, code == 1 && Text(reply, "status") == "class-a-failed" && Text(reply, "final") == "fail" && len(Rows(reply["jobs"])) == 0,
			"strict preflight allowed indirect compilation or failed before the check: %d %v", code, reply)
		var observed M
		for _, row := range r.Events("denied-preflight-go") {
			if Text(row, "kind") == "go-child" {
				observed = row
			}
		}
		Assert(t, observed["code"] == float64(1) && strings.Contains(Text(observed, "raw"), "without a lease"),
			"negative did not reach the actual Go admission guard: %v", observed)
		_, err := os.Stat(fallback)
		Assert(t, os.IsNotExist(err), "preflight emitted a compiled program: %v", err)
		classA, _ := reply["class_a"].(map[string]any)
		found := false
		for _, row := range Rows(classA["checks"]) {
			if Text(row, "id") == "indirect-go" {
				found = true
				Assert(t, Text(row, "status") == "fail" && strings.Contains(r.Read(Text(row, "log")), "compiler admission refused"),
					"Class A lost its per-command refusal diagnostic: %v", row)
			}
		}
		Assert(t, found && len(transportCalls(t, r.Env["RR_GH_LEDGER"])) == beforeRemote, "failed preflight dispatched or omitted its finding: %v", reply)
	})
}

const fixtureCIWorkflow = "name: fixture\nrun-name: fixture ${{ inputs.request_id }}\non:\n  workflow_dispatch:\n    inputs:\n      expected_sha:\n        required: true\n      expected_tree:\n        required: true\n      request_id:\n        required: true\njobs:\n  accept:\n    runs-on: ubuntu-latest\n    timeout-minutes: 1\n    steps:\n      - run: true\n"

func readWitnessRows(t *testing.T, path string) []M {
	t.Helper()
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	Assert(t, err == nil, "read independent witness %s: %v", path, err)
	var out []M
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var row M
		Assert(t, json.Unmarshal([]byte(line), &row) == nil, "invalid witness: %s", line)
		out = append(out, row)
	}
	return out
}

func words(value any) []string {
	var out []string
	for _, word := range value.([]any) {
		out = append(out, word.(string))
	}
	return out
}

func containsWord(words []string, want string) bool {
	for _, word := range words {
		if word == want {
			return true
		}
	}
	return false
}

func transportCalls(t *testing.T, path string) [][]string {
	t.Helper()
	var out [][]string
	for _, row := range readWitnessRows(t, path) {
		out = append(out, words(row["args"]))
	}
	return out
}

func goCompileCalls(t *testing.T, r *Rig) [][]string {
	t.Helper()
	var out [][]string
	for _, args := range transportCalls(t, r.Env["RR_GO_LEDGER"]) {
		for _, word := range args {
			if word == "build" || word == "test" || word == "run" || word == "install" || word == "tool" {
				out = append(out, args)
				break
			}
		}
	}
	return out
}

func assertDispatchWitness(t *testing.T, r *Rig, record M, sha, tree string, from int) {
	t.Helper()
	request := Text(record, "run_id")
	Assert(t, request != "" && Text(record, "status") == "dispatched" && Text(record, "commit") == sha && Text(record, "tree") == tree &&
		Text(record, "workflow") == "ci.yml" && record["workflow_run_id"] == float64(27100000001), "dispatch identity differs: %v", record)
	dispatches, bindings, refs := 0, 0, 0
	for _, call := range transportCalls(t, r.Env["RR_GH_LEDGER"])[from:] {
		switch {
		case containsWord(call, "repos/example/fixture/actions/workflows/ci.yml/dispatches"):
			dispatches++
			for _, field := range []string{"inputs[expected_sha]=" + sha, "inputs[expected_tree]=" + tree, "inputs[request_id]=" + request, "ref=main"} {
				Assert(t, containsWord(call, field), "dispatch omitted exact %s: %v", field, call)
			}
		case containsWord(call, "repos/example/fixture/git/commits"):
			bindings++
			var binding M
			for _, word := range call {
				if strings.HasPrefix(word, "message=") {
					Assert(t, json.Unmarshal([]byte(strings.TrimPrefix(word, "message=")), &binding) == nil, "invalid actual binding")
				}
			}
			run, _ := binding["run"].(map[string]any)
			Assert(t, Text(binding, "sha") == sha && Text(binding, "tree") == tree && Text(binding, "request_id") == request &&
				Text(binding, "workflow") == ".github/workflows/ci.yml" && run["id"] == float64(27100000001) && run["attempt"] == float64(1), "wrong actual gate-start binding: %v", binding)
		case containsWord(call, "repos/example/fixture/git/refs"):
			refs++
			Assert(t, containsWord(call, "ref=refs/rightkit-gate-starts/"+request), "wrong actual create-only binding ref: %v", call)
		}
	}
	Assert(t, dispatches == 1 && bindings == 1 && refs == 1, "dispatch/bind counts=%d/%d/%d", dispatches, bindings, refs)
}
