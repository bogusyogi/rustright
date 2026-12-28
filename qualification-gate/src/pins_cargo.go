package main

import (
	"fmt"
	"sort"
	"strings"

	"gate/internal/discover"
)

// Cargo's parsed document identifies dependencies. The scanner below locates
// their original string tokens so changing a version preserves the rest of the
// manifest, including comments, quoting and line endings.
type cargoDeclaration struct {
	pin
	path        []string // path to the version value in the parsed document
	requirement string
}

func cargoRequirements(file, text string) ([]cargoDeclaration, error) {
	doc, err := discover.ParseTOML(text)
	if err != nil {
		return nil, err
	}
	var found []cargoDeclaration
	overrides := map[string]string{}
	nameOf := func(key string, value any) string {
		if table, ok := value.(map[string]any); ok {
			if name, ok := table["package"].(string); ok {
				return name
			}
		}
		return key
	}
	// Patches can replace an otherwise ordinary registry declaration.
	if patches, ok := doc["patch"].(map[string]any); ok {
		for _, entry := range patches {
			if table, ok := entry.(map[string]any); ok {
				for key, value := range table {
					if name := nameOf(key, value); rightKitCrate(name) {
						overrides[name] = "Cargo patch overrides the registry"
					}
				}
			}
		}
	}
	if replaces, ok := doc["replace"].(map[string]any); ok {
		for key := range replaces {
			name, _, _ := strings.Cut(key, ":")
			if rightKitCrate(name) {
				overrides[name] = "Cargo replace overrides the registry"
			}
		}
	}
	add := func(path []string, table any) {
		deps, ok := table.(map[string]any)
		if !ok {
			return
		}
		for key, value := range deps {
			name := nameOf(key, value)
			table, _ := value.(map[string]any)
			gitSource, _ := table["git"].(string)
			_, published := swiftSource(gitSource)
			if !published && (!rightKitCrate(name) || path[0] == "patch") {
				continue
			}
			decl := cargoDeclaration{pin: pin{lock: file, kind: "crate", name: name, direct: true}}
			decl.path = append(append([]string{}, path...), key)
			switch v := value.(type) {
			case string:
				decl.requirement = v
			case map[string]any:
				if inherited, _ := v["workspace"].(bool); inherited {
					continue // the workspace declaration owns the version
				}
				decl.requirement, _ = v["version"].(string)
				decl.path = append(decl.path, "version")
				git, _ := v["git"].(string)
				tag, _ := v["tag"].(string)
				canonical, public := swiftSource(git)
				_, branch := v["branch"]
				_, rev := v["rev"]
				_, path := v["path"]
				_, registry := v["registry"]
				_, index := v["registry-index"]
				_, version := v["version"]
				if public && wholeVer.MatchString(gitTagNumber(tag)) && (!strings.HasPrefix(tag, "trw-") || name == "tauri-runtime-wry") &&
					!branch && !rev && !path && !registry && !index && !version {
					decl.kind, decl.source = "cargo-tag", canonical
					decl.requirement = tag
					decl.path[len(decl.path)-1] = "tag"
					break
				}
				for _, field := range []string{"path", "git", "registry", "registry-index"} {
					if _, exists := v[field]; exists {
						decl.source = field + " dependency"
						break
					}
				}
			default:
				decl.source = "invalid Cargo dependency"
			}
			req := strings.TrimSpace(decl.requirement)
			if decl.kind == "cargo-tag" {
				decl.version = req
			} else {
				decl.version = strings.TrimSpace(strings.TrimPrefix(req, "="))
				if decl.source == "" && (!strings.HasPrefix(req, "=") || !wholeVer.MatchString(decl.version)) {
					decl.source = "non-exact Cargo requirement"
				}
			}
			if override := overrides[name]; override != "" {
				decl.source = override
			}
			found = append(found, decl)
		}
	}
	if patches, ok := doc["patch"].(map[string]any); ok {
		for target, table := range patches {
			add([]string{"patch", target}, table)
		}
	}
	kinds := []string{"dependencies", "dev-dependencies", "build-dependencies", "dev_dependencies", "build_dependencies"}
	for _, kind := range kinds {
		add([]string{kind}, doc[kind])
		if workspace, ok := doc["workspace"].(map[string]any); ok {
			add([]string{"workspace", kind}, workspace[kind])
		}
		if targets, ok := doc["target"].(map[string]any); ok {
			for target, v := range targets {
				if table, ok := v.(map[string]any); ok {
					add([]string{"target", target, kind}, table[kind])
				}
			}
		}
	}
	sort.Slice(found, func(i, j int) bool {
		a, b := strings.Join(found[i].path, "\x00"), strings.Join(found[j].path, "\x00")
		return a < b
	})
	return found, nil
}

func cargoDeclarations(file, text string) []pin {
	decls, err := cargoRequirements(file, text)
	if err != nil {
		if strings.Contains(strings.ToLower(text), "rightkit") {
			return []pin{{lock: file, kind: "crate", name: "rightkit", direct: true, source: "invalid Cargo manifest"}}
		}
		return nil
	}
	pins := make([]pin, 0, len(decls))
	for _, decl := range decls {
		pins = append(pins, decl.pin)
	}
	return pins
}

// cargoQuotedEnd returns the byte after a TOML string. The document has already
// been validated by the same TOML reader used for discovery.
func cargoQuotedEnd(s string, i int) (int, error) {
	q := s[i]
	width := 1
	if i+2 < len(s) && s[i+1] == q && s[i+2] == q {
		width = 3
	}
	i += width
	for i < len(s) {
		if q == '"' && s[i] == '\\' {
			i += 2
			continue
		}
		if s[i] == q && (width == 1 || i+2 < len(s) && s[i+1] == q && s[i+2] == q) {
			return i + width, nil
		}
		i++
	}
	return 0, fmt.Errorf("unterminated Cargo string")
}

// cargoKeyPath delegates TOML key decoding to the manifest reader. A quoted
// target expression can contain dots, equals signs and spaces.
func cargoKeyPath(key string) ([]string, error) {
	v, err := discover.ParseTOML(strings.TrimSpace(key) + " = 0")
	if err != nil {
		return nil, err
	}
	var path []string
	for {
		if len(v) != 1 {
			return nil, fmt.Errorf("invalid Cargo key")
		}
		var next any
		for k, value := range v {
			path = append(path, k)
			next = value
		}
		table, ok := next.(map[string]any)
		if !ok {
			return path, nil
		}
		v = table
	}
}

// cargoValueEnd skips nested arrays and inline tables without interpreting
// their contents as statements. At depth zero a comma, comment or newline
// terminates the value.
func cargoValueEnd(s string, start int) (int, error) {
	depth, i := 0, start
	for i < len(s) {
		switch s[i] {
		case '"', '\'':
			end, err := cargoQuotedEnd(s, i)
			if err != nil {
				return 0, err
			}
			i = end
			continue
		case '[', '{':
			depth++
		case ']', '}':
			if depth == 0 {
				goto done
			}
			depth--
		case ',':
			if depth == 0 {
				goto done
			}
		case '#':
			if depth == 0 {
				goto done
			}
			for i < len(s) && s[i] != '\n' {
				i++
			}
			continue
		case '\n':
			if depth == 0 {
				goto done
			}
		}
		i++
	}
done:
	for i > start && (s[i-1] == ' ' || s[i-1] == '\t' || s[i-1] == '\r') {
		i--
	}
	if depth != 0 {
		return 0, fmt.Errorf("unterminated Cargo value")
	}
	return i, nil
}

func cargoSkip(s string, i int) int {
	for i < len(s) {
		switch s[i] {
		case ' ', '\t', '\r', '\n', ',':
			i++
		case '#':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		default:
			return i
		}
	}
	return i
}

func cargoEqual(s string, start int) (int, error) {
	for i := start; i < len(s); {
		switch s[i] {
		case '"', '\'':
			end, err := cargoQuotedEnd(s, i)
			if err != nil {
				return 0, err
			}
			i = end
		case '=':
			return i, nil
		case '\n', '#', '{', '}', '[', ']':
			return 0, fmt.Errorf("invalid Cargo assignment")
		default:
			i++
		}
	}
	return 0, fmt.Errorf("missing Cargo assignment")
}

type cargoSpan struct{ start, end int }

// cargoStrings maps parsed key paths to their original string tokens.
func cargoStrings(text string) (map[string]cargoSpan, error) {
	spans := map[string]cargoSpan{}
	var value func([]string, int, int) error
	var assignment func([]string, int) (int, error)
	value = func(path []string, start, end int) error {
		if start >= end {
			return fmt.Errorf("empty Cargo value")
		}
		if text[start] == '"' || text[start] == '\'' {
			spans[strings.Join(path, "\x00")] = cargoSpan{start, end}
		} else if text[start] == '{' {
			i := cargoSkip(text, start+1)
			for i < end && text[i] != '}' {
				next, err := assignment(path, i)
				if err != nil {
					return err
				}
				if next <= i {
					return fmt.Errorf("invalid Cargo inline table")
				}
				i = cargoSkip(text, next)
			}
		}
		return nil
	}
	assignment = func(base []string, start int) (int, error) {
		eq, err := cargoEqual(text, start)
		if err != nil {
			return 0, err
		}
		key, err := cargoKeyPath(text[start:eq])
		if err != nil {
			return 0, err
		}
		i := eq + 1
		for i < len(text) && (text[i] == ' ' || text[i] == '\t') {
			i++
		}
		end, err := cargoValueEnd(text, i)
		if err != nil {
			return 0, err
		}
		path := append(append([]string{}, base...), key...)
		return end, value(path, i, end)
	}
	var section []string
	for i := cargoSkip(text, 0); i < len(text); i = cargoSkip(text, i) {
		if text[i] == '[' {
			end, err := cargoValueEnd(text, i)
			if err != nil {
				return nil, err
			}
			header := text[i:end]
			width := 1
			if strings.HasPrefix(header, "[[") && strings.HasSuffix(header, "]]") {
				width = 2
			}
			if len(header) < 2*width {
				return nil, fmt.Errorf("invalid Cargo table")
			}
			section, err = cargoKeyPath(header[width : len(header)-width])
			if err != nil {
				return nil, err
			}
			i = end
			continue
		}
		next, err := assignment(section, i)
		if err != nil || next <= i {
			return nil, fmt.Errorf("invalid Cargo assignment: %v", err)
		}
		i = next
	}
	return spans, nil
}

// refreshCargoDeclarations changes only named registry dependencies. A failure
// returns the original document so callers cannot accidentally write a partial
// update. Lockfile resolution is performed by Gate after all manifests change.
func (d cargoDeclaration) replacement(version string) string {
	if d.kind != "cargo-tag" {
		return "=" + version
	}
	if strings.HasPrefix(d.requirement, "v") {
		return "v" + version
	}
	return version
}

func refreshCargoDeclarations(file, text string, latest map[string]string) (string, error) {
	decls, err := cargoRequirements(file, text)
	if err != nil {
		return text, fmt.Errorf("%s: %w", file, err)
	}
	var targets []cargoDeclaration
	for _, decl := range decls {
		version, ok := latest[decl.name]
		if !ok {
			continue
		}
		if !wholeVer.MatchString(strings.TrimPrefix(version, "trw-")) || strings.HasPrefix(version, "trw-") != strings.HasPrefix(decl.requirement, "trw-") {
			return text, fmt.Errorf("%s: invalid release for %s", file, decl.name)
		}
		_, publicTag := swiftSource(decl.source)
		tag := decl.kind == "cargo-tag" && publicTag
		if !tag && decl.source != "" && decl.source != "non-exact Cargo requirement" {
			return text, fmt.Errorf("%s: %s has %s", file, decl.name, decl.source)
		}
		current := gitTagNumber(decl.version)
		if wholeVer.MatchString(current) && verOrder(current, gitTagNumber(version)) > 0 {
			return text, fmt.Errorf("%s: %s is ahead of the published release", file, decl.name)
		}
		want := decl.replacement(version)
		if decl.requirement != want {
			targets = append(targets, decl)
		}
	}
	if len(targets) == 0 {
		return text, nil
	}
	spans, err := cargoStrings(text)
	if err != nil {
		return text, fmt.Errorf("%s: %w", file, err)
	}
	type change struct {
		cargoSpan
		value string
	}
	changes := make([]change, 0, len(targets))
	for _, decl := range targets {
		span, ok := spans[strings.Join(decl.path, "\x00")]
		if !ok || span.end-span.start < 2 || (text[span.start] != '"' && text[span.start] != '\'') ||
			span.end-span.start >= 3 && text[span.start+1] == text[span.start] && text[span.start+2] == text[span.start] {
			return text, fmt.Errorf("%s: cannot safely locate %s version", file, decl.name)
		}
		want := decl.replacement(latest[decl.name])
		changes = append(changes, change{span, string(text[span.start]) + want + string(text[span.start])})
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].start > changes[j].start })
	out := text
	for _, edit := range changes {
		out = out[:edit.start] + edit.value + out[edit.end:]
	}
	after, err := cargoRequirements(file, out)
	if err != nil || len(after) != len(decls) {
		return text, fmt.Errorf("%s: rewritten manifest failed validation", file)
	}
	for _, decl := range after {
		if version, ok := latest[decl.name]; ok {
			want := decl.replacement(version)
			if decl.requirement != want {
				return text, fmt.Errorf("%s: %s did not update", file, decl.name)
			}
		}
	}
	return out, nil
}
