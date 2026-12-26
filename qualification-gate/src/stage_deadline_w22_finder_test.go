package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExpiredProofResolutionDoesNotTouchPriorStaging(t *testing.T) {
	root, stage := stageDeadlineFixture(t)
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(root, "older-staging")
	if err := os.WriteFile(sentinel, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Dir(root)
	sha, err := gitLine(repo, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	ownershipRead := strings.Join([]string{repo, "ls-tree", "--name-only", sha, "--", ".gate-inputs", ""}, "\x00")
	if _, cached := fixedAnswers.Load(ownershipRead); cached {
		t.Fatal("fixture unexpectedly warmed the exact ownership read")
	}
	owned, why := stage(func() float64 {
		// Expire only when the real immutable reserved-path proof has succeeded.
		_, proven := fixedAnswers.Load(ownershipRead)
		return either(proven, 0., 30.)
	})
	if answer, proven := fixedAnswers.Load(ownershipRead); !proven || answer != "" {
		t.Fatalf("deadline witness never reached a successful reserved-path proof: %q (%v)", answer, proven)
	}
	if owned || !strings.Contains(why, "deadline") || readText(sentinel) != "keep me" {
		t.Fatalf("proof elapsed the budget but staging changed prior scratch: owned=%v, %q, sentinel=%q", owned, why, readText(sentinel))
	}
}

func TestExpiredStageDoesNotStartAnotherCopyOrManifest(t *testing.T) {
	for _, tc := range []struct {
		name             string
		samplesBeforeEnd int
		copied           bool
	}{{"before copy", 2, false}, {"before manifest", 3, true}} {
		t.Run(tc.name, func(t *testing.T) {
			root, stage := stageDeadlineFixture(t)
			reads := 0
			owned, why := stage(func() float64 {
				reads++
				return either(reads <= tc.samplesBeforeEnd, 30., 0.)
			})
			if !owned || !strings.Contains(why, "deadline") ||
				exists(filepath.Join(root, "producer", "payload")) != tc.copied ||
				exists(filepath.Join(root, "manifest.json")) {
				t.Fatalf("a later filesystem operation crossed the budget: owned=%v, %q, reads=%d", owned, why, reads)
			}
		})
	}
}
