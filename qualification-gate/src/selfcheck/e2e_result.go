package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// Verify the events for one Linux partition independently of go test's exit.
// Go can exit zero when a build tag hides a selected test, or when a required
// test skips. The source inventory and the passing top-level set must agree.
func verifyE2EPart(input io.Reader, names []string) error {
	if len(names) == 0 {
		return fmt.Errorf("empty E2E partition")
	}
	states := make(map[string]string, len(names))
	for _, name := range names {
		if name == "" || states[name] != "" {
			return fmt.Errorf("empty or duplicate test %q", name)
		}
		states[name] = "pending"
	}
	active := map[string]int{}
	dec := json.NewDecoder(input)
	finished := false
	for {
		var event struct{ Package, Test, Action string }
		if err := dec.Decode(&event); err == io.EOF {
			break
		} else if err != nil {
			return fmt.Errorf("unreadable Go result: %w", err)
		}
		if finished || event.Package != "gate/e2e" {
			return fmt.Errorf("unexpected E2E package or event after completion: %+v", event)
		}
		switch event.Action {
		case "skip", "fail", "build-fail":
			return fmt.Errorf("required E2E result %q was %s", event.Test, event.Action)
		case "pass", "run":
			if event.Test == "" && event.Action == "pass" {
				finished = true
				continue
			}
			root, _, child := strings.Cut(event.Test, "/")
			state := states[event.Test]
			if child {
				if states[root] != "run" {
					return fmt.Errorf("subtest without active parent: %s", event.Test)
				}
				if state == "" && event.Action == "run" {
					state = "pending"
					active[root]++
				} else if state == "run" && event.Action == "pass" {
					active[root]--
				}
			} else if event.Action == "pass" && active[root] != 0 {
				return fmt.Errorf("unfinished subtests of %s", root)
			}
			if !(state == "pending" && event.Action == "run" || state == "run" && event.Action == "pass") {
				return fmt.Errorf("unexpected %s for %s (state %q)", event.Action, event.Test, state)
			}
			states[event.Test] = event.Action
		}
	}
	for _, name := range names {
		if states[name] != "pass" {
			return fmt.Errorf("missing terminal pass for %s (state %s)", name, states[name])
		}
	}
	if !finished {
		return fmt.Errorf("missing E2E package pass")
	}
	return nil
}
