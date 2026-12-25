package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Gate sends only expected_sha, expected_tree and request_id. A missing
// required input is a deterministic admission failure, not a failure to
// discover after Class A work and an attempted dispatch.
func TestCIAdmissionChecksRequiredInputsGateDoesNotSupply(t *testing.T) {
	for _, c := range []struct {
		name, properties string
		dispatch         bool
	}{
		{"required_without_default", "        required: true\n", false},
		{"optional", "        required: false\n", true},
		{"required_with_default", "        required: true\n        default: verification\n", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			j := newJourney(t)
			gh, callLog := j.installMockGH()
			j.git("remote", "add", "origin", "https://github.com/example/app.git")
			j.write("src.txt", "fixture\n")
			j.writeConfig(map[string]any{
				"checks": []map[string]any{check("class-a", j.note("class-a"))},
				"workspaces": []map[string]any{space("ws", map[string]any{
					"build": []string{stepCmd("pass")}, "tests": []string{stepCmd("pass")},
				})},
				"ci": map[string]any{"workflow": "ci.yml"},
			})
			extra := "      verification_mode:\n        type: string\n" + c.properties
			j.write(".github/workflows/ci.yml", strings.Replace(startableWorkflow, "jobs:\n", extra+"jobs:\n", 1))
			sha := j.commit("manual workflow with a fourth input")
			if err := os.WriteFile(filepath.Join(gh, "gh-run"), []byte("completed "+sha+" success\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if !c.dispatch {
				// Simulate the service refusing a dispatch that omits this required input;
				// exit 2 alone cannot distinguish the late rejection from Gate admission.
				if err := os.WriteFile(filepath.Join(gh, "gh-dispatch-fails"), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			code, doc := gateJSON(t, j.envBox, "remote", "--json")
			sent := strings.Count(readOr(callLog), "/dispatches")
			if c.dispatch {
				if code != 0 || doc["status"] != "pass" || sent != 1 || j.noted() != "class-a" {
					t.Fatalf("the permitted input should not stop a real admission: exit=%d doc=%v preflight=%q dispatches=%d", code, doc, j.noted(), sent)
				}
				return
			}
			if code != 2 || doc["status"] != "refused" || !strings.Contains(fmt.Sprint(doc["error"]), "verification_mode") ||
				sent != 0 || j.noted() != "" {
				t.Fatalf("name the unsupplied required input before Class A or dispatch: exit=%d doc=%v preflight=%q dispatches=%d", code, doc, j.noted(), sent)
			}
		})
	}
}
