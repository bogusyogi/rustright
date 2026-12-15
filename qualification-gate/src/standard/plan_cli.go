package main

import (
	"encoding/json"
	"os"
)

// The legacy single-path form remains the gate's standard check. The plan
// operations read a full Git object ID, never a mutable HEAD or a work tree.
func planCLI(args []string) int {
	reply := map[string]any{"ok": true, "valid": true, "work_started": false}
	fail := func(problem *finding) int {
		reply["ok"], reply["valid"], reply["errors"] = false, false, []finding{*problem}
		_ = json.NewEncoder(os.Stdout).Encode(reply)
		return 1
	}
	arity := map[string]int{"plan": 3, "verify-plan": 4, "generate-workflow": 5, "verify-workflow": 5, "check-outcomes": 4}
	if len(args) == 0 || arity[args[0]] != len(args) {
		return fail(issue("USAGE", "gate-standard plan|verify-plan|generate-workflow|verify-workflow|check-outcomes REPO SHA [PLAN [WORKFLOW] | OUTCOMES]"))
	}
	pin, err := pinnedStandard()
	if err != nil {
		return fail(issue("STANDARD_REQUIRED", err.Error()))
	}
	source := sourceFiles{repo: args[1], sha: args[2]}
	p, problem := source.discover(pin)
	if problem != nil {
		return fail(problem)
	}
	switch args[0] {
	case "plan":
		reply["plan"] = p
	case "check-outcomes":
		problem = p.checkOutcomes(args[3])
	default:
		if problem = readPlan(args[3], p); problem != nil {
			return fail(problem)
		}
		switch args[0] {
		case "generate-workflow":
			problem = p.writeWorkflow(args[4])
		case "verify-workflow":
			data, err := os.ReadFile(args[4])
			if err != nil {
				return fail(issue("WORKFLOW_READ_FAILED", err.Error()))
			}
			problem = p.verifyWorkflow(data)
		}
	}
	if problem != nil {
		return fail(problem)
	}
	if err := json.NewEncoder(os.Stdout).Encode(reply); err != nil {
		return 2
	}
	return 0
}
