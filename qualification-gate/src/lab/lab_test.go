package main

import (
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A seed that fails must replay: the same seed makes the same world, in the same place or another.
func TestTheSameSeedMakesTheSameWorld(t *testing.T) {
	for seed := int64(1); seed <= 40; seed++ {
		one := newWorld(rand.New(rand.NewSource(seed)), filepath.Join(t.TempDir(), "w"))
		two := newWorld(rand.New(rand.NewSource(seed)), filepath.Join(t.TempDir(), "w"))
		if one.dump() != two.dump() {
			t.Fatalf("seed %d made two worlds:\n%s\n%s", seed, one.dump(), two.dump())
		}
		if list, spaces := one.steps(); len(spaces) == 0 || list["checks"] == nil {
			t.Fatalf("seed %d: a world with no step list: %v", seed, list)
		}
	}
}

// What the compiler wrote is read from the disk: a file that is new or has another size or time, named by its
// place, crate and kind. Cargo's own notes and a tool's stray files are not the compiler's.
func TestWroteIsWhatChangedOnTheDiskNamedByCrate(t *testing.T) {
	before := map[string]stamp{
		"deps/libone-0123456789abcdef.rlib":  {10, 1},
		"deps/libtwo-0123456789abcdef.rmeta": {10, 1},
		"deps/app-0123456789abcdef":          {10, 1},
	}
	after := map[string]stamp{
		"deps/libone-0123456789abcdef.rlib":                 {10, 1}, // the same: not written
		"deps/libtwo-0123456789abcdef.rmeta":                {10, 2}, // another time
		"deps/app-0123456789abcdef":                         {11, 1}, // another size
		"deps/leftover.tmp":                                 {1, 1},  // a tool's stray file
		"build/three-0123456789abcdef/build-script-build":   {5, 5},
		"build/three-0123456789abcdef/out/made.rs":          {5, 5},
		"build/note.txt":                                    {1, 1},
		"examples/show-0123456789abcdef.d":                  {3, 3},
		"deps/libfour-0123456789abcdef.some.unknown.suffix": {3, 3},
	}
	// and as Cargo 1.100 lays a folder out: each package's files under build/<package>/<hash>
	for rel, s := range map[string]stamp{
		"build/five/0123456789abcdef/out/libfive-0123456789abcdef.rlib": {4, 4},
		"build/five/0123456789abcdef/out/build_script_build":            {4, 4},
		"build/five/0123456789abcdef/run/output":                        {4, 4},
		"build/five/0123456789abcdef/fingerprint/lib-five.json":         {4, 4},
		"build/six-pack/0123456789abcdef/out/six_pack-0123456789abcdef": {4, 4},
	} {
		after[rel] = s
	}
	got := wrote(before, after)
	want := units{{"deps", "five", "rlib"}: true, {"build", "five", "script"}: true, {"build", "five", "ran"}: true, {"deps", "six_pack", "program"}: true,
		{"deps", "two", "rmeta"}: true, {"deps", "app", "program"}: true, {"build", "three", "script"}: true,
		{"build", "three", "ran"}: true, {"examples", "show", "d"}: true}
	if len(got) != len(want) {
		t.Fatalf("wrote: %v, want %v", got.list(), want.list())
	}
	for u := range want {
		if !got[u] {
			t.Fatalf("wrote: %v, want %v", got.list(), want.list())
		}
	}
}

// The Mac, 11 December: an installed gate's native stand-ins first on the PATH refused plain Cargo's cmake, and
// every seed stopped at its first build. The lab's PATH leaves them out.
func TestAnInstalledGatesStandInsAreNotOnTheLabsPath(t *testing.T) {
	native := filepath.Join(t.TempDir(), "home", "bin", "native")
	t.Setenv("PATH", native+string(os.PathListSeparator)+"/usr/bin")
	l := &lab{dir: t.TempDir(), bin: t.TempDir()}
	for _, kv := range l.env() {
		if strings.HasPrefix(kv, "PATH=") && strings.Contains(kv, native) {
			t.Fatalf("an installed gate's stand-ins are on the lab's PATH: %s", kv)
		}
	}
}
