package main

import (
	"slices"
	"strings"
	"testing"
)

// Batch 3 (26 December 2026). The discovered steps of a right-release app are right-release build-app and journeys-build, which compile Rust;
// web-build is the web step the setup runs. The test does not write the commands: it writes a RightKit app (the files of the discover tests'
// P228 fixture) into a repository, commits it, and reads the steps the real discovery gives (resolveConfig, the gate's own path).

// rightReleaseFixtureA is a RightKit app with one release-critical journey on macos, as the discover tests write it.
func rightReleaseFixtureA() map[string]string {
	return map[string]string{
		"app/package.json":              `{"scripts":{"build":"vite build"},"devDependencies":{"@rightkit/release":"0.6.120"}}`,
		"app/pnpm-lock.yaml":            "lock\n",
		"app/index.html":                "<p>\n",
		"app/right-release.config.mjs":  "export default {};\n",
		"app/journeys.toml":             "[[adapter]]\nname = \"release\"\nbuild = [\"rustright\", \"cargo\", \"test\", \"--manifest-path\", \"qa-e2e/Cargo.toml\", \"--no-run\"]\n\n[[journey]]\nid = \"J-1\"\nplatforms = [\"macos\", \"windows\"]\nadapter = \"release\"\nrelease_critical = true\n",
		"app/Cargo.toml":                "[workspace]\nmembers = [\"src-tauri\", \"core\"]\n",
		"app/Cargo.lock":                "\n",
		"app/src-tauri/Cargo.toml":      "[package]\nname = \"app_shell\"\nversion = \"0.1.0\"\n",
		"app/src-tauri/src/main.rs":     "fn main() {}\n",
		"app/src-tauri/tauri.conf.json": `{"build":{"frontendDist":"../dist"}}`,
		"app/core/Cargo.toml":           "[package]\nname = \"app_core\"\nversion = \"0.1.0\"\n",
		"app/core/src/lib.rs":           "\n",
		"app/qa-e2e/Cargo.toml":         "[package]\nname = \"app-qa-e2e\"\nversion = \"0.1.0\"\n\n[workspace]\n",
		"app/qa-e2e/Cargo.lock":         "\n",
		"app/qa-e2e/tests/release.rs":   "\n",
	}
}

// TestB3A1DiscoveredRightReleaseStepsAreRust (26 December 2026): every discovered build-app and journeys-build step asks for a list and keeps
// it, and the web step asks for none. A renamed command in the discovery turns this red.
func TestB3A1DiscoveredRightReleaseStepsAreRust(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	r := newRepo(t)
	for name, text := range rightReleaseFixtureA() {
		r.write(name, text)
	}
	sha := r.commit()
	cfg, _, err := resolveConfig(r.dir, sha)
	if err != nil {
		t.Fatalf("the real discovery refused the fixture: %v", err)
	}
	var appSteps, journeySteps, webSteps int
	for _, ws := range cfg.Workspaces {
		for _, step := range slices.Concat(ws.Setup, ws.B, ws.Build, ws.Tests) { // web-build is a setup step
			switch {
			case strings.Contains(step.Cmd, "right-release build-app"):
				appSteps++
				if !listsReadsA(ws, step.Cmd) || !keepsListA(ws, step.Cmd, "listed") {
					t.Errorf("the app build %q does not ask for a list or keep one", step.Cmd)
				}
			case strings.Contains(step.Cmd, "right-release journeys-build"):
				journeySteps++
				if !listsReadsA(ws, step.Cmd) || !keepsListA(ws, step.Cmd, "listed") {
					t.Errorf("the journeys build %q does not ask for a list or keep one", step.Cmd)
				}
			case strings.Contains(step.Cmd, "right-release web-build"):
				webSteps++
				if listsReadsA(ws, step.Cmd) {
					t.Errorf("the web step %q asks for a list", step.Cmd)
				}
			}
		}
	}
	if appSteps == 0 || journeySteps == 0 || webSteps == 0 {
		t.Fatalf("the discovery gave %d app builds, %d journeys builds and %d web steps; the fixture did not produce them", appSteps, journeySteps, webSteps)
	}
}

// TestB3A2EachUnitCountedOnce (26 December 2026): a unit that a build, a test and a check all name is counted once for the workspace, and a
// unit that only Fresh lines name is reused. Before, the sum was per log: the Fresh unit of three logs counted as three reuses.
func TestB3A2EachUnitCountedOnce(t *testing.T) {
	build := "   Compiling foo v1.0.0 (/x)\n"
	test := "       Fresh foo v1.0.0 (/x)\n       Fresh bar v0.1.0 (/y)\n"
	check := "       Fresh foo v1.0.0 (/x)\n"
	built, reused := unitTallyA([]string{build, test, check})
	if built != 1 || reused != 1 {
		t.Fatalf("three logs named foo and bar: built %d, reused %d; want 1 and 1", built, reused)
	}
}

// TestB3A3ConfigReadOncePerStageRun (26 December 2026): a stage run reads the commit's step list once: opening the run keeps the read, and the
// stage uses it, so the reads counter does not move after the run is open.
func TestB3A3ConfigReadOncePerStageRun(t *testing.T) {
	t.Setenv("GATE_HOME", t.TempDir())
	leaveFolder(t)
	ensureHome()
	r := newRepo(t)
	r.write(".gate.toml", "[[check]]\nid = \"ok\"\ncmd = \"true\"\n")
	sha := r.commit()
	before := configResolvesA.Load()
	run, err := openRun(&parsed{pos: []string{r.dir}, val: map[string][]string{"commit": {sha}}})
	if err != nil {
		t.Fatalf("the stage run did not open: %v", err)
	}
	if got := configResolvesA.Load() - before; got != 1 {
		t.Errorf("opening a stage run read the step list %d times, want 1", got)
	}
	if _, _, err := run.list(); err != nil {
		t.Fatal(err)
	}
	if got := configResolvesA.Load() - before; got != 1 {
		t.Errorf("the stage's own use read the step list again: %d reads, want 1", got)
	}
}
