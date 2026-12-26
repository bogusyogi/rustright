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
	reads := 0
	owned, why := stage(func() float64 {
		reads++
		return either(reads == 1, 30., 0.) // admission starts with time; verified proof resolution exhausts it
	})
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
