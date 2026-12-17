package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func captureInspectSteps(t *testing.T, repo string) []byte {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := cmdInspect([]string{"--steps", repo})
	_ = w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	if code != exitOK {
		t.Fatalf("_inspect --steps exited %d: %s", code, buf.String())
	}
	return buf.Bytes()
}

// S1: `_inspect --steps` prints every resolved check and workspace step, the same bytes on every run, from a
// gate.json and from a .gate.toml, and needs neither a service nor a gate home nor a floor.json.
func TestInspectSteps(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home") // never made: step inspection must not need or create it
	t.Setenv("GATE_HOME", home)
	const pkg = "[package]\nname = \"x\"\nversion = \"0.1.0\"\n"
	fixtures := map[string]map[string]string{
		"commit: gate.json": {
			"gate.json": `{
 "checks": [
  {"id": "standard", "standard": true},
  {"id": "docs", "cmd": "git diff --check", "reads": ["docs"]}
 ],
 "workspaces": [
  {"id": "app", "dir": ".", "reads": ["src", "Cargo.toml", "Cargo.lock"],
   "b": [{"cmd": "cargo clippy --release --locked"}],
   "build": [{"cmd": "cargo build --release --locked", "outputs": ["target/release/x"]}],
   "tests": [{"cmd": "cargo test --release --locked"}]}
 ]
}`,
			"Cargo.toml": pkg, "Cargo.lock": "# lock\n", "src/main.rs": "fn main() {}\n",
		},
		"commit: .gate.toml": {
			".gate.toml": "[[check]]\nid = \"docs\"\ncmd = 'git diff --check'\nreads = [\"docs\"]\n",
			"Cargo.toml": pkg, "Cargo.lock": "# lock\n", "src/main.rs": "fn main() {}\n",
			"rust-toolchain.toml": "[toolchain]\nchannel = \"1.100.1\"\n",
		},
	}
	for source, files := range fixtures {
		repo := initFetchRepo(t, files)
		first, second := captureInspectSteps(t, repo), captureInspectSteps(t, repo)
		if !bytes.Equal(first, second) {
			t.Fatalf("%s: two runs differ:\n%s\n---\n%s", source, first, second)
		}
		var out struct {
			Commit    string `json:"commit"`
			Error     string `json:"error"`
			StepsFrom string `json:"steps_from"`
			Checks    []struct {
				ID, Cmd  string
				Reads    []string
				Standard bool
			} `json:"checks"`
			Workspaces []struct {
				ID           string
				Build, Tests []struct{ Cmd string }
			} `json:"workspaces"`
		}
		if err := json.Unmarshal(first, &out); err != nil {
			t.Fatalf("%s: not JSON (%v): %s", source, err, first)
		}
		if out.Error != "" || out.StepsFrom != source || len(out.Commit) != 40 {
			t.Fatalf("%s: unresolved: %s", source, first)
		}
		docs := false
		for _, c := range out.Checks {
			docs = docs || (c.ID == "docs" && c.Cmd == "git diff --check" && len(c.Reads) == 1 && c.Reads[0] == "docs")
		}
		if !docs {
			t.Errorf("%s: the docs check, its command and its reads are not listed: %s", source, first)
		}
		if len(out.Workspaces) == 0 || len(out.Workspaces[0].Build) == 0 || out.Workspaces[0].Build[0].Cmd == "" {
			t.Errorf("%s: no workspace build step is listed: %s", source, first)
		}
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Errorf("step inspection made the gate home %s", home)
	}
}
