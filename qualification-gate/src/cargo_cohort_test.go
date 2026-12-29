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

func TestCargoCohortHostTargetDecouplingAndTransitiveProcMacro(t *testing.T) {
	rawA := strings.Join([]string{
		"0rightkit-a v0.1.0 (/repo/crates/a)|default",
		"1async-trait v0.1.92 (proc-macro)|",
		"2syn v3.0.10|clone-impls,default,derive,parsing,printing,proc-macro",
		"1libc v0.2.191|default,extra_traits,std",
		"2cc v1.11.0|",
		"3libc v0.2.191|default,std",
	}, "\n")
	rawB := strings.Join([]string{
		"0rightkit-b v0.1.0 (/repo/crates/b)|default",
		"1tokio-macros v2.7.2 (proc-macro)|",
		"2syn v3.0.10|clone-impls,default,derive,full,parsing,printing,proc-macro,visit-mut",
		"1libc v0.2.191|default,extra_traits,std",
		"2cc v1.11.0|",
		"3libc v0.2.191|default,std",
	}, "\n")
	treeA := readDepthFeatureTree(rawA, "normal,build,dev")
	treeB := readDepthFeatureTree(rawB, "normal,build,dev")
	if len(treeA) == 0 || len(treeB) == 0 {
		t.Fatalf("decoupled host/target lines rejected single crate: a=%v b=%v", treeA, treeB)
	}
	if treeA["normal,build,dev:syn v3.0.10"] != "*" || treeA["normal,build,dev:cc v1.11.0"] != "*" {
		t.Fatalf("missing transitive build/dev closure marker: %v", treeA)
	}
	if !compatibleTree(treeA, treeB) {
		t.Fatalf("transitive registry proc-macro syn split compatible crates: a=%v b=%v", treeA, treeB)
	}
	rawWidenedDirect := strings.Join([]string{
		"0rightkit-b v0.1.0 (/repo/crates/b)|default",
		"1async-trait v0.1.92 (proc-macro)|extra",
	}, "\n")
	if compatibleTree(treeA, readDepthFeatureTree(rawWidenedDirect, "normal,build,dev")) {
		t.Fatal("accepted widened direct proc-macro feature")
	}
	rawLocalHelper := strings.Join([]string{
		"0rightkit-a v0.1.0 (/repo/crates/a)|default",
		"1build-helper v0.1.0 (/repo/crates/build-helper)|",
		"2helper-reg v1.0.0|",
	}, "\n")
	rawWidenedViaLocalHelper := strings.Join([]string{
		"0rightkit-b v0.1.0 (/repo/crates/b)|default",
		"1build-helper v0.1.0 (/repo/crates/build-helper)|",
		"2helper-reg v1.0.0|extra",
	}, "\n")
	if compatibleTree(readDepthFeatureTree(rawLocalHelper, "normal,build,dev"), readDepthFeatureTree(rawWidenedViaLocalHelper, "normal,build,dev")) {
		t.Fatal("accepted widened direct dependency of a local workspace helper crate")
	}
	if isLocalPathPkg("git-dep v0.1.0 (https://github.com/example/git-dep#1234)") {
		t.Fatal("treated git URL dependency as local path package")
	}
}

func TestCargoGraphInputDigestIgnoresRustSourceEdits(t *testing.T) {
	files := map[string]bool{
		"Cargo.toml":          true,
		"Cargo.lock":          true,
		"crates/a/Cargo.toml": true,
		"crates/a/src/lib.rs": true,
	}
	blobs1 := map[string]string{
		"Cargo.toml":          "b-root",
		"Cargo.lock":          "b-lock",
		"crates/a/Cargo.toml": "b-manifest",
		"crates/a/src/lib.rs": "b-src-1",
	}
	blobs2 := map[string]string{
		"Cargo.toml":          "b-root",
		"Cargo.lock":          "b-lock",
		"crates/a/Cargo.toml": "b-manifest",
		"crates/a/src/lib.rs": "b-src-2",
	}
	d1 := cargoGraphInputDigest(files, blobs1)
	d2 := cargoGraphInputDigest(files, blobs2)
	if d1 == "" || d1 != d2 {
		t.Fatalf(".rs content edit invalidated graph input digest: %s vs %s", d1, d2)
	}
	blobs3 := map[string]string{
		"Cargo.toml":          "b-root",
		"Cargo.lock":          "b-lock-changed",
		"crates/a/Cargo.toml": "b-manifest",
		"crates/a/src/lib.rs": "b-src-2",
	}
	if cargoGraphInputDigest(files, blobs3) == d1 {
		t.Fatal("Cargo.lock change did not invalidate graph input digest")
	}
	filesWithNewTarget := map[string]bool{
		"Cargo.toml":            true,
		"Cargo.lock":            true,
		"crates/a/Cargo.toml":   true,
		"crates/a/src/lib.rs":   true,
		"crates/a/tests/int.rs": true,
	}
	blobsWithNewTarget := map[string]string{
		"Cargo.toml":            "b-root",
		"Cargo.lock":            "b-lock",
		"crates/a/Cargo.toml":   "b-manifest",
		"crates/a/src/lib.rs":   "b-src-2",
		"crates/a/tests/int.rs": "b-test",
	}
	if cargoGraphInputDigest(filesWithNewTarget, blobsWithNewTarget) == d1 {
		t.Fatal("new Rust target path did not invalidate graph input digest")
	}
}

func TestCargoCohortBestFitPackingAndOwnWidened(t *testing.T) {
	selected := []*Workspace{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	trees := []map[string]string{
		{"target:s1 v1.0.0": "std", "target:s2 v1.0.0": "std", "target:s3 v1.0.0": "std"},
		{"target:x v1.0.0": "one"},
		{"target:s1 v1.0.0": "std", "target:s2 v1.0.0": "std", "target:s3 v1.0.0": "std", "target:x v1.0.0": "two"},
	}
	groups := packCohorts([]int{0, 1, 2}, selected, trees)
	if len(groups) != 2 || strings.Join(groups[0].names, " ") != "a c" || strings.Join(groups[1].names, " ") != "b" {
		t.Fatalf("best-fit failed to cluster heavy overlapping crates first: %+v %+v", groups[0], groups[1])
	}
	self := map[string]string{"target:own_quiet v0.1.0 (/repo/own_quiet)": ""}
	widened := map[string]string{"target:own_quiet v0.1.0 (/repo/own_quiet)": "extra"}
	subset := map[string]string{"target:own_quiet v0.1.0 (/repo/own_quiet)": ""}
	if !ownPackageWidened(self, widened, "own_quiet") {
		t.Fatal("missed sibling widening selected package's own features")
	}
	if ownPackageWidened(widened, subset, "own_quiet") {
		t.Fatal("treated narrower sibling subset as widening selected package's own features")
	}
	selfMacro := map[string]string{"obligated,normal,build:own_macro v0.1.0 (/repo/own_macro) (proc-macro)": ""}
	widenedMacro := map[string]string{"obligated,normal,build:own_macro v0.1.0 (/repo/own_macro) (proc-macro)": "extra"}
	if !ownPackageWidened(selfMacro, widenedMacro, "own_macro") {
		t.Fatal("missed sibling widening selected local proc-macro's own features")
	}
}
