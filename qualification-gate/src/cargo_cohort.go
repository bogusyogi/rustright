package main

import (
	"cmp"
	"encoding/json"
	"gate/internal/discover"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
)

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
		depth, err := strconv.Atoi(line[:digits])
		if err != nil {
			return nil
		}
		id, features, ok := strings.Cut(strings.TrimSuffix(line[digits:], " (*)"), "|")
		if !ok || !strings.Contains(id, " v") {
			return nil
		}
		if depth == 1 { // the package's own manifest names it
			out[either(strings.Contains(mode, "dev"), "direct,dev:", "direct:")+id] = ""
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
	home, done := readingHome(env["CARGO_HOME"], dir)
	defer done()
	env = env.with("CARGO_HOME", home)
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

// readingHome is a Cargo home of its own over the machine's registry, for questions that download nothing. Cargo holds one lock per
// home while it resolves: 76 questions for 19 crates stood in that line for five minutes on the Dell, two seconds of work each, and
// behind every other build's (rustright#129). No credentials go along. Where it cannot be made, the machine's own home answers.
func readingHome(home, dir string) (string, func()) {
	if home == "" || !filepath.IsAbs(dir) {
		return home, func() {}
	}
	own, err := os.MkdirTemp(dir, "cargo-home-")
	if err != nil {
		return home, func() {}
	}
	var links []string
	done := func() {
		for _, link := range links { // the link alone, before anything is removed with what it holds
			if os.Remove(link) != nil {
				return
			}
		}
		_ = os.RemoveAll(own)
	}
	for _, name := range []string{"registry", "git"} {
		target, link := filepath.Join(home, name), filepath.Join(own, name)
		if at, err := os.Stat(target); err != nil || !at.IsDir() {
			continue
		}
		if runtime.GOOS == "windows" { // a junction: a symbolic link needs a right this account may not have
			err = exec.Command("cmd", "/d", "/c", "mklink", "/J", link, target).Run()
		} else {
			err = os.Symlink(target, link)
		}
		if err != nil {
			done()
			return home, func() {}
		}
		links = append(links, link)
	}
	for _, name := range []string{"config.toml", "config"} {
		if raw, err := os.ReadFile(filepath.Join(home, name)); err == nil && os.WriteFile(filepath.Join(own, name), raw, 0600) != nil {
			done()
			return home, func() {}
		}
	}
	return own, done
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
	key := digestOf([]any{"cargo-tree/6", r.rkey, graphInputs, r.repo, context, f.selection(names), env["CARGO_BUILD_TARGET"], env["CARGO_HOME"]})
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
		slots := make(chan struct{}, max(8, budgetNow())) // questions, not compiles
		asked := make([]map[string]string, len(selected))
		for _, i := range members {
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				trees[i] = r.resolveCohort(features, env, []string{selected[i].ID}, p("jobs", str(jobs[i], "id")), deadline, key, graphInputs)
				asked[i] = askedTree(trees[i], selected[i].ID, env["CARGO_HOME"])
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
				hides, own, any := jointDiffers(asked[ids[name]], joint, name)
				for list, on := range map[*[]int]bool{&libraries: hides, &testers: any, &widened: own && switchedOff(trees[ids[name]], joint, name)} {
					if on {
						*list = append(*list, ids[name])
					}
				}
				jobs[ids[name]]["exact"] = !any
			}
			alike := func(members []int, asked []map[string]string) (groups [][]string) {
				packed := packAsked(members, selected, asked, trees)
				answers := make([]map[string]string, len(packed))
				for i, names := range packed {
					slots <- struct{}{}
					wg.Go(func() {
						defer func() { <-slots }()
						answers[i] = r.resolveCohort(features, env, names, p("jobs", str(lead, "id")), deadline, key, graphInputs)
					})
				}
				wg.Wait()
				for i, names := range packed {
					both := answers[i]
					if slices.ContainsFunc(names, func(name string) bool { _, _, any := jointDiffers(asked[ids[name]], both, name); return any }) || len(both) == 0 {
						for _, name := range names { // together they still hide something: each by itself
							groups = append(groups, []string{name})
						}
						continue
					}
					groups = append(groups, names)
				}
				return groups
			}
			// The library is asked with what production code asks for, the tests with that and what tests ask for.
			library := &aloneCheck{features: features, target: "--lib", groups: alike(libraries, productionTrees(asked)), passed: map[string]bool{}, failed: map[string]string{}}
			testing := &aloneCheck{features: features, target: "--tests", groups: alike(testers, asked), passed: map[string]bool{}, failed: map[string]string{}}
			scope, steps := digestOf(names), map[string]*jointCargo{}
			share := func(steps map[string]*jointCargo, name, cmd string, guard *aloneCheck) *jointCargo {
				if steps[cmd] == nil {
					steps[cmd] = &jointCargo{features: features, graphs: map[string]map[string]string{}, alone: guard}
				}
				steps[cmd].graphs[name] = trees[ids[name]]
				steps[cmd].names = append(steps[cmd].names, name)
				return steps[cmd]
			}
			// A crate that leaves out code of its own when a feature is on, which another crate turns on here, could lose a test: its tests
			// are compiled with those that agree with it.
			apart := map[string]map[string]*jointCargo{}
			for _, names := range packAsked(widened, selected, asked, trees) {
				tests := map[string]*jointCargo{}
				for _, name := range names {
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

// askedTree keeps the crate itself, the libraries its own manifest names and what those hand on (pub use). Rust lets a crate name no
// other library, so only these can hide a feature it never asked for. The libraries behind them differed for nearly every one of 18
// crates (zeroize, std, alloc), and checking each such crate alone took 180 s of a build's ten minutes (rustright#129).
func askedTree(tree map[string]string, name, cargoHome string) map[string]string {
	ids, direct, tests := map[string][]string{}, map[string]bool{}, map[string]bool{}
	for key := range tree {
		mode, id, _ := strings.Cut(key, ":")
		crate, _, _ := strings.Cut(id, " v")
		if crate = strings.ReplaceAll(crate, "-", "_"); !slices.Contains(ids[crate], id) {
			ids[crate] = append(ids[crate], id)
		}
		direct[id], tests[id] = direct[id] || mode == "direct", tests[id] || mode == "direct,dev"
	}
	for _, named := range []map[string]bool{direct, tests} {
		roots := maps.Clone(named)
		for again := true; again; {
			again = false
			for id, on := range maps.Clone(named) {
				if !on {
					continue
				}
				handed, known := handedOn(id, cargoHome, roots[id])
				if !known {
					return tree
				}
				for _, crate := range handed {
					for _, other := range ids[crate] {
						again = again || !named[other]
						named[other] = true
					}
				}
			}
		}
	}
	out := map[string]string{}
	for key, features := range tree {
		mode, id, _ := strings.Cut(key, ":")
		if !strings.HasPrefix(mode, "direct") && (strings.HasPrefix(id, name+" v") || direct[id] || tests[id] && strings.Contains(mode, "dev")) {
			out[key] = features
		}
	}
	return out
}

var (
	// A type can escape through a return, public field or associated type
	// without a pub use. Ignore function bodies. Include imported aliases.
	exposedType = regexp.MustCompile(`(?:\bpub\s+|->|\btype\s+\w+\s*=|\bimpl\s+)[^;{}]+`)
	useOf       = regexp.MustCompile(`\b(pub\s+)?(?:use|extern\s+crate)\s+([^;]+);`)
	rustWord    = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
	handedOnBy  sync.Map
)

// handedOn names what a library gives its users of others, from its source; known is false when that is not on this machine. A name
// may stand for a renamed dependency (package = "...") or for what a private use brought in.
func handedOn(id, cargoHome string, signatures bool) (crates []string, known bool) {
	if strings.HasSuffix(id, " (proc-macro)") {
		return nil, true // its users get macros alone
	}
	// Only roots contribute signatures. Re-exports remain transitive.
	key := struct {
		id, home   string
		signatures bool
	}{id, cargoHome, signatures}
	if kept, ok := handedOnBy.Load(key); ok {
		return kept.([]string), true
	}
	name, version, _ := strings.Cut(id, " v")
	dirs := []string{}
	if version, dir, local := strings.Cut(version, " ("); local {
		dirs = append(dirs, strings.TrimSuffix(dir, ")"))
	} else {
		dirs, _ = filepath.Glob(filepath.Join(cargoHome, "registry", "src", "*", name+"-"+version))
	}
	if len(dirs) == 0 || !filepath.IsAbs(dirs[0]) {
		return nil, false
	}
	renamed, ok := renamedDependencies(dirs[0])
	public, private := map[string]bool{}, [][]string{}
	if !ok || rustText(dirs[0], func(text string) {
		if signatures {
			for _, item := range exposedType.FindAllString(text, -1) {
				for _, word := range rustWord.FindAllString(item, -1) {
					public[word] = true
				}
			}
		}
		for _, m := range useOf.FindAllStringSubmatch(text, -1) {
			words := rustWord.FindAllString(m[2], -1)
			switch {
			case len(words) == 0:
			case m[1] == "":
				private = append(private, words)
			case strings.HasPrefix(strings.TrimLeft(m[2], ": "), "{"):
				for _, word := range words {
					public[word] = true
				}
			default:
				public[words[0]] = true
			}
		}
	}) != nil {
		return nil, false
	}
	for _, words := range private {
		if slices.ContainsFunc(words[1:], func(word string) bool { return public[word] }) {
			public[words[0]] = true
		}
	}
	for word := range public {
		crates = append(crates, cmp.Or(renamed[word], word))
	}
	handedOnBy.Store(key, crates)
	return crates, true
}

// renamedDependencies reads which library a dependency's own name stands for, also where the workspace names it.
func renamedDependencies(dir string) (map[string]string, bool) {
	renamed := map[string]string{}
	var read func(table map[string]any)
	read = func(table map[string]any) {
		for key, value := range table {
			inner, _ := value.(map[string]any)
			if strings.HasSuffix(key, "dependencies") {
				for name, spec := range inner {
					if spec, _ := spec.(map[string]any); spec["package"] != nil {
						renamed[strings.ReplaceAll(name, "-", "_")] = strings.ReplaceAll(str(spec, "package"), "-", "_")
					}
				}
			} else if key == "target" || key == "workspace" || strings.HasPrefix(key, "cfg(") || strings.Count(key, "-") > 1 {
				read(inner)
			}
		}
	}
	for at, own := dir, true; ; at, own = filepath.Dir(at), false {
		if raw, err := os.ReadFile(filepath.Join(at, "Cargo.toml")); err == nil {
			doc, err := discover.ParseTOML(string(raw))
			if err != nil {
				return nil, false
			}
			_, root := doc["workspace"]
			if own || root {
				read(doc)
			}
			if root {
				return renamed, true
			}
		} else if own {
			return nil, false
		}
		if at == filepath.Dir(at) || strings.Contains(filepath.ToSlash(dir), "/registry/src/") {
			return renamed, true
		}
	}
}

func rustText(dir string, read func(string)) error {
	return filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == "target" || d.Name() == ".git") {
			return filepath.SkipDir
		}
		if d.IsDir() || filepath.Ext(path) != ".rs" {
			return nil
		}
		raw, err := os.ReadFile(path)
		read(string(raw))
		return err
	})
}

// packAsked groups the crates in which none gives another's asked libraries other features.
func packAsked(members []int, selected []*Workspace, asked, trees []map[string]string) (groups [][]string) {
	var held [][]int
	agree := func(a, b int) bool { return !differs(asked[a], trees[b]) && !differs(asked[b], trees[a]) }
	for _, i := range members {
		at := slices.IndexFunc(held, func(group []int) bool { return !slices.ContainsFunc(group, func(j int) bool { return !agree(i, j) }) })
		if at < 0 {
			held, groups, at = append(held, nil), append(groups, nil), len(held)
		}
		held[at], groups[at] = append(held[at], i), append(groups[at], selected[i].ID)
	}
	return groups
}

func differs(asked, tree map[string]string) bool {
	for key, features := range asked {
		if other, ok := tree[key]; ok && other != features {
			return true
		}
	}
	return false
}

// switchedOff: does the crate have code that a feature it gains in the joint build leaves out? A feature that only adds loses no test.
func switchedOff(alone, joint map[string]string, name string) bool {
	split := func(s string) []string {
		return strings.FieldsFunc(s, func(c rune) bool { return c == ',' || c == '|' })
	}
	for key, features := range alone {
		_, id, _ := strings.Cut(key, ":")
		_, dir, ok := strings.Cut(id, " (")
		if !strings.HasPrefix(id, name+" v") || joint[key] == features {
			continue
		}
		dir, _, _ = strings.Cut(dir, ")")
		had := split(features)
		gained := slices.DeleteFunc(split(joint[key]), func(f string) bool { return slices.Contains(had, f) })
		if !ok || featureLeavesOut(dir, gained) {
			return true
		}
	}
	return false
}

var leavesOut = regexp.MustCompile(`(?:\bnot|\bcfg!|\bcfg_attr)\s*\([^\]{};]*`)

func featureLeavesOut(dir string, gained []string) (found bool) {
	err := rustText(dir, func(text string) {
		for _, part := range leavesOut.FindAllString(text, -1) {
			found = found || slices.ContainsFunc(gained, func(f string) bool { return strings.Contains(part, `"`+f+`"`) })
		}
	})
	return found || err != nil // what cannot be read is not known to lose nothing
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
// library or tests. A failure already has the diagnostic for that feature selection (L349).
type aloneCheck struct {
	features cargoFeatures
	target   string
	groups   [][]string
	ran      bool
	passed   map[string]bool
	failed   map[string]string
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
			a.passed[one] = code == 0 || len(broken) > 0 && made[one] && !broken[one]
			if !a.passed[one] {
				a.failed[one] = log
			}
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
			if log := b.alone.failed[name]; log != "" {
				_ = os.WriteFile(logPath, []byte("failed feature verification in "+log+"\n"+readText(log)), 0o644)
				return 101, seconds, false, true, false
			}
			return 124, seconds, true, true, false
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
