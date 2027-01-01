// The fixture uses Linux as the compilation host. Go excludes this file from
// native macOS and Windows test binaries, rather than reporting a skipped journey.
package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Actual frozen cross binary, prior Gate proof, and fresh normal qualification
// remain distinct. A held machine Rust lane must not delay this Go compiler.
func TestJourneyFrozenGoTestArtifact(t *testing.T) {
	j := newJourney(t)
	j.placed = true
	version := goToolchain(t)
	j.write("go.mod", "module example.org/frozenartifact\n\ngo "+strings.TrimPrefix(version, "go")+"\n")
	j.write("cmd/tool/main.go", "package main\nfunc main() { println(1) }\n")
	j.write("cmd/tool/main_test.go", "package main\nimport \"testing\"\nfunc TestOK(t *testing.T) {}\n")
	j.plan(planOf(nil,
		map[string]any{"id": "root", "dir": ".", "kind": "go", "toolchain": version,
			"build": []any{map[string]any{"cmd": `go build -o "$GATE_TARGET_DIR/bin/tool" ./cmd/tool`, "outputs": []string{"bin/tool"}}},
			"tests": []string{"go test -count=1 ./..."}},
		map[string]any{"id": "cross-darwin-arm64", "dir": ".", "kind": "go", "toolchain": version,
			"build": []any{map[string]any{"cmd": `GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o "$GATE_TARGET_DIR/bin/darwin-arm64/" ./cmd/...`, "outputs": []string{"bin/darwin-arm64/tool"}}},
			"tests": []string{stepCmd("pass")}},
		map[string]any{"id": "cross-windows-amd64", "dir": ".", "kind": "go", "toolchain": version,
			"build": []any{map[string]any{"cmd": `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o "$GATE_TARGET_DIR/bin/windows-amd64/" ./cmd/...`, "outputs": []string{"bin/windows-amd64/tool.exe"}}},
			"tests": []string{stepCmd("pass")}},
		map[string]any{"id": "cross-linux-arm64", "dir": ".", "kind": "go", "toolchain": version,
			"build": []any{map[string]any{"cmd": `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o "$GATE_TARGET_DIR/bin/linux-arm64/" ./cmd/...`, "outputs": []string{"bin/linux-arm64/tool", "bin/linux-arm64/missing"}}},
			"tests": []string{stepCmd("pass")}}))
	j.commit("declared frozen cross artifact")
	sha := strings.TrimSpace(j.git("rev-parse", "HEAD"))
	args := []string{"test-artifact", "--commit", sha, "--qualified-workspace", "root", "--workspace", "cross-darwin-arm64", "--reason", "native tester"}
	j.ask(2, args...) // no prior qualification
	j.ask(0, "build", "--commit", sha, "--workspace", "root")
	before := j.ask(0, "stored", "--commit", sha, "--to", "build", "--workspace", "root")
	release := holdLane(t, j.envBox)
	defer release()
	doc := j.ask(0, args...)
	if doc["schema"] != "rustright.test-artifact/1" || doc["status"] != "created" || doc["qualification"] != "prior-only" || doc["release_eligible"] != false ||
		at(doc, "outputs", "bin/darwin-arm64/tool", "goos") != "darwin" || at(doc, "outputs", "bin/darwin-arm64/tool", "goarch") != "arm64" {
		t.Fatalf("wrong artifact receipt: %v", doc)
	}
	if _, err := os.Stat(filepath.Join(fmt.Sprint(doc["folder"]), "bin", "darwin-arm64", "tool")); err != nil {
		t.Fatal(err)
	}
	winArgs := append([]string(nil), args...)
	winArgs[6] = "cross-windows-amd64"
	win := j.ask(0, winArgs...)
	if at(win, "outputs", "bin/windows-amd64/tool.exe", "goos") != "windows" {
		t.Fatalf("wrong Windows artifact: %v", win)
	}
	if runtime.GOARCH != "arm64" {
		bad := append([]string(nil), args...)
		bad[6] = "cross-linux-arm64"
		fail := j.ask(1, bad...)
		if fail["status"] != "failed" {
			t.Fatalf("missing declared artifact not rejected: %v", fail)
		}
		if _, err := os.Stat(filepath.Join(fmt.Sprint(fail["folder"]), "bin", "linux-arm64")); !os.IsNotExist(err) {
			t.Fatalf("failed outputs remained: %v", err)
		}
	}
	after := j.ask(0, "stored", "--commit", sha, "--to", "build", "--workspace", "root")
	for _, field := range []string{"preflight_digest", "build_digest", "test_digest"} {
		if after[field] != before[field] {
			t.Fatalf("artifact mutated prior qualification %s", field)
		}
	}
	// Artifact bytes never become an ordinary stored qualification.
	code, _, _ := j.gate("stored", "--commit", sha, "--to", "build", "--workspace", "cross-darwin-arm64")
	if code == 0 {
		t.Fatal("unsigned test artifact was admitted as ordinary qualification")
	}
	j.write("cmd/tool/main.go", "package main\nfunc main() { println(2) }\n")
	j.ask(2, args...) // modified checkout even with exact prior receipt
	j.commit("new unqualified source")
	args[2] = strings.TrimSpace(j.git("rev-parse", "HEAD"))
	j.ask(2, args...) // source no longer carries the prior receipt
}
