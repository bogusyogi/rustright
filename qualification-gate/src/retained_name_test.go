package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// rightkit-tauri-shell failed 17 tests because the running program acquired
// a .gate-hash extension, so its lookup could not see the fixture next door.
func TestRetainedProgramFindsNativeSibling(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("CARGO_PKG_NAME") == "fixture-layout-probe" {
		peer := filepath.Join(filepath.Dir(self), "shell_engine_fixture-26bd87ca"+filepath.Ext(self))
		if filepath.Ext(self) != exeSuffix {
			t.Fatal("retained launch lost sibling extension")
		}
		if readText(peer) != "engine" {
			t.Fatal("retained launch missed native peer")
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(self), "invoked"), []byte(self), 0600); err != nil {
			t.Fatal(err)
		}
		return
	}
	root := t.TempDir()
	src := filepath.Join(root, "program-4f8ed776"+exeSuffix)
	if err := copyFile(self, src); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "shell_engine_fixture-26bd87ca"+exeSuffix), []byte("engine"), 0700); err != nil {
		t.Fatal(err)
	}
	retained, err := retainBatchExecutable(src)
	if err != nil {
		t.Fatal(err)
	}
	hash := fileDigest(retained)
	if err := os.WriteFile(src, []byte("later build"), 0700); err != nil {
		t.Fatal(err)
	}
	set := testSet{Exes: []testExe{{Name: "client", Kind: "test", Exe: retained, Pkg: "fixture-layout-probe"}}, Hashes: map[string]string{retained: hash}}
	if err := writeJSON(testExesFile(root), map[string]testSet{"--release\x00test/": set}); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "test.log")
	launch := func() int {
		code, _, late, handled := runTestExes("cargo test --release --tests -- -test.run=TestRetainedProgramFindsNativeSibling", root, root, Env{}, log, 30)
		if !handled || late {
			t.Fatalf("unexpected retained launch result: %d %t %t", code, late, handled)
		}
		return code
	}
	if code := launch(); code != 0 {
		t.Fatalf("retained program failed with exit %d: %s", code, readText(log))
	}
	ran := strings.TrimSpace(readText(filepath.Join(root, "invoked")))
	if realPath(filepath.Dir(ran)) != realPath(root) || filepath.Ext(ran) != exeSuffix || ran != retained && isFile(ran) || fileDigest(retained) != hash {
		t.Fatalf("retained launch name, directory, cleanup or original proof changed: %q", ran)
	}
	if err := os.WriteFile(retained, []byte("changed"), 0700); err != nil {
		t.Fatal(err)
	}
	if launch() == 0 {
		t.Fatal("modified program was accepted")
	}
}
