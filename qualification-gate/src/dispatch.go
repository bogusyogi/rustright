package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// The repository on GitHub, from its origin: "owner/name".
var githubSlug = regexp.MustCompile(`github\.com[:/]+([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+?)(?:\.git)?/?$`)

func ghRun(args ...string) (string, error) {
	c := exec.Command("gh", args...)
	quiet(c)
	out, err := c.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// dispatchCI starts the repository's CI for a commit. It is reached only from `gate ci --to ci`, after Class A and
// every local step passed for that commit in the same run; there is no command that reaches it otherwise. A private
// repository is not given CI: what another machine must build waits for that machine. A dispatch is sent once: a
// record of it is kept, and one whose outcome is not known is looked into before anything is sent again.
func dispatchCI(repo, sha string) (M, error) {
	cfg, _, err := resolveConfig(repo, sha)
	if err != nil {
		return nil, err
	} else if cfg.CI == nil {
		return nil, errors.New("the step list names no CI workflow ('ci')")
	}
	origin, _ := gitLine(repo, "remote", "get-url", "origin")
	m := githubSlug.FindStringSubmatch(origin)
	if m == nil {
		return nil, errors.New("the repository's origin is not on GitHub: " + origin)
	}
	slug := m[1]
	if private, err := ghRun("api", "repos/"+slug, "--jq", ".private"); err != nil || private != "false" {
		return nil, errors.New(either(err == nil, "a private repository is not built by CI: the other machine's work waits for that machine",
			"GitHub did not say whether "+slug+" is public: "+private))
	}
	if on, err := ghRun("api", "repos/"+slug+"/commits/"+sha, "--jq", ".sha"); err != nil || on != sha {
		return nil, errors.New("the commit is not on GitHub yet: push it (a push starts no CI), then ask again")
	}
	record := p("dispatched", digestOf([]string{slug, sha, cfg.CI.Workflow})+".json")
	if done := readJSON(record); done != nil {
		if str(done, "status") != "dispatched" {
			return done, errors.New("a dispatch of this commit was begun and its outcome is not known: see the workflow's runs on GitHub before anything is sent again (" + record + ")")
		}
		done["said"] = "already started for this commit at " + str(done, "at") + ": not sent again"
		return done, nil
	}
	sent := M{"repo": slug, "commit": sha, "workflow": cfg.CI.Workflow, "ref": cfg.CI.Ref, "status": "sending", "at": now()}
	if err := writeJSON(record, sent); err != nil {
		return nil, err
	}
	said, err := ghRun("workflow", "run", cfg.CI.Workflow, "--repo", slug, "--ref", cfg.CI.Ref, "-f", "commit="+sha)
	if err != nil {
		remove(record) // GitHub refused it: nothing was started
		return nil, errors.New("GitHub refused the dispatch: " + said)
	}
	sent["status"], sent["said"] = "dispatched", either(said != "", said, "started "+cfg.CI.Workflow+" for "+sha)
	return sent, writeJSON(record, sent)
}

// noteMiss records a rebuild nothing accounts for (D15) where the owner can
// see it, and never changes the job's result: a line in the gate's own
// logs/cache-misses.jsonl; under GitHub Actions, a line in the run's summary;
// elsewhere, a comment on the gate's own repository's issue "Gate: rebuilds
// nothing accounts for", opened the first time (the owner, 10 December 2026:
// "It should be logged against the gate so rustright").
const missRepo = "bogusyogi/rustright"

func noteMiss(repo string, miss M) {
	host, _ := os.Hostname()
	miss["at"], miss["system"] = now(), runtime.GOOS
	origin, _ := gitLine(repo, "remote", "get-url", "origin")
	name := filepath.Base(repo)
	if m := githubSlug.FindStringSubmatch(origin); m != nil {
		name = m[1]
	}
	miss["repository"] = name
	line := fmt.Sprintf("%s `%s` workspace `%s`, step `%s`, on %s, job `%s`: %s", name, str(miss, "commit"), str(miss, "workspace"),
		str(miss, "step"), runtime.GOOS, str(miss, "job"), strings.Join(strings.Fields(str(miss, "what")), " "))
	add := func(path, text string) {
		if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			_, _ = f.WriteString(text)
			_ = f.Close()
		}
	}
	local := copyMap(miss)
	local["host"] = host // the machine's name stays on the machine
	add(p("logs", "cache-misses.jsonl"), strings.Join(strings.Fields(string(encodeJSON(local))), " ")+"\n")
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		if summary := os.Getenv("GITHUB_STEP_SUMMARY"); summary != "" {
			add(summary, "- **Gate: a rebuild nothing accounts for.** "+line+"\n")
		}
		return
	}
	known := p("state", "miss-issue.json")
	if n := str(readJSON(known), "number"); n != "" {
		if _, err := ghRun("api", "repos/"+missRepo+"/issues/"+n+"/comments", "-f", "body="+line); err == nil {
			return
		}
	}
	n, err := ghRun("api", "repos/"+missRepo+"/issues", "-f", "title=Gate: rebuilds nothing accounts for", "-f",
		"body=The gate stops a build when Cargo starts to recompile a crate that nothing the gate changed accounts for (D15). "+
			"Each time it does, on any machine and for any repository, it is noted here.\n\n"+line, "--jq", ".number")
	if err == nil {
		_ = writeJSON(known, M{"number": n, "repo": missRepo})
	}
}
