package e2e_test

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// From acceptance/test_fixes.py (NativeBuildTools), ported 11 December 2026. RR-7 (a) and (b): xcodebuild,
// gradle, cmake, Clang and MSVC run only inside a gate step that may compile, and while they run they hold a
// token of the machine's one allowance.

type nativeBox struct {
	*envBox
	real  string // where the real tools are
	log   string // a file for each time a real tool started or ended
	cmake string // the gate's stand-in for cmake
}

// pathOf is the name PATH has in this box's environment (Windows may spell it Path) and its value.
func pathOf(b *envBox) (string, string) {
	for k, v := range b.env {
		if strings.EqualFold(k, "PATH") {
			return k, v
		}
	}
	return "PATH", ""
}

func withPathFirst(b *envBox, dirs ...string) []string {
	key, value := pathOf(b)
	env := []string{key + "=" + strings.Join(append(dirs, value), string(os.PathListSeparator))}
	for k, v := range b.env {
		if k != key {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func newNativeBox(t *testing.T) *nativeBox {
	t.Helper()
	b := newBox(t)
	n := &nativeBox{envBox: b, real: filepath.Join(b.tmp, "realbin"), log: filepath.Join(b.tmp, "tool.log")}
	_ = os.MkdirAll(n.real, 0o755)
	_ = os.MkdirAll(n.log, 0o755)
	tool, err := os.ReadFile(testStepBin)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cmake", "clang", "swift"} {
		if err := os.WriteFile(filepath.Join(n.real, name+exeExt), tool, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	key, value := pathOf(b)
	b.env[key] = n.real + string(os.PathListSeparator) + value
	b.env["TOOLLOG"] = n.log
	if code, out, errOut := b.gate("standin", "install"); code != 0 {
		t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
	}
	n.cmake = filepath.Join(b.home, "bin", "native", "cmake"+exeExt)
	return n
}

// runs is what the real tools noted, oldest first: kind, time, tool, pid.
func (n *nativeBox) runs() (lines [][]string) {
	entries, _ := os.ReadDir(n.log)
	for _, e := range entries {
		raw, _ := os.ReadFile(filepath.Join(n.log, e.Name()))
		if f := strings.Fields(string(raw)); len(f) == 4 {
			lines = append(lines, f)
		}
	}
	sort.Slice(lines, func(i, j int) bool {
		a, _ := strconv.ParseFloat(lines[i][1], 64)
		b, _ := strconv.ParseFloat(lines[j][1], 64)
		return a < b
	})
	return lines
}

func (n *nativeBox) started() (names []string) {
	for _, r := range n.runs() {
		if r[0] == "start" {
			names = append(names, r[2])
		}
	}
	return names
}

func (n *nativeBox) config(steps func(ws string) map[string]any, extraChecks ...map[string]any) {
	n.write("ws1/src.txt", "one\n")
	n.write("wb/src.txt", "two\n")
	var workspaces []map[string]any
	for _, ws := range []string{"ws1", "wb"} {
		w := map[string]any{"id": ws, "dir": ws, "reads": []string{ws}, "b": []string{stepCmd("pass")}}
		for k, v := range steps(ws) {
			w[k] = v
		}
		workspaces = append(workspaces, w)
	}
	n.writeConfig(map[string]any{"env": []string{"TOOLLOG"},
		"checks":     append([]map[string]any{{"id": "ok", "cmd": stepCmd("pass")}}, extraChecks...),
		"workspaces": workspaces})
	n.commit("native tools")
}

// fromAShell runs a tool's stand-in as a shell with the stand-ins first on its PATH would.
func (n *nativeBox) fromAShell(tool string, args ...string) (int, string, string) {
	standins := filepath.Join(n.home, "bin", "native")
	c := exec.Command(filepath.Join(standins, tool+exeExt), args...)
	c.Env, c.Dir = withPathFirst(n.envBox, standins), n.tmp
	var out, errOut bytes.Buffer
	c.Stdout, c.Stderr = &out, &errOut
	_ = c.Run()
	return c.ProcessState.ExitCode(), out.String(), errOut.String()
}

func (n *nativeBox) refusedFromAShell(t *testing.T, tool string, args ...string) {
	t.Helper()
	code, out, errOut := n.fromAShell(tool, args...)
	if code != 1 || !strings.Contains(errOut, "only allowed inside a gate step") || len(n.runs()) != 0 {
		t.Fatalf("%s %v straight from a shell: %d %s%s; the real tool ran: %v", tool, args, code, out, errOut, n.runs())
	}
}

func TestNativeAToolIsRefusedOutsideAStepThatMayCompile(t *testing.T) {
	n := newNativeBox(t)
	n.refusedFromAShell(t, "cmake", "--build", ".") // straight from a shell, with the stand-ins first on the PATH
	// a question about the tool is not a build
	if code, out, errOut := n.fromAShell("cmake", "--version"); code != 0 || strings.TrimSpace(out) != "fake tool 1.0" {
		t.Fatalf("cmake --version: %d %s%s", code, out, errOut)
	}
	// in a Class A check, and in a test step, it is refused; in a build step it runs
	steps := func(ws string) map[string]any {
		if ws == "ws1" {
			return map[string]any{"b": []string{"cmake --build ."}, "tests": []string{"cmake --build ."}}
		}
		return nil
	}
	n.config(steps, map[string]any{"id": "native", "cmd": "cmake --build ."})
	n.startServices()
	_, reply := n.runJSON("check")
	checks, _ := classA(reply)
	var native map[string]any
	for _, c := range checks {
		if c["id"] == "native" {
			native = c
		}
	}
	if reply["status"] != "class-a-failed" || native["status"] != "fail" || !strings.Contains(native["tail"].(string), "cmake is only allowed inside a gate step") {
		t.Fatalf("a Class A check that builds: %v", reply)
	}
	if ran := n.runs(); len(ran) != 0 {
		t.Fatalf("a Class A check ran a native build: %v", ran)
	}
	n.config(steps)
	_, reply = n.runJSON("b", "--workspace", "ws1")
	_, results := n.waitJobs(reply)
	if len(results) != 1 {
		t.Fatalf("the request: %v", reply)
	}
	var ran []string
	for _, s := range results[0]["steps"].([]any) {
		ran = append(ran, fmt.Sprint(s.(map[string]any)["name"], " ", s.(map[string]any)["status"]))
	}
	if fmt.Sprint(ran) != "[b:1 pass test:1 fail]" {
		t.Fatalf("the job's steps: %v", results[0])
	}
	if started := n.started(); len(started) != 1 { // the build step's, not the tests'
		t.Fatalf("the real tool started: %v", n.runs())
	}
	if log, _ := os.ReadFile(filepath.Join(n.home, "logs", "refused.log")); !strings.Contains(string(log), "tool=cmake") {
		t.Fatalf("the refusal log: %q", log)
	}
}

func TestNativeTheStandInsOfTwoHomesDoNotStartEachOther(t *testing.T) {
	// INSTALL step 7 with `gate ci` puts a second home's stand-ins on the PATH. Each took the other for the
	// real tool, without end.
	n := newNativeBox(t)
	other := filepath.Join(n.tmp, "other-home")
	install := exec.Command(n.bin, "standin", "install")
	install.Env = append(n.envList(), "GATE_HOME="+other)
	if raw, err := install.CombinedOutput(); err != nil {
		t.Fatalf("gate standin install in a second home: %v\n%s", err, raw)
	}
	c := exec.Command(n.cmake, "--version")
	c.Env = withPathFirst(n.envBox, filepath.Join(other, "bin", "native"), filepath.Join(n.home, "bin", "native"))
	var out, errOut bytes.Buffer
	c.Stdout, c.Stderr = &out, &errOut
	apart(c)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- c.Wait() }()
	select {
	case <-ended:
	case <-time.After(60 * time.Second):
		killAll(c)
		<-ended
		t.Fatal("the stand-ins of the two homes were still starting each other after a minute")
	}
	if c.ProcessState.ExitCode() != 0 || strings.TrimSpace(out.String()) != "fake tool 1.0" {
		t.Fatalf("cmake --version with two homes' stand-ins on the PATH: %d %s%s", c.ProcessState.ExitCode(), out.String(), errOut.String())
	}
}

func TestNativeSwiftPMIsANativeBuildToolToo(t *testing.T) {
	// rightkit#2146: swift build compiles, and swiftc under it is started by full path, so swift itself is
	// the door
	n := newNativeBox(t)
	n.refusedFromAShell(t, "swift", "build")
	n.config(func(ws string) map[string]any {
		if ws == "ws1" {
			return map[string]any{"b": []string{"swift build"}}
		}
		return nil
	})
	n.startServices()
	_, reply := n.runJSON("b", "--workspace", "ws1")
	if code, results := n.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("a b step that runs swift build: %d %v", code, results)
	}
	if started := n.started(); fmt.Sprint(started) != "[swift]" {
		t.Fatalf("the real tools that started: %v", started)
	}
}

func TestNativeAToolRunsOnABudgetOfOne(t *testing.T) {
	// one core in the budget: the job's own place is all a native tool needs
	n := newNativeBox(t)
	n.config(func(ws string) map[string]any {
		return map[string]any{"b": []string{"cmake --build ."}, "timeout_s": 20}
	})
	n.env["GATE_CORE_SHARE"] = fmt.Sprint(1.01 / float64(runtime.NumCPU()))
	n.startServices()
	_, reply := n.runJSON("b", "--workspace", "ws1")
	if code, results := n.waitJobs(reply); code != 0 || results[0]["status"] != "pass" {
		t.Fatalf("a native tool on a budget of one: %d %v", code, results)
	}
}

func TestNativeToolsOfTwoJobsShareTheOneAllowance(t *testing.T) {
	// a budget of two and two jobs: each tool runs on its own job's place, so the two may run at once and
	// nothing waits; the compiler that one of them starts runs on the same place, or it would wait for ever
	most := 0.8 // D41, Dell and Mac; a cloud machine may use every core (DECISIONS.md, 10 December)
	if runtime.GOOS == "linux" || os.Getenv("GITHUB_ACTIONS") == "true" {
		most = 1.0
	}
	if int(float64(runtime.NumCPU())*most) < 2 {
		t.Skip("this machine's share of its cores is not a budget of two")
	}
	n := newNativeBox(t)
	n.config(func(ws string) map[string]any {
		if ws == "ws1" {
			return map[string]any{"b": []string{"cmake --build . nested"}}
		}
		return map[string]any{"b": []string{"cmake --build ."}}
	})
	n.env["GATE_CORE_SHARE"] = fmt.Sprint(2.01 / float64(runtime.NumCPU()))
	n.startServices()
	_, reply := n.runJSON("b")
	if len(jobIDs(reply)) != 2 {
		t.Fatalf("the request: %v", reply)
	}
	code, results := n.waitJobs(reply)
	if code != 0 {
		t.Fatalf("the two jobs: %v", results)
	}
	span := func(r map[string]any) (float64, float64) { return r["started"].(float64), r["ended"].(float64) }
	s0, e0 := span(results[0])
	s1, e1 := span(results[1])
	if !(s0 < e1 && s1 < e0) {
		t.Fatalf("the two jobs did not run at the same time: %v-%v and %v-%v", s0, e0, s1, e1)
	}
	started := n.started()
	sort.Strings(started)
	if fmt.Sprint(started) != "[clang cmake cmake]" {
		t.Fatalf("the real tools that started: %v", n.runs())
	}
	began, ended := map[string]bool{}, map[string]bool{}
	for _, r := range n.runs() {
		if r[2] == "cmake" {
			map[string]map[string]bool{"start": began, "end": ended}[r[0]][r[3]] = true
		}
	}
	// one outermost tool for each of the two jobs, and no third: the budget is two
	if len(began) != 2 || len(ended) != 2 {
		t.Fatalf("the outermost tools: %v", n.runs())
	}
}
