package main

import (
	"encoding/json"
	"path"
	"strings"

	"gate/internal/discover"
)

// A pin includes its owner, dependency name and complete parsed value. A
// renamed dependency or changed version is a new pin. No baseline file is
// loaded from the application or shipped as application configuration.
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
		switch path.Base(file) {
		case "Cargo.toml":
			text := read(file)
			if !strings.Contains(text, "rightkit-qa") && !strings.Contains(text, "rightkit-control") && !strings.Contains(text, "qa-native") {
				continue
			}
			doc, err := discover.ParseTOML(text)
			if err != nil {
				continue
			}
			var visit func(map[string]any, string)
			visit = func(table map[string]any, scope string) {
				for _, kind := range []string{"dependencies", "dev-dependencies", "build-dependencies"} {
					deps, _ := table[kind].(map[string]any)
					for alias, value := range deps {
						name := alias
						if spec, ok := value.(map[string]any); ok {
							if pkg, ok := spec["package"].(string); ok {
								name = pkg
							}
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
			text := read(file)
			if !strings.Contains(text, "rightkit-qa") && !strings.Contains(text, "rightkit-control") {
				continue
			}
			doc, err := discover.ParseTOML(text)
			if err != nil {
				continue
			}
			packages, _ := doc["package"].([]any)
			for _, item := range packages {
				pkg, _ := item.(map[string]any)
				name, _ := pkg["name"].(string)
				if suiteRetiredPackage(name, file, files) {
					add(file, "package", name, []any{pkg["version"], pkg["source"]})
				}
			}
		case "package.json":
			var doc map[string]any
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
