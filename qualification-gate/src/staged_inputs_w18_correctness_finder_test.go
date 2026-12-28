package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConsumerCannotUseProducerSealOutsideItsAdmittedKey(t *testing.T) {
	f := newStagedConsumerFixture(t)
	if err := os.WriteFile(f.switchFile, []byte("ready"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(f.scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(f.scratch, "untouched-on-refusal")
	if err := os.WriteFile(sentinel, []byte("untouched"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := f.run()
	if _, err := os.Stat(f.switchFile); !os.IsNotExist(err) {
		t.Fatalf("runtime Go readiness did not switch the producer after planning: %v", err)
	}
	if got["status"] != "refused" || readText(f.runLog) != "" {
		t.Fatalf("consumer used a producer generation outside its admitted cache key: %v; log %q", got, readText(f.runLog))
	}
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "untouched" {
		t.Fatalf("proof refusal modified the still-unowned scratch path: %q, %v", got, err)
	}
}
