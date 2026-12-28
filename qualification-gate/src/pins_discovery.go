package main

import (
	"encoding/json"
	"path"
	"regexp"
	"strconv"
	"strings"

	"gate/internal/discover"
)

// pin is one RightKit dependency a commit names.
type pin struct {
	lock, kind, name, version string
	direct                    bool
	source                    string // noncanonical or unresolvable source, or the Swift repository
}

func rightKitCrate(name string) bool {
	return name == "rightkit" || strings.HasPrefix(name, "rightkit-")
}

func yamlScalar(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	if v, err := strconv.Unquote(s); err == nil {
		return v
	}
	return s
}

func yamlKey(s string) string {
	s = strings.TrimSpace(s)
	return yamlScalar(strings.TrimSuffix(s, ":"))
}

// RightKit's two published Swift repositories have distinct tag histories.
func swiftSource(location string) (string, bool) {
	s := strings.TrimSuffix(strings.TrimRight(location, "/"), ".git")
	for _, owner := range []string{"bogusyogi", "Orthic-Labs"} {
		canonical := "https://github.com/" + owner + "/rightkit"
		if strings.EqualFold(s, canonical) {
			return canonical, true
		}
	}
	return location, false
}

func npmDependency(s string) (name, version string) {
	if !strings.HasPrefix(s, "@rightkit/") {
		return "", ""
	}
	at := strings.Index(s[len("@rightkit/"):], "@")
	if at < 0 {
		return "", ""
	}
	at += len("@rightkit/")
	return s[:at], s[at+1:]
}

func npmVersion(s string) string {
	if at := strings.IndexByte(s, '('); at >= 0 {
		s = s[:at]
	}
	return s
}

func pnpmPins(file, text string) []pin {
	var result []pin
	direct := map[string]pin{}
	seen := map[string]bool{}
	section, dep, alias := "", "", ""
	for line := range strings.SplitSeq(text, "\n") {
		if line == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if line[0] != ' ' {
			section, dep, alias = strings.TrimSuffix(line, ":"), "", ""
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		trim := strings.TrimSpace(line)
		if section == "importers" {
			switch {
			case indent == 6 && strings.HasSuffix(trim, ":"):
				dep, alias = yamlKey(trim), ""
			case indent == 8 && strings.HasPrefix(trim, "specifier:"):
				spec := yamlScalar(strings.TrimSpace(strings.TrimPrefix(trim, "specifier:")))
				spec = strings.TrimPrefix(strings.TrimPrefix(spec, "npm:"), "workspace:")
				alias, _ = npmDependency(spec)
			case indent == 8 && strings.HasPrefix(trim, "version:") && dep != "":
				version := npmVersion(yamlScalar(strings.TrimSpace(strings.TrimPrefix(trim, "version:"))))
				if alias != "" {
					dep = alias
				}
				if n, v := npmDependency(version); n != "" {
					dep, version = n, npmVersion(v)
				}
				if !strings.HasPrefix(dep, "@rightkit/") {
					dep = ""
					continue
				}
				p := pin{lock: file, kind: "npm", name: dep, version: version, direct: true}
				if !wholeVer.MatchString(version) {
					p.source = version
					if p.source == "" {
						p.source = "unresolved importer"
					}
				}
				direct[dep+"@"+version] = p
				dep = ""
			}
		}
		if section != "packages" || indent != 2 || !strings.HasSuffix(trim, ":") {
			continue
		}
		name, version := npmDependency(strings.TrimPrefix(yamlKey(trim), "/"))
		if name == "" {
			continue
		}
		version = npmVersion(version)
		p := pin{lock: file, kind: "npm", name: name, version: version}
		key := name + "@" + version
		if !wholeVer.MatchString(version) {
			p.source = version
		}
		seen[key] = true
		result = append(result, p)
	}
	for i := range result {
		key := result[i].name + "@" + result[i].version
		_, result[i].direct = direct[key]
	}
	for key, p := range direct {
		if !seen[key] { // link:, workspace: and file: need no packages entry
			result = append(result, p)
		}
	}
	return result
}

func cargoPins(file, text string) []pin {
	var pins []pin
	direct := map[string]bool{}
	for _, block := range strings.Split(text, "[[package]]\n")[1:] {
		field := map[string]string{}
		for line := range strings.SplitSeq(block, "\n") {
			if m := cargoLine.FindStringSubmatch(line); m != nil {
				field[m[1]] = m[2]
			} else if m := cargoNeed.FindStringSubmatch(line); m != nil && field["source"] == "" {
				direct[m[1]], direct[m[1]+" "+m[2]] = true, true
			}
		}
		if !rightKitCrate(field["name"]) || field["source"] == "" {
			continue // this package belongs to the repository itself
		}
		p := pin{lock: file, kind: "crate", name: field["name"], version: field["version"]}
		if field["source"] != "registry+https://github.com/rust-lang/crates.io-index" && field["source"] != "sparse+https://index.crates.io/" {
			p.source = field["source"]
		}
		pins = append(pins, p)
	}
	several := map[string]int{}
	for _, p := range pins {
		several[p.name]++
	}
	for i, p := range pins {
		pins[i].direct = direct[p.name+" "+p.version] || several[p.name] == 1 && direct[p.name]
	}
	return pins
}

func resolvedPins(file, text string) []pin {
	var doc struct {
		Pins []struct {
			Identity, Location string
			State              struct{ Version, Revision, Branch string }
		}
	}
	if json.Unmarshal([]byte(text), &doc) != nil {
		return []pin{{lock: file, kind: "swift", name: "rightkit", source: "unreadable"}}
	}
	var pins []pin
	for _, p := range doc.Pins {
		if strings.EqualFold(p.Identity, "rightkit") {
			source, _ := swiftSource(p.Location)
			pins = append(pins, pin{lock: file, kind: "swift", name: "rightkit", version: p.State.Version, direct: true, source: source})
		}
	}
	return pins
}

var goToolPin = regexp.MustCompile(`(?m)^[ \t]*(?:[A-Za-z_][A-Za-z0-9_]*=[^ \t\n]+[ \t]+)*go(?:\.exe)?[ \t]+(?:run|install)[ \t]+(?:-[^ \t\n]+[ \t]+(?:[^ @\t\n]+[ \t]+)?)*(github\.com/[A-Za-z0-9_.-]+/rightkit(?:/[A-Za-z0-9_./-]+)?)@([A-Za-z0-9_.+-]+)(?:$|[ \t;&|])`)

func rightKitModule(name string) bool {
	parts := strings.Split(name, "/")
	return len(parts) >= 3 && strings.EqualFold(parts[0], "github.com") && strings.EqualFold(parts[2], "rightkit")
}

func canonicalGo(name string) bool {
	return publicModule.MatchString(name) && !strings.Contains(name, "..") && !strings.Contains(name, "//") && !strings.HasSuffix(name, "/")
}

func goModPins(file, text string) []pin {
	type requirement struct {
		name, version string
		direct        bool
	}
	var requires []requirement
	replaces := map[string]string{}
	section := ""
	for line := range strings.SplitSeq(text, "\n") {
		plain, comment, _ := strings.Cut(line, "//")
		words := strings.Fields(plain)
		if len(words) == 0 {
			continue
		}
		if words[0] == ")" {
			section = ""
			continue
		}
		if len(words) == 2 && words[1] == "(" {
			section = words[0]
			continue
		}
		mode := section
		if mode == "" {
			mode, words = words[0], words[1:]
		}
		switch mode {
		case "require":
			if len(words) >= 2 && rightKitModule(words[0]) {
				requires = append(requires, requirement{words[0], words[1], !strings.Contains(comment, "indirect")})
			}
		case "replace":
			if len(words) >= 3 {
				for i, w := range words {
					if w == "=>" && i+1 < len(words) {
						key := strings.Join(words[:i], " ") // a replacement can name a specific version
						replaces[key] = strings.Join(words[i+1:], " ")
						break
					}
				}
			}
		}
	}
	var pins []pin
	for _, r := range requires {
		p := pin{lock: file, kind: "go", name: r.name, version: r.version, direct: r.direct}
		if !canonicalGo(r.name) {
			p.source = r.name
		}
		replacement, ok := replaces[r.name+" "+r.version]
		if !ok {
			replacement, ok = replaces[r.name]
		}
		if ok {
			p.source = "replace " + replacement
		}
		pins = append(pins, p)
	}
	return pins
}

func toolPins(file, text string) (pins []pin) {
	doc, err := discover.ParseTOML(text)
	if err != nil {
		return []pin{{lock: file, kind: "tool", name: "RightKit", source: "unreadable"}}
	}
	// Commands may be step strings, inline tables or multiline package scripts.
	// TOML comments, read lists and other metadata are not executable steps.
	var visit func(string, any)
	visit = func(key string, value any) {
		switch v := value.(type) {
		case map[string]any:
			for k, x := range v {
				visit(k, x)
			}
		case []any:
			for _, x := range v {
				visit(key, x)
			}
		case string:
			switch key {
			case "cmd", "setup", "b", "build", "tests", "package":
			default:
				return
			}
			for _, m := range goToolPin.FindAllStringSubmatch(v, -1) {
				p := pin{lock: file, kind: "tool", name: m[1], version: m[2], direct: true}
				if !canonicalGo(m[1]) {
					p.source = m[1]
				}
				pins = append(pins, p)
			}
		}
	}
	visit("", doc)
	return pins
}

// XcodeGen can pin a package without a Package.resolved in the commit.
// Record the declared version so that an absent lock cannot hide the pin.
func xcodePins(file, text string) []pin {
	var pins []pin
	inPackages, name, url, version, mode := false, "", "", "", ""
	flush := func() {
		if name != "" && (strings.EqualFold(name, "rightkit") || strings.EqualFold(name, "rightkitswift") || strings.HasSuffix(strings.TrimSuffix(url, ".git"), "/rightkit")) {
			source, _ := swiftSource(url)
			if source == "" {
				source = "unresolved package URL"
			}
			if mode != "exactVersion" {
				source = mode + ": " + source
			}
			pins = append(pins, pin{lock: file, kind: "swift", name: "rightkit", version: version, direct: true, source: source})
		}
		name, url, version, mode = "", "", "", ""
	}
	for line := range strings.SplitSeq(text, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if indent == 0 {
			flush()
			inPackages = trim == "packages:"
			continue
		}
		if !inPackages {
			continue
		}
		if indent == 2 && strings.HasSuffix(trim, ":") {
			flush()
			name = yamlKey(trim)
			continue
		}
		key, value, ok := strings.Cut(trim, ":")
		if !ok || indent != 4 {
			continue
		}
		switch key {
		case "url":
			url = yamlScalar(value)
		case "exactVersion", "from", "branch", "revision":
			mode, version = key, yamlScalar(value)
		}
	}
	flush()
	return pins
}

// lockedPins reads a lock or a pinned tool declaration from one committed file.
func lockedPins(file, text string) []pin {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	switch path.Base(file) {
	case "Cargo.lock":
		return cargoPins(file, text)
	case "pnpm-lock.yaml":
		return pnpmPins(file, text)
	case "Package.resolved":
		return resolvedPins(file, text)
	case "go.mod":
		return goModPins(file, text)
	case ".gate.toml":
		return toolPins(file, text)
	case "project.yml", "project.yaml":
		return xcodePins(file, text)
	}
	return nil
}
