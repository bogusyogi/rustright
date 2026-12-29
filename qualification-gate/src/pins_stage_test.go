package main

import (
	"path/filepath"
	"testing"
)

// Exercise the command entry points with a real commit and registry, including
// the cached preflight path. Registry answers must remain outside receipts.
func TestBuildAndPreflightReportFreshPinsWithoutChangingReceipts(t *testing.T) {
	bodies := map[string]string{"ri/gh/rightkit-shell": `{"vers":"0.9.8","yanked":false}` + "\n"}
	registries(t, bodies)
	t.Setenv("GATE_HOME", filepath.Join(t.TempDir(), "gate"))
	oldRoot, oldReply := reposRoot, stagedJSON
	reposRoot = "any"
	t.Cleanup(func() { reposRoot, stagedJSON = oldRoot, oldReply })
	r := newRepo(t)
	r.write(".gate.toml", "[workspace.app]\ndir = \".\"\nkind = \"node\"\nextra_reads = [\"Cargo.lock\"]\nbuild = [\"echo built\"]\ntests = [\"echo tested\"]\n")
	r.write("Cargo.lock", cargoLock(appWants, crate("rightkit-shell", "0.9.8")))
	sha := r.commit()
	args := func() *parsed {
		return &parsed{pos: []string{r.dir}, val: map[string][]string{"commit": {sha}, "workspace": {"app"}}, flag: map[string]bool{"json": true}}
	}
	call := func(command func(*parsed) int, want string) {
		t.Helper()
		var reply M
		stagedJSON = &reply
		code := command(args())
		stagedJSON = nil
		pins, ok := reply["pins"].(M)
		if code != either(want == "current", exitOK, exitFailed) || !ok || str(pins, "status") != want || want != "current" && str(reply, "status") != "fail" {
			t.Fatalf("exit=%d, pins=%v, want %s; reply=%v", code, pins, want, reply)
		}
	}
	call(cmdPreflight, "current")
	call(cmdBuild, "current")
	bodies["ri/gh/rightkit-shell"] += `{"vers":"0.9.9","yanked":false}` + "\n"
	call(cmdBuild, "stale") // stored build and preflight must not bypass a new publication
	call(cmdPreflight, "stale")
	for _, route := range []string{"ci", "remote"} {
		call(func(a *parsed) int { return runCI(a, route) }, "stale")
	}
	delete(bodies, "ri/gh/rightkit-shell")
	call(cmdBuild, "not-checked")
	call(cmdPreflight, "not-checked")
	key, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := treeOf(r.dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"preflight", "build", "test"} {
		if doc := readJSON(resultFile(key, tree, stage)); len(doc) == 0 || doc["pins"] != nil {
			t.Errorf("%s receipt missing or contains mutable registry data", stage)
		}
	}
}

func TestFailedPreflightStillReportsFreshPins(t *testing.T) {
	t.Run("workspace", func(t *testing.T) { failedPinCheck(t, true) })
	t.Run("only web lints", func(t *testing.T) { failedPinCheck(t, false) })
}

func failedPinCheck(t *testing.T, workspace bool) {
	t.Helper()
	bodies := map[string]string{"ri/gh/rightkit-shell": `{"vers":"0.9.8","yanked":false}` + "\n" + `{"vers":"0.9.9","yanked":false}` + "\n"}
	registries(t, bodies)
	t.Setenv("GATE_HOME", filepath.Join(t.TempDir(), "gate"))
	oldRoot, oldReply := reposRoot, stagedJSON
	reposRoot = "any"
	t.Cleanup(func() { reposRoot, stagedJSON = oldRoot, oldReply })
	r := newRepo(t)
	check := "[[check]]\nid = \"fails\"\ncmd = \"exit 19\"\n"
	if workspace {
		check += "[workspace.app]\ndir = \".\"\nkind = \"node\"\nextra_reads = [\"Cargo.lock\"]\nbuild = [\"echo built\"]\n"
	} else {
		r.write("package.json", `{"name":"site","private":true,"scripts":{"lint":"echo checked"}}`)
		r.write("pnpm-lock.yaml", "lockfileVersion: '9.0'\nimporters:\n  .: {}\n")
	}
	r.write(".gate.toml", check)
	r.write("Cargo.lock", cargoLock(appWants, crate("rightkit-shell", "0.9.8")))
	sha := r.commit()
	var reply M
	stagedJSON = &reply
	args := &parsed{pos: []string{r.dir}, val: map[string][]string{"commit": {sha}}, flag: map[string]bool{"json": true}}
	if workspace {
		args.val["workspace"] = []string{"app"}
	}
	code := cmdBuild(args)
	stagedJSON = nil
	pins, ok := reply["pins"].(M)
	if code != exitFailed || !ok || str(pins, "status") != "stale" || str(reply, "error") == "" {
		t.Fatalf("exit=%d, pins=%v, reply=%v", code, pins, reply)
	}
}
