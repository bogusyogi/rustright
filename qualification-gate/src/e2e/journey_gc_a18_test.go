package e2e_test

import (
	"slices"
	"strings"
	"testing"
)

// GC-A18 counts process launches, not plan rows or shared log pointers. The
// second default member enables an extra feature of a common dependency.
func TestJourneyGCA18DeclaredFeatureGroups(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	names := []string{"default_a", "default_b", "explicit_a", "explicit_b"}
	shared := j.ownCrate("shared")
	ids := make([]string, len(names))
	plan := "parallel_tests = true\n"
	for i, name := range names {
		ids[i] = j.ownCrate(name)
		enabled, guard := "", "#[cfg(feature = \"declared\")]\ncompile_error!(\"default member received another package feature\");\n\n"
		declared := "\n[features]\ndeclared = []\n"
		if i == 1 {
			enabled = ", features = [\"extra\"]"
		}
		if i >= 2 {
			plan += "[workspace." + ids[i] + "]\nfeatures = \"declared\"\n"
			guard = "#[cfg(not(feature = \"declared\"))]\ncompile_error!(\"declared feature missing\");\n\n"
		}
		j.write(name+"/Cargo.toml", crate(ids[i], shared+" = { path = \"../shared\""+enabled+" }")+declared)
		j.write(name+"/src/lib.rs", guard+"pub fn value() -> u32 {\n    "+shared+"::value()\n}\n\n#[test]\nfn works() {\n    assert_eq!(value(), 7);\n}\n")
	}
	j.write("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = [\""+strings.Join(names, "\", \"")+"\", \"shared\"]\n"+release)
	j.write("rust-toolchain.toml", pin)
	j.write(".gate.toml", plan)
	j.write(".gitignore", "target/\n")
	j.write("shared/Cargo.toml", crate(shared)+"\n[features]\nextra = []\n")
	j.write("shared/src/lib.rs", "pub fn value() -> u32 {\n    7\n}\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	sha := j.commit("declared groups with different resolved features")
	calls := cargoCalls(t, j.envBox)
	args := []string{"build", "--commit", sha}
	for _, id := range ids {
		args = append(args, "--workspace", id)
	}
	launches := func(t *testing.T, raw string) map[string][]string {
		t.Helper()
		out := map[string][]string{}
		for _, line := range strings.Split(raw, "\n") {
			parts := strings.SplitN(line, "|", 3)
			if len(parts) != 3 {
				continue
			}
			fields := strings.Fields(parts[2])
			if len(fields) == 0 {
				continue
			}
			verb := fields[0]
			if verb != "clippy" && verb != "build" && !(verb == "test" && slices.Contains(fields, "--no-run")) {
				continue
			}
			var pkgs []string
			for i, flag := range fields[:len(fields)-1] {
				if flag == "-p" || flag == "--package" {
					pkgs = append(pkgs, fields[i+1])
				}
			}
			slices.Sort(pkgs)
			out[verb] = append(out[verb], strings.Join(pkgs, " "))
			if slices.Contains(pkgs, ids[2]) || slices.Contains(pkgs, ids[3]) {
				for _, id := range ids[2:] {
					if !strings.Contains(parts[2], id+"/declared") {
						t.Errorf("missing declared feature of %s in %s", id, parts[2])
					}
				}
			}
		}
		return out
	}
	j.step("each declaration runs once per stage with package-qualified features", func(t *testing.T) {
		doc := j.ask(0, args...)
		raw := readText(t, calls)
		t.Logf("GC-A18: %d graph probes, %d verification checks", strings.Count(raw, "|tree "), strings.Count(raw, "|check "))
		got := launches(t, raw)
		want := []string{strings.Join(ids[:2], " "), strings.Join(ids[2:], " ")}
		for _, verb := range []string{"clippy", "build", "test"} {
			slices.Sort(got[verb])
			// The frozen named RightKit journey also requires a joint
			// command when package-qualified flags can carry both sets.
			all := []string{strings.Join(ids, " ")}
			t.Logf("GC-A18: %s groups %v", verb, got[verb])
			if !slices.Equal(got[verb], want) && !slices.Equal(got[verb], all) {
				t.Errorf("GC-A18: %s groups %v, want %v or %v", verb, got[verb], want, all)
			}
		}
		for _, id := range ids {
			if at(doc, "build", "workspaces", id, "status") != "pass" {
				t.Errorf("missing build pass for %s", id)
			}
		}
	})
	j.step("stored receipts do not compile", func(t *testing.T) {
		before := len(readText(t, calls))
		for _, id := range ids {
			doc := j.ask(0, "stored", "--commit", sha, "--to", "build", "--workspace", id)
			if doc["status"] != "pass" || at(doc, "workspaces", id, "build_status") != "pass" || doc["tests_status"] != "pass" {
				t.Errorf("GC-A18: stored receipt for %s was not a pass: %v", id, doc)
			}
		}
		raw := readText(t, calls)[before:]
		if strings.Contains(raw, "|check ") || strings.Contains(raw, "|tree ") {
			t.Errorf("stored reran safety checks or feature resolution")
		}
		if got := launches(t, raw); len(got) > 0 {
			t.Errorf("stored recompiled: %v", got)
		}
	})
}
