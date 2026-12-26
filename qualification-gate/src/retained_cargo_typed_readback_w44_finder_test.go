package main

import (
	"path/filepath"
	"testing"
)

func TestRetainedCargoMetadataRejectsPartialTypedDecode(t *testing.T) {
	dir := t.TempDir()
	const producer = "cargo test --release --no-run --tests"
	p, _ := parseCargoTest(producer)
	const docs = "cargo test --release --doc"
	d, _ := parseCargoTest(docs)
	exe := filepath.Join(dir, "fixture-not-executed")
	if err := writeBytes(exe, []byte("inert")); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(testExesFile(dir), map[string]testSet{p.key(): {Exes: []testExe{{Exe: exe}}}}); err != nil || !testExesKept(dir, producer) {
		t.Fatalf("valid nonempty receipt did not retain its inert member: %v", err)
	}
	for _, valid := range []bool{true, false} {
		exes, libDir := any([]testExe{}), any("")
		if !valid {
			exes, libDir = "not an executable list", []int{1}
		}
		for _, fixture := range []struct {
			key    string
			record M
		}{
			{p.key(), M{"lib": false, "exes": exes}},
			{d.docKey(), M{"lib": true, "libdir": libDir}},
		} {
			if err := writeJSON(testExesFile(dir), M{fixture.key: fixture.record}); err != nil {
				t.Fatal(err)
			}
			if fixture.key == p.key() {
				if got := testExesKept(dir, producer); got != valid {
					t.Errorf("producer usability=%v with typed complete=%v", got, valid)
				}
			} else {
				code, _, timedOut, handled := runTestExes(docs, dir, dir, Env{}, filepath.Join(dir, "doc.log"), 5)
				if !handled || timedOut || (code == 0) != valid {
					t.Errorf("doctest receipt got exit %d, handled=%v timedOut=%v, typed complete=%v", code, handled, timedOut, valid)
				}
			}
		}
	}
}
