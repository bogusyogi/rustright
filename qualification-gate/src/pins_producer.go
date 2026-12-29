package main

import (
	"encoding/json"
	"path"
	"strings"

	"gate/internal/discover"
)

// A producer may build its own workspace members or deliberately exercise
// published artifacts. Require both the repository identity and evidence of
// the particular edge. Names alone never establish ownership.
func producerPins(repo string, files map[string]bool, read func(string) string) func(pin) string {
	none := func(pin) string { return "" }
	origin, err := gitLine(repo, "remote", "get-url", "origin")
	slug := githubSlug.FindStringSubmatch(origin)
	if err != nil || len(slug) != 2 || !(strings.EqualFold(slug[1], "bogusyogi/rightkit") || strings.EqualFold(slug[1], "Orthic-Labs/rightkit")) ||
		!files["package.json"] || !files["Cargo.toml"] || !files["pnpm-workspace.yaml"] {
		return none
	}
	var root struct {
		Name    string
		Private bool
	}
	cargoRoot, err := discover.ParseTOML(read("Cargo.toml"))
	if json.Unmarshal([]byte(read("package.json")), &root) != nil || root.Name != "rightkit-shared" || !root.Private || err != nil {
		return none
	}
	if _, ok := cargoRoot["workspace"].(map[string]any); !ok {
		return none
	}
	workspace, _ := cargoRoot["workspace"].(map[string]any)
	cargoMember := func(file string) bool {
		if file == "Cargo.toml" {
			return true
		}
		dir := path.Dir(file)
		matches := func(key string) bool {
			patterns, _ := workspace[key].([]any)
			for _, raw := range patterns {
				pattern, ok := raw.(string)
				if !ok || strings.Contains(pattern, "**") {
					continue
				}
				if match, _ := path.Match(pattern, dir); match {
					return true
				}
			}
			return false
		}
		if patterns, ok := workspace["exclude"].([]any); ok {
			for _, raw := range patterns {
				pattern, ok := raw.(string)
				if !ok || strings.Contains(pattern, "**") {
					return false
				}
				if _, err := path.Match(pattern, dir); err != nil {
					return false
				}
			}
		}
		return matches("members") && !matches("exclude")
	}
	proofs := map[pin]string{}
	add := func(p pin, why string) { proofs[p] = why }
	// All source paths are Git paths. Reject absolute paths, Windows paths,
	// and attempts to leave the repository before looking up a target.
	target := func(owner, relative, leaf string) string {
		if relative == "" || path.IsAbs(relative) || strings.ContainsAny(relative, `\:`) {
			return ""
		}
		p := path.Clean(path.Join(path.Dir(owner), relative, leaf))
		if p == ".." || strings.HasPrefix(p, "../") || !files[p] {
			return ""
		}
		return p
	}
	cargoDocs := map[string]map[string]any{"Cargo.toml": cargoRoot}
	for file, tracked := range files {
		if !tracked || path.Base(file) != "Cargo.toml" || file == "Cargo.toml" {
			continue
		}
		if doc, err := discover.ParseTOML(read(file)); err == nil {
			cargoDocs[file] = doc
		}
	}
	cargoName := func(file string) string {
		pkg, _ := cargoDocs[file]["package"].(map[string]any)
		name, _ := pkg["name"].(string)
		return name
	}
	for file, doc := range cargoDocs {
		if !cargoMember(file) || file != "Cargo.toml" && cargoName(file) == "" {
			continue
		}
		decls, err := cargoRequirements(file, read(file))
		if err != nil {
			continue
		}
		for _, decl := range decls {
			if decl.source != "path dependency" || len(decl.path) < 2 {
				continue
			}
			var value any = doc
			for _, key := range decl.path[:len(decl.path)-1] {
				table, _ := value.(map[string]any)
				value = table[key]
			}
			table, _ := value.(map[string]any)
			relative, _ := table["path"].(string)
			if _, git := table["git"]; git {
				continue
			}
			if dest := target(file, relative, "Cargo.toml"); dest != "" && cargoMember(dest) && cargoName(dest) == decl.name {
				add(decl.pin, "RightKit workspace path source")
			}
		}
	}
	// A small number of producer fixtures deliberately consume a published
	// release to test its ABI, packaging or bootstrap. Verify both identities
	// and the actual declaration before recognizing each one.
	const native = "swift/RightKitSwift/native/Cargo.toml"
	if cargoName(native) == "rightkit-engine-native" {
		pins := cargoDeclarations(native, read(native))
		for _, p := range pins {
			if p.name == "rightkit-job-queue" && p.version == "0.3.2" && p.source == "" &&
				cargoName("crates/rightkit-job-queue/Cargo.toml") == p.name {
				add(p, "RightKit Swift C ABI bootstrap")
				// HostFactory and the generated C header share this daemon ABI.
				for _, dep := range pins {
					if dep.name == "rightkit-daemon" && dep.version == "0.2" && dep.source == "non-exact Cargo requirement" && cargoName("crates/rightkit-daemon/Cargo.toml") == dep.name {
						add(dep, "RightKit Swift C ABI bootstrap")
					}
				}
			}
		}
	}
	const flight = "right-testflight/go.mod"
	const upload = "github.com/bogusyogi/rightkit/r2-upload"
	module := func(file string) string {
		if !files[file] {
			return ""
		}
		for line := range strings.SplitSeq(read(file), "\n") {
			words, _, err := goModLine(line)
			if err == nil && len(words) == 2 && words[0].value == "module" {
				return words[1].value
			}
		}
		return ""
	}
	if module(flight) == "github.com/bogusyogi/rightkit/right-testflight" && module("r2-upload/go.mod") == upload {
		for _, p := range goModPins(flight, read(flight)) {
			if p.name == upload && p.direct && p.source == "" {
				add(p, "RightKit testflight bootstrap")
			}
		}
	}
	swiftIdentity := func(file string) bool {
		if !files[file] {
			return false
		}
		t, ok := swiftTokens(read(file))
		if !ok {
			return false
		}
		for i := 0; i+5 < len(t); i++ {
			if t[i].text == "Package" && t[i+1].text == "(" && t[i+2].text == "name" && t[i+3].text == ":" {
				name, ok := swiftLiteral(t[i+4])
				return ok && name == "RightKitSwift"
			}
		}
		return false
	}
	const template = "swift/ios-app-template/project.yml"
	if files[template] && swiftIdentity("Package.swift") {
		for _, p := range swiftDeclarations(template, read(template)) {
			if source, ok := swiftSource(p.source); ok && p.source == source && p.version != "" {
				add(p, "RightKit published Swift template")
			}
		}
	}
	const spike = "swift/scraperight-ios-spike/project.yml"
	if files[spike] && swiftIdentity("swift/RightKitSwift/Package.swift") {
		// Check the actual package mapping rather than trusting the filename.
		inPackages, inRightKit := false, false
		for line := range strings.SplitSeq(read(spike), "\n") {
			trim := strings.TrimSpace(line)
			if trim == "" || strings.HasPrefix(trim, "#") {
				continue
			}
			indent := len(line) - len(strings.TrimLeft(line, " "))
			key, val, _, ok := npmYAMLPair(trim)
			if !ok {
				continue
			}
			switch {
			case indent == 0:
				inPackages, inRightKit = key == "packages", false
			case inPackages && indent == 2:
				inRightKit = key == "RightKitSwift" && val == ""
			case inRightKit && indent == 4 && key == "path":
				dest := target(spike, yamlScalar(val), "Package.swift")
				if dest == "swift/RightKitSwift/Package.swift" {
					for _, p := range swiftDeclarations(spike, read(spike)) {
						if p.name == "rightkit" && p.version == "" {
							add(p, "RightKit local Swift example source")
							p.source = "path dependency"
							add(p, "RightKit local Swift example source")
						}
					}
				}
			}
		}
	}
	producerNPM(files, read, target, add)
	return func(p pin) string { return proofs[p] }
}

// Resolve pnpm links against both the importer manifest and the named
// workspace member. A matching name without a link in the lock is insufficient.
func producerNPM(files map[string]bool, read func(string) string, target func(string, string, string) string, add func(pin, string)) {
	if !files["pnpm-lock.yaml"] {
		return
	}
	var patterns []string
	inPackages := false
	for line := range strings.SplitSeq(read("pnpm-workspace.yaml"), "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		if len(line) > 0 && line[0] != ' ' {
			inPackages = trim == "packages:"
			continue
		}
		if inPackages {
			if !strings.HasPrefix(trim, "- ") {
				return
			}
			pattern := yamlScalar(strings.TrimSpace(trim[2:]))
			if strings.ContainsAny(pattern, "!{}\\") || strings.Contains(pattern, "**") {
				return // unsupported workspace patterns cannot prove membership
			}
			patterns = append(patterns, pattern)
		}
	}
	member := func(dir string) bool {
		if dir == "." {
			return true
		}
		for _, pattern := range patterns {
			if ok, _ := path.Match(pattern, dir); ok {
				return true
			}
		}
		return false
	}
	type manifest struct {
		Name         string            `json:"name"`
		Dependencies map[string]string `json:"dependencies"`
		Dev          map[string]string `json:"devDependencies"`
		Optional     map[string]string `json:"optionalDependencies"`
		Peer         map[string]string `json:"peerDependencies"`
	}
	manifests := map[string]manifest{}
	names := map[string]string{}
	for file, tracked := range files {
		if !tracked || path.Base(file) != "package.json" || !member(path.Dir(file)) {
			continue
		}
		text := read(file)
		if _, err := npmDocument(text); err != nil {
			continue
		}
		var m manifest
		if json.Unmarshal([]byte(text), &m) != nil || m.Name == "" {
			continue
		}
		manifests[file] = m
		if _, duplicate := names[m.Name]; duplicate {
			names[m.Name] = "" // ambiguous package identity
		} else {
			names[m.Name] = file
		}
	}
	specOf := func(m manifest, section, name string) string {
		switch section {
		case "dependencies":
			return m.Dependencies[name]
		case "devDependencies":
			return m.Dev[name]
		case "optionalDependencies":
			return m.Optional[name]
		case "peerDependencies":
			return m.Peer[name]
		}
		return ""
	}
	type importer struct{ owner, section, name, spec, version string }
	var edges []importer
	section, owner, group, name := "", "", "", ""
	var edge importer
	flush := func() {
		if edge.name != "" && edge.version != "" {
			edges = append(edges, edge)
		}
		edge = importer{}
	}
	for line := range strings.SplitSeq(read("pnpm-lock.yaml"), "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		key, val, _, ok := npmYAMLPair(trim)
		if !ok {
			continue
		}
		key, val = yamlScalar(key), yamlScalar(val)
		switch indent {
		case 0:
			flush()
			section, owner, group, name = key, "", "", ""
		case 2:
			if section == "importers" {
				flush()
				owner, group, name = key, "", ""
			}
		case 4:
			if section == "importers" {
				flush()
				group, name = key, ""
			}
		case 6:
			if section == "importers" {
				flush()
				name = key
				edge = importer{owner: owner, section: group, name: name}
			}
		case 8:
			if section == "importers" && name != "" {
				switch key {
				case "specifier":
					edge.spec = val
				case "version":
					edge.version = val
				}
			}
		}
	}
	flush()
	type linkKey struct{ name, version string }
	valid, invalid := map[linkKey]bool{}, map[linkKey]bool{}
	owners := map[string]map[string]bool{}
	for _, edge := range edges {
		if !strings.HasPrefix(edge.version, "link:") {
			continue
		}
		ownerFile := path.Clean(path.Join(edge.owner, "package.json"))
		m, exists := manifests[ownerFile]
		dest := target(ownerFile, strings.TrimPrefix(edge.version, "link:"), "package.json")
		spec := specOf(m, edge.section, edge.name)
		if edge.section == "dependencies" && spec == "" {
			spec = m.Peer[edge.name]
		}
		ok := exists && spec != "" && spec == edge.spec && dest != "" && names[edge.name] == dest
		if strings.HasPrefix(spec, "link:") {
			ok = ok && target(ownerFile, strings.TrimPrefix(spec, "link:"), "package.json") == dest
		} else {
			ok = ok && (strings.HasPrefix(spec, "workspace:") || m.Peer[edge.name] == spec || wholeVer.MatchString(strings.TrimLeft(spec, "~^")))
		}
		key := linkKey{edge.name, edge.version}
		if !ok {
			invalid[key] = true
			continue
		}
		valid[key] = true
		if owners[ownerFile] == nil {
			owners[ownerFile] = map[string]bool{}
		}
		owners[ownerFile][edge.name] = true
	}
	if files["pnpm-lock.yaml"] {
		for _, p := range pnpmPins("pnpm-lock.yaml", read("pnpm-lock.yaml")) {
			key := linkKey{p.name, p.version}
			if p.direct && valid[key] && !invalid[key] {
				add(p, "RightKit pnpm workspace link")
			}
		}
	}
	for owner, linked := range owners {
		for _, p := range npmDeclarations(owner, read(owner)) {
			if linked[p.name] && names[p.name] != "" &&
				(p.source == "" || strings.HasPrefix(p.version, "workspace:") || strings.HasPrefix(p.version, "link:") ||
					manifests[owner].Peer[p.name] != "" && p.version != "") {
				add(p, "RightKit pnpm workspace member")
			}
		}
	}
}
