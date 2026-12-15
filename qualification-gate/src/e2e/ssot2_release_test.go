package e2e_test

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// ssot2ReleasePreviousEngine is the gate the native journey keeps as the "installed" one (rustright 2b4e86a, whose parser
// still reads only cargo and go workspaces). The test builds it from its source kept in testdata.
const ssot2ReleasePreviousEngine = "2b4e86a265c54dad2fd7fe819e507c246917efff"

// ssot2ReleasePreGoEngine is an engine from before G20 (8b65fb5, "Go QA is plain go test after Class A"; c3f1a49): its parser
// demands a Class B step ('b') of every Rust-or-Go workspace, which the next schema forbids a Go workspace to have.
const ssot2ReleasePreGoEngine = "c3f1a4927cee62f886e23e7fdeca808fcb80f7d3"

// ssot2ReleaseBuildPreviousGate builds an older engine's gate from its source, kept in testdata/ssot2-release as the
// `git archive` of the commit (Go files and go.mod of qualification-gate/src, test files left out):
//
//	git archive --format=tar <commit> ':(glob)qualification-gate/src/*.go' ':(exclude,glob)qualification-gate/src/*_test.go' \
//	    qualification-gate/src/go.mod | gzip -9n > gate-<commit7>.tgz
//
// It is the same source the hosted workflow reconstructs for the installed gate; the repository's history is not needed.
func ssot2ReleaseBuildPreviousGate(t *testing.T, engine string) string {
	t.Helper()
	packed, err := os.Open(filepath.Join("testdata", "ssot2-release", "gate-"+engine[:7]+".tgz"))
	if err != nil {
		t.Fatalf("the previous engine's source: %v", err)
	}
	defer packed.Close()
	zr, err := gzip.NewReader(packed)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "gate-previous-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		raw, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(dir, filepath.FromSlash(hdr.Name))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bin := filepath.Join(dir, "gate"+exeExt)
	build := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags", "-X main.commit="+engine, "-o", bin, ".")
	build.Dir = filepath.Join(dir, "qualification-gate", "src")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the previous gate: %v\n%s", err, out)
	}
	return bin
}

func ssot2ReleaseDigest(t *testing.T, file string) string {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// ssot2ReleaseHome is what a gate home holds: every installed file's path and content digest (not the lock files and
// run records, which every request touches), so a change to the installation shows.
func ssot2ReleaseHome(t *testing.T, home string) string {
	t.Helper()
	var lines []string
	_ = filepath.Walk(home, func(path string, info os.FileInfo, err error) error {
		rel, _ := filepath.Rel(home, path)
		rel = filepath.ToSlash(rel)
		if err == nil && info.Mode().IsRegular() && !strings.HasPrefix(rel, "state/") && !strings.HasPrefix(rel, "jobs/") && !strings.HasPrefix(rel, "cache/") && !strings.HasPrefix(rel, "artifacts/") && !strings.HasPrefix(rel, "logs/") {
			lines = append(lines, rel+" "+ssot2ReleaseDigest(t, path))
		}
		return nil
	})
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// L1, L99, L178: the installed gate's parser refused the plan of the gate meant to replace it, and no candidate could be
// tried first. Here the previous gate and the candidate each read the same committed plan in a gate home of their own:
// the previous one refuses the new declaration and is left exactly as it was; the candidate qualifies the valid plan
// with its own parser and refuses a malformed one without running anything.
func TestL1L99L178ACandidateParserQualifiesWhatTheInstalledGateRefusesAndTheInstalledGateIsLeftIntact(t *testing.T) {
	previous := ssot2ReleaseBuildPreviousGate(t, ssot2ReleasePreviousEngine)
	preGo := ssot2ReleaseBuildPreviousGate(t, ssot2ReleasePreGoEngine)
	b := newBox(t)
	b.write("web/src.txt", "one\n")
	plan := func(kind, label string) map[string]any {
		ws := map[string]any{"id": "web", "dir": "web", "reads": []string{"web"}, "b": []string{stepCmd("step", b.ledger, "web-build", "src.txt")}}
		if kind != "" {
			ws["kind"] = kind
		}
		return map[string]any{
			"checks":     []map[string]any{{"id": label, "cmd": stepCmd("check", b.ledger, label, "web/src.txt"), "reads": []string{"web"}}},
			"workspaces": []map[string]any{ws},
		}
	}
	installedBin, candidateBin := previous, b.bin
	b.bin = installedBin
	if code, out, errOut := b.gate("version"); code != 0 || !strings.Contains(out, ssot2ReleasePreviousEngine) {
		t.Fatalf("the installed gate does not say it is the previous engine: %d %q %q", code, out, errOut)
	}
	// Good control: the installed gate qualifies a plan written in the declarations it knows.
	b.writeConfig(plan("", "web-known"))
	b.commit("a plan the installed gate reads")
	if code, reply := b.ciJSON("check"); code != 0 || reply["final"] != "pass" || checksRun(b) != "[web-known]" {
		t.Fatalf("good control, the installed gate on a plan it knows: %d %v; checks run %s", code, reply, checksRun(b))
	}
	beforeBin, beforeHome := ssot2ReleaseDigest(t, installedBin), ssot2ReleaseHome(t, b.home)
	b.writeConfig(plan("node", "web-clean"))
	b.commit("a plan with a node workspace")
	ranBefore := len(b.ledgerEvents(""))
	code, out, errOut := b.gate("ci", b.repo, "--to", "check", "--json")
	if code != 2 || !strings.Contains(out, "bad-config") || !strings.Contains(out, `'kind' is \"cargo\" or \"go\"`) || len(b.ledgerEvents("")) != ranBefore {
		t.Fatalf("the installed gate on the node plan: exit %d, want 2 bad-config naming the kind; ran %d events\n%s%s", code, len(b.ledgerEvents(""))-ranBefore, out, errOut)
	}
	if ssot2ReleaseDigest(t, installedBin) != beforeBin || ssot2ReleaseHome(t, b.home) != beforeHome {
		t.Fatalf("a refused plan changed the installed gate or its home:\n%s\n--\n%s", beforeHome, ssot2ReleaseHome(t, b.home))
	}

	// The candidate: qualifies the same commit with its own parser.
	b.bin = candidateBin
	cand, reply := b.ciJSON("check")
	if cand != 0 || reply["final"] != "pass" || checksRun(b) != "[web-clean web-known]" {
		t.Fatalf("the candidate on the valid node plan: %d %v; checks run %s", cand, reply, checksRun(b))
	}

	// An invalid declaration is refused by the candidate too, before any work.
	ran := len(b.ledgerEvents(""))
	b.writeConfig(plan("invalid", "web-clean"))
	b.commit("a malformed kind")
	code, out, errOut = b.gate("ci", b.repo, "--to", "check", "--json")
	if code != 2 || !strings.Contains(out, "bad-config") || !strings.Contains(out, `'kind' is \"cargo\", \"go\" or \"node\"`) || len(b.ledgerEvents("")) != ran {
		t.Fatalf("the candidate on a malformed kind: exit %d, want 2 bad-config; %d new events\n%s%s", code, len(b.ledgerEvents(""))-ran, out, errOut)
	}
	// L178: a Go-only module (no Rust build step) is what the Go schema allows. The installed parser of the day before
	// demands a Class B step of the module, which the replacement's schema forbids: no plan satisfies both. The
	// candidate's own parser admits the Go-only module and runs it, and refuses the shape the old one demanded.
	version, err := exec.Command("go", "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	b.write("qa/go.mod", "module example.org/"+filepath.Base(b.tmp)+"\n\ngo 1.24\n")
	b.write("qa/qa_test.go", "package qa\n\nimport \"testing\"\n\nfunc TestOK(t *testing.T) {}\n")
	goPlan := func(extra map[string]any) {
		ws := map[string]any{"id": "qa", "dir": "qa", "reads": []string{"qa"}, "kind": "go", "toolchain": strings.TrimSpace(string(version)), "tests": []string{"go test -count=1 ."}}
		for k, v := range extra {
			ws[k] = v
		}
		b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "check", "cmd": stepCmd("pass"), "kind": "go", "dir": "qa", "reads": []string{"qa"}}},
			"workspaces": []map[string]any{ws}, "ci": map[string]any{"workflow": "ci.yml"}})
		b.commit("a Go module")
	}
	goPlan(nil)
	b.bin = preGo
	code, out, errOut = b.gate("ci", b.repo, "--to", "b", "--json")
	if code != 2 || !strings.Contains(out, "bad-config") || !strings.Contains(out, "needs at least one Class B step in 'b'") {
		t.Fatalf("the installed gate on a Go-only module: exit %d, want 2 bad-config demanding a Class B step\n%s%s", code, out, errOut)
	}
	b.bin = candidateBin
	code, reply = b.ciJSON("b")
	rows, _ := reply["go_qa"].([]any)
	if code != 0 || len(rows) != 1 || rows[0].(map[string]any)["status"] != "pass" {
		t.Fatalf("the candidate on a Go-only module: %d %v", code, reply)
	}
	goPlan(map[string]any{"b": []string{stepCmd("pass")}}) // what the installed parser asks for
	code, out, errOut = b.gate("ci", b.repo, "--to", "b", "--json")
	if code != 2 || !strings.Contains(out, "bad-config") || !strings.Contains(out, "a Go workspace accepts direct QA and an optional executable build, no b, package or setup") {
		t.Fatalf("the candidate on the shape the installed parser demands: exit %d, want 2 refused\n%s%s", code, out, errOut)
	}
	// The installed gate is still the installed gate after all of that.
	if ssot2ReleaseDigest(t, installedBin) != beforeBin {
		t.Fatal("the installed gate's bytes changed")
	}
}
