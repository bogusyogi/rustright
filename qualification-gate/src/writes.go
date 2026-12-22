// The gate's own block on writes to a folder a run works in. Adrian, 22 December 2026: "any agent that tries to write inside … automatically
// gets a block so it has to either cancel the job … or it has to let the job finish", and "the gate has to have it's own prevention for this".
// Claude and Codex ask `gate _hook` before each edit and each shell command; `gate version --install-bin` and `gate standin block` put it in
// their settings. It reads the records of the runs that go on now, so nothing stays blocked when a run ends or dies. A shell command is
// judged by what it says: a program that writes without saying so is caught by the comparison after the step, and that run stores no pass.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

const hookTools = "^(Edit|Write|MultiEdit|NotebookEdit|Bash|PowerShell|shell|shell_command|apply_patch)$"

var (
	patchFile   = regexp.MustCompile(`(?m)^\*\*\* (?:(?:Add|Update|Delete) File|Move to): (.+?)\r?$`)
	hereDoc     = regexp.MustCompile(`(?:^|[^<])<<-?\s*\\?['"]?(\w+)['"]?`)
	msysDisk    = regexp.MustCompile(`^/([A-Za-z])(/|$)`)
	codeLiteral = regexp.MustCompile(`"([^"\n]+)"|'([^'\n]+)'`)
	codeWrites  = regexp.MustCompile(`open\([^)\n]*,\s*(?:mode\s*=\s*)?['"][rb]*[wax+]|write_(?:text|bytes)|(?:write|append)File|createWriteStream|shutil\.|os\.(?:remove|rename|replace|unlink|rmdir|makedirs|mkdir)|\.unlink\(|(?:unlink|rename|rm|cp|mkdir|copyFile)(?:Sync)?\(`)
	gitWrites   = strings.Fields("checkout switch restore reset pull merge rebase stash apply am cherry-pick revert clean rm mv submodule sparse-checkout read-tree checkout-index")
	allWrite    = strings.Fields("rm rmdir unlink shred trash mv move ren tee touch mkdir del erase rd md remove-item move-item rename-item")
	firstWrites = strings.Fields("set-content add-content clear-content out-file")
	remotePath  = regexp.MustCompile(`^[\w.@-]{2,}:`)
	lastWrites  = strings.Fields("ln truncate chmod cp copy install rsync ditto xcopy robocopy copy-item")
	codeRunners = regexp.MustCompile(`^(python[\d.]*|py|node|deno|bun|ruby|perl|php)$`)
	inPlace     = regexp.MustCompile(`^(-[a-zA-Z]*i\S*|--in-place\S*|-w|--write|--fix)$`)
	managers    = strings.Fields("npm pnpm yarn bun pip pip3 uv")
	installs    = strings.Fields("install i ci add remove rm uninstall update up upgrade dedupe link unlink import sync")
)

// cmdHook answers an agent's PreToolUse question: exit 2 with the reason, which both Claude and Codex take as a refusal, or 0. What it cannot read it lets pass.
func cmdHook(in io.Reader) int {
	live := liveRuns("running")
	var ask struct {
		Cwd   string         `json:"cwd"`
		Tool  string         `json:"tool_name"`
		Input map[string]any `json:"tool_input"`
	}
	if raw, err := io.ReadAll(in); len(live) == 0 || err != nil || json.Unmarshal(raw, &ask) != nil {
		return exitOK
	}
	if ask.Cwd == "" {
		ask.Cwd, _ = os.Getwd()
	}
	var paths []string
	for _, key := range []string{"file_path", "notebook_path", "path"} {
		if path, _ := ask.Input[key].(string); path != "" {
			paths = append(paths, resolveIn(ask.Cwd, path))
		}
	}
	for _, key := range []string{"command", "cmd", "input", "patch"} {
		text, _ := ask.Input[key].(string)
		if list, ok := ask.Input[key].([]any); ok { // Codex gives a command as its arguments: a shell, its flag and the text
			words := []string{}
			for _, word := range list {
				words = append(words, fmt.Sprint(word))
			}
			text = words[max(0, len(words)-1)]
			if len(words) < 3 || !strings.HasPrefix(words[1], "-") {
				text = strings.Join(words, " ")
			}
		}
		for _, m := range patchFile.FindAllStringSubmatch(text, -1) {
			paths = append(paths, resolveIn(ask.Cwd, m[1]))
		}
		if ask.Tool != "apply_patch" {
			paths = append(paths, shellWrites(text, ask.Cwd)...)
		}
	}
	for _, path := range paths {
		if rec := holds(live, path); rec != nil {
			eprint(heldBy(rec, path))
			return exitUsage
		}
	}
	return exitOK
}

func heldBy(rec M, path string) string {
	id := str(rec, "run_id")
	return fmt.Sprintf("gate: gate %s is running in %s, and nothing may write there until it ends (%s). Let it finish: gate status %s. Or stop it, make the change and run it again: gate cancel %s",
		str(rec, "route"), str(rec, "folder"), path, id, id)
}

// holds is the run that works in the checkout a path is in, or nil. Legion's notes are no part of what a run reads, and a worktree inside the folder is one of its own.
func holds(live []M, path string) M {
	path = realPath(path)
	same := func(s string) string {
		return either(runtime.GOOS == "linux", s, strings.ToLower(s)) + string(filepath.Separator)
	}
	for _, rec := range live {
		folder := same(str(rec, "folder"))
		if under, ok := strings.CutPrefix(same(path), folder); ok && !slices.Contains(strings.Split(under, string(filepath.Separator)), ".legion") {
			if slices.ContainsFunc(runsIn(path), func(r M) bool { return str(r, "run_id") == str(rec, "run_id") }) {
				return rec
			}
		}
	}
	return nil
}

func resolveIn(dir, path string) string {
	if m := msysDisk.FindStringSubmatch(path); m != nil && runtime.GOOS == "windows" { // as Git Bash writes D:\
		path = m[1] + ":/" + path[min(len(path), 3):]
	}
	if rest, ok := strings.CutPrefix(path, "~"); ok && (rest == "" || strings.ContainsAny(rest[:1], `/\`)) {
		user, _ := os.UserHomeDir()
		path = user + rest
	}
	if path = filepath.FromSlash(path); !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	return path
}

// shellWrites is the paths a shell command says it writes, begun in a folder.
func shellWrites(text, at string) (paths []string) {
	var lines, bodies []string
	all := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i := 0; i < len(all); i++ { // a here-document is no command, but may be a program
		lines = append(lines, all[i])
		for _, m := range hereDoc.FindAllStringSubmatch(all[i], -1) {
			if n := slices.IndexFunc(all[i+1:], func(line string) bool { return strings.TrimSpace(line) == m[1] }); n >= 0 {
				bodies = append(bodies, strings.Join(all[i+1:i+1+n], "\n"))
				i += n + 1
			}
		}
	}
	add := func(names ...string) {
		for _, name := range names {
			if name != "" && !strings.ContainsAny(name[:1], "$&") && name != "/dev/null" && !strings.EqualFold(name, "nul") && !remotePath.MatchString(name) {
				paths = append(paths, resolveIn(at, name))
			}
		}
	}
	runs := func(code string) {
		if !codeWrites.MatchString(code) {
			return
		}
		for _, m := range codeLiteral.FindAllStringSubmatch(code, -1) {
			if name := resolveIn(at, m[1]+m[2]); len(name) < 1024 && strings.ContainsAny(m[1]+m[2], `./\`) && exists(filepath.Dir(name)) {
				paths = append(paths, name)
			}
		}
	}
	for _, words := range statements(strings.Join(lines, "\n")) {
		var args, plain []string
		for i := 0; i < len(words); i++ {
			if to := strings.TrimLeft(words[i], "012&"); (to == ">" || to == ">>" || to == ">|") && i+1 < len(words) {
				i++
				add(words[i])
			} else if to != "<" && to != "<<" && to != "<<<" {
				args = append(args, words[i])
			}
		}
		for len(args) > 0 && (strings.Contains(args[0], "=") || strings.HasPrefix(args[0], "-") || slices.Contains([]string{"sudo", "env", "command", "exec", "nohup", "time", "xargs", "then", "do", "else", "if", "!", "{", "&"}, args[0])) {
			args = args[1:]
		}
		if len(args) == 0 {
			continue
		}
		verb := strings.TrimSuffix(strings.ToLower(filepath.Base(filepath.FromSlash(args[0]))), ".exe")
		for _, arg := range args[1:] {
			if !strings.HasPrefix(arg, "-") {
				plain = append(plain, arg)
			}
		}
		first := either(len(plain) > 0, append(plain, "")[0], "")
		edits := slices.ContainsFunc(args[1:], inPlace.MatchString)
		switch {
		case (verb == "cd" || verb == "pushd" || verb == "set-location") && first != "" && !strings.HasPrefix(first, "$"):
			at = resolveIn(at, first)
		case verb == "git":
			dir, sub := at, args[1:]
			for len(sub) > 1 && strings.HasPrefix(sub[0], "-") {
				if sub[0] == "-C" {
					dir = resolveIn(dir, sub[1])
				}
				sub = sub[either(sub[0] == "-C" || sub[0] == "-c", 2, 1):]
			}
			if len(sub) > 0 && slices.Contains(gitWrites, sub[0]) && !(sub[0] == "stash" && len(sub) > 1 && (sub[1] == "list" || sub[1] == "show")) {
				paths = append(paths, dir)
			}
		case slices.Contains(allWrite, verb):
			add(plain...)
		case slices.Contains(firstWrites, verb):
			add(first)
		case verb == "new-item":
			add(slices.DeleteFunc(plain, func(s string) bool { return strings.EqualFold(s, "file") || strings.EqualFold(s, "directory") })...)
		case slices.Contains(lastWrites, verb) && len(plain) > 0:
			add(plain[len(plain)-1])
		case verb == "patch", slices.Contains(managers, verb) && slices.Contains(installs, first), verb == "cargo" && slices.Contains([]string{"fmt", "add", "remove", "update", "fix"}, first):
			add(".")
		case verb == "find" && (slices.Contains(args, "-delete") || slices.Contains(args, "-exec")):
			add(either(first == "", ".", first))
		case slices.Contains([]string{"sh", "bash", "zsh", "dash", "pwsh", "powershell", "eval"}, verb) && len(args) > 1:
			paths = append(paths, shellWrites(args[len(args)-1], at)...)
		case codeRunners.MatchString(verb) && !edits:
			runs(strings.Join(append(bodies, args[1:]...), "\n"))
		case edits && slices.Contains([]string{"sed", "gsed", "perl", "ruby", "gofmt", "goimports", "prettier", "eslint", "biome", "ruff", "black"}, verb):
			for _, name := range plain {
				if exists(resolveIn(at, name)) { // the others are its script
					add(name)
				}
			}
			if strings.ContainsAny(strings.Join(plain, " "), "*$") {
				add(".")
			}
		}
	}
	return paths
}

// statements splits a shell text into its commands, and each into words: quotes taken off, a redirection a word of its own.
func statements(text string) (out [][]string) {
	var words []string
	var word strings.Builder
	open, quote := false, rune(0)
	end := func() {
		if open {
			words = append(words, word.String())
		}
		open = false
		word.Reset()
	}
	chars := []rune(text)
	for i := 0; i < len(chars); i++ {
		switch c := chars[i]; {
		case quote != 0 && c == quote:
			quote = 0
		case quote != 0:
			word.WriteRune(c)
		case c == '\'' || c == '"':
			quote, open = c, true
		case c == '\\' && runtime.GOOS != "windows" && i+1 < len(chars):
			if i++; chars[i] != '\n' {
				word.WriteRune(chars[i])
				open = true
			}
		case c == '#' && !open:
			for i+1 < len(chars) && chars[i+1] != '\n' {
				i++
			}
		case c == '>' || c == '<':
			if s := word.String(); open && strings.Trim(s, "012&") != "" {
				end()
			}
			for ; i < len(chars) && (chars[i] == '>' || chars[i] == '<' || chars[i] == '|' && chars[i-1] == '>'); i++ {
				word.WriteRune(chars[i])
			}
			open = true
			end()
			i--
		case c == '&' && i+1 < len(chars) && chars[i+1] == '>', c == '&' && len(words) > 0 && !open && strings.HasSuffix(words[len(words)-1], ">"):
			word.WriteRune(c)
			open = true
		case strings.ContainsRune(";|&\n()`", c):
			end()
			if len(words) > 0 {
				out = append(out, words)
			}
			words = nil
		case c == ' ' || c == '\t' || c == '\r':
			end()
		default:
			word.WriteRune(c)
			open = true
		}
	}
	end()
	return append(out, words)
}

// hookFile is where the agent whose folder this is keeps its hooks, or "".
func hookFile(dir string) string {
	switch strings.TrimPrefix(filepath.Base(dir), ".") {
	case "claude":
		return filepath.Join(dir, "settings.json")
	case "codex":
		return filepath.Join(dir, "hooks.json")
	}
	return ""
}

// agentFolders is the settings folders of the agents this user has.
func agentFolders() []string {
	user, _ := os.UserHomeDir()
	return slices.DeleteFunc([]string{filepath.Join(user, ".claude"), filepath.Join(user, ".codex")}, func(dir string) bool { return user == "" || !isDir(dir) })
}

// hookIn says whether an agent's settings ask a gate that is there.
func hookIn(file string) bool {
	m := hookEntry.FindStringSubmatch(readText(file))
	if m == nil {
		return false
	}
	command, err := strconv.Unquote(`"` + m[1] + `"`)
	return err == nil && isFile(filepath.FromSlash(strings.Trim(command, `"`)))
}

var hookEntry = regexp.MustCompile(`,?\s*\{\s*"matcher":\s*"` + regexp.QuoteMeta(hookTools) + `",\s*"hooks":\s*\[\s*\{\s*"type":\s*"command",\s*"command":\s*"((?:[^"\\]|\\.)*) _hook",\s*"timeout":\s*\d+\s*\}\s*\]\s*\}`)

// setHook puts the gate's question last among an agent's PreToolUse hooks, or takes it out. The rest of the file keeps its bytes: Codex trusts a hook by its place in the list.
func setHook(file, self string) error {
	if real, err := filepath.EvalSymlinks(file); err == nil {
		file = real
	}
	was, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	text := hookEntry.ReplaceAll(was, nil)
	text = regexp.MustCompile(`("PreToolUse":\s*\[)\s*,`).ReplaceAll(text, []byte("$1"))
	if self != "" {
		if len(bytes.TrimSpace(text)) == 0 {
			text = []byte("{}\n")
		}
		command, _ := json.Marshal(strconv.Quote(filepath.ToSlash(self)) + " _hook")
		entry := `{"matcher": "` + hookTools + `", "hooks": [{"type": "command", "command": ` + string(command) + `, "timeout": 20}]}`
		if text, err = jsonAppend(text, entry, "hooks", "PreToolUse"); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
	}
	if bytes.Equal(text, was) {
		return nil
	}
	if !json.Valid(text) {
		return fmt.Errorf("%s: could not add the hook to it", file)
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(file); err == nil {
		mode = info.Mode().Perm()
	}
	if err := writeBytes(file, text); err != nil {
		return err
	}
	return os.Chmod(file, mode)
}

// jsonAppend adds a value at the end of the list that keys lead to, and the keys that are not there yet.
func jsonAppend(text []byte, value string, keys ...string) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(text))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, fmt.Errorf("it is no JSON object")
	}
	insert := func(more string, first bool) []byte {
		at := int(dec.InputOffset())
		return slices.Concat(text[:at], []byte(either(first, "", ", ")+more), text[at:])
	}
	for depth := 0; depth < len(keys); depth++ {
		found, empty := false, true
		for dec.More() {
			empty = false
			key, err := dec.Token()
			if err != nil {
				return nil, err
			}
			if found = key == any(keys[depth]); found {
				break
			}
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, err
			}
		}
		if !found {
			for i := len(keys) - 1; i >= depth; i-- {
				value = strconv.Quote(keys[i]) + ": " + either(i == len(keys)-1, "["+value+"]", "{"+value+"}")
			}
			return insert(value, empty), nil
		}
		want := json.Delim(either(depth == len(keys)-1, '[', '{'))
		if t, err := dec.Token(); err != nil || t != want {
			return nil, fmt.Errorf("its %s is not what it should be", keys[depth])
		}
	}
	first := true
	for dec.More() {
		first = false
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, err
		}
	}
	return insert(value, first), nil
}
