package e2e_test

import (
	"strings"
	"testing"
)

// The historical test expected a retry of all clean members. GC-A18 now
// requires keeping every unambiguous clean result from the original request.
func TestJourneyGCA18FourMemberLint(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	names := []string{"many_bad", "many_clean", "many_plain", "many_top"}
	list, asked := "", []string{"build"}
	for _, name := range names {
		id := j.ownCrate(name)
		list, asked = list+", \""+name+"\"", append(asked, "--workspace", id)
		j.write(name+"/Cargo.toml", crate(id)+either(name == "many_top", "\n[dependencies]\n"+j.ownCrate("many_bad")+" = { path = \"../many_bad\" }\n", ""))
		j.write(name+"/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
	}
	j.write("Cargo.toml", "[workspace]\nresolver = \"3\"\nmembers = ["+list[2:]+"]\n"+release)
	j.write("rust-toolchain.toml", pin)
	j.write(".gate.toml", "parallel_tests = true\n")
	j.write(".gitignore", "target/\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	calls := cargoCalls(t, j.envBox)
	j.write("many_bad/src/lib.rs", "pub fn one() -> u32 {\n    return 1;\n}\n")
	doc := j.ask(1, asked...)
	launches := []string{}
	for _, line := range strings.Split(readText(t, calls), "\n") {
		if _, args, ok := strings.Cut(line, "|clippy "); ok {
			launches = append(launches, args)
		}
	}
	if len(launches) != 1 {
		t.Fatalf("H347: wanted one lint for four crates, got %v", launches)
	}
	for _, name := range names {
		id := j.ownCrate(name)
		steps, _ := at(doc, "build", "workspaces", id, "steps").([]any)
		if len(steps) == 0 || at(steps[0], "name") != "b:1" || !strings.Contains(launches[0], "-p "+id+" ") {
			t.Fatalf("H347: missing member %s in steps %v, launch %v", id, steps, launches)
		}
		status, _ := at(steps[0], "status").(string)
		switch name {
		case "many_bad":
			if status != "fail" {
				t.Errorf("H347: broken member %s got %q", name, status)
			}
		case "many_top":
			log, _ := at(steps[0], "log").(string)
			if status != "fail" || log == "" || !strings.Contains(readText(t, log), "blocked") || !strings.Contains(readText(t, log), j.ownCrate("many_bad")) {
				t.Errorf("H347: dependent lacks a blocked verdict: %v", steps)
			}
		default:
			if status != "pass" {
				t.Errorf("H347: clean member %s got %q", name, status)
			}
		}
	}
}
