package main

import (
	"encoding/json"
	"testing"
)

// TestP179 proves a build step whose command publishes or signs is refused by parseConfig before it runs, while a step that signs
// through right-release, names a publish script or only reads a release is accepted.
func TestP179(t *testing.T) {
	step := func(cmd string) string {
		raw, _ := json.Marshal(cmd)
		return `{"checks": [{"id": "a", "cmd": "x"}], "workspaces": [{"id": "w", "b": ["cargo clippy --release"], "build": [` + string(raw) + `]}]}`
	}
	for _, cmd := range []string{
		"gh release create v1.0.0 dist/app.zip",
		"gh release upload v1.0.0 dist/app.zip",
		"npm publish --access public",
		"pnpm publish --no-git-checks",
		"cargo publish --locked",
		"pnpm exec right-release publish --platform mac",
		"codesign --force --sign 6KLGD3LLKF dist/app.app",
		"xcrun notarytool submit dist/app.zip --wait",
		"signtool sign /fd SHA256 app.exe",
	} {
		if _, err := parseConfig(step(cmd), "plan.json"); err == nil {
			t.Errorf("%q was accepted: a step that publishes or signs is refused before it runs", cmd)
		}
	}
	for _, cmd := range []string{
		"pnpm exec right-release package --config right-release.config.mjs --platform mac",
		"node scripts/ci/publish-swift.mjs qualify",
		"gh release view v1.0.0",
		"cargo build --release",
	} {
		if _, err := parseConfig(step(cmd), "plan.json"); err != nil {
			t.Errorf("%q was refused: %v", cmd, err)
		}
	}
}

// TestP179Shell proves a command is read as the shell reads it: quotes inside a word, cmd's caret, a joined line, a path with .exe
// and any letter case do not hide a publish; a read of a release, or a quoted word that is not publishing, is accepted.
func TestP179Shell(t *testing.T) {
	step := func(cmd string) string {
		raw, _ := json.Marshal(cmd)
		return `{"checks": [{"id": "a", "cmd": "x"}], "workspaces": [{"id": "w", "b": ["cargo clippy --release"], "build": [` + string(raw) + `]}]}`
	}
	for _, cmd := range []string{
		`npm "publish" --access public`,
		`"gh" release create v1`,
		`gh ^release create v1`,
		"GH RELEASE CREATE v1",
		"gh release \\\ncreate v1",
		`C:\tools\npm.cmd publish`,
		`"C:\tools\gh.exe" release upload v1 a.zip`,
		"$(which npm) publish",
	} {
		if _, err := parseConfig(step(cmd), "plan.json"); err == nil {
			t.Errorf("%q was accepted: the shell reads it as a publish", cmd)
		}
	}
	for _, cmd := range []string{
		`"gh" release list`,
		`"npm" run build`,
		"echo publish",
	} {
		if _, err := parseConfig(step(cmd), "plan.json"); err != nil {
			t.Errorf("%q was refused: %v", cmd, err)
		}
	}
}

// TestP179Gh proves gh with flags before release, gh api writing a release, rcodesign, right-release sign-*, docker push and twine
// upload are refused, and that --dry-run, --help, codesign's verify and display, signtool verify and the release reads are not.
// A publish named in a script file or an npm script cannot be seen in the step's text; that is a separate problem.
func TestP179Gh(t *testing.T) {
	step := func(cmd string) string {
		raw, _ := json.Marshal(cmd)
		return `{"checks": [{"id": "a", "cmd": "x"}], "workspaces": [{"id": "w", "b": ["cargo clippy --release"], "build": [` + string(raw) + `]}]}`
	}
	for _, cmd := range []string{
		"gh -R o/r release create v1",
		"gh api -X POST repos/o/r/releases",
		"gh api --method DELETE repos/o/r/releases/1",
		"rcodesign sign app.dmg",
		"right-release sign-windows app.exe",
		"right-release sign-macos app.app",
		"docker push example/app:1",
		"twine upload dist/app.whl",
	} {
		if _, err := parseConfig(step(cmd), "plan.json"); err == nil {
			t.Errorf("%q was accepted: it publishes or signs", cmd)
		}
	}
	for _, cmd := range []string{
		"npm publish --dry-run",
		"cargo publish --dry-run",
		"npm publish --help",
		"codesign --verify app.app",
		"codesign -d app.app",
		"signtool verify /pa app.exe",
		"gh release view v1",
		"gh release download v1",
		"gh api repos/o/r/releases",
		"gh api -X GET repos/o/r/releases",
		"gh api -X POST repos/o/r/issues",
	} {
		if _, err := parseConfig(step(cmd), "plan.json"); err != nil {
			t.Errorf("%q was refused: %v", cmd, err)
		}
	}
}

// TestP179Checks proves a check's command is held to the same rule as a step's, and that a check that only reads is accepted.
func TestP179Checks(t *testing.T) {
	check := func(cmd string) string {
		raw, _ := json.Marshal(cmd)
		return `{"checks": [{"id": "a", "cmd": ` + string(raw) + `}], "workspaces": [{"id": "w", "b": ["cargo clippy --release"], "build": ["cargo build --release"]}]}`
	}
	for _, cmd := range []string{"npm publish", "codesign --sign 6KLGD3LLKF app.app"} {
		if _, err := parseConfig(check(cmd), "plan.json"); err == nil {
			t.Errorf("a check %q was accepted: it publishes or signs", cmd)
		}
	}
	for _, cmd := range []string{"node --test scripts/publish.test.mjs", "codesign --verify app.app"} {
		if _, err := parseConfig(check(cmd), "plan.json"); err != nil {
			t.Errorf("a check %q was refused: %v", cmd, err)
		}
	}
}

// TestP179Quiet proves a signing tool that signs is refused whatever else its command checks, and only a command that asks
// codesign, rcodesign or signtool to check, without a sign request, is accepted; security import is refused, a read of identities is not.
func TestP179Quiet(t *testing.T) {
	step := func(cmd string) string {
		raw, _ := json.Marshal(cmd)
		return `{"checks": [{"id": "a", "cmd": "x"}], "workspaces": [{"id": "w", "b": ["cargo clippy --release"], "build": [` + string(raw) + `]}]}`
	}
	for _, cmd := range []string{
		`codesign -s "Developer ID" -v app.app`,
		"codesign -sDEVID -v app.app",
		"codesign --sign=DEVID --verify app.app",
		"codesign -fs DEVID -d app.app",
		"signtool verify /pa app.exe sign",
		"rcodesign verify -s DEVID app.app",
		"security import cert.p12 -k login.keychain",
	} {
		if _, err := parseConfig(step(cmd), "plan.json"); err == nil {
			t.Errorf("%q was accepted: it signs or imports a signing identity", cmd)
		}
	}
	for _, cmd := range []string{
		"codesign --verify app.app",
		"codesign -v app.app",
		"codesign -d app.app",
		"codesign --display --verbose=4 app.app",
		"signtool verify /pa app.exe",
		"rcodesign verify app.app",
		"security find-identity -v -p codesigning",
	} {
		if _, err := parseConfig(step(cmd), "plan.json"); err != nil {
			t.Errorf("%q was refused: %v", cmd, err)
		}
	}
}
