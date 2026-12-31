package main

import (
	"os"
	"path/filepath"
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
	if treeA["normal,build,dev:syn v3.0.10"] == "" || treeA["normal,build,dev:libc v0.2.191"] != "default,extra_traits,std||default,std" {
		t.Fatalf("lost transitive host or target features: %v", treeA)
	}
	if compatibleTree(treeA, treeB) {
		t.Fatal("a transitive proc-macro feature change must not qualify a joint build")
	}
	if !compatibleTree(treeA, readDepthFeatureTree(rawA, "normal,build,dev")) {
		t.Fatal("equivalent host and target feature sets should share")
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
	if compatibleTree(self, widened) {
		t.Fatal("missed sibling widening selected package's own features")
	}
	if compatibleTree(widened, subset) {
		t.Fatal("a narrower dependency still changes the other package in the joint build")
	}
	selfMacro := map[string]string{"normal,build:own_macro v0.1.0 (/repo/own_macro) (proc-macro)": ""}
	widenedMacro := map[string]string{"normal,build:own_macro v0.1.0 (/repo/own_macro) (proc-macro)": "extra"}
	if compatibleTree(selfMacro, widenedMacro) {
		t.Fatal("missed sibling widening selected local proc-macro's own features")
	}
}

// GC-A18: 19 crates of two declared configurations were ten Cargo requests on 31 December 2026 (rustright#129), for ten of them
// resolved some library otherwise than each other one. What Cargo resolves makes no group.
func TestOneRequestHoweverCargoResolvesEachCrate(t *testing.T) {
	var selected []*Workspace
	var trees []map[string]string
	var members []int
	features := cargoFeatures{"bench": " --features benchmarks"}
	for i, id := range []string{"a", "b", "c", "d", "bench", "unknown"} {
		selected, members = append(selected, &Workspace{ID: id}), append(members, i)
		trees = append(trees, map[string]string{"target:shared v1.0.0": "set-" + id})
	}
	trees[5] = nil // no graph, so nothing says what a joint build would do to it
	groups := jointGroups(members, selected, features, trees)
	if len(groups) != 1 || strings.Join(groups[0], " ") != "a b c d bench" || !strings.Contains(features.selection(groups[0]), " --features bench/benchmarks") {
		t.Fatalf("groups: %v", groups)
	}
	if alone := jointGroups(members[:1], selected, features, trees); len(alone) != 0 {
		t.Fatalf("one crate needs no joint request: %v", alone)
	}
}

func TestJointDiffersNamesWhatCouldHideAFault(t *testing.T) {
	alone := map[string]string{"target:one v0.1.0 (/r/one)": "", "target:serde v1.0.0": "std", "target,dev:tempfile v3.0.0": ""}
	for _, c := range []struct {
		name, key, features string
		hides, own, any     bool
	}{
		{"nothing", "", "", false, false, false},
		{"a library with a feature it never asked for", "target:serde v1.0.0", "derive,std", true, false, true},
		{"a library of its tests alone", "target,dev:tempfile v3.0.0", "nightly", false, false, true},
		{"its own features", "target:one v0.1.0 (/r/one)", "extra", true, true, true},
	} {
		joint := map[string]string{"target:other v1.0.0": "x"}
		for k, v := range alone {
			joint[k] = v
		}
		if c.key != "" {
			joint[c.key] = c.features
		}
		if hides, own, any := jointDiffers(alone, joint, "one"); hides != c.hides || own != c.own || any != c.any {
			t.Errorf("%s: hides %v, own %v, any %v", c.name, hides, own, any)
		}
	}
	if kept := productionTrees([]map[string]string{alone})[0]; len(kept) != 2 || len(alone) != 3 {
		t.Errorf("production tree %v of %v", kept, alone)
	}
}

func TestACrateThatIsNotProvenAloneTakesNoJointResult(t *testing.T) {
	check := &aloneCheck{groups: [][]string{{"suspect", "sound"}}, ran: true, passed: map[string]bool{"sound": true}}
	for name, want := range map[string]bool{"suspect": false, "sound": true, "never-suspected": true} {
		if ok, _ := check.allows(name, "", nil, "", 1); ok != want {
			t.Errorf("%s: %v", name, ok)
		}
	}
	if ok, _ := (*aloneCheck)(nil).allows("any", "", nil, "", 1); !ok {
		t.Error("a build with nothing to check was refused")
	}
}

// A crate with one more test of its own compiled everything by itself: twelve of RightKit's heaviest did (rustright#129).
func TestAnExtraStepLeavesTheCrateInTheJointCompile(t *testing.T) {
	lint, tests := "cargo clippy -p a --all-targets --no-deps --locked --release -- -D warnings", "cargo test -p a --locked --release --no-run --lib --bins --tests"
	extra := "cargo test -p a --locked --release --features more --lib --no-run"
	ws := &Workspace{ID: "a", Dir: ".", B: []Step{{Cmd: lint}, {Cmd: tests}, {Cmd: extra}},
		Build: []Step{{Cmd: "cargo build -p a --locked --release"}, {Cmd: "cargo build -p a --locked --release --features demo", Outputs: []string{"release/a"}}},
		Tests: []Step{{Cmd: "cargo test -p a --locked --release --no-fail-fast --lib --bins --tests"}, {Cmd: "cargo test -p a --locked --release --features more --lib"}}}
	if jointName(ws) != "a" || libraryName(ws) != "" {
		t.Errorf("joint %q, independent %q", jointName(ws), libraryName(ws))
	}
	if !ownRecipe(ws, tests) || !ownRecipe(ws, ws.Build[0].Cmd) || ownRecipe(ws, extra) || ownRecipe(ws, ws.Build[1].Cmd) {
		t.Error("only the native recipe is shared")
	}
	if len(ws.B) != 3 || len(ws.Build) != 2 || len(ws.Tests) != 2 {
		t.Error("the workspace lost its own steps")
	}
	ws.B = []Step{{Cmd: lint}, {Cmd: extra}}
	if jointName(ws) != "" {
		t.Error("another recipe in place of the native one was shared")
	}
}

// 18 crates needed 23 checks of their own because libraries they never name differed in zeroize, std and alloc (rustright#129).
func TestOnlyALibraryTheCrateNamesCanHideAFault(t *testing.T) {
	tree := readDepthFeatureTree("0one v0.1.0 (/r/one)|\n1sha2 v1.0.0|std\n2digest v1.0.0|\n", "normal,build")
	for k, v := range readDepthFeatureTree("0one v0.1.0 (/r/one)|\n1sha2 v1.0.0|std\n2digest v1.0.0|\n1tempfile v3.0.0|\n", "normal,build,dev") {
		tree[k] = v
	}
	asked := askedTree(tree, "one")
	for key, want := range map[string]bool{"normal,build:one v0.1.0 (/r/one)": true, "normal,build:sha2 v1.0.0": true, "normal,build:digest v1.0.0": false,
		"normal,build,dev:digest v1.0.0": false, "normal,build,dev:tempfile v3.0.0": true, "direct:sha2 v1.0.0": false} {
		if _, ok := asked[key]; ok != want {
			t.Errorf("%s kept: %v", key, ok)
		}
	}
	joint := map[string]string{}
	for k, v := range tree {
		joint[k] = v
	}
	joint["normal,build:digest v1.0.0"] = "zeroize"
	if _, _, any := jointDiffers(asked, joint, "one"); any {
		t.Error("a library behind another one asked for a check")
	}
	joint["normal,build:sha2 v1.0.0"] = "std,zeroize"
	if hides, _, _ := jointDiffers(asked, joint, "one"); !hides {
		t.Error("a library the crate names went unchecked")
	}
}

func TestCratesThatChangeEachOthersLibrariesAreCheckedApart(t *testing.T) {
	selected := []*Workspace{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	trees := []map[string]string{{"target:x v1.0.0": "", "target:y v1.0.0": "one"}, {"target:x v1.0.0": "", "target:y v1.0.0": "two"}, {"target:x v1.0.0": "more"}}
	asked := []map[string]string{{"target:x v1.0.0": ""}, {"target:x v1.0.0": ""}, {}}
	groups := packAsked([]int{0, 1, 2}, selected, asked, trees)
	if len(groups) != 2 || strings.Join(groups[0], " ") != "a b" || strings.Join(groups[1], " ") != "c" {
		t.Fatalf("groups: %v", groups)
	}
}

func TestOnlyCodeLeftOutByAGainedFeatureCompilesItsTestsApart(t *testing.T) {
	for code, want := range map[string]bool{
		"#[cfg(feature = \"more\")]\nfn a() {}\n":                                 false,
		"#[cfg(not(feature = \"other\"))]\nfn a() {}\n":                           false,
		"#[cfg(not(feature = \"more\"))]\nfn a() {}\n":                            true,
		"#[cfg(all(test, not(any(\n    windows,\n    feature = \"more\"\n))))]\n": true,
		"fn a() -> bool {\n    !cfg!(feature = \"more\")\n}\n":                    true,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "lib.rs"), []byte(code), 0644); err != nil {
			t.Fatal(err)
		}
		key := "target:one v0.1.0 (" + dir + ")"
		if got := switchedOff(map[string]string{key: "had"}, map[string]string{key: "had,more"}, "one"); got != want {
			t.Errorf("%q: %v", code, got)
		}
	}
	gone := "target:one v0.1.0 (" + filepath.Join(t.TempDir(), "gone") + ")"
	if !switchedOff(map[string]string{gone: ""}, map[string]string{gone: "more"}, "one") {
		t.Error("a folder that cannot be read counted as safe")
	}
}
