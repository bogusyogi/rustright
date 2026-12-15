// Command qualify runs the fresh RustRight journeys against one candidate.
// It never dispatches CI, runs benchmarks, or changes a production installation.
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

type options struct {
	repo, lanes, out, cache, gate, goBin string
	rightkitEntry, rightkitArchive, node string
	parallel                             int
	timeout                              time.Duration
}

type journey struct {
	Phases   []string `json:"phases"`
	Name     string   `json:"name"`
	Lane     string   `json:"lane"`
	Contract string   `json:"contract"`
}

type manifest struct {
	Schema   string    `json:"schema"`
	Journeys []journey `json:"journeys"`
}

type fileDigest struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type artifact struct {
	Name       string   `json:"name"`
	Path       string   `json:"path"`
	SHA256     string   `json:"sha256"`
	Key        string   `json:"key,omitempty"`
	SourceHash string   `json:"source_hash,omitempty"`
	Flags      []string `json:"flags,omitempty"`
	CacheHit   bool     `json:"cache_hit"`
	Prebuilt   bool     `json:"prebuilt"`
}

type commandRecord struct {
	Name       string   `json:"name"`
	Command    []string `json:"command"`
	Directory  string   `json:"directory"`
	Log        string   `json:"log"`
	WallSecond float64  `json:"wall_seconds"`
	ExitCode   int      `json:"exit_code"`
	ProcessID  int      `json:"process_id,omitempty"`
}

type caseResult struct {
	Name     string  `json:"name"`
	Lane     string  `json:"lane"`
	Outcome  string  `json:"outcome"`
	Seconds  float64 `json:"seconds"`
	Excluded bool    `json:"excluded"`
}

type counts struct {
	Passed   int `json:"passed"`
	Failed   int `json:"failed"`
	Skipped  int `json:"skipped"`
	Excluded int `json:"excluded"`
}

type processEvidence struct {
	Source string `json:"source"`
	Field  string `json:"field"`
	PID    int    `json:"recorded_pid"`
}

type summary struct {
	Schema           string            `json:"schema"`
	Status           string            `json:"status"`
	Scope            string            `json:"scope"`
	Full             bool              `json:"full_qualification"`
	Started          string            `json:"started_at"`
	Finished         string            `json:"finished_at"`
	WallSeconds      float64           `json:"wall_seconds"`
	ExitCode         int               `json:"exit_code"`
	Repo             string            `json:"repository"`
	CandidateSHA     string            `json:"candidate_sha"`
	Dirty            bool              `json:"candidate_dirty"`
	DirtyStatus      string            `json:"candidate_status"`
	DiffPath         string            `json:"candidate_diff_path"`
	DiffSHA256       string            `json:"candidate_diff_sha256"`
	SourceHash       string            `json:"candidate_source_hash"`
	SourceFiles      []fileDigest      `json:"candidate_source_files"`
	KitSourceHash    string            `json:"testkit_source_hash"`
	KitSourceFiles   []fileDigest      `json:"testkit_source_files"`
	ManifestSHA256   string            `json:"manifest_sha256"`
	AcceptanceMapSHA string            `json:"acceptance_map_sha256"`
	GoBinary         string            `json:"go_binary"`
	GoBinarySHA256   string            `json:"go_binary_sha256"`
	GoVersion        string            `json:"go_version"`
	GoEnvironment    map[string]string `json:"go_environment"`
	OS               string            `json:"os"`
	Architecture     string            `json:"architecture"`
	SelectedLanes    []string          `json:"selected_lanes"`
	ExcludedLanes    []string          `json:"excluded_lanes"`
	Parallel         int               `json:"parallel"`
	RunDirectory     string            `json:"run_directory"`
	CacheDirectory   string            `json:"binary_cache_directory"`
	Artifacts        []artifact        `json:"artifacts"`
	Commands         []commandRecord   `json:"commands"`
	Journeys         counts            `json:"journey_counts"`
	Subcases         counts            `json:"subcase_counts"`
	Cases            []caseResult      `json:"cases"`
	RetainedFixtures []string          `json:"retained_fixtures,omitempty"`
	ProcessEvidence  []processEvidence `json:"recorded_process_evidence,omitempty"`
	Problems         []string          `json:"problems"`
	Notes            []string          `json:"notes"`
}

type runner struct {
	o   options
	s   *summary
	env []string
	kit string
	src string
}

func main() { os.Exit(execute(os.Args[1:])) }

func execute(args []string) (exit int) {
	var o options
	fs := flag.NewFlagSet("qualify", flag.ContinueOnError)
	fs.StringVar(&o.repo, "repo", ".", "RustRight checkout containing qualification-gate/src and testkit")
	fs.StringVar(&o.lanes, "lanes", "process", "process, native, or all; process is explicitly partial qualification")
	fs.StringVar(&o.out, "out", "", "parent directory for a new, unique result directory")
	fs.StringVar(&o.cache, "cache", "", "persistent binary cache (Go's own caches are preserved separately)")
	fs.StringVar(&o.gate, "gate", "", "optional prebuilt gate; source binding is reported as unverified")
	fs.StringVar(&o.goBin, "go", "", "Go executable; defaults to this runner's GOROOT/bin/go")
	fs.StringVar(&o.rightkitEntry, "rightkit-entry", os.Getenv("RR_RIGHTKIT_ENTRY"), "actual unpacked RightKit bin/rightkit-gate.mjs for the existing native journeys")
	fs.StringVar(&o.rightkitArchive, "rightkit-archive", os.Getenv("RR_RIGHTKIT_ARCHIVE"), "exact launcher archive whose unpacked file tree is verified before and after native journeys")
	fs.StringVar(&o.node, "node", os.Getenv("RR_NODE_BIN"), "Node executable for the real packaged launcher; defaults to PATH node")
	fs.IntVar(&o.parallel, "parallel", 4, "maximum concurrent journeys and harness Go compiler packages (1 through 64)")
	fs.DurationVar(&o.timeout, "timeout", 15*time.Minute, "go test timeout and bounded wait for each preparation command")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(fs.Args()) != 0 || o.parallel < 1 || o.parallel > 64 || o.timeout <= 0 {
		fmt.Fprintln(os.Stderr, "qualify: no positional arguments; parallel must be 1..64 and timeout positive")
		return 2
	}
	selected, err := laneSelection(o.lanes)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	o.repo, err = filepath.Abs(o.repo)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if o.out == "" {
		o.out = filepath.Join(os.TempDir(), "rustright-testkit-results")
	}
	o.out, err = filepath.Abs(o.out)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if err = os.MkdirAll(o.out, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	runDir, err := os.MkdirTemp(o.out, "run-"+time.Now().UTC().Format("20060102T150405Z")+"-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	started := time.Now()
	s := &summary{Schema: "rustright.testkit.result/1", Status: "failed", Scope: "partial", Started: started.UTC().Format(time.RFC3339Nano),
		Repo: o.repo, OS: runtime.GOOS, Architecture: runtime.GOARCH, Parallel: o.parallel, RunDirectory: runDir,
		GoEnvironment: map[string]string{}, Problems: []string{}, Notes: []string{}, Cases: []caseResult{}}
	for _, lane := range []string{"process", "native"} {
		if selected[lane] {
			s.SelectedLanes = append(s.SelectedLanes, lane)
		} else {
			s.ExcludedLanes = append(s.ExcludedLanes, lane)
		}
	}
	if len(s.ExcludedLanes) == 0 {
		s.Scope = "all declared journeys"
	} else {
		s.Notes = append(s.Notes, "Partial qualification: excluded lanes were not validated; process probes do not prove Cargo behavior.")
	}
	r := &runner{o: o, s: s, kit: filepath.Join(o.repo, "testkit"), src: filepath.Join(o.repo, "qualification-gate", "src")}
	defer func() {
		if exit != 0 {
			collectRunEvidence(s)
		}
		s.Finished, s.WallSeconds, s.ExitCode = time.Now().UTC().Format(time.RFC3339Nano), time.Since(started).Seconds(), exit
		if err := writeJSON(filepath.Join(runDir, "summary.json"), s); err != nil {
			fmt.Fprintln(os.Stderr, "write summary:", err)
			exit = 1
		}
		if err := os.WriteFile(filepath.Join(runDir, "summary.txt"), []byte(humanSummary(s)), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "write text summary:", err)
			exit = 1
		}
		fmt.Print(humanSummary(s))
	}()
	if err = r.prepare(selected); err != nil {
		s.Problems = append(s.Problems, err.Error())
		return 1
	}
	m, raw, err := readManifest(r.kit)
	if err != nil {
		s.Problems = append(s.Problems, err.Error())
		return 1
	}
	s.ManifestSHA256 = digest(raw)
	if err = checkManifest(r.kit, m); err != nil {
		s.Problems = append(s.Problems, err.Error())
		return 1
	}
	s.AcceptanceMapSHA, err = checkAcceptanceMap(o.repo, r.kit, m)
	if err != nil {
		s.Problems = append(s.Problems, err.Error())
		return 1
	}
	s.Notes = append(s.Notes, "Acceptance-map validation checks source traceability for 53 design groups and 215 historical IDs; it is not execution evidence or a claim of complete historical equivalence. Retained component, native, packaged-consumer and publication proofs remain required for their scopes.")
	s.KitSourceHash, s.KitSourceFiles, err = hashKit(r.kit)
	if err != nil {
		s.Problems = append(s.Problems, err.Error())
		return 1
	}
	if err = r.classA(); err != nil {
		s.Problems = append(s.Problems, err.Error())
		return 1
	}
	gate, err := r.gateArtifact()
	if err != nil {
		s.Problems = append(s.Problems, err.Error())
		return 1
	}
	s.Artifacts = append(s.Artifacts, gate)
	alt, err := r.build("gate-alt", r.src, s.SourceHash, "-ldflags", "-X main.commit="+s.CandidateSHA+" -X main.version=9.9.9")
	if err != nil {
		s.Problems = append(s.Problems, err.Error())
		return 1
	}
	s.Artifacts = append(s.Artifacts, alt)
	probeHash, err := hashProbe(r.kit)
	if err != nil {
		s.Problems = append(s.Problems, err.Error())
		return 1
	}
	probe, err := r.build("probe", filepath.Join(r.kit, "cmd", "probe"), probeHash)
	if err != nil {
		s.Problems = append(s.Problems, err.Error())
		return 1
	}
	s.Artifacts = append(s.Artifacts, probe)
	r.env = withEnv(r.env, map[string]string{
		"RR_GATE_BIN": gate.Path, "RR_GATE_ALT_BIN": alt.Path, "RR_PROBE_BIN": probe.Path,
		"RR_GATE_SHA256": gate.SHA256, "RR_GATE_ALT_SHA256": alt.SHA256, "RR_PROBE_SHA256": probe.SHA256,
		"RR_SOURCE_ROOT": o.repo, "RR_LANES": strings.Join(s.SelectedLanes, ","), "RR_GO_VERSION": strings.TrimPrefix(s.GoVersion, "go"),
		"RR_CANDIDATE_SHA": s.CandidateSHA,
		"RR_RUN_DIR":       runDir, "RR_MAX_PARALLEL": fmt.Sprint(o.parallel),
	})
	if err = r.tests(m, selected); err != nil {
		s.Problems = append(s.Problems, err.Error())
		return 1
	}
	for _, a := range s.Artifacts {
		if hash, err := fileHash(a.Path); err != nil || hash != a.SHA256 {
			s.Problems = append(s.Problems, fmt.Sprintf("qualification artifact changed: %s (%v)", a.Name, err))
			return 1
		}
	}
	currentHash, _, err := r.candidateInputs("candidate-files-final")
	if err != nil || currentHash != s.SourceHash {
		s.Problems = append(s.Problems, fmt.Sprintf("candidate source changed during qualification or could not be rechecked: %v", err))
		return 1
	}
	kitHash, _, err := hashKit(r.kit)
	if err != nil || kitHash != s.KitSourceHash {
		s.Problems = append(s.Problems, fmt.Sprintf("testkit source changed during qualification or could not be rechecked: %v", err))
		return 1
	}
	head, err := r.command("candidate-head-final", r.o.repo, "git", "rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(head)) != s.CandidateSHA {
		s.Problems = append(s.Problems, "candidate HEAD changed during qualification or could not be rechecked")
		return 1
	}
	status, diff, err := r.snapshot("-final")
	if err != nil || status != s.DirtyStatus || digest(diff) != s.DiffSHA256 {
		s.Problems = append(s.Problems, fmt.Sprintf("candidate configuration or working tree changed during qualification or could not be rechecked: %v", err))
		return 1
	}
	s.Full = len(s.ExcludedLanes) == 0 && !gate.Prebuilt && !s.Dirty
	if s.Dirty {
		s.Notes = append(s.Notes, "Partial qualification: candidate source is dirty; source correspondence is not a full qualification.")
	}
	if s.Full {
		s.Status = "passed"
	} else {
		s.Status = "partial_pass"
	}
	return 0
}

func laneSelection(s string) (map[string]bool, error) {
	switch s {
	case "process":
		return map[string]bool{"process": true}, nil
	case "native":
		return map[string]bool{"native": true}, nil
	case "all":
		return map[string]bool{"process": true, "native": true}, nil
	default:
		return nil, fmt.Errorf("qualify: lanes must be process, native, or all")
	}
}

func (r *runner) prepare(selected map[string]bool) error {
	if !regular(filepath.Join(r.src, "go.mod")) || !regular(filepath.Join(r.kit, "go.mod")) {
		return fmt.Errorf("repo must contain qualification-gate/src/go.mod and testkit/go.mod: %s", r.o.repo)
	}
	if r.o.goBin == "" {
		r.o.goBin = filepath.Join(runtime.GOROOT(), "bin", "go"+exeExt())
		if !regular(r.o.goBin) {
			var err error
			r.o.goBin, err = exec.LookPath("go")
			if err != nil {
				return err
			}
		}
	}
	goPath, err := exec.LookPath(r.o.goBin)
	if err != nil {
		return fmt.Errorf("Go executable: %w", err)
	}
	r.o.goBin, err = filepath.Abs(goPath)
	if err != nil {
		return err
	}
	r.s.GoBinary = r.o.goBin
	r.s.GoBinarySHA256, err = fileHash(r.o.goBin)
	if err != nil {
		return err
	}
	// The runner owns test selection and package compilation parallelism.
	// Ambient or go-env-file GOFLAGS must not filter dependent phases, inject
	// race/benchmark work, or silently replace the declared qualification scope.
	r.env = withEnv(os.Environ(), map[string]string{"GOTOOLCHAIN": "local", "GOPROXY": "off", "GOSUMDB": "off", "GOWORK": "off", "GOOS": runtime.GOOS, "GOARCH": runtime.GOARCH, "GOFLAGS": fmt.Sprintf("-p=%d", r.o.parallel)})
	// A wrapper called go is not necessarily Go. Require real toolchain metadata.
	raw, err := r.command("go-environment", r.src, r.o.goBin, "env", "-json", "GOVERSION", "GOROOT", "GOOS", "GOARCH", "GOCACHE", "GOMODCACHE", "GOFLAGS", "CGO_ENABLED", "GOEXPERIMENT", "GOAMD64", "GOARM", "GO386", "CC", "CXX", "CGO_CFLAGS", "CGO_CPPFLAGS", "CGO_CXXFLAGS", "CGO_LDFLAGS")
	if err != nil {
		return err
	}
	if json.Unmarshal(raw, &r.s.GoEnvironment) != nil || !strings.HasPrefix(r.s.GoEnvironment["GOVERSION"], "go1.") {
		return fmt.Errorf("%s did not return valid Go toolchain metadata; use -go with the compiler executable", r.o.goBin)
	}
	r.s.GoVersion = r.s.GoEnvironment["GOVERSION"]
	for _, key := range []string{"GOCACHE", "GOMODCACHE"} {
		path := r.s.GoEnvironment[key]
		if path == "" || path == "off" || !filepath.IsAbs(path) || isWithin(r.s.RunDirectory, path) {
			return fmt.Errorf("%s must name a stable absolute directory outside this run's fixtures, got %q", key, path)
		}
		r.env = withEnv(r.env, map[string]string{key: path})
	}
	// Fixture Go programs must use the same compiler selected by -go.
	r.env = withEnv(r.env, map[string]string{"PATH": filepath.Dir(r.o.goBin) + string(os.PathListSeparator) + envValue(r.env, "PATH")})
	if r.o.cache == "" {
		base, e := os.UserCacheDir()
		if e != nil {
			return e
		}
		r.o.cache = filepath.Join(base, "rustright-testkit", "binaries")
	}
	r.o.cache, err = filepath.Abs(r.o.cache)
	if err != nil {
		return err
	}
	if isWithin(r.s.RunDirectory, r.o.cache) {
		return fmt.Errorf("binary cache must be outside the run directory")
	}
	if err = os.MkdirAll(r.o.cache, 0o755); err != nil {
		return err
	}
	r.s.CacheDirectory = r.o.cache
	sha, err := r.command("candidate-head", r.o.repo, "git", "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	r.s.CandidateSHA = strings.TrimSpace(string(sha))
	status, diff, err := r.snapshot("")
	if err != nil {
		return err
	}
	r.s.DirtyStatus, r.s.Dirty = status, len(status) > 0
	r.s.DiffPath = filepath.Join(r.s.RunDirectory, "candidate.patch")
	r.s.DiffSHA256 = digest(diff)
	if err = os.WriteFile(r.s.DiffPath, diff, 0o644); err != nil {
		return err
	}
	r.s.SourceHash, r.s.SourceFiles, err = r.candidateInputs("candidate-files")
	if err != nil {
		return err
	}
	if selected["native"] {
		for _, tool := range []string{"cargo", "rustc", "rustdoc"} {
			if _, err = exec.LookPath(tool); err != nil {
				return fmt.Errorf("native lane selected but %s is unavailable; no native skip is accepted", tool)
			}
			if _, err = r.command("native-"+tool, r.o.repo, tool, "--version"); err != nil {
				return err
			}
		}
	}
	if (r.o.rightkitEntry == "") != (r.o.rightkitArchive == "") {
		return fmt.Errorf("packaged qualification requires both -rightkit-entry and -rightkit-archive")
	}
	if r.o.rightkitEntry != "" {
		if !selected["native"] {
			return fmt.Errorf("packaged entry requires the native lane; a process-only run cannot qualify its native consumers")
		}
		if r.o.node == "" {
			r.o.node = "node"
		}
		node, err := exec.LookPath(r.o.node)
		if err != nil {
			return fmt.Errorf("packaged launcher Node executable: %w", err)
		}
		r.o.node, err = filepath.Abs(node)
		if err != nil {
			return err
		}
		for _, item := range []struct {
			name string
			path *string
			env  string
		}{
			{"rightkit-launcher-archive", &r.o.rightkitArchive, "RR_RIGHTKIT_ARCHIVE"},
			{"rightkit-launcher-entry", &r.o.rightkitEntry, "RR_RIGHTKIT_ENTRY"},
			{"node-runtime", &r.o.node, "RR_NODE_BIN"},
		} {
			*item.path, err = filepath.Abs(*item.path)
			if err != nil {
				return err
			}
			hash, err := fileHash(*item.path)
			if err != nil {
				return fmt.Errorf("%s: %w", item.name, err)
			}
			r.s.Artifacts = append(r.s.Artifacts, artifact{Name: item.name, Path: *item.path, SHA256: hash, Prebuilt: true})
			r.env = withEnv(r.env, map[string]string{item.env: *item.path})
			if item.name == "rightkit-launcher-archive" {
				r.env = withEnv(r.env, map[string]string{"RR_RIGHTKIT_ARCHIVE_SHA256": hash})
			}
		}
		r.s.Notes = append(r.s.Notes, "Native journeys use the actual unpacked RightKit launcher, verified against the supplied archive. Per-home one-shot requests are serialized; existing direct process journeys retain resident-service scheduling proofs.")
	}
	return nil
}

func (r *runner) candidateInputs(label string) (string, []fileDigest, error) {
	// Enumerate module files plus compiler package and embed inputs.
	paths, err := r.command(label, r.o.repo, "git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "qualification-gate/src")
	if err != nil {
		return "", nil, err
	}
	var files []string
	for _, path := range strings.Split(string(paths), "\x00") {
		base := filepath.Base(path)
		if base == "go.mod" || base == "go.sum" || strings.HasSuffix(path, ".go") || strings.HasSuffix(path, ".json") || strings.HasSuffix(path, ".txt") {
			files = append(files, path)
		}
	}
	deps, err := r.command("go-deps-"+label, r.src, r.o.goBin, "list", "-buildvcs=false", "-deps", "-json", ".")
	if err != nil {
		return "", nil, err
	}
	extra, err := dependencyFiles(deps)
	if err != nil {
		return "", nil, err
	}
	for _, path := range extra {
		rel, err := filepath.Rel(r.o.repo, path)
		if err != nil || !isWithin(r.o.repo, path) {
			return "", nil, fmt.Errorf("unbound dependency outside candidate: %s", path)
		}
		files = append(files, filepath.ToSlash(rel))
	}
	return hashFiles(r.o.repo, files)
}

func (r *runner) classA() error {
	gofmt := filepath.Join(r.s.GoEnvironment["GOROOT"], "bin", "gofmt"+exeExt())
	if !regular(gofmt) {
		return fmt.Errorf("gofmt not found beside the selected Go toolchain: %s", gofmt)
	}
	raw, err := r.command("class-a-format", r.kit, gofmt, "-l", r.kit)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(raw))) != 0 {
		return fmt.Errorf("format check failed; see class-a-format.log")
	}
	if _, err = r.command("class-a-vet-testkit", r.kit, r.o.goBin, "vet", "./..."); err != nil {
		return err
	}
	if _, err = r.command("class-a-selfcheck", r.src, r.o.goBin, "run", "-buildvcs=false", "./selfcheck"); err != nil {
		return err
	}
	return nil
}

func (r *runner) gateArtifact() (artifact, error) {
	if r.o.gate == "" {
		built, err := r.build("gate", r.src, r.s.SourceHash, "-ldflags", "-X main.commit="+r.s.CandidateSHA)
		if err != nil || r.o.rightkitEntry == "" {
			return built, err
		}
		// The actual RightKit hosted entry admits only RUNNER_TEMP/gate-bin.
		// Stage the already source-bound bytes there; do not compile another
		// gate or promote an unverified --gate input into qualification.
		base := envValue(r.env, "RUNNER_TEMP")
		if base == "" {
			base = filepath.Join(r.s.RunDirectory, "runner-temp")
		}
		base, err = filepath.Abs(base)
		if err != nil {
			return artifact{}, err
		}
		dir := filepath.Join(base, "gate-bin")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return artifact{}, err
		}
		path := filepath.Join(dir, filepath.Base(built.Path))
		if current, err := fileHash(path); err == nil {
			if current != built.SHA256 {
				return artifact{}, fmt.Errorf("staged candidate already exists with different bytes: %s", path)
			}
		} else if !os.IsNotExist(err) {
			return artifact{}, err
		} else {
			raw, err := os.ReadFile(built.Path)
			if err != nil || digest(raw) != built.SHA256 {
				return artifact{}, fmt.Errorf("source-bound gate changed before staging: %v", err)
			}
			file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
			if err != nil {
				return artifact{}, err
			}
			_, writeErr := file.Write(raw)
			closeErr := file.Close()
			if writeErr != nil {
				return artifact{}, writeErr
			}
			if closeErr != nil {
				return artifact{}, closeErr
			}
		}
		if current, err := fileHash(path); err != nil || current != built.SHA256 {
			return artifact{}, fmt.Errorf("staged gate differs from bound candidate: %v", err)
		}
		r.env = withEnv(r.env, map[string]string{"RUNNER_TEMP": base})
		r.s.Notes = append(r.s.Notes, "Source-bound gate copied without rebuilding from "+built.Path+" to the actual launcher's admitted gate-bin directory.")
		built.Path = path
		return built, nil
	}
	path, err := filepath.Abs(r.o.gate)
	if err != nil {
		return artifact{}, err
	}
	if !regular(path) {
		return artifact{}, fmt.Errorf("prebuilt gate is not a regular file: %s", path)
	}
	hash, err := fileHash(path)
	if err != nil {
		return artifact{}, err
	}
	r.s.Notes = append(r.s.Notes, "Prebuilt gate supplied: its SHA-256 is recorded, but its source correspondence is unverified; this run cannot claim full qualification.")
	return artifact{Name: "gate", Path: path, SHA256: hash, Prebuilt: true}, nil
}

func (r *runner) build(name, dir, sourceHash string, extra ...string) (artifact, error) {
	flags := append([]string{"-trimpath", "-buildvcs=false"}, extra...)
	identity, _ := json.Marshal(struct {
		Name, Source, Compiler string
		Env                    map[string]string
		Flags                  []string
	}{name, sourceHash, r.s.GoBinarySHA256, r.s.GoEnvironment, flags})
	key := digest(identity)
	path := filepath.Join(r.o.cache, name+"-"+key+exeExt())
	record := path + ".json"
	var old artifact
	if raw, err := os.ReadFile(record); err == nil && json.Unmarshal(raw, &old) == nil && old.Key == key && old.SourceHash == sourceHash {
		if hash, err := fileHash(path); err == nil && hash == old.SHA256 {
			old.Path, old.CacheHit = path, true
			return old, nil
		}
	}
	f, err := os.CreateTemp(r.o.cache, name+"-building-*")
	if err != nil {
		return artifact{}, err
	}
	tmp := f.Name()
	_ = f.Close()
	defer os.Remove(tmp) // only the file this invocation created, never a caller-supplied directory
	buildArgs := append([]string{"build"}, flags...)
	buildArgs = append(buildArgs, "-o", tmp, ".")
	if _, err = r.command("build-"+name, dir, r.o.goBin, buildArgs...); err != nil {
		return artifact{}, err
	}
	hash, err := fileHash(tmp)
	if err != nil {
		return artifact{}, err
	}
	if dir == r.src {
		current, _, e := r.candidateInputs("candidate-files-publish-" + name)
		if e != nil || current != sourceHash {
			return artifact{}, fmt.Errorf("candidate source changed while building %s or could not be rechecked: %v", name, e)
		}
	}
	if err = os.Rename(tmp, path); err != nil {
		// Another runner may have published this exact binary while ours built.
		if existing, e := fileHash(path); e != nil || existing != hash {
			return artifact{}, fmt.Errorf("publish cached %s: %w", name, err)
		}
	}
	a := artifact{Name: name, Path: path, SHA256: hash, Key: key, SourceHash: sourceHash, Flags: flags}
	if err = writeJSON(record, a); err != nil {
		return artifact{}, err
	}
	return a, nil
}

func (r *runner) command(label, dir, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), r.o.timeout)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.Dir, c.Env = dir, r.env
	ownCommand(c)
	start := time.Now()
	raw, err := c.CombinedOutput()
	code := exitCode(err)
	log := filepath.Join(r.s.RunDirectory, label+".log")
	if writeErr := os.WriteFile(log, raw, 0o644); writeErr != nil && err == nil {
		err, code = writeErr, 1
	}
	r.s.Commands = append(r.s.Commands, commandRecord{Name: label, Command: append([]string{name}, args...), Directory: dir, Log: log, WallSecond: time.Since(start).Seconds(), ExitCode: code, ProcessID: commandPID(c)})
	if err != nil {
		return raw, fmt.Errorf("%s failed (%v); see %s", label, err, log)
	}
	return raw, nil
}

func (r *runner) tests(m manifest, selected map[string]bool) error {
	lanes := map[string]string{}
	for _, j := range m.Journeys {
		lanes[j.Name] = j.Lane
	}
	expected := map[string]bool{}
	for _, j := range m.Journeys {
		for _, phase := range j.Phases {
			key := j.Name + "/" + phase
			if phase == "" || expected[key] {
				return fmt.Errorf("invalid or duplicate phase: %s", key)
			}
			expected[key] = true
		}
	}
	stdoutPath := filepath.Join(r.s.RunDirectory, "tests.jsonl")
	stdout, err := os.Create(stdoutPath)
	if err != nil {
		return err
	}
	defer stdout.Close()
	stderr, err := os.Create(filepath.Join(r.s.RunDirectory, "tests.stderr.log"))
	if err != nil {
		return err
	}
	defer stderr.Close()
	args := []string{"test", "-vet=off", "-json", "-count=1", "-parallel", fmt.Sprint(r.o.parallel), "-timeout", r.o.timeout.String(), "."}
	// Go's test timeout produces stacks but a panic may bypass fixture cleanup.
	// The outer bound terminates the runner-owned tree; detached gate jobs have
	// their own ownership records, retained for diagnosis if cleanup is bypassed.
	ctx, cancel := context.WithTimeout(context.Background(), r.o.timeout+time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, r.o.goBin, args...)
	c.Dir, c.Env, c.Stdout, c.Stderr = r.kit, r.env, stdout, stderr
	ownCommand(c)
	start := time.Now()
	runErr := c.Run()
	r.s.Commands = append(r.s.Commands, commandRecord{Name: "journeys", Command: append([]string{r.o.goBin}, args...), Directory: r.kit, Log: stdoutPath, WallSecond: time.Since(start).Seconds(), ExitCode: exitCode(runErr), ProcessID: commandPID(c)})
	if err = stdout.Close(); err != nil {
		return err
	}
	events, err := os.Open(stdoutPath)
	if err != nil {
		return err
	}
	defer events.Close()
	seen := map[string]bool{}
	terminalSeen := map[string]bool{}
	var problems []string
	packagePass := false
	scan := bufio.NewScanner(events)
	scan.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scan.Scan() {
		var ev struct {
			Action, Test, Output string
			Elapsed              float64
		}
		if json.Unmarshal(scan.Bytes(), &ev) != nil {
			problems = append(problems, "invalid go test JSON event")
			continue
		}
		if ev.Test == "" {
			if ev.Action == "pass" {
				packagePass = true
			}
			continue
		}
		if ev.Action != "pass" && ev.Action != "fail" && ev.Action != "skip" {
			continue
		}
		if terminalSeen[ev.Test] {
			problems = append(problems, "duplicate terminal outcome: "+ev.Test)
			continue
		}
		terminalSeen[ev.Test] = true
		top := strings.SplitN(ev.Test, "/", 2)[0]
		if top != ev.Test && !expected[ev.Test] {
			problems = append(problems, "unlisted phase: "+ev.Test)
		}
		lane, known := lanes[top]
		if !known {
			problems = append(problems, "unlisted journey executed: "+top)
			continue
		}
		excluded := !selected[lane]
		r.s.Cases = append(r.s.Cases, caseResult{ev.Test, lane, ev.Action, ev.Elapsed, excluded})
		count := &r.s.Subcases
		if ev.Test == top {
			count = &r.s.Journeys
			seen[top] = true
		}
		if excluded {
			count.Excluded++
			if ev.Action != "skip" {
				problems = append(problems, "excluded journey executed instead of being excluded: "+ev.Test)
			}
			continue
		}
		switch ev.Action {
		case "pass":
			count.Passed++
		case "fail":
			count.Failed++
		case "skip":
			count.Skipped++
			problems = append(problems, "required case skipped: "+ev.Test)
		}
	}
	if err = scan.Err(); err != nil {
		problems = append(problems, "read test events: "+err.Error())
	}
	if runErr != nil {
		problems = append(problems, "go test: "+runErr.Error())
	}
	for _, j := range m.Journeys {
		if !seen[j.Name] {
			problems = append(problems, "journey produced no final outcome: "+j.Name)
		}
		if selected[j.Lane] {
			for _, subcase := range j.Phases {
				if !terminalSeen[j.Name+"/"+subcase] {
					problems = append(problems, "selected subcase produced no final outcome: "+j.Name+"/"+subcase)
				}
			}
		}
	}
	if !packagePass {
		problems = append(problems, "test package did not report a successful final outcome")
	}
	if r.s.Journeys.Failed > 0 || r.s.Subcases.Failed > 0 {
		problems = append(problems, "one or more required cases failed")
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

func readManifest(kit string) (manifest, []byte, error) {
	raw, err := os.ReadFile(filepath.Join(kit, "manifest.json"))
	var m manifest
	if err != nil {
		return m, nil, err
	}
	if err = json.Unmarshal(raw, &m); err != nil {
		return m, raw, err
	}
	if m.Schema != "rustright.testkit.manifest/1" || len(m.Journeys) == 0 {
		return m, raw, fmt.Errorf("empty or unsupported testkit manifest")
	}
	return m, raw, nil
}

func checkManifest(kit string, m manifest) error {
	declared := map[string]bool{}
	files, err := filepath.Glob(filepath.Join(kit, "*_test.go"))
	if err != nil {
		return err
	}
	for _, path := range files {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		for _, node := range file.Decls {
			fn, ok := node.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
				continue
			}
			star, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
			if !ok {
				continue
			}
			sel, ok := star.X.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "T" {
				continue
			}
			if declared[fn.Name.Name] {
				return fmt.Errorf("duplicate journey declaration %s", fn.Name.Name)
			}
			declared[fn.Name.Name] = true
		}
	}
	listed := map[string]bool{}
	for _, j := range m.Journeys {
		if j.Name == "" || listed[j.Name] || !declared[j.Name] || (j.Lane != "process" && j.Lane != "native") {
			return fmt.Errorf("invalid, duplicate, or undeclared manifest journey %q", j.Name)
		}
		listed[j.Name] = true
	}
	for name := range declared {
		if !listed[name] {
			return fmt.Errorf("journey absent from manifest: %s", name)
		}
	}
	return nil
}

func hashProbe(root string) (string, error) {
	dir := filepath.Join(root, "cmd", "probe")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	files := []string{"go.mod"}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") && !strings.HasSuffix(entry.Name(), "_test.go") {
			files = append(files, filepath.Join("cmd", "probe", entry.Name()))
		}
	}
	if len(files) == 1 {
		return "", fmt.Errorf("no Go source in %s", dir)
	}
	hash, _, err := hashFiles(root, files)
	return hash, err
}

func hashKit(root string) (string, []fileDigest, error) {
	files := []string{"go.mod", "manifest.json", "ACCEPTANCE-MAP.json"}
	for _, subdir := range []string{".", "cmd/probe", "cmd/qualify"} {
		entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(subdir)))
		if err != nil {
			return "", nil, err
		}
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".go") {
				files = append(files, filepath.Join(subdir, entry.Name()))
			}
		}
	}
	return hashFiles(root, files)
}

// This reads only files created inside this unique run, and records evidence.
// A numeric PID in a file is never used as authority to kill a process.
func collectRunEvidence(s *summary) {
	parent := filepath.Join(s.RunDirectory, "fixtures")
	entries, _ := os.ReadDir(parent)
	seen := map[string]bool{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		root := filepath.Join(parent, entry.Name())
		s.RetainedFixtures = append(s.RetainedFixtures, root)
		files := []string{filepath.Join(root, "events.jsonl"), filepath.Join(root, "owned-processes.jsonl")}
		for _, state := range []string{"running", "testing"} {
			matches, _ := filepath.Glob(filepath.Join(root, "gate", "state", state, "*.json"))
			files = append(files, matches...)
		}
		for _, file := range files {
			raw, err := os.ReadFile(file)
			if err != nil {
				continue
			}
			var records []map[string]any
			var one map[string]any
			if json.Unmarshal(raw, &one) == nil {
				records = append(records, one)
			} else {
				for _, line := range strings.Split(string(raw), "\n") {
					var record map[string]any
					if json.Unmarshal([]byte(line), &record) == nil {
						records = append(records, record)
					}
				}
			}
			for _, record := range records {
				for key, value := range record {
					if key != "pid" && !strings.HasSuffix(key, "_pid") {
						continue
					}
					pid, ok := value.(float64)
					if !ok || pid <= 1 {
						continue
					}
					identity := fmt.Sprintf("%s:%s:%d", file, key, int(pid))
					if !seen[identity] {
						seen[identity] = true
						s.ProcessEvidence = append(s.ProcessEvidence, processEvidence{file, key, int(pid)})
					}
				}
			}
		}
	}
	if len(s.RetainedFixtures) > 0 {
		s.Notes = append(s.Notes, "Failing fixtures are retained. Recorded PIDs may already have exited; detached gate process records require identity verification before manual cleanup.")
	}
}

func commandPID(c *exec.Cmd) int {
	if c.Process != nil {
		return c.Process.Pid
	}
	return 0
}

func hashFiles(root string, files []string) (string, []fileDigest, error) {
	sort.Strings(files)
	h := sha256.New()
	var sums []fileDigest
	last := ""
	for _, rel := range files {
		if rel == last {
			continue
		}
		last = rel
		path := filepath.Join(root, filepath.FromSlash(rel))
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			fmt.Fprintf(h, "%s\x00deleted\x00", filepath.ToSlash(rel))
			continue
		}
		if err != nil {
			return "", nil, err
		}
		if !info.Mode().IsRegular() {
			return "", nil, fmt.Errorf("build input is not a regular file: %s", path)
		}
		sum, err := fileHash(path)
		if err != nil {
			return "", nil, err
		}
		fmt.Fprintf(h, "%s\x00%s\x00", filepath.ToSlash(rel), sum)
		sums = append(sums, fileDigest{filepath.ToSlash(rel), sum})
	}
	if len(sums) == 0 {
		return "", nil, fmt.Errorf("no candidate Go build inputs found")
	}
	return hex.EncodeToString(h.Sum(nil)), sums, nil
}

func dependencyFiles(raw []byte) ([]string, error) {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	seen := map[string]bool{}
	var files []string
	for {
		var pkg struct {
			Goroot                                         bool
			Dir                                            string
			GoFiles, CgoFiles, CompiledGoFiles, EmbedFiles []string
		}
		if err := dec.Decode(&pkg); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
		if pkg.Dir == "" || pkg.Goroot {
			continue
		}
		for _, name := range append(append(append(pkg.GoFiles, pkg.CgoFiles...), pkg.CompiledGoFiles...), pkg.EmbedFiles...) {
			path := filepath.Join(pkg.Dir, name)
			if !seen[path] {
				seen[path] = true
				files = append(files, path)
			}
		}
	}
	return files, nil
}

func fileHash(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
func digest(raw []byte) string { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }
func exeExt() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}
func regular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return 1
}
func writeJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o644)
}
func isWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
func envValue(env []string, key string) string {
	for _, s := range env {
		k, v, ok := strings.Cut(s, "=")
		if ok && strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}
func withEnv(env []string, values map[string]string) []string {
	var out []string
	for _, s := range env {
		k, _, _ := strings.Cut(s, "=")
		replace := false
		for key := range values {
			if (runtime.GOOS == "windows" && strings.EqualFold(k, key)) || k == key {
				replace = true
				break
			}
		}
		if !replace {
			out = append(out, s)
		}
	}
	var keys []string
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		out = append(out, key+"="+values[key])
	}
	return out
}
func humanSummary(s *summary) string {
	var b strings.Builder
	fmt.Fprintf(&b, "RustRight testkit: %s\nScope: %s; full qualification: %t\nCandidate: %s (dirty: %t)\n", s.Status, s.Scope, s.Full, s.CandidateSHA, s.Dirty)
	fmt.Fprintf(&b, "Host: %s/%s; Go: %s; journey parallelism: %d\nJourneys: %d passed, %d failed, %d skipped, %d excluded\nSubcases: %d passed, %d failed, %d skipped, %d excluded\nWall: %.3f s\n", s.OS, s.Architecture, s.GoVersion, s.Parallel, s.Journeys.Passed, s.Journeys.Failed, s.Journeys.Skipped, s.Journeys.Excluded, s.Subcases.Passed, s.Subcases.Failed, s.Subcases.Skipped, s.Subcases.Excluded, s.WallSeconds)
	// Show setup, execution and individual case costs even on a failed run.
	// Phase durations can overlap and must not be added to obtain wall time.
	for _, cmd := range s.Commands {
		fmt.Fprintf(&b, "Command %s  %.3f s  exit %d\n", cmd.Name, cmd.WallSecond, cmd.ExitCode)
	}
	for _, item := range s.Cases {
		if !item.Excluded {
			fmt.Fprintf(&b, "Case %s  %s  %.3f s  %s\n", item.Lane, item.Name, item.Seconds, item.Outcome)
		}
	}
	for _, p := range s.Problems {
		fmt.Fprintf(&b, "Problem: %s\n", p)
	}
	for _, n := range s.Notes {
		fmt.Fprintf(&b, "Note: %s\n", n)
	}
	fmt.Fprintf(&b, "Results: %s\n", s.RunDirectory)
	return b.String()
}

func (r *runner) snapshot(suffix string) (string, []byte, error) {
	status, err := r.command("candidate-status"+suffix, r.o.repo, "git", "status", "--porcelain=v1", "--untracked-files=normal", "--", "qualification-gate/src", "qualification-gate/fixture-app/gate.json", "testkit", "gate.json", ".github/workflows")
	if err != nil {
		return "", nil, err
	}
	diff, err := r.command("candidate-diff"+suffix, r.o.repo, "git", "diff", "--binary", "HEAD", "--", "qualification-gate/src", "qualification-gate/fixture-app/gate.json", "testkit", "gate.json", ".github/workflows")
	if err != nil {
		return "", nil, err
	}
	return string(status), diff, nil
}
