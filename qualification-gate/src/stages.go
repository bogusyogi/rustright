// The 0.6.0 stages, run in this process with no service: Stage 1 `gate preflight`. Each stage leaves one atomic
// result file under <GATE_HOME>/results/<repo_key>/<commit>/, and the next stage reads the one before it.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// resultFile is where a stage leaves its answer for a commit.
func resultFile(rkey, sha, name string) string { return p("results", rkey, sha, name+".json") }

// resultDigest is the digest of a stage's result file, the next stage's proof of what it stands on ("" when there is none).
func resultDigest(rkey, sha, name string) string {
	raw, err := os.ReadFile(resultFile(rkey, sha, name))
	return either(err == nil, sha256Hex(raw), "")
}

// stageRun is what Stage 1 settles about a commit.
type stageRun struct {
	repo, sha, tree, rkey, source string
	cfg                           *Config
	classA                        M
	preflight                     M
}

// refusal is a request the stages cannot start: a usage or precondition fault, exit 2.
type refusal struct{ text string }

func (r refusal) Error() string { return r.text }

// openRun finds the repository, the commit and the step list in force.
func openRun(a *parsed) (*stageRun, error) {
	repo, err := repoFromArgs(a.pos)
	if err != nil {
		return nil, refusal{fmt.Sprintf("not a git repository: %v", err)}
	}
	sha, err := headOf(repo)
	if rev := a.one("commit", ""); err == nil && rev != "" {
		sha, err = resolveRev(repo, rev)
	}
	if err != nil {
		return nil, refusal{fmt.Sprintf("no such commit: %v", err)}
	}
	run := &stageRun{repo: repo, sha: sha}
	if run.tree, err = treeOf(repo, sha); err != nil {
		return nil, refusal{fmt.Sprintf("no such commit: %v", err)}
	}
	if run.rkey, err = repoKey(repo); err != nil {
		return nil, refusal{"could not name the repository: " + err.Error()}
	}
	if run.cfg, run.source, err = resolveConfig(repo, sha); err != nil {
		if bad, ok := err.(*ConfigError); ok {
			return nil, refusal{"the step list has problems:\n  " + strings.Join(bad.Problems, "\n  ")}
		}
		return nil, refusal{err.Error()}
	}
	return run, nil
}

// preflightPassed is a stored Stage 1 pass for this commit and tree that every check still stands on.
func (r *stageRun) preflightPassed() bool {
	doc := readJSON(resultFile(r.rkey, r.sha, "preflight"))
	return str(doc, "status") == "pass" && str(doc, "commit") == r.sha && str(doc, "tree") == r.tree && classAPassed(r.repo, r.sha, r.cfg)
}

// preflight is Stage 0 and 1: the snapshot, and every check of the commit under the rustc tripwire. A check that
// passed for the same inputs is not run again. It writes snapshot.json, preflight.json and today's verdict file.
func (r *stageRun) runPreflight() error {
	started := now()
	r.cfg.probeOnly, r.cfg.deadline = true, started+stepTimeoutS
	if err := r.cfg.checkContext(false, "check", nil); err != nil {
		return refusal{"could not fingerprint the machine: " + err.Error()}
	}
	logDir := p("logs", "checks", r.rkey, r.sha[:12])
	classA, err := classARun(r.repo, r.sha, r.cfg, r.rkey, logDir, started+stepTimeoutS)
	if err != nil {
		return refusal{"could not move the check copy to the commit: " + err.Error()}
	}
	if _, err := writeVerdict(r.rkey, r.sha, r.tree, r.cfg.digest(), classA); err != nil {
		return refusal{"could not persist the verdict: " + err.Error()}
	}
	checks, pass := []M{}, 0
	for _, row := range objs(classA["checks"]) {
		status := either(row["status"] == "pass" || row["status"] == "cached", "pass", "fail")
		pass += either(status == "pass", 1, 0)
		log := str(row, "log")
		if log == "" && status == "pass" && isFile(filepath.Join(logDir, str(row, "id")+".log")) {
			log = filepath.Join(logDir, str(row, "id")+".log")
		}
		seconds, _ := num(row, "seconds")
		checks = append(checks, M{"id": row["id"], "status": status, "seconds": seconds, "log": log, "cached": row["status"] == "cached"})
	}
	r.classA = classA
	r.preflight = M{"schema": "rustright.preflight/1", "commit": r.sha, "tree": r.tree, "status": either(pass == len(checks), "pass", "fail"),
		"checks": checks, "counts": M{"pass": pass, "fail": len(checks) - pass, "total": len(checks)}}
	if err := writeJSON(resultFile(r.rkey, r.sha, "snapshot"), M{"schema": "rustright.snapshot/1", "repo": r.repo, "repo_key": r.rkey,
		"commit": r.sha, "tree": r.tree, "steps_from": either(r.source == "commit: native-manifests", "native", strings.TrimPrefix(r.source, "commit: ")), "recorded_at": time.Now().UTC().Format(time.RFC3339)}); err != nil {
		return refusal{"could not write snapshot.json: " + err.Error()}
	}
	if err := writeJSON(resultFile(r.rkey, r.sha, "preflight"), r.preflight); err != nil {
		return refusal{"could not write preflight.json: " + err.Error()}
	}
	return nil
}

// refused prints why a stage did not start, and is exit 2.
func refused(a *parsed, err error) int {
	if a.flag["json"] {
		printJSON(M{"status": "refused", "error": err.Error()})
	} else {
		eprint("refused: " + err.Error())
	}
	return exitUsage
}

// cmdPreflight is `gate preflight [repo] [--commit SHA] [--dry-run] [--json]`: Stage 0 and 1, here, never through
// a service. --dry-run prints the step list the commit resolves to and touches no home.
func cmdPreflight(args []string) int {
	a, err := parseArgs(args, []string{"commit"}, []string{"dry-run", "json"})
	if err != nil || len(a.pos) > 1 {
		eprint("usage: gate preflight [repo] [--commit SHA] [--dry-run] [--json]")
		return exitUsage
	}
	if a.flag["dry-run"] {
		return inspectSteps(a)
	}
	ensureHome()
	run, err := openRun(a)
	if err != nil {
		return refused(a, err)
	}
	if err := run.runPreflight(); err != nil {
		return refused(a, err)
	}
	return run.reportPreflight(a)
}

func (r *stageRun) reportPreflight(a *parsed) int {
	if a.flag["json"] {
		printJSON(r.preflight)
	} else {
		printRun(M{"commit": r.sha, "repo": r.repo, "steps_from": r.source, "class_a": r.classA, "status": either(r.preflight["status"] == "pass", "", "fail")})
	}
	return either(r.preflight["status"] == "pass", exitOK, exitFailed)
}
