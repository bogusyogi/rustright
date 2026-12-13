package e2e_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Three defects an independent review found on 5 December, from acceptance/test_fixes.py (Integrity), ported
// 11 December 2026.

func stepNamed(result map[string]any, name string) map[string]any {
	for _, s := range result["steps"].([]any) {
		if step := s.(map[string]any); step["name"] == name {
			return step
		}
	}
	return nil
}

func TestIntegrityAStoredOutputThatWasChangedIsRebuiltNotServed(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.startServices()
	ask := func() (map[string]any, []map[string]any) {
		t.Helper()
		_, reply := b.runJSON("package", "--workspace", "ws1")
		wcode, results := b.waitJobs(reply)
		if wcode != 0 {
			t.Fatalf("a package request did not pass: %v", results)
		}
		return reply, results
	}
	_, results := ask()
	stored := filepath.Join(fmt.Sprint(stepNamed(results[0], "package:1")["artifacts"]), "ws1-pack.out")
	good, err := os.ReadFile(stored)
	if err != nil {
		t.Fatal(err)
	}
	if reply, _ := ask(); reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 { // intact: served, nothing runs
		t.Fatalf("an intact stored output was not served: %v", reply)
	}
	f, _ := os.OpenFile(stored, os.O_APPEND|os.O_WRONLY, 0o644)
	_, _ = f.WriteString("tampered")
	_ = f.Close()
	reply, results := ask()
	if len(results) != 1 {
		t.Fatalf("a changed stored output was served: %v", reply)
	}
	again := stepNamed(results[0], "package:1")
	if again == nil || !strings.Contains(fmt.Sprint(again["why"]), "no longer what was stored") {
		t.Fatalf("the package step after its stored output was changed: %v", again)
	}
	if now, _ := os.ReadFile(stored); string(now) != string(good) {
		t.Fatalf("the stored output after the rebuild: %q", now)
	}
	packs := 0
	for _, ev := range b.ledgerEvents("step") {
		if ev["label"] == "ws1-pack" {
			packs++
		}
	}
	if packs != 2 {
		t.Fatalf("the package step ran %d times, want 2", packs)
	}
	if reply, _ := ask(); reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("asked again after the rebuild: %v", reply)
	}
}

// editsTheCommit builds a workspace whose one step is cmd, and holds that the job fails as having edited the commit.
func editsTheCommit(t *testing.T, b *envBox) map[string]any {
	t.Helper()
	_, reply := b.runJSON("b")
	wcode, results := b.waitJobs(reply)
	steps := results[0]["steps"].([]any)
	step := steps[len(steps)-1].(map[string]any)
	if wcode != 1 || results[0]["status"] != "fail" || step["status"] != "fail" || step["reason"] != "edited-the-commit" {
		t.Fatalf("a step that changed the commit: %d %v %v", wcode, results[0]["status"], step)
	}
	return step
}

func TestIntegrityABuildStepThatChangesTheCommitsFilesFails(t *testing.T) {
	b := newBox(t)
	b.write("ws/src.txt", "as committed\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": []string{stepCmd("edit", "src.txt", "changed by the build")}}},
	})
	b.commit("a step that edits a tracked file")
	b.startServices()
	step := editsTheCommit(t, b)
	if fmt.Sprint(step["edited"]) != "[ws/src.txt]" {
		t.Fatalf("the step does not name the file it edited: %v", step["edited"])
	}
	copies := 0
	_ = filepath.Walk(filepath.Join(b.home, "builds"), func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && info.Name() == "src.txt" {
			copies++
			if got, _ := os.ReadFile(path); string(got) != "as committed\n" { // put back as committed
				t.Errorf("%s was left as the step wrote it: %q", path, got)
			}
		}
		return nil
	})
	if got, _ := os.ReadFile(filepath.Join(b.repo, "ws", "src.txt")); copies == 0 || string(got) != "as committed\n" {
		t.Fatalf("%d copies found; the repository's own file: %q", copies, got)
	}
	_, reply := b.runJSON("b") // no pass was stored
	if reply["status"] != "queued" {
		t.Fatalf("a pass was stored for a step that edited the commit: %v", reply)
	}
	b.gate("cancel", reply["jobs"].([]any)[0].(map[string]any)["job"].(string))
}

func TestIntegrityAStepThatMovesHeadToAnotherCommitWithTheSameFilesFails(t *testing.T) {
	// Found by the independent review: the files matched the commit, so the gate reported success, though the
	// copy's HEAD was elsewhere.
	b := newBox(t)
	b.write("ws/src.txt", "as committed\n")
	b.writeConfig(map[string]any{
		"checks": []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"},
			"b": []string{"git -c user.email=t@example.com -c user.name=test commit -q --allow-empty -m other-commit-same-files"}}},
	})
	sha := b.commit("a step that moves HEAD")
	b.startServices()
	if step := editsTheCommit(t, b); !strings.Contains(fmt.Sprint(step["tail"]), "HEAD was moved off the commit") {
		t.Fatalf("the failure does not say HEAD was moved: %v", step["tail"])
	}
	if now := b.git("rev-parse", "HEAD"); now != sha { // the developer's repository is untouched
		t.Fatalf("the repository's own HEAD moved: %s", now)
	}
	editsTheCommit(t, b) // no pass was stored, the copy was put back, and it is caught again
}

// E2, 12 December: right-release publishes only bytes whose SHA-256 the gate recorded for the commit. A workspace
// answered entirely from the store had no job, and the reply named neither the stored package nor its digests.
// Every passing package step's entry, the reply for a cached workspace and `gate stored` now say both.
func TestIntegrityTheStoredPackageAndItsDigestsAreNamedBuiltOrCached(t *testing.T) {
	b := newBox(t)
	seedToyRepo(b)
	b.startServices()
	_, reply := b.runJSON("package", "--workspace", "ws1")
	code, results := b.waitJobs(reply)
	if code != 0 {
		t.Fatalf("the package request: %v", results)
	}
	step := stepNamed(results[0], "package:1")
	folder := fmt.Sprint(step["artifacts"])
	raw, err := os.ReadFile(filepath.Join(folder, "ws1-pack.out"))
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	if got := fmt.Sprint(step["sha256"].(map[string]any)["ws1-pack.out"]); got != digest {
		t.Fatalf("the built step's recorded digest: %s, the file's %s", got, digest)
	}
	// The same request again: nothing runs, and the reply still says where the package is and what it is.
	_, reply = b.runJSON("package", "--workspace", "ws1")
	if reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("the identical request ran something: %v", reply)
	}
	kept := reply["stored"].(map[string]any)["ws1"].([]any)
	var pack map[string]any
	for _, k := range kept {
		if k.(map[string]any)["step"] == "package:1" {
			pack = k.(map[string]any)
		}
	}
	if pack == nil || pack["folder"] != folder || fmt.Sprint(pack["sha256"].(map[string]any)["ws1-pack.out"]) != digest {
		t.Fatalf("the cached workspace's reply: %v", reply["stored"])
	}
	// gate stored reads the same, runs nothing, and passes only with Class A passed and every output kept.
	code, out, _ := b.gate("stored", b.repo, "--workspace", "ws1")
	if code != 0 || !strings.Contains(out, digest) || !strings.Contains(out, `"class_a": "pass"`) {
		t.Fatalf("gate stored: %d\n%s", code, out)
	}
	b.write("ws1/src.txt", "a commit not packaged\n")
	b.commit("not packaged")
	if _, reply := b.runJSON("check"); reply["status"] != "pass" { // Class A passes; nothing is packaged
		t.Fatalf("Class A of the second commit: %v", reply)
	}
	if code, out, _ := b.gate("stored", b.repo, "--workspace", "ws1"); code == 0 || !strings.Contains(out, `"class_a": "pass"`) ||
		!strings.Contains(out, "package:1") {
		t.Fatalf("gate stored for a commit never packaged: %d\n%s", code, out)
	}
}

// Savant B1 (13 December): a test step's declared output is held to what was stored, as a build's is. Deleted or
// changed after it passed, it is not answered as stored (gate stored exits 1 and names the step), and the test
// step runs again.
func TestIntegrityATestStepsStoredOutputDeletedOrChangedIsNotStored(t *testing.T) {
	for _, harm := range []string{"deleted", "changed"} {
		b := newBox(t)
		b.write("app/a.txt", "1\n")
		b.writeConfig(map[string]any{"checks": []map[string]any{{"id": "c1", "cmd": stepCmd("pass"), "reads": []string{"app"}}},
			"workspaces": []map[string]any{{"id": "app", "dir": "app", "reads": []string{"app"}, "b": []string{stepCmd("pass")},
				"package": []string{stepCmd("pass")},
				"tests":   []map[string]any{{"cmd": stepCmd("step", b.ledger, "report", "a.txt"), "outputs": []string{"report.out"}}}}}})
		b.commit("a test step with an output")
		b.startServices()
		_, reply := b.runJSON("package")
		if code, results := b.waitJobs(reply); code != 0 {
			t.Fatalf("%s: the first run: %v", harm, results)
		}
		if code, out, _ := b.gate("stored", b.repo, "--to", "package"); code != 0 || !strings.Contains(out, "report.out") {
			t.Fatalf("%s: the stored output after a pass: %d %s", harm, code, out)
		}
		kept, _ := filepath.Glob(filepath.Join(b.home, "artifacts", "*", "report.out"))
		if len(kept) != 1 {
			t.Fatalf("%s: the stored copy: %v", harm, kept)
		}
		if harm == "deleted" {
			_ = os.Remove(kept[0])
		} else {
			_ = os.WriteFile(kept[0], []byte("tampered\n"), 0o644)
		}
		code, out, _ := b.gate("stored", b.repo, "--to", "package")
		if code == 0 || !strings.Contains(out, `"not_stored"`) || !strings.Contains(out, "test:1") {
			t.Fatalf("%s: a test step's output was answered as stored: %d %s", harm, code, out)
		}
		_, reply = b.runJSON("package")
		if _, results := b.waitJobs(reply); len(results) != 1 || stepNamed(results[0], "test:1")["status"] != "pass" {
			t.Fatalf("%s: the test step did not run again: %v", harm, reply)
		}
	}
}
