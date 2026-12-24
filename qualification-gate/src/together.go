package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// together is one Cargo command for the crates of a build that are compiled alike: their build, their tests, or their doc tests. Compiled one by
// one, each crate chose the features of its libraries alone and Cargo made them again for each: 516 of the 700 minutes that 707 builds of one
// crate took (24 December 2026). Together the features add up, so a crate that compiles only beside another would pass; that is why a crate is
// in it only when its lint, which compiles it with its own features alone, is a step of its own. It answers only for a crate it has compiled
// without an error, and one with an error is judged by its own command. No lint reads a doc test: one that needs what another crate turns on passes.
type together struct {
	verb, flags string // before the crates, and after them and their features
	names       []string
	features    map[string]string // of a crate, as its own command names them
	reads       map[string][]string
	ran         bool
	edited      []string          // files that changed while it ran: what it made is of no one set of files, for any of its crates
	made        map[string]string // what Cargo said of each crate that is done
}

const docFlags = " --locked --release --doc"

// A feature of a dependency ("db/cipher") would be taken for one of the crates named, so a crate that has one is compiled alone.
var (
	ofOneCrate = regexp.MustCompile(`^(cargo (?:clippy|build|test)) -p ([\w-]+)(?: --features ([\w,-]+))?( --all-targets --no-deps --locked --release -- -D warnings| --locked --release| --locked --release --no-run --lib --bins --tests| --locked --release --doc)$`)
	crateFault = regexp.MustCompile("(?m)^error: (?:could not compile `([\\w-]+)`|failed to run custom build command for `([\\w-]+) v[^`]*`|doctest failed, to rerun pass `-p ([\\w-]+) --doc`)")
)

// compileTogether gives the jobs whose crates can be compiled by one command those commands to share: of one folder, setup and toolchain, and
// with nothing more to build than the crate.
func (r *stageRun) compileTogether(to string, selected []*Workspace, jobs []M) {
	alike := map[string]*together{}
	for i, ws := range selected {
		if len(ws.B) < 2 || len(ws.Build) != 1 || len(ws.Inputs)+len(ws.Package) > 0 {
			continue
		}
		lint, build := ofOneCrate.FindStringSubmatch(ws.B[0].Cmd), ofOneCrate.FindStringSubmatch(ws.Build[0].Cmd)
		if lint == nil || build == nil || lint[1] != "cargo clippy" || !strings.HasPrefix(lint[4], " --all-targets ") || !slices.Equal(lint[2:4], build[2:4]) {
			continue
		}
		plan, err := workspacePlan(r.repo, r.sha, r.cfg, ws, to, true)
		if err != nil {
			continue
		}
		var shared []*together
		for _, step := range plan {
			m := ofOneCrate.FindStringSubmatch(step.Cmd)
			if m == nil || !step.Run || !slices.Equal(lint[2:4], m[2:4]) || m[1] == "cargo clippy" || len(step.Outputs) > 0 || (m[1] == "cargo build") != (m[4] == " --locked --release") {
				continue
			}
			for _, flags := range either(strings.Contains(m[4], "--no-run"), []string{m[4], docFlags}, []string{m[4]}) { // the step that compiles the tests runs the doc tests too
				key := digestOf([]any{ws.Dir, ws.Setup, r.cfg.workspaceContext(ws), m[1], flags})
				if alike[key] == nil {
					alike[key] = &together{verb: m[1], flags: flags, features: map[string]string{}, reads: map[string][]string{}, made: map[string]string{}}
				}
				if l := alike[key]; !slices.Contains(l.names, m[2]) {
					l.names, l.features[m[2]], l.reads[m[2]], shared = append(l.names, m[2]), m[3], ws.Reads, append(shared, l)
				}
			}
		}
		jobs[i]["together"], jobs[i]["crate"] = shared, lint[2]
	}
}

// sharedWith is the command this step's crate is compiled by with others, nil when it is compiled alone.
func sharedWith(job M, cmd string) *together {
	m := ofOneCrate.FindStringSubmatch(cmd)
	shared, _ := job["together"].([]*together)
	for _, l := range shared {
		if m != nil && l.verb == m[1] && l.flags == m[4] && len(l.names) > 1 {
			return l
		}
	}
	return nil
}

// compiledWith is whether a command shared with others has already compiled this for the crate of the job.
func compiledWith(job M, verb string) bool {
	shared, _ := job["together"].([]*together)
	return slices.ContainsFunc(shared, func(l *together) bool {
		_, done := l.made[str(job, "crate")]
		return done && l.verb == verb && l.flags != docFlags
	})
}

// command compiles these crates, each with the features its own command names.
func (l *together) command(names []string) string {
	var features []string
	for _, name := range names {
		for _, feature := range strings.FieldsFunc(l.features[name], func(r rune) bool { return r == ',' }) {
			features = append(features, name+"/"+feature)
		}
	}
	return l.verb + " -p " + strings.Join(names, " -p ") + either(len(features) > 0, " --features "+strings.Join(features, ","), "") + l.flags +
		either(l.verb == "cargo test", " --no-fail-fast", " --keep-going") + either(l.flags == docFlags, "", " "+messageFormat)
}

// run compiles them all for the first crate that asks, and answers for each that is done. While some have errors it asks again for the others,
// for Cargo may not have reached them: first without the crates that have one, then without what reads those.
func (l *together) run(cmd, cwd string, env Env, logPath string, limit float64, differs func() ([]string, error)) (code int, seconds float64, timedOut, handled bool) {
	name := ofOneCrate.FindStringSubmatch(cmd)[2]
	first := !l.ran
	l.ran = true // also when it runs out of time: the crates after this one then run their own commands
	for names, round := l.names, 1; first && len(names) > 1; round++ {
		log := fmt.Sprintf("%s-together-%d.log", strings.TrimSuffix(logPath, ".log"), round)
		eprint(fmt.Sprintf("%d crates in one command, log %s", len(names), log))
		code, took, late := runLogged(l.command(names), true, cwd, env, log, limit-seconds)
		if seconds += took; late {
			_ = os.Rename(log, logPath)
			return code, seconds, true, true
		}
		text := readText(log)
		said := splitLines(text)
		if code == 0 && quitTests(text) == "" {
			l.done(names, said)
			break
		}
		broken, folders := map[string]bool{}, []string{}
		for _, line := range said {
			var m cargoMessage
			if json.Unmarshal([]byte(line), &m) == nil && strings.HasPrefix(m.Message.Level, "error") {
				crate, _ := packageOf(m.PackageID, m.ManifestPath)
				broken[crate] = true
				if dir, err := filepath.Rel(cwd, filepath.Dir(m.ManifestPath)); err == nil {
					folders = append(folders, filepath.ToSlash(dir))
				}
			} else if m := crateFault.FindStringSubmatch(line); m != nil {
				broken[m[1]+m[2]+m[3]] = true
			}
		}
		rest := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return broken[name] })
		if len(rest) == len(names) {
			rest = slices.DeleteFunc(rest, func(name string) bool {
				return slices.ContainsFunc(l.reads[name], func(read string) bool {
					return read == "." || slices.ContainsFunc(folders, func(dir string) bool { return read == dir || strings.HasPrefix(read, dir+"/") })
				})
			})
		}
		if len(rest) == len(names) {
			break
		}
		names = rest
	}
	if first {
		var err error
		if l.edited, err = differs(); err != nil {
			clear(l.made)
		}
	}
	said, done := l.made[name]
	if !done {
		return 0, seconds, false, false
	}
	_ = os.WriteFile(logPath, []byte("$ "+cmd+"\ncompiled with "+strings.Join(l.names, ", ")+"\n"+said), 0o644)
	return 0, seconds, false, true
}

// done keeps what Cargo said of each of these crates, as its own command would have. What it said of no crate, and of the libraries, goes to the
// first. A crate that makes a program or a library for other languages is not answered for: those lie in the outputs folder of the crate that asked.
func (l *together) done(names, said []string) {
	own, others := map[string]string{}, ""
	for _, line := range said {
		var m cargoMessage
		if json.Unmarshal([]byte(line), &m) != nil || m.Reason == "" {
			others += either(strings.HasPrefix(line, "$ "), "", line+"\n")
			continue
		}
		crate, _ := packageOf(m.PackageID, m.ManifestPath)
		own[crate] += line + "\n"
		if m.Reason == "compiler-artifact" && slices.ContainsFunc(m.Target.Kind, func(kind string) bool { return slices.Contains([]string{"bin", "cdylib", "dylib", "staticlib"}, kind) }) {
			names = slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == crate })
		}
	}
	for i, name := range names {
		l.made[name] = own[name] + either(i == 0, others, "")
	}
}
