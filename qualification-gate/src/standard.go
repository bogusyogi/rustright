// The app standard's repository rules, without compiling: `gate standard [repo]`, and the `standard` preflight row,
// which the gate runs in-process over the commit. It reads committed files only and names each rule broken.
package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gate/internal/discover"
)

var (
	stdCompiles  = regexp.MustCompile(`\bcargo\s+(build|test|clippy|check|doc|rustc)\b`)
	stdCargoMeta = regexp.MustCompile(`(?i)\bcargo(\.exe)?\s+(\+\S+\s+)?metadata\b`)
	stdProfile   = regexp.MustCompile(`^\[\s*profile\s*(?:\.\s*([^\]]+?)\s*)?\]\s*(?:#.*)?$`)
	stdWrapper   = regexp.MustCompile(`(?i)sccache|RUSTC_WRAPPER|rustc-wrapper|RUSTC_WORKSPACE_WRAPPER`)
	stdVendored  = regexp.MustCompile(`directory\s*=\s*"([^"]+)"`)
	stdGit       = regexp.MustCompile(`rerun-if-changed=[^"\n]*\.git\b|\bgit\b["',\s]+["']?(rev-parse|describe|log)|GATE_COMMIT|Command::new\(\s*"git"`)
	stdChannel   = regexp.MustCompile(`(?m)^\s*channel\s*=\s*"([^"]*)"`)
	stdParts     = regexp.MustCompile(`(?ms)^\s*components\s*=\s*\[([^\]]*)\]`)
	stdFlags     = regexp.MustCompile(`(?m)^\s*(rustflags|rustdocflags)\s*=|^\s*\[profile[.\]]`)
	stdRerun     = regexp.MustCompile(`cargo::?rerun-if-changed=([^"{}\s)]+|\{[A-Za-z_][A-Za-z0-9_]*\})`)
	stdConst     = regexp.MustCompile(`\bconst\s+([A-Za-z_][A-Za-z0-9_]*)\s*:\s*&(?:'static\s+)?str\s*=\s*"([^"]+)"`)
	stdFetches   = regexp.MustCompile(`\b(?:reqwest|ureq|attohttpc|curl|hyper)::|Command::new\(\s*"(?:curl|wget)(?:\.exe)?"`)
	stdWrites    = regexp.MustCompile(`\bfs::(?:write|copy|create_dir_all|rename)\b|\bFile::create\b|\bOpenOptions\b`)
	stdTarget    = regexp.MustCompile(`\btarget[/\\]+release\b`)
	// R4: an OS signing, notarization or installer builder run directly; @rightkit/release owns them.
	stdBespoke = regexp.MustCompile(`(?i)\bsigntool(\.exe)?\b|\bAzure\.CodeSigning\b|\bxcrun\s+notarytool\b|\bmakensis(\.exe)?\b|\bhdiutil\s+create\b|"signCommand"`)
	// R5: an app declares no package step and no right-release step; discovery derives the unsigned app build and the journeys build.
	stdOwnedStep  = regexp.MustCompile(`\bright-release(?:\.mjs)?(?:["'\s]|$)|\bjourneys-build\b`)
	stdNotScripts = regexp.MustCompile(`(^|/)docs/|\.test\.[a-z]+$|_test\.[a-z]+$|(^|/)tests?/`)
	// Settings that only say what Cargo's release profile already is: they change nothing.
	stdDefaults = map[string]bool{`panic = "unwind"`: true, "opt-level = 3": true, "lto = false": true, "codegen-units = 16": true,
		"debug = false": true, "debug = 0": true, "incremental = false": true, "overflow-checks = false": true, "debug-assertions = false": true}
	stdScripted = map[string]bool{".sh": true, ".bash": true, ".ps1": true, ".psm1": true, ".cmd": true, ".bat": true,
		".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".py": true, ".rs": true, ".yml": true, ".yaml": true, ".json": true}
)

// ownedStep names a package key or a right-release command in a parsed .gate.toml; file lists are not commands.
func ownedStep(node any) string {
	if text, ok := node.(string); ok {
		return strings.TrimSpace(stdOwnedStep.FindString(text))
	}
	list, _ := node.([]any)
	if table, ok := node.(map[string]any); ok {
		for k, item := range table {
			if k == "package" || k == "extra_package" {
				return k
			} else if k != "reads" && k != "extra_reads" && k != "exclude" {
				list = append(list, item)
			}
		}
	}
	for _, item := range list {
		if found := ownedStep(item); found != "" {
			return found
		}
	}
	return ""
}

// standardRulesID is in the row's cache key: raise it when a rule changes what passes.
const standardRulesID = "gate-standard/8"

var stdIncludeCall = regexp.MustCompile(`\binclude!\s*\(([^)]*)\)`)

var stdIncludeBaseline = map[string]int{
	"core/src/lib.rs": 1,
	"crates/rightkit-agent-coding-tools/src/apply_patch/implementation.rs":             2,
	"crates/rightkit-agent-coding-tools/src/background_shell/implementation.rs":        5,
	"crates/rightkit-agent-coding-tools/src/lsp_tool/implementation.rs":                3,
	"crates/rightkit-agent-coding-tools/src/mcp_tools/implementation.rs":               2,
	"crates/rightkit-agent-coding-tools/src/read_file/implementation.rs":               4,
	"crates/rightkit-agent-coding-tools/src/sandbox/implementation.rs":                 2,
	"crates/rightkit-agent-coding-tools/src/schedule_cron_tool/implementation.rs":      4,
	"crates/rightkit-agent-coding-tools/src/shell/implementation.rs":                   6,
	"crates/rightkit-agent-coding-tools/src/task_tools/implementation.rs":              3,
	"crates/rightkit-agent-coding-tools/src/time/implementation.rs":                    4,
	"crates/rightkit-agent-engine-core/src/compactor.rs":                               11,
	"crates/rightkit-agent-engine-core/src/stall_guardrail.rs":                         2,
	"crates/rightkit-agent-server/src/api_benchmarks/surface.rs":                       7,
	"crates/rightkit-agent-server/src/api_command_renderers_impl.rs":                   8,
	"crates/rightkit-agent-server/src/api_contract.rs":                                 10,
	"crates/rightkit-agent-server/src/api_execution/implementation.rs":                 8,
	"crates/rightkit-agent-server/src/api_health.rs":                                   4,
	"crates/rightkit-agent-server/src/api_mcp/surface.rs":                              4,
	"crates/rightkit-agent-server/src/api_permissions.rs":                              4,
	"crates/rightkit-agent-server/src/api_plugins/surface.rs":                          8,
	"crates/rightkit-agent-server/src/api_recipes/surface.rs":                          6,
	"crates/rightkit-agent-server/src/api_remote/implementation.rs":                    7,
	"crates/rightkit-agent-server/src/api_runtime/implementation.rs":                   10,
	"crates/rightkit-agent-server/src/api_runtime/openapi.rs":                          3,
	"crates/rightkit-agent-server/src/api_schedules/implementation.rs":                 6,
	"crates/rightkit-agent-server/src/api_settings.rs":                                 6,
	"crates/rightkit-agent-server/src/api_skills/surface.rs":                           16,
	"crates/rightkit-agent-server/src/api_specs.rs":                                    12,
	"crates/rightkit-agent-server/src/api_specs/evidence_protocol.rs":                  6,
	"crates/rightkit-agent-server/src/api_state.rs":                                    7,
	"crates/rightkit-agent-server/src/api_tool_invocations/surface.rs":                 5,
	"crates/rightkit-agent-server/src/cli_definitions.rs":                              7,
	"crates/rightkit-agent-server/src/doctor.rs":                                       4,
	"crates/rightkit-agent-server/src/hooks.rs":                                        1,
	"crates/rightkit-agent-server/src/learning/surface.rs":                             3,
	"crates/rightkit-agent-server/src/main_runtime.rs":                                 32,
	"crates/rightkit-agent-server/src/main_runtime_run_session.rs":                     2,
	"crates/rightkit-agent-server/src/main_runtime_server.rs":                          1,
	"crates/rightkit-agent-server/src/orchestrator.rs":                                 12,
	"crates/rightkit-agent-server/src/orchestrator/helpers.rs":                         1,
	"crates/rightkit-agent-server/src/scheduler/delivery.rs":                           4,
	"crates/rightkit-agent-server/src/scheduler/execution.rs":                          3,
	"crates/rightkit-bot-messaging/src/telegram_poll.rs":                               4,
	"crates/rightkit-code-audit-engine/src/native_providers/architecture/structure.rs": 2,
	"windows/src/hub_sections_gen.rs":                                                  1,
}

var stdTestBinBaseline = map[string]int{
	"core": 13, "crates/cutright-ui-e2e": 38,
	"crates/rightkit-adapt": 5, "crates/rightkit-agent-coding-tools": 7, "crates/rightkit-agent-engine-protocol": 4,
	"crates/rightkit-agent-orchestration": 14, "crates/rightkit-agent-orchestration-handoff": 6, "crates/rightkit-agent-policy": 6,
	"crates/rightkit-agent-task-journal": 4, "crates/rightkit-agent-tools": 4, "crates/rightkit-agent-transcript": 6,
	"crates/rightkit-agents": 13, "crates/rightkit-app-settings": 18, "crates/rightkit-automation": 5,
	"crates/rightkit-browser": 7, "crates/rightkit-cache": 8, "crates/rightkit-channel-memory": 11,
	"crates/rightkit-child-process": 28, "crates/rightkit-code-audit-engine": 69, "crates/rightkit-context": 4,
	"crates/rightkit-context-runtime": 13, "crates/rightkit-crash": 5, "crates/rightkit-credentials": 5,
	"crates/rightkit-daemon": 19, "crates/rightkit-db": 23, "crates/rightkit-disk-cleanup": 11,
	"crates/rightkit-embed": 6, "crates/rightkit-evidence-governance": 4, "crates/rightkit-ffmpeg": 5,
	"crates/rightkit-file-watch": 5, "crates/rightkit-fs": 34, "crates/rightkit-fsindex": 8,
	"crates/rightkit-hooks": 5, "crates/rightkit-http": 5, "crates/rightkit-license": 5,
	"crates/rightkit-llm": 8, "crates/rightkit-logs": 16, "crates/rightkit-mcp": 15,
	"crates/rightkit-memory-client": 4, "crates/rightkit-models": 17, "crates/rightkit-ocr": 5,
	"crates/rightkit-onnx": 13, "crates/rightkit-overlay-win": 4, "crates/rightkit-playback": 5,
	"crates/rightkit-prompt-recipes": 5, "crates/rightkit-repo-graph": 30, "crates/rightkit-review": 7,
	"crates/rightkit-sandbox": 15, "crates/rightkit-search": 9, "crates/rightkit-send": 6,
	"crates/rightkit-sidecar": 8, "crates/rightkit-social-publish": 4, "crates/rightkit-spend": 4,
	"crates/rightkit-tauri-shell": 17, "crates/rightkit-transcript": 5, "qa-e2e": 9,
}

var stdCrateLocBaseline = map[string]int{
	"crates/engine": 23704, "windows": 22963,
	"crates/rightkit-agent-coding-tools": 83435, "crates/rightkit-agent-engine-core": 44150,
	"crates/rightkit-agent-orchestration": 52125, "crates/rightkit-agent-server": 212608,
	"crates/rightkit-agents": 39856, "crates/rightkit-asr": 26939, "crates/rightkit-automation": 42258,
	"crates/rightkit-browser": 21108, "crates/rightkit-chat-bridge": 44329, "crates/rightkit-child-process": 22718,
	"crates/rightkit-code-audit-engine": 155263, "crates/rightkit-context-runtime": 77404,
	"crates/rightkit-daemon": 36522, "crates/rightkit-device-link-core": 20148,
	"crates/rightkit-dictation-inference": 21729, "crates/rightkit-dictation-pill": 20347,
	"crates/rightkit-dictation-runtime": 22486, "crates/rightkit-dictation-tauri": 21368,
	"crates/rightkit-disk-cleanup": 26772, "crates/rightkit-fs": 29664, "crates/rightkit-job-queue": 38239,
	"crates/rightkit-license": 20606, "crates/rightkit-llm": 37588, "crates/rightkit-mail-engine": 24397,
	"crates/rightkit-media-gen": 51804, "crates/rightkit-password-vault": 21546, "crates/rightkit-pdf": 39515,
	"crates/rightkit-qa": 49793, "crates/rightkit-remote-gateway": 32430, "crates/rightkit-repo-graph": 83101,
	"crates/rightkit-send": 22153, "crates/rightkit-sync": 21355, "crates/rightkit-tauri-shell": 72897,
	"crates/rightkit-terminal-ui": 61725, "crates/rightkit-vault-sync-server": 29108,
	"crates/rightkit-video-project": 21290,
}

type stdRatchetDoc struct {
	Schema   string         `json:"schema"`
	Includes map[string]int `json:"p7_includes,omitempty"`
	TestBins map[string]int `json:"p8_test_binaries,omitempty"`
	CrateLOC map[string]int `json:"p9_crate_src_loc,omitempty"`
}

func stdLineCount(body string) int {
	if body == "" {
		return 0
	}
	return strings.Count(body, "\n") + either(strings.HasSuffix(body, "\n"), 0, 1)
}

func parseRatchetFile(files map[string]bool, read func(string) string, say func(string, string, ...any)) (*stdRatchetDoc, bool) {
	if !files[".gate-ratchet.json"] {
		return nil, false
	}
	var top map[string]json.RawMessage
	raw := []byte(read(".gate-ratchet.json"))
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		say("P7", ".gate-ratchet.json is invalid JSON: %v", err)
		return nil, true
	}
	for k := range top {
		if k != "schema" && k != "p7_includes" && k != "p8_test_binaries" && k != "p9_crate_src_loc" {
			say("P7", ".gate-ratchet.json has unknown key %q", k)
		}
	}
	var doc stdRatchetDoc
	if err := json.Unmarshal(raw, &doc); err != nil || doc.Schema != "gate-ratchet/1" {
		say("P7", ".gate-ratchet.json must declare \"schema\": \"gate-ratchet/1\"")
		return nil, true
	}
	return &doc, true
}

func stdRustIncludes(text string) int {
	var clean strings.Builder
	inBlock := false
	for _, line := range strings.Split(text, "\n") {
		code := strings.TrimSpace(line)
		for inBlock || strings.HasPrefix(code, "/*") {
			if !inBlock {
				code = code[2:]
			}
			_, rest, closed := strings.Cut(code, "*/")
			code, inBlock = strings.TrimSpace(rest), !closed
			if !closed {
				break
			}
		}
		if inBlock || strings.HasPrefix(code, "//") {
			continue
		}
		if before, _, has := strings.Cut(code, "//"); has {
			code = before
		}
		clean.WriteString(code)
		clean.WriteByte('\n')
	}
	n := 0
	for _, m := range stdIncludeCall.FindAllStringSubmatch(clean.String(), -1) {
		if !strings.Contains(m[1], "OUT_DIR") && !strings.Contains(m[1], "env!(") {
			n++
		}
	}
	return n
}

func standardRepoSlug(repo string) string {
	if repo == "" || repo == "." {
		return repo
	}
	slug := ""
	if origin, err := gitLine(repo, "remote", "get-url", "origin"); err == nil && origin != "" {
		clean := strings.TrimSuffix(strings.TrimRight(strings.ReplaceAll(origin, "\\", "/"), "/"), ".git")
		slug = strings.ToLower(clean[strings.LastIndexAny(clean, "/:")+1:])
	}
	if slug == "" {
		slug = strings.ToLower(filepath.Base(repo))
	}
	slug = strings.TrimSuffix(slug, "-release-standard")
	if slug == "playright" {
		return "stream"
	}
	return slug
}

// Only the shared generator may name the platform signing tools. Presence
// of the release modules does not make every other script a release tool.
func nativeRightKit(files map[string]bool, read func(string) string) bool {
	const owner = "crates/rightkit-ownership/Cargo.toml"
	if !files[owner] {
		return false
	}
	for _, tool := range []string{"right-stage", "right-publish"} {
		mod := tool + "/go.mod"
		if !files[mod] {
			return false
		}
		line, _, _ := strings.Cut(strings.TrimSpace(read(mod)), "\n")
		if strings.TrimSpace(line) != "module github.com/bogusyogi/rightkit/"+tool {
			return false
		}
	}
	doc, err := discover.ParseTOML(read(owner))
	pkg, _ := doc["package"].(map[string]any)
	return err == nil && pkg["name"] == "rightkit-ownership"
}

func rightKitPackage(read func(string) string, id string) bool {
	var manifest struct{ Name string }
	return path.Base(id) == id && id != "." && id != ".." && !strings.Contains(id, `\`) &&
		json.Unmarshal([]byte(read("packages/"+id+"/package.json")), &manifest) == nil && manifest.Name == "@rightkit/"+id
}

// These library archives are not app installers. Filter only a manifest's
// own pnpm pack steps, leaving all other app and package rules in force.
func allowLibraryArchives(conf map[string]any, read func(string) string) {
	workspaces, _ := conf["workspace"].(map[string]any)
	for id, value := range workspaces {
		w, _ := value.(map[string]any)
		steps, _ := w["package"].([]any)
		if len(steps) == 0 || w["kind"] != "node" || w["dir"] != "packages/"+id || !rightKitPackage(read, id) {
			continue
		}
		out := "rightkit-" + id + ".tgz"
		if !slices.ContainsFunc(steps, func(step any) bool {
			item, _ := step.(map[string]any)
			outputs, _ := item["outputs"].([]any)
			cmd, _ := item["cmd"].(string)
			return len(outputs) != 1 || outputs[0] != out || (cmd != `pnpm pack --out "$GATE_TARGET_DIR/`+out+`"` && cmd != `pnpm pack --out "%GATE_TARGET_DIR%\`+out+`"`)
		}) {
			delete(w, "package")
		}
	}
}

// stdReviewedScript is the one build script allowed to run git: RightKit's crates/rightkit-context-runtime/build.rs, by its reviewed bytes.
const stdReviewedScript = "b6818d60ab51c8fa3b96bd7edaaa0a3b0c4a59a04062cdb61a959f6de3494d71"

const (
	stdRelease   = `strip = "symbols"` // P1: the release profile's one setting of its own
	stdToolchain = "1.100.1"           // P2: the one toolchain every app pins
)

// isFixturePath reports paths inside testdata/fixture/vendor folders that the gate never builds (as discover.go).
func isFixturePath(rel string) bool {
	return slices.ContainsFunc(strings.Split(path.Clean(rel), "/"), func(part string) bool {
		return slices.Contains([]string{"testdata", "fixtures", "probes", "third_party", "vendor", "dogfood"}, part)
	})
}

// stdPlain is a TOML text with each line spelled one way: 'a' as "a", one space each side of the first =, and no comment behind it.
func stdPlain(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for n, line := range lines {
		if strings.Contains(line, `'''`) || strings.Contains(line, `"""`) {
			continue
		}
		var out strings.Builder
		quote, assigned := rune(0), false
		for _, c := range line {
			if quote == 0 && c == '#' {
				break
			} else if quote == 0 && (c == '"' || c == '\'') {
				quote = c
			} else if c == quote {
				quote = 0
			}
			switch {
			case c == '\'' && (quote == c || quote == 0) && !strings.ContainsAny(line, `"\`):
				out.WriteByte('"')
			case c == '=' && quote == 0 && !assigned:
				assigned = true
				out.WriteString(" = ")
			default:
				out.WriteRune(c)
			}
		}
		lines[n] = strings.TrimRight(out.String(), " \t")
		if assigned {
			key, value, _ := strings.Cut(lines[n], " = ")
			lines[n] = strings.TrimRight(key, " \t") + " = " + strings.TrimSpace(value)
		}
	}
	return strings.Join(lines, "\n")
}

// stdProfiles is the lines of every [profile.*] table of a Cargo.toml, by the table's name.
func stdProfiles(text string) map[string][]string {
	found, name, bare := map[string][]string{}, "", false
	for _, line := range strings.Split(stdPlain(text), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			name, bare = "", false
			if m := stdProfile.FindStringSubmatch(line); m != nil {
				if bare = m[1] == ""; !bare { // a bare [profile] holds its profiles as dotted keys
					name = strings.ReplaceAll(m[1], " ", "")
					if found[name] == nil {
						found[name] = []string{}
					}
				}
			}
		} else if line != "" && !strings.HasPrefix(line, "#") {
			if bare {
				key, value, _ := strings.Cut(line, "=")
				if sub, rest, dotted := strings.Cut(strings.TrimSpace(key), "."); dotted {
					sub = strings.Trim(strings.TrimSpace(sub), `"'`)
					found[sub] = append(found[sub], strings.Join(strings.Fields(strings.TrimSpace(rest)+" = "+strings.TrimSpace(value)), " "))
				}
			} else if name != "" {
				found[name] = append(found[name], strings.Join(strings.Fields(line), " "))
			}
		}
	}
	return found
}

// stdCode says whether a line of code, not a comment, matches: a comment or a detector's message is no lookup.
func stdCode(text string, re *regexp.Regexp) bool {
	inBlock := false
	for _, line := range strings.Split(text, "\n") {
		code := strings.TrimSpace(line)
		for inBlock || strings.HasPrefix(code, "/*") {
			if !inBlock {
				code = code[2:]
			}
			_, rest, closed := strings.Cut(code, "*/")
			code, inBlock = strings.TrimSpace(rest), !closed
			if !closed {
				break
			}
		}
		if inBlock || strings.HasPrefix(code, "//") || strings.HasPrefix(code, "#") || strings.HasPrefix(code, "::") || strings.HasPrefix(strings.ToLower(code), "rem ") {
			continue
		}
		for _, name := range []string{"CARGO_TARGET_DIR", "GATE_TARGET_DIR"} {
			code = strings.ReplaceAll(code, "hardcodes target/release instead of reading "+name, "")
		}
		if re.MatchString(code) {
			return true
		}
	}
	return false
}

type stdSteps struct {
	Checks []struct {
		ID, Cmd string
	}
	Workspaces []struct {
		ID, Kind, Dir            string
		Setup, B, Build, Package []json.RawMessage
		Tests                    []json.RawMessage
	}
}

// stdStep reads a step written as a command, or as a table with the command and what it makes.
func stdStep(raw json.RawMessage) (cmd string, outputs []string) {
	if json.Unmarshal(raw, &cmd) == nil {
		return cmd, nil
	}
	var table struct {
		Cmd     string
		Outputs []string
	}
	_ = json.Unmarshal(raw, &table)
	return table.Cmd, table.Outputs
}

type rsBlobSummary struct {
	Lines    int    `json:"l"`
	Includes int    `json:"i,omitempty"`
	Target   bool   `json:"t,omitempty"`
	Stub     string `json:"s,omitempty"`
}

type rsBlobCacheDoc struct {
	Schema string                   `json:"schema"`
	Blobs  map[string]rsBlobSummary `json:"blobs"`
}

var (
	rsMayBeTest = regexp.MustCompile(`(?m)#!?\[(?:[^\]"]|"[^"]*")*?test|^[^/"\n]*?\w*(?:test|quickcheck)\w*!\s*[({\[]|\binclude!`)
	rsStubKeep  = regexp.MustCompile(`#!?\[(?:[^\]"]|"[^"]*")*?\bpath\s*=\s*(?:"[^"]*\.rs")?|\binclude(?:_(?:str|bytes))?!\s*\((?s:.*?)\)`)
)

func summarizeRSBlob(body string) rsBlobSummary {
	// A detector can only fire when one of its literal tokens occurs.
	// stdCode also removes a stock diagnostic, which can join two tokens.
	has := func(token string) bool { return strings.Contains(body, token) }
	s := rsBlobSummary{Lines: stdLineCount(body), Target: has("target") && stdCode(body, stdTarget)}
	if has("include!") {
		s.Includes = stdRustIncludes(body)
	}
	if (has("rightkit_") || has("qa-native") || has("hardcodes target/release")) && stdCode(body, suiteOldRust) {
		s.Stub = body
	} else if has("path") || has("include") {
		s.Stub = strings.Join(rsStubKeep.FindAllString(body, -1), "\n")
	}
	if (has("test") || has("quickcheck") || has("include!")) && rsMayBeTest.MatchString(body) && !rsMayBeTest.MatchString(s.Stub) {
		s.Stub += "\n#[test]\n"
	}
	return s
}

// stdHooks is what a caller takes from a run: seen gets every Q1 finding, keep refuses a baseline finding it
// says no to, counts gets the P7-P9 figures a ratchet file holds, rs supplies persistent .rs blob summaries.
type stdHooks struct {
	seen     func(string)
	keep     func(string) bool
	counts   *stdRatchetDoc
	rs       func(string) (rsBlobSummary, bool)
	readOnly bool
}

// standardRules holds the committed files (paths from the repository's root) to the standard; repo is where
// they are, for a path Cargo's configuration names.
func standardRules(repo string, files map[string]bool, read func(string) string, hooks ...stdHooks) ([]string, error) {
	if files[retiredConfig] {
		return nil, fmt.Errorf("%s", retiredMessage)
	}
	plan, source, found, err := discover.Discover(files, read)
	if err != nil {
		return nil, err
	}
	return standardRulesOnPlan(repo, files, read, source, either(found, plan, "{}"), hooks...)
}

// standardRulesOnPlan holds the files to the standard, given the step list (JSON) they resolve to.
func standardRulesOnPlan(repo string, files map[string]bool, read func(string) string, name, text string, hooks ...stdHooks) ([]string, error) {
	var hook stdHooks
	if len(hooks) != 0 {
		hook = hooks[0]
	}
	var steps stdSteps
	if err := json.Unmarshal([]byte(text), &steps); err != nil {
		return nil, fmt.Errorf("%s: %v", name, err)
	}
	var broken []string
	said := map[string]bool{}
	repoSlug := standardRepoSlug(repo)
	say := func(rule, format string, args ...any) {
		line := rule + " " + fmt.Sprintf(format, args...)
		if !said[line] {
			said[line] = true
			broken = append(broken, line)
		}
	}
	all := slices.Sorted(maps.Keys(files))
	ratchet, hasRatchet := parseRatchetFile(files, read, say)
	actualIncludes := map[string]int{}
	srcBodies := map[string]string{}
	evidence := suiteStandard(files, read, steps, say)
	releaseTools := files["qualification-gate/src/main.go"] || files["packages/release/release.mjs"]
	native := nativeRightKit(files, read)
	committed := func(p string) bool {
		p = strings.Trim(path.Clean(p), "/")
		return files[p] || slices.ContainsFunc(all, func(f string) bool { return strings.HasPrefix(f, p+"/") })
	}

	// R1: a lock check resolves the whole graph offline, and stands alone.
	for _, c := range steps.Checks {
		if strings.HasPrefix(c.ID, "lock-") || strings.HasSuffix(c.ID, "-lock") || c.ID == "lock" {
			cmd := strings.NewReplacer("\"", "", "'", "").Replace(c.Cmd)
			words := strings.Fields(cmd)
			frozen := slices.Contains(words, "--frozen") || slices.Contains(words, "--locked") && slices.Contains(words, "--offline")
			if stdCargoMeta.MatchString(cmd) && (strings.ContainsAny(cmd, "&|;\r\n") || strings.Contains(cmd, "--no-deps") || !frozen) {
				say("R1", "check %s: resolve dependencies with cargo metadata --locked --offline --format-version 1", c.ID)
			}
		}
	}
	manifests := map[string]string{} // the Cargo roots the step list's workspaces compile
	var made []string                // what setup steps make, from the repository's root
	for _, ws := range steps.Workspaces {
		base := strings.Trim(path.Clean("/"+ws.Dir), "/")
		for _, raw := range ws.Setup {
			_, outputs := stdStep(raw)
			for _, out := range outputs {
				made = append(made, path.Join(base, out))
			}
		}
		// P4: --all-features turns on every optional dependency, and the crates they share are built twice.
		for n, raw := range append(append(append(append([]json.RawMessage{}, ws.Tests...), ws.B...), ws.Build...), ws.Package...) {
			cmd, _ := stdStep(raw)
			if why := cargoProblem(cmd, either(n < len(ws.Tests), "test", "build")); why != "" { // P6: every Cargo command of every step
				say("P6", "workspace %s: %q %s", ws.ID, cmd, why)
			}
			if stdCompiles.MatchString(cmd) && strings.Contains(cmd, "--all-features") {
				say("P4", "workspace %s: %q compiles with --all-features; name the features it needs", ws.ID, cmd)
			}
		}
		if ws.Kind == "node" || ws.Kind == "go" {
			continue
		}
		locked, cargo := false, false
		prefix := either(base != "", base+"/", "")
		for _, rel := range all {
			inner, within := strings.CutPrefix(rel, prefix)
			if !within || strings.Count(inner, "/") > 1 {
				continue
			}
			// a Cargo root: the manifest at the workspace's folder, or, with none there, a workspace's manifest one below
			if inner == "Cargo.toml" || path.Base(inner) == "Cargo.toml" && strings.Contains(read(rel), "[workspace]") && !files[path.Join(base, "Cargo.toml")] {
				manifests[rel] = read(rel)
			}
			cargo = cargo || strings.HasSuffix(inner, "Cargo.toml")
			locked = locked || strings.HasSuffix(inner, "Cargo.lock")
		}
		if cargo && !locked {
			say("R1", "workspace %s: no Cargo.lock committed in its folder", ws.ID)
		}
	}

	// P1, P5: one release profile in every Cargo root the workspaces compile, and no other profile.
	for _, rel := range slices.Sorted(maps.Keys(manifests)) {
		tables := stdProfiles(manifests[rel])
		for _, name := range slices.Sorted(maps.Keys(tables)) {
			own := slices.DeleteFunc(slices.Clone(tables[name]), func(line string) bool {
				return stdDefaults[line] || name == "release" && line == stdRelease
			})
			slices.Sort(own)
			if name != "release" && !strings.HasPrefix(name, "release.package") {
				say("P5", "%s: [profile.%s] is not allowed: release only (D7)", rel, name)
			} else if len(own) > 0 {
				say("P1", "%s: [profile.%s] sets %s; the standard is `[profile.release]` with %s and nothing else", rel, name, strings.Join(own, ", "), stdRelease)
			}
		}
		if !slices.Contains(tables["release"], stdRelease) {
			say("P1", "%s has no `[profile.release]` with %s: every workspace of every app has it", rel, stdRelease)
		}
	}

	rust, pinned := len(manifests) > 0, false
	var locks, pending []string // #35: the lock files, and the manifests whose packages they may name
	for _, rel := range all {
		if isFixturePath(rel) {
			continue
		}
		body, base := "", path.Base(rel)
		isConfig := strings.HasSuffix(rel, ".cargo/config.toml") || strings.HasSuffix(rel, ".cargo/config")
		isWorkflow := strings.HasPrefix(rel, ".github/workflows/") && (strings.HasSuffix(rel, ".yml") || strings.HasSuffix(rel, ".yaml"))
		script := stdScripted[path.Ext(rel)] && !stdNotScripts.MatchString(rel)
		inSrc := path.Ext(rel) == ".rs" && (strings.HasPrefix(rel, "src/") || strings.Contains(rel, "/src/")) && !suiteFixture(rel) &&
			!slices.ContainsFunc(strings.Split(rel, "/"), func(seg string) bool { return seg == "tests" || seg == "benches" || seg == "examples" || seg == "docs" })
		rsSum, hasRS := rsBlobSummary{}, false
		if hook.rs != nil && path.Ext(rel) == ".rs" && base != "build.rs" {
			rsSum, hasRS = hook.rs(rel)
		}
		if !hasRS && (isConfig || isWorkflow || script || inSrc || base == "Cargo.toml" || base == "rust-toolchain.toml" || base == "build.rs") {
			body = read(rel)
		}
		if inSrc {
			n := rsSum.Includes
			if !hasRS {
				srcBodies[rel] = body
				n = stdRustIncludes(body)
			}
			if n > 0 {
				actualIncludes[rel] = n
			}
			limit := stdIncludeBaseline[rel]
			if hasRatchet {
				limit = 0
				if ratchet != nil {
					limit = ratchet.Includes[rel]
				}
			}
			if n := actualIncludes[rel]; n > limit {
				say("P7", "%s splices %d non-OUT_DIR include!() fragment(s) into src/ (ceiling %d): use Rust modules or subcrates instead", rel, n, limit)
			}
		}
		switch {
		case isConfig:
			// P6, P3: no compiler flags or profile in Cargo's configuration, and no registry vendored in the repository.
			if stdFlags.MatchString(body) {
				say("P6", "%s sets compiler flags or a profile: what is compiled is the release profile and nothing else", rel)
			}
			for _, m := range stdVendored.FindAllStringSubmatch(body, -1) {
				where := filepath.Clean(filepath.FromSlash(m[1])) // taken from the folder that holds .cargo
				if !filepath.IsAbs(where) {
					where = filepath.Join(repo, filepath.Dir(filepath.Dir(filepath.FromSlash(rel))), where)
				}
				if where == repo || strings.HasPrefix(where, repo+string(filepath.Separator)) {
					say("P3", "%s: dependencies are vendored inside the repository (%s)", rel, m[1])
				}
			}
		case base == "rust-toolchain":
			pinned = true
			say("P2", "%s: the pin is rust-toolchain.toml, which names the components too", rel)
		case base == "rust-toolchain.toml":
			// P2: the toolchain is pinned, to the one every app uses, with rustfmt and clippy.
			pinned = true
			channel, listed := "", ""
			if m := stdChannel.FindStringSubmatch(stdPlain(body)); m != nil {
				channel = m[1]
			}
			if channel != stdToolchain {
				say("P2", "%s pins %q: every app pins %s", rel, channel, stdToolchain)
			}
			if m := stdParts.FindStringSubmatch(stdPlain(body)); m != nil {
				listed = m[1]
			}
			for _, need := range []string{"rustfmt", "clippy"} {
				if !strings.Contains(listed, `"`+need+`"`) {
					say("P2", "%s does not list the component %s", rel, need)
				}
			}
		case base == "Cargo.toml":
			rust = true
			pending = append(pending, rel)
		case base == "Cargo.lock":
			locks = append(locks, rel)
		}
		// W1: no sccache or other compiler wrapper in Cargo's configuration or a workflow.
		if (isConfig || isWorkflow) && stdWrapper.MatchString(body) {
			say("W1", "%s names a compiler wrapper or sccache", rel)
		}
		if base == "build.rs" && sha256Hex([]byte(strings.ReplaceAll(body, "\r\n", "\n"))) != stdReviewedScript {
			stdBuildScript(rel, body, made, committed, say)
		}
		// R3: nothing names Cargo's own build folder: what a build made is elsewhere.
		data := path.Ext(rel) == ".json" && base != "package.json" && !strings.HasPrefix(base, "tauri")
		if script && !data && either(hasRS, rsSum.Target, stdCode(body, stdTarget)) {
			say("R3", "%s names target/release: what a build made is found through CARGO_TARGET_DIR or the gate's outputs", rel)
		}
		// R4: signing, notarization and installers belong to RightKit.
		// Legion's three pre-0.6.104 signing scripts are grandfathered only until its direct-release migration (BUILD-PACKAGING-STANDARD §5).
		legionLegacySign := files["cmd/legion/main.go"] && (rel == ".github/workflows/go.yml" || rel == "scripts/ci/sign_macos.sh" || rel == "scripts/ci/sign_windows.ps1")
		swiftRightLegacySign := files["packages/SwiftRightBridge/guard/rightkit-pin.json"] && (rel == ".github/workflows/release-candidate.yml" || rel == "scripts/release/finalize.mjs" || strings.HasPrefix(rel, "qualification/") || strings.HasPrefix(rel, "factory/"))
		ciGenerator := native && rel == "packages/ci/manifest.mjs" && rightKitPackage(read, "ci")
		if script && !ciGenerator && !legionLegacySign && !swiftRightLegacySign && (path.Ext(rel) != ".json" || strings.HasPrefix(base, "tauri")) && path.Ext(rel) != ".rs" && !releaseTools && stdCode(body, stdBespoke) {
			say("R4", "%s runs %s itself: signing, notarization and installers go through RightKit release tools", rel, stdBespoke.FindString(body))
		}
	}
	if rust && !pinned {
		say("P2", "no rust-toolchain.toml committed")
	}
	if stdWrapper.MatchString(text) || stdWrapper.MatchString(read(".gate.toml")) {
		say("W1", "%s names a compiler wrapper or sccache", name)
	}
	conf, _ := discover.ParseTOML(read(".gate.toml"))
	ready := slices.ContainsFunc(all, func(name string) bool { // R5 holds for apps on @rightkit/release 0.6.120 or later
		return slices.Contains([]string{"right-release.config.json", "right-release.config.mjs"}, path.Base(name)) && discover.RightKitReady(read, path.Dir(name))
	})
	if ready && native {
		allowLibraryArchives(conf, read)
	}
	if owned := ownedStep(conf); owned != "" && ready && !releaseTools {
		say("R5", ".gate.toml names %q: the gate derives the unsigned app build from right-release.config and the journeys build from journeys.toml; an app declares no package step; delete it", owned)
	}
	// R1 (rustright#35): a local package left in a lock file after its manifest was removed. The commit's packages are its manifests outside fixture folders and every crate
	// those reach by path (a patched crate in vendor/). A path that leaves the repository names packages the commit cannot show, so nothing is said then.
	names, outside, seen := map[string]bool{}, false, map[string]bool{}
	for i := 0; i < len(pending); i++ {
		if rel := pending[i]; !seen[rel] {
			seen[rel] = true
			name, leaves, reached := stdManifest(read(rel), path.Dir(rel), files)
			names[name], outside = true, outside || leaves
			pending = append(pending, reached...)
		}
	}
	for _, lock := range locks {
		for _, block := range strings.Split(read(lock), "[[package]]")[1:] {
			if m := stdLockName.FindStringSubmatch(block); !outside && m != nil && !strings.Contains(block, "\nsource = ") && !names[m[1]] {
				say("R1", "%s: orphaned local package %s remains in Cargo.lock after its Cargo.toml was removed; refresh Cargo.lock", lock, m[1])
			}
		}
	}
	// P8 & P9: cap top-level integration-test executables (<=3) and crate src/ LOC (<=20,000), with strict downward ratchet when .gate-ratchet.json is committed.
	if ratchet != nil {
		for _, rel := range slices.Sorted(maps.Keys(ratchet.Includes)) {
			if allowed, actual := ratchet.Includes[rel], actualIncludes[rel]; allowed <= 0 || actual < allowed {
				say("P7", ".gate-ratchet.json p7_includes[%q] allows %d, actual is %d: lower or remove the stale ceiling", rel, allowed, actual)
			}
		}
	}
	crateDirs := map[string]bool{}
	for _, rel := range pending {
		if !suiteFixture(rel) {
			crateDirs[path.Dir(rel)] = true
		}
	}
	actualTestBins, actualCrateLOC := map[string]int{}, map[string]int{}
	for _, dir := range slices.Sorted(maps.Keys(crateDirs)) {
		testDir := either(dir == ".", "tests", dir+"/tests")
		srcPrefix := either(dir == ".", "src/", dir+"/src/")
		count, loc := 0, 0
		for _, rel := range all {
			if path.Dir(rel) == testDir && path.Ext(rel) == ".rs" && !suiteFixture(rel) {
				count++
			}
			if after, ok := strings.CutPrefix(rel, srcPrefix); ok && path.Ext(rel) == ".rs" && !suiteFixture(rel) &&
				!slices.ContainsFunc(strings.Split(after, "/"), func(seg string) bool { return seg == "tests" || seg == "benches" || seg == "examples" || seg == "docs" }) {
				if hook.rs != nil {
					if s, ok := hook.rs(rel); ok {
						loc += s.Lines
						continue
					}
				}
				body, seen := srcBodies[rel]
				if !seen {
					body = read(rel)
				}
				loc += stdLineCount(body)
			}
		}
		actualTestBins[dir], actualCrateLOC[dir] = count, loc
		binLimit := max(3, stdTestBinBaseline[dir])
		locLimit := max(20000, stdCrateLocBaseline[dir])
		if hasRatchet {
			binLimit, locLimit = 3, 20000
			if ratchet != nil {
				if v := ratchet.TestBins[dir]; v > 3 {
					binLimit = v
				}
				if v := ratchet.CrateLOC[dir]; v > 20000 {
					locLimit = v
				}
			}
		}
		if count > binLimit {
			say("P8", "%s has %d top-level tests/*.rs binaries (ceiling %d): consolidate into one integration test binary with submodules", dir, count, binLimit)
		}
		if loc > locLimit {
			say("P9", "%s has %d lines in src/ (ceiling %d): split oversized crates below 20,000 lines", dir, loc, locLimit)
		}
	}
	if ratchet != nil {
		for _, dir := range slices.Sorted(maps.Keys(ratchet.TestBins)) {
			if allowed, actual := ratchet.TestBins[dir], actualTestBins[dir]; allowed <= 3 || !crateDirs[dir] || actual < allowed {
				say("P8", ".gate-ratchet.json p8_test_binaries[%q] allows %d, actual is %d: lower or remove the stale ceiling", dir, allowed, actual)
			}
		}
		for _, dir := range slices.Sorted(maps.Keys(ratchet.CrateLOC)) {
			if allowed, actual := ratchet.CrateLOC[dir], actualCrateLOC[dir]; allowed <= 20000 || !crateDirs[dir] || actual < allowed {
				say("P9", ".gate-ratchet.json p9_crate_src_loc[%q] allows %d, actual is %d: lower or remove the stale ceiling", dir, allowed, actual)
			}
		}
	}
	if c := hook.counts; c != nil {
		*c = stdRatchetDoc{Schema: "gate-ratchet/1", Includes: actualIncludes, TestBins: actualTestBins, CrateLOC: actualCrateLOC}
		maps.DeleteFunc(c.TestBins, func(_ string, n int) bool { return n <= 3 })
		maps.DeleteFunc(c.CrateLOC, func(_ string, n int) bool { return n <= 20000 })
	}
	// A Q1 finding is grandfathered only with the very bytes the baseline holds, and only while the history kept it.
	if repoSlug != "" && repoSlug != "." {
		left := broken[:0]
		for _, line := range broken {
			if strings.HasPrefix(line, "Q1 ") {
				parts := slices.Sorted(slices.Values(evidence[line]))
				key := sha256Hex([]byte(repoSlug + "|" + line + "|" + strings.Join(parts, "\x00")))[:16]
				if hook.seen != nil {
					hook.seen(line)
				}
				if suiteLegacyBaseline[key] && (hook.keep == nil || hook.keep(line)) {
					continue
				}
				line += " [q1 " + key + "]"
			}
			left = append(left, line)
		}
		broken = left
	}
	return broken, nil
}

var stdLockName = regexp.MustCompile(`(?m)^name = "([^"]+)"`)

// stdManifest is the package a Cargo.toml in dir names, the committed manifests its paths reach, and whether a path in it leaves the commit's files.
func stdManifest(text, dir string, files map[string]bool) (name string, leaves bool, reached []string) {
	doc, err := discover.ParseTOML(text)
	if err != nil {
		return "", true, nil
	}
	pkg, _ := doc["package"].(map[string]any)
	name, _ = pkg["name"].(string)
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			if p, ok := t["path"].(string); ok && !strings.HasSuffix(p, ".rs") {
				if to := path.Join(dir, filepath.ToSlash(p), "Cargo.toml"); files[to] {
					reached = append(reached, to)
				} else {
					leaves = true
				}
			}
			for _, inner := range t {
				walk(inner)
			}
		case []any:
			for _, inner := range t {
				walk(inner)
			}
		}
	}
	walk(doc)
	return name, leaves, reached
}

// stdBuildScript: B1, no build script watches or reads the commit; B2, none downloads, writes outside OUT_DIR, or
// watches a file the commit does not have and no setup step makes.
func stdBuildScript(rel, text string, made []string, committed func(string) bool, say func(rule, format string, args ...any)) {
	if stdGit.MatchString(text) {
		say("B1", "%s watches or reads the commit", rel)
	}
	consts := map[string]string{}
	for _, c := range stdConst.FindAllStringSubmatch(text, -1) {
		consts[c[1]] = c[2]
	}
	for _, m := range stdRerun.FindAllStringSubmatch(text, -1) {
		watched := m[1]
		if strings.HasPrefix(watched, "{") { // a constant of the script's
			if watched = consts[strings.Trim(watched, "{}")]; watched == "" {
				continue
			}
		}
		target := path.Join(path.Dir(rel), watched)
		generated := slices.ContainsFunc(made, func(m string) bool { return target == m || strings.HasPrefix(target, m+"/") })
		if target != ".git" && !strings.HasPrefix(target, ".git/") && !strings.HasPrefix(target, "../") && !committed(target) && !generated {
			say("B2", "%s watches %s, which the commit does not have: the crate compiles again on every build", rel, target)
		}
	}
	if stdFetches.MatchString(text) {
		say("B2", "%s downloads: a build reads only the commit and its locked dependencies", rel)
	}
	if stdWrites.MatchString(text) && !strings.Contains(text, "OUT_DIR") {
		say("B2", "%s writes files and never names OUT_DIR: it writes into the source", rel)
	}
}

// standardCommit holds a commit, or a tree of the files on disk, to the standard: what the `standard` row runs.
func standardCommit(repo, sha string) ([]string, error) {
	kept := sync.OnceValue(func() map[string]bool { return standardKept(repo, sha) })
	return standardAt(repo, sha, stdHooks{keep: func(line string) bool { return kept()[line] }})
}

func standardCommitReadOnly(repo, sha string) ([]string, error) {
	kept := sync.OnceValue(func() map[string]bool { return standardKept(repo, sha) })
	return standardAt(repo, sha, stdHooks{readOnly: true, keep: func(line string) bool { return kept()[line] }})
}

// keptQ1File reports whether a file path is relevant to Q1 checks (suiteStandard + suiteRetired).
// Only files matching these patterns affect the Q1 findings; commits that change no such file
// share the same Q1 blob digest and need not be re-evaluated.
func keptQ1File(rel string) bool {
	base := path.Base(rel)
	switch base {
	case "journeys.toml", ".gate.toml", "go.mod", "Cargo.toml", "Cargo.lock", "package.json", "pnpm-lock.yaml", retiredConfig:
		return true
	}
	switch strings.ToLower(path.Ext(rel)) {
	case ".sh", ".ps1", ".mjs", ".js", ".cmd", ".bat", ".zsh", ".rs", ".go", ".json", ".toml":
		return true
	}
	return false
}

// q1LinesAt returns the set of Q1 finding lines (from suiteStandard, which calls suiteRetired
// internally) present in the given files. It returns all Q1 lines regardless of whether their key
// is in suiteLegacyBaseline — that check is done per-commit at the tip in standardRulesOnPlan.
// Returns nil when the commit has the retired gate.json (fail-closed, same as standardRules).
func q1LinesAt(read func(string) string, repoSlug string, files map[string]bool) map[string]bool {
	if repoSlug == "" || repoSlug == "." {
		return nil
	}
	if files[retiredConfig] { // retired gate.json: standardRules refuses this commit entirely
		return nil
	}
	said := map[string]bool{}
	result := map[string]bool{}
	say := func(rule, format string, args ...any) {
		line := rule + " " + fmt.Sprintf(format, args...)
		if !said[line] {
			said[line] = true
			if strings.HasPrefix(line, "Q1 ") {
				result[line] = true
			}
		}
	}
	plan, _, found, _ := discover.Discover(files, read)
	var steps stdSteps
	_ = json.Unmarshal([]byte(either(found, plan, "{}")), &steps)
	suiteStandard(files, read, steps, say)
	return result
}

// keptProcessCache memoizes standardKept results within one process invocation.
// Key: repo + "|" + sha. Value: map[string]bool (may be nil for the fail-closed case).
var keptProcessCache sync.Map

// historyProcessCache memoizes standardHistory results within one process invocation.
// Key: repo + "|" + sha. Value: string.
var historyProcessCache sync.Map

func standardProcessKey(repo, sha string) string {
	trunk := trunkOf(repo)
	if trunk == "" {
		trunk, _ = gitLine(repo, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/master^{commit}")
	}
	head := ""
	if !commitExists(repo, sha) {
		head, _ = headOf(repo, 0)
	}
	return repo + "|" + trunk + "|" + head + "|" + sha
}

// standardKept is the Q1 findings, whatever their bytes, that origin/main and every commit after
// it up to the asked one hold (the commit before, when nothing is after it). It is empty when
// that history cannot be read whole: fail closed.
//
// Fast path: runs only suiteStandard+suiteRetired (the Q1 checks), never stdCode or P7-P9.
// Memoizes by a digest of the blob hashes of Q1-relevant files so commits that touch no Q1 file
// cost ~0 ms. Distinct digests are evaluated concurrently with a bounded worker pool.
// Results are also cached at process level so repeated calls for the same (repo, trunk, sha) are O(0).
func standardKept(repo, sha string) map[string]bool {
	key := standardProcessKey(repo, sha)
	if v, ok := keptProcessCache.Load(key); ok {
		m, _ := v.(map[string]bool)
		return m
	}
	result := standardKeptImpl(repo, sha, q1LinesAt)
	keptProcessCache.Store(key, result)
	return result
}

func standardKeptImpl(repo, sha string, evaluate func(func(string) string, string, map[string]bool) map[string]bool) map[string]bool {
	tip := sha
	if !commitExists(repo, sha) {
		tip = "HEAD" // a tree of the files on disk lies on it
	}
	trunk := trunkOf(repo)
	if trunk == "" {
		trunk, _ = gitLine(repo, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/master^{commit}")
	}
	shallow, err := gitLine(repo, "rev-parse", "--is-shallow-repository")
	if trunk == "" || err != nil || shallow != "false" {
		return nil
	}
	list, err := gitRunUntil(repo, nil, "", 0, "rev-list", trunk+".."+tip)
	if err != nil {
		return nil
	}
	commits := strings.Fields(list)
	if parent, err := gitLine(repo, "rev-parse", "--verify", "--quiet", tip+"^"); len(commits) == 0 && err == nil {
		commits = []string{parent}
	}
	all := append(commits, trunk)

	// Phase 1: for each commit compute a digest of Q1-relevant blob hashes concurrently.
	type commitInfo struct {
		sha    string
		digest string
		files  map[string]bool
		blobs  map[string]string
		failed bool
	}
	infos := make([]commitInfo, len(all))
	p1Workers := min(runtime.NumCPU(), 8, len(all))
	p1Work := make(chan int, len(all))
	for i := range all {
		p1Work <- i
	}
	close(p1Work)
	var p1WG sync.WaitGroup
	for range p1Workers {
		p1WG.Add(1)
		go func() {
			defer p1WG.Done()
			for i := range p1Work {
				commit := all[i]
				files, blobs, err := commitFiles(repo, commit)
				if err != nil {
					infos[i].failed = true
					continue
				}
				var parts []string
				for rel, blobID := range blobs {
					if keptQ1File(rel) {
						parts = append(parts, rel+"\x00"+blobID)
					}
				}
				slices.Sort(parts)
				infos[i] = commitInfo{
					sha:    commit,
					digest: sha256Hex([]byte(strings.Join(parts, "\n"))),
					files:  files,
					blobs:  blobs,
				}
			}
		}()
	}
	p1WG.Wait()
	for _, ci := range infos {
		if ci.failed {
			return nil
		}
	}

	// Phase 2: collect distinct digests, evaluate Q1 findings concurrently.
	seenDigest := map[string]bool{}
	var distinct []commitInfo
	for _, ci := range infos {
		if !seenDigest[ci.digest] {
			seenDigest[ci.digest] = true
			distinct = append(distinct, ci)
		}
	}

	memo := make(map[string]map[string]bool, len(distinct))
	repoSlug := standardRepoSlug(realPath(repo))

	workers := min(runtime.NumCPU(), 8)
	if workers > len(distinct) {
		workers = len(distinct)
	}
	work := make(chan int, len(distinct))
	for i := range distinct {
		work <- i
	}
	close(work)

	type memoEntry struct {
		digest string
		lines  map[string]bool
	}
	results := make([]memoEntry, len(distinct))
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range work {
				ci := distinct[idx]
				reader := &blobReader{repo: repo, blobs: ci.blobs}
				lines := evaluate(reader.read, repoSlug, ci.files)
				reader.close()
				if reader.err != nil {
					lines = nil
				}
				results[idx] = memoEntry{digest: ci.digest, lines: lines}
			}
		}()
	}
	wg.Wait()

	for _, r := range results {
		memo[r.digest] = r.lines
	}

	// Phase 3: intersect kept set across all commits; short-circuit when empty.
	var kept map[string]bool
	for _, ci := range infos {
		held := maps.Clone(memo[ci.digest])
		maps.DeleteFunc(held, func(line string, _ bool) bool { return kept != nil && !kept[line] })
		kept = held
		if len(kept) == 0 {
			return kept
		}
	}
	return kept
}

var historyHasBranchKeys atomic.Bool

// standardHistory is what of the history the standard's answer rests on, for its key: nothing unless a finding
// claims the baseline, so the same files committed again keep their pass.
// Results are cached at process level so repeated calls for the same (repo, sha) cost ~0 ms.
func standardHistory(repo, sha string) string {
	pureKey := ""
	if isFixedObjectID(repo, sha) {
		pureKey = repo + "\x00pure\x00" + sha
		if v, ok := historyProcessCache.Load(pureKey); ok {
			return v.(string)
		}
	}
	branchKey := ""
	if pureKey == "" || historyHasBranchKeys.Load() {
		branchKey = standardProcessKey(repo, sha)
		if v, ok := historyProcessCache.Load(branchKey); ok {
			return v.(string)
		}
	}
	var answers string
	usedKept := false
	kept := sync.OnceValue(func() map[string]bool { return standardKept(repo, sha) })
	_, _ = standardAt(repo, sha, stdHooks{readOnly: true, keep: func(line string) bool {
		usedKept = true
		answers += fmt.Sprintf("%s=%t ", line, kept()[line])
		return true
	}})
	if pureKey != "" && !usedKept {
		historyProcessCache.Store(pureKey, answers)
	} else {
		if branchKey == "" {
			branchKey = standardProcessKey(repo, sha)
		}
		historyHasBranchKeys.Store(true)
		historyProcessCache.Store(branchKey, answers)
	}
	return answers
}

// writeRatchet records the P7-P9 figures of the files on disk in .gate-ratchet.json.
func writeRatchet(repo string) error {
	tree, err := filesAsked(repo, "", 0)
	if err != nil {
		return err
	}
	var counts stdRatchetDoc
	if _, err := standardAt(repo, tree, stdHooks{counts: &counts}); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(counts, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(repo, ".gate-ratchet.json"), append(raw, '\n'), 0o644)
}

func cacheableRS(rel string) bool {
	return path.Ext(rel) == ".rs" && path.Base(rel) != "build.rs" && !isFixturePath(rel)
}

// Each worker owns its Git reader. Schedule each object once, preferring
// the source path when the same bytes also appear in a script or fixture.
func parallelFetch(repo string, blobs map[string]string, summaries map[string]rsBlobSummary, need func(string) bool) {
	pending := map[string]string{}
	for rel, id := range blobs {
		if !need(rel) {
			continue
		}
		if _, warm := blobTexts.Load(id); cacheableRS(rel) || (!warm && pending[id] == "") {
			pending[id] = rel
		}
	}
	work := make(chan string, len(pending))
	for _, rel := range pending {
		work <- rel
	}
	close(work)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for range min(runtime.NumCPU(), 8, len(pending)) {
		wg.Go(func() {
			reader := &blobReader{repo: repo, blobs: blobs}
			defer reader.close()
			for rel := range work {
				text := reader.read(rel)
				if reader.err != nil {
					return // standardAt retries any missing input and checks the error
				}
				if cacheableRS(rel) {
					summary := summarizeRSBlob(text)
					mu.Lock()
					summaries[blobs[rel]] = summary
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
}

func standardAt(repo, sha string, hooks stdHooks) ([]string, error) {
	files, blobs, err := commitFiles(repo, sha)
	if err != nil {
		return nil, err
	}
	hasRS := false
	for rel := range blobs {
		if cacheableRS(rel) {
			hasRS = true
			break
		}
	}
	cacheSchema := "standard-rs/1|" + standardRulesID + "|" + ownDigest()
	cacheFile := p("cache", "standard-rs.json")
	rsCache := rsBlobCacheDoc{Schema: cacheSchema, Blobs: map[string]rsBlobSummary{}}
	if hasRS {
		if loaded := readState[rsBlobCacheDoc](cacheFile); loaded.Schema == cacheSchema && loaded.Blobs != nil {
			rsCache = loaded
		}
	}
	before := len(rsCache.Blobs)
	parallelFetch(repo, blobs, rsCache.Blobs, func(rel string) bool {
		base, ext := path.Base(rel), path.Ext(rel)
		if cacheableRS(rel) {
			_, ok := rsCache.Blobs[blobs[rel]]
			return !ok
		}
		isConfig := strings.HasSuffix(rel, ".cargo/config.toml") || strings.HasSuffix(rel, ".cargo/config")
		isWorkflow := strings.HasPrefix(rel, ".github/workflows/") && (strings.HasSuffix(rel, ".yml") || strings.HasSuffix(rel, ".yaml"))
		script := stdScripted[ext] && !stdNotScripts.MatchString(rel)
		return isConfig || isWorkflow || script || base == "Cargo.toml" || base == "rust-toolchain.toml" || base == "build.rs"
	})
	reader := &blobReader{repo: repo, blobs: blobs}
	defer reader.close()
	dirtyCache := len(rsCache.Blobs) != before
	for rel, id := range blobs {
		if cacheableRS(rel) {
			if _, ok := rsCache.Blobs[id]; !ok {
				body := reader.read(rel)
				if reader.err == nil {
					rsCache.Blobs[id] = summarizeRSBlob(body)
					dirtyCache = true
				}
			}
		}
	}
	if dirtyCache && reader.err == nil && !hooks.readOnly {
		lock := &OsLock{path: p("cache", "standard-rs.lock")}
		if acquireSoon(lock) {
			if latest := readState[rsBlobCacheDoc](cacheFile); latest.Schema == cacheSchema {
				for k, v := range latest.Blobs {
					if _, exists := rsCache.Blobs[k]; !exists {
						rsCache.Blobs[k] = v
					}
				}
			}
			_ = writeJSON(cacheFile, rsCache)
			lock.release()
		}
	}
	hooks.rs = func(rel string) (rsBlobSummary, bool) {
		s, ok := rsCache.Blobs[blobs[rel]]
		return s, ok && cacheableRS(rel)
	}
	readWrapped := func(rel string) string {
		if s, ok := hooks.rs(rel); ok {
			return s.Stub
		}
		return reader.read(rel)
	}
	broken, err := standardRules(realPath(repo), files, readWrapped, hooks)
	if err == nil && reader.err != nil {
		err = fmt.Errorf("could not read the commit's files: %v", reader.err)
	}
	return broken, err
}

// standardReport gives the same diagnostics for direct and preflight standard checks.
func standardReport(broken []string) (string, int) {
	if len(broken) != 0 {
		return strings.Join(broken, "\n") + fmt.Sprintf("\napp standard: %d rule(s) broken\n", len(broken)), exitFailed
	}
	return "app standard: met\n", exitOK
}

// standardRow runs the standard as a preflight row: its lines in the row's log, exit 1 for a rule broken.
func standardRow(repo, sha, logPath string, noCargo bool) outcome {
	began := time.Now()
	broken, err := standardCommit(repo, sha)
	if noCargo {
		broken = slices.DeleteFunc(broken, func(line string) bool { return strings.Contains(line, "remains in Cargo.lock") })
	}
	text, code := standardReport(broken)
	if err != nil {
		text, code = "gate standard: "+err.Error()+"\n", exitUsage
	}
	_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
	_ = os.WriteFile(logPath, []byte(text), 0o644)
	return outcome{code, time.Since(began).Seconds(), false, logPath}
}

// cmdStandard is `gate standard [repo] [--commit SHA] [--write-ratchet]`: the files on disk as the
// `standard` row of a preflight reads them (default), or at a specific committed SHA (--commit).
// --write-ratchet is refused with --commit; unknown flags are rejected.
func cmdStandard(args []string) int {
	a, err := parseArgs(args, []string{"commit"}, []string{"write-ratchet"})
	if err != nil || len(a.pos) > 1 {
		eprint(either(err != nil, "gate standard: "+err.Error(), "usage: gate standard [repo] [--commit SHA] [--write-ratchet]"))
		return exitUsage
	}
	commitSHA := a.one("commit", "")
	writeRatchetAsked := a.flag["write-ratchet"]
	if commitSHA != "" && writeRatchetAsked {
		eprint("gate standard: --commit and --write-ratchet cannot be used together")
		return exitUsage
	}
	repo, err := repoFromArgs(a.pos)
	if err != nil {
		eprint(fmt.Sprintf("gate standard: not a git repository: %v", err))
		return exitUsage
	}
	var broken []string
	if writeRatchetAsked {
		err = writeRatchet(repo)
	}
	if err == nil {
		if commitSHA != "" {
			var resolved string
			resolved, err = gitLine(repo, "rev-parse", "--verify", commitSHA+"^{commit}")
			if err != nil {
				eprint(fmt.Sprintf("gate standard: --commit %s: no such commit", commitSHA))
				return exitUsage
			}
			broken, err = standardCommit(repo, resolved)
		} else {
			var diskSHA string
			diskSHA, err = filesAsked(repo, "", 0)
			if err == nil {
				broken, err = standardCommit(repo, diskSHA)
			}
		}
	}
	if err != nil {
		eprint("gate standard: " + err.Error())
		return exitUsage
	}
	text, code := standardReport(broken)
	fmt.Print(text)
	return code
}
