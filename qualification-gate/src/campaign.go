package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"
)

const campaignBudget = buildCapS - 140

// Estimates affect packing only. Each child is a normal, separately recorded
// build. It competes for its own FIFO ticket and enforces its own work cap.
func campaignCosts(repo, sha string, ledger []byte) map[string]float64 {
	costs := map[string]float64{}
	for _, line := range splitLines(string(ledger)) {
		var row M
		if json.Unmarshal([]byte(line), &row) != nil || str(row, "repo") != repo {
			continue
		}
		// Never retry automatically. If a caller explicitly resumes after a
		// cap failure, fit at most half that group into any single request.
		if seconds, _ := num(row, "worked_seconds"); str(row, "status") == "fail" && str(row, "commit") == sha && seconds >= buildCapS {
			members := strings.Fields(str(row, "workspaces"))
			if len(members) > 1 {
				floor := max(90, float64(campaignBudget)/float64(len(members)/2))
				for _, id := range members {
					costs[id] = max(costs[id], floor)
				}
			}
		}
		// Step times and their binaries overlap. Use the larger test estimate.
		sums := map[string][3]float64{}
		for i, field := range []string{"crate_seconds", "test_binary_seconds", "test_seconds"} {
			times, _ := row[field].(M)
			for label := range times {
				id, _, _ := strings.Cut(label, " ")
				id, _, _ = strings.Cut(id, "/")
				if s, ok := num(times, label); ok && s > 0 {
					v := sums[id]
					v[i] += s
					sums[id] = v
				}
			}
		}
		for id, v := range sums {
			// A short test without a compile sample cannot establish a cheap build.
			estimate := v[0] + max(v[1], v[2])
			costs[id] = max(costs[id], estimate, either(v[0] == 0 || v[1]+v[2] == 0, 90.0, 0.0))
		}
	}
	return costs
}

// Reserve time for shared planning, linking and closing the receipt. Keep
// the input order and never divide one package or alter its recipe.
func campaignGroups(ids []string, costs map[string]float64) [][]string {
	var groups [][]string
	used := 0.0
	for _, id := range ids {
		cost := either(costs[id] == 0, 90.0, costs[id])
		if len(groups) == 0 || used+cost > campaignBudget {
			groups = append(groups, nil)
			used = 0
		}
		groups[len(groups)-1] = append(groups[len(groups)-1], id)
		used += cost
	}
	return groups
}

func campaignArgs(repo, sha string, ids []string) []string {
	args := []string{repo, "--commit", sha}
	for _, id := range ids {
		args = append(args, "--workspace", id)
	}
	return args
}

// Re-read all named receipts at the end. No checkpoint, job log or
// estimate grants acceptance. The normal stored path checks artifact bytes,
// test identities and the preflight specific to each member.
func campaignPending(ids []string, sha, tree string, doc M) []string {
	var pending []string
	for _, id := range ids {
		row := resultWorkspace(doc, id)
		proof := row
		if len(ids) == 1 {
			proof = doc
		}
		if str(doc, "commit") != sha || str(doc, "tree") != tree || str(doc, "build_digest") == "" || str(doc, "test_digest") == "" ||
			str(proof, "status") != "pass" || str(proof, "class_a") != "pass" || str(row, "build_status") != "pass" ||
			(str(proof, "tests_status") != "pass" && str(proof, "tests_status") != "not-required") {
			pending = append(pending, id)
		}
	}
	return pending
}

func runCampaign(ids []string, costs map[string]float64, unchanged func() bool, pending func([]string) []string, build func([]string) int) int {
	if len(ids) == 0 || len(setOf(ids)) != len(ids) || !unchanged() {
		return exitUsage
	}
	groups := campaignGroups(pending(ids), costs)
	for i, group := range groups {
		if !unchanged() {
			return exitChanged
		}
		eprint(fmt.Sprintf("campaign request %d/%d: %s", i+1, len(groups), strings.Join(group, " ")))
		if code := build(group); code != exitOK {
			return code
		}
		if !unchanged() {
			return exitChanged
		}
		if len(pending(group)) != 0 {
			eprint("campaign stopped: the request did not leave passing receipts for every member")
			return exitFailed
		}
	}
	if len(pending(ids)) != 0 || !unchanged() {
		eprint("campaign stopped: the final inputs or combined evidence changed")
		return exitFailed
	}
	return exitOK
}

// Wait for the foreground child to release its locks and record its outcome.
// On Windows a stop file predating handler registration is cleared at startup.
// Repeat the request while the child is alive. On Unix signal the process
// handle, so a simultaneously reaped child cannot signal a recycled PID.
func runCampaignChild(child *exec.Cmd) error {
	if stopping.Load() {
		return fmt.Errorf("campaign cancelled")
	}
	if err := child.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-tick.C:
			if stopping.Load() {
				if runtime.GOOS == "windows" {
					stopRun(child.Process.Pid)
				} else {
					_ = child.Process.Signal(syscall.SIGTERM)
				}
			}
		}
	}
}

func cmdCampaign(args []string) int {
	a, err := parseArgs(args, []string{"commit", "workspace"}, nil)
	if err != nil || len(a.pos) > 1 || a.one("commit", "") == "" || len(a.val["workspace"]) == 0 {
		eprint("usage: gate campaign [repo] --commit SHA --workspace ID [--workspace ID ...]")
		return exitUsage
	}
	r, err := beginRun(a)
	if err != nil {
		return refused(a, err)
	}
	if err := notBuiltHere(r.repo, r.cfg.Workspaces...); err != nil {
		return refused(a, err)
	}
	if r.sha != a.one("commit", "") || !commitExists(r.repo, r.sha) || !r.cfg.Parallel || !r.batchRoot() {
		eprint("campaign needs a full commit ID and a parallel resolver 3 workspace")
		return exitUsage
	}
	ids := a.val["workspace"]
	selected, err := r.selected(ids, false)
	if err != nil {
		return refused(a, err)
	}
	for _, ws := range selected {
		if ws.Kind == "node" && len(ws.Inputs) == 0 && len(ws.Build) > 0 {
			continue
		}
		if jointName(ws) == "" || !ws.HostTarget {
			eprint("campaign requires a native Cargo recipe or standalone Node workspace: " + ws.ID)
			return exitUsage
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return exitUsage
	}
	unchanged := func() bool {
		head, err := headOf(r.repo, 0)
		if stopping.Load() || err != nil || head != r.sha || folderProblem(r.repo, r.sha) != "" {
			eprint("campaign cancelled or checkout changed; no further requests")
			return false
		}
		return true
	}
	pending := func(group []string) []string {
		var doc M
		storedReply(append(campaignArgs(r.repo, r.sha, group), "--to", "build"), func(m M) { doc = m })
		return campaignPending(group, r.sha, r.tree, doc)
	}
	build := func(group []string) int {
		child := exec.Command(exe, append([]string{"build"}, campaignArgs(r.repo, r.sha, group)...)...)
		child.Stdout, child.Stderr = os.Stdout, os.Stderr
		if err := runCampaignChild(child); err != nil {
			if child.ProcessState != nil && child.ProcessState.ExitCode() > 0 {
				return child.ProcessState.ExitCode()
			}
			eprint("campaign request failed: " + err.Error())
			return exitFailed
		}
		return exitOK
	}
	raw, err := os.ReadFile(p("logs", "builds.jsonl"))
	if err != nil && !os.IsNotExist(err) {
		eprint("campaign: cannot read timing history, using default estimates: " + err.Error())
	}
	costs := campaignCosts(r.repo, r.sha, raw)
	for _, ws := range selected {
		if ws.Kind == "node" {
			costs[ws.ID] = buildCapS
		} // isolate its setup & recipe
	}
	code := runCampaign(ids, costs, unchanged, pending, build)
	if code == exitOK {
		fmt.Printf("campaign passed: %d workspaces at %s\n", len(ids), r.sha)
	}
	return code
}
