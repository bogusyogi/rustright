package main

import (
	"fmt"
	"path"
	"strconv"
	"strings"

	"gate/internal/discover"
)

// refreshGoDeclarations changes requirements & pinned Gate tools only. The
// caller owns lock refresh and atomic writes. Errors always return the input.
func refreshGoDeclarations(file, text string, latest map[string]string) (string, error) {
	var updated string
	var err error
	var discoverPins func(string, string) []pin
	switch path.Base(file) {
	case "go.mod":
		updated, err = refreshGoMod(file, text, latest)
		discoverPins = goModPins
	case ".gate.toml":
		updated, err = refreshGoTools(file, text, latest)
		discoverPins = toolPins
	default:
		return text, fmt.Errorf("unsupported Go declaration %s", file)
	}
	if err != nil {
		return text, err
	}
	for _, p := range discoverPins(file, updated) {
		if v, ok := latest[p.name]; ok && (p.version != v || p.source != "") {
			return text, fmt.Errorf("%s: %s still resolves to an overridden or unexpected version", file, p.name)
		}
	}
	return updated, nil
}

func validGoRelease(v string) bool {
	return strings.HasPrefix(v, "v") && wholeVer.MatchString(v[1:])
}

// goToolMatches reads command starts separated by shell operators. Quoted
// arguments & comments must never be mistaken for executable commands.
func goToolMatches(script string) [][]string {
	var matches [][]string
	start := 0
	add := func(end int) {
		if m := goToolPin.FindStringSubmatch(strings.TrimSpace(script[start:end])); m != nil {
			matches = append(matches, m)
		}
	}
	var quote byte
	for i := 0; i < len(script); i++ {
		c := script[i]
		if quote != 0 {
			if c == '\\' && quote != '\'' && i+1 < len(script) {
				i++
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
		case '\\', '^':
			if i+1 < len(script) {
				i++
			}
		case '#':
			if i == start || i > 0 && strings.ContainsRune(" \t\r\n", rune(script[i-1])) {
				add(i)
				for i < len(script) && script[i] != '\n' {
					i++
				}
				start = i + 1
			}
		case ';', '&', '|', '\n':
			add(i)
			start = i + 1
		}
	}
	if start < len(script) {
		add(len(script))
	}
	return matches
}

type goEdit struct {
	start, end int
	value      string
}

func applyGoEdits(text string, edits []goEdit) string {
	// Edits are gathered in source order.
	for i := len(edits) - 1; i >= 0; i-- {
		e := edits[i]
		text = text[:e.start] + e.value + text[e.end:]
	}
	return text
}

type goModToken struct {
	value      string
	start, end int
	quote      byte
}

// goModLine retains token offsets and decodes Go-quoted module paths and
// versions. Comments inside quoted paths are part of the path.
func goModLine(line string) (tokens []goModToken, comment string, err error) {
	for i := 0; i < len(line); {
		if strings.ContainsRune(" \t\r\n", rune(line[i])) {
			i++
			continue
		}
		if strings.HasPrefix(line[i:], "//") {
			return tokens, line[i+2:], nil
		}
		start, quote := i, byte(0)
		switch line[i] {
		case '"', '`':
			quote = line[i]
			i++
			for i < len(line) && line[i] != quote {
				if quote == '"' && line[i] == '\\' {
					i++
				}
				i++
			}
			if i >= len(line) {
				return nil, "", fmt.Errorf("unterminated Go module string")
			}
			i++
		case '(', ')':
			i++
		default:
			if strings.HasPrefix(line[i:], "=>") {
				i += 2
			} else {
				for i < len(line) && !strings.ContainsRune(" \t\r\n()\"\x60", rune(line[i])) &&
					!strings.HasPrefix(line[i:], "//") && !strings.HasPrefix(line[i:], "=>") {
					i++
				}
			}
		}
		value := line[start:i]
		if quote != 0 {
			value, err = strconv.Unquote(value)
			if err != nil {
				return nil, "", fmt.Errorf("invalid Go module string: %w", err)
			}
		}
		tokens = append(tokens, goModToken{value, start, i, quote})
	}
	return tokens, "", nil
}

func refreshGoMod(file, text string, latest map[string]string) (string, error) {
	pins := goModPins(file, text)
	targets := map[string]string{}
	for _, p := range pins {
		if p.source == "unreadable" {
			return text, fmt.Errorf("%s: cannot read Go module declarations", file)
		}
		v, ok := latest[p.name]
		if !ok {
			continue
		}
		if p.source != "" || !canonicalGo(p.name) {
			return text, fmt.Errorf("%s: %s has an overridden or unverified source", file, p.name)
		}
		if !validGoRelease(v) || !validGoRelease(p.version) {
			return text, fmt.Errorf("%s: %s needs a canonical Go version", file, p.name)
		}
		if _, duplicate := targets[p.name]; duplicate {
			return text, fmt.Errorf("%s: duplicate requirement for %s", file, p.name)
		}
		targets[p.name] = v
	}
	if len(targets) == 0 {
		return text, nil
	}

	var edits []goEdit
	found := map[string]bool{}
	section, offset := "", 0
	for line := range strings.SplitAfterSeq(text, "\n") {
		tokens, _, err := goModLine(line)
		if err != nil {
			return text, fmt.Errorf("%s: %w", file, err)
		}
		word := func(i int) string { return tokens[i].value }
		if len(tokens) > 0 {
			if word(0) == ")" {
				section = ""
			} else if len(tokens) == 2 && word(1) == "(" {
				section = word(0)
			} else {
				mode, n := section, 0
				if mode == "" {
					mode, n = word(0), 1
				}
				if mode == "require" && len(tokens) > n {
					name := word(n)
					if v, ok := targets[name]; ok {
						if len(tokens) != n+2 || found[name] {
							return text, fmt.Errorf("%s: ambiguous requirement for %s", file, name)
						}
						found[name] = true
						p := tokens[n+1]
						if p.quote != 0 {
							v = string(p.quote) + v + string(p.quote)
						}
						edits = append(edits, goEdit{offset + p.start, offset + p.end, v})
					}
				}
			}
		}
		offset += len(line)
	}
	if len(found) != len(targets) {
		return text, fmt.Errorf("%s: could not locate all Go requirements", file)
	}
	return applyGoEdits(text, edits), nil
}

// gateStringSpans locates TOML strings without changing their spelling. The
// TOML parser below validates syntax and identifies whether each is executable.
func gateStringSpans(text string) [][2]int {
	var spans [][2]int
	for i := 0; i < len(text); {
		switch text[i] {
		case '#':
			for i < len(text) && text[i] != '\n' {
				i++
			}
		case '"', '\'':
			start, quote := i, text[i]
			n := 1
			if i+2 < len(text) && text[i+1] == quote && text[i+2] == quote {
				n = 3
			}
			i += n
			for i < len(text) {
				if quote == '"' && text[i] == '\\' {
					i += 2
					continue
				}
				if text[i] == quote && i+n <= len(text) && text[i:i+n] == strings.Repeat(string(quote), n) {
					i += n
					spans = append(spans, [2]int{start, i})
					break
				}
				i++
			}
		default:
			i++
		}
	}
	return spans
}

func hasGateCommand(value any, key, sentinel string) bool {
	switch v := value.(type) {
	case map[string]any:
		for k, x := range v {
			if hasGateCommand(x, k, sentinel) {
				return true
			}
		}
	case []any:
		for _, x := range v {
			if hasGateCommand(x, key, sentinel) {
				return true
			}
		}
	case string:
		switch key {
		case "cmd", "setup", "b", "build", "tests", "package":
			return v == sentinel
		}
	}
	return false
}

func refreshGoTools(file, text string, latest map[string]string) (string, error) {
	if _, err := discover.ParseTOML(text); err != nil {
		return text, fmt.Errorf("%s: invalid TOML: %w", file, err)
	}
	var edits []goEdit
	for _, span := range gateStringSpans(text) {
		raw := text[span[0]:span[1]]
		if !strings.Contains(raw, "github.com/") {
			continue
		}
		decoded, err := discover.ParseTOML("cmd = " + raw)
		if err != nil {
			return text, fmt.Errorf("%s: cannot decode tool string: %w", file, err)
		}
		cmd, _ := decoded["cmd"].(string)
		matches := goToolMatches(cmd)
		if len(matches) == 0 {
			continue
		}
		// A sentinel lets the maintained parser establish the key of this
		// particular token, including inline tables and multiline arrays.
		sentinel := "__gate_pin_token__"
		for strings.Contains(text, sentinel) {
			sentinel += "_"
		}
		annotated := text[:span[0]] + strconv.Quote(sentinel) + text[span[1]:]
		doc, err := discover.ParseTOML(annotated)
		if err != nil {
			return text, fmt.Errorf("%s: cannot identify tool command: %w", file, err)
		}
		if !hasGateCommand(doc, "", sentinel) {
			continue
		}
		pairs := []string{}
		seen := map[string]bool{}
		for _, m := range matches {
			name, old := m[1], m[2]
			v, ok := latest[name]
			if !ok {
				continue
			}
			if !canonicalGo(name) || !validGoRelease(v) {
				return text, fmt.Errorf("%s: %s needs a canonical Go release", file, name)
			}
			from, count := name+"@"+old, 0
			if seen[from] {
				continue
			}
			seen[from] = true
			for _, other := range matches {
				if other[1] == name && other[2] == old {
					count++
				}
			}
			// A version also occurring in a comment or argument must never
			// be rewritten. Escaped spellings require manual correction.
			if strings.Count(raw, from) != count {
				return text, fmt.Errorf("%s: ambiguous or escaped tool pin %s", file, name)
			}
			pairs = append(pairs, from, name+"@"+v)
		}
		if len(pairs) != 0 {
			updated := strings.NewReplacer(pairs...).Replace(raw)
			if updated != raw {
				edits = append(edits, goEdit{span[0], span[1], updated})
			}
		}
	}
	return applyGoEdits(text, edits), nil
}
