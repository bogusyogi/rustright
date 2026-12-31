package main

import (
	"fmt"
	"testing"
)

func TestResolvedPlansStayPrivateAndFollowTheCommit(t *testing.T) {
	r := stdApp(t)
	sha := r.commit()
	if head, err := gitLine(r.dir, "rev-parse", "HEAD"); err != nil || head != sha {
		t.Fatalf("head %q, %v", head, err)
	}
	for _, ref := range []string{"HEAD", sha} {
		cfg, _, err := resolveConfig(r.dir, ref)
		if err != nil || len(cfg.Workspaces) == 0 || len(cfg.Checks) == 0 {
			t.Fatalf("initial plan %s: %v", ref, err)
		}
		cfg.Workspaces[0].ID = "poison"
		cfg.Checks[0].ID = "poison"
		delete(cfg.committed, "app/Cargo.toml")
	}
	r.write(".gate.toml", "invalid = [\n")
	moved := r.commit()
	for _, ref := range []string{"HEAD", moved} {
		if _, _, err := resolveConfig(r.dir, ref); err == nil {
			t.Fatalf("accepted changed manifest at %s", ref)
		}
	}
	cfg, _, err := resolveConfig(r.dir, sha)
	if err != nil || cfg.Checks[0].ID == "poison" || cfg.Workspaces[0].ID == "poison" || !cfg.committed["app/Cargo.toml"] {
		t.Fatalf("shared mutable configuration or changed pinned commit: %v", err)
	}
	if _, _, err := resolveConfig(r.dir, sha, now()-1); err == nil {
		t.Fatal("a warm plan bypassed the deadline")
	}
}

func TestResolvedPlanWorkDoesNotRescanSources(t *testing.T) {
	r := stdApp(t)
	for i := range 100 {
		r.write(fmt.Sprintf("app/crates/core/src/part%d.rs", i), fmt.Sprintf("pub fn part%d() {}\n", i))
	}
	sha := r.commit()
	if head, err := gitLine(r.dir, "rev-parse", "HEAD"); err != nil || head != sha {
		t.Fatalf("head %q, %v", head, err)
	}
	// Compare two populated, byte-identical histories. A moving ref must
	// be resolved anew. A fixed commit only needs fresh mutable state.
	measure := func(ref string) float64 {
		return testing.AllocsPerRun(2, func() {
			cfg, _, err := resolveConfig(r.dir, ref)
			if err != nil || len(cfg.Workspaces) == 0 {
				t.Fatalf("resolve %s: %v", ref, err)
			}
		})
	}
	fresh, warm := measure("HEAD"), measure(sha)
	t.Logf("discovery fresh=%.0f fixed=%.0f", fresh, warm)
	if warm*4 >= fresh*3 {
		t.Fatalf("fixed commit reprocessed managed source files: %.0f of %.0f allocations", warm, fresh)
	}
}
