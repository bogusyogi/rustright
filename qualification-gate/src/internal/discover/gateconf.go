package discover

import (
	"fmt"
	"path"
	"strings"
)

// gateConfig is what a .gate.toml says. An unknown key is an error: a misspelt setting must not pass in silence.
type gateConfig struct {
	env, fingerprints, exclude []string
	includeGo                  bool
	ci                         *outCI
	checks                     []outCheck
	ws                         map[string]*wsConf
}

type wsConf struct {
	dir, kind, toolchain, features string
	onePass, tauriClear            bool
	timeoutS                       int
	systems, extraReads            []string
	noAutoSetup                    bool
	set, extra                     map[string][]any // by stage: what replaces the discovered steps, and what is added to them
}

var stageNames = []string{"setup", "b", "build", "package", "tests"}

func unknownKeys(table map[string]any, where string, allowed ...string) error {
	for _, key := range sortedKeys(table) {
		ok := false
		for _, a := range allowed {
			ok = ok || a == key
		}
		if !ok {
			return fmt.Errorf("unknown key %q in %s", key, where)
		}
	}
	return nil
}

func strList(v any, where string) ([]string, error) {
	if v == nil {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be a list of strings", where)
	}
	out := []string{}
	for _, item := range list {
		s, ok := item.(string)
		if !ok || s == "" {
			return nil, fmt.Errorf("%s must be a list of non-empty strings", where)
		}
		out = append(out, s)
	}
	return out, nil
}

func text(v any, where string) (string, error) {
	if v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok || s == "" {
		return "", fmt.Errorf("%s must be a non-empty string", where)
	}
	return s, nil
}

func flag(v any, where string) (bool, error) {
	if v == nil {
		return false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, fmt.Errorf("%s must be true or false", where)
	}
	return b, nil
}

func seconds(v any, where string) (int, error) {
	if v == nil {
		return 0, nil
	}
	n, ok := v.(int64)
	if !ok || n <= 0 || n > 3600 {
		return 0, fmt.Errorf("%s must be a whole number of seconds from 1 to 3600", where)
	}
	return int(n), nil
}

// steps reads a list of steps: each a command, or a table {cmd, reads, outputs, systems}.
func steps(v any, where string) ([]any, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be a list of steps", where)
	}
	out := []any{}
	for i, item := range list {
		at := fmt.Sprintf("%s[%d]", where, i)
		switch s := item.(type) {
		case string:
			if strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("%s needs a command", at)
			}
			out = append(out, s)
		case map[string]any:
			if err := unknownKeys(s, at, "cmd", "reads", "outputs", "systems"); err != nil {
				return nil, err
			}
			step := outStep{}
			var err error
			if step.Cmd, err = text(s["cmd"], at+".cmd"); err != nil || step.Cmd == "" {
				return nil, fmt.Errorf("%s needs a 'cmd'", at)
			}
			for key, into := range map[string]*[]string{"reads": &step.Reads, "outputs": &step.Outputs, "systems": &step.Systems} {
				if *into, err = strList(s[key], at+"."+key); err != nil {
					return nil, err
				}
			}
			out = append(out, step)
		default:
			return nil, fmt.Errorf("%s must be a command or a table", at)
		}
	}
	return out, nil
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
	if err := unknownKeys(top, "the top level", "env", "fingerprints", "exclude", "include_go", "ci", "check", "workspace"); err != nil {
		return nil, err
	}
	for key, into := range map[string]*[]string{"env": &cfg.env, "fingerprints": &cfg.fingerprints, "exclude": &cfg.exclude} {
		if *into, err = strList(top[key], "'"+key+"'"); err != nil {
			return nil, err
		}
	}
	for _, name := range cfg.env {
		if forbidden.MatchString(name) {
			return nil, fmt.Errorf("'env' names %s: the gate owns Cargo's folders and the compiler wrapper, so an app never sets them", name)
		}
	}
	if top["include_go"] != nil {
		if cfg.includeGo, err = flag(top["include_go"], "'include_go'"); err != nil {
			return nil, err
		}
	}
	if raw := top["ci"]; raw != nil {
		ci, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("[ci] must be a table")
		}
		if err := unknownKeys(ci, "[ci]", "workflow", "ref"); err != nil {
			return nil, err
		}
		cfg.ci = &outCI{}
		if cfg.ci.Workflow, err = text(ci["workflow"], "[ci] workflow"); err != nil || cfg.ci.Workflow == "" {
			return nil, fmt.Errorf("[ci] needs a 'workflow'")
		}
		if cfg.ci.Ref, err = text(ci["ref"], "[ci] ref"); err != nil {
			return nil, err
		}
	}
	checks, _ := top["check"].([]any)
	if top["check"] != nil && checks == nil {
		return nil, fmt.Errorf("check must be written [[check]]")
	}
	seenChecks := map[string]bool{}
	for i, raw := range checks {
		at := fmt.Sprintf("[[check]] #%d", i+1)
		item, _ := raw.(map[string]any)
		if err := unknownKeys(item, at, "id", "cmd", "dir", "kind", "reads", "systems", "timeout_s"); err != nil {
			return nil, err
		}
		c := outCheck{}
		if c.ID, err = text(item["id"], at+" id"); err != nil || c.ID == "" {
			return nil, fmt.Errorf("%s needs an 'id'", at)
		}
		if c.ID == "standard" || strings.HasPrefix(c.ID, "fmt-") || strings.HasPrefix(c.ID, "lock-") {
			return nil, fmt.Errorf("%s: the id %q is the gate's own: it writes the standard, fmt-* and lock-* checks itself", at, c.ID)
		}
		if seenChecks[c.ID] {
			return nil, fmt.Errorf("%s: duplicate check id %q", at, c.ID)
		}
		seenChecks[c.ID] = true
		if c.Cmd, err = text(item["cmd"], at+" cmd"); err != nil || c.Cmd == "" {
			return nil, fmt.Errorf("%s needs a 'cmd'", at)
		}
		if c.Dir, err = text(item["dir"], at+" dir"); err != nil {
			return nil, err
		}
		if c.Reads, err = strList(item["reads"], at+" reads"); err != nil {
			return nil, err
		}
		if c.Systems, err = strList(item["systems"], at+" systems"); err != nil {
			return nil, err
		}
		if c.TimeoutS, err = seconds(item["timeout_s"], at+" timeout_s"); err != nil {
			return nil, err
		}
		cfg.checks = append(cfg.checks, c)
	}
	spaces, _ := top["workspace"].(map[string]any)
	if top["workspace"] != nil && spaces == nil {
		return nil, fmt.Errorf("workspace must be written [workspace.<id>]")
	}
	for _, id := range sortedKeys(spaces) {
		item, ok := spaces[id].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("[workspace.%s] must be a table", id)
		}
		if cfg.ws[id], err = parseWorkspaceConf(id, item); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

func parseWorkspaceConf(id string, item map[string]any) (*wsConf, error) {
	at := "[workspace." + id + "]"
	allowed := []string{"dir", "kind", "toolchain", "features", "one_pass", "clear_tauri_bundle", "timeout_s", "systems", "extra_reads", "no_auto_setup"}
	for _, name := range stageNames {
		allowed = append(allowed, name, "extra_"+name)
	}
	if err := unknownKeys(item, at, allowed...); err != nil {
		return nil, err
	}
	w := &wsConf{set: map[string][]any{}, extra: map[string][]any{}}
	var err error
	if w.dir, err = text(item["dir"], at+" dir"); err != nil {
		return nil, err
	}
	if w.dir != "" {
		rawDir := strings.ReplaceAll(w.dir, "\\", "/")
		if strings.HasPrefix(rawDir, "/") {
			return nil, fmt.Errorf("%s dir %q must be inside the repository", at, w.dir)
		}
		w.dir = path.Clean(rawDir)
		if w.dir == ".." || strings.HasPrefix(w.dir, "../") {
			return nil, fmt.Errorf("%s dir %q leaves the repository", at, w.dir)
		}
	}
	if w.kind, err = text(item["kind"], at+" kind"); err != nil {
		return nil, err
	}
	switch w.kind {
	case "rust":
		w.kind = "cargo"
	case "", "cargo", "go", "node":
	default:
		return nil, fmt.Errorf(`%s: 'kind' is "rust", "go" or "node"`, at)
	}
	if w.toolchain, err = text(item["toolchain"], at+" toolchain"); err != nil {
		return nil, err
	}
	if w.features, err = text(item["features"], at+" features"); err != nil {
		return nil, err
	}
	if w.features != "" && !featValue.MatchString(w.features) {
		return nil, fmt.Errorf("%s features must be a comma-separated feature list, not %q", at, w.features)
	}
	if w.onePass, err = flag(item["one_pass"], at+" one_pass"); err != nil {
		return nil, err
	}
	if w.tauriClear, err = flag(item["clear_tauri_bundle"], at+" clear_tauri_bundle"); err != nil {
		return nil, err
	}
	if w.noAutoSetup, err = flag(item["no_auto_setup"], at+" no_auto_setup"); err != nil {
		return nil, err
	}
	if w.timeoutS, err = seconds(item["timeout_s"], at+" timeout_s"); err != nil {
		return nil, err
	}
	if w.systems, err = strList(item["systems"], at+" systems"); err != nil {
		return nil, err
	}
	if w.extraReads, err = strList(item["extra_reads"], at+" extra_reads"); err != nil {
		return nil, err
	}
	for _, name := range stageNames {
		if item[name] != nil {
			if w.set[name], err = steps(item[name], at+" "+name); err != nil {
				return nil, err
			}
		}
		if item["extra_"+name] != nil {
			if w.extra[name], err = steps(item["extra_"+name], at+" extra_"+name); err != nil {
				return nil, err
			}
		}
	}
	return w, nil
}
