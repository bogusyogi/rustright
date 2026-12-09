// Content-keyed passes; schema changes invalidate only affected evidence.
package main

import (
	"sort"
	"strings"
)

// keySchema is bumped only if the meaning of a stored pass changes. It is
// not the gate's version and does not move when the gate's code does.
// 3: the first schema of the Go gate. Per-file checks now key on the other
// files they read.
const keySchema = 3

// Extra is the part of a key that is not the command or the inputs.
type Extra struct {
	Dir     string   `json:"dir"`
	Setup   []string `json:"setup"`
	Context Context  `json:"context"`
	Builds  string   `json:"builds,omitempty"` // tests: the commands that build what they test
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
	if kind == "check" || kind == "files" || kind == "setup" || kind == "test" {
		schema = 4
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

func cacheSlot(kind, ident string) string {
	return p("cache", "slots", digestOf([]string{kind, ident})+".json")
}

// cacheGet is true for a stored pass. Asking is a use of the pass and what
// it stored, and gate trim judges by the last use.
func cacheGet(k string) bool {
	record := readJSON(cachePath(k))
	return record != nil && str(record, "status") == "pass" && touch(cachePath(k), p("artifacts", k), sumsFile(k))
}

func cachePut(k, kind, ident, commit, job string, seconds float64, cmd string, inputs [][2]string, extra any) {
	_ = writeJSON(cachePath(k), M{"status": "pass", "kind": kind, "id": ident, "job": job, "gate": runtimeDigest(),
		"first_commit": commit, "seconds": round3(seconds), "stored_at": now()})
	cacheNote(kind, ident, cmd, inputs, extra)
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
func cacheNote(kind, ident, cmd string, inputs [][2]string, extra any) {
	_ = writeJSON(cacheSlot(kind, ident), M{"cmd": cmd, "extra": digestOf(extra),
		"inputs": sortedPairs(inputs)})
}
