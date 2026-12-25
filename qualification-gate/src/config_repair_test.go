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
