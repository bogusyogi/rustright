// Content-keyed passes; schema changes invalidate only affected evidence.
package main

import (
	"fmt"
	"sort"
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
	if kind == "check" || kind == "setup" || kind == "test" {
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

func stepIdent(rkey, wsID, step string) string { return rkey + "/" + wsID + "/" + step }

func cacheGet(k string) bool {
	record := readJSON(cachePath(k))
	return str(record, "key") == k && str(record, "status") == "pass"
}

// cachePut records that a step passed for this key: the next run of the same inputs is not run again. It gives why that could not be written, or "".
func cachePut(k, kind, ident, commit, job string, seconds float64, cmd string, inputs [][2]string, extra any) string {
	err := writeJSON(cachePath(k), M{"key": k, "status": "pass", "kind": kind, "id": ident, "job": job,
		"first_commit": commit, "seconds": round3(seconds), "stored_at": now()})
	return either(err == nil, "", fmt.Sprintf("this passed, but its pass could not be stored, so nothing can rely on it: %v", err))
}
