package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const stopBoundarySlug = "fixture/compile"

func cancelDispatchMock(fixture string) {
	args := os.Args[2:]
	line := strings.Join(args, " ")
	log, err := os.OpenFile(filepath.Join(fixture, "calls"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		os.Exit(91)
	}
	_, err = fmt.Fprintln(log, line)
	if closeErr := log.Close(); err != nil || closeErr != nil {
		os.Exit(91)
	}
	sha := readText(filepath.Join(fixture, "head"))
	switch {
	case slices.Contains(args, "repos/"+stopBoundarySlug):
		fmt.Println("false")
	case slices.Contains(args, "repos/"+stopBoundarySlug+"/git/ref/heads/main"):
		fmt.Print(sha)
	case strings.Contains(line, "/dispatches"):
		if exists(filepath.Join(fixture, "hold-post")) {
			for until := time.Now().Add(5 * time.Second); !exists(filepath.Join(fixture, "release-post")); time.Sleep(5 * time.Millisecond) {
				if time.Now().After(until) {
					os.Exit(92)
				}
			}
		}
		fmt.Println(`{"workflow_run_id": 117}`)
	case slices.Contains(args, "repos/"+stopBoundarySlug+"/actions/runs/117"):
		fmt.Printf("HTTP/2.0 200 OK\n\ncompleted %s success\n", strings.TrimSpace(sha))
	default:
		os.Exit(93)
	}
}

func TestCIStopFencesNewDispatchAndKeepsAnAcceptedRun(t *testing.T) {
	oldEnabled, oldStop := endOnStop, stopping.Load()
	t.Cleanup(func() { endOnStop = oldEnabled; stopping.Store(oldStop) })
	// Deliver the stand-in's response even if a stop was observed in flight.
	// This isolates the watcher: when it knows the accepted ID it must not discard it.
	endOnStop = false
	for _, mode := range []string{"healthy control", "stopped before POST", "stopped with accepted ID"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("GATE_HOME", t.TempDir())
			fixture := t.TempDir()
			t.Setenv("FINDER_CI_CANCEL_MOCK", fixture)
			slowTool(t, "gh")
			repo := initFetchRepo(t, map[string]string{"fixture.txt": "offline witness\n"})
			git := func(args ...string) string {
				t.Helper()
				out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			git("remote", "add", "origin", "https://github.com/"+stopBoundarySlug+".git")
			sha, tree := git("rev-parse", "HEAD"), git("rev-parse", "HEAD^{tree}")
			put := func(name, text string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(fixture, name), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			put("head", sha)
			run := &stageRun{repo: repo, sha: sha, tree: tree, rkey: "ci-stop-fixture", cfg: &Config{CI: &CI{Workflow: "ci.yml", Ref: "main"}}}
			log := filepath.Join(fixture, "calls")
			stopping.Store(mode == "stopped before POST")

			accepted := mode == "stopped with accepted ID"
			handled := make(chan error, 1)
			if accepted {
				put("hold-post", "")
				go func() {
					for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
						if strings.Contains(readText(log), "/dispatches") {
							stopping.Store(true)
							handled <- os.WriteFile(filepath.Join(fixture, "release-post"), nil, 0o644)
							return
						}
					}
					handled <- fmt.Errorf("the mock never reached POST")
				}()
			}
			code, got := run.dispatchAndWatch("remote", stopBoundarySlug, "main")
			if accepted {
				if err := <-handled; err != nil {
					t.Fatal(err)
				}
			}
			calls := readText(log)
			posts := strings.Count(calls, "/dispatches")
			watches := strings.Count(calls, "/actions/runs/117")
			switch mode {
			case "healthy control":
				if code != exitOK || posts != 1 || watches != 1 || str(got, "conclusion") != "success" {
					t.Fatalf("healthy dispatch: exit=%d posts=%d watches=%d reply=%v\n%s", code, posts, watches, got, calls)
				}
			case "stopped before POST":
				if code == exitOK || posts != 0 {
					t.Errorf("observed stop still dispatched: exit=%d posts=%d reply=%v\n%s", code, posts, got, calls)
				}
			case "stopped with accepted ID":
				if id, _ := num(got, "workflow_run_id"); code == exitOK || posts != 1 || watches != 0 || id != 117 ||
					str(got, "url") != "https://github.com/"+stopBoundarySlug+"/actions/runs/117" ||
					!strings.Contains(str(got, "error"), "stopped watching run 117 before a completion was recorded") {
					t.Errorf("accepted run must be named without more polling or claiming it was cancelled: exit=%d posts=%d watches=%d reply=%v\n%s", code, posts, watches, got, calls)
				}
			}
		})
	}
}
