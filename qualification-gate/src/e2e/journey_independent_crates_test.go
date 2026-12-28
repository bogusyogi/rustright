package e2e_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Independent native crates compile separately under one lane, with their own tests & stored results.
func TestJourneyIndependentCratesKeepSeparateCommands(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	names := []string{"joint_alpha", "joint_beta"}
	ids := make([]string, 0, len(names))
	for _, name := range names {
		id := j.ownCrate(name)
		ids = append(ids, id)
		j.write("crates/"+name+"/Cargo.toml", crate(id))
		j.write("crates/"+name+"/src/lib.rs", `pub fn one() -> u32 {
    1
}

#[cfg(test)]
mod tests {
    #[test]
    fn works() {
        assert_eq!(super::one(), 1);
    }
}
`)
	}
	j.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"crates/joint_alpha\", \"crates/joint_beta\"]\n"+release)
	j.write("rust-toolchain.toml", pin)
	j.write(".gitignore", "target/\n")
	j.write(".gate.toml", "parallel_tests = true\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	j.commit("two independent native crates with their own tests")

	j.step("one build compiles both crates and runs each test", func(t *testing.T) {
		doc := j.ask(0, "build", "--workspace", ids[0], "--workspace", ids[1])
		logs, err := filepath.Glob(filepath.Join(j.home, "jobs", "*", "01-build-1.log"))
		if err != nil || len(logs) != len(ids) {
			t.Fatalf("expected one build log per crate, got %v (%v)", logs, err)
		}
		for _, id := range ids {
			steps, _ := at(doc, "build", "workspaces", id, "steps").([]any)
			var build any
			for _, step := range steps {
				if at(step, "name") == "build:1" {
					build = step
				}
			}
			if at(build, "status") != "pass" || at(build, "built_together") != nil {
				t.Fatalf("%s has no individual passing build: %v", id, steps)
			}
			want := "$ cargo build -p " + id + " --locked --release"
			found := 0
			for _, path := range logs {
				if strings.HasPrefix(readText(t, path), want+"\n") {
					found++
				}
			}
			if found != 1 {
				t.Errorf("%s ran %d individual builds, want one", id, found)
			}
			rows, _ := at(doc, "test", "outcomes").([]any)
			passed := false
			for _, row := range rows {
				if at(row, "workspace") != id || at(row, "status") != "pass" {
					continue
				}
				log, _ := at(row, "log").(string)
				if log != "" && strings.Contains(readText(t, log), "tests::works") {
					passed = true
				}
			}
			if !passed {
				t.Errorf("%s did not run its named test: %v", id, rows)
			}
		}

	})
	j.step("each crate has a stored build", func(t *testing.T) {
		for _, id := range ids {
			if doc := j.ask(0, "stored", "--workspace", id, "--to", "build"); doc["status"] != "pass" {
				t.Errorf("stored build of %s: %v", id, doc)
			}
		}
	})
}

// Unit test success cannot prove what another consumer links. Read the
// actual library bytes, including a marker kept in the public function.
func TestJourneyLibrariesKeepTheirBuildEnvironment(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	names := []string{"owner_first", "owner_second"}
	var ids []string
	for _, name := range names {
		id := j.ownCrate(name)
		ids = append(ids, id)
		j.write("crates/"+name+"/Cargo.toml", crate(id))
		j.write("crates/"+name+"/src/lib.rs", `pub fn owner() -> &'static str {
    concat!(
        "built-for:",
        env!("GATE_WORKSPACE"),
        ";",
        env!("GATE_TARGET_DIR"),
        ";"
    )
}
`)
	}
	j.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"crates/owner_first\", \"crates/owner_second\"]\n"+release)
	j.write("rust-toolchain.toml", pin)
	j.write(".gitignore", "target/\n")
	j.write(".gate.toml", "parallel_tests = true\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	j.commit("libraries embed their own workspace and private target")
	doc := j.ask(0, "build", "--workspace", ids[0], "--workspace", ids[1])
	for _, id := range ids {
		files, _ := filepath.Glob(filepath.Join(j.home, "builds", "*", "out", id))
		if len(files) != 1 {
			t.Fatalf("private output of %s: %v", id, files)
		}
		folder := files[0]
		found := false
		err := filepath.WalkDir(folder, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Name() == "lib"+id+".rlib" {
				found = true
				want := "built-for:" + id + ";" + folder + ";"
				raw, err := os.ReadFile(p)
				if err != nil {
					return err
				}
				if !bytes.Contains(raw, []byte(want)) {
					t.Errorf("%s missing its workspace and target marker %q", id, want)
				}
			}
			return nil
		})
		if err != nil || !found {
			t.Fatalf("read %s library: %v, found=%v", id, err, found)
		}
		for _, step := range at(doc, "build", "workspaces", id, "steps").([]any) {
			if at(step, "built_together") != nil {
				t.Errorf("%s was admitted with another workspace's environment", id)
			}
		}
	}
}

// A successful sibling cannot supply a passing receipt for a crate that
// compiles only under Clippy. Put the passing crate first in discovery
// order. After a failure Gate must yield to any waiting application,
// so an unstarted later crate cannot be required to have passed.
func TestJourneyIndependentCratesReportFailedSibling(t *testing.T) {
	requireCargo(t)
	j := newJourney(t)
	var ids []string
	for _, name := range []string{"lane_a_good", "lane_b_bad"} {
		id := j.ownCrate(name)
		ids = append(ids, id)
		j.write("crates/"+name+"/Cargo.toml", crate(id))
		body := "pub fn one() -> u32 {\n    1\n}\n"
		if name == "lane_b_bad" {
			body = "#![allow(unexpected_cfgs)]\n#[cfg(not(clippy))]\ncompile_error!(\"individual build failed\");\npub fn one() -> u32 {\n    1\n}\n"
		}
		j.write("crates/"+name+"/src/lib.rs", body)
	}
	j.write("Cargo.toml", "[workspace]\nresolver = \"2\"\nmembers = [\"crates/lane_a_good\", \"crates/lane_b_bad\"]\n"+release)
	j.write("rust-toolchain.toml", pin)
	j.write(".gitignore", "target/\n")
	j.write(".gate.toml", "parallel_tests = true\n")
	cargoIn(j.envBox, j.repo, "generate-lockfile", "--offline")
	j.commit("one native crate fails outside Clippy")
	doc := j.ask(1, "build", "--workspace", ids[0], "--workspace", ids[1])
	for i, id := range ids {
		steps, _ := at(doc, "build", "workspaces", id, "steps").([]any)
		found := false
		for _, step := range steps {
			if at(step, "name") != "build:1" {
				continue
			}
			found = true
			want := "pass"
			if i == 1 {
				want = "fail"
			}
			if at(step, "status") != want {
				t.Errorf("%s build: got %v want %s", id, step, want)
			}
			if i == 1 {
				logs, err := filepath.Glob(filepath.Join(j.home, "jobs", "*", "01-build-1.log"))
				if err != nil {
					t.Fatal(err)
				}
				matched := false
				for _, path := range logs {
					text := readText(t, path)
					if strings.HasPrefix(text, "$ cargo build -p "+id+" --locked --release\n") && strings.Contains(text, "individual build failed") {
						matched = true
					}
				}
				if !matched {
					t.Errorf("failed crate has no own compiler error: %v", step)
				}
			}
		}
		if !found {
			t.Errorf("%s has no individual build result: %v", id, doc)
		}
	}
	if code, doc := gateJSON(t, j.envBox, "stored", "--workspace", ids[1], "--to", "build"); code == 0 {
		t.Errorf("failed crate has a stored passing build: %v", doc)
	}
}
