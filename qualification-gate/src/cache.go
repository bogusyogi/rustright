// Content-keyed passes; schema changes invalidate only affected evidence.
package main

import "slices"

// Schema 3 binds per-file checks to all inputs. Change the schema only when pass semantics change.
const keySchema = 3

// Extra is the part of a key that is not the command or the inputs.
type Extra struct {
	Dir        string   `json:"dir"`
	Setup      []string `json:"setup"`
	Context    Context  `json:"context"`
	Builds     string   `json:"builds,omitempty"`      // tests: the commands that build what they test
	BuildProof string   `json:"build_proof,omitempty"` // tests and packages: digest of the producers' sealed outputs
	Tags       string   `json:"tags,omitempty"`        // workspaces that read tags: the repository's tags
	Revision   string   `json:"revision,omitempty"`    // packages and commands that name GATE_COMMIT
	Staged     string   `json:"staged,omitempty"`      // a workspace that takes inputs: what its producers stored
}

func sortedPairs(inputs [][2]string) [][2]string {
	out := append([][2]string{}, inputs...)
	slices.SortFunc(out, func(a, b [2]string) int { return slices.Compare(a[:], b[:]) })
	return out
}

func cacheKey(kind, ident, cmd string, inputs [][2]string, extra any) string {
	schema := either(kind == "check" || kind == "setup" || kind == "test", 5, keySchema) // Require per-invocation Node results and direct Rust compiler admission.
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

func cacheGet(k string, accepts ...func(M) bool) bool {
	return cacheRecordDecision(readJSON(cachePath(k)), k, accepts...) == "hit"
}

func cacheRecordDecision(record M, key string, accepts ...func(M) bool) string {
	switch {
	case record == nil:
		return "record_missing_or_unreadable"
	case str(record, "key") != key:
		return "key_mismatch"
	case str(record, "status") != "pass":
		return "record_not_pass"
	case len(accepts) > 0 && !accepts[0](record):
		return "revision_mismatch"
	}
	return "hit"
}

// cachePut records that a step passed for this key: the next run of the same inputs is not run again.
func cachePut(k, kind, ident, commit, job string, seconds float64, dirtyAnchor string) {
	_ = writeJSON(cachePath(k), M{"key": k, "status": "pass", "kind": kind, "id": ident, "job": job,
		"first_commit": commit, "seconds": round3(seconds), "stored_at": now(), "dirty_anchor": dirtyAnchor})
}
