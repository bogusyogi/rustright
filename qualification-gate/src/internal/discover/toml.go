package discover

// A minimal TOML reader for .gate.toml: comments, strings (basic and literal, also of many lines), booleans, integers, floats, arrays
// that may span lines, inline tables, [table], [[array of tables]] and dotted keys. Anything else is refused, not guessed.

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

type tomlParser struct {
	s    string
	i    int
	root map[string]any
	cur  map[string]any
	seen map[string]bool // tables written with a [header], by path
}

var tomlFloat = regexp.MustCompile(`^[+-]?[0-9][0-9_]*(\.[0-9][0-9_]*)?([eE][+-]?[0-9][0-9_]*)?$`)

// ParseTOML reads a manifest for the gate's standard rules, with the same reader.
func ParseTOML(text string) (map[string]any, error) { return parseTOML(text) }

func parseTOML(text string) (map[string]any, error) {
	p := &tomlParser{s: strings.ReplaceAll(text, "\r\n", "\n"), root: map[string]any{}, seen: map[string]bool{}}
	p.cur = p.root
	for {
		p.skip(true)
		if p.i >= len(p.s) {
			return p.root, nil
		}
		var err error
		if p.s[p.i] == '[' {
			err = p.header()
		} else {
			err = p.pair(p.cur)
		}
		if err == nil {
			err = p.endOfLine()
		}
		if err != nil {
			return nil, fmt.Errorf("line %d: %v", 1+strings.Count(p.s[:min(p.i, len(p.s))], "\n"), err)
		}
	}
}

// skip passes spaces and tabs, and with lines also newlines and comments.
func (p *tomlParser) skip(lines bool) {
	for p.i < len(p.s) {
		switch c := p.s[p.i]; {
		case c == ' ' || c == '\t':
			p.i++
		case lines && c == '\n':
			p.i++
		case c == '#':
			if !lines {
				return
			}
			for p.i < len(p.s) && p.s[p.i] != '\n' {
				p.i++
			}
		default:
			return
		}
	}
}

func (p *tomlParser) endOfLine() error {
	p.skip(false)
	if p.i < len(p.s) && p.s[p.i] == '#' {
		for p.i < len(p.s) && p.s[p.i] != '\n' {
			p.i++
		}
	}
	if p.i < len(p.s) && p.s[p.i] != '\n' {
		return fmt.Errorf("unexpected %q after a value", p.s[p.i])
	}
	return nil
}

func (p *tomlParser) key() (string, error) {
	p.skip(false)
	if p.i >= len(p.s) {
		return "", fmt.Errorf("a key was expected")
	}
	if c := p.s[p.i]; c == '"' || c == '\'' {
		return p.str()
	}
	start := p.i
	for p.i < len(p.s) && (p.s[p.i] == '-' || p.s[p.i] == '_' || p.s[p.i] >= '0' && p.s[p.i] <= '9' ||
		p.s[p.i] >= 'a' && p.s[p.i] <= 'z' || p.s[p.i] >= 'A' && p.s[p.i] <= 'Z') {
		p.i++
	}
	if start == p.i {
		return "", fmt.Errorf("a key was expected, found %q", p.s[start])
	}
	return p.s[start:p.i], nil
}

func (p *tomlParser) dotted() ([]string, error) {
	var parts []string
	for {
		k, err := p.key()
		if err != nil {
			return nil, err
		}
		parts = append(parts, k)
		p.skip(false)
		if p.i < len(p.s) && p.s[p.i] == '.' {
			p.i++
			continue
		}
		return parts, nil
	}
}

// descend walks (and creates) the tables on a path; an array of tables is entered at its last element.
func descend(from map[string]any, path []string) (map[string]any, error) {
	cur := from
	for _, k := range path {
		switch next := cur[k].(type) {
		case nil:
			m := map[string]any{}
			cur[k] = m
			cur = m
		case map[string]any:
			cur = next
		case []any:
			if len(next) == 0 {
				return nil, fmt.Errorf("%q is not a table", k)
			}
			last, ok := next[len(next)-1].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%q is not a table", k)
			}
			cur = last
		default:
			return nil, fmt.Errorf("%q is already a value, not a table", k)
		}
	}
	return cur, nil
}

func (p *tomlParser) header() error {
	array := strings.HasPrefix(p.s[p.i:], "[[")
	p.i++
	if array {
		p.i++
	}
	path, err := p.dotted()
	if err != nil {
		return err
	}
	p.skip(false)
	closer := "]"
	if array {
		closer = "]]"
	}
	if !strings.HasPrefix(p.s[p.i:], closer) {
		return fmt.Errorf("a table header ends with %s", closer)
	}
	p.i += len(closer)
	parent, err := descend(p.root, path[:len(path)-1])
	if err != nil {
		return err
	}
	last, full := path[len(path)-1], strings.Join(path, "\x00")
	if array {
		list, ok := parent[last].([]any)
		if _, exists := parent[last]; exists && !ok {
			return fmt.Errorf("%q is already defined and is not an array of tables", last)
		}
		table := map[string]any{}
		parent[last] = append(list, table)
		p.cur = table
		return nil
	}
	if p.seen[full] {
		return fmt.Errorf("the table [%s] is written twice", strings.Join(path, "."))
	}
	p.seen[full] = true
	if next, exists := parent[last]; exists {
		if _, isTable := next.(map[string]any); !isTable {
			return fmt.Errorf("%q is already defined and is not a table", last)
		}
	}
	p.cur, err = descend(parent, []string{last})
	return err
}

// pair reads key = value into a table.
func (p *tomlParser) pair(into map[string]any) error {
	path, err := p.dotted()
	if err != nil {
		return err
	}
	p.skip(false)
	if p.i >= len(p.s) || p.s[p.i] != '=' {
		return fmt.Errorf("'=' was expected after the key %q", strings.Join(path, "."))
	}
	p.i++
	value, err := p.value()
	if err != nil {
		return err
	}
	table, err := descend(into, path[:len(path)-1])
	if err != nil {
		return err
	}
	if _, twice := table[path[len(path)-1]]; twice {
		return fmt.Errorf("the key %q is set twice", strings.Join(path, "."))
	}
	table[path[len(path)-1]] = value
	return nil
}

func (p *tomlParser) str() (string, error) {
	quote := p.s[p.i]
	if strings.HasPrefix(p.s[p.i:], strings.Repeat(string(quote), 3)) {
		return p.lines(quote)
	}
	p.i++
	return p.until(string(quote))
}

// lines is a string of many lines, between three quotes. The newline after the opening ones is no part of it.
func (p *tomlParser) lines(quote byte) (string, error) {
	p.i += 3
	if strings.HasPrefix(p.s[p.i:], "\n") {
		p.i++
	}
	text, err := p.until(strings.Repeat(string(quote), 3))
	for n := 0; err == nil && n < 2 && p.i < len(p.s) && p.s[p.i] == quote; n++ { // a quote or two may stand right before the closing ones
		text += string(quote)
		p.i++
	}
	return text, err
}

// until reads a string up to its closing quotes.
func (p *tomlParser) until(closing string) (string, error) {
	quote, many := closing[0], len(closing) > 1
	var out strings.Builder
	for p.i < len(p.s) && (many || p.s[p.i] != '\n') {
		c := p.s[p.i]
		if many && c == '\\' && quote == '"' { // a backslash at the end of a line leaves out the newline and the blanks after it
			if rest := strings.TrimLeft(p.s[p.i+1:], " \t"); strings.HasPrefix(rest, "\n") {
				p.i = len(p.s) - len(strings.TrimLeft(rest, " \t\n"))
				continue
			}
		}
		switch {
		case strings.HasPrefix(p.s[p.i:], closing):
			p.i += len(closing)
			return out.String(), nil
		case c == '\\' && quote == '"':
			if p.i+1 >= len(p.s) {
				return "", fmt.Errorf("an unterminated string")
			}
			p.i++
			switch e := p.s[p.i]; e {
			case 'n':
				out.WriteByte('\n')
			case 't':
				out.WriteByte('\t')
			case 'r':
				out.WriteByte('\r')
			case '"', '\\':
				out.WriteByte(e)
			case 'u', 'U':
				n := 4
				if e == 'U' {
					n = 8
				}
				if p.i+n >= len(p.s) {
					return "", fmt.Errorf("a short \\%c escape", e)
				}
				r, err := strconv.ParseUint(p.s[p.i+1:p.i+1+n], 16, 32)
				if err != nil || !utf8.ValidRune(rune(r)) {
					return "", fmt.Errorf("a bad \\%c escape", e)
				}
				out.WriteRune(rune(r))
				p.i += n
			default:
				return "", fmt.Errorf("an unknown escape \\%c", e)
			}
			p.i++
		default:
			out.WriteByte(c)
			p.i++
		}
	}
	return "", fmt.Errorf("an unterminated string")
}

func (p *tomlParser) value() (any, error) {
	p.skip(false)
	if p.i >= len(p.s) {
		return nil, fmt.Errorf("a value was expected")
	}
	switch c := p.s[p.i]; {
	case c == '"' || c == '\'':
		return p.str()
	case c == '[':
		p.i++
		list := []any{}
		for {
			p.skip(true)
			if p.i >= len(p.s) {
				return nil, fmt.Errorf("an unterminated array")
			}
			if p.s[p.i] == ']' {
				p.i++
				return list, nil
			}
			v, err := p.value()
			if err != nil {
				return nil, err
			}
			list = append(list, v)
			p.skip(true)
			if p.i < len(p.s) && p.s[p.i] == ',' {
				p.i++
			} else if p.i >= len(p.s) || p.s[p.i] != ']' {
				return nil, fmt.Errorf("an array's items are separated by commas")
			}
		}
	case c == '{':
		p.i++
		table := map[string]any{}
		for {
			p.skip(true)
			if p.i < len(p.s) && p.s[p.i] == '}' {
				p.i++
				return table, nil
			}
			if err := p.pair(table); err != nil {
				return nil, err
			}
			p.skip(true)
			if p.i < len(p.s) && p.s[p.i] == ',' {
				p.i++
			} else if p.i >= len(p.s) || p.s[p.i] != '}' {
				return nil, fmt.Errorf("an inline table's pairs are separated by commas")
			}
		}
	}
	start := p.i
	for p.i < len(p.s) && !strings.ContainsRune(" \t\n,]}#", rune(p.s[p.i])) {
		p.i++
	}
	word := p.s[start:p.i]
	switch word {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	if n, err := strconv.ParseInt(strings.ReplaceAll(word, "_", ""), 10, 64); err == nil {
		return n, nil
	}
	if tomlFloat.MatchString(word) {
		return strconv.ParseFloat(strings.ReplaceAll(word, "_", ""), 64)
	}
	return nil, fmt.Errorf("%q is not a string, boolean, number, array or table", word)
}
