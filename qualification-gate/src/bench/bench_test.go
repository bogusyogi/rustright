package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The app's step list is the one STANDARD.md describes: the standard's own check named first, a format and a lock
// check for each workspace, a lint step before the compile, and, for a one-pass app, no lint step and the switch.
func TestTheStepListIsAsTheStandardAsks(t *testing.T) {
	two, one := appSteps(false), appSteps(true)
	if !two.Checks[0].Standard || two.Checks[0].Cmd != "" || len(two.Checks) != 7 {
		t.Fatalf("the checks: %+v", two.Checks)
	}
	for i, s := range two.Workspaces {
		if len(s.B) != 2 || !strings.HasPrefix(s.B[0], "cargo clippy ") || s.OnePass {
			t.Fatalf("%s lints in a step of its own: %+v", s.ID, s.B)
		}
		if o := one.Workspaces[i]; len(o.B) != 1 || strings.Contains(o.B[0], "clippy") || !o.OnePass || o.Build[0] != s.Build[0] {
			t.Fatalf("%s in one pass: %+v", o.ID, o)
		}
	}
	desk := two.Workspaces[2]
	if len(desk.Setup) != 2 || desk.Setup[0].here() == desk.Setup[1].here() {
		t.Fatalf("the frontend's build is one step on every system: %+v", desk.Setup)
	}
	for _, s := range desk.Setup {
		if len(s.Reads) != 2 || len(s.Outputs) != 1 {
			t.Fatalf("a setup step says what it reads and what it leaves: %+v", s)
		}
	}
}

// The app is written whole, the same each time, with as many record types in each library as its weight.
func TestTheAppIsWrittenTheSameEachTimeAtItsWeight(t *testing.T) {
	read := func(root, rel string) string {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	a, b := t.TempDir(), t.TempDir()
	for _, root := range []string{a, b} {
		if err := writeApp(root, 6, "1.100.1"); err != nil {
			t.Fatal(err)
		}
	}
	for _, rel := range []string{"gate.json", "rust-toolchain.toml", "app/Cargo.toml", "app/crates/core/src/lib.rs", "app/crates/macros/src/lib.rs",
		"app/crates/cli/src/main.rs", "app/crates/cli/tests/runs.rs", "app/pack.cmake", "tools/tool/src/main.rs", "desk/src-tauri/src/main.rs",
		"desk/bundle.sh", "desk/bundle.cmd", "desk/web/index.src", "docs/README.md"} {
		if read(a, rel) != read(b, rel) || read(a, rel) == "" {
			t.Fatalf("%s differs between two writes, or is empty", rel)
		}
	}
	core := read(a, "app/crates/core/src/lib.rs")
	if strings.Count(core, "pub struct Core") != 6 || !strings.Contains(core, "pub const OWN: u64 = 1;") || strings.Contains(core, "%") && strings.Contains(core, "%(") {
		t.Fatalf("the core library at weight 6 has %d record types", strings.Count(core, "pub struct Core"))
	}
	if tool := read(a, "tools/tool/src/main.rs"); strings.Count(tool, "pub struct Tool") != 2 {
		t.Fatalf("the tool at weight 6 has %d record types, not 2", strings.Count(tool, "pub struct Tool"))
	}
	if pin := read(a, "rust-toolchain.toml"); !strings.Contains(pin, `channel = "1.100.1"`) || !strings.Contains(pin, `"clippy"`) {
		t.Fatalf("the toolchain is pinned with its components: %s", pin)
	}
}

// An edit raises the file's own number by one and changes nothing else, so each commit of the race differs from
// the one before in exactly the files it names.
func TestAnEditRaisesOnlyTheFilesOwnNumber(t *testing.T) {
	b := &bench{repo: t.TempDir()}
	if err := writeApp(b.repo, 2, "1.100.1"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(b.repo, "app", "crates", "core", "src", "lib.rs")
	before, _ := os.ReadFile(path)
	b.bump("app/crates/core/src/lib.rs")
	b.bump("app/crates/core/src/lib.rs")
	after, _ := os.ReadFile(path)
	if want := strings.Replace(string(before), "const OWN: u64 = 1;", "const OWN: u64 = 3;", 1); string(after) != want {
		t.Fatalf("two edits must leave the number at 3 and the rest alone")
	}
}

// The apps-side settings, confirmed: the qualification app as the race writes it meets the app standard by the
// standard's own check, and each rule the race can have it break is named by that check. (Cargo.lock comes from
// the network in the race; here a placeholder stands for it, which is all rule R1 looks for.)
func TestTheQualificationAppMeetsTheAppStandardAndEachBreachIsNamed(t *testing.T) {
	check := filepath.Join(t.TempDir(), "gate-standard"+exe)
	if target := os.Getenv("GATE_TARGET_DIR"); target != "" { // run by the gate: its b built it, and a test never compiles
		check = filepath.Join(target, ".gate-go", "gate-standard"+exe)
	} else {
		build := exec.Command("go", "build", "-o", check, "../standard")
		build.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
		if raw, err := build.CombinedOutput(); err != nil {
			t.Fatalf("building the standard's check: %v\n%s", err, raw)
		}
	}
	for breach, rule := range map[string]string{"": "", "reads-all": "S1", "setup-unread": "S2", "own-profile": "P1"} {
		for _, onePass := range []bool{false, true} {
			b := &bench{repo: filepath.Join(t.TempDir(), "qual"), breach: breach, onePass: onePass, steps: appSteps(onePass), shas: map[string]string{}}
			if err := writeApp(b.repo, 2, "1.100.1"); err != nil {
				t.Fatal(err)
			}
			b.broken()
			for _, ws := range []string{"app", "tools", "desk/src-tauri"} {
				if err := os.WriteFile(filepath.Join(b.repo, filepath.FromSlash(ws), "Cargo.lock"), []byte("# stands for the lock file\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			must(nil, "", "git", "init", "-q", "-b", "main", b.repo)
			b.commit("the app")
			said := run(b.env(), b.repo, check)
			text := said.out + said.err
			if breach == "" && (said.code != 0 || !strings.Contains(text, "app standard: met")) {
				t.Fatalf("the qualification app (one pass: %v) does not meet the standard:\n%s", onePass, text)
			}
			if breach != "" && (said.code == 0 || !strings.Contains(text, rule+" ")) {
				t.Fatalf("the app with %s must be refused for %s (one pass: %v):\n%s", breach, rule, onePass, text)
			}
		}
	}
}

// The sides take each request in turn and the side that goes first moves on by one each time, so no side is
// always first on a cold disk and a slow stretch of the machine does not fall on one side's whole series.
func TestTheSidesTakeEachRequestInTurn(t *testing.T) {
	b := &bench{}
	turns := b.turns([]string{"ci", "plain"})
	if len(turns) != 2*len(requests) || turns[0] != [2]string{"ci", "cold"} || turns[1] != [2]string{"plain", "cold"} ||
		turns[2] != [2]string{"plain", "again"} || turns[3] != [2]string{"ci", "again"} {
		t.Fatalf("the turns: %v", turns)
	}
	first := map[string]int{}
	for i := 0; i < len(turns); i += 2 {
		first[turns[i][0]]++
	}
	if first["ci"] != 5 || first["plain"] != 4 {
		t.Fatalf("who went first: %v", first)
	}
	b.blocks = true
	if turns = b.turns([]string{"ci", "plain"}); turns[len(requests)-1] != [2]string{"ci", "second"} || turns[len(requests)] != [2]string{"plain", "cold"} {
		t.Fatalf("in blocks: %v", turns)
	}
}
