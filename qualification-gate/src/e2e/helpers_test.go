package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func cacheOf(t *testing.T, result map[string]any, step string) map[string]any {
	t.Helper()
	cache, _ := stepNamed(result, step)["cache"].(map[string]any)
	if cache == nil {
		t.Fatalf("step %s has no audit: %v", step, result)
	}
	return cache
}

func lastStep(result map[string]any) map[string]any {
	steps := result["steps"].([]any)
	return steps[len(steps)-1].(map[string]any)
}

func pathOf(b *envBox) (string, string) {
	for k, v := range b.env {
		if strings.EqualFold(k, "PATH") {
			return k, v
		}
	}
	return "PATH", ""
}

func withPathFirst(b *envBox, dirs ...string) []string {
	key, value := pathOf(b)
	env := []string{key + "=" + strings.Join(append(dirs, value), string(os.PathListSeparator))}
	for k, v := range b.env {
		if k != key {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// standinBox is a repository of two Cargo crates, as twoCrates writes it, with its step list.
type standinBox struct {
	*envBox
	cfg map[string]any
}

func newStandinBox(t *testing.T) *standinBox {
	t.Helper()
	b, cfg := twoCrates(t, true)
	committed(b, cfg, "workspace")
	return &standinBox{envBox: b, cfg: cfg}
}

func (s *standinBox) ws() map[string]any { return mainWorkspace(s.cfg) }

func (s *standinBox) recommit(msg string) string { return committed(s.envBox, s.cfg, msg) }

func (s *standinBox) logLines(name string) []string {
	raw, _ := os.ReadFile(filepath.Join(s.home, "logs", name))
	if strings.TrimSpace(string(raw)) == "" {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

// attempt asks for a build and returns how the wait ended and the job's result.
func (s *standinBox) attempt(t *testing.T, to string, extra ...string) (int, map[string]any) {
	t.Helper()
	_, reply := s.runJSON(to, extra...)
	if reply["status"] != "queued" {
		t.Fatalf("the request: %v", reply)
	}
	code, results := s.waitJobs(reply)
	return code, results[0]
}

// build asks for a build that must pass.
func (s *standinBox) build(t *testing.T, extra ...string) map[string]any {
	t.Helper()
	code, result := s.attempt(t, "build", extra...)
	if code != 0 {
		t.Fatalf("the build: %d %v", code, result)
	}
	return result
}

func (s *standinBox) nothingNoted(t *testing.T) {
	t.Helper()
	if noted := append(s.logLines("cache-alerts.log"), s.logLines("cache-anomalies.jsonl")...); len(noted) != 0 {
		t.Fatalf("the audit noted a rebuild that was right: %v", noted)
	}
}

func (s *standinBox) answeredFromStore(t *testing.T) map[string]any {
	t.Helper()
	code, reply := s.runJSON("build")
	if code != 0 || reply["status"] != "pass" || len(reply["jobs"].([]any)) != 0 {
		t.Fatalf("the same request again ran something: %d %v", code, reply)
	}
	return reply
}

func problemsOf(reply map[string]any) (out []string) {
	for _, p := range reply["problems"].([]any) {
		out = append(out, p.(string))
	}
	return out
}
