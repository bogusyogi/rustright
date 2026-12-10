package main

// The Blueprint row of Class A. Ported from GPT's RustRight 0.8.0
// (src/blueprint.go), which consumes the existing Pulse/Membrane CLI.
//
// Blueprint owns the code graph and its structural findings, such as a
// reference nothing resolves. This asks it two questions about the exact
// commit and passes only when the graph is fresh, bound to that commit,
// covers every file it must, and has no findings. It builds no graph and
// starts no resident. It is not a type check: a pass here says nothing
// about what only the compiler can find.
//
// NOT YET RUN against a real Pulse or Membrane. The tests use recorded
// answers in the shape GPT's review recorded.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type Blueprint struct {
	Argv       []string `json:"argv"`       // absolute membrane or pulse program, then "blueprint"
	ToolFiles  []string `json:"tool_files"` // the program and whatever else decides its answer
	Extensions []string `json:"extensions"` // files it must cover, such as ".ts"
	TimeoutS   int      `json:"timeout_s"`
}

const blueprintRow = "blueprint:structural"

func parseBlueprint(raw any, problems *[]string) *Blueprint {
	if raw == nil {
		return nil
	}
	text, _ := json.Marshal(raw)
	var b Blueprint
	d := json.NewDecoder(bytes.NewReader(text))
	d.DisallowUnknownFields()
	if err := d.Decode(&b); err != nil {
		*problems = append(*problems, "blueprint: "+err.Error())
		return nil
	}
	if len(b.Argv) != 2 || !filepath.IsAbs(b.Argv[0]) || b.Argv[1] != "blueprint" {
		*problems = append(*problems, "blueprint: 'argv' must be the full path of the membrane or pulse program, then \"blueprint\"")
	}
	if len(b.ToolFiles) == 0 {
		*problems = append(*problems, "blueprint: 'tool_files' must list the program, by full path")
	}
	for _, f := range b.ToolFiles {
		if !filepath.IsAbs(f) {
			*problems = append(*problems, "blueprint: 'tool_files' must be full paths")
			break
		}
	}
	seen := map[string]bool{}
	for _, x := range b.Extensions {
		if len(x) < 2 || x[0] != '.' || strings.ContainsAny(x, "/\\*?[]") || seen[x] {
			*problems = append(*problems, fmt.Sprintf("blueprint: %q is not a file extension such as \".ts\"", x))
		}
		seen[x] = true
	}
	if len(b.Extensions) == 0 {
		*problems = append(*problems, "blueprint: 'extensions' must name the files it has to cover")
	}
	if b.TimeoutS <= 0 {
		b.TimeoutS = 30
	}
	return &b
}

// toolIdentity is the content of every tool file. "" when one cannot be read.
func toolIdentity(files []string) string {
	h := sha256.New()
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return ""
		}
		sum := sha256.Sum256(b)
		fmt.Fprintf(h, "%s:%x\n", f, sum)
	}
	return hex.EncodeToString(h.Sum(nil))
}

type blueprintStatus struct {
	Schema, Operation, State, RepoRoot, GenerationID, SourceHash string
	Fresh, Complete                                              *bool
	TruncationReasonCount, TruncationReasonsOmitted              *int
	SourceObservation                                            struct {
		Head  string
		Dirty *bool
	}
	FreshnessReceipt struct {
		Schema, Freshness, GenerationID, ObservationMode string
		LiveSourceObserved                               *bool
		Current                                          struct {
			Available, Dirty *bool
			Revision         string `json:"vcs_revision"`
		}
		Generation struct {
			Revision string `json:"indexed_revision"`
		}
	}
}

func yes(v *bool) bool { return v != nil && *v }
func no(v *bool) bool  { return v != nil && !*v }
func zero(v *int) bool { return v != nil && *v == 0 }

func sameFolder(a, b string) bool {
	return realPath(strings.TrimPrefix(a, `\\?\`)) == realPath(b)
}

func (s blueprintStatus) problem(root, commit string) string {
	f := s.FreshnessReceipt
	switch {
	case s.Schema != "membrane.blueprint.v1" || s.Operation != "status":
		return "its status answer is not in the form this gate knows"
	case s.State != "fresh" || !yes(s.Fresh) || f.Freshness != "fresh" || f.Schema != "BlueprintFreshnessReceiptV1":
		return "its graph is stale"
	case !yes(s.Complete) || !zero(s.TruncationReasonCount) || !zero(s.TruncationReasonsOmitted):
		return "its graph is incomplete"
	case s.GenerationID == "" || s.SourceHash == "" || f.GenerationID != s.GenerationID:
		return "its answer names no graph generation"
	case s.RepoRoot == "" || !sameFolder(s.RepoRoot, root):
		return "its graph is of another folder"
	case s.SourceObservation.Head != commit || f.Current.Revision != commit || f.Generation.Revision != commit:
		return "its graph is of another commit"
	case !no(s.SourceObservation.Dirty) || !no(f.Current.Dirty) || !yes(f.Current.Available):
		return "it saw files that differ from the commit"
	case f.ObservationMode != "live_observation" || !yes(f.LiveSourceObserved):
		return "it did not look at the files themselves"
	}
	return ""
}

type blueprintFindings struct {
	Schema, Kind, Freshness, GenerationID, Root string
	Coverage                                    struct{ FilesParsed, FilesScanned, OmissionCount *int }
	Findings                                    *[]json.RawMessage
	Omissions                                   *[]struct{ Path, Reason string }
	PerFileContentHashes                        map[string]string
}

// problem says what is wrong with a findings answer, and names the covered
// files the findings did not analyse: they pass on the graph's own hash.
func (f blueprintFindings) problem(root, generation string, paths []string) (string, []string) {
	switch {
	case f.Schema != "membrane.blueprint.v1" || f.Kind != "findings.get" || f.Findings == nil || f.Omissions == nil ||
		f.Coverage.FilesParsed == nil || f.Coverage.FilesScanned == nil || f.Coverage.OmissionCount == nil:
		return "its findings answer is not in the form this gate knows, or leaves a part out", nil
	case f.Freshness != "current" || f.GenerationID != generation:
		return "its findings are not of the graph it reported", nil
	case f.Root == "" || !sameFolder(f.Root, root):
		return "its findings are of another folder", nil
	case *f.Coverage.OmissionCount != len(*f.Omissions) || *f.Coverage.FilesScanned != len(f.PerFileContentHashes):
		return "its coverage numbers do not add up", nil
	}
	needed := map[string]bool{}
	for _, path := range paths {
		needed[path] = true
		if f.PerFileContentHashes[path] == "" {
			return "it did not cover " + path, nil
		}
	}
	var unanalysed []string
	for _, o := range *f.Omissions {
		switch {
		case o.Reason == "package_specifier": // an import resolved outside the repository: the file itself was read
		case o.Path != "" && !needed[filepath.ToSlash(o.Path)]:
		case o.Path != "" && o.Reason == "unsupported_language": // findings read TypeScript and JavaScript only
			unanalysed = append(unanalysed, o.Path+" ("+o.Reason+")")
		default:
			return fmt.Sprintf("it left out %s (%s)", o.Path, o.Reason), nil
		}
	}
	if *f.Coverage.FilesParsed < len(paths)-len(unanalysed) { // a file it could not read is not counted as parsed
		return "its coverage numbers do not add up", nil
	}
	return "", unanalysed
}

// cleanAt is true when a folder is a git checkout of exactly that commit
// with nothing changed in it.
func cleanAt(dir, sha string) bool {
	if head, err := headOf(dir); err != nil || head != sha {
		return false
	}
	status, err := gitRun(dir, nil, "", "status", "--porcelain", "--untracked-files=normal")
	return err == nil && strings.TrimSpace(status) == ""
}

// blueprintRun asks Blueprint about the commit. It returns "" for a pass,
// or what was wrong. Anything it cannot verify is a failure, never a pass.
func blueprintRun(b *Blueprint, repo, sha, copyDir string, paths []string, env Env, logPath string) string {
	identity := toolIdentity(b.ToolFiles)
	if identity == "" {
		return "a file listed in 'tool_files' cannot be read"
	}
	if len(paths) == 0 {
		return "the commit has no file with the extensions Blueprint must cover"
	}
	// The developer's folder only when it is exactly the commit; otherwise
	// the gate's own copy of it. Never a graph of somebody's unsaved edits.
	root := repo
	if !cleanAt(root, sha) {
		root = copyDir
		if !cleanAt(root, sha) {
			return "neither the repository folder nor the gate's copy is a clean checkout of the commit"
		}
	}
	guarded, witness, err := refusalWitness(env)
	if err != nil {
		return err.Error()
	}
	defer remove(witness)
	log, err := os.Create(logPath)
	if err != nil { // a pass must name the files it did not analyse, so it has to be written down
		return "its log cannot be written: " + err.Error()
	}
	defer log.Close()
	ask := func(into any, args ...string) string {
		argv := append(append(append([]string{}, b.Argv[1:]...), args...), "--repo-root", root, "--json", "--deadline-ms", "30000")
		c := exec.Command(b.Argv[0], argv...)
		c.Dir, c.Env = root, guarded.list()
		fmt.Fprintf(log, "$ %s %s\n", b.Argv[0], strings.Join(argv, " "))
		c.Stderr = log
		quiet(c)
		code, text, ok := capture(c, time.Duration(b.TimeoutS)*time.Second)
		_, _ = log.WriteString(text)
		switch {
		case refusalProblem(witness) != "":
			return refusalProblem(witness)
		case !ok:
			return fmt.Sprintf("'%s' could not be started, or gave no answer in %d s", args[0], b.TimeoutS)
		case code != 0:
			return fmt.Sprintf("'%s' failed with exit code %d", args[0], code)
		case len(text) > 16<<20:
			return "its answer is over 16 MB"
		}
		d := json.NewDecoder(strings.NewReader(text))
		if err := d.Decode(into); err != nil {
			return fmt.Sprintf("'%s' did not answer in JSON: %v", args[0], err)
		}
		var extra any
		if d.Decode(&extra) != io.EOF {
			return fmt.Sprintf("'%s' answered with more than one document", args[0])
		}
		return ""
	}
	var status blueprintStatus
	if why := ask(&status, "status"); why != "" {
		return why
	}
	if why := status.problem(root, sha); why != "" {
		return why
	}
	var found blueprintFindings
	if why := ask(&found, "findings", "get", "--max-bytes", "1048576"); why != "" { // the whole answer, or a refusal
		return why
	}
	why, unanalysed := found.problem(root, status.GenerationID, paths)
	if why != "" {
		return why
	}
	if !cleanAt(root, sha) || identity != toolIdentity(b.ToolFiles) {
		return "the files or the tool changed while it was answering"
	}
	if n := len(*found.Findings); n > 0 {
		return fmt.Sprintf("%d finding(s); see the log", n)
	}
	if len(unanalysed) > 0 { // so nobody reads this pass as covering them
		fmt.Fprintf(log, "\nFindings cover TypeScript and JavaScript only; %d covered file(s) were not analysed:\n%s\n", len(unanalysed), strings.Join(unanalysed, "\n"))
	}
	return ""
}
