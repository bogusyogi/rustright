package main

import (
	"encoding/json"
	"path"
	"strings"

	"gate/internal/discover"
)

// A pin is its owner, dependency name and whole parsed value, so a rename or a new version is a new pin.
func suiteLegacyPins(files map[string]bool, read func(string) string) map[string]string {
	pins := map[string]string{}
	add := func(file, section, name string, value any) {
		data, err := json.Marshal(value)
		if err == nil {
			pins[file+"\x00"+section+"\x00"+name+"\x00"+string(data)] = file + ": " + name
		}
	}
	for file := range files {
		if suiteFixture(file) {
			continue
		}
		base := path.Base(file)
		var doc map[string]any
		if base == "Cargo.toml" || base == "Cargo.lock" {
			text := read(file)
			if !strings.Contains(text, "rightkit-qa") && !strings.Contains(text, "rightkit-control") && !strings.Contains(text, "qa-native") {
				continue
			}
			var err error
			if doc, err = discover.ParseTOML(text); err != nil {
				continue
			}
		}
		switch base {
		case "Cargo.toml":
			var visit func(map[string]any, string)
			visit = func(table map[string]any, scope string) {
				for _, kind := range []string{"dependencies", "dev-dependencies", "build-dependencies"} {
					deps, _ := table[kind].(map[string]any)
					for alias, value := range deps {
						name := alias
						spec, _ := value.(map[string]any)
						if pkg, ok := spec["package"].(string); ok {
							name = pkg
						}
						if suiteRetiredPackage(name, file, files) {
							add(file, scope+kind+"/"+alias, name, value)
						}
					}
				}
				features, _ := table["features"].(map[string]any)
				if value, ok := features["qa-native"]; ok {
					add(file, scope+"features", "qa-native", value)
				}
				if sub, ok := table["workspace"].(map[string]any); ok {
					visit(sub, scope+"workspace/")
				}
				if targets, ok := table["target"].(map[string]any); ok {
					for name, sub := range targets {
						if t, ok := sub.(map[string]any); ok {
							visit(t, scope+"target/"+name+"/")
						}
					}
				}
			}
			visit(doc, "")
		case "Cargo.lock":
			packages, _ := doc["package"].([]any)
			producer := file == "Cargo.lock" && localQAProducer(files, read, packages)
			for _, item := range packages {
				pkg, _ := item.(map[string]any)
				name, _ := pkg["name"].(string)
				if name == "rightkit-qa" && producer {
					continue
				}
				if suiteRetiredPackage(name, file, files) {
					add(file, "package", name, []any{pkg["version"], pkg["source"]})
				}
			}
		case "package.json":
			if json.Unmarshal([]byte(read(file)), &doc) != nil {
				continue
			}
			for _, kind := range []string{"dependencies", "devDependencies", "optionalDependencies", "peerDependencies"} {
				deps, _ := doc[kind].(map[string]any)
				for alias, value := range deps {
					spec, _ := value.(string)
					if alias == "@rightkit/qa" || strings.HasPrefix(spec, "npm:@rightkit/qa@") || spec == "npm:@rightkit/qa" {
						add(file, kind+"/"+alias, "@rightkit/qa", value)
					}
				}
			}
		}
	}
	return pins
}

// RightKit owns the control crate. Consumers must use the public agent tools.
func suiteRetiredPackage(name, file string, files map[string]bool) bool {
	owner := files["crates/rightkit-control/Cargo.toml"] && files["crates/rightkit-qa-host/Cargo.toml"]
	privateOwner := owner && (file == "Cargo.lock" || file == "crates/rightkit-qa-host/Cargo.toml")
	return name == "rightkit-qa" || name == "rightkit-control" && !privateOwner
}

// Cargo.lock also lists workspace members. Only RightKit's own unreferenced
// QA member is a producer. Every manifest dependency remains subject to Q1.
func localQAProducer(files map[string]bool, read func(string) string, packages []any) bool {
	const member = "crates/rightkit-qa"
	const manifest = member + "/Cargo.toml"
	if !files[manifest] || !files["Cargo.toml"] || !nativeRightKit(files, read) {
		return false
	}
	root, err := discover.ParseTOML(read("Cargo.toml"))
	if err != nil {
		return false
	}
	ws, _ := root["workspace"].(map[string]any)
	members, _ := ws["members"].([]any)
	if len(members) != 1 || members[0] != "crates/*" {
		return false
	}
	if excluded, ok := ws["exclude"]; ok {
		list, ok := excluded.([]any)
		if !ok {
			return false
		}
		for _, entry := range list {
			pattern, ok := entry.(string)
			if !ok || path.Clean(pattern) != pattern || strings.ContainsAny(pattern, "\\*?[") || pattern == member || pattern == "crates" || pattern == "." {
				return false
			}
		}
	}
	doc, err := discover.ParseTOML(read(manifest))
	if err != nil || doc["workspace"] != nil {
		return false
	}
	pkg, _ := doc["package"].(map[string]any)
	version, _ := pkg["version"].(string)
	if pkg["name"] != "rightkit-qa" || pkg["workspace"] != nil || version == "" {
		return false
	}
	found := false
	for _, item := range packages {
		row, ok := item.(map[string]any)
		if !ok {
			return false
		}
		if row["name"] == "rightkit-qa" {
			if found || row["version"] != version || row["source"] != nil || row["checksum"] != nil {
				return false
			}
			found = true
		}
		if deps, ok := row["dependencies"]; ok {
			list, ok := deps.([]any)
			if !ok {
				return false
			}
			for _, dep := range list {
				name, _ := dep.(string)
				fields := strings.Fields(name)
				if len(fields) == 0 || fields[0] == "rightkit-qa" {
					return false
				}
			}
		}
	}
	return found
}
