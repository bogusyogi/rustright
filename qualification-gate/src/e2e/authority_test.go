package e2e_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// From acceptance/test_fixes.py (CallerBoundAuthority), ported 11 December 2026. RR-3: the gate allows an
// operation only to a process inside the process tree of the step it started, for that step's job, stage and
// operation, while the step runs. Only the sealed signing program signs.

type authority struct {
	b       *envBox
	answers string         // what each asker was told, a line each
	signer  string         // the sealed script, outside the repository
	cfg     map[string]any // the step list as committed
	sha     string         // the commit
}

func fileSHA(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// asks makes a repository whose b step asks to compile, whose build step asks to sign, and whose package step
// is the sealed signing program: an interpreter (the step helper) and the script it runs, both pinned.
func asks(t *testing.T, sealedDigest, interpreterDigest string) *authority {
	t.Helper()
	b := newBox(t)
	a := &authority{b: b, answers: filepath.Join(b.tmp, "answers.jsonl"), signer: filepath.Join(b.tmp, "sealed", "sign.sealed")}
	_ = os.MkdirAll(filepath.Dir(a.signer), 0o755)
	if err := os.WriteFile(a.signer, []byte("signer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if sealedDigest == "" {
		sealedDigest = fileSHA(t, a.signer)
	}
	if interpreterDigest == "" {
		interpreterDigest = fileSHA(t, testStepBin)
	}
	b.write("ws1/src.txt", "one\n")
	a.cfg = map[string]any{
		"checks": []any{map[string]any{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []any{map[string]any{"id": "ws1", "dir": "ws1", "reads": []any{"ws1"},
			"b":     []any{stepCmd("ask", b.bin, "compile", a.answers)},
			"build": []any{stepCmd("ask", b.bin, "sign", a.answers)},
			"package": []any{map[string]any{"cmd": plainWords(testStepBin, a.signer, b.bin, "sign", a.answers),
				"signs": []any{map[string]any{"program": testStepBin, "sha256": interpreterDigest},
					map[string]any{"program": a.signer, "sha256": sealedDigest}}}}}},
	}
	a.sha = a.commit("asks")
	return a
}

// plainWords is a command as a step that signs must be written: words, each in plain double quotes, nothing for a
// shell to read. (stepCmd writes a Windows path with its backslashes doubled, which a shell takes and the gate's
// own reading of plain words does not.)
func plainWords(words ...string) string {
	return `"` + strings.Join(words, `" "`) + `"`
}

func (a *authority) ws() map[string]any { return a.cfg["workspaces"].([]any)[0].(map[string]any) }
func (a *authority) packageStep() map[string]any {
	return a.ws()["package"].([]any)[0].(map[string]any)
}

func (a *authority) commit(msg string) string {
	a.b.writeConfig(a.cfg)
	return a.b.commit(msg)
}

func (a *authority) answered(t *testing.T) (out []map[string]any) {
	t.Helper()
	raw, _ := os.ReadFile(a.answers)
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			t.Fatalf("the answers: %q", raw)
		}
		out = append(out, m)
	}
	return out
}

func (a *authority) packaged(t *testing.T) (map[string]any, []map[string]any) {
	t.Helper()
	_, reply := a.b.runJSON("package", "--workspace", "ws1")
	if reply["status"] != "queued" {
		t.Fatalf("the request: %v", reply)
	}
	_, results := a.b.waitJobs(reply)
	return reply, results
}

func reasonOf(answer map[string]any) string {
	reason, _ := answer["answer"].(map[string]any)["reason"].(string)
	return reason
}

func problemsOf(reply map[string]any) (out []string) {
	for _, p := range reply["problems"].([]any) {
		out = append(out, p.(string))
	}
	return out
}

func TestAuthorityASigningStepIsPlainWordsNamingTheSealedProgram(t *testing.T) {
	a := asks(t, "", "")
	signer := a.packageStep()["cmd"].(string)
	a.b.startService("serve")
	for _, cmd := range []string{
		signer + " && " + plainWords(testStepBin, "ask", "x", "sign", "y"),          // a shell would run a second program
		plainWords(testStepBin) + " ask " + signer[len(plainWords(testStepBin))+1:], // not the sealed program that is run
	} {
		a.packageStep()["cmd"] = cmd
		a.commit("a signing step that is not plain")
		_, reply := a.b.runJSON("package", "--workspace", "ws1")
		if reply["status"] != "bad-config" || !strings.Contains(strings.Join(problemsOf(reply), " "), "run without a shell") {
			t.Fatalf("%s\nwas taken as a signing step: %v", cmd, reply)
		}
	}
}

func (a *authority) theSignerNeverRan(t *testing.T, results []map[string]any) map[string]any {
	t.Helper()
	pack := stepNamed(results[0], "package:1")
	if results[0]["status"] != "fail" || pack == nil || pack["status"] != "fail" || pack["reason"] != "not-the-sealed-signer" {
		t.Fatalf("the job: %v", results[0])
	}
	var ops []string
	for _, answer := range a.answered(t) {
		ops = append(ops, answer["op"].(string))
	}
	if fmt.Sprint(ops) != "[compile sign]" { // the b step and the build step asked; the signer never ran
		t.Fatalf("who asked: %v", ops)
	}
	return pack
}

func TestAuthorityASigningProgramThatIsNotTheSealedOneDoesNotRun(t *testing.T) {
	a := asks(t, strings.Repeat("0", 64), "")
	a.b.startServices()
	_, results := a.packaged(t)
	a.theSignerNeverRan(t, results)
}

func TestAuthorityAnInterpreterThatIsNotPinnedIsRefused(t *testing.T) {
	// A script's interpreter is the process the gate starts and lets sign, so 'signs' must pin it too, not
	// leave it to whatever is first on PATH.
	a := asks(t, "", "")
	a.packageStep()["signs"] = a.packageStep()["signs"].([]any)[1]
	a.commit("the sealed script pinned, its interpreter not")
	a.b.startService("serve")
	_, reply := a.b.runJSON("package", "--workspace", "ws1")
	if reply["status"] != "bad-config" || !strings.Contains(strings.Join(problemsOf(reply), " "), "the programs 'signs' pins as its first words") {
		t.Fatalf("an interpreter that is not pinned: %v", reply)
	}
}

func TestAuthorityAnInterpreterThatIsNotThePinnedOneDoesNotRun(t *testing.T) {
	a := asks(t, "", strings.Repeat("0", 64))
	a.b.startServices()
	_, results := a.packaged(t)
	if pack := a.theSignerNeverRan(t, results); !strings.Contains(pack["tail"].(string), testStepBin) {
		t.Fatalf("the step's log does not name the interpreter: %v", pack["tail"])
	}
}

func TestAuthoritySignsIsOnlyForAPackageStepWithAnAbsoluteProgram(t *testing.T) {
	a := asks(t, "", "")
	var inBuild map[string]any
	raw, _ := json.Marshal(a.packageStep())
	_ = json.Unmarshal(raw, &inBuild)
	a.ws()["build"] = []any{inBuild}
	a.packageStep()["signs"].([]any)[1].(map[string]any)["program"] = "sealed/sign.sealed"
	a.commit("signs in the wrong places")
	a.b.startServices()
	_, reply := a.b.runJSON("package", "--workspace", "ws1")
	if reply["status"] != "bad-config" {
		t.Fatalf("signs in the wrong places: %v", reply)
	}
	refused := map[string]bool{}
	for _, p := range problemsOf(reply) {
		if strings.Contains(p, "'signs'") {
			refused[strings.SplitN(p, ":", 2)[0]] = true
		}
	}
	var where []string
	for w := range refused {
		where = append(where, w)
	}
	sort.Strings(where)
	if fmt.Sprint(where) != "[workspaces[0].build[0] workspaces[0].package[0]]" {
		t.Fatalf("where 'signs' was refused: %v\n%v", where, problemsOf(reply))
	}
}
