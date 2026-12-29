package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
)

// Keep offsets into the original document so edits leave unrelated JSON intact.
type npmJSON struct {
	start, end int
	value      any
	fields     []npmField
}

type npmField struct {
	key string
	val npmJSON
}

func npmDocument(text string) (npmJSON, error) {
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	var read func() (npmJSON, error)
	read = func() (npmJSON, error) {
		start := int(d.InputOffset())
		for start < len(text) && strings.ContainsRune(" \t\r\n,:", rune(text[start])) {
			start++
		}
		tok, err := d.Token()
		if err != nil {
			return npmJSON{}, err
		}
		n := npmJSON{start: start, value: tok}
		if delim, ok := tok.(json.Delim); ok {
			switch delim {
			case '{':
				seen := map[string]bool{}
				for d.More() {
					key, err := d.Token()
					if err != nil {
						return npmJSON{}, err
					}
					name, ok := key.(string)
					if !ok || seen[name] {
						return npmJSON{}, fmt.Errorf("invalid or duplicate JSON key")
					}
					seen[name] = true
					v, err := read()
					if err != nil {
						return npmJSON{}, err
					}
					n.fields = append(n.fields, npmField{name, v})
				}
			case '[':
				for d.More() {
					if _, err := read(); err != nil {
						return npmJSON{}, err
					}
				}
			default:
				return npmJSON{}, fmt.Errorf("unexpected JSON delimiter")
			}
			if _, err := d.Token(); err != nil {
				return npmJSON{}, err
			}
		}
		n.end = int(d.InputOffset())
		return n, nil
	}
	root, err := read()
	if err != nil {
		return npmJSON{}, err
	}
	if _, err := d.Token(); err != io.EOF || root.value != json.Delim('{') {
		return npmJSON{}, fmt.Errorf("invalid package.json")
	}
	return root, nil
}

type npmDeclaration struct {
	pin   pin
	value npmJSON
	head  string // original alias and range operator, if any
}

// npmTarget recognizes a package name in an override selector as well as an npm alias.
func npmTarget(key string) string {
	if i := strings.LastIndex(key, ">"); i >= 0 {
		key = key[i+1:]
	}
	if !strings.HasPrefix(key, "@rightkit/") {
		return ""
	}
	if i := strings.IndexByte(key[len("@rightkit/"):], '@'); i >= 0 {
		key = key[:len("@rightkit/")+i]
	}
	if !publicNPM.MatchString(key) {
		return ""
	}
	return key
}

func npmEntries(file, text string) ([]npmDeclaration, error) {
	root, err := npmDocument(text)
	if err != nil {
		return nil, err
	}
	var result []npmDeclaration
	add := func(field npmField) {
		name := npmTarget(field.key)
		spec, ok := field.val.value.(string)
		head := ""
		if strings.HasPrefix(spec, "npm:") {
			alias, ver := npmDependency(strings.TrimPrefix(spec, "npm:"))
			if alias != "" {
				name, head, spec = alias, "npm:"+alias+"@", ver
			} else if target := npmTarget(strings.TrimPrefix(spec, "npm:")); target != "" {
				name, spec, ok = target, "", false
			} else if name != "" {
				ok = false
			}
		}
		if name == "" {
			return
		}
		p := pin{lock: file, kind: "npm", name: name, direct: true}
		if ok && len(spec) > 0 && (spec[0] == '^' || spec[0] == '~') {
			head += spec[:1]
			spec = spec[1:]
		}
		p.version = spec
		if !ok || !wholeVer.MatchString(spec) {
			p.source = "unsupported npm declaration"
		}
		result = append(result, npmDeclaration{p, field.val, head})
	}
	var overrides func(npmJSON)
	overrides = func(n npmJSON) {
		for _, field := range n.fields {
			add(field)
			overrides(field.val)
		}
	}
	for _, section := range root.fields {
		switch section.key {
		case "dependencies", "devDependencies", "optionalDependencies", "peerDependencies":
			for _, field := range section.val.fields {
				add(field)
			}
		case "overrides", "resolutions":
			overrides(section.val)
		case "pnpm":
			for _, field := range section.val.fields {
				if field.key == "overrides" {
					overrides(field.val)
				}
			}
		}
	}
	return result, nil
}

// A pnpm workspace may pin packages again in its overrides. Read the simple
// scalar mapping used by pnpm, retaining the original scalar's byte range.
func npmYAMLEntries(file, text string) ([]npmDeclaration, error) {
	var result []npmDeclaration
	inOverrides, indent, offset := false, -1, 0
	for _, raw := range strings.SplitAfter(text, "\n") {
		line := strings.TrimSuffix(strings.TrimSuffix(raw, "\n"), "\r")
		trim := strings.TrimSpace(line)
		lineOffset := offset
		offset += len(raw)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		spaces := len(line) - len(strings.TrimLeft(line, " "))
		if strings.ContainsAny(line[:len(line)-len(strings.TrimLeft(line, " \t"))], "\t") {
			if inOverrides && strings.Contains(text, "@rightkit/") {
				return nil, fmt.Errorf("unsupported tab indentation in pnpm overrides")
			}
			continue
		}
		key, value, valueAt, ok := npmYAMLPair(trim)
		if spaces == 0 {
			inOverrides, indent = ok && key == "overrides", -1
			if inOverrides && value != "" && strings.Contains(text, "@rightkit/") {
				return nil, fmt.Errorf("unsupported inline pnpm overrides")
			}
			continue
		}
		if !inOverrides {
			continue
		}
		if indent < 0 {
			indent = spaces
		}
		if !ok || spaces != indent {
			if strings.Contains(trim, "@rightkit/") {
				return nil, fmt.Errorf("unsupported nested pnpm override")
			}
			continue
		}
		name := npmTarget(key)
		spec, scalarOK := npmYAMLScalar(value)
		head := ""
		if strings.HasPrefix(spec, "npm:") {
			alias, ver := npmDependency(strings.TrimPrefix(spec, "npm:"))
			if alias != "" {
				name, head, spec = alias, "npm:"+alias+"@", ver
			} else if target := npmTarget(strings.TrimPrefix(spec, "npm:")); target != "" {
				name, spec, scalarOK = target, "", false
			} else if name != "" {
				scalarOK = false
			}
		}
		if name == "" {
			continue
		}
		p := pin{lock: file, kind: "npm", name: name, direct: true}
		if scalarOK && len(spec) > 0 && (spec[0] == '^' || spec[0] == '~') {
			head += spec[:1]
			spec = spec[1:]
		}
		p.version = spec
		if !scalarOK || !wholeVer.MatchString(spec) {
			p.source = "unsupported pnpm override"
		}
		start := lineOffset + spaces + valueAt
		result = append(result, npmDeclaration{p, npmJSON{start: start, end: start + len(value)}, head})
	}
	return result, nil
}

// Locate the colon and comment outside a quoted YAML scalar.
func npmYAMLPair(line string) (key, value string, valueAt int, ok bool) {
	quote := byte(0)
	colon := -1
	end := len(line)
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quote != 0 {
			if quote == '"' && c == '\\' && i+1 < len(line) {
				i++
			} else if c == quote {
				if quote == '\'' && i+1 < len(line) && line[i+1] == '\'' {
					i++
				} else {
					quote = 0
				}
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
		} else if c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			end = i
			break
		} else if c == ':' && colon < 0 && (i+1 == len(line) || line[i+1] == ' ' || line[i+1] == '\t') {
			colon = i
		}
	}
	if quote != 0 || colon < 0 || colon >= end {
		return "", "", 0, false
	}
	key, ok = npmYAMLScalar(strings.TrimSpace(line[:colon]))
	if !ok {
		return "", "", 0, false
	}
	valueAt = colon + 1
	for valueAt < end && (line[valueAt] == ' ' || line[valueAt] == '\t') {
		valueAt++
	}
	return key, strings.TrimRight(line[valueAt:end], " \t"), valueAt, true
}

func npmYAMLScalar(s string) (string, bool) {
	if s == "" {
		return "", true
	}
	if s[0] == '\'' {
		if len(s) < 2 || s[len(s)-1] != '\'' {
			return "", false
		}
		body := s[1 : len(s)-1]
		if strings.Contains(strings.ReplaceAll(body, "''", ""), "'") {
			return "", false
		}
		return strings.ReplaceAll(body, "''", "'"), true
	}
	if s[0] == '"' {
		v, err := strconv.Unquote(s)
		return v, err == nil
	}
	if strings.ContainsAny(s, "{}[],&*!|>\t") || strings.HasPrefix(s, "$") {
		return s, false
	}
	return s, true
}

func npmEntriesForFile(file, text string) ([]npmDeclaration, error) {
	if path.Base(file) == "pnpm-workspace.yaml" || path.Base(file) == "pnpm-workspace.yml" {
		return npmYAMLEntries(file, text)
	}
	return npmEntries(file, text)
}

func npmDeclarations(file, text string) []pin {
	entries, err := npmEntriesForFile(file, text)
	if err != nil {
		if strings.Contains(text, "@rightkit/") {
			return []pin{{lock: file, kind: "npm", name: "@rightkit/invalid", direct: true, source: "invalid package.json"}}
		}
		return nil
	}
	var pins []pin
	for _, entry := range entries {
		pins = append(pins, entry.pin)
	}
	return pins
}

func refreshNPMDeclarations(file, text string, latest map[string]string) (string, error) {
	entries, err := npmEntriesForFile(file, text)
	if err != nil {
		return text, fmt.Errorf("%s: %w", file, err)
	}
	type edit struct {
		start, end int
		value      string
	}
	var edits []edit
	for _, entry := range entries {
		version, selected := latest[entry.pin.name]
		if !selected {
			continue
		}
		if entry.pin.source != "" || !wholeVer.MatchString(version) {
			return text, fmt.Errorf("%s: cannot update %s (%s)", file, entry.pin.name, "unsupported declaration or release")
		}
		if version == entry.pin.version {
			continue
		}
		next := entry.head + version
		raw, _ := json.Marshal(next)
		if path.Base(file) == "pnpm-workspace.yaml" || path.Base(file) == "pnpm-workspace.yml" {
			original := text[entry.value.start:entry.value.end]
			switch {
			case strings.HasPrefix(original, "'"):
				raw = []byte("'" + strings.ReplaceAll(next, "'", "''") + "'")
			case strings.HasPrefix(original, `"`):
				// JSON quoted strings are valid YAML double-quoted scalars.
			default:
				raw = []byte(next)
			}
		}
		edits = append(edits, edit{entry.value.start, entry.value.end, string(raw)})
	}
	// Entries are in document order. Apply backwards so offsets stay valid.
	for i := len(edits) - 1; i >= 0; i-- {
		e := edits[i]
		text = text[:e.start] + e.value + text[e.end:]
	}
	if path.Base(file) == "pnpm-workspace.yaml" {
		text = refreshNPMAges(text, latest)
	}
	return text, nil
}

// A frozen install checks the release age even after a successful lock-only
// solve. Advance only existing, exact first-party selectors. Never create an
// exception for a new name, a range, a wildcard or a trust policy.
func refreshNPMAges(text string, latest map[string]string) string {
	active := false
	lines := strings.SplitAfter(text, "\n")
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		if line[0] != ' ' {
			key, value, _, ok := npmYAMLPair(trim)
			active = ok && key == "minimumReleaseAgeExclude" && value == ""
			continue
		}
		if !active || !strings.HasPrefix(trim, "- ") {
			continue
		}
		_, raw, _, ok := npmYAMLPair("item: " + strings.TrimSpace(trim[2:]))
		if !ok || len(raw) < 2 || raw[0] != '\'' && raw[0] != '"' {
			continue
		}
		body := raw[1 : len(raw)-1]
		if !strings.HasPrefix(body, "@rightkit/") {
			continue
		}
		_, versions, ok := strings.Cut(body[1:], "@")
		if !ok {
			continue
		}
		name := strings.TrimSuffix(body, "@"+versions)
		v := latest[name]
		if !publicNPM.MatchString(name) || !wholeVer.MatchString(v) {
			continue
		}
		advance := true
		for _, part := range strings.Split(versions, "||") {
			part = strings.TrimSpace(part)
			if !wholeVer.MatchString(part) || part == v {
				advance = false
				break
			}
		}
		if advance {
			lines[i] = strings.Replace(line, raw, raw[:len(raw)-1]+" || "+v+raw[len(raw)-1:], 1)
		}
	}
	return strings.Join(lines, "")
}
