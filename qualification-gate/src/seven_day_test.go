package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise the actual resolver, including its disk proof, across independent Gate homes.
// A source edit must not repeat the four tree queries. A feature edit must repeat them.
func TestSevenDayResolverReuse(t *testing.T) {
	rustup := os.Getenv("RUSTUP_HOME")
	if rustup == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		rustup = filepath.Join(home, ".rustup")
	}
	isolateAccountCache(t)
	t.Setenv("RUSTUP_HOME", rustup)
	t.Setenv("GATE_HOME", t.TempDir())
	r := newRepo(t)
	r.write("rust-toolchain.toml", "[toolchain]\nchannel = \"1.100.1\"\n")
	r.write("Cargo.toml", `[workspace]
resolver = "3"
members = ["app","lib"]
`)
	r.write("lib/Cargo.toml", `[package]
name = "support"
version = "0.1.0"
edition = "2021"
[features]
host = []
target = []
test_only = []
changed = []
`)
	r.write("lib/src/lib.rs", "pub fn helper() {}\n")
	manifest := `[package]
name = "app"
version = "0.1.0"
edition = "2021"
[dependencies]
support = { path = "../lib", features = ["target"] }
[build-dependencies]
support = { path = "../lib", features = ["host"] }
[dev-dependencies]
support = { path = "../lib", features = ["test_only"] }
`
	r.write("app/Cargo.toml", manifest)
	r.write("app/src/lib.rs", "pub fn app() {}\n")
	r.write("app/build.rs", "fn main() { support::helper(); }\n")
	r.write("Cargo.lock", `version = 4

[[package]]
name = "app"
version = "0.1.0"
dependencies = [
 "support",
]

[[package]]
name = "support"
version = "0.1.0"
`)
	key, err := repoKey(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	resolve := func(sha string, warm bool) map[string]string {
		t.Helper()
		_, digest, ok := privateCargoInputs(r.dir, sha, now()+60)
		if !ok {
			t.Fatal("cannot read graph inputs")
		}
		run := stageRun{repo: r.dir, sha: sha, rkey: key}
		logs := t.TempDir()
		graph := run.resolveCohort(cargoFeatures{}, stepEnv(nil).with("CARGO_TERM_COLOR", "never"), []string{"app"}, logs, now()+60, "same toolchain", digest)
		probes, err := filepath.Glob(filepath.Join(logs, "resolution-*.log"))
		if err != nil || len(graph) == 0 || warm != (len(probes) == 0) {
			t.Fatalf("warm=%t probes=%d graph=%v err=%v", warm, len(probes), graph, err)
		}
		return graph
	}
	first := resolve(r.commit(), false)
	projection := func(g map[string]string, mode string) string {
		t.Helper()
		for k, v := range g {
			if strings.HasPrefix(k, mode+":support v") {
				return v
			}
		}
		t.Fatalf("missing %s projection in %v", mode, g)
		return ""
	}
	if projection(first, "target") != "target" || projection(first, "target,dev") != "target,test_only" || projection(first, "normal,build") != "host||target" {
		t.Fatalf("host, target or dev features leaked: %v", first)
	}
	t.Setenv("GATE_HOME", t.TempDir())
	r.write("app/src/lib.rs", "pub fn edited() {}\n")
	if !maps.Equal(first, resolve(r.commit(), true)) {
		t.Fatal("source edit changed feature graph")
	}
	r.write("app/Cargo.toml", strings.Replace(manifest, `["target"]`, `["changed"]`, 1))
	if got := projection(resolve(r.commit(), false), "target"); got != "changed" {
		t.Fatalf("stale feature selection %q", got)
	}
}

// Check that a child can wait behind a real lock holder without charging
// the parent process's queue counter or losing the child's work budget.
func TestSevenDayNestedQueue(t *testing.T) {
	const childKey = "RR_TEST_SEVEN_DAY_CHILD"
	if root := os.Getenv(childKey); root != "" {
		sharedRoot = func() (string, error) { return root, nil }
		lane := laneLock()
		defer lane.release()
		deadline := now() + 60
		job := M{"deadline": deadline}
		if why := takeLane(lane, job); why != "" {
			t.Fatal(why)
		}
		extended, _ := num(job, "deadline")
		if !inheritedArrival() || inLineS() < 0.05 || extended-deadline < inLineS()-0.001 {
			t.Fatalf("arrival=%v wait=%v extension=%v", inheritedArrival(), inLineS(), extended-deadline)
		}
		return
	}
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	before := inLine.Load()
	lane := laneLock()
	if !lane.acquire() {
		t.Fatal("cannot hold isolated lane")
	}
	defer lane.release()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSevenDayNestedQueue$", "-test.v")
	t.Setenv(childKey, sharedPath())
	t.Setenv("GATE_ARRIVED", strconv.FormatInt(time.Now().UnixNano(), 10))
	done := make(chan error, 1)
	go func() {
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: TestSevenDayNestedQueue") {
			err = fmt.Errorf("child %v: %s", err, out)
		}
		done <- err
	}()
	for {
		select {
		case err := <-done:
			t.Fatalf("child exited before admission: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
		if tickets, err := os.ReadDir(lane.path + ".queue"); err == nil && len(tickets) > 0 {
			break
		}
	}
	// A ticket appears before the first lock attempt. Hold through one 50 ms poll
	// so even a very fast child has a measurable wait to recover.
	time.Sleep(65 * time.Millisecond)
	lane.release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if inLine.Load() != before {
		t.Fatal("child queue wait charged to parent")
	}
}

func TestSevenDayCheckPreservesPackage(t *testing.T) {
	isolateAccountCache(t)
	t.Setenv("GATE_HOME", t.TempDir())
	ensureHome()
	old := reposRoot
	reposRoot = "any"
	t.Cleanup(func() { reposRoot = old })
	r := newRepo(t)
	r.write(".gate.toml", `[[check]]
id = "ok"
cmd = "git grep -q ready -- input.txt"
reads = ["input.txt"]

[workspace.demo]
dir = "."
kind = "node"
extra_reads = [".gate.toml", "input.txt"]
b = ["git status --porcelain"]
build = ["git rev-parse HEAD"]
tests = ["git status --porcelain"]
`)
	r.write("input.txt", "ready\n")
	sha := r.commit()
	args := []string{r.dir, "--commit", sha, "--workspace", "demo"}
	if code := cliMain(append([]string{"build"}, args...)); code != exitOK {
		t.Fatalf("initial build exit %d", code)
	}
	key, _ := repoKey(r.dir)
	tree, _ := treeOf(r.dir, sha)
	receipts := map[string]string{}
	for _, stage := range []string{"build", "test"} {
		file := resultFile(key, tree, stage)
		receipts[file] = readText(file)
		if receipts[file] == "" {
			t.Fatalf("missing %s receipt", stage)
		}
	}
	for _, ready := range []bool{true, false} {
		if !ready {
			r.write("input.txt", "broken\n")
			sha = r.commit()
		}
		code, doc := captureCLIJSON(t, "check", r.dir, "--commit", sha, "--workspace", "demo", "--json")
		if (code == exitOK) != ready || (!ready && str(doc, "status") != "fail") {
			t.Fatalf("ready=%t exit=%d result=%v", ready, code, doc)
		}
		if !ready {
			failedTree, err := treeOf(r.dir, sha)
			if err != nil {
				t.Fatal(err)
			}
			for _, stage := range []string{"build", "test"} {
				if isFile(resultFile(key, failedTree, stage)) {
					t.Fatalf("failed check minted %s", stage)
				}
			}
		}
		for file, want := range receipts {
			if readText(file) != want {
				t.Fatalf("check mutated %s", file)
			}
		}
	}
}

// Build the long branch in a single Git import. Measure the policy walk only.
// A one-commit removal in the middle must invalidate a restored legacy claim.
func TestSevenDay250CommitHistory(t *testing.T) {
	r, base := q1Repo(t)
	var history strings.Builder
	for i := 1; i <= 250; i++ {
		fmt.Fprintf(&history, "commit refs/heads/long-walk\ncommitter Gate <gate@example.invalid> %d +0000\ndata 4\nedit\n", 1700000000+i)
		if i == 1 {
			fmt.Fprintf(&history, "from %s\n", base)
		}
		fmt.Fprintf(&history, "M 100644 inline notes.txt\ndata 3\n%03d\n", i)
		if i == 125 || i == 126 {
			body := q1Held
			if i == 125 {
				body = "{}"
			}
			fmt.Fprintf(&history, "M 100644 inline package.json\ndata %d\n%s\n", len(body), body)
		}
		history.WriteByte('\n')
	}
	cmd := exec.Command(gitProgram(), "fast-import", "--quiet")
	cmd.Dir = r.dir
	cmd.Stdin = strings.NewReader(history.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("history import %v: %s", err, out)
	}
	tip := r.git("rev-parse", "long-walk")
	if n := r.git("rev-list", "--count", base+".."+tip); n != "250" {
		t.Fatalf("branch contains %s commits", n)
	}
	r.write("package.json", "{}")
	var calls atomic.Int32
	start := time.Now()
	kept := standardKeptImpl(r.dir, tip, func(read func(string) string, slug string, files map[string]bool) map[string]bool {
		calls.Add(1)
		return q1LinesAt(read, slug, files)
	})
	elapsed := time.Since(start)
	t.Logf("250 commits, %d policy evaluations in %v", calls.Load(), elapsed)
	if kept == nil || len(kept) != 0 || calls.Load() != 2 {
		t.Fatalf("walk missed removal or rescanned unchanged inputs: kept=%v calls=%d", kept, calls.Load())
	}
}
