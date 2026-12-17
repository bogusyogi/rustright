package main

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

const standardCheck = `{"id": "standard", "standard": true}`

// G16 (reviewer O24): a check that waits for a place while every place is taken stops waiting at its request's
// deadline, and is given no place and no time after it.
func TestASlotWaitEndsAtTheDeadline(t *testing.T) {
	slotMu.Lock()
	held := slotActive
	slotActive = budgetNow() // every place taken, past the deadline
	slotMu.Unlock()
	defer func() { slotMu.Lock(); slotActive = held; slotMu.Unlock() }()
	began := now()
	if takeSlot(began + 0.3) {
		t.Fatal("a place was given while all were taken")
	}
	if waited := now() - began; waited < 0.3 || waited > 2 {
		t.Fatalf("the wait ended after %.2f s, not at its deadline", waited)
	}
	if takeSlot(now() - 1) {
		t.Fatal("a request past its deadline was given a place")
	}
}

// A Go workspace (agreed with RightKit, 13 December) pins its toolchain exactly; a kind that is neither cargo nor
// go, or a toolchain on a workspace that is not Go, is refused.
func TestAGoWorkspacePinsItsToolchainExactly(t *testing.T) {
	for ws, ok := range map[string]bool{
		`{"id": "w", "dir": "qa/go", "kind": "go", "toolchain": "go1.24.4", "tests": ["go test ./gateoutput"]}`: true,
		`{"id": "w", "dir": "qa/go", "kind": "go", "toolchain": "go1.24", "tests": ["go test ./..."]}`:          false,
		`{"id": "w", "dir": "qa/go", "kind": "go", "tests": ["go test ./..."]}`:                                 false,
		`{"id": "w", "dir": "qa/go", "kind": "python", "b": ["x"]}`:                                             false,
		`{"id": "w", "dir": "app", "toolchain": "go1.24.4", "b": ["cargo check --release"]}`:                    false,
		`{"id": "w", "dir": "app", "kind": "cargo", "b": ["cargo check --release"]}`:                            true,
	} {
		_, err := parseConfig(`{"checks": [`+standardCheck+`], "workspaces": [`+ws+`]}`, "gate.json")
		if (err == nil) != ok {
			t.Errorf("%s: %v, want accepted %v", ws, err, ok)
		}
	}
}

// leaseFor makes GATE_LEASE name a lease of this kind for the test: "" none; "check" or "compile", live and bound to
// this process's tree; "stale", named but gone; "foreign", a check lease bound to a process this one is not inside.
func leaseFor(t *testing.T, kind string) {
	t.Helper()
	name := randomHex(16)
	t.Setenv("GATE_LEASE", either(kind == "", "", name))
	root := os.Getpid()
	switch kind {
	case "", "stale":
		return
	case "foreign":
		kind, root = "check", 2147480000 // no process: this one is inside no such tree
	}
	if err := writeJSON(p("leases", name), M{"job": "t", "stage": kind, "ops": []string{kind}, "root": root,
		"root_started": strconv.FormatInt(started(root), 10)}); err != nil {
		t.Fatal(err)
	}
}

// Inputs (agreed with RightKit, 13 December): a Go workspace names another workspace's declared output, its {exe}
// suffix expanded as the producer's is; anything else (no such output, a producer with inputs of its own, itself,
// a workspace that is not Go, a malformed entry) is refused before anything runs.
func TestAWorkspacesInputsAreOutputsAnotherDeclares(t *testing.T) {
	hosts := `{"id": "qa-hosts", "dir": "qa/hosts", "b": ["cargo build --release"], "package": [{"cmd": "x", "outputs": ["release/host{exe}"]}]}`
	goWS := func(inputs string) string {
		return `{"id": "qa-go", "dir": "qa/go", "kind": "go", "toolchain": "go1.27.5", "inputs": ` + inputs +
			`, "tests": ["go test ./a"]}`
	}
	twice := `{"id": "qa-hosts", "dir": "qa/hosts", "b": [{"cmd": "x", "outputs": ["release/host{exe}"]}], "package": [{"cmd": "x", "outputs": ["release/host{exe}"]}]}`
	if _, err := parseConfig(`{"checks": [`+standardCheck+`], "workspaces": [`+twice+`, `+goWS(`[{"workspace": "qa-hosts", "output": "release/host{exe}"}]`)+`]}`, "gate.json"); err == nil || !strings.Contains(err.Error(), "declared by 2") {
		t.Errorf("an input two of its producer's steps declare: %v", err)
	}
	for ws, ok := range map[string]bool{
		goWS(`[{"workspace": "qa-hosts", "output": "release/host{exe}"}]`):                                          true,
		goWS(`[{"workspace": "qa-hosts", "output": "release/host` + exeSuffix + `"}]`):                              true,
		goWS(`[{"workspace": "qa-hosts", "output": "release/other"}]`):                                              false,
		goWS(`[{"workspace": "nobody", "output": "x"}]`):                                                            false,
		goWS(`[{"workspace": "../qa-hosts", "output": "release/host{exe}"}]`):                                       false,
		goWS(`[{"workspace": "qa/hosts", "output": "release/host{exe}"}]`):                                          false,
		goWS(`[{"workspace": "qa-hosts", "output": "../escape"}]`):                                                  false,
		goWS(`[{"workspace": "qa-hosts", "output": "release/host{exe}", "path": "/x"}]`):                            false,
		`{"id": "w", "dir": "w", "b": ["x"], "inputs": [{"workspace": "qa-hosts", "output": "release/host{exe}"}]}`: false,
	} {
		_, err := parseConfig(`{"checks": [`+standardCheck+`], "workspaces": [`+hosts+`, `+ws+`]}`, "gate.json")
		if (err == nil) != ok {
			t.Errorf("%s: %v, want accepted %v", ws, err, ok)
		}
	}
}

// Mandate RR-04 (Pi's review of 64d95f0e): hosted CI keeps native timeout-minutes of 60 or less on every job, and
// the gate records the workflow's critical path by those limits; it runs no remote cancellation of its own.
func TestAWorkflowIsStartedOnlyWithNativeLimitsAndItsBoundIsKnown(t *testing.T) {
	const w = "jobs:\n  plan:\n    timeout-minutes: 4\n  build:\n    needs: [plan]\n    timeout-minutes: ${{ inputs.x && 20 || 60 }}\n  sum:\n    needs:\n      - build\n      - plan\n    timeout-minutes: 5 # minutes\n"
	if bound, why := workflowBound(w); why != "" || bound != 69 {
		t.Fatalf("the bound of plan 4, build 60, sum 5 in a chain: %d %q", bound, why)
	}
	for _, bad := range []string{"jobs:\n  a:\n    runs-on: x\n", "jobs:\n  a:\n    timeout-minutes: 61\n", "jobs: {}\n", "jobs:\n  a:\n    steps:\n      - timeout-minutes: 5\n"} {
		if _, why := workflowBound(bad); why == "" {
			t.Errorf("startable without native limits: %q", bad)
		}
	}
}

func TestGoQARequiresRunnableTests(t *testing.T) {
	other := "windows"
	if runtime.GOOS == "windows" {
		other = "linux"
	}
	for _, tests := range []string{"", `, "tests":[]`, `, "tests":[{"cmd":"go test .","systems":["` + other + `"]}]`} {
		if _, err := parseConfig(`{"checks":[`+standardCheck+`],"workspaces":[{"id":"qa","dir":"qa","kind":"go","toolchain":"go1.27.5"`+tests+`}]}`, "gate.json"); err == nil || !strings.Contains(err.Error(), "at least one test on this system") {
			t.Errorf("empty Go QA accepted: %s %v", tests, err)
		}
	}
}
