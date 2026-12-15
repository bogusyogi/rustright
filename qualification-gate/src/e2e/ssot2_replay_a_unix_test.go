//go:build !windows

package e2e_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// ssot2ReplayADsymlink builds the helper that leaves a debug bundle and a link to it beside the binaries.
func ssot2ReplayADsymlink(t *testing.T, dir string) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "dsymlink")
	c := exec.Command("go", "build", "-trimpath", "-o", out, filepath.Join(wd, "testdata", "ssot2-replay-a", "dsymlink", "main.go"))
	c.Env = append(os.Environ(), "GOFLAGS=-buildvcs=false")
	if raw, err := c.CombinedOutput(); err != nil {
		t.Fatalf("the dsymlink helper could not be built: %v\n%s", err, raw)
	}
	return out
}

// L119: a release profile that keeps debug info leaves, on macOS, a .dSYM bundle in deps and a link to it beside
// each binary, made again by every later cargo command. With real Cargo (and its split debug info, here .dwp)
// building and testing, and the link made as macOS leaves it, the same request again runs nothing.
func TestL119ADebugBundleLinkBesideTheBinariesDoesNotRerunTheBuild(t *testing.T) {
	s := newStandinBox(t)
	link := ssot2ReplayADsymlink(t, s.tmp)
	manifest, _ := os.ReadFile(filepath.Join(s.repo, "Cargo.toml"))
	s.write("Cargo.toml", string(manifest)+"\n[profile.release]\ndebug = true\nsplit-debuginfo = \"packed\"\n")
	s.ws()["build"] = []any{"cargo build --workspace --locked --release --all-targets", "cargo test --workspace --locked --release --no-run", q(link) + " app"}
	s.ws()["tests"] = []any{"cargo test --workspace --locked --release --lib --bins --tests", q(link) + " app"}
	s.recommit("debug info split out, a bundle link beside the binaries")
	s.startServices()
	first := s.build(t)
	release := filepath.Join(first["target"].(string), "release")
	to, err := os.Readlink(filepath.Join(release, "app.dSYM"))
	if err == nil && !filepath.IsAbs(to) { // Cargo's own link, to the bundle in its build folder, is absolute
		to = filepath.Join(release, to)
	}
	if err != nil || !exists(to) {
		t.Fatalf("no bundle link beside the binaries (%q, %v): the control did not happen", to, err)
	}
	// Split debug info is a .dwp beside the binaries on Linux. On macOS it is the .dSYM bundle rustc makes beside the
	// binary in Cargo's build folder (the gate's shared build_dir: Cargo 1.100 keeps no deps in the target), whose link
	// beside the binaries Cargo made and the helper has made again since, to the same bundle (15 December 2026: macOS was
	// held to the Linux file, then to a deps folder the target no longer has). The helper's own bundle is not Cargo's.
	var made []string
	if runtime.GOOS == "darwin" {
		_ = filepath.WalkDir(ssotCiReported(s.envBox)["build_dir"], func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() && strings.HasPrefix(d.Name(), "app-") && strings.HasSuffix(d.Name(), ".dSYM") {
				made = append(made, path)
				return filepath.SkipDir
			}
			return nil
		})
	} else {
		made, _ = filepath.Glob(filepath.Join(release, "*.dwp"))
	}
	if made = slices.DeleteFunc(made, func(path string) bool { return strings.HasSuffix(path, "-0123456789abcdef.dSYM") }); len(made) == 0 {
		t.Fatal("Cargo split no debug info out of the binaries")
	}
	s.answeredFromStore(t)
	s.nothingNoted(t)
}

// L115 (queue to running handover): a job leaves the queue only once a file says it is running. The broker
// is asked to start a queued job while the folder of running records cannot be written. The returned job id still
// resolves to a queued job (not unknown, not lost), nothing of it runs, and when the folder can be written
// again the same job runs to a result.
func TestL115AQueuedJobStaysQueuedWhileItsRunningFileCannotBeWritten(t *testing.T) {
	b := newBox(t)
	b.write("ws/src.txt", "x\n")
	b.writeConfig(map[string]any{
		"checks":     []map[string]any{{"id": "ok", "cmd": stepCmd("pass")}},
		"workspaces": []map[string]any{{"id": "ws", "dir": "ws", "reads": []string{"ws"}, "b": []string{stepCmd("step", b.ledger, "ws-b", "src.txt", "0.1")}}},
	})
	b.commit("a workspace")
	b.startService("serve")
	_, reply := b.runJSON("b", "--workspace", "ws")
	job := jobIDs(reply)[0]
	running := filepath.Join(b.home, "state", "running")
	if err := os.MkdirAll(running, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(running, 0o755) })
	if err := os.Chmod(running, 0o555); err != nil {
		t.Fatal(err)
	}
	if probe, err := os.Create(filepath.Join(running, "probe")); err == nil {
		_ = probe.Close()
		t.Fatal("the folder of running records could still be written: this user is not held to file modes, so the handover cannot be made to fail here")
	}
	b.startService("broker")
	// the broker has taken the job up: it wrote the job's own record first, and could not write the running file
	started := filepath.Join(b.home, "jobs", job, "job.json")
	for deadline := time.Now().Add(30 * time.Second); !exists(started); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the broker did not try to start the queued job")
		}
	}
	observed := func(when string) {
		t.Helper()
		code, out, errOut := b.gate("status", job, "--json")
		var state map[string]any
		if err := json.Unmarshal([]byte(out), &state); code != 0 || err != nil || state["status"] != "queued" {
			t.Fatalf("%s: the job id returned at the request does not read as queued: %d %s%s", when, code, out, errOut)
		}
		if !exists(filepath.Join(b.home, "queue", job+".json")) {
			t.Fatalf("%s: the job left the queue though no file says it is running", when)
		}
		if exists(filepath.Join(running, job+".json")) || exists(filepath.Join(b.home, "jobs", job, "result.json")) || len(b.ledgerEvents("step")) != 0 {
			t.Fatalf("%s: the job started or ended though its running file was never written", when)
		}
	}
	observed("at the first attempt")
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) { // the broker tries again on every pass
		observed("after more attempts")
	}
	if err := os.Chmod(running, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, results := b.waitJobs(reply); code != 0 || results[0]["status"] != "pass" || len(b.ledgerEvents("step")) != 1 {
		t.Fatalf("the queued job did not run once, to a pass, when the running file could be written: %d %v", code, results)
	}
}
