package e2e_test

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
)

// The Dell, 11 December 2026, pulse on Windows: a crate with many dependencies gives rustdoc a command line longer
// than Windows takes, so Cargo hands it over as a response file, `@...\cargo-argfile.XXXX`, and the stand-in ran
// that as a program. Every test crate here had been small, and no test made a line that long. This one is the size
// of a real app's widest crate: one crate with a doctest and 260 dependencies, built with its doctests through the
// gate. On Windows its rustdoc line passes the limit; elsewhere it is the same build at the same width.
func TestScaleAWideCrateWithDoctestsBuildsThroughTheGate(t *testing.T) {
	requireCargo(t)
	b := newBox(t)
	if code, out, errOut := b.gate("standin", "install"); code != 0 {
		t.Fatalf("gate standin install: %d %s%s", code, out, errOut)
	}
	const deps = 260
	var members, needs, uses []string
	for i := 0; i < deps; i++ {
		name := fmt.Sprintf("dependency_number_%03d", i)
		members = append(members, `"`+name+`"`)
		needs = append(needs, fmt.Sprintf("%s = { path = \"../%s\" }", name, name))
		uses = append(uses, fmt.Sprintf("%s::value()", name))
		b.write(name+"/Cargo.toml", fmt.Sprintf("[package]\nname = %q\nversion = \"0.1.0\"\nedition = \"2021\"\n", name))
		b.write(name+"/src/lib.rs", fmt.Sprintf("pub fn value() -> u32 {\n    %d\n}\n", i))
	}
	b.write("Cargo.toml", "[workspace]\nmembers = [\"wide\", "+strings.Join(members, ", ")+"]\nresolver = \"2\"\n")
	b.write("wide/Cargo.toml", "[package]\nname = \"wide\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\n"+strings.Join(needs, "\n")+"\n")
	b.write("wide/src/lib.rs", "/// ```\n/// assert_eq!(wide::total(), "+fmt.Sprint(deps*(deps-1)/2)+");\n/// ```\npub fn total() -> u32 {\n    "+strings.Join(uses, "\n        + ")+"\n}\n")
	b.write(".gitignore", "target/\n")
	cargoIn(b, b.repo, "generate-lockfile", "--offline")
	reads := append([]any{"Cargo.toml", "Cargo.lock", "wide"}, func() (out []any) {
		for i := 0; i < deps; i++ {
			out = append(out, fmt.Sprintf("dependency_number_%03d", i))
		}
		return out
	}()...)
	b.writeConfig(map[string]any{
		"checks": []any{map[string]any{"id": "manifest", "reads": []any{"Cargo.toml"}, "cmd": stepCmd("needs", "Cargo.toml")}},
		"workspaces": []any{map[string]any{"id": "main", "dir": ".", "reads": reads,
			"b": []any{"cargo test -p wide --locked --release --doc"}}},
	})
	b.commit("one crate as wide as a real app's")
	b.startServices()
	_, reply := b.runJSON("b")
	if reply["status"] != "queued" {
		t.Fatalf("the request: %v", reply)
	}
	code, results := b.waitJobs(reply)
	step := stepNamed(results[0], "b:1")
	log, _ := os.ReadFile(fmt.Sprint(step["log"]))
	if code != 0 || results[0]["status"] != "pass" || !strings.Contains(string(log), "1 passed") {
		t.Fatalf("the wide crate's doctest through the gate (%s): %d %v\n%s", runtime.GOOS, code, results[0]["status"], string(log[max(0, len(log)-3000):]))
	}
	// The same again runs nothing.
	if _, again := b.runJSON("b"); again["status"] != "pass" || len(again["jobs"].([]any)) != 0 {
		t.Fatalf("the same request again: %v", again)
	}
}
