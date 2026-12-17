// Content-keyed passes; schema changes invalidate only affected evidence.
package main

import (
	"sort"
	"strings"
)

// Schema 3 binds per-file checks to all inputs. Change the schema only when pass semantics change.
const keySchema = 3

// Extra is the part of a key that is not the command or the inputs.
type Extra struct {
	Dir     string   `json:"dir"`
	Setup   []string `json:"setup"`
	Context Context  `json:"context"`
	Builds  string   `json:"builds,omitempty"` // tests: the commands that build what they test
	Tags    string   `json:"tags,omitempty"`   // workspaces that read tags: the repository's tags
	Staged  string   `json:"staged,omitempty"` // a workspace that takes inputs: what its producers stored
}

func sortedPairs(inputs [][2]string) [][2]string {
	out := append([][2]string{}, inputs...)
	sort.Slice(out, func(i, j int) bool {
		return out[i][0] < out[j][0] || (out[i][0] == out[j][0] && out[i][1] < out[j][1])
	})
	return out
}

func cacheKey(kind, ident, cmd string, inputs [][2]string, extra any) string {
	schema := keySchema
	if kind == "check" || kind == "files" || kind == "blueprint" || kind == "setup" || kind == "test" {
		schema = 5 // Require per-invocation Node results and direct Rust compiler admission.
	}
	return digestOf(struct {
		Schema int         `json:"schema"`
		Kind   string      `json:"kind"`
		ID     string      `json:"id"`
		Cmd    string      `json:"cmd"`
		Inputs [][2]string `json:"inputs"`
		Extra  any         `json:"extra"`
	}{schema, kind, ident, cmd, sortedPairs(inputs), extra})
}

func cachePath(k string) string { return p("cache", k[:2], k+".json") }

// cacheSlot is where a step's last pass is described, for whyMissed and for estimates (G16). ident is canonical:
// repository/workspace/stage:n for a workspace's step, repository/check for a check, so that two repositories' or
// two steps' records never share a slot (RR-05).
func cacheSlot(kind, ident string) string {
	return p("cache", "slots", digestOf([]string{kind, ident})+".json")
}

func stepIdent(rkey, wsID, step string) string { return rkey + "/" + wsID + "/" + step }

func cacheGet(k string) bool {
	record := readJSON(cachePath(k))
	return str(record, "key") == k && str(record, "status") == "pass" && used(cachePath(k))
}

func cachePut(k, kind, ident, commit, job string, seconds float64, cmd string, inputs [][2]string, extra any) {
	_ = writeJSON(cachePath(k), M{"key": k, "status": "pass", "kind": kind, "id": ident, "job": job,
		"first_commit": commit, "seconds": round3(seconds), "stored_at": now()})
	cacheNote(kind, ident, cmd, inputs, extra, seconds)
	noteSeconds(kind, ident, seconds)
}

// noteSeconds keeps the longest a step has run, whether it passed, failed or was ended at its cap, and the longest
// of its stage on the machine (G16, RR-04): an estimate made from them is never a warm pass's time alone.
func noteSeconds(kind, ident string, seconds float64) {
	for _, key := range []string{kind + "/" + ident, kind} {
		path := p("cache", "times", digestOf([]string{key})+".json")
		if worst, _ := num(readJSON(path), "seconds"); seconds > worst {
			_ = writeJSON(path, M{"seconds": round3(seconds)})
		}
	}
}

// stepSeconds is what a step is estimated at: the longest it has run, or its last pass if that is longer. With
// ident empty, the longest any step of that stage has run on the machine.
func stepSeconds(kind, ident string) (float64, bool) {
	worst, ok := num(readJSON(p("cache", "times", digestOf([]string{strings.TrimSuffix(kind+"/"+ident, "/")})+".json")), "seconds")
	if last, known := lastSeconds(kind, ident); known && ident != "" {
		return max(worst, last), true
	}
	return worst, ok
}

// lastSeconds is how long the step took the last time it passed, whatever its inputs were then (G16 estimates).
func lastSeconds(kind, ident string) (float64, bool) {
	return num(readJSON(cacheSlot(kind, ident)), "seconds")
}

// whyMissed says why a step has no stored pass, by comparing it with the
// last time the same step passed.
func whyMissed(kind, ident, cmd string, inputs [][2]string, extra any) string {
	var last struct {
		Cmd    string      `json:"cmd"`
		Extra  string      `json:"extra"`
		Inputs [][2]string `json:"inputs"`
	}
	if !readJSONInto(cacheSlot(kind, ident), &last) {
		return "first run of this step"
	}
	if last.Cmd != cmd {
		return "its command changed"
	}
	if last.Extra != digestOf(extra) {
		return "its folder, setup, toolchain, environment or build commands changed"
	}
	before := map[string]string{}
	for _, pair := range last.Inputs {
		before[pair[0]] = pair[1]
	}
	var changed []string
	for _, pair := range inputs {
		if before[pair[0]] != pair[1] {
			changed = append(changed, pair[0])
		}
	}
	if len(changed) > 0 {
		sort.Strings(changed)
		return "changed: " + strings.Join(changed[:min(len(changed), 8)], ", ")
	}
	return "no pass stored for these inputs"
}

// cacheNote records what a step last passed with, for whyMissed, without
// storing a pass.
func cacheNote(kind, ident, cmd string, inputs [][2]string, extra any, seconds float64) {
	_ = writeJSON(cacheSlot(kind, ident), M{"cmd": cmd, "extra": digestOf(extra),
		"inputs": sortedPairs(inputs), "seconds": round3(seconds)})
}
