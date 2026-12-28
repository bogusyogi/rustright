package main

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Swift declarations and their exact version spans. Keep the spans in the
// original bytes so comments, line endings and unrelated packages survive.
type swiftPinSpan struct {
	pin
	start, end int
}

type swiftToken struct {
	text       string
	start, end int
	quoted     bool
}

func swiftTokens(text string) ([]swiftToken, bool) {
	var tokens []swiftToken
	for i := 0; i < len(text); {
		start := i
		switch {
		case strings.ContainsRune(" \t\r\n", rune(text[i])):
			i++
		case strings.HasPrefix(text[i:], "//"):
			if n := strings.IndexByte(text[i:], '\n'); n >= 0 {
				i += n
			} else {
				i = len(text)
			}
		case strings.HasPrefix(text[i:], "/*"):
			i += 2
			depth := 1
			for i < len(text) && depth != 0 {
				switch {
				case strings.HasPrefix(text[i:], "/*"):
					depth++
					i += 2
				case strings.HasPrefix(text[i:], "*/"):
					depth--
					i += 2
				default:
					i++
				}
			}
			if depth != 0 {
				return nil, false
			}
		case text[i] == '"' || text[i] == '#':
			// Skip raw and multiline strings as single tokens. They cannot
			// safely be edited as ordinary Swift string literals.
			hashes := 0
			for i < len(text) && text[i] == '#' {
				hashes++
				i++
			}
			if i == len(text) || text[i] != '"' {
				tokens = append(tokens, swiftToken{text[start:i], start, i, false})
				continue
			}
			triple := strings.HasPrefix(text[i:], `"""`)
			width := 1
			if triple {
				width = 3
			}
			i += width
			close := strings.Repeat("\"", width) + strings.Repeat("#", hashes)
			closed := false
			for i < len(text) {
				if strings.HasPrefix(text[i:], close) {
					i += len(close)
					closed = true
					break
				}
				if hashes == 0 && text[i] == '\\' && i+1 < len(text) {
					i += 2
				} else {
					i++
				}
			}
			if !closed {
				return nil, false
			}
			tokens = append(tokens, swiftToken{text[start:i], start, i, hashes == 0 && !triple})
		case text[i] >= 'A' && text[i] <= 'Z' || text[i] >= 'a' && text[i] <= 'z' || text[i] == '_':
			i++
			for i < len(text) && (text[i] >= 'A' && text[i] <= 'Z' || text[i] >= 'a' && text[i] <= 'z' || text[i] >= '0' && text[i] <= '9' || text[i] == '_') {
				i++
			}
			tokens = append(tokens, swiftToken{text[start:i], start, i, false})
		default:
			i++
			tokens = append(tokens, swiftToken{text[start:i], start, i, false})
		}
	}
	return tokens, true
}

func swiftLiteral(t swiftToken) (string, bool) {
	if !t.quoted || strings.Contains(t.text, "\\") {
		return "", false
	}
	v, err := strconv.Unquote(t.text)
	return v, err == nil
}

func isRightKitSwift(s string) bool {
	return strings.EqualFold(strings.TrimSuffix(path.Base(strings.TrimRight(s, "/")), ".git"), "rightkit")
}

func swiftSpan(file, url, version, mode string, start, end int) (swiftPinSpan, bool) {
	source, canonical := swiftSource(url)
	if !canonical && !isRightKitSwift(url) {
		return swiftPinSpan{}, false
	}
	if !canonical || mode != "exact" || !wholeVer.MatchString(version) || start < 0 {
		source = "unsupported Swift declaration: " + source
	}
	return swiftPinSpan{pin{lock: file, kind: "swift", name: "rightkit", version: version, direct: true, source: source}, start, end}, true
}

func swiftPackageSpans(file, text string) []swiftPinSpan {
	tokens, ok := swiftTokens(text)
	if !ok {
		if strings.Contains(strings.ToLower(text), "rightkit") {
			return []swiftPinSpan{{pin: pin{lock: file, kind: "swift", name: "rightkit", direct: true, source: "unreadable Swift declaration"}}}
		}
		return nil
	}
	var spans []swiftPinSpan
	// A URL assigned to a variable cannot be safely rewritten at its use.
	urlVariables := map[string]string{}
	for i := 0; i+3 < len(tokens); i++ {
		if (tokens[i].text == "let" || tokens[i].text == "var") && tokens[i+2].text == "=" {
			if v, ok := swiftLiteral(tokens[i+3]); ok {
				if _, canonical := swiftSource(v); canonical || isRightKitSwift(v) {
					urlVariables[tokens[i+1].text] = v
				}
			}
		}
	}
	for i := 0; i+2 < len(tokens); i++ {
		if tokens[i].text != "." || tokens[i+1].text != "package" || tokens[i+2].text != "(" {
			continue
		}
		url, mode, version := "", "", ""
		start, end, depth := -1, -1, 0
		unsupported := false
		j := i + 3
		for ; j < len(tokens); j++ {
			t := tokens[j]
			if t.text == ")" && depth == 0 {
				break
			}
			if depth == 0 && j+2 < len(tokens) && tokens[j+1].text == ":" {
				value, valid := swiftLiteral(tokens[j+2])
				if (t.text == "url" || t.text == "path") && !valid {
					value = urlVariables[tokens[j+2].text]
					if value == "" && strings.Contains(strings.ToLower(tokens[j+2].text), "rightkit") {
						value = "unresolved RightKit URL"
					}
					if value != "" {
						url, unsupported = value, true
					}
				}
				if valid {
					// Only a complete literal argument can be edited safely.
					literal := j+3 < len(tokens) && (tokens[j+3].text == "," || tokens[j+3].text == ")")
					switch t.text {
					case "url", "path":
						url = value
						unsupported = unsupported || !literal
					case "exact", "from", "revision", "branch":
						unsupported = unsupported || !literal || mode != ""
						mode, version = t.text, value
						start, end = tokens[j+2].start+1, tokens[j+2].end-1
					}
				}
			}
			switch t.text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth--
			}
		}
		if j == len(tokens) || unsupported {
			start = -1
		}
		if span, found := swiftSpan(file, url, version, mode, start, end); found {
			spans = append(spans, span)
		}
		i = j
	}
	return spans
}

// yamlSwiftScalar extracts a plain or quoted scalar, excluding a trailing
// comment. Positions refer to the content inside quotes when present.
func yamlSwiftScalar(line string, offset int) (string, int, int) {
	left := len(line) - len(strings.TrimLeft(line, " \t"))
	right := len(strings.TrimRight(line, " \t\r"))
	if left >= right {
		return "", -1, -1
	}
	q := byte(0)
	if line[left] == '"' || line[left] == '\'' {
		q = line[left]
		for i := left + 1; i < right; i++ {
			if line[i] == q {
				return line[left+1 : i], offset + left + 1, offset + i
			}
			if line[i] == '\\' && q == '"' {
				i++
			}
		}
		return "", -1, -1
	}
	for i := left; i < right; i++ {
		if line[i] == '#' && i > left && (line[i-1] == ' ' || line[i-1] == '\t') {
			right = len(strings.TrimRight(line[:i], " \t"))
			break
		}
	}
	return line[left:right], offset + left, offset + right
}

func swiftXcodeSpans(file, text string) []swiftPinSpan {
	var spans []swiftPinSpan
	var name, url, mode, version string
	start, end := -1, -1
	inPackages, packageIndent, fieldIndent := false, -1, -1
	flush := func() {
		if name != "" {
			if span, found := swiftSpan(file, url, version, mode, start, end); found {
				spans = append(spans, span)
			} else if strings.EqualFold(name, "rightkit") || strings.EqualFold(name, "rightkitswift") {
				spans = append(spans, swiftPinSpan{pin: pin{lock: file, kind: "swift", name: "rightkit", version: version, direct: true, source: "unsupported Swift repository: " + url}})
			}
		}
		name, url, mode, version = "", "", "", ""
		start, end, fieldIndent = -1, -1, -1
	}
	offset := 0
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		trim := strings.TrimSpace(line)
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if trim != "" && !strings.HasPrefix(trim, "#") {
			if indent == 0 {
				flush()
				key, value, found := strings.Cut(trim, ":")
				if found && key == "packages" && strings.HasPrefix(strings.TrimSpace(value), "{") && strings.Contains(strings.ToLower(value), "rightkit") {
					spans = append(spans, swiftPinSpan{pin: pin{lock: file, kind: "swift", name: "rightkit", direct: true, source: "unsupported Swift packages mapping"}})
				}
				inPackages = found && key == "packages" && (strings.TrimSpace(value) == "" || strings.HasPrefix(strings.TrimSpace(value), "#"))
				packageIndent = -1
			} else if inPackages {
				if packageIndent < 0 {
					packageIndent = indent
				}
				if indent == packageIndent {
					flush()
					key, _, ok := strings.Cut(trim, ":")
					if ok {
						name = yamlScalar(key)
					}
				} else if name != "" {
					if fieldIndent < 0 {
						fieldIndent = indent
					}
					key, value, ok := strings.Cut(line[indent:], ":")
					if ok && indent == fieldIndent {
						scalar, a, b := yamlSwiftScalar(value, offset+indent+len(key)+1)
						switch strings.TrimSpace(key) {
						case "url":
							url = scalar
						case "exactVersion", "from", "branch", "revision":
							mode, version, start, end = strings.TrimSpace(key), scalar, a, b
							if mode == "exactVersion" {
								mode = "exact"
							}
						}
					}
				}
			}
		}
		offset += len(raw) + 1
	}
	flush()
	return spans
}

func swiftSpans(file, text string) []swiftPinSpan {
	switch path.Base(file) {
	case "Package.swift":
		return swiftPackageSpans(file, text)
	case "project.yml", "project.yaml":
		return swiftXcodeSpans(file, text)
	case "project.pbxproj":
		return swiftPBXSpans(file, text)
	}
	return nil
}

func swiftDeclarations(file, text string) []pin {
	var pins []pin
	for _, span := range swiftSpans(file, text) {
		pins = append(pins, span.pin)
	}
	return pins
}

func refreshSwiftDeclarations(file, text string, latest map[string]string) (string, error) {
	spans := swiftSpans(file, text)
	source := ""
	for _, span := range spans {
		if _, ok := rightKitSwiftURL(span.source); !ok || span.start < 0 || span.end < span.start {
			return text, fmt.Errorf("%s: cannot update %s: %s", file, span.name, span.source)
		}
		if source != "" && source != span.source {
			return text, fmt.Errorf("%s: multiple RightKit Swift repositories require separate releases", file)
		}
		source = span.source
		v := latest[span.name]
		if !wholeVer.MatchString(v) || strings.ContainsAny(v, "-+") {
			return text, fmt.Errorf("%s: no stable release for %s", file, span.name)
		}
	}
	for i := len(spans) - 1; i >= 0; i-- {
		span := spans[i]
		text = text[:span.start] + latest[span.name] + text[span.end:]
	}
	return text, nil
}

// Xcode stores the generated package requirement as a nested dictionary.
// Parse only dictionary fields, keeping offsets into the original project.
type pbxField struct{ lo, hi int }

func pbxFields(tokens []swiftToken, open, close int, pairs map[int]int) (map[string]pbxField, bool) {
	fields := map[string]pbxField{}
	valid := true
	for i := open + 1; i < close; {
		if i+2 >= close || tokens[i+1].text != "=" {
			return fields, false
		}
		key, lo := tokens[i].text, i+2
		i = lo
		for i < close && tokens[i].text != ";" {
			if end, ok := pairs[i]; ok && end > i {
				i = end + 1
			} else {
				i++
			}
		}
		if i == close || i == lo {
			return fields, false
		}
		if _, duplicate := fields[key]; duplicate {
			valid = false
		} else {
			fields[key] = pbxField{lo, i}
		}
		i++
	}
	return fields, valid
}

func pbxScalar(text string, tokens []swiftToken, field pbxField) (string, int, int) {
	if field.lo < 0 || field.hi <= field.lo || field.hi > len(tokens) {
		return "", -1, -1
	}
	first, last := tokens[field.lo], tokens[field.hi-1]
	if field.hi == field.lo+1 && first.quoted {
		if s, ok := swiftLiteral(first); ok {
			return s, first.start + 1, first.end - 1
		}
		return "", -1, -1
	}
	raw := text[first.start:last.end]
	if strings.ContainsAny(raw, " \t\r\n{}[]()=;\"'") {
		return "", -1, -1
	}
	return raw, first.start, last.end
}

func swiftPBXSpans(file, text string) []swiftPinSpan {
	unsupported := func() swiftPinSpan {
		return swiftPinSpan{pin: pin{lock: file, kind: "swift", name: "rightkit", direct: true, source: "unreadable Xcode package reference"}}
	}
	tokens, ok := swiftTokens(text)
	if !ok {
		if strings.Contains(strings.ToLower(text), "rightkit") && strings.Contains(text, "XCRemoteSwiftPackageReference") {
			return []swiftPinSpan{unsupported()}
		}
		return nil
	}
	pairs := map[int]int{}
	var stack []int
	for i, token := range tokens {
		switch token.text {
		case "{":
			stack = append(stack, i)
		case "}":
			if len(stack) == 0 {
				ok = false
				continue
			}
			open := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			pairs[open], pairs[i] = i, open
		}
	}
	if !ok || len(stack) != 0 {
		if strings.Contains(strings.ToLower(text), "rightkit") && strings.Contains(text, "XCRemoteSwiftPackageReference") {
			return []swiftPinSpan{unsupported()}
		}
		return nil
	}
	var spans []swiftPinSpan
	for open, close := range pairs {
		if close < open {
			continue
		}
		fields, valid := pbxFields(tokens, open, close, pairs)
		isa, _, _ := pbxScalar(text, tokens, fields["isa"])
		if isa != "XCRemoteSwiftPackageReference" {
			continue
		}
		url, _, _ := pbxScalar(text, tokens, fields["repositoryURL"])
		req, found := fields["requirement"]
		var requirement map[string]pbxField
		if found && req.lo < req.hi && tokens[req.lo].text == "{" {
			if end, exists := pairs[req.lo]; exists && end == req.hi-1 && end < close {
				var good bool
				requirement, good = pbxFields(tokens, req.lo, end, pairs)
				valid = valid && good
			} else {
				valid = false
			}
		} else {
			valid = false
		}
		kind, _, _ := pbxScalar(text, tokens, requirement["kind"])
		version, start, end := pbxScalar(text, tokens, requirement["version"])
		mode := ""
		if valid && kind == "exactVersion" {
			mode = "exact"
		}
		if span, found := swiftSpan(file, url, version, mode, start, end); found {
			spans = append(spans, span)
		} else if url == "" && strings.Contains(strings.ToLower(text[tokens[open].start:tokens[close].end]), "rightkit") {
			spans = append(spans, unsupported())
		}
	}
	// Map iteration has no order. Edits must run from the end of the file.
	slices.SortFunc(spans, func(a, b swiftPinSpan) int { return a.start - b.start })
	return spans
}

// For annotated release tags the peeled object is the commit. The hash before
// the unpeeled ref names the tag itself and cannot be used in a resolved lock.
var publishedTag = regexp.MustCompile("([0-9a-f]{40}) refs/tags/v?((?:trw-)?[0-9]+[.][0-9]+[.][0-9]+[0-9A-Za-z.+-]*)(\\^\\{\\})?[\\n\\x00]")

func tagCommits(raw []byte) map[string]string {
	commits := map[string]string{}
	for _, m := range publishedTag.FindAllStringSubmatch(string(raw), -1) {
		if m[3] != "" || commits[m[2]] == "" {
			commits[m[2]] = m[1]
		}
	}
	return commits
}

// RightKit publishes its Tauri patch independently of the unprefixed
// Swift/FFI releases. Both series can appear in a single consumer.
func gitTagNumber(s string) string {
	if strings.HasPrefix(s, "trw-") {
		return strings.TrimPrefix(s, "trw-")
	}
	return strings.TrimPrefix(s, "v")
}

func rightKitGitTag(source string) (string, string, bool) {
	url, tail, tagged := strings.Cut(source, "?tag=")
	tag, rev, hash := strings.Cut(tail, "#")
	origin, ok := swiftSource(strings.TrimPrefix(url, "git+"))
	return origin, tag, ok && strings.HasPrefix(url, "git+") && tagged && hash && len(rev) == 40 && fullRevision.MatchString(rev) && wholeVer.MatchString(gitTagNumber(tag))
}

// A SwiftPM v2/v3 pin must move both the release and its actual commit.
// Preserve all other packages and leave unknown formats untouched.
func refreshSwiftLock(text string, rows []M) (string, error) {
	var doc struct {
		Version int
		Pins    []struct {
			Identity, Location string
			State              json.RawMessage
		}
	}
	if len(rows) != 1 || json.Unmarshal([]byte(text), &doc) != nil || doc.Version < 2 || doc.Version > 3 {
		return text, fmt.Errorf("unsupported or ambiguous Swift resolution")
	}
	release, rev := str(rows[0], "latest"), str(rows[0], "latest_revision")
	if !wholeVer.MatchString(release) || len(rev) != 40 || !fullRevision.MatchString(rev) {
		return text, fmt.Errorf("no verified release tag commit")
	}
	for _, item := range doc.Pins {
		if !strings.EqualFold(item.Identity, "rightkit") {
			continue
		}
		if _, ok := swiftSource(item.Location); !ok {
			return text, fmt.Errorf("unverified package repository")
		}
		raw := string(item.State)
		state, err := npmDocument(raw)
		if err != nil || len(state.fields) != 2 || strings.Count(text, raw) != 1 {
			return text, fmt.Errorf("ambiguous Swift resolution state")
		}
		updated := raw
		for j := len(state.fields) - 1; j >= 0; j-- {
			entry := state.fields[j]
			value, ok := entry.val.value.(string)
			if !ok {
				return text, fmt.Errorf("invalid Swift resolution")
			}
			var next string
			switch entry.key {
			case "version":
				if value != str(rows[0], "locked") {
					return text, fmt.Errorf("version changed during refresh")
				}
				next = release
			case "revision":
				next = rev
			default:
				return text, fmt.Errorf("not a release-tagged Swift dependency")
			}
			updated = updated[:entry.val.start] + strconv.Quote(next) + updated[entry.val.end:]
		}
		return strings.Replace(text, raw, updated, 1), nil
	}
	return text, fmt.Errorf("missing Swift resolution")
}
