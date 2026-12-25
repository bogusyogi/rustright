package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The archive seal and the last-built marker cannot attest to the live target
// that a downstream packaging command will actually read.
func TestWarmPackageDoesNotConsumeChangedLiveProduct(t *testing.T) {
	j := newJourney(t)
	j.write("src.txt", "fixture input\n")
	target := filepath.Join(j.home, "builds", stageKey(t, j.envBox), "out", "app")
	product, archive := filepath.Join(target, "artifact"), filepath.Join(target, "archive")
	j.plan(planOf(nil, space("app", map[string]any{
		"build":   []any{makes(j.note("built")+" && "+stepCmd("made", "artifact", "good"), "artifact")},
		"tests":   []string{j.note("tested")},
		"package": []any{makes(j.note("packed")+" && "+stepCmd("made-from", "archive", product), "archive")},
	})))
	j.commit("declare one sealed producer and a downstream package")
	j.ask(0, "build", "--workspace", "app")
	j.ask(0, "build", "--workspace", "app")
	if got := j.noted(); got != "built,tested" || readText(t, product) != "good" ||
		!exists(filepath.Join(target, ".gate-last-built.json")) || exists(archive) {
		t.Fatalf("expected warm build/test, a retained product and no package, got %q", got)
	}
	if err := os.WriteFile(product, []byte("oops"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, doc := gateJSON(t, j.envBox, "build", "--workspace", "app", "--to", "package")
	if strings.Contains(j.noted(), "packed") {
		if got := readText(t, archive); got != "good" {
			t.Errorf("package executed using unsealed live bytes %q: exit %d, note %q, receipt %v", got, code, j.noted(), doc)
		}
	} else if code == 0 {
		t.Errorf("Gate passed without producing the requested package: %v", doc)
	}
}
