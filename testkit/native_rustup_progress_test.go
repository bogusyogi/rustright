package testkit

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The Rustup observer records an installer's progress, as each Rustup release
// words it, so that RightKit's toolchain journey can interrupt a real install
// while it is under way. Rustup 1.28 names one component per line; Rustup 1.29
// names only how many it is fetching. Other installer output stays out of the ledger.
func nativeRustupProgress(t *testing.T, r *Rig) {
	node := nativeNode(t)
	bin := filepath.Join(r.Root, "rustup-observer")
	Assert(t, os.MkdirAll(bin, 0o755) == nil, "create the Rustup observer folder")
	probe, err := os.ReadFile(ProbePath())
	Assert(t, err == nil, "read observation executable: %v", err)
	observer := filepath.Join(bin, "rustc"+filepath.Ext(ProbePath()))
	ledger := filepath.Join(r.Root, "rustup.jsonl")
	Assert(t, os.WriteFile(observer, probe, 0o755) == nil, "create the Rustup observer")
	raw, err := json.Marshal(M{"Program": node, "Ledger": ledger, "ObserveRustup": true})
	Assert(t, err == nil && os.WriteFile(observer+".json", raw, 0o644) == nil, "bind the Rustup observer")
	lines := []string{
		"info: syncing channel updates for 1.100.1-x86_64-unknown-linux-gnu",
		"info: latest update on 2026-11-27 for version 1.100.1 (20ddd0171 2026-11-25)",
		"info: downloading 3 components",
		"info: downloading component 'rustc'",
		"info: installing component 'rustc'",
		"error: could not read https://user:not-a-secret@example.invalid/dist",
		"warn: the missing active toolchain `1.100.1-x86_64-unknown-linux-gnu` has been auto-installed",
	}
	text, err := json.Marshal(strings.Join(lines, "\r\n") + "\n")
	Assert(t, err == nil, "encode the installer's output: %v", err)
	script := "process.stderr.write(" + string(text) + ")"
	c := exec.Command(observer, "-e", script)
	var stderr bytes.Buffer
	c.Dir, c.Env, c.Stderr = r.Root, r.envList(), &stderr
	Assert(t, c.Run() == nil, "the observed program ended with a failure: %s", stderr.String())
	for _, line := range lines {
		Assert(t, strings.Contains(stderr.String(), line), "the observer did not pass %q through to stderr", line)
	}
	var progress []string
	for _, row := range readWitnessRows(t, ledger) {
		if Text(row, "kind") == "rustup-progress" {
			progress = append(progress, Text(row, "message"))
		}
	}
	want := []string{lines[0], lines[2], lines[3], lines[4]}
	Assert(t, strings.Join(progress, "\n") == strings.Join(want, "\n"), "Rustup progress rows = %q, want %q", progress, want)
}
