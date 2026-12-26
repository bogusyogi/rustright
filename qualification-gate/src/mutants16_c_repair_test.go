package main

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestMutants16CTriggers proves C2 reads every trigger form: a word after `on:`, a flow list that is closed or not, and a list
// item under it (16-C #330, #332, #344, #345, #359). Each is a workflow a push starts that compiles, so it is C2.
func TestMutants16CTriggers(t *testing.T) {
	for _, row := range []struct{ when, on string }{
		{"a trigger word after on:", "on: push\n"},
		{"a closed flow list", "on: [push]\n"},
		{"an unclosed flow list", "on: [push\n"},
		{"a list item under on:", "on:\n  - push\n"},
		{"a block key under on:", "on:\n  push:\n"},
	} {
		t.Run(row.when, func(t *testing.T) {
			r := stdApp(t)
			r.add(".gate.toml", "\n[ci]\nworkflow = \"ci.yml\"\nref = \"main\"\n")
			r.write(".github/workflows/ci.yml", "name: CI\non:\n  workflow_dispatch:\n    inputs:\n      expected_sha:\n        required: true\n"+
				"      expected_tree:\n        required: true\n      request_id:\n        required: true\njobs:\n  a:\n    runs-on: x\n")
			r.write(".github/workflows/lint.yml", row.on+"jobs:\n  a:\n    steps:\n      - run: cargo build --release\n")
			stdExpect(t, r, "[C2]", row.when)
		})
	}
}

// TestMutants16CCiCompiles proves C2 leaves the CI workflow itself out, and C1 names the trigger the CI workflow has (16-C #302,
// #305): a CI workflow that compiles and is started by a push is C1 only, and C1's message names the push.
func TestMutants16CCiCompiles(t *testing.T) {
	inputs := "      expected_sha:\n        required: true\n      expected_tree:\n        required: true\n      request_id:\n        required: true\n"
	t.Run("a CI workflow that compiles and a push also starts", func(t *testing.T) {
		r := stdApp(t)
		r.add(".gate.toml", "\n[ci]\nworkflow = \"ci.yml\"\nref = \"main\"\n")
		r.write(".github/workflows/ci.yml", "name: CI\non:\n  push:\n  workflow_dispatch:\n    inputs:\n"+inputs+
			"jobs:\n  a:\n    runs-on: x\n    steps:\n      - run: cargo build --release\n")
		stdExpect(t, r, "[C1]", "a CI workflow a push also starts")
	})
	t.Run("a CI workflow a push alone starts", func(t *testing.T) {
		r := stdApp(t)
		r.add(".gate.toml", "\n[ci]\nworkflow = \"ci.yml\"\nref = \"main\"\n")
		r.write(".github/workflows/ci.yml", "name: CI\non:\n  push:\n  workflow_dispatch:\n    inputs:\n"+inputs+"jobs:\n  a:\n    runs-on: x\n")
		_, lines := stdBroken(t, r)
		if got := strings.Join(lines, "\n"); !strings.Contains(got, "started by push") {
			t.Errorf("C1 does not name the push that starts CI:\n%s", got)
		}
	})
}

// TestMutants16CSecretsInBinaries proves a binary file is not read for secrets, and a text file is (16-C #312). The text file
// is the control that shows the detector reaches what it reads.
func TestMutants16CSecretsInBinaries(t *testing.T) {
	const key = "AKIAIOSFODNN7EXAMPLE"
	t.Run("a key in a text file is H2", func(t *testing.T) {
		r := stdApp(t)
		r.write("notes.txt", "key "+key+"\n")
		stdExpect(t, r, "[H2]", "a key in a text file")
	})
	t.Run("a key in a PNG is not read", func(t *testing.T) {
		r := stdApp(t)
		r.write("logo.png", "AKIA"+key[4:]+"\n")
		stdExpect(t, r, "[]", "a key in a PNG")
	})
}

// TestMutants16CShellPublish proves a publish after an exempt dry run is still a publish, because the chain is split at &&
// (16-C #364): the exemption of --dry-run reads its own command only.
func TestMutants16CShellPublish(t *testing.T) {
	if publishes("npm --dry-run && npm publish") == "" {
		t.Error("a publish after a dry run in the same chain is not refused")
	}
	if publishes("npm publish --dry-run") != "" {
		t.Error("a dry run is refused as a publish")
	}
}

// TestMutants16CStepComments proves a .cmd file's REM line is a comment, and a shell script's rem line is code (16-C #275).
func TestMutants16CStepComments(t *testing.T) {
	re := regexp.MustCompile("cargo build")
	if stdCode("run.cmd", "REM cargo build\n", re) {
		t.Error("a REM line in a .cmd file is read as code")
	}
	if !stdCode("run.sh", "rem cargo build\n", re) {
		t.Error("a rem line in a shell script is read as a comment")
	}
}

// TestMutants16CInstallsGarbage proves a package.json that is not JSON is not an install script (16-C #318).
func TestMutants16CInstallsGarbage(t *testing.T) {
	if stdInstalls("{ not json") {
		t.Error("a package.json that is not JSON is read as running an install script")
	}
}

// TestMutants16CInstallCap proves an install runs for at most 30 minutes, or what is left of the request when that is less
// (16-C #135).
func TestMutants16CInstallCap(t *testing.T) {
	if got := installCap(3600); got != 30*time.Minute {
		t.Errorf("an hour left: the install may run %v, wanted 30m0s", got)
	}
	if got := installCap(60); got != time.Minute {
		t.Errorf("a minute left: the install may run %v, wanted 1m0s", got)
	}
}

// TestMutants16CStandardOutcome proves a standard that finds nothing is not reported as timed out (16-C #360).
func TestMutants16CStandardOutcome(t *testing.T) {
	r := stdApp(t)
	sha := r.commit()
	o := standardRow(r.dir, sha, filepath.Join(t.TempDir(), "standard.log"), true)
	if o.timedOut {
		t.Errorf("a standard that ran to its end is reported as timed out: %+v", o)
	}
}
