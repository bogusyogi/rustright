package main

import (
	"cmp"
	"encoding/json"
	"gate/internal/discover"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Treat an absent, ambiguous or widened resolution as a standalone build.
// Check both normal and test graphs: a dev-dependency can enable a feature
// that hides a missing production dependency.
func compatibleTree(a, b map[string]string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	for k, v := range b {
		if old, ok := a[k]; ok && old != v {
			return false
		}
	}
	return true
}

// All names originate in libraryBuild (ASCII). The direct argv has no
// quoting expansion. Stay below cmd.exe's smaller limit even through shims.
func cohortChunks(names []string, limit int, prefix, suffix string) [][]string {
	var groups [][]string
	n := len(prefix) + len(suffix) + 1
	for _, name := range names {
		if len(groups) == 0 || n+4+len(name) > limit {
			groups = append(groups, nil)
			n = len(prefix) + len(suffix) + 1
		}
		groups[len(groups)-1] = append(groups[len(groups)-1], name)
		n += 4 + len(name)
	}
	return groups
}

func cargoSelection(names []string) string { return " -p " + strings.Join(names, " -p ") }

// A bare feature belongs to the selected package. A combined command
// must qualify it, even when two members happen to use the same spelling.
type cargoFeatures map[string]string

func (f cargoFeatures) selection(names []string) string {
	sel := cargoSelection(names)
	if len(names) == 1 {
		return sel + f[names[0]]
	}
	var all []string
	for _, name := range names {
		if f[name] == "" {
			continue
		}
		for _, feature := range strings.Split(strings.TrimPrefix(f[name], " --features "), ",") {
			if !strings.Contains(feature, "/") {
				feature = name + "/" + feature
			}
			if !slices.Contains(all, feature) {
				all = append(all, feature)
			}
		}
	}
	if len(all) > 0 {
		sel += " --features " + strings.Join(all, ",")
	}
	return sel
}

func (f cargoFeatures) normalized(cmd, name string) string {
	return strings.Replace(cmd, " -p "+name+f[name]+" ", " ", 1)
}

func readFeatureTree(raw, mode string) map[string]string {
	out := map[string]string{}
	for _, line := range splitLines(raw) {
		if line == "" || strings.HasPrefix(line, "$ ") || strings.TrimSpace(line) == "Blocking waiting for file lock on package cache" {
			continue
		}
		id, features, ok := strings.Cut(strings.TrimSuffix(line, " (*)"), "|")
		if !ok || !strings.Contains(id, " v") {
			return nil
		}
		k := mode + ":" + id
		if old, ok := out[k]; ok && old != features {
			return nil
		}
		out[k] = features
	}
	return out
}

// Keep the complete host closure, including transitive registry dependencies.
// The separate target projections below prevent a host feature from masking a target change.
func readDepthFeatureTree(raw, mode string) map[string]string {
	out := map[string]string{}
	sets := map[string][]string{}
	for _, line := range splitLines(raw) {
		if line == "" || strings.HasPrefix(line, "$ ") || strings.TrimSpace(line) == "Blocking waiting for file lock on package cache" {
			continue
		}
		digits := 0
		for digits < len(line) && line[digits] >= '0' && line[digits] <= '9' {
			digits++
		}
		if digits == 0 {
			return nil
		}
		if _, err := strconv.Atoi(line[:digits]); err != nil {
			return nil
		}
		id, features, ok := strings.Cut(strings.TrimSuffix(line[digits:], " (*)"), "|")
		if !ok || !strings.Contains(id, " v") {
			return nil
		}
		if !slices.Contains(sets[id], features) {
			sets[id] = append(sets[id], features)
		}
	}
	for id, list := range sets {
		slices.Sort(list)
		out[mode+":"+id] = strings.Join(list, "||")
	}
	return out
}

func (f cargoFeatures) featureTree(cwd string, env Env, names []string, dir string, deadline float64) map[string]string {
	out := map[string]string{}
	queries := [][3]string{
		{"normal,no-proc-macro", "none", "target"},
		{"normal,dev,no-proc-macro", "none", "target,dev"},
		{"normal,build", "depth", "normal,build"},
		{"normal,build,dev", "depth", "normal,build,dev"},
	}
	for _, q := range queries {
		args := []string{"cargo", "tree", "--quiet", "--locked", "--offline", "--prefix", q[1], "--format", "{p}|{f}", "--edges", q[0]}
		if target := env["CARGO_BUILD_TARGET"]; target != "" {
			args = append(args, "--target", target)
		}
		args = append(args, strings.Fields(f.selection(names))...)
		log := filepath.Join(dir, "resolution-"+newID()+".log")
		code, _, late := runLogged(strings.Join(args, " "), true, cwd, env, log, deadline-now(), args...)
		if code != 0 || late {
			return nil
		}
		var tree map[string]string
		if q[1] == "depth" {
			tree = readDepthFeatureTree(readText(log), q[2])
		} else {
			tree = readFeatureTree(readText(log), q[2])
		}
		if len(tree) == 0 {
			return nil
		}
		maps.Copy(out, tree)
	}
	return out
}

type cargoCohort struct {
	names    []string
	features map[string]string
}
type jointCargo struct {
	timedOut []string
	counts   string
	features cargoFeatures
	graphs   map[string]map[string]string
	names    []string
	ran      bool
	logs     map[string]string
	docs     []string
	alone    *aloneCheck
}

type featureProof struct {
	Key    string            `json:"key"`
	Graph  map[string]string `json:"graph"`
	Digest string            `json:"digest"`
}

func cargoGraphInputDigest(files map[string]bool, blobs map[string]string) string {
	// Preserve target discovery paths & arbitrary config includes, even outside .cargo.
	inputs := make(map[string]string, len(files))
	for f := range files {
		inputs[f] = blobs[f]
		if strings.HasSuffix(f, ".rs") || strings.HasSuffix(f, ".md") {
			inputs[f] = ""
		}
	}
	return digestOf(inputs)
}

// Graphs are planning inputs, never cached execution verdicts. Don't accept
// a partial write, a different target or an older command template.
func (r *stageRun) resolveCohort(f cargoFeatures, env Env, names []string, dir string, deadline float64, context, graphInputs string) map[string]string {
	key := digestOf([]any{"cargo-tree/5", r.rkey, graphInputs, r.repo, context, f.selection(names), env["CARGO_BUILD_TARGET"], env["CARGO_HOME"]})
	file := sharedPath("cargo-graphs", key+".json")
	proof := readState[featureProof](file)
	if proof.Key == key && len(proof.Graph) > 0 && proof.Digest == digestOf(proof.Graph) {
		return proof.Graph
	}
	graph := f.featureTree(r.repo, env, names, dir, deadline)
	if len(graph) > 0 && folderProblem(r.repo, r.sha) == "" {
		_ = writeJSON(file, featureProof{key, graph, digestOf(graph)})
	}
	return graph
}

// Only opt-in root workspaces using resolver 3 share the new path.
// Build scripts and sources that depend on private Gate target identity
// must keep their original per-workspace environment.
func (r *stageRun) batchRoot() bool {
	text, ok := readCommitFile(r.repo, r.sha, "Cargo.toml")
	if !ok {
		return false
	}
	d, err := discover.ParseTOML(text)
	root, _ := d["workspace"].(map[string]any)
	return err == nil && root["resolver"] == "3"
}

var targetAtCompile = regexp.MustCompile(`(?:option_)?env\s*!\s*[(\[{]\s*r?#*"CARGO_TARGET_DIR"`)

func privateCargoInputs(repo, sha string, deadline float64) ([]string, string, bool) {
	entries, err := commitEntries(repo, sha, deadline)
	if err != nil {
		return nil, "", false
	}
	files, blobs := map[string]bool{}, map[string]string{}
	for f, entry := range entries {
		if entry[0] == "tree" {
			continue
		}
		if entry[2] != "100644" && entry[2] != "100755" {
			return nil, "", false
		}
		files[f], blobs[f] = true, entry[1]
	}
	graphInputs := cargoGraphInputDigest(files, blobs)
	reader := &blobReader{repo: repo, blobs: blobs, deadline: deadline}
	var paths, macros []string
	for f := range files {
		if path.Base(f) == "Cargo.toml" && strings.Contains(reader.read(f), "proc-macro") {
			if doc, err := discover.ParseTOML(reader.read(f)); err == nil {
				lib, _ := doc["lib"].(map[string]any)
				if lib["proc-macro"] == true {
					macros = append(macros, path.Dir(f))
				}
			}
		}
	}
	for f := range files {
		if !strings.HasSuffix(f, ".rs") {
			continue
		}
		text := reader.read(f)
		if strings.Contains(text, "GATE_WORKSPACE") || strings.Contains(text, "GATE_TARGET_DIR") || strings.Contains(text, "CARGO_TARGET_DIR") && (!strings.Contains("/"+f, "/src/") || targetAtCompile.MatchString(text) || slices.ContainsFunc(macros, func(dir string) bool { return strings.HasPrefix(f, dir+"/") })) {
			paths = append(paths, f)
		}
	}
	reader.close()
	return paths, graphInputs, reader.err == nil
}
func usesPrivateInput(ws *Workspace, paths []string) bool {
	return slices.ContainsFunc(ws.Reads, func(read string) bool {
		read = cleanOrDot(read)
		return read == "." || slices.ContainsFunc(paths, func(f string) bool { return read == f || strings.HasPrefix(f, read+"/") })
	})
}

func packCohorts(members []int, selected []*Workspace, trees []map[string]string) []*cargoCohort {
	order := slices.DeleteFunc(slices.Clone(members), func(i int) bool { return len(trees[i]) == 0 })
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(len(trees[b]), len(trees[a])) })
	var groups []*cargoCohort
	for _, i := range order {
		graph := trees[i]
		var best *cargoCohort
		bestOverlap := -1
		for _, candidate := range groups {
			if !compatibleTree(candidate.features, graph) {
				continue
			}
			overlap := 0
			for k := range graph {
				if _, ok := candidate.features[k]; ok {
					overlap++
				}
			}
			if overlap > bestOverlap {
				bestOverlap, best = overlap, candidate
			}
		}
		if best == nil {
			best = &cargoCohort{features: map[string]string{}}
			groups = append(groups, best)
		}
		maps.Copy(best.features, graph)
		best.names = append(best.names, selected[i].ID)
	}
	pos := map[string]int{}
	for idx, i := range members {
		pos[selected[i].ID] = idx
	}
	for _, g := range groups {
		slices.SortFunc(g.names, func(a, b string) int { return cmp.Compare(pos[a], pos[b]) })
	}
	return groups
}

func (r *stageRun) planCohorts(to string, selected []*Workspace, jobs []M, deadline float64) {
	if (to != "build" && to != "b") || len(selected) < 2 || !r.cfg.Parallel || !r.batchRoot() {
		return
	}
	probes := new(batchProbes)
	byRecipe := map[string][]int{}
	pending := map[string][]string{}
	features := cargoFeatures{}
	ids := map[string]int{}
	for i, w := range selected {
		if cleanOrDot(w.Dir) != "." || w.Kind != "" && w.Kind != "cargo" {
			continue
		}
		jobs[i]["lint_scope"] = w.ID
		jobs[i]["batch_probes"] = probes
		if jointName(w) == "" || !w.HostTarget {
			continue
		}
		features[w.ID] = libraryBuild.FindStringSubmatch(w.Build[0].Cmd)[2]
		plan, err := workspacePlan(r.repo, r.sha, r.cfg, w, to, true)
		if err != nil {
			continue
		}
		for _, s := range plan {
			if s.Run && s.Class != "test" && ownRecipe(w, s.Cmd) {
				pending[w.ID] = append(pending[w.ID], features.normalized(s.Cmd, w.ID))
			}
		}
		if len(pending[w.ID]) == 0 {
			continue
		}
		ids[w.ID] = i
		key := digestOf([]any{r.cfg.workspaceContext(w), w.HostTarget, w.TimeoutS})
		byRecipe[key] = append(byRecipe[key], i)
	}
	if len(ids) < 2 || folderProblem(r.repo, r.sha) != "" {
		return
	}
	private, graphInputs, ok := privateCargoInputs(r.repo, r.sha, deadline)
	if !ok {
		return
	}
	for key, members := range byRecipe {
		members = slices.DeleteFunc(members, func(i int) bool { return usesPrivateInput(selected[i], private) })
		if len(members) < 2 {
			continue
		}
		env := stepEnv(r.cfg.Env).with("CARGO_TERM_COLOR", "never", "CARGO_BUILD_TARGET", hostTriple(r.cfg.workspaceContext(selected[members[0]]).Toolchain))
		trees := make([]map[string]string, len(selected))
		var wg sync.WaitGroup
		slots := make(chan struct{}, max(1, budgetNow()))
		for _, i := range members {
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				trees[i] = r.resolveCohort(features, env, []string{selected[i].ID}, p("jobs", str(jobs[i], "id")), deadline, key, graphInputs)
			})
		}
		wg.Wait()
		// GC-A18 (Adrian, 4 & 29 November 2026): one request per workspace, stage and declared feature configuration. How Cargo
		// resolves a shared library for one crate alone never splits it: 19 crates of two configurations became ten groups, and
		// 121 libraries were compiled 436 times in 57 minutes (rustright#129).
		for _, names := range jointGroups(members, selected, features, trees) {
			lead := jobs[ids[names[0]]]
			joint := r.resolveCohort(features, env, names, p("jobs", str(lead, "id")), deadline, key, graphInputs)
			if len(joint) == 0 {
				continue
			}
			libraries, testers, widened := []int(nil), []int(nil), []int(nil)
			for _, name := range names {
				hides, own, any := jointDiffers(trees[ids[name]], joint, name)
				for list, on := range map[*[]int]bool{&libraries: hides, &testers: any, &widened: own} {
					if on {
						*list = append(*list, ids[name])
					}
				}
				jobs[ids[name]]["exact"] = !any
			}
			alike := func(members []int, trees []map[string]string) (groups [][]string) {
				for _, g := range packCohorts(members, selected, trees) {
					both := r.resolveCohort(features, env, g.names, p("jobs", str(lead, "id")), deadline, key, graphInputs)
					if slices.ContainsFunc(g.names, func(name string) bool { _, _, any := jointDiffers(trees[ids[name]], both, name); return any }) {
						for _, name := range g.names { // together they still hide something: each by itself
							groups = append(groups, []string{name})
						}
						continue
					}
					groups = append(groups, g.names)
				}
				return groups
			}
			// The library is asked with what production code asks for, the tests with that and what tests ask for.
			library := &aloneCheck{features: features, target: "--lib", groups: alike(libraries, productionTrees(trees)), passed: map[string]bool{}}
			testing := &aloneCheck{features: features, target: "--tests", groups: alike(testers, trees), passed: map[string]bool{}}
			scope, steps := digestOf(names), map[string]*jointCargo{}
			share := func(steps map[string]*jointCargo, name, cmd string, guard *aloneCheck) *jointCargo {
				if steps[cmd] == nil {
					steps[cmd] = &jointCargo{features: features, graphs: map[string]map[string]string{}, alone: guard}
				}
				steps[cmd].graphs[name] = trees[ids[name]]
				steps[cmd].names = append(steps[cmd].names, name)
				return steps[cmd]
			}
			// A crate whose own features the others widen could lose a test of its own: its tests are compiled with those that agree with it.
			apart := map[string]map[string]*jointCargo{}
			for _, g := range packCohorts(widened, selected, trees) {
				tests := map[string]*jointCargo{}
				for _, name := range g.names {
					apart[name] = tests
				}
			}
			for _, name := range names {
				job, mine := jobs[ids[name]], map[string]*jointCargo{}
				job["lint_scope"], job["cargo_steps"], job["cargo_features"] = scope, mine, features
				for _, cmd := range pending[name] {
					if isLint.MatchString(cmd) {
						continue
					}
					switch tests := apart[name]; {
					case !compilesTests.MatchString(cmd):
						mine[cmd] = share(steps, name, cmd, library)
					case tests != nil:
						mine[cmd] = share(tests, name, cmd, testing)
					default:
						mine[cmd] = share(steps, name, cmd, testing)
					}
				}
			}
		}
	}
}

// jointGroups puts every crate Cargo can resolve into one request, in the order asked for: a declared feature is named with its
// package, so it stays that package's own. Only the length of a command line makes another group.
func jointGroups(members []int, selected []*Workspace, features cargoFeatures, trees []map[string]string) (groups [][]string) {
	var all []string
	for _, i := range members {
		if len(trees[i]) > 0 {
			all = append(all, selected[i].ID)
		}
	}
	for _, names := range cohortChunks(all, 7000, "cargo clippy", " --all-targets --no-deps --locked --release --keep-going --message-format=json -- -D warnings") {
		for len(names) > 1 && len(features.selection(names)) > 7800 {
			groups, names = append(groups, names[:len(names)/2]), names[len(names)/2:]
		}
		groups = append(groups, names)
	}
	return slices.DeleteFunc(groups, func(names []string) bool { return len(names) < 2 })
}

// jointDiffers compares what Cargo resolves for a crate alone with what it resolves beside the others. hides: a library of its
// production code has other features, which could hide one the crate never asked for. own: the crate itself has. any: any of the
// two, or a library of its tests.
func jointDiffers(alone, joint map[string]string, name string) (hides, own, any bool) {
	for key, features := range alone {
		if joint[key] == features {
			continue
		}
		mode, id, _ := strings.Cut(key, ":")
		hides = hides || !strings.Contains(mode, "dev")
		own = own || strings.HasPrefix(id, name+" v")
		any = true
	}
	return hides, own, any
}

// productionTrees leaves out what only tests ask for.
func productionTrees(trees []map[string]string) []map[string]string {
	out := make([]map[string]string, len(trees))
	for i, tree := range trees {
		out[i] = maps.Clone(tree)
		maps.DeleteFunc(out[i], func(key, _ string) bool { mode, _, _ := strings.Cut(key, ":"); return strings.Contains(mode, "dev") })
	}
	return out
}

// aloneCheck asks of the crates that the joint build gives other features whether each compiles with its own: a type check of the
// library, or of the tests, which generates no code. Only what passes takes the joint result; the others run their own command (L349).
type aloneCheck struct {
	features cargoFeatures
	target   string
	groups   [][]string
	ran      bool
	passed   map[string]bool
}

func (a *aloneCheck) allows(name, cwd string, env Env, dir string, limit float64) (ok bool, seconds float64) {
	if a == nil || !slices.ContainsFunc(a.groups, func(names []string) bool { return slices.Contains(names, name) }) {
		return true, 0
	}
	for i := 0; !a.ran && i < len(a.groups); i++ {
		names := a.groups[i]
		log := filepath.Join(dir, "alone"+a.target+"-"+strconv.Itoa(i+1)+".log")
		cmd := "cargo check " + a.target + " --locked --release --keep-going --message-format=json" + a.features.selection(names)
		code, took, late := runLogged(cmd, true, cwd, env, log, limit-seconds, strings.Fields(cmd)...)
		if seconds += took; late {
			break
		}
		made, broken := cargoMade(readText(log), cwd, a.target == "--tests")
		for _, one := range names {
			a.passed[one] = code == 0 || made[one] && !broken[one]
		}
	}
	a.ran = true
	return a.passed[name], seconds
}

// cargoMade reads which packages of this folder Cargo made and which had an error. One behind a broken library is never reached:
// it is in neither.
func cargoMade(raw, cwd string, tests bool) (made, broken map[string]bool) {
	made, broken = map[string]bool{}, map[string]bool{}
	for _, line := range splitLines(raw) {
		var m cargoMessage
		if !strings.HasPrefix(line, "{") || json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		switch pkg, _ := packageOf(m.PackageID, m.ManifestPath); {
		case strings.HasPrefix(m.Message.Level, "error"):
			broken[pkg] = true
		case m.Reason == "compiler-artifact" && (m.Profile.Test || !tests) && validateBatchManifest(cwd, m) == nil:
			made[pkg] = true
		}
	}
	return made, broken
}

// The existing workspace runner still owns each cache key, target marker,
// step result and test verdict. Only the underlying Cargo invocation is
// shared. An unsuccessful batch proves nothing: retry each affected step
// in its own workspace so errors and successes stay attributable.
func (b *jointCargo) run(name, cmd, cwd string, env Env, logPath string, limit float64) (code int, seconds float64, late, handled, docs bool) {
	if b == nil || len(b.names) < 2 || !slices.Contains(b.names, name) {
		return
	}
	if slices.Contains(b.timedOut, name) {
		return 1, 0, true, true, false
	}
	if !b.ran {
		b.ran = true
		dir := filepath.Dir(logPath)
		log := filepath.Join(dir, "cohort-"+filepath.Base(logPath))
		names := b.names
		joint := strings.Replace(cmd, b.features.selection([]string{name})+" ", b.features.selection(names)+" ", 1)
		testing := strings.Contains(joint, " --no-run")
		if strings.HasPrefix(joint, "cargo build ") {
			joint += " --message-format=json --keep-going"
		}
		parent := filepath.Dir(env["CARGO_TARGET_DIR"])
		staging := ""
		if strings.HasPrefix(joint, "cargo build ") {
			var err error
			staging, err = os.MkdirTemp(parent, ".batch-")
			if err != nil {
				return
			}
			defer os.RemoveAll(staging)
			env = env.with("CARGO_TARGET_DIR", staging)
		}
		code, seconds, late = runLogged(joint, true, cwd, env, log, limit, strings.Fields(joint)...)
		if late {
			b.timedOut = names
			return code, seconds, true, true, false
		}
		if code != 0 && !stopping.Load() {
			remaining := cleanCohort(readText(log), names, b.graphs)
			if len(remaining) < 2 || len(remaining) == len(names) {
				return 0, seconds, false, false, false
			}
			joint = strings.Replace(joint, b.features.selection(names)+" ", b.features.selection(remaining)+" ", 1)
			names = remaining
			log = filepath.Join(dir, "retry-"+filepath.Base(logPath))
			var elapsed float64
			code, elapsed, late = runLogged(joint, true, cwd, env, log, limit-seconds, strings.Fields(joint)...)
			seconds += elapsed
		}
		if code != 0 || late {
			if late {
				b.timedOut = names
			}
			return code, seconds, late, late, false
		}
		b.logs = map[string]string{}
		if testing {
			var documented []string
			for _, pkg := range names {
				dest := filepath.Join(dir, "tests-"+pkg+".jsonl")
				if err := splitBatchTests(log, cwd, dest, pkg, b.graphs[pkg]); err != nil {
					continue
				}
				b.logs[pkg] = dest
				if enabled, _ := doctestSelection(dest, cwd, cargoTest{sel: []string{"--package", pkg}}); enabled {
					documented = append(documented, pkg)
				}
			}
			if len(documented) > 1 {
				docsCmd := "cargo test --doc --locked --release" + b.features.selection(documented)
				result, elapsed, timeout := runLogged(docsCmd, true, cwd, env, filepath.Join(dir, "cohort-doc.log"), limit-seconds, strings.Fields(docsCmd)...)
				seconds += elapsed
				if timeout {
					b.timedOut = documented
					return result, seconds, true, true, false
				}
				if result == 0 {
					b.docs = documented
				}
			}
		} else if staging != "" {
			b.logs = distributeBuild(log, cwd, staging, parent, names)
			b.counts = crateCount(readText(log))
		} else {
			for _, pkg := range names {
				b.logs[pkg] = log
			}
		}
	}
	if src := b.logs[name]; src != "" {
		ok, took := b.alone.allows(name, cwd, env, filepath.Dir(logPath), limit-seconds)
		if seconds += took; !ok {
			return 0, seconds, false, false, false
		}
		if strings.Contains(cmd, " --no-run") {
			if err := copyFile(src, logPath); err != nil {
				return 0, seconds, false, false, false
			}
		} else {
			if err := os.WriteFile(logPath, []byte("$ "+cmd+"\nshared Cargo log: "+src+"\n"+b.counts+"\n"), 0644); err != nil {
				return 0, seconds, false, false, false
			}
		}
		return 0, seconds, false, true, slices.Contains(b.docs, name)
	}
	return 0, seconds, false, false, false
}

func cleanCohort(raw string, names []string, graphs map[string]map[string]string) []string {
	failed := map[string]bool{}
	for _, line := range splitLines(raw) {
		var m cargoMessage
		if strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &m) == nil && m.Reason == "compiler-message" && strings.HasPrefix(m.Message.Level, "error") {
			pkg, _ := packageOf(m.PackageID, m.ManifestPath)
			failed[pkg] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		for key := range graphs[name] {
			_, id, ok := strings.Cut(key, ":")
			pkg, _, _ := strings.Cut(id, " v")
			if ok && failed[pkg] {
				return true
			}
		}
		return failed[name]
	})
}
