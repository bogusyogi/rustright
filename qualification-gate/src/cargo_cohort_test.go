package main

import (
	"strings"
	"testing"
)

func TestCargoCohortRequiresStandaloneFeatures(t *testing.T) {
	for _, pair := range [][2]string{{"sqlcipher-system", "sqlcipher-libtomcrypt"}, {"bundled", "sqlcipher-system"}, {"", "tokio"}, {"rt", "rt,full"}} {
		a := map[string]string{"rightkit-db v0.1.0": pair[0]}
		b := map[string]string{"rightkit-db v0.1.0": pair[1]}
		if compatibleTree(a, b) {
			t.Fatalf("accepted feature widening %q", pair)
		}
	}
	if !compatibleTree(map[string]string{"a": "", "shared": "std"}, map[string]string{"b": "", "shared": "std"}) {
		t.Fatal("disjoint leaves with identical shared dependencies should batch")
	}
	if compatibleTree(nil, map[string]string{"b": ""}) {
		t.Fatal("missing graph must not grant eligibility")
	}
}
func TestCargoCohortCommandBound(t *testing.T) {
	names := []string{"rightkit-a", "rightkit-b", strings.Repeat("x", 60)}
	if got := cohortChunks(names, len("cargo build -p rightkit-a -p rightkit-b --locked --release --message-format=json")+1, "cargo build", " --locked --release --message-format=json"); len(got) != 2 || len(got[0]) != 2 || len(got[1]) != 1 {
		t.Fatalf("command split lost package selection: %v", got)
	}
}

func TestCargoCohortFailureRecovery(t *testing.T) {
	raw := `{"reason":"compiler-message","package_id":"path+file:///tmp/alpha#alpha@1.0.0","manifest_path":"/tmp/alpha/Cargo.toml","message":{"level":"error"}}`
	names := []string{"alpha", "beta", "gamma"}
	if got := cleanCohort(raw, names, map[string]map[string]string{"beta": {"normal,build:alpha v1.0.0": ""}}); strings.Join(got, " ") != "gamma" {
		t.Fatalf("retried dependent: %v", got)
	}
	clean := cleanCohort(raw, names, nil)
	if strings.Join(clean, " ") != "beta gamma" || names[0] != "alpha" {
		t.Fatalf("retry set %v from %v", clean, names)
	}
	if len(cleanCohort("unstructured error", names, nil)) != 3 {
		t.Fatal("attributed an unknown error")
	}
}
func TestCargoCohortAmbiguity(t *testing.T) {
	if len(readFeatureTree("    Blocking waiting for file lock on package cache\na v1.0.0|x", "normal")) != 1 {
		t.Fatal("lock contention hid the feature graph")
	}
	if readFeatureTree("a v1.0.0|x\na v1.0.0|y", "normal") != nil {
		t.Fatal("merged different feature contexts")
	}
	if readFeatureTree("warning: unknown resolution", "normal") != nil {
		t.Fatal("used unrecognized Cargo output")
	}
}

func TestCargoCohortPrivatePathsAndCounts(t *testing.T) {
	if !usesPrivateInput(&Workspace{Reads: []string{"./crates/owner/"}}, []string{"crates/owner/build.rs"}) {
		t.Error("missed private source")
	}
	if got := crateCount("{\"reason\":\"compiler-artifact\",\"fresh\":true}\n{\"reason\":\"compiler-artifact\",\"fresh\":false}\n"); !strings.Contains(got, "1 built, 1 reused") {
		t.Errorf("artifact counts: %q", got)
	}
}

func TestCargoCohortDoctestTimeout(t *testing.T) {
	b := &jointCargo{names: []string{"a", "b"}, ran: true, timedOut: []string{"a", "b"}}
	_, _, late, handled, docs := b.run("b", "cargo test -p b --no-run", "", nil, "", 1)
	if !late || !handled || docs {
		t.Fatal("a timed out doctest fell back to compilation")
	}
}
