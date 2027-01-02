package main

import (
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gate/internal/discover"
)

// Local lock rows have no registry source. Bind them to a manifest under
// this lock or an actual path edge, never a similarly named registry crate.
type localCargo struct {
	manifests map[string]map[string]any
	locks     map[string]string
}

func (c *localCargo) add(file, text string) {
	if path.Base(file) == "Cargo.lock" {
		c.locks[file] = text
	} else if doc, err := discover.ParseTOML(text); err == nil {
		c.manifests[file] = doc
	}
}

func (c *localCargo) drift() (rows []M) {
	owners := map[string][]string{}
	for file := range c.manifests {
		for dir := path.Dir(file); ; dir = path.Dir(dir) {
			lock := path.Join(dir, "Cargo.lock")
			if _, ok := c.locks[lock]; ok {
				root := path.Join(dir, "Cargo.toml")
				ws, _ := c.manifests[root]["workspace"].(map[string]any)
				matches := func(key string) bool {
					patterns, _ := ws[key].([]any)
					rel := strings.TrimPrefix(path.Dir(file), dir+"/")
					for _, value := range patterns {
						pattern, _ := value.(string)
						if ok, _ := path.Match(path.Clean(pattern), rel); ok {
							return true
						}
					}
					return false
				}
				if file == root || matches("members") && !matches("exclude") {
					owners[lock] = append(owners[lock], file)
				}
				break
			}
			if dir == "." {
				break
			}
		}
	}
	for _, lock := range slices.Sorted(maps.Keys(c.locks)) {
		root := path.Join(path.Dir(lock), "Cargo.toml")
		if c.manifests[root] == nil {
			continue
		}
		seen := map[string]bool{}
		versions := map[string]string{}
		manifests := map[string]map[string]any{}
		var visit func(string)
		visit = func(file string) {
			if seen[file] {
				return
			}
			seen[file] = true
			doc := c.manifests[file]
			pkg, _ := doc["package"].(map[string]any)
			name, _ := pkg["name"].(string)
			version, _ := pkg["version"].(string)
			if spec, ok := pkg["version"].(map[string]any); ok && spec["workspace"] == true {
				for dir := path.Dir(file); ; dir = path.Dir(dir) {
					ws, _ := c.manifests[path.Join(dir, "Cargo.toml")]["workspace"].(map[string]any)
					if ws != nil {
						defaults, _ := ws["package"].(map[string]any)
						version, _ = defaults["version"].(string)
						break
					}
					if dir == "." {
						break
					}
				}
			}
			if name != "" {
				if prev, ok := versions[name]; ok && prev != version {
					version = ""
				}
				versions[name] = version
				manifests[name] = doc
			}
			var edges func(map[string]any)
			edges = func(table map[string]any) {
				for _, kind := range []string{"dependencies", "build-dependencies", "dev-dependencies"} {
					deps, _ := table[kind].(map[string]any)
					for _, spec := range deps {
						dep, _ := spec.(map[string]any)
						if rel, ok := dep["path"].(string); ok && !path.IsAbs(rel) && !strings.ContainsAny(rel, "\\:") {
							visit(path.Join(path.Dir(file), rel, "Cargo.toml"))
						}
					}
				}
				if ws, ok := table["workspace"].(map[string]any); ok {
					edges(ws)
				}
				targets, _ := table["target"].(map[string]any)
				for _, target := range targets {
					if t, ok := target.(map[string]any); ok {
						edges(t)
					}
				}
			}
			edges(doc)
		}
		for _, file := range owners[lock] {
			visit(file)
		}
		for _, block := range strings.Split(normalLF(c.locks[lock]), "[[package]]\n")[1:] {
			header, _, _ := strings.Cut(block, "dependencies =")
			if strings.Contains(header, "source =") || strings.Contains(header, "checksum =") {
				continue
			}
			var name, old string
			for line := range strings.SplitSeq(header, "\n") {
				if m := cargoLine.FindStringSubmatch(line); m != nil {
					switch m[1] {
					case "name":
						name = m[2]
					case "version":
						old = m[2]
					}
				}
			}
			if v := versions[name]; v != "" && (v != old || missingEdge(manifests[name], block)) && wholeVer.MatchString(v) && wholeVer.MatchString(old) {
				rows = append(rows, M{"kind": "local", "lock": lock, "name": name, "locked": old, "latest": v, "status": "local-drift", "direct": true})
			}
		}
	}
	return rows
}

// Hash paths and dependency identities. Never copy manifest text or URLs.
func (u *pinPlan) recordRefresh(changed []string) {
	if history == nil {
		return
	}
	for i, file := range changed {
		d := M{"input_kind": "dependency_file", "path_id": digestOf(file), "ordinal": i, "input_count": len(changed), "status": "refreshed", "reason": "dependency_refresh", "result_sha256": sha256Hex([]byte(u.after[file]))}
		if reason := repairReason(file); reason != "" {
			d["reason"] = reason
			d["input_kind"] = "mechanical_file"
		}
		if u.files[file] {
			d["input_sha256"] = sha256Hex([]byte(u.before[file]))
		}
		history.emit("gate.input.observed", time.Now(), d, "")
	}
	for _, age := range objs(u.run.pins["age_updates"]) {
		history.emit("gate.input.observed", time.Now(), M{"input_kind": "dependency_change", "reason": "release_age", "role": "npm", "path_id": digestOf(age["file"]), "input_sha256": digestOf(age["name"]), "status": "refreshed", "step": age["version"]}, "")
	}
	recordPinRows(u.run, "refreshed")
}

func recordPinRows(r *stageRun, verdict string) {
	for _, row := range objs(r.pins["pins"]) {
		if row["status"] == "current" {
			continue
		}
		d := M{"input_kind": either(verdict == "refreshed", "dependency_change", "dependency_conflict"), "reason": row["status"], "role": row["kind"], "path_id": digestOf(row["lock"]), "input_sha256": digestOf(row["name"]), "status": verdict}
		for k, v := range map[string]string{"basis": "locked", "step": "latest"} {
			if value := str(row, v); wholeVer.MatchString(value) && len(value) < 64 {
				d[k] = value
			}
		}
		history.emit("gate.input.observed", time.Now(), d, "")
	}
}

// Match G08: only unconditional normal/build edges, including target tables.
// Cargo resolves optional features and dev dependencies, never infer them here.
func missingEdge(doc map[string]any, block string) bool {
	listed := map[string]bool{}
	for line := range strings.SplitSeq(block, "\n") {
		if m := cargoNeed.FindStringSubmatch(line); m != nil {
			listed[m[1]] = true
		}
	}
	tabs := []map[string]any{doc}
	targets, _ := doc["target"].(map[string]any)
	for _, t := range targets {
		table, _ := t.(map[string]any)
		tabs = append(tabs, table)
	}
	for _, t := range tabs {
		for _, kind := range []string{"dependencies", "build-dependencies"} {
			deps, _ := t[kind].(map[string]any)
			for key, v := range deps {
				spec, _ := v.(map[string]any)
				if spec["optional"] == true || spec["workspace"] == true {
					continue
				}
				if n, ok := spec["package"].(string); ok {
					key = n
				}
				if !listed[key] {
					return true
				}
			}
		}
	}
	return false
}

// A lock hit does not imply a local archive hit. Only use a missing cache
// entry as evidence to request Gate's existing locked fetch, never to repin.
func (r *stageRun) fetchMissing(selected []*Workspace) error {
	root := os.Getenv("CARGO_HOME")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		root = filepath.Join(home, ".cargo")
	}
	root = filepath.Join(root, "registry/cache/index.crates.io-1949cf8c6b5b557f")
	if !filepath.IsAbs(root) {
		return nil
	}
	deadline := now() + 120
	seen := map[string]bool{}
	probed := map[string]string{}
	for _, ws := range selected {
		if ws.Kind != "" && ws.Kind != "cargo" {
			continue
		}
		lock, _ := lockOf(r.repo, r.sha, "fetch", ws, deadline, probed)
		if lock == "" || seen[lock] || !r.cfg.committed[lock] {
			continue
		}
		seen[lock] = true
		raw, err := gitRunUntil(r.repo, nil, "", deadline, "show", r.sha+":"+lock)
		if err != nil {
			return err
		}
		for block := range strings.SplitSeq(normalLF(raw), "[[package]]\n") {
			header, _, _ := strings.Cut(block, "dependencies =")
			if !strings.Contains(header, `source = "registry+https://github.com/rust-lang/crates.io-index"`) {
				continue
			}
			var name, v string
			for line := range strings.SplitSeq(header, "\n") {
				if m := cargoLine.FindStringSubmatch(line); m != nil {
					if m[1] == "name" {
						name = m[2]
					} else if m[1] == "version" {
						v = m[2]
					}
				}
			}
			if !externalName.MatchString(name) || strings.Contains(name, "/") || !wholeVer.MatchString(v) {
				continue
			}
			if _, err = os.Stat(filepath.Join(root, name+"-"+v+".crate")); !os.IsNotExist(err) {
				continue
			}
			if why := folderProblem(r.repo, r.sha); why != "" {
				return fmt.Errorf("%s", why)
			}
			start := time.Now()
			env := stepEnv(r.cfg.Env).with("GATE_HOME", home(), "GATE_COMMIT", r.sha, "GATE_LANE", "fetch", "RUSTC_WRAPPER", "", "CARGO_TERM_COLOR", "never")
			row, code := fetchWorkspace(r.repo, r.sha, r.rkey, newID(), ws, env, deadline, lock)
			history.interval("dependency_fetch", "cargo", start, time.Now(), M{"status": row["status"], "reason": "missing_archive", "path_id": digestOf(lock), "input_sha256": digestOf(name)})
			if code != exitOK {
				return fmt.Errorf("locked fetch failed for %s (%s %s), see %s", lock, name, v, str(row, "log"))
			}
			break
		}
	}
	return nil
}
