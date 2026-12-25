package e2e_test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// P110 (Legion, batch 3): the release checks of an app are asked for macOS and Windows, on every system, and no other. Linux is
// asserted too, not skipped. Break that turns it red: internal/discover/cargo.go:162, rightKitSystems gets a third system
// `{"lin", "linux"}` after `{"win", "windows"}`: the Linux run then sees three systems.
func TestP110ReleaseChecksOnMacAndWindowsOnly(t *testing.T) {
	j := newJourney(t)
	j.step("the release checks of an app are the macOS and Windows ones, on every system", func(t *testing.T) {
		j.clear()
		j.write("app/package.json", `{"devDependencies":{"@rightkit/release":"0.6.121"}}`)
		j.write("app/right-release.config.mjs", "export default {};\n")
		j.write("app/pnpm-lock.yaml", "lockfileVersion: '9.0'\n")
		j.write("app/src-tauri/tauri.conf.json", `{"build":{"frontendDist":"../dist"}}`)
		j.write("app/src-tauri/src/main.rs", "fn main() {}\n")
		j.write("tool/src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
		for dir, name := range map[string]string{"app/src-tauri": "shell", "tool": "tool"} {
			j.write(dir+"/Cargo.toml", crate(name))
			j.write(dir+"/Cargo.lock", "version = 4\n")
		}
		var systems []string
		for id, row := range checkRows(j.ask(0, "preflight", "--dry-run")) {
			if !strings.HasPrefix(id, "release-") {
				continue
			}
			if row["workspace"] != "app" {
				t.Errorf("%s is asked of %q, not of the app alone", id, row["workspace"])
			}
			list, _ := row["systems"].([]any)
			for _, s := range list {
				systems = append(systems, fmt.Sprint(s))
			}
		}
		slices.Sort(systems)
		if want := []string{"macos", "windows"}; !slices.Equal(systems, want) {
			t.Errorf("release checks are asked for %v, want %v on every system", systems, want)
		}
	})
}

// P168 (Legion, batch 3): gate version answers at once while another build holds the compile lane. Break that turns it red:
// cli.go, cmdVersion's first line gets `for !laneLock().acquire() { time.Sleep(100 * time.Millisecond) }`, so the query waits.
func TestP168VersionWhileTheLaneIsHeld(t *testing.T) {
	j := newJourney(t)
	j.step("a version query answers while another build holds the compile lane", func(t *testing.T) {
		release := holdLane(t, j.envBox)
		defer release()
		type answer struct {
			code int
			out  string
		}
		got := make(chan answer, 1)
		go func() {
			code, out, _ := j.gate("version")
			got <- answer{code, out}
		}()
		select {
		case a := <-got:
			if a.code != 0 || !strings.HasPrefix(a.out, "simple-gate ") {
				t.Errorf("gate version while the lane is held: exit %d, %q", a.code, a.out)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("gate version waited for the compile lane")
		}
	})
}

// P158 (Legion, batch 3): a changed package command reruns only its own package step: the build and the tests are kept.
// Break that turns it red: pipeline.go:132, after `inputs := ids[...]`, gets
// `inputs = append(inputs[:len(inputs):len(inputs)], [2]string{"whole-workspace", digestOf(ws)})`: every step's key then takes the whole workspace.
func TestP158ChangedPackageCommandReruns(t *testing.T) {
	j := newJourney(t)
	pkg := func(version string) {
		j.plan(planOf(nil, space("app", map[string]any{
			"build":   []string{j.note("built")},
			"tests":   []string{j.note("tested")},
			"package": []any{makes(stepCmd("made", "pkg.txt", version)+" && "+j.note("packaged"), "pkg.txt")},
		})))
	}
	j.step("a changed package command runs its own package step, and not the build or the tests again", func(t *testing.T) {
		j.write("src/lib.rs", "pub fn one() -> u32 {\n    1\n}\n")
		pkg("v1")
		j.commit("the package command, first")
		j.say(0, "build", "--workspace", "app", "--to", "package")
		_ = os.WriteFile(j.ledger, nil, 0o644)
		pkg("v2")
		j.commit("the package command, changed")
		j.say(0, "build", "--workspace", "app", "--to", "package")
		if got := j.noted(); got != "packaged" {
			t.Errorf("a changed package command ran %q, want only packaged", got)
		}
	})
}
