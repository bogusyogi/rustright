package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

const reusableWorkflow = "bogusyogi/rustright/.github/workflows/gate-reusable.yml@"

func (p compilePlan) outcomes() []string {
	var names []string
	for _, n := range p.Nodes {
		if n.Effect == "test" {
			names = append(names, n.ID)
		}
	}
	slices.Sort(names)
	return names
}

func (p compilePlan) checkOutcomes(encoded string) *finding {
	var ids []string
	if err := json.Unmarshal([]byte(encoded), &ids); err != nil || !slices.Equal(ids, p.outcomes()) || len(ids) == 0 {
		return issue("REQUIRED_ACTION_MISSING", "caller outcomes do not match the selected test workspaces")
	}
	return nil
}

// Only the pinned revision and restricted workspace IDs may vary. App text is
// never copied into a shell snippet, an expression or a permissions field.
func (p compilePlan) workflow() []byte {
	outcomes, _ := json.Marshal(p.outcomes())
	return fmt.Appendf(nil, `name: RustRight compile
run-name: RustRight compile ${{ inputs.request_id }}
on:
  workflow_dispatch:
    inputs:
      expected_sha:
        type: string
        required: true
      expected_tree:
        type: string
        required: true
      request_id:
        type: string
        required: true
permissions:
  contents: read
jobs:
  qualify:
    uses: %s%s
    with:
      expected_sha: ${{ inputs.expected_sha }}
      expected_tree: ${{ inputs.expected_tree }}
      request_id: ${{ inputs.request_id }}
      engine_sha: '%s'
      required_outcomes: '%s'
`, reusableWorkflow, p.Standard.Revision, p.Standard.Revision, outcomes)
}

// Flatten the canonical block mappings or the JSON subset of YAML to explain
// drift. This is deliberately not a YAML parser. The only acceptance path is
// the exact byte comparison in verifyWorkflow.
func workflowFields(data []byte) map[string]string {
	fields := map[string]string{}
	var object map[string]any
	if json.Unmarshal(data, &object) == nil {
		var walk func(string, map[string]any)
		walk = func(prefix string, values map[string]any) {
			for key, value := range values {
				name := prefix + key
				fields[name] = fmt.Sprint(value)
				if children, ok := value.(map[string]any); ok {
					walk(name+".", children)
				}
			}
		}
		walk("", object)
		return fields
	}
	var stack []string
	for _, line := range strings.Split(string(data), "\n") {
		clean := strings.TrimLeft(line, " ")
		level := (len(line) - len(clean)) / 2
		key, value, ok := strings.Cut(clean, ":")
		if !ok || level > len(stack) {
			continue
		}
		stack = append(stack[:level], key)
		fields[strings.Join(stack, ".")] = strings.Trim(strings.TrimSpace(value), "'")
	}
	return fields
}

func (p compilePlan) verifyWorkflow(data []byte) *finding {
	if bytes.Equal(data, p.workflow()) {
		return nil
	}
	fields := workflowFields(data)
	if _, found := fields["on.workflow_dispatch"]; !found {
		return issue("AUTOMATIC_TRIGGER", "dispatch required")
	}
	for name := range fields {
		if strings.HasPrefix(name, "on.") && strings.Split(name, ".")[1] != "workflow_dispatch" {
			return issue("AUTOMATIC_TRIGGER", name)
		}
		if strings.HasPrefix(name, "permissions.") && name != "permissions.contents" || strings.Contains(name, ".permissions.") {
			return issue("PERMISSIONS_TOO_BROAD", name)
		}
	}
	if fields["permissions.contents"] != "read" {
		return issue("PERMISSIONS_TOO_BROAD", "contents: read required")
	}
	const job = "jobs.qualify."
	if fields[job+"uses"] != reusableWorkflow+p.Standard.Revision || fields[job+"with.engine_sha"] != p.Standard.Revision {
		return issue("ENGINE_PIN_MISMATCH", "wrong reusable workflow or engine revision")
	}
	for _, input := range ciInputs {
		decl := "on.workflow_dispatch.inputs." + input + "."
		if fields[decl+"required"] != "true" || fields[decl+"type"] != "string" || fields[job+"with."+input] != "${{ inputs."+input+" }}" {
			return issue("SOURCE_BINDING_MISSING", input)
		}
	}
	if err := p.checkOutcomes(fields[job+"with.required_outcomes"]); err != nil {
		return err
	}
	return issue("WORKFLOW_DRIFT", "expected exactly the generated caller")
}

func (p compilePlan) writeWorkflow(file string) *finding {
	data := p.workflow()
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if os.IsExist(err) {
		info, statErr := os.Lstat(file)
		if statErr == nil && info.Mode().IsRegular() {
			if old, readErr := os.ReadFile(file); readErr == nil {
				return p.verifyWorkflow(old)
			}
		}
	}
	if err != nil {
		return issue("WORKFLOW_WRITE_FAILED", err.Error())
	}
	_, err = f.Write(data)
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return issue("WORKFLOW_WRITE_FAILED", err.Error())
	}
	return nil
}
