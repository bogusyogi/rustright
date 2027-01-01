package main

import (
	"debug/buildinfo"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

const testArtifactSchema = "rustright.test-artifact/1"

var artifactWorkspace = regexp.MustCompile(`^cross-(darwin|windows|linux)-(amd64|arm64)$`)
var artifactName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*(?:\.exe)?$`)
var artifactRevision = regexp.MustCompile(`^[a-f0-9]{40}(?:[a-f0-9]{24})?$`)
var artifactToolchain = regexp.MustCompile(`^go[0-9]+\.[0-9]+\.[0-9]+$`)
var artifactReason = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 .,/_:-]{0,159}$`)

func artifactPlan(ws *Workspace) (string, string, []string, bool) {
	if ws == nil || ws.Kind != "go" || !artifactToolchain.MatchString(ws.Toolchain) || ws.OnePass || len(ws.Setup)+len(ws.B)+len(ws.Package)+len(ws.Inputs) != 0 || len(ws.Build) != 1 {
		return "", "", nil, false
	}
	match := artifactWorkspace.FindStringSubmatch(ws.ID)
	if len(match) != 3 || match[1] == runtime.GOOS && match[2] == runtime.GOARCH {
		return "", "", nil, false
	}
	folder := "bin/" + match[1] + "-" + match[2] + "/"
	step := ws.Build[0]
	want := "GOOS=" + match[1] + " GOARCH=" + match[2] + ` CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags="-s -w" -o "$GATE_TARGET_DIR/` + folder + `" ./cmd/...`
	if strings.TrimSpace(step.Cmd) != want || step.Signs != nil || len(step.Outputs) == 0 {
		return "", "", nil, false
	}
	seen := map[string]bool{}
	for _, file := range step.Outputs {
		name := strings.TrimPrefix(file, folder)
		if !strings.HasPrefix(file, folder) || !artifactName.MatchString(name) || strings.HasSuffix(name, ".exe") != (match[1] == "windows") || seen[strings.ToLower(name)] {
			return "", "", nil, false
		}
		seen[strings.ToLower(name)] = true
	}
	return match[1], match[2], step.Outputs, true
}
func artifactClean(r *stageRun) bool {
	head, err := headOf(r.repo, 0)
	dirt, statusErr := gitLine(r.repo, "status", "--porcelain=v1", "--ignored=matching", "--untracked-files=all")
	if err != nil || statusErr != nil || dirt != "" || head != r.sha || !commitExists(r.repo, r.sha) || folderProblem(r.repo, r.sha) != "" {
		return false
	}
	entries, err := commitEntries(r.repo, r.sha)
	for name, entry := range entries {
		info, readErr := os.Lstat(filepath.Join(r.repo, filepath.FromSlash(name)))
		if readErr != nil || (entry[0] == "tree" && !info.IsDir()) || (entry[0] != "tree" && (entry[0] != "blob" || entry[2] == "120000" || !info.Mode().IsRegular())) {
			return false
		}
	}
	return err == nil
}
func artifactPrior(r *stageRun, proof, target *Workspace) (M, error) {
	if proof == nil || proof.Kind != "go" || artifactWorkspace.MatchString(proof.ID) || len(proof.Tests) == 0 || proof.Dir != target.Dir || proof.Toolchain != target.Toolchain {
		return nil, refusal{"name a previously qualified, tested Go workspace of the same module and toolchain"}
	}
	var build, tests M
	buildRaw := readJSONInto(resultFile(r.rkey, r.tree, "build"), &build)
	testRaw := readJSONInto(resultFile(r.rkey, r.tree, "test"), &tests)
	bd, td := sha256Hex(buildRaw), sha256Hex(testRaw)
	pd, pre, valid := verifiedPreflight(build, proof.ID, r.tree)
	space := resultWorkspace(build, proof.ID)
	if buildRaw == nil || testRaw == nil || !valid || str(pre, "commit") != r.sha ||
		str(build, "commit") != r.sha || str(tests, "commit") != r.sha || str(build, "status") != "pass" || str(tests, "status") != "pass" ||
		str(tests, "build_digest") != bd || str(space, "kind") != "go" || str(space, "status") != "pass" || str(space, "context_digest") == "" || str(space, "context_digest") != r.receiptContext(proof) {
		return nil, refusal{"the exact frozen commit has no complete linked prior qualification"}
	}
	var stored M
	code := storedReply([]string{r.repo, "--commit", r.sha, "--to", "build", "--workspace", proof.ID}, func(m M) { stored = m })
	if code != exitOK || str(stored, "status") != "pass" || str(stored, "class_a") != "pass" || str(stored, "tests_status") != "pass" || str(stored, "build_status") != "pass" ||
		str(stored, "commit") != r.sha || str(stored, "tree") != r.tree || str(stored, "preflight_digest") != pd || str(stored, "build_digest") != bd || str(stored, "test_digest") != td {
		return nil, refusal{"prior qualification readback refused or changed"}
	}
	return M{"workspace": proof.ID, "preflight_digest": pd, "build_digest": bd, "test_digest": td, "context_digest": str(space, "context_digest")}, nil
}
func artifactBinary(file, toolchain, goos, goarch string) (M, error) {
	info, err := os.Lstat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return nil, fmt.Errorf("missing or non-regular declared executable %s", filepath.Base(file))
	}
	bi, err := buildinfo.ReadFile(file)
	if err != nil || bi.GoVersion != toolchain {
		return nil, fmt.Errorf("unexpected Go build identity for %s", filepath.Base(file))
	}
	settings := map[string]string{}
	for _, entry := range bi.Settings {
		settings[entry.Key] = entry.Value
	}
	digest := fileDigest(file)
	if settings["GOOS"] != goos || settings["GOARCH"] != goarch || settings["CGO_ENABLED"] != "0" || (settings["-buildmode"] != "exe" && settings["-buildmode"] != "pie") || digest == "" {
		return nil, fmt.Errorf("wrong target, mode or unreadable executable %s", filepath.Base(file))
	}
	return M{"sha256": digest, "bytes": info.Size(), "go_version": bi.GoVersion, "goos": goos, "goarch": goarch, "cgo_enabled": false, "program": bi.Path}, nil
}
func cmdTestArtifact(args []string) int {
	a, err := parseArgs(args, []string{"commit", "qualified-workspace", "workspace", "reason"}, []string{"json"})
	if err != nil || len(a.pos) > 1 || len(a.val["workspace"]) != 1 || !artifactRevision.MatchString(a.one("commit", "")) || !artifactReason.MatchString(a.one("reason", "")) {
		eprint("usage: gate test-artifact [repo] --commit FULL_SHA --qualified-workspace ID --workspace cross-OS-ARCH --reason TEXT [--json]")
		return exitUsage
	}
	r, err := beginRun(a)
	if err != nil {
		return refused(a, err)
	}
	if err := notBuiltHere(r.repo, r.cfg.Workspaces...); err != nil {
		return refused(a, err)
	}
	target, proof := r.cfg.workspace(a.one("workspace", "")), r.cfg.workspace(a.one("qualified-workspace", ""))
	goos, goarch, outputs, ok := artifactPlan(target)
	if !ok || len(r.cfg.Fingerprints) != 0 || !artifactClean(r) || r.sha != a.one("commit", "") || !ownsTrees() {
		return refused(a, refusal{"test-artifact requires exact clean committed source with no custom fingerprints and one declared unsigned Go cross workspace"})
	}
	defer holdFolder("test-artifact", r.repo, r.sha).leave()
	unclaim, err := held.claimBuild(r.rkey, []*Workspace{target})
	if err != nil {
		return refused(a, err)
	}
	defer unclaim()
	if why := held.enter(); why != "" {
		return refused(a, refusal{why})
	}
	prior, err := artifactPrior(r, proof, target)
	if err != nil {
		return refused(a, err)
	}
	if why := diskShort(); why != "" {
		return refused(a, refusal{why})
	}
	free, err := r.lockBuilds([]*Workspace{target}) // Go workspace lock, not the Rust stage or compile lane.
	if err != nil {
		return refused(a, err)
	}
	defer free()
	if !artifactClean(r) {
		return refused(a, refusal{"source changed before compile admission"})
	}
	held.compiled = true
	id := str(held.rec, "run_id")
	dest := p("test-artifacts", id)
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return refused(a, err)
	}
	if err := os.Mkdir(dest, 0o700); err != nil {
		return refused(a, err)
	}
	outdir := filepath.Join(dest, "bin", goos+"-"+goarch)
	if err := os.MkdirAll(outdir, 0o700); err != nil {
		return refused(a, err)
	}
	cwd := filepath.Join(r.repo, filepath.FromSlash(target.Dir))
	if realPath(cwd) != filepath.Join(realPath(r.repo), filepath.FromSlash(target.Dir)) {
		return refused(a, refusal{"workspace path traverses a link"})
	}
	locks := M{}
	for _, name := range []string{"go.mod", "go.sum"} {
		if r.cfg.committed[path.Join(target.Dir, name)] {
			f := filepath.Join(cwd, name)
			if info, err := os.Lstat(f); err != nil || !info.Mode().IsRegular() || fileDigest(f) == "" {
				return refused(a, refusal{"frozen module lock is not a regular file"})
			}
			locks[name] = fileDigest(f)
		}
	}
	if str(locks, "go.mod") == "" {
		return refused(a, refusal{"missing frozen Go module"})
	}
	for _, line := range splitLines(readText(filepath.Join(cwd, "go.mod"))) {
		tokens, _, err := goModLine(line)
		if err != nil || len(tokens) > 0 && tokens[0].value == "replace" {
			return refused(a, refusal{"frozen cross artifacts cannot consume replaced Go modules"})
		}
	}
	jobs := strconv.Itoa(budgetNow())
	env := stepEnv(nil).with(goEnv(jobs)...).with("GOOS", goos, "GOARCH", goarch, "CGO_ENABLED", "0", "GOENV", "off", "GOWORK", "off", "GOPROXY", "off", "GOVCS", "*:off", "GOTOOLCHAIN", "local", "GOFLAGS", "-p="+jobs+" -mod=readonly -trimpath")
	deadline := now() + buildCapS
	if why := goReady(target, cwd, env, deadline-now()); why != "" {
		return refused(a, refusal{why})
	}
	goBin := filepath.Join(filepath.SplitList(env["PATH"])[0], "go"+exeSuffix)
	log := filepath.Join(dest, "compile.log")
	code, seconds, timed := runLogged("go mod verify (frozen module cache)", true, cwd, env, log, deadline-now(), goBin, "mod", "verify")
	if code == 0 && !timed && !stopping.Load() && artifactClean(r) {
		var took float64
		code, took, timed = runLogged("go build (frozen unsigned test artifact)", true, cwd, env, log, deadline-now(),
			goBin, "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w", "-o", outdir+string(os.PathSeparator), "./cmd/...")
		seconds += took
	}
	artifacts, status, why := M{}, "created", ""
	if code != 0 || timed || stopping.Load() {
		status, why = "failed", "module verification or compile failed, timed out or stopped"
	} else if !artifactClean(r) {
		status, why = "failed", "source changed while compiling"
	} else if again, err := artifactPrior(r, proof, target); err != nil || digestOf(again) != digestOf(prior) {
		status, why = "failed", "prior qualification changed while compiling"
	} else {
		entries, err := os.ReadDir(outdir)
		if err != nil || len(entries) != len(outputs) {
			status, why = "failed", "declared output set does not match produced files"
		}
		for _, rel := range outputs {
			item, err := artifactBinary(filepath.Join(dest, filepath.FromSlash(rel)), target.Toolchain, goos, goarch)
			if err != nil {
				status, why = "failed", err.Error()
				break
			}
			artifacts[rel] = item
		}
	}
	if status != "created" {
		artifacts = M{} // never advertise an output set from a failed attempt
		_ = os.RemoveAll(outdir)
	}
	receipt := M{"schema": testArtifactSchema, "status": status, "qualification": "prior-only", "release_eligible": false,
		"run_id": id, "repo_key": r.rkey, "commit": r.sha, "tree": r.tree, "workspace": target.ID, "reason": a.one("reason", ""),
		"failure": why, "prior": prior, "locks": locks, "toolchain": target.Toolchain, "target": goos + "-" + goarch, "outputs": artifacts,
		"seconds": round3(seconds), "folder": dest, "compile_log": log}
	receiptPath := filepath.Join(dest, "receipt.json")
	if err := writeJSON(receiptPath, receipt); err != nil {
		_ = os.RemoveAll(outdir)
		return refused(a, err)
	}
	if raw := readJSON(receiptPath); raw == nil || digestOf(raw) != digestOf(receipt) {
		_ = os.RemoveAll(outdir)
		return refused(a, refusal{"test-artifact receipt failed durable readback"})
	}
	receipt["receipt_sha256"] = fileDigest(receiptPath)
	a.show(receipt, func(M) {
		fmt.Printf("test-artifact %s: %s (prior qualification only; never release proof)\n", status, dest)
	})
	return either(status == "created", exitOK, exitFailed)
}
