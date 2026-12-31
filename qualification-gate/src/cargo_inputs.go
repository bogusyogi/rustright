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
	members map[string]bool
	edges   map[string][]string
	opaque  []string
}

func (c *Config) rootFor(repo, sha string) (*rootInputs, error) {
	if !c.Parallel || c.repo != repo || c.sha != sha || !c.committed["Cargo.toml"] || !c.committed["Cargo.lock"] {
		return nil, nil
	}
	c.rootOnce.Do(func() {
		entries, err := commitEntries(repo, sha, c.deadline)
		if err != nil {
			c.rootErr = err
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
		c.rootErr = b.err
		if b.err == nil {
			c.rootInputs = root
		}
	})
	return c.rootInputs, c.rootErr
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
	root := &rootInputs{fixed: doc, deps: deps, members: map[string]bool{}, edges: map[string][]string{}}
	for file := range files {
		if file == "Cargo.toml" {
			continue
		}
		if path.Base(file) == "Cargo.toml" {
			member, err := discover.ParseTOML(read(file))
			pkg, _ := member["package"].(map[string]any)
			lib, _ := member["lib"].(map[string]any)
			dir := path.Dir(file)
			if err != nil || pkg == nil || member["workspace"] != nil || pkg["build"] != nil || files[dir+"/build.rs"] || lib["proc-macro"] != nil || lib["proc_macro"] != nil || lib["crate-type"] != nil || lib["crate_type"] != nil {
				root.opaque = append(root.opaque, file)
				continue
			}
			if !root.localSources(dir, member) {
				root.opaque = append(root.opaque, file)
				continue
			}
			root.members[dir] = true
		}
	}
	// Never scan source blobs of a package already excluded by its manifest.
	for file := range files {
		if strings.HasSuffix(file, ".rs") {
			dir := path.Dir(file)
			for dir != "." && dir != "/" && !files[dir+"/Cargo.toml"] {
				dir = path.Dir(dir)
			}
			if dir != "." && !root.members[dir] {
				// Another member can point directly at this source without
				// reading the excluded package's own manifest.
				root.opaque = append(root.opaque, file)
				continue
			}
			// A source can include a manifest verbatim, even through concat!.
			text := read(file)
			if path.Base(file) == "build.rs" || strings.Contains(text, "Cargo.toml") || strings.Contains(text, "include") || strings.Contains(text, "RustEmbed") || strings.Contains(text, "#[path") {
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

// An external dependency may execute an uninspected build script or
// procedural macro. Until a verified graph rules that out, require an
// entirely local closure, including target, dev and build dependencies.
func (root *rootInputs) localSources(dir string, table map[string]any) bool {
	for key, val := range table {
		section, ok := val.(map[string]any)
		switch strings.ReplaceAll(key, "_", "-") {
		case "dependencies", "dev-dependencies", "build-dependencies":
			if !ok {
				return false
			}
			for alias, raw := range section {
				decl, _ := raw.(map[string]any)
				base := dir
				if decl["workspace"] == true {
					decl, _ = root.deps[alias].(map[string]any)
					base = "."
				}
				ref, _ := decl["path"].(string)
				if ref == "" || strings.ContainsAny(ref, `\:`) || path.IsAbs(ref) || decl["git"] != nil || decl["registry"] != nil {
					return false
				}
				root.edges[dir] = append(root.edges[dir], path.Join(base, ref))
			}
		case "target":
			if !ok {
				return false
			}
			for _, sub := range section {
				t, ok := sub.(map[string]any)
				if !ok || !root.localSources(dir, t) {
					return false
				}
			}
		}
	}
	return true
}

func (root *rootInputs) memberKey(ws *Workspace) string {
	if root == nil || !root.members["crates/"+ws.ID] || !slices.Contains(ws.Reads, "Cargo.toml") || usesPrivateInput(ws, root.opaque) {
		return ""
	}
	own := false
	for _, read := range ws.Reads {
		dir := cleanOrDot(read)
		if dir == "." {
			return ""
		}
		_, ok := root.members[dir]
		if !ok {
			for member := range root.members {
				if strings.HasPrefix(member, dir+"/") {
					return ""
				}
			}
			continue
		}
		for _, child := range root.edges[dir] {
			if _, found := root.members[child]; !found || !slices.Contains(ws.Reads, child) {
				return ""
			}
		}
		own = own || dir == "crates/"+ws.ID
	}
	if !own {
		return ""
	}
	return "cargo-root-v1:" + digestOf(root.fixed)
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
