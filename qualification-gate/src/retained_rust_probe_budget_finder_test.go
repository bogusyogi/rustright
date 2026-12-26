package main

import (
	"path/filepath"
	"testing"
)

func TestRetainedRustProbeCannotStartAfterDeadline(t *testing.T) {
	bin := t.TempDir()
	marker := filepath.Join(bin, "probe-started")
	writeFakeTool(t, bin, "rustc",
		"echo probed > \""+marker+"\"\nprintf 'synthetic-libdir\\n'\n",
		"echo probed>\""+marker+"\"\r\necho synthetic-libdir\r\n")
	cmd, ok := parseCargoTest("cargo test --locked --lib --no-run")
	if !ok {
		t.Fatal("valid fixture command was not parsed")
	}
	env := stepEnv(nil).with("PATH", bin)
	run := func(seconds float64) (dir, why string) {
		dir = t.TempDir()
		// An executable-producing compilation done, but no library doctests.
		const artifact = `{"reason":"compiler-artifact","package_id":"probe 1.0.0","target":{"name":"probe","kind":["test"],"test":true},"profile":{"test":true},"executable":"fixture"}`
		return dir, keepTestExes(cmd, dir, dir, writeLog(t, artifact+"\n"+cargoFinishedFixture), env, func() float64 { return seconds })
	}
	if dir, why := run(0); why == "" || exists(marker) || exists(testExesFile(dir)) {
		t.Errorf("expired retention launched a Rust probe or published metadata: %q, probe=%v, receipt=%v",
			why, exists(marker), exists(testExesFile(dir)))
	}
	remove(marker)
	if dir, why := run(5); why != "" || !exists(marker) || !exists(testExesFile(dir)) {
		t.Fatalf("live positive control did not probe and retain the executable: %q, probe=%v, receipt=%v",
			why, exists(marker), exists(testExesFile(dir)))
	}
}
