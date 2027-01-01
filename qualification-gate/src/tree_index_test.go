package main

import (
	"reflect"
	"testing"
)

func TestIndexedReadsRespectDirectoriesAndSubmodules(t *testing.T) {
	tree := parseEntries("100644 blob a\tcrates/x/build.rs\x00100644 blob b\tcrates/x/src/lib.rs\x00100644 blob c\tcrates/xy/build.rs\x00160000 commit d\tcrates/xy/vendor\x00")
	got, err := indexedFiles(tree, []string{"./crates/x/"}, true, "build.rs")
	if err != nil || !reflect.DeepEqual(got, [][2]string{{"crates/x/build.rs", "100644:a"}}) {
		t.Fatalf("filtered inputs %v: %v", got, err)
	}
	for _, dir := range []string{".", "crates", "crates/xy", "crates/xy/vendor"} {
		for _, collect := range []bool{true, false} {
			if _, err := indexedFiles(tree, []string{dir}, collect, "build.rs"); err == nil {
				t.Errorf("ignored submodule under %s", dir)
			}
		}
	}
}
