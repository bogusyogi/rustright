// Content-keyed passes; schema changes invalidate only affected evidence.
package main

import "sort"

// Schema 3 binds each check to all its inputs. Change the schema only when pass semantics change.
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
	switch kind {
	case "setup":
		// 26 December 2026: a setup's pass now also says that no refused compile was swallowed (P120, setup.go), so setups run once more too.
		schema = 6 // 5: per-invocation Node results and direct Rust compiler admission
	case "check", "test":
		// 26 December 2026: a pass now also says that no refused compile was swallowed and that tests ran (P120, P165). What an older Gate
		// stored does not say that, so checks and tests run once more after the update; builds are kept.
		schema = 6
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

// cachePut records that a step passed for this key: the next run of the same inputs is not run again.
func cachePut(k, kind, ident, commit, job string, seconds float64, cmd string, inputs [][2]string, extra any) {
	if err := writeJSON(cachePath(k), M{"key": k, "status": "pass", "kind": kind, "id": ident, "job": job,
		"first_commit": commit, "seconds": round3(seconds), "stored_at": now()}); err != nil { // the step runs again next time: its pass is not kept (attack 24, 3)
		eprint("gate: a pass could not be stored, so " + ident + " runs again next time: " + err.Error())
	}
}
