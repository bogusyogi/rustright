package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestRetainedWindowsDLLOrder(t *testing.T) {
	first, second, static := t.TempDir(), t.TempDir(), t.TempDir()
	for _, p := range []string{filepath.Join(first, "first.DlL"), filepath.Join(second, "second.dll"), filepath.Join(static, "only.lib")} {
		if err := os.WriteFile(p, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(static, "folder.dll"), 0700); err != nil {
		t.Fatal(err)
	}
	got := windowsDLLDirs([]string{static, second, second + string(filepath.Separator), first, second, filepath.Join(first, "missing")})
	if !slices.Equal(got, []string{second, first}) {
		t.Fatalf("DLL search order changed: %v", got)
	}
}

func TestRetainedLaunchFromCargoMessages(t *testing.T) {
	const messages = `{"reason":"compiler-artifact","package_id":"example 1.0.0","profile":{"test":true},"executable":"test-bin","target":{"kind":["test"],"name":"sample"}}
{"reason":"build-script-executed","package_id":"other","env":[["VALUE","wrong"]],"linked_paths":["native=/other"]}
{"reason":"build-script-executed","package_id":"example 1.0.0","env":[["VALUE","correct"]],"linked_paths":["native=/first","/second"]}
{"reason":"build-finished","success":true}
`
	var launch nativeLaunch
	exes, _, err := readNoRunLog(writeLog(t, messages), t.TempDir(), &launch)
	if err != nil || len(exes) != 1 || launch.Env["test-bin"]["VALUE"] != "correct" || !slices.Equal(launch.Paths, []string{"/other", "/first", "/second"}) {
		t.Fatalf("Cargo launch evidence lost: %v %#v", err, launch)
	}
}
