package testkit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The workload is genuine go test. The witness is written by that test binary,
// outside the gate's status/reporting machinery. No Cargo or Rust process is used.
func makeGoWorkload(r *Rig, withInput bool) M {
	r.T.Helper()
	r.Write("qa/go.mod", "module example.invalid/qa\n\ngo 1.21\n")
	r.Write("qa/mode.txt", "pass\n")
	body := "package qa\nimport(\"encoding/json\";\"os\";\"os/exec\";\"strconv\";\"strings\";\"testing\";\"time\")\n" +
		"func TestBehavior(t *testing.T) {\n" +
		" mode,e:=os.ReadFile(\"mode.txt\");if e!=nil{t.Fatal(e)}\n" +
		" cache,e:=exec.Command(\"go\",\"env\",\"-json\",\"GOCACHE\",\"GOMODCACHE\").Output();if e!=nil{t.Fatal(e)};var caches map[string]string;if e=json.Unmarshal(cache,&caches);e!=nil{t.Fatal(e)}\n" +
		" auth,e:=exec.Command(" + strconv.Quote(GatePath()) + ",\"authorize\",\"--operation\",\"compile\").CombinedOutput();authCode:=0;if e!=nil{if x,ok:=e.(*exec.ExitError);ok{authCode=x.ExitCode()}else{t.Fatal(e)}}\n" +
		" row:=map[string]string{\"mode\":strings.TrimSpace(string(mode)),\"lease\":os.Getenv(\"GATE_LEASE\"),\"cache\":caches[\"GOCACHE\"],\"module_cache\":caches[\"GOMODCACHE\"],\"commit\":os.Getenv(\"GATE_COMMIT\"),\"authority\":string(auth),\"authority_code\":strconv.Itoa(authCode),\"jobs\":os.Getenv(\"GATE_JOBS\"),\"cargo_jobs\":os.Getenv(\"CARGO_BUILD_JOBS\"),\"target\":os.Getenv(\"GATE_TARGET_DIR\"),\"build\":os.Getenv(\"GATE_BUILD_DIR\")}\n"
	if withInput {
		body += " b,e:=os.ReadFile(\".gate-inputs/host/host.data\");if e!=nil{t.Fatal(e)};row[\"producer\"]=string(b)\n"
	}
	body += " raw,_:=json.Marshal(row);f,e:=os.OpenFile(os.Getenv(\"RR_QA_WITNESS\"),os.O_CREATE|os.O_APPEND|os.O_WRONLY,0644);if e!=nil{t.Fatal(e)};_,e=f.Write(append(raw,'\\n'));if e!=nil{t.Fatal(e)};if e=f.Close();e!=nil{t.Fatal(e)}\n" +
		" if strings.TrimSpace(string(mode))==\"fail\"{t.Fatal(\"intentional Go QA assertion failure\")}\n" +
		" if strings.TrimSpace(string(mode))==\"hold\"{for end:=time.Now().Add(45*time.Second);time.Now().Before(end);time.Sleep(10*time.Millisecond){if _,e:=os.Stat(os.Getenv(\"RR_QA_RELEASE\"));e==nil{return}};t.Fatal(\"hold outlived external deadline\")}\n" +
		"}\n"
	r.Write("qa/qa_test.go", body)
	r.Env["RR_QA_WITNESS"] = filepath.Join(r.Root, "qa-witness.jsonl")
	r.Env["RR_QA_RELEASE"] = filepath.Join(r.Root, "qa-release")
	ws := M{"id": "qa", "dir": "qa", "kind": "go", "toolchain": GoVersion(), "reads": []string{"qa"}, "tests": []string{"go test -count=1 ."}}
	if withInput {
		ws["inputs"] = []any{M{"workspace": "host", "output": "host.data"}}
	}
	return ws
}

func goWitnesses(t *testing.T, r *Rig) []M {
	t.Helper()
	raw, err := os.ReadFile(r.Env["RR_QA_WITNESS"])
	if os.IsNotExist(err) {
		return nil
	}
	Assert(t, err == nil, "read actual Go witness: %v", err)
	var out []M
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var row M
		Assert(t, json.Unmarshal([]byte(line), &row) == nil, "invalid Go witness: %s", line)
		out = append(out, row)
	}
	return out
}

func TestGoQAIndependentAfterClassA(t *testing.T) {
	RequireLane(t, "process")
	t.Parallel()
	r := NewRig(t, "admitted")
	qa := makeGoWorkload(r, false)
	r.Write("policy.txt", "BAD admission\n")
	r.Write("busy/input.txt", "ordinary held build step\n")
	ready, release := filepath.Join(r.Root, "lane-ready"), filepath.Join(r.Root, "lane-release")
	r.Config(M{"env": []string{"RR_QA_WITNESS", "RR_QA_RELEASE", "GOCACHE", "GOMODCACHE"},
		"checks":     append(r.FloorChecks(), r.Check("go-admission", "policy.txt")),
		"workspaces": []any{qa, M{"id": "busy", "dir": "busy", "reads": []string{"busy"}, "b": []string{r.Probe("hold", r.Ledger, "busy-step", ready, release)}}}})
	r.Commit("direct Go QA under a held real gate lane")
	if !r.Case("class-a-failure-prevents-go", func(t *testing.T) {
		code, reply := r.CI("b", "--workspace", "qa", "--timeout", "60")
		Assert(t, code == 1 && Text(reply, "status") == "class-a-failed", "Go was not held by Class A: %d %v", code, reply)
		Assert(t, len(goWitnesses(t, r)) == 0 && len(Rows(reply["jobs"])) == 0, "Go ran or queued before Class A")
	}) {
		return
	}
	r.Write("policy.txt", "admitted\n")
	r.Commit("repair admission")
	r.StartServices()
	var held M
	if !r.Case("go-finishes-without-the-occupied-build-lane", func(t *testing.T) {
		code, reply := r.Run("b", "--workspace", "busy")
		Assert(t, code == 0 && len(Rows(reply["jobs"])) == 1, "held job was not admitted: %d %v", code, reply)
		held = reply
		r.Await(ready, recoveryJob(t, held))
		code, reply = r.Run("b", "--workspace", "qa", "--timeout", "90")
		AssertPass(t, code, reply)
		Assert(t, len(Rows(reply["jobs"])) == 0, "Go QA entered the compile queue: %v", reply)
		rows := Rows(reply["go_qa"])
		Assert(t, len(rows) == 1 && Text(rows[0], "status") == "pass", "direct Go result missing: %v", reply)
		witness := goWitnesses(t, r)
		Assert(t, len(witness) == 1, "Go produced no actual execution witness: %v", witness)
		assertGoNoRustAuthority(t, witness[0])
		Assert(t, r.Count("busy-step") == 1, "held build was restarted")
		for _, e := range r.Events("busy-step") {
			Assert(t, Text(e, "kind") != "end", "build lane was released to make Go pass")
		}
		t.Logf("RR_GO_CACHE configured=%q effective=%q", r.Env["GOCACHE"], Text(witness[0], "cache"))
		Assert(t, r.Env["GOCACHE"] != "" && filepath.Clean(Text(witness[0], "cache")) == filepath.Clean(r.Env["GOCACHE"]),
			"direct Go QA discarded the caller's shared build cache: configured=%q effective=%q", r.Env["GOCACHE"], Text(witness[0], "cache"))
		Assert(t, r.Env["GOMODCACHE"] != "" && filepath.Clean(Text(witness[0], "module_cache")) == filepath.Clean(r.Env["GOMODCACHE"]),
			"direct Go QA discarded the caller's module cache: configured=%q effective=%q", r.Env["GOMODCACHE"], Text(witness[0], "module_cache"))
	}) {
		return
	}
	_ = os.WriteFile(release, []byte("released"), 0644)
	results := r.Wait(held)
	Assert(t, len(results) == 1 && Text(results[0], "status") == "pass", "held build did not finish: %v", results)
	// The one-shot ci command intentionally refuses to own a second service
	// in the same home. Finish resident work before exercising that interface.
	r.StopServices()
	if !r.Case("go-failure-has-real-failure-status-and-readable-log", func(t *testing.T) {
		r.Write("qa/mode.txt", "fail\n")
		r.Commit("real Go assertion fails")
		code, reply := r.CI("b", "--workspace", "qa", "--timeout", "60")
		Assert(t, code == 1 && Text(reply, "status") == "fail" && Text(reply, "final") == "fail", "Go failure was misclassified: %d %v", code, reply)
		rows := Rows(reply["go_qa"])
		Assert(t, len(rows) == 1 && Text(rows[0], "status") == "fail", "Go failure row missing: %v", reply)
		Assert(t, strings.Contains(r.Read(Text(rows[0], "log")), "intentional Go QA assertion failure"), "wrong Go failure log")
		code, out, stderr := r.Exec("ci", r.Repo, "--to", "b", "--workspace", "qa", "--timeout", "60")
		Assert(t, code == 1 && strings.Contains(out+stderr, "go test") && strings.Contains(out+stderr, ".log"), "human Go failure omits command/log: %d %s%s", code, out, stderr)
	}) {
		return
	}
	if !r.Case("go-timeout-remains-timeout", func(t *testing.T) {
		r.Write("qa/mode.txt", "hold\n")
		r.Commit("Go waits on an explicit release")
		before := len(goWitnesses(t, r))
		code, reply := r.CI("b", "--workspace", "qa", "--timeout", "4")
		qa, rows := Rows(reply["go_qa"]), goWitnesses(t, r)
		Assert(t, len(rows) == before+1 && Text(rows[before], "mode") == "hold", "deadline fired before the intended Go workload ran: %v", reply)
		Assert(t, len(qa) == 1 && Text(qa[0], "status") == "timeout" && Text(qa[0], "cmd") == "go test -count=1 .", "timeout did not come from go test: %v", reply)
		Assert(t, code == 4 && Text(reply, "final") == "timeout", "Go exceeded caller deadline: %d %v", code, reply)
		Assert(t, reply["dispatch"] == nil, "timed-out Go request dispatched work: %v", reply)
	}) {
		return
	}
}

func assertGoNoRustAuthority(t *testing.T, witness M) {
	t.Helper()
	var authority M
	Assert(t, json.Unmarshal([]byte(Text(witness, "authority")), &authority) == nil && Text(witness, "authority_code") == "1" && authority["allowed"] == false,
		"direct Go QA could authorize native/Rust compilation: %v", witness)
	for _, field := range []string{"jobs", "cargo_jobs", "target", "build"} {
		Assert(t, Text(witness, field) == "", "direct Go QA inherited the Rust lane's %s: %v", field, witness)
	}
}

func TestGoQAProducerIntegrity(t *testing.T) {
	RequireLane(t, "process")
	t.Parallel()
	for _, mode := range []string{"one-shot", "resident"} {
		mode := mode
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := NewRig(t, "admitted")
			qa := makeGoWorkload(r, true)
			r.Write("host/input.txt", "host-v1\n")
			r.Config(M{"env": []string{"RR_QA_WITNESS", "RR_QA_RELEASE", "GOCACHE", "GOMODCACHE"}, "checks": r.FloorChecks(),
				"workspaces": []any{qa, M{"id": "host", "dir": "host", "reads": []string{"host"}, "b": []any{M{"cmd": r.Step("producer", "input.txt", "host.data"), "outputs": []string{"host.data"}}}}}})
			r.Commit("verified host output consumed by Go")
			if mode == "resident" {
				code, stdout, stderr := r.Exec("standin", "install")
				Assert(t, code == 0, "prepare the resident Go QA compiler guards: %d %s%s", code, stdout, stderr)
				r.StartServices()
			}
			run := r.CI
			if mode == "resident" {
				run = r.Run
			}
			code, reply := run("b", "--timeout", "90")
			// Resident run may keep its scheduling status while QA awaits the
			// producer. Observe the actual result rather than accepting status alone.
			Assert(t, code == 0, "producer/Go request failed: %d %v", code, reply)
			Assert(t, len(Rows(reply["jobs"])) == 1, "cold producer was not executed exactly once: %v", reply)
			results := r.Wait(reply)
			Assert(t, len(results) == 1 && Text(results[0], "status") == "pass", "host did not pass: %v", results)
			hostOutput := filepath.Join(Text(results[0], "target"), "host.data")
			Assert(t, r.Read(hostOutput) == "host-v1\n", "declared host output is not the independent producer's bytes")
			rows := Rows(reply["go_qa"])
			Assert(t, len(rows) == 1 && Text(rows[0], "status") == "pass", "verified consumer did not pass: %v", reply)
			witness := goWitnesses(t, r)
			Assert(t, len(witness) == 1 && Text(witness[0], "producer") == "host-v1\n", "consumer read wrong producer output: %v", witness)
			Assert(t, r.Count("producer") == 1, "producer executed more than once")
			code, reply = run("b", "--timeout", "60")
			Assert(t, code == 0 && len(Rows(reply["jobs"])) == 0 && r.Count("producer") == 1, "cached host was rebuilt for Go QA: %d %v", code, reply)
			witness = goWitnesses(t, r)
			Assert(t, len(witness) == 2 && Text(witness[1], "producer") == "host-v1\n", "Go did not execute against cached verified input")
			r.Write("host/input.txt", "host-v2\n")
			r.Commit("producer input changes")
			code, reply = run("b", "--timeout", "60")
			Assert(t, code == 0, "changed producer failed: %d %v", code, reply)
			Assert(t, len(Rows(reply["jobs"])) == 1, "changed producer must return one job: %v", reply)
			results = r.Wait(reply)
			Assert(t, len(results) == 1 && Text(results[0], "status") == "pass", "changed host result missing or failed: %v", results)
			witness = goWitnesses(t, r)
			Assert(t, len(witness) == 3 && Text(witness[2], "producer") == "host-v2\n" && r.Count("producer") == 2, "stale producer consumed after input changed: %v", witness)
			for _, damage := range []string{"corrupted", "deleted"} {
				if !r.Case(damage+"-producer-output-is-repaired-before-consumption", func(t *testing.T) {
					beforeRuns, beforeQA := r.Count("producer"), len(goWitnesses(t, r))
					var err error
					if damage == "corrupted" {
						err = os.WriteFile(hostOutput, []byte("untrusted replacement\n"), 0644)
					} else {
						err = os.Remove(hostOutput)
					}
					Assert(t, err == nil, "damage the owned output: %v", err)
					code, reply := run("b", "--timeout", "60")
					Assert(t, code == 0 && len(Rows(reply["jobs"])) == 1, "damaged producer output was not repaired: %d %v", code, reply)
					results := r.Wait(reply)
					Assert(t, len(results) == 1 && Text(results[0], "status") == "pass", "producer repair failed: %v", results)
					qa := Rows(reply["go_qa"])
					Assert(t, len(qa) == 1 && Text(qa[0], "status") == "pass", "consumer did not pass after repair: %v", reply)
					witness := goWitnesses(t, r)
					Assert(t, r.Count("producer") == beforeRuns+1 && len(witness) == beforeQA+1 && Text(witness[len(witness)-1], "producer") == "host-v2\n",
						"damaged/stale bytes reached Go or duplicate repair executed: %v", witness)
					Assert(t, r.Read(hostOutput) == "host-v2\n", "repair did not restore committed producer bytes")
				}) {
					return
				}
			}
		})
	}
}
