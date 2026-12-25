package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// P125 guard: a build with a declared output is not answered while its stored output is deleted or changed in one byte
// at the same size; the next request builds it again and stores it again.
func TestP125(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the build step is a POSIX shell command")
	}
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	r := newRepo(t)
	r.write("a.txt", "x\n")
	sha := r.commit()
	cfg := &Config{repo: r.dir, sha: sha, probeOnly: true, Workspaces: []Workspace{{ID: "app", Dir: ".", Kind: "node", TimeoutS: 60,
		Build: []Step{{Cmd: `echo 3 > "$GATE_TARGET_DIR/app"`, Outputs: []string{"app"}}}}}}
	ws := cfg.workspace("app")
	rkey, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	target := outputsDir(rkey, ws.ID)
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	env := stepEnv(nil).with("GATE_TARGET_DIR", target)
	// request plans the workspace as a runner does, runs the build if it is not answered as passed, and reports the planned step
	request := func(why string) (bool, planStep) {
		t.Helper()
		steps, err := workspacePlan(r.dir, sha, cfg, ws, "package", true)
		if err != nil {
			t.Fatalf("%s: %v", why, err)
		}
		var build planStep
		for _, s := range steps {
			if s.Class == "build" {
				build = s
			}
		}
		if build.Name == "" {
			t.Fatalf("%s: no build step is planned", why)
		}
		if build.Hit {
			return true, build
		}
		report := runSteps(M{"id": why, "repo": r.dir, "repo_key": rkey, "commit": sha, "workspace": "app", "deadline": now() + 60},
			steps, false, r.dir, env, t.TempDir(), ws, sha, target)
		for _, entry := range report {
			if entry["name"] == build.Name && entry["status"] != "pass" {
				t.Fatalf("%s: the build did not pass: %v", why, entry)
			}
		}
		return false, build
	}
	if answered, _ := request("the first request"); answered {
		t.Fatal("nothing was built, yet the first request was answered as passed")
	}
	answered, build := request("the second request, nothing changed")
	if !answered {
		t.Fatal("an unchanged build was not answered")
	}
	stored := filepath.Join(p("artifacts", build.Key), "app")
	if err := os.Remove(stored); err != nil {
		t.Fatal(err)
	}
	if answered, _ := request("after its stored output was deleted"); answered {
		t.Error("a build whose stored output was deleted was answered as passed")
	}
	if got, err := os.ReadFile(stored); err != nil || string(got) != "3\n" {
		t.Fatalf("the stored output after the rebuild is %q, %v; want %q", got, err, "3\n")
	}
	// one byte changed at the same size, with the time kept as it was
	made, err := os.Stat(stored)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stored, []byte("4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(stored, made.ModTime(), made.ModTime()); err != nil {
		t.Fatal(err)
	}
	if answered, _ := request("after one byte of its stored output changed"); answered {
		t.Error("a stored output changed in one byte at the same size was answered as passed")
	}
	if got, _ := os.ReadFile(stored); string(got) != "3\n" {
		t.Errorf("the stored output after the rebuild is %q, want %q", got, "3\n")
	}
}
