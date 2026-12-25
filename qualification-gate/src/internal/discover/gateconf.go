package discover

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// gateConfig is what a .gate.toml says. An unknown key is an error: a misspelt setting must not pass in silence.
type gateConfig struct {
	env, fingerprints, exclude []string
	allowVendor                []string // P076: folders that may hold a vendored registry (GATE-CONTRACT-FINAL.md:40)
	includeGo, docTests        bool     // docTests: each library crate's doc tests run with its compile (cargo test --doc)
	parallelTests              bool     // workspaces' tests run side by side: only where no two share a port or app data
	ci                         *outCI
	checks                     []outCheck
	setup                      []any
	ws                         map[string]*wsConf
}

type wsConf struct {
	dir, kind, toolchain, features  string
	onePass, tauriClear, releaseApp bool
	timeoutS                        int
	systems, extraReads             []string
	noAutoSetup                     bool
	set, extra                      map[string][]any // by stage: what replaces the discovered steps, and what is added to them
}

var stageNames = []string{"setup", "b", "build", "package", "tests"}

// reader reads typed values out of a parsed table; the first mistake it meets is the one it keeps.
type reader struct{ err error }

func (r *reader) bad(format string, a ...any) {
	if r.err == nil {
		r.err = fmt.Errorf(format, a...)
	}
}

func (r *reader) unknown(table map[string]any, where string, allowed ...string) {
	for _, key := range sortedKeys(table) {
		if !slices.Contains(allowed, key) {
			r.bad("unknown key %q in %s", key, where)
		}
	}
}

func (r *reader) list(v any, where string) []string {
	if v == nil {
		return nil
	}
	items, ok := v.([]any)
	if !ok {
		r.bad("%s must be a list of strings", where)
	}
	out := []string{}
	for _, item := range items {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		} else {
			r.bad("%s must be a list of non-empty strings", where)
		}
	}
	return out
}

func (r *reader) text(v any, where string) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	r.bad("%s must be a non-empty string", where)
	return ""
}

// need is a text the table must have.
func (r *reader) need(t map[string]any, key, at string) string {
	s, _ := t[key].(string)
	if s == "" {
		r.bad("%s needs a '%s'", at, key)
	}
	return s
}

func (r *reader) flag(v any, where string) bool {
	if v == nil {
		return false
	}
	b, ok := v.(bool)
	if !ok {
		r.bad("%s must be true or false", where)
	}
	return b
}

func (r *reader) seconds(v any, where string) int {
	if v == nil {
		return 0
	}
	n, ok := v.(int64)
	if !ok || n <= 0 || n > 3600 {
		r.bad("%s must be a whole number of seconds from 1 to 3600", where)
	}
	return int(n)
}

// table is a table-valued key; what is how its absence of shape is told.
func (r *reader) table(v any, what string) map[string]any {
	t, ok := v.(map[string]any)
	if v != nil && !ok {
		r.bad("%s", what)
	}
	return t
}

// steps reads a list of steps: each a command, or a table {cmd, reads, outputs, systems}.
func (r *reader) steps(v any, where string) []any {
	list, ok := v.([]any)
	if !ok {
		r.bad("%s must be a list of steps", where)
	}
	out := []any{}
	for i, item := range list {
		at := fmt.Sprintf("%s[%d]", where, i)
		switch s := item.(type) {
		case string:
			if strings.TrimSpace(s) == "" {
				r.bad("%s needs a command", at)
			}
			out = append(out, s)
		case map[string]any:
			r.unknown(s, at, "cmd", "reads", "outputs", "systems")
			out = append(out, outStep{Cmd: r.need(s, "cmd", at), Reads: r.list(s["reads"], at+".reads"),
				Outputs: r.list(s["outputs"], at+".outputs"), Systems: r.list(s["systems"], at+".systems")})
		default:
			r.bad("%s must be a command or a table", at)
		}
	}
	return out
}

func parseGateConfig(src string) (*gateConfig, error) {
	cfg := &gateConfig{includeGo: true, ws: map[string]*wsConf{}}
	if strings.TrimSpace(src) == "" {
		return cfg, nil
	}
	top, err := parseTOML(src)
	if err != nil {
		return nil, err
	}
	r := &reader{}
	r.unknown(top, "the top level", "env", "fingerprints", "exclude", "include_go", "doc_tests", "parallel_tests", "ci", "check", "workspace", "setup", "allow_vendor")
	cfg.env, cfg.fingerprints, cfg.exclude = r.list(top["env"], "'env'"), r.list(top["fingerprints"], "'fingerprints'"), r.list(top["exclude"], "'exclude'")
	cfg.allowVendor = r.list(top["allow_vendor"], "'allow_vendor'")
	for _, name := range cfg.env {
		if forbidden.MatchString(name) {
			r.bad("'env' names %s: the gate owns Cargo's folders and the compiler wrapper, so an app never sets them", name)
		}
	}
	cfg.docTests = r.flag(top["doc_tests"], "'doc_tests'")
	cfg.parallelTests = r.flag(top["parallel_tests"], "'parallel_tests'")
	if top["include_go"] != nil {
		cfg.includeGo = r.flag(top["include_go"], "'include_go'")
	}
	if top["ci"] != nil {
		ci := r.table(top["ci"], "[ci] must be a table")
		r.unknown(ci, "[ci]", "workflow", "ref")
		cfg.ci = &outCI{Workflow: r.need(ci, "workflow", "[ci]"), Ref: r.text(ci["ref"], "[ci] ref")}
	}
	if top["setup"] != nil {
		cfg.setup = r.steps(top["setup"], "'setup'")
	}
	checks, _ := top["check"].([]any)
	if top["check"] != nil && checks == nil {
		r.bad("check must be written [[check]]")
	}
	seen := map[string][][]string{}
	for i, raw := range checks {
		at := fmt.Sprintf("[[check]] #%d", i+1)
		item, _ := raw.(map[string]any)
		r.unknown(item, at, "id", "cmd", "dir", "kind", "reads", "systems", "timeout_s", "reads_commit", "workspace", "named")
		c := outCheck{ID: r.need(item, "id", at), Workspace: r.text(item["workspace"], at+" workspace"), Cmd: r.need(item, "cmd", at), Dir: r.text(item["dir"], at+" dir"),
			Reads: r.list(item["reads"], at+" reads"), Systems: r.list(item["systems"], at+" systems"), TimeoutS: r.seconds(item["timeout_s"], at+" timeout_s"),
			ReadsCommit: r.flag(item["reads_commit"], at+" reads_commit"), Named: r.flag(item["named"], at+" named")}
		if c.ID == "standard" || strings.HasPrefix(c.ID, "fmt-") || strings.HasPrefix(c.ID, "lock-") || strings.HasPrefix(c.ID, "release-") || strings.HasPrefix(c.ID, "lint-") || strings.HasPrefix(c.ID, "types-") {
			r.bad("%s: the id %q is the gate's own: it writes the standard, fmt-*, lock-*, release-*, lint-* and types-* checks itself", at, c.ID)
		}
		for _, prior := range seen[c.ID] {
			// Checks may share an id only when each names systems and none is named twice (one per OS).
			if len(prior) == 0 || len(c.Systems) == 0 || slices.ContainsFunc(c.Systems, func(s string) bool { return slices.Contains(prior, s) }) {
				r.bad("%s: duplicate check id %q (a shared id needs non-overlapping 'systems' on every entry)", at, c.ID)
				break
			}
		}
		seen[c.ID] = append(seen[c.ID], c.Systems)
		cfg.checks = append(cfg.checks, c)
	}
	spaces := map[string]any{}
	if top["workspace"] != nil {
		if spaces = r.table(top["workspace"], "workspace must be written [workspace.<id>]"); spaces == nil {
			spaces = map[string]any{}
		}
	}
	for _, id := range sortedKeys(spaces) {
		item := r.table(spaces[id], "[workspace."+id+"] must be a table")
		cfg.ws[id] = parseWorkspaceConf(r, id, item)
	}
	return cfg, r.err
}

func parseWorkspaceConf(r *reader, id string, item map[string]any) *wsConf {
	at := "[workspace." + id + "]"
	allowed := []string{"dir", "kind", "toolchain", "features", "one_pass", "clear_tauri_bundle", "release_app", "timeout_s", "systems", "extra_reads", "no_auto_setup"}
	for _, name := range stageNames {
		allowed = append(allowed, name, "extra_"+name)
	}
	r.unknown(item, at, allowed...)
	w := &wsConf{set: map[string][]any{}, extra: map[string][]any{}, dir: r.text(item["dir"], at+" dir"), kind: r.text(item["kind"], at+" kind"),
		toolchain: r.text(item["toolchain"], at+" toolchain"), features: r.text(item["features"], at+" features"),
		onePass: r.flag(item["one_pass"], at+" one_pass"), tauriClear: r.flag(item["clear_tauri_bundle"], at+" clear_tauri_bundle"),
		noAutoSetup: r.flag(item["no_auto_setup"], at+" no_auto_setup"), releaseApp: r.flag(item["release_app"], at+" release_app"), timeoutS: r.seconds(item["timeout_s"], at+" timeout_s"),
		systems: r.list(item["systems"], at+" systems"), extraReads: r.list(item["extra_reads"], at+" extra_reads")}
	if w.dir != "" {
		rawDir := strings.ReplaceAll(w.dir, "\\", "/")
		if strings.HasPrefix(rawDir, "/") {
			r.bad("%s dir %q must be inside the repository", at, w.dir)
		}
		w.dir = path.Clean(rawDir)
		if w.dir == ".." || strings.HasPrefix(w.dir, "../") {
			r.bad("%s dir %q leaves the repository", at, w.dir)
		}
	}
	switch w.kind {
	case "rust":
		w.kind = "cargo"
	case "", "cargo", "go", "node":
	default:
		r.bad(`%s: 'kind' is "rust", "go" or "node"`, at)
	}
	if w.features != "" && !featValue.MatchString(w.features) {
		r.bad("%s features must be a comma-separated feature list, not %q", at, w.features)
	}
	for _, name := range stageNames {
		for key, into := range map[string]map[string][]any{name: w.set, "extra_" + name: w.extra} {
			if item[key] != nil {
				into[name] = r.steps(item[key], at+" "+key)
			}
		}
	}
	return w
}
