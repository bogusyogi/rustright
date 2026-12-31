package main

import (
	"gate/internal/discover"
	"path"
	"slices"
	"strings"
)

// Only Cargo's native locked package recipe can narrow a virtual root.
// Keep the original object id on uncertainty. Never change another input,
// a test verdict, a package key, the source tree or the preflight identity.
type rootInputs struct {
	fixed   map[string]any
	deps    map[string]any
	members map[string]map[string]bool
	opaque  []string
}

func (c *Config) rootFor(repo, sha string) *rootInputs {
	if !c.Parallel || c.repo != repo || c.sha != sha || !c.committed["Cargo.toml"] || !c.committed["Cargo.lock"] {
		return nil
	}
	c.rootOnce.Do(func() {
		entries, err := commitEntries(repo, sha, c.deadline)
		if err != nil {
			return
		}
		b := &blobReader{repo: repo, blobs: map[string]string{}, deadline: c.deadline}
		for file, e := range entries {
			if e[0] == "tree" {
				continue
			}
			if e[2] != "100644" && e[2] != "100755" {
				return
			}
			b.blobs[file] = e[1]
		}
		root := inspectRoot(c.committed, b.read)
		b.close()
		if b.err == nil {
			c.rootInputs = root
		}
	})
	return c.rootInputs
}

func inspectRoot(files map[string]bool, read func(string) string) *rootInputs {
	doc, err := discover.ParseTOML(read("Cargo.toml"))
	workspace, _ := doc["workspace"].(map[string]any)
	if err != nil || workspace["resolver"] != "3" || doc["package"] != nil || doc["project"] != nil {
		return nil
	}
	deps, ok := workspace["dependencies"].(map[string]any)
	if !ok && workspace["dependencies"] != nil {
		return nil
	}
	delete(workspace, "dependencies")
	// A path can change implicit membership even without inheritance.
	// Retain every non-registry source and unfamiliar declaration verbatim.
	fixed := map[string]any{}
	for name, v := range deps {
		if !registryDeclaration(v) {
			fixed[name] = v
		}
	}
	workspace["dependencies"] = fixed
	root := &rootInputs{fixed: doc, deps: deps, members: map[string]map[string]bool{}}
	for file := range files {
		if file == "Cargo.toml" {
			continue
		}
		switch {
		case path.Base(file) == "Cargo.toml":
			member, err := discover.ParseTOML(read(file))
			pkg, _ := member["package"].(map[string]any)
			lib, _ := member["lib"].(map[string]any)
			dir := path.Dir(file)
			if err != nil || pkg == nil || member["workspace"] != nil || pkg["build"] != nil || files[dir+"/build.rs"] || lib["proc-macro"] != nil || lib["proc_macro"] != nil {
				root.opaque = append(root.opaque, file)
				continue
			}
			names := map[string]bool{}
			inheritedNames(member, names)
			root.members[dir] = names
		case strings.HasSuffix(file, ".rs"):
			// A source can include a manifest verbatim, even through concat!.
			text := read(file)
			if path.Base(file) == "build.rs" || strings.Contains(text, "Cargo.toml") || strings.Contains(text, "include_str!") || strings.Contains(text, "include_bytes!") || strings.Contains(text, "include!") {
				root.opaque = append(root.opaque, file)
			}
		}
	}
	return root
}

func registryDeclaration(v any) bool {
	if s, ok := v.(string); ok {
		return s != ""
	}
	table, ok := v.(map[string]any)
	if !ok {
		return false
	}
	version, _ := table["version"].(string)
	if version == "" {
		return false
	}
	for key, val := range table {
		switch key {
		case "version", "package":
			if s, ok := val.(string); !ok || s == "" {
				return false
			}
		case "default-features":
			if _, ok := val.(bool); !ok {
				return false
			}
		case "features":
			a, ok := val.([]any)
			if !ok || slices.ContainsFunc(a, func(item any) bool { _, ok := item.(string); return !ok }) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// Traverse aliases as written, including target tables and build/dev edges.
func inheritedNames(v any, names map[string]bool) {
	switch item := v.(type) {
	case map[string]any:
		for name, child := range item {
			if t, ok := child.(map[string]any); ok && t["workspace"] == true {
				names[name] = true
			}
			inheritedNames(child, names)
		}
	case []any:
		for _, child := range item {
			inheritedNames(child, names)
		}
	}
}

func (root *rootInputs) memberKey(ws *Workspace) string {
	if root == nil || !slices.Contains(ws.Reads, "Cargo.toml") || usesPrivateInput(ws, root.opaque) {
		return ""
	}
	used := map[string]any{}
	own := false
	for _, read := range ws.Reads {
		dir := cleanOrDot(read)
		if dir == "." {
			return ""
		}
		names, ok := root.members[dir]
		if !ok {
			continue
		}
		own = own || dir == "crates/"+ws.ID
		for name := range names {
			used[name] = root.deps[name]
		}
	}
	if !own {
		return ""
	}
	return "cargo-root-v1:" + digestOf([]any{root.fixed, used})
}

func scopedRoot(ids [][2]string, key string) [][2]string {
	if key == "" {
		return ids
	}
	scoped := slices.Clone(ids)
	for i, pair := range scoped {
		if pair[0] == "Cargo.toml" && strings.HasPrefix(pair[1], "100644:") {
			scoped[i][1] = key
		}
	}
	return scoped
}
