package discover

import (
	"strings"
	"testing"
)

// A broken member below a shared pnpm lock used to drop out of the plan.
func TestPackageManifestCannotSilentlyDropChecks(t *testing.T) {
	const member = "packages/release/package.json"
	files := kv(".gate.toml", "", "package.json", "{}", "pnpm-lock.yaml", "lockfileVersion: '9.0'")
	for _, broken := range []string{
		`{"name":"release" "scripts":{"lint":"eslint ."}}`,
		`{"scripts":{"typecheck":42}}`,
		`null`,
		`[]`,
		"",
	} {
		files[member] = broken
		set, read := repo(files)
		plan, _, _, err := Discover(set, read)
		if err == nil || !strings.Contains(err.Error(), member) || plan != "" {
			t.Errorf("expected a refusal naming %s for %q, got %v and %q", member, broken, err, plan)
		}
	}
	files[member] = `{"scripts":{"lint":"eslint .","typecheck":"tsc --noEmit"}}`
	files["fixtures/package.json"] = "{"
	files["testdata/package.json"] = "{"
	files[".gate.toml"] = `exclude = ["outside"]`
	files["outside/package.json"] = "{"
	doc, _, _ := run(t, files)
	wantIn(t, "checks", checkIDs(doc), "lint-packages-release", "types-packages-release")
	delete(files, "pnpm-lock.yaml")
	files[member] = "{"
	run(t, files) // No pnpm lint or typecheck can be discovered without a lock.
}
