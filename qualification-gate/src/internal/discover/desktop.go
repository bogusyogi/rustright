package discover

import (
	"fmt"
	"path"
	"strings"
)

// Only a private binary with a direct dependency on the QA host and the
// actual Tauri crate can take the place of a desktop build. Names alone
// are insufficient: repositories also contain CLI and engine test tools.
func (f *finder) desktopEntry(dir string) (string, []string, error) {
	doc, err := f.cargoTable(path.Join(dir, "Cargo.toml"))
	if err != nil {
		return "", nil, err
	}
	pkg, _ := doc["package"].(map[string]any)
	deps, _ := doc["dependencies"].(map[string]any)
	name, _ := pkg["name"].(string)
	if !strings.HasSuffix(name, "-dev") || deps["rightkit-qa-host"] == nil {
		return "", nil, nil
	}
	if pkg["publish"] != false || !idPattern.MatchString(name) {
		return "", nil, fmt.Errorf("desktop QA entry %q must be unpublished and have a valid binary name", name)
	}
	app := ""
	for _, ref := range cargoPaths(deps) {
		d := path.Join(dir, strings.ReplaceAll(ref, `\`, "/"))
		if !f.files[path.Join(d, "tauri.conf.json")] {
			continue
		}
		if app != "" && app != d {
			return "", nil, fmt.Errorf("ambiguous desktop dependencies for %s", name)
		}
		app = d
	}
	if app == "" {
		return "", nil, fmt.Errorf("no desktop dependency for QA entry %s", name)
	}
	bins, _ := doc["bin"].([]any)
	outputs := []string{}
	for _, bin := range bins {
		row, _ := bin.(map[string]any)
		id, _ := row["name"].(string)
		if !idPattern.MatchString(id) {
			return "", nil, fmt.Errorf("invalid binary for %s", name)
		}
		outputs = append(outputs, "release/"+id+"{exe}")
	}
	if len(bins) == 0 && f.files[path.Join(dir, "src/main.rs")] && pkg["autobins"] != false {
		outputs = append(outputs, "release/"+name+"{exe}")
	}
	return app, outputs, nil
}
